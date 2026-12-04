package server

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"baton/internal/store"
)

// 장치 승인(PC 연결) 방식 토큰 교체. PC 의 `baton token pair-start` 가 /v1/pair/start 로 요청을 만들고,
// 로그인한 사람이 콘솔에서 user_code 를 확인·승인하면 PC 가 /v1/pair/poll 로 새 토큰을 한 번만 받는다.
// 상태는 메모리에만 둔다(스키마 없음, 서버를 재시작하면 대기 중인 요청은 사라지고 PC 는 다시 시작하면 된다).
// device_code 는 해시로만 보관하고 로그·감사에 남기지 않는다. 토큰 평문은 승인~수령 사이에만 참조된다.

const (
	pairTTL         = 10 * time.Minute // 요청 유효 시간(expires_in 600)
	pairInterval    = 5 * time.Second  // poll 최소 간격
	pairGraceMin    = 2 * time.Minute  // 승인 뒤 PC 가 가져갈 최소 말미(원래 만료까지 남은 시간이 이보다 짧으면 이만큼 보장). 지나면 발급한 토큰을 회수한다
	pairMaxPending  = 200              // 서버 전체 동시 대기(승인 전·후 미수령 포함) 상한
	pairMaxPerIP    = 5                // IP(/64)당 동시 대기 상한
	pairStartLimit  = 10               // IP(/64)당 start 시도 한도(10분 창)
	pairPollFailMax = 30               // IP(/64)당 존재하지 않는 device_code 로 poll 한 한도(1분 창). 유효한 요청의 poll 에는 적용하지 않는다
	pairFailLimit   = 10               // 사람당 틀린 코드 한도(10분 창)
	pairLinkFailMax = 20               // 링크(from_link) lookup 의 사람당 틀린 코드 한도(10분 창)
	pairCodeAlpha   = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	pairCodeLen     = 8
	pairMaxBody     = 1 << 10
	pairDeviceBytes = 32
)

const (
	pairPending = iota
	pairApproving
	pairApproved
	pairDenied
)

const pairMismatchState = -1 // claim 이 힌트 불일치를 알리는 사본의 표시

type pairEntry struct {
	deviceHash string
	userCode   string // 하이픈 없는 8자
	label, ip  string
	ipKey      string
	state      int
	created    time.Time
	expires    time.Time
	lastPoll   time.Time
	hint       string // PC 가 start 에 실은 기존 토큰 소유자(없으면 ""). 있으면 그 사람만 승인할 수 있다
	person     string // 승인한 사람
	token      string // approved 일 때만. 수령·회수 즉시 지운다
	tokenHash  string
	tokenID    string
}

type pairStore struct {
	mu       sync.Mutex
	byDevice map[string]*pairEntry
	byCode   map[string]*pairEntry
	startIP  *rateCounter
	pollFail *rateCounter // 모르는 device_code poll(IP 별 실패 버킷)
	fail     *rateCounter // 사람별 틀린 코드(lookup·approve·deny 합산)
	linkFail *rateCounter // 링크로 들어온 lookup(from_link)의 틀린 코드: 별도 상한
	startAdr *rateCounter // 주소 전체(IPv6 는 /64 안의 한 주소) 보조 카운터
	orphans  []pairRevoke // 회수에 실패해 다음 reap 에 다시 시도할 토큰
}

const pairAltHint = "잠시 뒤 다시 시도하거나, 콘솔에서 토큰을 발급받아 터미널 입력 방식(baton token)으로 바꿀 수 있다"

func newPairStore() *pairStore {
	return &pairStore{byDevice: map[string]*pairEntry{}, byCode: map[string]*pairEntry{},
		startIP: newRateCounter(10 * time.Minute), startAdr: newRateCounter(10 * time.Minute), pollFail: newRateCounter(time.Minute), fail: newRateCounter(10 * time.Minute), linkFail: newRateCounter(10 * time.Minute)}
}

// pairRevoke 는 수령되지 못하고 만료된 승인 토큰이다. 잠금 밖에서 회수한다.
type pairRevoke struct{ person, hash, id string }

// reapLocked 는 만료된 요청을 정리한다. 승인됐지만 수령되지 않은 요청은 토큰이 DB 에서 회수된 뒤에야 맵에서 지운다
// (회수가 실패하면 다음 reap 이 다시 시도한다). 그 요청은 만료돼 poll 로는 더 이상 나가지 않는다.
func (p *pairStore) reapLocked(now time.Time) (jobs []pairRevoke, entries []*pairEntry) {
	for _, e := range p.byDevice {
		if now.Before(e.expires) {
			continue
		}
		if e.state != pairApproved {
			p.drop(e)
			continue
		}
		e.token = "" // 평문 참조를 바로 버린다(Go 문자열은 메모리에서 지울 수 없다). 회수는 해시로 한다
		jobs = append(jobs, pairRevoke{e.person, e.tokenHash, e.tokenID})
		entries = append(entries, e)
	}
	jobs = append(jobs, p.orphans...)
	p.orphans = nil
	return jobs, entries
}

// pairReap 은 만료를 정리하고 수령되지 않은 승인 토큰을 회수한다(start·poll·approve·Sweep 에서 부른다).
func (s *Server) pairReap() error {
	p := s.pair
	p.mu.Lock()
	jobs, entries := p.reapLocked(s.db.Now())
	p.mu.Unlock()
	if len(jobs) == 0 {
		return nil
	}
	err := s.db.Update(func(tx *store.Tx) error {
		for _, j := range jobs {
			tk, ok, err := tx.RevokeHash(j.hash)
			if err != nil {
				return err
			}
			if ok {
				if err := tx.Audit(j.person, "token.revoke", j.person, "", map[string]any{"via": "pair_expired", "prefix": tk.Prefix, "ended_sessions": tk.EndedSessions}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil { // 다음 reap 이 다시 시도한다
		for _, e := range entries {
			e.token = ""
		}
		for _, j := range jobs {
			if !pairHasEntry(entries, j.hash) {
				p.orphans = append(p.orphans, j)
			}
		}
		return err
	}
	for _, e := range entries {
		p.drop(e)
	}
	return nil
}

func pairHasEntry(entries []*pairEntry, hash string) bool {
	for _, e := range entries {
		if e.tokenHash == hash {
			return true
		}
	}
	return false
}

func randomB64(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// newUserCode 는 혼동 글자 없는 알파벳(32자)으로 8자를 만든다(40비트).
func newUserCode() (string, error) {
	b := make([]byte, pairCodeLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = pairCodeAlpha[int(b[i])%len(pairCodeAlpha)] // 256 % 32 == 0 이라 치우침이 없다
	}
	return string(b), nil
}

func fmtUserCode(c string) string { return c[:4] + "-" + c[4:] }

// normUserCode 는 입력의 대소문자·하이픈·공백을 정리하고 형식이 맞는지 본다.
func normUserCode(in string) (string, bool) {
	in = strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(in)))
	if len(in) != pairCodeLen {
		return "", false
	}
	for _, r := range in {
		if !strings.ContainsRune(pairCodeAlpha, r) {
			return "", false
		}
	}
	return in, true
}

func validDeviceCode(d string) bool {
	if len(d) != base64.RawURLEncoding.EncodedLen(pairDeviceBytes) {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(d)
	return err == nil
}

// handlePairStart 는 POST /v1/pair/start {label} 다(무인증). 요청을 만들고 device_code·user_code 를 준다.
func (s *Server) handlePairStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Label  string `json:"label"`
		Person string `json:"person"` // 선택: PC 의 기존 토큰 소유자. 있으면 그 사람만 승인할 수 있다
	}
	if !decodeMax(w, r, &req, pairMaxBody) {
		return
	}
	label, err := store.CleanLabel(req.Label)
	if err != nil {
		writeErr(w, errf(http.StatusBadRequest, "invalid_label", err.Error()))
		return
	}
	if req.Person != "" && !store.PersonIDRe.MatchString(req.Person) {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "person 형식이 잘못됐다"))
		return
	}
	if err := s.pairReap(); err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	now := s.db.Now()
	ip := clientIP(r)
	key := ipKey(ip)
	p := s.pair
	okNet := p.startIP.allow(key, now, pairStartLimit)
	if key != ip && !p.startAdr.allow(ip, now, pairStartLimit) { // IPv6: /64 와 별개로 주소 하나도 센다
		okNet = false
	}
	if !okNet {
		s.pairRateAudit("start", ip, key)
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "PC 연결 요청이 너무 잦다. "+pairAltHint))
		return
	}
	dev, err := randomB64(pairDeviceBytes)
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	p.mu.Lock()
	live := 0 // 거절된 요청은 poll 이 410 을 받을 상태만 남고 슬롯을 점유하지 않는다
	for _, e := range p.byDevice {
		if e.state != pairDenied {
			live++
		}
	}
	if live >= pairMaxPending {
		p.mu.Unlock()
		s.pairRateAudit("pending_total", ip, key)
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "대기 중인 PC 연결 요청이 너무 많다. "+pairAltHint))
		return
	}
	perIP := 0
	for _, e := range p.byDevice {
		if e.ipKey == key && now.Before(e.expires) && e.state != pairDenied {
			perIP++
		}
	}
	if perIP >= pairMaxPerIP {
		p.mu.Unlock()
		s.pairRateAudit("pending_ip", ip, key)
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "이 주소에서 대기 중인 PC 연결 요청이 너무 많다. 앞 요청이 만료된 뒤 다시 시도하거나, 콘솔에서 토큰을 발급받아 터미널 입력 방식(baton token)으로 바꿀 수 있다"))
		return
	}
	var code string
	for i := 0; ; i++ {
		if code, err = newUserCode(); err != nil || i >= 8 {
			p.mu.Unlock()
			internalErr(w, s.cfg.Logger, fmt.Errorf("user_code 생성 실패: %v", err))
			return
		}
		if p.byCode[code] == nil {
			break
		}
	}
	e := &pairEntry{deviceHash: store.HashToken(dev), userCode: code, label: label, ip: ip, ipKey: key, hint: req.Person,
		created: now, expires: now.Add(pairTTL)}
	p.byDevice[e.deviceHash] = e
	p.byCode[code] = e
	p.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"device_code": dev, "user_code": fmtUserCode(code),
		"expires_in": int(pairTTL / time.Second), "interval": int(pairInterval / time.Second), "ip": ip})
}

// handlePairPoll 은 POST /v1/pair/poll {device_code} 다(무인증, device_code 가 곧 자격이다).
// 승인되면 200 {token,id} 를 한 번만 주고 즉시 지운다. 대기 428 authorization_pending, 너무 잦으면 429 slow_down,
// 거절 410 pair_denied, 만료·없음·이미 수령 410 pair_expired.
func (s *Server) handlePairPoll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceCode string `json:"device_code"`
	}
	if !decodeMax(w, r, &req, pairMaxBody) {
		return
	}
	if !validDeviceCode(req.DeviceCode) {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "device_code 형식이 잘못됐다"))
		return
	}
	p := s.pair
	now := s.db.Now()
	if err := s.pairReap(); err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	hash := store.HashToken(req.DeviceCode)
	p.mu.Lock()
	e := p.byDevice[hash]
	switch {
	case e == nil || !now.Before(e.expires):
		p.mu.Unlock()
		// 없는 device_code 는 IP 별 실패 버킷으로만 센다: 같은 IP 의 유효한 요청 poll 은 이 한도에 걸리지 않는다.
		if !p.pollFail.allow(ipKey(clientIP(r)), now, pairPollFailMax) {
			s.pairRateAudit("poll", clientIP(r), ipKey(clientIP(r)))
			writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "알 수 없는 device_code 로 poll 이 너무 잦다"))
			return
		}
		writeErr(w, errf(http.StatusGone, "pair_expired", "PC 연결 요청이 만료됐거나 이미 처리됐다. baton token pair-start 부터 다시 하라"))
	case e.state == pairDenied:
		p.drop(e)
		p.mu.Unlock()
		writeErr(w, errf(http.StatusGone, "pair_denied", "콘솔에서 이 PC 연결을 거절했다"))
	case e.state == pairApproved:
		tok, id, person := e.token, e.tokenID, e.person
		p.drop(e)
		p.mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"token": tok, "id": id, "person": person})
	case !e.lastPoll.IsZero() && now.Sub(e.lastPoll) < pairInterval-time.Second:
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprintf(w, `{"error":"slow_down","message":"poll 간격이 너무 짧다","interval":%d}`+"\n", int(pairInterval/time.Second))
	default:
		e.lastPoll = now
		p.mu.Unlock()
		writeErr(w, errf(http.StatusPreconditionRequired, "authorization_pending", "아직 승인되지 않았다"))
	}
}

// drop 은 요청을 지우고 토큰 평문 참조를 버린다(p.mu 를 쥔 채 부른다).
func (p *pairStore) drop(e *pairEntry) {
	e.token = ""
	delete(p.byDevice, e.deviceHash)
	delete(p.byCode, e.userCode)
}

// ---- 콘솔(로그인한 사람) ----

// pairCodeArg 는 요청의 user_code 를 정규화한다. 사람당 틀린 코드 한도를 넘었으면 429, 형식이 틀려도 한 번 센다.
// fromLink(lookup 만)는 링크로 들어온 첫 조회라 일반 실패 카운터를 쓰지 않고 별도 상한(pairLinkFailMax)으로 센다.
func (s *Server) pairCodeArg(w http.ResponseWriter, c *reqCtx, in string, fromLink bool) (string, bool) {
	now := s.db.Now()
	ctr, limit := s.pair.failCounter(fromLink)
	if ctr.get(c.person, now) >= limit {
		s.pairCodeFailAudit(c, "limited")
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "틀린 코드 시도가 너무 많다. 10분 뒤 다시 시도하라"))
		return "", false
	}
	code, ok := normUserCode(in)
	if !ok {
		ctr.add(c.person, now)
		s.pairCodeFailAudit(c, "bad_format")
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "user_code 는 XXXX-XXXX 형식(8자)이어야 한다"))
		return "", false
	}
	return code, true
}

// pairCodeFailAudit 는 틀린 코드·한도 초과를 사람별 1분 1행으로 감사한다.
func (s *Server) pairCodeFailAudit(c *reqCtx, reason string) {
	err := s.db.Update(func(tx *store.Tx) error {
		return s.auditReject(tx, c.person, "pair.code_fail", "", c.ip, map[string]any{"reason": reason})
	})
	if err != nil {
		s.cfg.Logger.Printf("pair: 감사 실패: %v", err)
	}
}

// pairRateAudit 는 무인증 pair 엔드포인트의 속도 제한 거절을 IP(/64) 별 1분 1행으로 감사한다.
func (s *Server) pairRateAudit(what, ip, key string) {
	err := s.db.Update(func(tx *store.Tx) error {
		return s.auditReject(tx, "anonymous", "pair.rate_limited", "", ip, map[string]any{"id": key, "what": what})
	})
	if err != nil {
		s.cfg.Logger.Printf("pair: 감사 실패: %v", err)
	}
}

// pairMismatch 는 start 에 힌트가 있는 요청을 다른 사람이 보려 하거나 승인하려 할 때 403 을 쓴다.
func pairMismatch(w http.ResponseWriter, e *pairEntry, person string) bool {
	if e.hint == "" || e.hint == person {
		return false
	}
	writeErr(w, errf(http.StatusForbidden, "pair_person_mismatch", "이 연결 요청은 다른 사람 계정용이다. 요청한 PC 의 소유자 계정으로 로그인해 승인하라"))
	return true
}

// failCounter 는 틀린 코드를 셀 카운터와 한도를 고른다.
func (p *pairStore) failCounter(fromLink bool) (*rateCounter, int) {
	if fromLink {
		return p.linkFail, pairLinkFailMax
	}
	return p.fail, pairFailLimit
}

func (s *Server) pairNotFound(w http.ResponseWriter, c *reqCtx, fromLink bool) {
	ctr, _ := s.pair.failCounter(fromLink)
	ctr.add(c.person, s.db.Now())
	s.pairCodeFailAudit(c, "not_found")
	writeErr(w, errf(http.StatusNotFound, "pair_not_found", "그런 PC 연결 요청이 없다(만료됐거나 이미 처리됐거나 코드가 틀렸다)"))
}

func pairNotPending(w http.ResponseWriter) {
	writeErr(w, errf(http.StatusConflict, "pair_not_pending", "이 요청은 이미 승인·거절됐거나 처리 중이다"))
}

// handleConsolePairLookup 은 POST /console/api/pair/lookup {user_code} 다: 승인 전에 요청 PC 를 확인한다.
func (s *Server) handleConsolePairLookup(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var req struct {
		UserCode string `json:"user_code"`
		FromLink bool   `json:"from_link"` // 승인 링크(?code=)로 들어온 자동 조회
	}
	if !decodeMax(w, r, &req, maxConsoleBody) {
		return
	}
	code, ok := s.pairCodeArg(w, c, req.UserCode, req.FromLink)
	if !ok {
		return
	}
	if err := s.pairReap(); err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	p := s.pair
	p.mu.Lock()
	e := p.byCode[code]
	var out map[string]any
	mismatch, notPending := false, false
	if e != nil && s.db.Now().Before(e.expires) {
		mismatch = e.hint != "" && e.hint != c.person
		notPending = !mismatch && e.state != pairPending
		if !mismatch && !notPending {
			out = map[string]any{"user_code": fmtUserCode(code), "label": e.label, "ip": e.ip, "approver_ip": c.ip,
				"created_at": fmtTime(e.created), "expires_at": fmtTime(e.expires)}
		}
	}
	hint := ""
	if mismatch {
		hint = e.hint
	}
	p.mu.Unlock()
	if mismatch {
		pairMismatch(w, &pairEntry{hint: hint}, c.person)
		return
	}
	if notPending { // 이미 승인·거절됐거나 처리 중인 실재하는 요청: 없는 코드가 아니므로 틀린 코드로 세지 않는다
		pairNotPending(w)
		return
	}
	if out == nil {
		s.pairNotFound(w, c, req.FromLink)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// claim 은 pending 요청을 처리 중(approving)으로 선점한다. 없으면 found=false, pending 이 아니면 busy=true.
// person 이 힌트와 다르면 state 가 pairMismatchState 인 사본을 돌려준다(원본 상태는 건드리지 않는다).
func (p *pairStore) claim(code string, now time.Time, to int, person string) (e *pairEntry, found, busy bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e = p.byCode[code]
	if e == nil || !now.Before(e.expires) {
		return nil, false, false
	}
	if e.hint != "" && e.hint != person {
		return &pairEntry{hint: e.hint, state: pairMismatchState}, true, false
	}
	if e.state != pairPending {
		return nil, true, true
	}
	e.state = to
	return e, true, false
}

// unclaim 은 발급에 실패한 선점을 pending 으로 되돌린다.
func (p *pairStore) unclaim(e *pairEntry) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.byCode[e.userCode] == e && e.state == pairApproving {
		e.state = pairPending
	}
}

// handleConsolePairApprove 는 POST /console/api/pair/approve {user_code} 다. 콘솔 "이 PC용 토큰 추가 발급"과
// 같은 발급 경로(비밀번호 재확인·상한·지연·시간당 한도·알림·감사)로 승인한 사람의 토큰을 만들어 요청 PC 가 가져가도록 맡긴다.
func (s *Server) handleConsolePairApprove(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var req struct {
		UserCode string `json:"user_code"`
		Password string `json:"password"`
	}
	if !decodeMax(w, r, &req, maxConsoleBody) {
		return
	}
	if req.Password == "" {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "password 가 필요하다"))
		return
	}
	code, ok := s.pairCodeArg(w, c, req.UserCode, false)
	if !ok {
		return
	}
	if err := s.pairReap(); err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	p := s.pair
	e, found, busy := p.claim(code, s.db.Now(), pairApproving, c.person)
	switch {
	case busy:
		pairNotPending(w)
		return
	case !found:
		s.pairNotFound(w, c, false)
		return
	case e.state == pairMismatchState: // 힌트의 소유자가 아니다
		pairMismatch(w, e, c.person)
		return
	}
	stored, ok := s.reauth(w, c, req.Password, "pair/approve") // 추가 발급과 같은 비밀번호 재확인(틀리면 401, 실패 카운터 공유)
	if !ok {
		p.unclaim(e)
		return
	}
	if aerr, err := s.issueGate(c); err != nil {
		p.unclaim(e)
		internalErr(w, s.cfg.Logger, err)
		return
	} else if aerr != nil {
		p.unclaim(e)
		writeErr(w, aerr)
		return
	}
	var tok, id string
	var aerr *apiError
	err := s.db.Update(func(tx *store.Tx) error {
		if _, ok, err := tx.ConsoleSessionByHash(c.cs.IDHash); err != nil || !ok {
			if err == nil {
				aerr = errf(http.StatusUnauthorized, "console_session_invalid", "콘솔 로그인이 필요하다")
			}
			return err
		}
		if cur, _, err := tx.PasswordHash(c.person); err != nil || cur != stored {
			if err == nil {
				aerr = errChanged()
			}
			return err
		}
		var ae *apiError
		var err error
		tok, id, ae, err = s.issuePCToken(tx, c, e.label, "pair", map[string]any{"ip": e.ip, "approver_ip": c.ip})
		aerr = ae
		return err
	})
	if err != nil || aerr != nil { // 발급하지 못한 시도는 발급 한도를 소모하지 않는다
		s.consoleRL.reissue.sub(c.person, s.db.Now())
		p.unclaim(e)
	}
	switch {
	case err != nil:
		internalErr(w, s.cfg.Logger, err)
		return
	case aerr != nil:
		if aerr.Code == "console_session_invalid" {
			sessionInvalid(w)
			return
		}
		writeErr(w, aerr)
		return
	}
	now := s.db.Now()
	p.mu.Lock()
	if p.byCode[code] == e && e.state == pairApproving && now.Before(e.expires) {
		e.state, e.person, e.token, e.tokenHash, e.tokenID = pairApproved, c.person, tok, store.HashToken(tok), id
		if min := now.Add(pairGraceMin); e.expires.Before(min) {
			e.expires = min // 원래 만료까지 2분도 안 남았어도 수령 말미는 보장한다
		}
		// 지나도록 가져가지 않으면 pairReap 이 이 토큰을 회수한다
		p.mu.Unlock()
	} else { // 승인하는 사이에 요청이 만료돼 지워졌다: 아무도 받을 수 없는 토큰을 바로 회수한다
		p.mu.Unlock()
		s.revokeOrphan(c, tok, id)
		s.consoleRL.reissue.sub(c.person, s.db.Now()) // 전달되지 못한 발급은 시간당 한도를 쓰지 않는다
		writeErr(w, errf(http.StatusNotFound, "pair_not_found", "그 사이 PC 연결 요청이 만료됐다. PC 에서 다시 시작하라"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"approved": true, "id": id, "label": e.label,
		"expires_at": fmtTime(now.Add(store.TokenTTL))})
}

// revokeOrphan 은 발급했지만 전달할 곳이 없어진 토큰을 회수한다.
func (s *Server) revokeOrphan(c *reqCtx, tok, id string) {
	err := s.db.Update(func(tx *store.Tx) error {
		tk, ok, err := tx.RevokeHash(store.HashToken(tok))
		if err != nil || !ok {
			return err
		}
		return tx.Audit(c.person, "token.revoke", c.person, c.ip, map[string]any{"via": "pair_expired", "prefix": id, "ended_sessions": tk.EndedSessions})
	})
	if err != nil {
		s.cfg.Logger.Printf("pair: 전달되지 못한 토큰 회수 실패(다음 reap 에서 다시 시도): %v", err)
		s.pair.mu.Lock()
		s.pair.orphans = append(s.pair.orphans, pairRevoke{c.person, store.HashToken(tok), id})
		s.pair.mu.Unlock()
	}
}

// handleConsolePairDeny 는 POST /console/api/pair/deny {user_code} 다: 요청을 거절한다. PC 는 다음 poll 에서 410 pair_denied 를 받는다.
func (s *Server) handleConsolePairDeny(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var req struct {
		UserCode string `json:"user_code"`
	}
	if !decodeMax(w, r, &req, maxConsoleBody) {
		return
	}
	code, ok := s.pairCodeArg(w, c, req.UserCode, false)
	if !ok {
		return
	}
	if err := s.pairReap(); err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	p := s.pair
	e, found, busy := p.claim(code, s.db.Now(), pairDenied, c.person)
	switch {
	case busy:
		pairNotPending(w)
		return
	case !found:
		s.pairNotFound(w, c, false)
		return
	case e.state == pairMismatchState: // 힌트의 소유자가 아니다
		pairMismatch(w, e, c.person)
		return
	}
	err := s.db.Update(func(tx *store.Tx) error {
		return tx.Audit(c.person, "pair.deny", c.person, c.ip, map[string]any{"label": e.label, "ip": e.ip})
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"denied": true})
}
