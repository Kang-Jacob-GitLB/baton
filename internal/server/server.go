// Package server 는 docs/API.md 의 baton v1 HTTP API 를 구현한다.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"baton/internal/store"
)

// Config 는 서버 설정이다. 0 값은 기본값으로 채운다.
type Config struct {
	DB          *store.DB
	WaitMax     time.Duration // /v1/wait 최대 유지(기본 300초)
	WakeMerge   time.Duration // 세션당 wake 합치기 간격(기본 30초)
	SweepEvery  time.Duration // 내부 스윕 주기(기본 1분)
	ReadTimeout time.Duration // 요청 읽기 제한(기본 30초). /wait 는 대기 시작 때 해제한다
	Logger      *log.Logger
	DistDir     string // 바이너리 배포 디렉터리(docs/DIST.md 3.1). 비면 /dist/sha256 은 404 dist_disabled
	CAPEM       []byte // /dist/ca.pem 으로 낼 CA 인증서 PEM(정규화는 서버가 한다). 비면 404
	Version     string // 서버 버전(/console/api/info 로 낸다). 비면 "dev"
	Commit      string // 빌드 커밋 짧은 해시(/console/api/info 로 낸다). 비면 "unknown"

	FilesDir       string        // 첨부 파일 저장 디렉터리. 비면 첨부 기능이 꺼진다(404 files_disabled)
	FilesMax       int64         // 첨부 서버 전체 보관 상한 바이트(기본 4GiB)
	FilesRetention time.Duration // 메시지에 단 첨부의 보존 기간(기본 30일). 지나면 내용만 지운다

	FilesLargeMax       int64         // 대용량 첨부 서버 전체 상한 바이트(올리는 중인 예약 포함, 기본 50GiB)
	FilesLargeRetention time.Duration // 메시지에 단 대용량 첨부의 보존 기간(기본 168시간)

	HashConcurrency int // 비밀번호 해시(PBKDF2)를 동시에 계산할 수 있는 요청 수(기본 2). 넘으면 429
}

// Server 는 HTTP 핸들러와 내부 상태(대기자, 깨움 알림)를 가진다.
type Server struct {
	cfg    Config
	db     *store.DB
	notify *notifier

	mu      sync.Mutex
	waiters map[int64]*waiter // session id -> 현재 활성 /wait(세션당 1개)

	fails           *failTracker   // 인증 실패(IP 별)
	rejects         *failTracker   // 거부 감사((person, action) 별)
	regRate         *rateCounter   // register rate(person 별 1분 창)
	sendSess        *rateCounter   // send 시도 게이트(세션별, 10분 창)
	sendPerson      *rateCounter   // send 시도 게이트(사람별)
	sending         map[int64]int  // 세션별 진행 중인 send 요청 수
	sendingPerson   map[string]int // 사람별 진행 중인 send 요청 수
	sendingTotal    int            // 서버 전체 진행 중인 send 요청 수
	upRate          *rateCounter   // 첨부 업로드 시도(사람별, 10분 창)
	uploading       map[int64]int  // 세션별 진행 중인 업로드 수
	uploadingPerson map[string]int // 사람별 진행 중인 업로드 수
	uploadingTotal  int            // 서버 전체 진행 중인 업로드 수
	lastOrphanSweep time.Time      // 행 없는 첨부 파일을 마지막으로 훑은 시각
	large           largeGate      // 대용량 첨부의 동시 처리 표시(uploads.go)
	tc              tokenCache     // 활성 토큰 해시 집합(DLP 실재 토큰 판정)
	dist            *distState     // /dist 인덱스·동시 제한
	consoleRL       consoleLimits  // 콘솔 로그인·초대·재발급 속도 제한
	pair            *pairStore     // 장치 승인(PC 연결) 대기 요청(메모리)

	// hashHook 은 테스트에서 비밀번호 해시 계산 중간(DB 트랜잭션 밖)에 끼어드는 용도다(운영에서는 nil).
	hashHook func()

	// heavyHook 은 테스트에서 무거운 조회 중간에 끼어드는 용도다(운영에서는 nil).
	heavyHook func()

	// afterInsertHook 은 테스트에서 저장 직후 오류를 주입하는 용도다(운영에서는 nil).
	afterInsertHook func() error
	// beforeAttachInsert 는 시험에서 첨부 행 삽입 직전에 끼어드는 용도다(운영에서는 nil).
	beforeAttachInsert func()
	// chunkHook 은 시험에서 조각 본문을 읽기 직전에 끼어드는 용도다(운영에서는 nil).
	chunkHook func(id string)
	// beforeSetWakeHook 은 테스트에서 wake 확정 직전에 끼어드는 용도다(운영에서는 nil).
	beforeSetWakeHook func()
}

// tokenCache 는 활성 토큰 해시 집합 캐시다. gen 은 이 프로세스의 변경, ver 는 다른 프로세스의 커밋을 따라간다.
type tokenCache struct {
	mu     sync.Mutex
	loaded bool
	gen    int64
	ver    int64
	set    map[string]bool
}

// waiter 는 진행 중인 /wait 하나다. 같은 세션의 새 /wait 가 오면 superseded 가 닫힌다.
type waiter struct{ superseded chan struct{} }

// New 는 서버를 만든다.
func New(cfg Config) *Server {
	if cfg.WaitMax <= 0 {
		cfg.WaitMax = 300 * time.Second
	}
	if cfg.WakeMerge <= 0 {
		cfg.WakeMerge = 30 * time.Second
	}
	if cfg.SweepEvery <= 0 {
		cfg.SweepEvery = time.Minute
	}
	if cfg.ReadTimeout <= 0 {
		cfg.ReadTimeout = 30 * time.Second
	}
	if cfg.FilesMax <= 0 {
		cfg.FilesMax = 4 << 30
	}
	if cfg.FilesRetention <= 0 {
		cfg.FilesRetention = 30 * 24 * time.Hour
	}
	if cfg.FilesLargeMax <= 0 {
		cfg.FilesLargeMax = 50 << 30
	}
	if cfg.FilesLargeRetention <= 0 {
		cfg.FilesLargeRetention = 168 * time.Hour
	}
	if cfg.Logger == nil {
		cfg.Logger = log.New(io.Discard, "", 0)
	}
	s := &Server{cfg: cfg, db: cfg.DB, notify: newNotifier(), waiters: map[int64]*waiter{}, fails: newFailTracker(), rejects: newFailTracker(), regRate: newRateCounter(time.Minute), sendSess: newRateCounter(10 * time.Minute), sendPerson: newRateCounter(10 * time.Minute), sending: map[int64]int{}, sendingPerson: map[string]int{}, upRate: newRateCounter(10 * time.Minute), uploading: map[int64]int{}, uploadingPerson: map[string]int{}}
	s.consoleRL = newConsoleLimits(cfg.HashConcurrency)
	s.pair = newPairStore()
	s.dist = newDistState(s)
	return s
}

// Handler 는 라우팅된 http.Handler 다.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/sessions/register", s.token(s.handleRegister))
	mux.HandleFunc("POST /v1/sessions/heartbeat", s.session(s.handleHeartbeat))
	mux.HandleFunc("POST /v1/sessions/end", s.sessionAllowEnded(s.handleEnd))
	mux.HandleFunc("GET /v1/directory", s.token(s.handleDirectory))
	mux.HandleFunc("POST /v1/messages", s.session(s.handleSend))
	mux.HandleFunc("GET /v1/inbox", s.session(s.handleInbox))
	mux.HandleFunc("GET /v1/messages/{id}", s.session(s.handleGetMessage))
	mux.HandleFunc("POST /v1/messages/{id}/ack", s.session(s.handleAck))
	mux.HandleFunc("GET /v1/threads/{thread_id}", s.session(s.handleThread))
	mux.HandleFunc("GET /v1/wait", s.session(s.handleWait))
	mux.HandleFunc("POST /v1/attachments", s.session(s.handleUpload))
	mux.HandleFunc("GET /v1/attachments/{id}", s.session(s.handleDownload))
	mux.HandleFunc("POST /v1/uploads", s.session(s.handleUploadStart))
	mux.HandleFunc("GET /v1/uploads/{id}", s.session(s.handleUploadGet))
	mux.HandleFunc("PUT /v1/uploads/{id}/chunks/{index}", s.session(s.handleChunkPut))
	mux.HandleFunc("POST /v1/uploads/{id}/complete", s.session(s.handleUploadComplete))
	mux.HandleFunc("DELETE /v1/uploads/{id}", s.session(s.handleUploadDelete))
	// 방 조회: 세션 인증으로 콘솔 방 조회와 같은 핸들러·응답을 쓴다(브리지의 baton_rooms·baton_room_history 용).
	mux.HandleFunc("GET /v1/rooms", s.session(s.handleConsoleRooms))
	mux.HandleFunc("GET /v1/rooms/{slug}", s.session(s.handleConsoleRoom))
	mux.HandleFunc("GET /v1/rooms/{slug}/messages", s.session(s.handleConsoleRoomMessages))
	// 장치 승인은 무인증이다: start 는 IP 별 제한, poll 은 256비트 device_code 가 자격이다(docs/API.md).
	mux.HandleFunc("POST /v1/pair/start", s.handlePairStart)
	mux.HandleFunc("POST /v1/pair/poll", s.handlePairPoll)
	// /dist 는 인증 래퍼를 쓰지 않는다(docs/DIST.md 3.1). 바이너리는 SHA 로 검증되고 ca.pem 은 공개물이다.
	mux.HandleFunc("GET /dist/sha256/{sha}", s.handleDistBinary)
	mux.HandleFunc("GET /dist/ca.pem", s.handleDistCA)
	s.consoleRoutes(mux)
	return mux
}

// HTTPServer 는 타임아웃을 설정한 http.Server 를 만든다. long-poll 때문에 WriteTimeout 은 두지 않는다.
func (s *Server) HTTPServer(addr string) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       s.cfg.ReadTimeout,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
}

// RunSweeper 는 ctx 가 끝날 때까지 주기적으로 Sweep 한다.
func (s *Server) RunSweeper(ctx context.Context) {
	t := time.NewTicker(s.cfg.SweepEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.Sweep(); err != nil {
				s.cfg.Logger.Printf("sweep 실패: %v", err)
			}
		}
	}
}

// Sweep 은 TTL 만료(미배달 → dlq expired + 발신 세션 system 메시지)와 세션 idle·ended 전이를 수행한다.
func (s *Server) Sweep() error {
	var snap, rsnap flushSnapshot
	err := s.db.Update(func(tx *store.Tx) error {
		snap = s.fails.flush(tx.Now())
		for _, f := range snap.items {
			if err := tx.Audit("anonymous", "auth.fail.suppressed", "", f.key, map[string]int{"count": f.suppressed}); err != nil {
				return err
			}
		}
		if snap.overflow > 0 {
			if err := tx.Audit("anonymous", "auth.fail.overflow", "", "", map[string]int{"count": snap.overflow}); err != nil {
				return err
			}
		}
		rsnap = s.rejects.flush(tx.Now())
		for _, f := range rsnap.items {
			// 키는 person\x00action[\x00id] 다. id 가 붙은 키에서 action 에 NUL·id 가 섞이지 않게 나눠 id 는 target 으로 둔다.
			actor, rest, _ := strings.Cut(f.key, "\x00")
			action, id, _ := strings.Cut(rest, "\x00")
			if err := tx.Audit(actor, action+".suppressed", id, "", map[string]int{"count": f.suppressed}); err != nil {
				return err
			}
		}
		if rsnap.overflow > 0 {
			if err := tx.Audit("system", "reject.overflow", "", "", map[string]int{"count": rsnap.overflow}); err != nil {
				return err
			}
		}
		if _, _, err := tx.SweepSessions(); err != nil {
			return err
		}
		if err := tx.SweepConsole(); err != nil {
			return err
		}
		_, err := tx.ExpireSweep()
		return err
	})
	if err == nil {
		s.sweepFiles()
	}
	if err == nil {
		s.fails.commit(snap)
		s.rejects.commit(rsnap)
	}
	if perr := s.pairReap(); err == nil { // 수령되지 않은 승인 토큰 회수
		err = perr
	}
	return err
}

// auditReject 는 거부 감사를 (person, action) 별로 1분에 1행으로 묶어 남긴다.
func (s *Server) auditReject(tx *store.Tx, person, action, target, ip string, detail map[string]any) error {
	key := person + "\x00" + action
	if id, ok := detail["id"].(string); ok { // 아이디 추측 감사는 아이디별로 묶는다(한 아이디 공격이 다른 아이디 기록을 가리지 않게)
		key += "\x00" + id
	}
	write, prev := s.rejects.note(key, tx.Now())
	if !write {
		return nil
	}
	if prev > 0 {
		if detail == nil {
			detail = map[string]any{}
		}
		detail["suppressed_prev"] = prev
	}
	var d any
	if detail != nil {
		d = detail
	}
	return tx.Audit(person, action, target, ip, d)
}

// rateCounter 는 키별 고정 창 카운터다(메모리, 재시작하면 리셋).
type rateCounter struct {
	mu     sync.Mutex
	window time.Duration
	m      map[string]*rateEntry
}

// maxRateEntries 는 카운터 맵 항목 수 상한이다(임의 키로 메모리를 채우지 못하게 한다).
const maxRateEntries = 10000

type rateEntry struct {
	start time.Time
	n     int
}

func newRateCounter(window time.Duration) *rateCounter {
	return &rateCounter{window: window, m: map[string]*rateEntry{}}
}

// add 는 이번 시도를 세고 창 안 누적 건수를 돌려준다.
func (r *rateCounter) add(key string, now time.Time) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.m) > 1000 {
		for k, e := range r.m {
			if now.Sub(e.start) >= r.window {
				delete(r.m, k)
			}
		}
	}
	if _, ok := r.m[key]; !ok && len(r.m) >= maxRateEntries { // 상한: 가장 오래된 항목을 버린다
		var oldK string
		var oldT time.Time
		for k, e := range r.m {
			if oldK == "" || e.start.Before(oldT) {
				oldK, oldT = k, e.start
			}
		}
		delete(r.m, oldK)
	}
	e := r.m[key]
	if e == nil || now.Sub(e.start) >= r.window {
		e = &rateEntry{start: now}
		r.m[key] = e
	}
	e.n++
	return e.n
}

// get 은 세지 않고 창 안 누적 건수만 돌려준다.
func (r *rateCounter) get(key string, now time.Time) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.m[key]; e != nil && now.Sub(e.start) < r.window {
		return e.n
	}
	return 0
}

// sub 는 add 로 센 시도 하나를 되돌린다(성공한 시도를 실패 한도에서 빼는 데 쓴다). 창이 이미 바뀌었으면 아무것도 안 한다.
func (r *rateCounter) sub(key string, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.m[key]; e != nil && now.Sub(e.start) < r.window && e.n > 0 {
		e.n--
	}
}

// allow 는 이번 시도를 세고, 창 안 시도가 limit 을 넘지 않으면 true.
func (r *rateCounter) allow(key string, now time.Time, limit int) bool {
	return r.add(key, now) <= limit
}

// ---- 오류·JSON 헬퍼 ----

type apiError struct {
	Status     int
	Code       string
	Msg        string
	Candidates []string
}

func (e *apiError) Error() string { return e.Code + ": " + e.Msg }

func errf(status int, code, msg string) *apiError {
	return &apiError{Status: status, Code: code, Msg: msg}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, e *apiError) {
	body := map[string]any{"error": e.Code, "message": e.Msg}
	if e.Candidates != nil {
		body["candidates"] = e.Candidates
	}
	writeJSON(w, e.Status, body)
}

func internalErr(w http.ResponseWriter, l *log.Logger, err error) {
	if errors.Is(err, store.ErrPersonDisabled) { // 비활성화된 사람에 대한 스토어 방어선에 걸린 것은 서버 오류가 아니라 인증 실패다
		writeErr(w, errf(http.StatusUnauthorized, "invalid_credentials", "아이디 또는 비밀번호(토큰)가 맞지 않다"))
		return
	}
	l.Printf("내부 오류: %v", err)
	writeErr(w, errf(http.StatusInternalServerError, "internal", "서버 내부 오류"))
}

const maxBody = 256 << 10

// decode 는 JSON 본문을 읽는다. 빈 본문은 허용한다(v 는 0 값 그대로).
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeMax(w, r, v, maxBody)
}

// decodeMax 는 decode 에 본문 상한을 지정한다.
func decodeMax(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	err := json.NewDecoder(r.Body).Decode(v)
	if err != nil && !errors.Is(err, io.EOF) {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeErr(w, errf(http.StatusRequestEntityTooLarge, "too_large", "요청 본문이 너무 크다"))
		} else {
			writeErr(w, errf(http.StatusBadRequest, "invalid_request", "JSON 본문을 해석할 수 없다"))
		}
		return false
	}
	return true
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func clientIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

// ---- 인증 ----

type reqCtx struct {
	person    string
	tokenHash string
	ip        string
	sess      store.Session // session 래퍼에서만 채운다
	console   bool          // 콘솔 래퍼를 거친 요청이다(sess 는 사람의 `<id>.console` 세션)
	cs        store.ConsoleSession
	discard   []string // 커밋 뒤에 디스크에서 지울 첨부 id(트랜잭션이 롤백되면 지우지 않는다)
}

type handler func(http.ResponseWriter, *http.Request, *reqCtx)

// touchToken 은 IP 가 바뀌었거나 1분 넘게 지났으면 last_used(와 만료 연장)를 갱신한다. 관리자·비활성·다른 사람 토큰처럼 거부할 토큰은
// 호출하지 않는다(거부된 토큰의 수명이 연장되면 안 된다).
func (s *Server) touchToken(tx *store.Tx, tk store.Token, hash, ip string) error {
	if tk.LastIP != ip || tx.Now().Sub(tk.LastUsed) > time.Minute {
		return tx.TouchToken(hash, ip)
	}
	return nil
}

// authenticate 는 Bearer 토큰을 검증한다. 실패 시 감사 로그를 남기고 401 을 쓴다.
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (*reqCtx, bool) {
	ip := clientIP(r)
	h := r.Header.Get("Authorization")
	tok, ok := strings.CutPrefix(h, "Bearer ")
	var c *reqCtx
	if ok && tok != "" {
		hash := store.HashToken(strings.TrimSpace(tok))
		err := s.db.Update(func(tx *store.Tx) error {
			tk, found, err := tx.LookupToken(hash)
			if err != nil || !found {
				return err
			}
			// 관리자는 토큰을 쓰지 않는다(옛 토큰이 남아 있어도 거부한다).
			if adm, err := tx.PersonAdmin(tk.Person); err != nil || adm {
				return err
			}
			if dis, err := tx.PersonDisabled(tk.Person); err != nil || dis { // 비활성화된 사람은 토큰이 남아 있어도 거부한다
				return err
			}
			if err := s.touchToken(tx, tk, hash, ip); err != nil {
				return err
			}
			c = &reqCtx{person: tk.Person, tokenHash: hash, ip: ip}
			return nil
		})
		if err != nil {
			internalErr(w, s.cfg.Logger, err)
			return nil, false
		}
	}
	if c == nil {
		_ = s.db.Update(func(tx *store.Tx) error {
			write, prev := s.fails.note(ip, tx.Now())
			if !write {
				return nil
			}
			var detail any
			if prev > 0 {
				detail = map[string]int{"suppressed_prev": prev}
			}
			return tx.Audit("anonymous", "auth.fail", r.Pattern, ip, detail)
		})
		writeErr(w, errf(http.StatusUnauthorized, "unauthorized", "토큰이 없거나 유효하지 않다"))
		return nil, false
	}
	return c, true
}

func (s *Server) token(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, ok := s.authenticate(w, r)
		if !ok {
			return
		}
		h(w, r, c)
	}
}

func (s *Server) session(h handler) http.HandlerFunc { return s.sessionWrap(h, false) }

func (s *Server) sessionAllowEnded(h handler) http.HandlerFunc { return s.sessionWrap(h, true) }

func (s *Server) sessionWrap(h handler, allowEnded bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, ok := s.authenticate(w, r)
		if !ok {
			return
		}
		key := r.Header.Get("X-Baton-Session")
		if key == "" {
			writeErr(w, errf(http.StatusBadRequest, "session_required", "X-Baton-Session 헤더가 필요하다"))
			return
		}
		var sess store.Session
		var found bool
		err := s.db.Update(func(tx *store.Tx) (err error) {
			sess, found, err = tx.SessionByKey(key)
			return
		})
		if err != nil {
			internalErr(w, s.cfg.Logger, err)
			return
		}
		if !found {
			writeErr(w, errf(http.StatusForbidden, "session_invalid", "알 수 없는 session_key"))
			return
		}
		if sess.Person != c.person {
			_ = s.db.Update(func(tx *store.Tx) error {
				return s.auditReject(tx, c.person, "session.mismatch", sess.Name, c.ip, nil)
			})
			writeErr(w, errf(http.StatusForbidden, "forbidden", "이 세션은 토큰 소유자의 것이 아니다"))
			return
		}
		if !allowEnded && !sess.Live() {
			writeErr(w, errf(http.StatusGone, "session_ended", "종료된 세션이다. 다시 등록하라"))
			return
		}
		c.sess = sess
		h(w, r, c)
	}
}

// ---- 깨움 알림 ----

// notifier 는 새 메시지가 저장될 때 /wait 대기자를 깨우는 브로드캐스트다.
type notifier struct {
	mu sync.Mutex
	ch chan struct{}
}

func newNotifier() *notifier { return &notifier{ch: make(chan struct{})} }

// Chan 은 다음 Broadcast 에 닫히는 채널이다. 상태를 읽기 전에 먼저 받아 둬야 알림을 놓치지 않는다.
func (n *notifier) Chan() <-chan struct{} {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.ch
}

func (n *notifier) Broadcast() {
	n.mu.Lock()
	close(n.ch)
	n.ch = make(chan struct{})
	n.mu.Unlock()
}

// addWaiter 는 대기자를 등록한다. 같은 세션의 기존 대기자는 밀어낸다(superseded).
func (s *Server) addWaiter(id int64) *waiter {
	w := &waiter{superseded: make(chan struct{})}
	s.mu.Lock()
	if old := s.waiters[id]; old != nil {
		close(old.superseded)
	}
	s.waiters[id] = w
	s.mu.Unlock()
	return w
}

func (s *Server) removeWaiter(id int64, w *waiter) {
	s.mu.Lock()
	if s.waiters[id] == w {
		delete(s.waiters, id)
	}
	s.mu.Unlock()
}

// onlineWindow 는 대기자가 없어도 최근 신호가 있으면 온라인으로 보는 기간이다(long-poll 5분 + 재접속 여유).
const onlineWindow = 6 * time.Minute

func (s *Server) isOnline(sess store.Session, now time.Time) bool {
	s.mu.Lock()
	_, waiting := s.waiters[sess.ID]
	s.mu.Unlock()
	return waiting || (sess.Live() && now.Sub(sess.LastSeen) < onlineWindow)
}

// failTracker 는 감사 행을 키별 1분 1행으로 묶는다. 묶인 동안의 건수는 메모리로만 센다.
// 추적 한도를 넘은 키는 overflow 카운터 하나에 모은다.
type failTracker struct {
	mu       sync.Mutex
	m        map[string]*failWindow
	overflow int
}

type failWindow struct {
	start      time.Time
	suppressed int // 첫 건 이후 묶인 실패 수
}

const (
	failWindowLen = time.Minute
	failMaxIPs    = 10000
)

func newFailTracker() *failTracker { return &failTracker{m: map[string]*failWindow{}} }

// note 는 실패를 기록한다. write 가 true 면 감사 행을 쓰고, prev 는 직전 창에서 묶인 건수다.
func (f *failTracker) note(key string, now time.Time) (write bool, prev int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w, ok := f.m[key]
	if ok && now.Sub(w.start) < failWindowLen {
		w.suppressed++
		return false, 0
	}
	if !ok && len(f.m) >= failMaxIPs {
		f.overflow++ // 추적 한도 초과: 개별 행 대신 합산해 flush 때 1행으로 남긴다
		return false, 0
	}
	if ok {
		prev = w.suppressed
	}
	f.m[key] = &failWindow{start: now}
	return true, prev
}

type failFlush struct {
	key        string
	suppressed int
	w          *failWindow
}

// flushSnapshot 은 끝난 창과 overflow 다. 감사 행 커밋이 성공한 뒤 commit 으로 지운다.
type flushSnapshot struct {
	items    []failFlush
	expired  map[string]*failWindow
	overflow int
}

func (f *failTracker) flush(now time.Time) flushSnapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	snap := flushSnapshot{expired: map[string]*failWindow{}, overflow: f.overflow}
	for k, w := range f.m {
		if now.Sub(w.start) >= failWindowLen {
			snap.expired[k] = w
			if w.suppressed > 0 {
				snap.items = append(snap.items, failFlush{k, w.suppressed, w})
			}
		}
	}
	return snap
}

// commit 은 기록에 성공한 스냅샷만큼을 지운다(그 사이 새로 쌓인 overflow 는 남긴다).
func (f *failTracker) commit(snap flushSnapshot) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, w := range snap.expired {
		if f.m[k] == w {
			delete(f.m, k)
		}
	}
	f.overflow -= snap.overflow
}
