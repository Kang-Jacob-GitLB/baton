package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"baton/internal/store"
)

// ---- 세션 ----

type registerReq struct {
	ClaudeSessionID string   `json:"claude_session_id"`
	Host            string   `json:"host"`
	ProjectKey      string   `json:"project_key"`
	ProjectName     string   `json:"project_name"`
	Source          string   `json:"source"`
	PrevSessionKey  string   `json:"prev_session_key"`
	Features        []string `json:"features"` // 클라이언트 기능(예: "rooms"). 옛 서버는 모르는 필드로 무시한다
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var req registerReq
	if !decode(w, r, &req) {
		return
	}
	if req.ClaudeSessionID == "" || len(req.ClaudeSessionID) > 200 {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "claude_session_id 가 필요하다(200자 이하)"))
		return
	}
	project := req.ProjectName
	if project == "" && req.ProjectKey != "" {
		project = req.ProjectKey[strings.LastIndex(req.ProjectKey, "/")+1:]
	}
	if !s.regRate.allow(c.person, s.db.Now(), registerRateLimit) {
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "세션 등록은 사람당 1분 30회까지다"))
		return
	}
	var sess store.Session
	var key string
	var aerr *apiError
	err := s.db.Update(func(tx *store.Tx) error {
		// 관리자 id 는 Claude 플러그인으로 쓰지 않는다(관리 권한 계정에 세션·메시지를 붙이지 않는다).
		if adm, err := tx.PersonAdmin(c.person); err != nil {
			return err
		} else if adm {
			aerr = errf(http.StatusForbidden, "admin_no_agent", "관리자 id 는 Claude 세션을 등록할 수 없다. 일반 id 를 쓰라")
			return s.auditReject(tx, c.person, "session.register_denied", "", c.ip, map[string]any{"reason": "admin_no_agent"})
		}
		var err error
		sess, key, err = tx.RegisterSession(store.RegisterInput{
			Person: c.person, TokenHash: c.tokenHash, ClaudeSessionID: req.ClaudeSessionID, Host: clip(req.Host, 200),
			Project: clip(project, 200), ProjectKey: clip(req.ProjectKey, 300), PrevKey: req.PrevSessionKey,
		})
		if errors.Is(err, store.ErrTooManySessions) {
			aerr = errf(http.StatusTooManyRequests, "too_many_sessions", "살아 있는 세션이 상한(16개)에 도달했다. 안 쓰는 세션을 종료하라")
			return s.auditReject(tx, c.person, "session.register_denied", "", c.ip, nil)
		}
		if err != nil {
			return err
		}
		if err := tx.SetSessionFeatures(sess.ID, store.NormalizeFeatures(req.Features)); err != nil {
			return err
		}
		return tx.Audit(c.person, "session.register", sess.Name, c.ip, map[string]string{"source": clip(req.Source, 20)})
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if aerr != nil {
		writeErr(w, aerr)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"name": sess.Name, "session_key": key, "person": sess.Person})
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (s *Server) handleHeartbeat(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var req struct {
		Human    bool     `json:"human"`
		MailTurn bool     `json:"mail_turn"` // 메시지로 깨어난 턴이 시작됐다(클라이언트 보고)
		Features []string `json:"features"`  // 있으면 세션의 기능 목록을 덮어쓴다(nil 이면 그대로)
	}
	if !decode(w, r, &req) {
		return
	}
	var unread int
	err := s.db.Update(func(tx *store.Tx) error {
		if err := tx.TouchSession(c.sess.ID, req.Human, req.MailTurn); err != nil {
			return err
		}
		if req.Features != nil {
			if err := tx.SetSessionFeatures(c.sess.ID, store.NormalizeFeatures(req.Features)); err != nil {
				return err
			}
		}
		var err error
		unread, err = tx.UnreadCount(c.sess.Name)
		return err
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"unread": unread})
}

func (s *Server) handleEnd(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	err := s.db.Update(func(tx *store.Tx) error {
		if c.sess.Live() {
			if err := tx.EndSession(c.sess.ID); err != nil {
				return err
			}
			return tx.Audit(c.person, "session.end", c.sess.Name, c.ip, nil)
		}
		return nil
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDirectory(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	type entry struct {
		Name     string `json:"name"`
		Person   string `json:"person"`
		State    string `json:"state"`
		LastSeen string `json:"last_seen"`
	}
	out := []entry{}
	err := s.db.Update(func(tx *store.Tx) error {
		live, err := tx.LiveSessions("", "", "")
		for _, l := range live {
			out = append(out, entry{l.Name, l.Person, l.State, fmtTime(l.LastSeen)})
		}
		return err
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

// ---- 메시지 ----

type sendReq struct {
	To          []string `json:"to"`
	Kind        string   `json:"kind"`
	Subject     string   `json:"subject"`
	Text        string   `json:"text"`
	ReplyTo     string   `json:"reply_to"`
	AckRequired bool     `json:"ack_required"`
	TTLSeconds  *int     `json:"ttl_seconds"`
	DedupKey    string   `json:"dedup_key"`
	MailTurn    bool     `json:"mail_turn"`   // 메시지 턴 발송이라고 클라이언트가 보고(서버 판정과 OR)
	Mention     []string `json:"mention"`     // 방 글의 언급 대상(최대 4, 참여자만). 사람 id 또는 세션 이름
	Attachments []string `json:"attachments"` // POST /v1/attachments 로 올린 첨부 id(최대 4, 같은 세션이 올린 미연결 첨부만)

	skipped []string // 콘솔 답장이 비활성 수신자를 뺀 이름들(응답 skipped 로 나간다). JSON 으로는 받지 않는다
}

type sendResp struct {
	ID       string   `json:"id"`
	ThreadID string   `json:"thread_id"`
	To       []string `json:"to"`
	Queued   []string `json:"queued"`
	AIHop    int      `json:"ai_hop"`
	// Ended 는 수신자 중 이미 종료된 세션 이름이다(Queued 에도 들어 있다). 같은 이름을 승계하는 새 세션이 생기기 전에는 읽는 사람이 없다.
	Ended []string `json:"ended,omitempty"`
	// Skipped 는 콘솔 답장에서 비활성(퇴사) 수신자라 뺀 이름이다.
	Skipped []string `json:"skipped,omitempty"`
	// ConsoleFallback 는 사람 이름만 적었는데 살아 있는 세션이 없어 서버가 `<사람>.console` 로 푼 수신자다.
	ConsoleFallback []string `json:"console_fallback,omitempty"`
	// Room 은 방 글이면 슬러그다(이때 To 는 ["#slug"]). 방 글은 수신 행을 만들지 않는다.
	Room string `json:"room,omitempty"`
	// Mentioned 는 방 글이 깨운(wake=1) 정식 세션 이름이다. 콘솔 수신함으로 돌린 것은 Legacy·ConsoleFallback, 예산 초과는 WakeLimited 로 알린다.
	Mentioned []string `json:"mentioned,omitempty"`
	// WakeSuppressed 는 AI 턴의 글이라 언급을 버렸다는 표시다(원글 작성 세션 하나만 깨운다).
	WakeSuppressed bool `json:"wake_suppressed,omitempty"`
	// WakeLimited 는 방 깨우기 예산(방당 10분 12개)이 차서 수신 행만 저장하고 깨우지 않았다는 표시다.
	WakeLimited bool `json:"wake_limited,omitempty"`
	// Deduped 는 같은 dedup_key 로 이미 저장된 메시지의 재응답(200)일 때 true 다.
	Deduped bool `json:"deduped,omitempty"`
	// Attachments 는 메시지에 단 첨부다(보낸 요청의 attachments 를 되돌려 준다).
	Attachments []attachJSON `json:"attachments,omitempty"`
	// Legacy 는 rooms 기능을 모르는 옛 세션이라 `<사람>.console` 로 바꾼 대상의 원래 이름이다.
	Legacy []string `json:"legacy,omitempty"`
}

const (
	maxSubjectRunes = 120
	maxTextBytes    = 32 << 10
	maxAIHop        = 4
	maxSendBody     = 224 << 10 // POST /v1/messages 본문 상한(text 32KiB 가 전부 이스케이프돼도 6배 + 여유)
	maxDLPLookups   = 64        // DLP 회수 조회는 고유 일치 앞 64개까지만 한다
	maxSendInflight = 2         // 세션당 동시 send 요청 상한
	maxSendPerson   = 4         // 사람당 동시 send 요청 상한
	maxSendTotal    = 32        // 서버 전체 동시 send 요청 상한
	rateWindow      = 10 * time.Minute
	rateLimit       = 20
	personRateLimit = 40

	registerRateWindow = time.Minute
	registerRateLimit  = 30
)

// sendPrep 은 쓰기 트랜잭션 밖에서 미리 계산한 CPU 작업 결과다(DLP 탐지, 정규화, 무해화, 길이 검사).
type sendPrep struct {
	subject       string // 제어문자 제거본
	storedSubject string
	storedText    string
	toks          []string  // DLP 일치(원문·정규화본·저장본, 고유)
	lenErr        *apiError // 길이 상한 위반(DLP 뒤에 보고한다)
}

// prepareSend 는 DB 를 쓰지 않는 CPU 작업을 한다. 정규화(Cf·Cc 제거)를 DLP 보다 먼저 하고,
// DLP 는 원문·정규화본·최종 저장 형태를 모두 검사한다.
func prepareSend(req sendReq) sendPrep {
	p := sendPrep{subject: stripControl(req.Subject)}
	normText := stripBodyControl(stripFormat(req.Text))
	switch {
	case len(req.Text) > maxTextBytes:
		p.lenErr = errf(http.StatusRequestEntityTooLarge, "too_large", "text 는 32KiB 이하여야 한다")
	case utf8.RuneCountInString(p.subject) > maxSubjectRunes:
		p.lenErr = errf(http.StatusBadRequest, "invalid_request", "subject 는 120자 이하여야 한다")
	default:
		p.storedSubject, p.storedText = neutralize(p.subject), neutralize(normText)
		if len(p.storedText) > maxTextBytes {
			p.lenErr = errf(http.StatusRequestEntityTooLarge, "too_large", "무해화한 text 가 32KiB 를 넘는다")
		} else if utf8.RuneCountInString(p.storedSubject) > maxSubjectRunes {
			p.lenErr = errf(http.StatusBadRequest, "invalid_request", "무해화한 subject 가 120자를 넘는다")
		}
	}
	p.toks = findTokens(req.Subject, p.subject, req.Text, normText, p.storedSubject, p.storedText)
	return p
}

// acquireSend 는 동시 send 요청 수(세션 2, 사람 4, 서버 전체 32)를 제한한다. 본문 디코드 전에 잡는다.
func (s *Server) acquireSend(sid int64, person string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sending[sid] >= maxSendInflight || s.sendingPerson[person] >= maxSendPerson || s.sendingTotal >= maxSendTotal {
		return false
	}
	s.sending[sid]++
	s.sendingPerson[person]++
	s.sendingTotal++
	return true
}

func (s *Server) releaseSend(sid int64, person string) {
	s.mu.Lock()
	if s.sending[sid]--; s.sending[sid] <= 0 {
		delete(s.sending, sid)
	}
	if s.sendingPerson[person]--; s.sendingPerson[person] <= 0 {
		delete(s.sendingPerson, person)
	}
	s.sendingTotal--
	s.mu.Unlock()
}

// rejectNoTx 는 트랜잭션 없이 거부 감사를 남긴다. (person, action)별 1분 1행으로 묶고 DB 쓰기는 창마다 한 번뿐이다.
func (s *Server) rejectNoTx(c *reqCtx, action string, detail map[string]any) {
	write, prev := s.rejects.note(c.person+"\x00"+action, s.db.Now())
	if !write {
		return
	}
	if detail == nil {
		detail = map[string]any{}
	}
	if prev > 0 {
		detail["suppressed_prev"] = prev
	}
	_ = s.db.Update(func(tx *store.Tx) error {
		return tx.Audit(c.person, action, c.sess.Name, c.ip, detail)
	})
}

// consoleFallbackOf 는 저장된 메시지에서 폴백으로 풀린 콘솔 수신자를 되살린다(dedup 재응답용).
// reply_to 가 없는 메시지의 `.console` 수신자는 사용자가 직접 적을 수 없으니 반드시 폴백이고, reply_to 가 있으면 원래 답장 경로다.
func consoleFallbackOf(m store.Message) []string {
	if m.ReplyTo != "" {
		return nil
	}
	var out []string
	for _, n := range m.To {
		if consoleRe.MatchString(n) {
			out = append(out, n)
		}
	}
	return out
}

// dedupHit 는 읽기 전용으로 dedup_key 일치를 찾는다. 일치하면 게이트와 무관하게 기존 id 를 돌려준다.
func (s *Server) dedupHit(c *reqCtx, key string) (sendResp, bool, error) {
	var resp sendResp
	hit := false
	err := s.db.View(func(tx *store.Tx) error {
		id, found, err := tx.DedupGet(c.person, key)
		if err != nil || !found {
			return err
		}
		m, ok, err := tx.MessageByID(id)
		if err != nil || !ok {
			return err
		}
		if resp, err = s.existingResp(tx, m); err != nil {
			return err
		}
		hit = true
		return nil
	})
	return resp, hit, err
}

// realTokens 는 일치 목록 중 지금 활성인 실재 토큰만 골라낸다. 활성 토큰 해시 집합은 메모리에 두고,
// 이 프로세스의 토큰 변경(TokenGen)이나 다른 프로세스의 커밋(data_version)이 있으면 다시 적재한다.
func (s *Server) realTokens(toks []string) ([]string, error) {
	var real []string
	err := s.db.View(func(tx *store.Tx) error {
		ver, err := tx.DataVersion()
		if err != nil {
			return err
		}
		gen := s.db.TokenGen()
		s.tc.mu.Lock()
		defer s.tc.mu.Unlock()
		if !s.tc.loaded || s.tc.gen != gen || s.tc.ver != ver {
			set, err := tx.ActiveTokenHashes()
			if err != nil {
				return err
			}
			s.tc.set, s.tc.gen, s.tc.ver, s.tc.loaded = set, gen, ver, true
		}
		for _, t := range toks {
			h := store.HashToken(t)
			if isInviteCode(t) { // 초대 코드는 대기 초대 행으로 확인한다(캐시 없음)
				if ok, err := tx.InvitePending(h); err != nil {
					return err
				} else if ok {
					real = append(real, t)
				}
			} else if s.tc.set[h] {
				real = append(real, t)
			}
		}
		return nil
	})
	return real, err
}

func (s *Server) handleSend(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	sid := c.sess.ID
	// 본문 디코드까지 동시 실행 상한 안에서 한다.
	if !s.acquireSend(sid, c.person) {
		s.rejectNoTx(c, "send.rate_limited", map[string]any{"via": "inflight"})
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "동시 발송 요청이 한도(세션 2, 사람 4, 서버 32)를 넘었다"))
		return
	}
	defer s.releaseSend(sid, c.person)
	var req sendReq
	if !decodeMax(w, r, &req, maxSendBody) {
		return
	}
	s.runSend(w, c, req)
}

// runSend 는 디코드가 끝난 발송 요청을 처리하고 응답을 쓴다(dedup, DLP·한도 게이트, doSend, 깨움).
// 호출자는 acquireSend 를 이미 잡았어야 한다. 세션 API 와 콘솔 답장이 함께 쓴다.
func (s *Server) runSend(w http.ResponseWriter, c *reqCtx, req sendReq) {
	sid := c.sess.ID
	// dedup 일치는 게이트와 무관하게 200 + 기존 id.
	if req.DedupKey != "" {
		resp, hit, err := s.dedupHit(c, req.DedupKey)
		if err != nil {
			internalErr(w, s.cfg.Logger, err)
			return
		}
		if hit {
			if len(req.Attachments) > 0 { // 응답이 유실돼 재시도한 경우: 기존 메시지로 200 을 주고 새로 올린 미연결 첨부는 버린다
				c.discard = nil
				if err := s.db.Update(func(tx *store.Tx) error { s.discardAttachments(tx, c, c.sess, req.Attachments); return nil }); err != nil {
					s.cfg.Logger.Printf("dedup 첨부 정리 실패: %v", err)
				} else {
					s.removeAttachFiles(c.discard)
				}
			}
			resp.Deduped = true
			writeJSON(w, http.StatusOK, resp)
			return
		}
	}
	// 게이트: "저장 성공 + DLP 거부"만 센다(404·409·400 같은 입력 오류는 세지 않는다).
	now := s.db.Now()
	overSess := s.sendSess.get(fmt.Sprint(sid), now) >= rateLimit
	overPerson := s.sendPerson.get(c.person, now) >= personRateLimit
	over := overSess || overPerson
	countDLP := func() {
		s.sendSess.add(fmt.Sprint(sid), now)
		s.sendPerson.add(c.person, now) // 세션 카운터와 무관하게 항상 올린다
	}
	prep := prepareSend(req)
	hasReal := false
	if len(prep.toks) > 0 {
		real, err := s.realTokens(prep.toks[:min(len(prep.toks), maxDLPLookups)])
		if err != nil {
			internalErr(w, s.cfg.Logger, err)
			return
		}
		hasReal = len(real) > 0
		if !hasReal { // 가짜 패턴뿐이면 트랜잭션에 들어가지 않는다
			countDLP()
			s.rejectNoTx(c, "send.dlp_blocked", map[string]any{"matches": len(prep.toks)})
			if over {
				s.rejectNoTx(c, "send.rate_limited", map[string]any{"via": "dlp"})
				writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "발송 시도가 한도를 넘었다(DLP 거부 포함)"))
				return
			}
			writeErr(w, errf(http.StatusUnprocessableEntity, "dlp_blocked", "본문에 baton 토큰 패턴이 있어 거부했다"))
			return
		}
	}
	if over && !hasReal {
		s.rejectNoTx(c, "send.rate_limited", map[string]any{"via": "gate"})
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "발송이 한도(세션 10분 20건, 사람 10분 40건)를 넘었다"))
		return
	}
	var resp sendResp
	var aerr *apiError
	status := http.StatusCreated
	wakeup := false
	c.discard = nil
	err := s.db.Update(func(tx *store.Tx) error {
		c.discard = nil
		resp, status, wakeup, aerr = s.doSend(tx, c, req, prep, over)
		if aerr != nil && aerr.Status >= 500 {
			return aerr // 5xx 는 롤백한다(부분 커밋 후 재시도하면 중복 배달된다)
		}
		return nil // 감사가 필요한 409/422/429 는 커밋한다
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	s.removeAttachFiles(c.discard) // 커밋된 뒤에만 지운다(5xx 롤백이면 위에서 이미 반환했다)
	if aerr == nil && status == http.StatusCreated || (aerr != nil && hasReal && (aerr.Code == "dlp_blocked" || aerr.Code == "rate_limited")) {
		countDLP() // 저장 성공 또는 DLP 거부
	}
	if wakeup { // 메시지(system 포함)가 실제로 저장됐을 때만 대기자를 깨운다
		s.notify.Broadcast()
	}
	if aerr != nil {
		writeErr(w, aerr)
		return
	}
	resp.Skipped = req.skipped
	writeJSON(w, status, resp)
}

// doSend 는 API.md POST /v1/messages 의 서버 처리 순서를 한 트랜잭션에서 수행한다.
func (s *Server) doSend(tx *store.Tx, c *reqCtx, req sendReq, prep sendPrep, overGate bool) (resp sendResp, status int, wakeup bool, aerr *apiError) {
	now := tx.Now()
	bad := func(code, msg string) (sendResp, int, bool, *apiError) {
		return sendResp{}, 0, false, errf(http.StatusBadRequest, code, msg)
	}
	fail := func(e *apiError) (sendResp, int, bool, *apiError) { return sendResp{}, 0, false, e }
	dberr := func(err error) (sendResp, int, bool, *apiError) {
		s.cfg.Logger.Printf("내부 오류: %v", err)
		return fail(errf(http.StatusInternalServerError, "internal", "서버 내부 오류"))
	}

	// 1. 발신자: 토큰 person + session_key 세션. 요청의 from 계열 필드는 읽지 않는다.
	sess, ok, err := tx.SessionByID(c.sess.ID)
	if err != nil {
		return dberr(err)
	}
	if !ok || !sess.Live() {
		return fail(errf(http.StatusGone, "session_ended", "종료된 세션이다. 다시 등록하라"))
	}

	// 형식 검증
	switch req.Kind {
	case "info", "handoff", "question", "reply":
	default:
		return bad("invalid_kind", "kind 는 info|handoff|question|reply 여야 한다")
	}
	if len(req.To) == 0 || len(req.To) > maxRecipients {
		return bad("invalid_recipient", fmt.Sprintf("수신자는 1~%d명이어야 한다", maxRecipients))
	}
	if req.Kind == "reply" && req.ReplyTo == "" {
		return bad("invalid_reply_to", "kind=reply 는 reply_to 가 필요하다")
	}
	if req.Text == "" {
		return bad("invalid_request", "text 가 필요하다")
	}
	if len(req.DedupKey) > 200 {
		return bad("invalid_request", "dedup_key 는 200자 이하여야 한다")
	}
	ttl := store.DefaultTTL
	if req.TTLSeconds != nil {
		if *req.TTLSeconds <= 0 || time.Duration(*req.TTLSeconds)*time.Second > store.MaxTTL {
			return bad("invalid_request", "ttl_seconds 는 1~2592000 이어야 한다")
		}
		ttl = time.Duration(*req.TTLSeconds) * time.Second
	}
	// 방 글: to 가 "#slug" 한 칸이면 방에 쓴다(수신 행 없음, 아무도 깨우지 않는다).
	var room store.Room
	roomPost := false
	for _, x := range req.To {
		if strings.HasPrefix(strings.TrimSpace(x), "#") {
			roomPost = true
		}
	}
	if roomPost {
		if len(req.To) != 1 {
			return bad("room_exclusive", "방(#slug)은 다른 수신자와 섞어 보낼 수 없다")
		}
		if req.AckRequired {
			return bad("room_no_ack", "방 글은 ack_required 를 쓸 수 없다")
		}
		var rerr *apiError
		if room, rerr = roomForPost(tx, c.person, req.To[0]); rerr != nil {
			return fail(rerr)
		}
	}
	threadID := ""
	var roomParent store.Message
	if req.ReplyTo != "" {
		parent, found, err := tx.MessageByID(req.ReplyTo)
		if err != nil {
			return dberr(err)
		}
		if found && parent.Kind == store.KindSystem {
			return bad("cannot_reply_system", "시스템 메시지에는 답장할 수 없다")
		}
		if found && parent.RoomID != 0 && !roomPost {
			// 방 참여자가 아니면 방 글의 존재를 드러내지 않는다(일반 "참여하지 않은 스레드" 오류와 같게 처리한다).
			member, err := tx.IsRoomMember(parent.RoomID, c.person)
			if err != nil {
				return dberr(err)
			}
			found = member
		}
		if found {
			switch {
			case roomPost: // 방 글의 답장은 같은 방이어야 한다(참여는 roomForPost 가 확인했다)
				if parent.RoomID == room.ID {
					threadID = parent.ThreadID
					roomParent = parent
				}
			case parent.RoomID != 0:
				return bad("invalid_reply_to", "방 글에는 to:[\"#slug\"] 로 같은 방에 답장해야 한다")
			default:
				var part bool
				if c.console { // 콘솔 발신자는 사람 단위로 스레드 참여를 본다
					part, err = tx.PersonParticipates(parent.ThreadID, c.person)
				} else {
					part, err = tx.IsParticipant(parent.ThreadID, sess.Name)
				}
				if err != nil {
					return dberr(err)
				}
				if part {
					threadID = parent.ThreadID
				}
			}
		}
		if threadID == "" {
			return bad("invalid_reply_to", "reply_to 는 자신이 참여한 스레드의 기존 메시지 id 여야 한다")
		}
	}

	// 2. 수신자 해석
	var names, fallback []string
	var mention roomMention
	if !roomPost && len(req.Mention) > 0 {
		return bad("invalid_request", "mention 은 방 글에만 쓸 수 있다")
	}
	if roomPost {
		names = []string{}
		var merr *apiError
		if mention, merr = s.resolveMentions(tx, room, sess.Name, req.Mention); merr != nil {
			return fail(merr)
		}
	} else {
		var e *apiError
		names, fallback, e = resolveRecipients(tx, req.To)
		if e != nil {
			return fail(e)
		}
		if threadID == "" { // 콘솔 수신함은 기존 스레드의 답장만 받는다
			for _, n := range req.To { // 사용자가 직접 적은 경우만 막는다(세션 없는 사람 폴백은 resolve 가 붙인다)
				if consoleRe.MatchString(strings.ToLower(strings.TrimSpace(n))) {
					return bad("invalid_recipient", "<사람>.console 은 reply_to 가 있는 답장의 수신자로만 쓸 수 있다")
				}
			}
		}
	}

	// 3. dedup
	if req.DedupKey != "" {
		if id, found, err := tx.DedupGet(c.person, req.DedupKey); err != nil {
			return dberr(err)
		} else if found {
			m, ok, err := tx.MessageByID(id)
			if err != nil {
				return dberr(err)
			}
			if ok {
				s.discardAttachments(tx, c, sess, req.Attachments) // 재시도가 새로 올린 첨부는 쓰이지 않으니 버린다
				existing, err := s.existingResp(tx, m)
				if err != nil {
					return dberr(err)
				}
				existing.Deduped = true
				return existing, http.StatusOK, false, nil
			}
		}
	}

	// 4. DLP(탐지는 prepareSend 에서 끝났다). 회수 조회는 rate·일치 개수와 무관하게 고유 일치 앞 64개까지 한다.
	if len(prep.toks) > 0 {
		wake, aerr, err := s.dlpHit(tx, c, sess, prep.toks, overGate, "send", "본문")
		if err != nil {
			return dberr(err)
		}
		return sendResp{}, 0, wake, aerr
	}

	// 길이 상한(DLP 이후에 보고한다). 계산은 prepareSend 에서 끝났다.
	if prep.lenErr != nil {
		return fail(prep.lenErr)
	}

	// 5. 턴 판정과 hop
	mail := !c.console && (req.MailTurn || !sess.LastWakeAt.IsZero() && sess.LastHumanAt.Before(sess.LastWakeAt))
	origin, newHop := "human", 0
	prevHop, frozen := 0, false
	if threadID != "" {
		prevHop, frozen, _, err = tx.Thread(threadID)
		if err != nil {
			return dberr(err)
		}
	}
	if mail {
		origin, newHop = "mail", prevHop+1
	}
	if newHop > maxAIHop {
		if err := s.auditReject(tx, c.person, "send.hop_cap", threadID, c.ip, map[string]any{"session": sess.Name, "ai_hop": newHop}); err != nil {
			return dberr(err)
		}
		sysInserted := false
		if !frozen { // 거부를 반복해도 system 메시지는 한 번만 보낸다
			if err := tx.SetThread(threadID, prevHop, true); err != nil {
				return dberr(err)
			}
			var parts []string
			if room.ID != 0 { // 방 스레드의 알림은 글을 쓴 세션에게만 간다(방 참여자 전원에게 퍼뜨리지 않는다)
				parts, err = tx.ThreadWriters(threadID)
			} else {
				parts, err = tx.ThreadParticipants(threadID)
			}
			if err != nil {
				return dberr(err)
			}
			text := fmt.Sprintf("스레드 %s 자동 왕복 상한 도달, 사람 확인 필요", threadID)
			if room.ID != 0 {
				// 방 스레드의 알림은 방 타임라인에 system 글 1건(room_id 를 단다)으로 남기고, 수신 행은 현재 방 참여자인 작성 세션에만 건다.
				var notify []string
				for _, p := range parts {
					person, _, _ := strings.Cut(p, ".")
					if member, err := tx.IsRoomMember(room.ID, person); err != nil {
						return dberr(err)
					} else if member {
						notify = append(notify, p)
					}
				}
				if _, err := tx.InsertRoomSystemTo(room.ID, threadID, notify, "자동 왕복 상한", text, prevHop); err != nil {
					return dberr(err)
				}
				sysInserted = len(notify) > 0
			} else {
				for _, p := range parts {
					if _, err := tx.InsertSystem(threadID, p, "자동 왕복 상한", text, prevHop); err != nil {
						return dberr(err)
					}
					sysInserted = true
				}
			}
		}
		return sendResp{}, 0, sysInserted, errf(http.StatusConflict, "hop_cap", "스레드 자동 왕복 상한(4건)에 도달했다. 사람이 확인한 뒤 다음 입력 후 재발송하면 리셋된다")
	}
	// 메시지 턴 세션 상한: 새 스레드(reply_to 없음)로 스레드 hop 상한을 피하는 경로를 막는다.
	if mail {
		since := sess.LastHumanAt
		if since.IsZero() {
			since = sess.Created
		}
		sent, err := tx.CountSentOrigin(sess.ID, since, "mail")
		if err != nil {
			return dberr(err)
		}
		if sent >= maxAIHop {
			if err := s.auditReject(tx, c.person, "send.hop_cap", sess.Name, c.ip, map[string]any{"scope": "session", "sent_since_human": sent}); err != nil {
				return dberr(err)
			}
			return fail(errf(http.StatusConflict, "hop_cap", "메시지로 깨어난 뒤 사람 입력 없이 보낼 수 있는 메시지(4건)를 넘었다. 사람이 확인한 뒤 다음 입력 후 재발송하면 리셋된다"))
		}
	}

	// 방 한도: AI 연속 글 상한(사람 글이면 0 으로 돌아간다)과 방 속도.
	if room.ID != 0 {
		if aerr, serr := s.roomPostGates(tx, c, sess.Name, room, origin == "mail", now); serr != nil {
			return dberr(serr)
		} else if aerr != nil {
			return fail(aerr)
		}
	}

	// 6. 백스톱
	n, err := tx.CountSent(sess.ID, now.Add(-rateWindow))
	if err != nil {
		return dberr(err)
	}
	if n >= rateLimit {
		if err := s.auditReject(tx, c.person, "send.rate_limited", sess.Name, c.ip, map[string]any{"sent": n}); err != nil {
			return dberr(err)
		}
		return fail(errf(http.StatusTooManyRequests, "rate_limited", "세션당 10분 20건 한도를 넘었다"))
	}
	np, err := tx.CountSentByPerson(c.person, now.Add(-rateWindow))
	if err != nil {
		return dberr(err)
	}
	if np >= personRateLimit {
		if err := s.auditReject(tx, c.person, "send.rate_limited", sess.Name, c.ip, map[string]any{"scope": "person", "sent": np}); err != nil {
			return dberr(err)
		}
		return fail(errf(http.StatusTooManyRequests, "rate_limited", "사람당 10분 40건 한도를 넘었다"))
	}

	// 첨부: 수신자 해석을 마친 뒤 저장 전에 검사한다(같은 사람·같은 세션이 올린 미연결 첨부, 기한 전, 개수·합계).
	if mail && len(req.Attachments) > 0 { // 메시지 턴(AI 가 이어 쓰는 턴)에서는 파일을 보내지 못한다
		return fail(errf(http.StatusForbidden, "mail_turn_attach", "메시지 턴에서는 첨부를 보낼 수 없다"))
	}
	links, lerr := s.validateLinks(tx, c, sess, req.Attachments)
	if lerr != nil {
		return fail(lerr)
	}

	// 방 글의 수신 행: 언급(사람 턴 글만)과 원글 작성 세션. AI 턴 글은 언급을 버리고 원글 작성 세션 하나만 깨운다.
	var plan roomWake
	if room.ID != 0 {
		var perr error
		if plan, perr = s.planRoomWake(tx, room, sess, mention, roomParent, mail, now); perr != nil {
			return dberr(perr)
		}
		names = plan.names
	}

	// 7~8. 무해화·저장
	id := store.NewULID(now)
	if threadID == "" {
		threadID = id
	}
	m, err := tx.InsertMessage(store.Message{
		ID: id, ThreadID: threadID, ReplyTo: req.ReplyTo,
		FromPerson: c.person, FromSession: sess.Name, FromSID: sess.ID, To: names,
		Kind: req.Kind, Subject: prep.storedSubject, Text: prep.storedText,
		AckRequired: req.AckRequired, TTLSeconds: int(ttl / time.Second), ExpiresAt: now.Add(ttl),
		DedupKey: req.DedupKey, Origin: origin, AIHop: newHop, CreatedAt: now, RoomID: room.ID, WakeOff: plan.wakeOff,
	})
	if err != nil {
		return dberr(err)
	}
	if len(links) > 0 { // 같은 트랜잭션에서 message_id 를 단다. 행 수가 다르면 롤백한다(5xx).
		ids := make([]string, len(links))
		for i, a := range links {
			ids[i] = a.ID
		}
		if err := tx.LinkAttachments(ids, id, c.person, sess.ID, now.Add(s.cfg.FilesRetention), now); err != nil {
			return dberr(err)
		}
	}
	if s.afterInsertHook != nil {
		if err := s.afterInsertHook(); err != nil {
			return dberr(err)
		}
	}
	if err := tx.SetThread(threadID, newHop, false); err != nil {
		return dberr(err)
	}
	if req.DedupKey != "" {
		if err := tx.DedupPut(c.person, req.DedupKey, id); err != nil {
			return dberr(err)
		}
	}
	detail := map[string]any{
		"from": sess.Name, "to": names, "thread": threadID, "kind": req.Kind, "ai_hop": newHop, "origin": origin,
	}
	if c.console {
		detail["via"] = "console"
	}
	if len(links) > 0 { // 감사에는 개수·크기·종류만 남긴다
		var bytes int64
		kinds := map[string]bool{}
		for _, a := range links {
			bytes += a.Size
			kinds[a.Kind] = true
		}
		detail["attachments"] = map[string]any{"count": len(links), "bytes": bytes, "kinds": sortedKeys(kinds)}
	}
	if room.ID != 0 {
		detail["room"] = room.Slug
		detail["mentions"] = plan.names
		detail["woke"] = plan.woke()
		if plan.suppressed {
			detail["wake_suppressed"] = true
		}
		streak := 0
		if origin == "mail" {
			streak = room.AIStreak + 1
		}
		if err := tx.SetRoomStreak(room.ID, streak); err != nil {
			return dberr(err)
		}
		if err := tx.TouchRoomPost(room.ID); err != nil {
			return dberr(err)
		}
	}
	if err := tx.Audit(c.person, "send", id, c.ip, detail); err != nil {
		return dberr(err)
	}
	if room.ID != 0 { // 방 글은 기본으로 아무도 깨우지 않는다. 깨우는 것은 수신 행(언급·원글 작성 세션)뿐이다.
		q, err := s.queuedOf(tx, plan.woke())
		if err != nil {
			return dberr(err)
		}
		return sendResp{ID: id, ThreadID: threadID, To: []string{"#" + room.Slug}, Queued: q, AIHop: newHop, Room: room.Slug, Attachments: linkJSON(links, now),
				Mentioned: plan.mentioned(), WakeSuppressed: plan.suppressed, WakeLimited: plan.limited, Legacy: plan.legacy, ConsoleFallback: plan.fallback, Ended: mention.ended},
			http.StatusCreated, plan.wakesSession(), nil
	}
	q, err := s.queuedOf(tx, m.To)
	if err != nil {
		return dberr(err)
	}
	return sendResp{ID: id, ThreadID: threadID, To: names, Queued: q, AIHop: newHop, Ended: endedOf(tx, names), ConsoleFallback: fallback, Attachments: linkJSON(links, now)}, http.StatusCreated, true, nil
}

// existingResp 는 이미 저장된 메시지(dedup 재요청)의 발송 응답을 되살린다.
func (s *Server) existingResp(tx *store.Tx, m store.Message) (sendResp, error) {
	resp, err := s.existingRespBase(tx, m)
	if err != nil {
		return resp, err
	}
	by, err := tx.AttachmentsOfMessages([]string{m.ID}) // 원래 연결된 첨부(재시도한 브리지가 개수를 맞춘다)
	resp.Attachments = attachJSONs(by[m.ID], tx.Now())
	return resp, err
}

func (s *Server) existingRespBase(tx *store.Tx, m store.Message) (sendResp, error) {
	if m.RoomID != 0 {
		// 저장된 수신 행에서 되살린다: mentioned 는 깨운(wake=1) 세션만, wake_limited 는 깨우지 않은 세션 행이 있는지.
		// wake_suppressed·legacy·console_fallback 은 저장되지 않아 복원하지 못한다(docs/API.md).
		wakes, err := tx.RecipientWakes(m.ID)
		if err != nil {
			return sendResp{}, err
		}
		var woke []string
		limited := false
		for _, n := range sessionNames(m.To) {
			if wakes[n] {
				woke = append(woke, n)
			} else {
				limited = true
			}
		}
		q, err := s.queuedOf(tx, woke)
		if err != nil {
			return sendResp{}, err
		}
		return sendResp{ID: m.ID, ThreadID: m.ThreadID, To: []string{"#" + m.RoomSlug}, Queued: q, AIHop: m.AIHop, Room: m.RoomSlug, Mentioned: woke, WakeLimited: limited}, nil
	}
	q, err := s.queuedOf(tx, m.To)
	if err != nil {
		return sendResp{}, err
	}
	return sendResp{ID: m.ID, ThreadID: m.ThreadID, To: m.To, Queued: q, AIHop: m.AIHop, Ended: endedOf(tx, m.To), ConsoleFallback: consoleFallbackOf(m)}, nil
}

// endedOf 는 이름을 쥔 세션이 이미 종료된 수신자 이름들이다(없으면 nil). 조회 오류는 안내 필드일 뿐이라 무시한다.
func endedOf(tx *store.Tx, names []string) []string {
	var out []string
	for _, n := range names {
		if holder, ok, err := tx.SessionByName(n); err == nil && ok && !holder.Live() {
			out = append(out, n)
		}
	}
	return out
}

// queuedOf 는 지금 온라인이 아닌 수신자 이름들이다.
func (s *Server) queuedOf(tx *store.Tx, names []string) ([]string, error) {
	q := []string{}
	for _, n := range names {
		holder, ok, err := tx.SessionByName(n)
		if err != nil {
			return nil, err
		}
		if !ok || !holder.Live() || !s.isOnline(holder, tx.Now()) {
			q = append(q, n)
		}
	}
	return q, nil
}

type msgJSON struct {
	ID          string   `json:"id"`
	ThreadID    string   `json:"thread_id"`
	ReplyTo     string   `json:"reply_to,omitempty"`
	From        fromJSON `json:"from"`
	To          []string `json:"to"`
	Kind        string   `json:"kind"`
	Subject     string   `json:"subject"`
	Text        string   `json:"text"`
	AckRequired bool     `json:"ack_required"`
	CreatedAt   string   `json:"created_at"`
	AIHop       int      `json:"ai_hop"`
	ReadVia     string   `json:"read_via,omitempty"` // 사람이 콘솔에서 읽었으면 "console"
	Room        string   `json:"room,omitempty"`     // 방 글이면 슬러그(to 는 ["#slug", ...언급 수신자])
	Seq         int64    `json:"seq,omitempty"`      // 방 글이면 항상 있다(방 기록의 before 페이지네이션 키)
	// Attachments 는 첨부 메타다(읽을 수 있는 응답에만. 비당사자 응답에는 키가 없다).
	Attachments []attachJSON `json:"attachments,omitempty"`
}

type fromJSON struct {
	Person  string `json:"person"`
	Session string `json:"session"`
}

// roomSeq 는 방 글의 seq 다(방 글이 아니면 0 이라 JSON 에서 빠진다).
func roomSeq(m store.Message) int64 {
	if m.RoomID != 0 {
		return m.Seq
	}
	return 0
}

func toMsgJSON(m store.Message, now time.Time) msgJSON {
	to := m.To
	if m.RoomID != 0 {
		to = append([]string{"#" + m.RoomSlug}, m.To...)
	}
	return msgJSON{m.ID, m.ThreadID, m.ReplyTo, fromJSON{m.FromPerson, m.FromSession}, to, m.Kind, m.Subject, m.Text,
		m.AckRequired, fmtTime(m.CreatedAt), m.AIHop, m.ReadVia, m.RoomSlug, roomSeq(m), attachJSONs(m.Attachments, now)}
}

func (s *Server) handleInbox(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	limit := 20
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeErr(w, errf(http.StatusBadRequest, "invalid_request", "limit 은 양의 정수여야 한다"))
			return
		}
		limit = min(n, 100)
	}
	out := []msgJSON{}
	err := s.db.Update(func(tx *store.Tx) error {
		ms, err := tx.InboxSized(c.sess.Name, limit, func(m store.Message) int {
			b, _ := json.Marshal(toMsgJSON(m, tx.Now())) // 실제 응답 인코딩 크기(HTML 이스케이프 포함)
			return len(b) + 1
		})
		if err != nil {
			return err
		}
		ptrs := make([]*store.Message, len(ms))
		for i := range ms {
			ptrs[i] = &ms[i]
		}
		if err := tx.FillAttachments(ptrs); err != nil { // 받을 수 있는 메시지라 첨부 메타도 준다
			return err
		}
		for i := range ms {
			legacyFilesNote(c.sess, &ms[i])
			out = append(out, toMsgJSON(ms[i], tx.Now()))
		}
		return nil
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": out})
}

func (s *Server) handleAck(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	var found, recip, updated, hidden bool
	err := s.db.Update(func(tx *store.Tx) error {
		var err error
		found, recip, updated, err = tx.Ack(id, c.sess.Name)
		if err == nil && found && !recip { // 방 글은 참여자가 아니면 존재를 숨긴다
			var room int64
			if room, err = tx.MessageRoom(id); err == nil && room != 0 {
				member, merr := tx.IsRoomMember(room, c.person)
				hidden, err = !member, merr
			}
		}
		if err == nil && updated {
			err = tx.Audit(c.person, "ack", id, c.ip, nil)
		}
		return err
	})
	switch {
	case err != nil:
		internalErr(w, s.cfg.Logger, err)
	case !found:
		writeErr(w, errf(http.StatusNotFound, "not_found", "없는 메시지"))
	case !recip && hidden:
		writeErr(w, errf(http.StatusNotFound, "not_found", "없는 메시지"))
	case !recip:
		writeErr(w, errf(http.StatusForbidden, "forbidden", "수신자만 ack 할 수 있다"))
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

type recJSON struct {
	Session     string `json:"session"`
	DeliveredAt string `json:"delivered_at"`
	AckedAt     string `json:"acked_at"`
}

// detailJSON 은 inbox 항목에 수신자별 상태를 더한 메시지 객체다(GET /v1/messages/{id}, 스레드 공용).
type detailJSON struct {
	msgJSON
	Recipients []recJSON `json:"recipients"`
}

func detailOf(tx *store.Tx, m store.Message) (detailJSON, error) {
	d := detailJSON{msgJSON: toMsgJSON(m, tx.Now()), Recipients: []recJSON{}}
	rs, err := tx.Recipients(m.ID)
	for _, rc := range rs {
		d.Recipients = append(d.Recipients, recJSON{rc.Session, fmtTime(rc.DeliveredAt), fmtTime(rc.AckedAt)})
	}
	return d, err
}

// handleGetMessage 는 발신·수신 세션만 볼 수 있고 delivered_at 을 기록하지 않는다. 그 밖은 404.
func (s *Server) handleGetMessage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	var out detailJSON
	found := false
	err := s.db.View(func(tx *store.Tx) error {
		m, ok, err := tx.MessageByID(id)
		if err != nil || !ok || !tx.CanRead(m, c.sess.Name) {
			return err
		}
		found = true
		if err := tx.FillAttachments([]*store.Message{&m}); err != nil {
			return err
		}
		legacyFilesNote(c.sess, &m)
		out, err = detailOf(tx, m)
		return err
	})
	switch {
	case err != nil:
		internalErr(w, s.cfg.Logger, err)
	case !found:
		writeErr(w, errf(http.StatusNotFound, "not_found", "없는 메시지"))
	default:
		writeJSON(w, http.StatusOK, out)
	}
}

func (s *Server) handleThread(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	tid := r.PathValue("thread_id")
	out := []detailJSON{}
	var aerr *apiError
	err := s.db.View(func(tx *store.Tx) error {
		ms, err := tx.ThreadMessages(tid)
		if err != nil {
			return err
		}
		if len(ms) == 0 {
			aerr = errf(http.StatusNotFound, "not_found", "없는 스레드")
			return nil
		}
		part, err := tx.IsParticipant(tid, c.sess.Name)
		if err != nil {
			return err
		}
		if !part {
			if ms[0].RoomID != 0 { // 방 스레드는 비참여자에게 존재를 숨긴다
				aerr = errf(http.StatusNotFound, "not_found", "없는 스레드")
				return nil
			}
			aerr = errf(http.StatusForbidden, "forbidden", "스레드 참여자만 볼 수 있다")
			return nil
		}
		for _, m := range ms {
			if !tx.CanRead(m, c.sess.Name) {
				m.Text = "" // 같은 스레드의 남끼리 주고받은 메시지는 본문을 주지 않는다(봉투만, 첨부 메타도 없다)
			} else {
				if err := tx.FillAttachments([]*store.Message{&m}); err != nil {
					return err
				}
				legacyFilesNote(c.sess, &m)
			}
			d, err := detailOf(tx, m)
			if err != nil {
				return err
			}
			out = append(out, d)
		}
		return nil
	})
	switch {
	case err != nil:
		internalErr(w, s.cfg.Logger, err)
	case aerr != nil:
		writeErr(w, aerr)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"thread_id": tid, "messages": out})
	}
}

// ---- long-poll ----

// authRecheck 는 /wait 대기 중 토큰 회수·세션 종료를 확인하는 주기다.
const authRecheck = 5 * time.Second

type waitState struct {
	wake    bool
	count   int
	cursor  int64
	delay   time.Duration
	revoked bool
	gone    bool
}

// handleWait 는 최대 WaitMax 동안 새 메시지를 기다린다. 세션당 wake 는 WakeMerge 에 한 번으로 합치고,
// 서버가 가진 wake_cursor 보다 새 미통지 메시지만 깨운다(같은 메시지로 두 번 깨우지 않는다).
// 쿼리의 cursor 는 서버 값이 정본이라 참고하지 않는다.
func (s *Server) handleWait(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	sid := c.sess.ID
	// 같은 세션에 새 /wait 가 오면 기존 대기자는 즉시 wake=false 로 끝난다(죽은 연결이 wake 를 가져가지 못하게).
	// 서버 ReadTimeout 은 요청 읽기용이다. 오래 붙잡는 long-poll 응답에는 적용하지 않는다.
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	me := s.addWaiter(sid)
	defer s.removeWaiter(sid, me)

	if err := s.db.Update(func(tx *store.Tx) error { return tx.TouchSession(sid, false, false) }); err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	deadline := time.NewTimer(s.cfg.WaitMax)
	defer deadline.Stop()
	tick := time.NewTicker(authRecheck)
	defer tick.Stop()

	for {
		ch := s.notify.Chan() // 상태를 읽기 전에 받아 둬서 깨움을 놓치지 않는다
		var st waitState
		// 재검증과 대기 판정은 읽기 전용이다. 쓰기는 wake 를 확정할 때(SetWake)만 한다.
		var maxSeq int64
		err := s.db.View(func(tx *store.Tx) error {
			cur, ok, err := tx.SessionByID(sid)
			if err != nil {
				return err
			}
			if !ok || !cur.Live() {
				st.gone = true
				return nil
			}
			if _, valid, err := tx.LookupToken(c.tokenHash); err != nil {
				return err
			} else if !valid {
				st.revoked = true
				return nil
			}
			st.cursor = cur.WakeCursor
			count, mx, err := tx.PendingWake(cur.Name, cur.WakeCursor)
			if err != nil || count == 0 {
				return err
			}
			if gap := tx.Now().Sub(cur.LastNotifiedAt); !cur.LastNotifiedAt.IsZero() && gap < s.cfg.WakeMerge {
				st.delay = s.cfg.WakeMerge - gap
				return nil
			}
			st.count, maxSeq = count, mx
			st.wake = true // 후보. 아래 Update 에서 커서 CAS 로 확정한다.
			return nil
		})
		if err == nil && st.wake {
			if s.beforeSetWakeHook != nil {
				s.beforeSetWakeHook()
			}
			st.wake = false
			superseded := false
			err = s.db.Update(func(tx *store.Tx) error {
				// 대기자 등록부를 잠근 채 자신이 현재 대기자인지 확인한 뒤에만 기록한다(밀려났으면 기록 없음).
				s.mu.Lock()
				defer s.mu.Unlock()
				if s.waiters[sid] != me {
					superseded = true
					return nil
				}
				okSet, err := tx.SetWake(sid, st.cursor, maxSeq)
				if err == nil && okSet {
					st.wake, st.cursor = true, maxSeq
				}
				return err
			})
			if err == nil && superseded {
				writeJSON(w, http.StatusOK, map[string]any{"wake": false, "cursor": st.cursor})
				return
			}
		}
		switch {
		case err != nil:
			if r.Context().Err() == nil {
				internalErr(w, s.cfg.Logger, err)
			}
			return
		case st.revoked:
			writeErr(w, errf(http.StatusUnauthorized, "unauthorized", "토큰이 회수됐다"))
			return
		case st.gone:
			writeErr(w, errf(http.StatusGone, "session_ended", "종료된 세션이다. 다시 등록하라"))
			return
		case st.wake:
			writeJSON(w, http.StatusOK, map[string]any{"wake": true, "cursor": st.cursor, "count": st.count})
			return
		}
		var delayC <-chan time.Time
		if st.delay > 0 {
			delayC = time.After(st.delay)
		}
		select {
		case <-ch:
		case <-delayC:
		case <-me.superseded:
			writeJSON(w, http.StatusOK, map[string]any{"wake": false, "cursor": st.cursor})
			return
		case <-tick.C:
		case <-deadline.C:
			writeJSON(w, http.StatusOK, map[string]any{"wake": false, "cursor": st.cursor})
			return
		case <-r.Context().Done():
			return
		}
	}
}
