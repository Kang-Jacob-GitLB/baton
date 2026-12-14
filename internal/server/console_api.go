package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"baton/internal/store"
)

const (
	consoleDefaultLimit = 50
	consoleMaxLimit     = 200
	summaryDefaultDays  = 7
	summaryMaxDays      = 90
)

// listParams 는 before·limit 쿼리를 읽는다. 잘못되면 400 을 쓰고 ok=false.
func listParams(w http.ResponseWriter, r *http.Request) (before int64, limit int, ok bool) {
	q := r.URL.Query()
	limit = consoleDefaultLimit
	if v := q.Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeErr(w, errf(http.StatusBadRequest, "invalid_request", "before 는 0 이상의 정수여야 한다"))
			return 0, 0, false
		}
		before = n
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeErr(w, errf(http.StatusBadRequest, "invalid_request", "limit 은 양의 정수여야 한다"))
			return 0, 0, false
		}
		limit = min(n, consoleMaxLimit)
	}
	return before, limit, true
}

// envelopePage 는 limit+1 건을 읽은 결과를 한 쪽으로 자르고 next_before 를 정한다.
func envelopePage(es []store.Envelope, limit int, now time.Time) map[string]any {
	next := int64(0)
	if len(es) > limit {
		es = es[:limit]
		next = es[len(es)-1].Seq
	}
	out := make([]consoleEnvelope, 0, len(es))
	for _, e := range es {
		out = append(out, envelopeOf(e, now))
	}
	return map[string]any{"messages": out, "next_before": next}
}

// daysParam 은 days 쿼리(1~90)를 읽는다. 잘못되면 400 을 쓰고 ok=false.
func daysParam(w http.ResponseWriter, r *http.Request, def int) (days int, ok bool) {
	days = def
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > summaryMaxDays {
			writeErr(w, errf(http.StatusBadRequest, "invalid_request", "days 는 1~90 이어야 한다"))
			return 0, false
		}
		days = n
	}
	return days, true
}

const (
	maxSessionQueryRunes = 64
	// stateScanBatch·stateScanMax 는 state 필터로 걸러 읽을 때 한 번에 읽는 봉투 수와 한 요청이 훑는 상한이다.
	stateScanBatch = 200
	stateScanMax   = 2000
)

func (s *Server) handleConsoleTeam(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	before, limit, ok := listParams(w, r)
	if !ok {
		return
	}
	filter := r.URL.Query().Get("person")
	if filter != "" && !store.PersonIDRe.MatchString(filter) {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "person 형식이 잘못됐다"))
		return
	}
	state := r.URL.Query().Get("state")
	if _, known := stateRank[state]; state != "" && !known && state != stExpired && state != stRejected {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "state 는 pending|delivered|read|acked|expired|rejected 여야 한다"))
		return
	}
	q := r.URL.Query().Get("q")
	if utf8.RuneCountInString(q) > maxSessionQueryRunes {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "q 는 64자 이하여야 한다"))
		return
	}
	if q != "" || state != "" { // 무거운 조회는 사람당 동시 1건
		if !s.consoleRL.heavy.acquire(c.person) {
			writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "무거운 조회는 한 번에 하나만 할 수 있다. 앞 요청이 끝나면 다시 시도하라"))
			return
		}
		defer s.consoleRL.heavy.release(c.person)
		if s.heavyHook != nil {
			s.heavyHook()
		}
	}
	var page map[string]any
	err := s.db.View(func(tx *store.Tx) error {
		if state == "" {
			es, err := tx.TeamEnvelopes(c.person, before, limit+1, filter, q)
			page = envelopePage(es, limit, tx.Now())
			return err
		}
		// 메시지 요약 상태는 수신 행에서 계산하므로 SQL 로 거를 수 없다. 배치로 읽어 limit+1 건이 모이거나 상한까지 훑는다.
		var match []store.Envelope
		scanned, cursor, more := 0, before, true
		for more && len(match) <= limit && scanned < stateScanMax {
			es, err := tx.TeamEnvelopes(c.person, cursor, stateScanBatch, filter, q)
			if err != nil {
				return err
			}
			more = len(es) == stateScanBatch
			for _, e := range es {
				scanned++
				cursor = e.Seq
				if envelopeOf(e, tx.Now()).State == state {
					match = append(match, e)
				}
			}
		}
		page = envelopePage(match, limit, tx.Now())
		if len(match) <= limit && more { // 상한에서 멈췄다: 훑은 곳 다음부터 이어 읽게 한다
			page["next_before"] = cursor
		}
		return nil
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// handleConsoleChanges 는 GET /console/api/changes 다. 이 사람에게 보이는 최근 메시지·수신 상태·세션 수를 요약한 cursor 한 값만 준다.
// 콘솔이 값이 바뀔 때만 실제 데이터를 다시 받게 하는 폴링용이다. 읽기 전용이라 읽음 표시도 감사도 남기지 않는다.
func (s *Server) handleConsoleChanges(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var cur string
	err := s.db.View(func(tx *store.Tx) (err error) {
		cur, err = tx.ChangeCursor(c.person)
		if err != nil {
			return err
		}
		// 세션 목록에 보이는 값(상태·대기 여부)이 바뀌면 cursor 도 바뀐다. 대기자는 메모리에만 있어 여기서 섞는다.
		live, err := tx.LiveSessions("", "", "")
		if err != nil {
			return err
		}
		now := tx.Now()
		h := sha256.New()
		h.Write([]byte(cur))
		for _, l := range live {
			fmt.Fprintf(h, "|%d:%s", l.ID, s.sessionStatus(l, now))
		}
		// 러너 캐릭터를 바꾸면 cursor 도 바뀐다(사람 id 순).
		runners, err := tx.Runners()
		if err != nil {
			return err
		}
		ids := make([]string, 0, len(runners))
		for id := range runners {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			fmt.Fprintf(h, "|r:%s=%d", id, runners[id])
		}
		cur = hex.EncodeToString(h.Sum(nil)[:8])
		return nil
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"cursor": cur})
}

// sessionStatus 는 서버가 아는 값만으로 세션 상태를 정한다.
// waiting=/wait 로 메시지를 기다리는 중, working=최근(onlineWindow) 신호가 있는데 대기 중이 아님(작업 중), quiet=최근 신호 없음.
func (s *Server) sessionStatus(l store.Session, now time.Time) string {
	s.mu.Lock()
	_, waiting := s.waiters[l.ID]
	s.mu.Unlock()
	switch {
	case waiting:
		return "waiting"
	case l.State != "idle" && now.Sub(l.LastSeen) < onlineWindow:
		return "working"
	}
	return "quiet"
}

// handleConsoleSessions 는 GET /console/api/team/sessions 다. /v1/directory 와 같은 범위(살아 있는 세션의 이름·사람·상태·시각)만 준다.
// 세션 키·claude 세션 id·cwd·본문은 주지 않는다. 읽기 전용이라 감사를 남기지 않는다.
func (s *Server) handleConsoleSessions(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	type entry struct {
		Name     string `json:"name"`
		Person   string `json:"person"`
		Status   string `json:"status"`
		State    string `json:"state"`
		Created  string `json:"created"`
		LastSeen string `json:"last_seen"`
	}
	out := []entry{}
	err := s.db.View(func(tx *store.Tx) error {
		live, err := tx.LiveSessions("", "", "")
		if err != nil {
			return err
		}
		now := tx.Now()
		for _, l := range live {
			out = append(out, entry{l.Name, l.Person, s.sessionStatus(l, now), l.State, fmtTime(l.Created), fmtTime(l.LastSeen)})
		}
		return nil
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

func (s *Server) handleConsoleMine(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	before, limit, ok := listParams(w, r)
	if !ok {
		return
	}
	box := r.URL.Query().Get("box")
	if box != "" && box != "in" && box != "out" {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "box 는 in|out 이어야 한다"))
		return
	}
	var page map[string]any
	err := s.db.View(func(tx *store.Tx) error {
		es, err := tx.MyEnvelopes(c.person, box == "out", before, limit+1)
		page = envelopePage(es, limit, tx.Now())
		return err
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

type personSummary struct {
	Person       string `json:"person"`
	Sent         int    `json:"sent"`
	Received     int    `json:"received"`
	Pending      int    `json:"pending"`
	Delivered    int    `json:"delivered"`
	Read         int    `json:"read"`
	Acked        int    `json:"acked"`
	Expired      int    `json:"expired"`
	Rejected     int    `json:"rejected"`
	LiveSessions int    `json:"live_sessions"`
}

func (s *Server) handleConsoleSummary(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	days, ok := daysParam(w, r, summaryDefaultDays)
	if !ok {
		return
	}
	out := []personSummary{}
	err := s.db.View(func(tx *store.Tx) error {
		now := tx.Now()
		d, err := tx.SummaryRows(now.Add(-time.Duration(days) * 24 * time.Hour))
		if err != nil {
			return err
		}
		live, err := tx.LiveSessions("", "", "")
		if err != nil {
			return err
		}
		liveN := map[string]int{}
		for _, l := range live {
			liveN[l.Person]++
		}
		idx := map[string]int{}
		for _, p := range d.People {
			idx[p] = len(out)
			out = append(out, personSummary{Person: p, Sent: d.Sent[p], LiveSessions: liveN[p]})
		}
		for _, rr := range d.Recv {
			i, ok := idx[rr.Person]
			if !ok {
				continue
			}
			ps := &out[i]
			ps.Received++
			switch consoleState(rr.DeliveredAt, rr.ReadAt, rr.AckedAt, rr.DLQReason, rr.ExpiresAt, now, rr.AckRequired) {
			case stAcked:
				ps.Acked++
			case stRejected:
				ps.Rejected++
			case stExpired:
				ps.Expired++
			case stRead:
				ps.Read++
			case stDelivered:
				ps.Delivered++
			default:
				ps.Pending++
			}
		}
		return nil
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "people": out})
}

// heavyGate 는 사람당 동시 1건으로 제한한다(무거운 조회용).
type heavyGate struct {
	mu   sync.Mutex
	busy map[string]bool
}

func (g *heavyGate) acquire(person string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.busy[person] {
		return false
	}
	if g.busy == nil {
		g.busy = map[string]bool{}
	}
	g.busy[person] = true
	return true
}

func (g *heavyGate) release(person string) {
	g.mu.Lock()
	delete(g.busy, person)
	g.mu.Unlock()
}

// handleConsoleEnvelope 는 봉투(본문 text 제외)를 준다. 읽음 표시도 감사도 남기지 않는 부작용 없는 조회라 폴링에 쓴다.
// 볼 수 없는 메시지(남의 system 글·비공개 방 비참여)는 없는 것으로 친다.
func (s *Server) handleConsoleEnvelope(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var item consoleEnvelope
	found := false
	err := s.db.View(func(tx *store.Tx) error {
		e, ok, err := tx.EnvelopeByID(r.PathValue("id"), c.person)
		if err != nil || !ok {
			return err
		}
		found, item = true, envelopeOf(e, tx.Now())
		return nil
	})
	switch {
	case err != nil:
		internalErr(w, s.cfg.Logger, err)
	case !found:
		writeErr(w, errf(http.StatusNotFound, "not_found", "없는 메시지"))
	default:
		writeJSON(w, http.StatusOK, item)
	}
}

// handleConsoleMessage 는 볼 수 있는 메시지의 본문·첨부를 준다(본문 전원 공개). 남의 system 글·비공개 방 비참여·없는 id 는 404 다.
// 당사자(수신자)가 열었을 때만 읽음을 기록하고 감사를 남긴다. 비당사자의 열람은 읽음·배달·wake·감사 어느 것도 바꾸지 않는다.
func (s *Server) handleConsoleMessage(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	var item any
	var aerr *apiError
	err := s.db.Update(func(tx *store.Tx) error {
		if aerr = adminNoMail(tx, c.person); aerr != nil {
			return nil
		}
		e, ok, err := tx.EnvelopeByID(id, c.person)
		if err != nil {
			return err
		}
		if !ok {
			aerr = errf(http.StatusNotFound, "not_found", "없는 메시지")
			return nil
		}
		if !e.Party {
			item = consoleItem(e, tx.Now())
			return nil
		}
		n := 0 // 내가 보낸 메시지는 수신자이기도 해도 읽음으로 표시하지 않는다(보낸 사람 본인의 열람은 수신 확인이 아니다)
		if e.FromPerson != c.person {
			if n, err = tx.MarkReadByPerson(id, c.person, "console"); err != nil {
				return err
			}
		}
		if err := tx.Audit(c.person, "console.read", id, c.ip, map[string]bool{"marked": n > 0}); err != nil {
			return err
		}
		if n > 0 { // 기록 후의 상태를 돌려준다
			if e, _, err = tx.EnvelopeByID(id, c.person); err != nil {
				return err
			}
		}
		item = consoleItem(e, tx.Now())
		return nil
	})
	switch {
	case err != nil:
		internalErr(w, s.cfg.Logger, err)
	case aerr != nil:
		writeErr(w, aerr)
	default:
		writeJSON(w, http.StatusOK, item)
	}
}

// handleConsoleThread 는 스레드의 볼 수 있는 글을 본문 포함으로 준다(참여 여부와 무관, 부작용 없음). 볼 수 있는 글이 하나도 없으면 404 다
// (남의 system 글만 든 스레드·비공개 방 비참여 포함). 읽음 처리는 참여자만 하는 별도 호출(POST /threads/{tid}/read)이다.
func (s *Server) handleConsoleThread(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	tid := r.PathValue("tid")
	var items []any
	var aerr *apiError
	err := s.db.View(func(tx *store.Tx) error {
		if aerr = adminNoMail(tx, c.person); aerr != nil {
			return nil
		}
		es, err := tx.ThreadEnvelopes(tid, c.person)
		if err != nil {
			return err
		}
		if len(es) == 0 {
			aerr = errf(http.StatusNotFound, "not_found", "없는 스레드")
			return nil
		}
		items = make([]any, 0, len(es))
		for _, e := range es {
			items = append(items, consoleItem(e, tx.Now()))
		}
		return nil
	})
	switch {
	case err != nil:
		internalErr(w, s.cfg.Logger, err)
	case aerr != nil:
		writeErr(w, aerr)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"thread_id": tid, "messages": items})
	}
}

// handleConsoleReply 는 사람의 콘솔 답장이다. 발신자는 `<사람>.console` 가짜 세션이고 기존 발송 경로(runSend)를 그대로 탄다.
func (s *Server) handleConsoleReply(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	var body struct {
		Text        string `json:"text"`
		AckRequired bool   `json:"ack_required"`
	}
	if !decodeMax(w, r, &body, maxSendBody) {
		return
	}
	var req sendReq
	var sess store.Session
	var aerr *apiError
	err := s.db.Update(func(tx *store.Tx) error {
		if aerr = adminNoMail(tx, c.person); aerr != nil {
			return nil
		}
		parent, ok, err := tx.MessageByID(id)
		if err != nil {
			return err
		}
		if !ok {
			aerr = errf(http.StatusNotFound, "not_found", "없는 메시지")
			return nil
		}
		part, err := tx.PersonParticipates(parent.ThreadID, c.person)
		if err != nil {
			return err
		}
		if !part {
			if parent.RoomID != 0 { // 방 글은 비참여자에게 존재를 숨긴다
				aerr = errf(http.StatusNotFound, "not_found", "없는 메시지")
				return nil
			}
			aerr = errf(http.StatusForbidden, "not_participant", "참여하지 않은 스레드다")
			return nil
		}
		if parent.FromSID == 0 {
			aerr = errf(http.StatusBadRequest, "cannot_reply_system", "시스템 메시지에는 답장할 수 없다")
			return nil
		}
		if parent.RoomID != 0 { // 방 글의 답장은 같은 방에 쓴다(발송 경로가 방 참여·보관을 판정한다)
			req = sendReq{To: []string{"#" + parent.RoomSlug}, Kind: "reply", Subject: replySubject(parent.Subject), Text: body.Text, ReplyTo: id}
			sess, err = tx.EnsureConsoleSession(c.person)
			return err
		}
		var to []string
		if parent.FromPerson != c.person {
			to = []string{parent.FromSession}
		} else {
			for _, n := range parent.To {
				if p, _, _ := strings.Cut(n, "."); p != c.person {
					to = append(to, n)
				}
			}
		}
		if len(to) == 0 {
			aerr = errf(http.StatusBadRequest, "no_recipient", "답장할 수신자가 없다")
			return nil
		}
		// 비활성(퇴사) 사람은 빼고 보낸다. 전원이 비활성이면 404 person_disabled.
		var live, skipped []string
		for _, n := range to {
			p, _, _ := strings.Cut(n, ".")
			if dis, err := tx.PersonDisabled(p); err != nil {
				return err
			} else if dis {
				skipped = append(skipped, n)
			} else {
				live = append(live, n)
			}
		}
		if len(live) == 0 {
			aerr = errf(http.StatusNotFound, "person_disabled", "퇴사·비활성 사람에게는 보낼 수 없다")
			return nil
		}
		to = live
		req = sendReq{To: to, Kind: "reply", Subject: replySubject(parent.Subject), Text: body.Text, ReplyTo: id, AckRequired: body.AckRequired, skipped: skipped}
		sess, err = tx.EnsureConsoleSession(c.person)
		return err
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if aerr != nil {
		writeErr(w, aerr)
		return
	}
	sc := &reqCtx{person: c.person, tokenHash: c.tokenHash, ip: c.ip, sess: sess, console: true, cs: c.cs}
	if !s.acquireSend(sess.ID, c.person) {
		s.rejectNoTx(sc, "send.rate_limited", map[string]any{"via": "inflight"})
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "동시 발송 요청이 한도를 넘었다"))
		return
	}
	defer s.releaseSend(sess.ID, c.person)
	s.runSend(w, sc, req)
}

// adminNoMail 은 관리자 계정의 콘솔 메시지 답장·ack 를 막는다(관리자는 운영 전용이다). 관리자가 아니면 nil 이다.
// 조회 오류는 error 로 올리지 못하므로 안전 쪽(거부)으로 500 을 돌려준다.
func adminNoMail(tx *store.Tx, person string) *apiError {
	admin, err := tx.PersonAdmin(person)
	switch {
	case err != nil:
		return errf(http.StatusInternalServerError, "internal", "관리자 확인 실패")
	case admin:
		return errf(http.StatusForbidden, "admin_no_mail", "관리자 계정은 콘솔에서 메시지에 답장·ack 할 수 없다")
	}
	return nil
}

// replySubject 는 답장 제목("Re: "+원제목)을 만든다. 저장된 원제목은 이미 무해화돼 있고 발송 경로가 다시 무해화하므로
// (표지 ‹‹‹ 가 또 붙는다) 무해화한 결과가 120자를 넘지 않을 때까지 뒤를 자른다.
func replySubject(parent string) string {
	subject := parent
	if !strings.HasPrefix(subject, "Re: ") {
		subject = "Re: " + subject
	}
	rs := []rune(subject)
	for len(rs) > 0 && (len(rs) > maxSubjectRunes ||
		utf8.RuneCountInString(neutralize(stripControl(string(rs)))) > maxSubjectRunes) {
		rs = rs[:len(rs)-1]
	}
	return string(rs)
}

func (s *Server) handleConsoleAck(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id := r.PathValue("id")
	var found, recip bool
	var aerr *apiError
	err := s.db.Update(func(tx *store.Tx) error {
		if aerr = adminNoMail(tx, c.person); aerr != nil {
			return nil
		}
		var updated bool
		var err error
		found, recip, updated, err = tx.AckByPerson(id, c.person)
		if err == nil && updated {
			err = tx.Audit(c.person, "ack", id, c.ip, map[string]string{"via": "console"})
		}
		return err
	})
	switch {
	case err != nil:
		internalErr(w, s.cfg.Logger, err)
	case aerr != nil:
		writeErr(w, aerr)
	case !found:
		writeErr(w, errf(http.StatusNotFound, "not_found", "없는 메시지"))
	case !recip:
		writeErr(w, errf(http.StatusForbidden, "not_recipient", "수신자만 ack 할 수 있다"))
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
