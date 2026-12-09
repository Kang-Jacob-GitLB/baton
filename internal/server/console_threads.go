package server

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"baton/internal/store"
)

const (
	threadListMax      = 100
	threadPreviewRunes = 120
)

type threadLastJSON struct {
	ID          string   `json:"id"`
	Seq         int64    `json:"seq"`
	From        fromJSON `json:"from"`
	CreatedAt   string   `json:"created_at"`
	Kind        string   `json:"kind"`
	AckRequired bool     `json:"ack_required"`
	State       string   `json:"state"`
	Preview     *string  `json:"preview"` // 마지막 글 본문 앞부분(본문 전원 공개)
}

type threadSummaryJSON struct {
	ThreadID     string         `json:"thread_id"`
	Subject      string         `json:"subject"`
	Participants []string       `json:"participants"`
	Count        int            `json:"count"`
	Unread       int            `json:"unread"`
	Frozen       bool           `json:"frozen"`
	Last         threadLastJSON `json:"last"`
}

// previewOf 는 본문 첫 줄(비어 있지 않은 첫 줄)을 120자 이내로 자른 것이다.
func previewOf(text string) string {
	for _, ln := range strings.Split(text, "\n") {
		if ln = strings.TrimSpace(ln); ln != "" {
			if utf8.RuneCountInString(ln) > threadPreviewRunes {
				ln = string([]rune(ln)[:threadPreviewRunes-1]) + "…"
			}
			return ln
		}
	}
	return ""
}

func threadsParams(w http.ResponseWriter, r *http.Request) (before int64, limit int, ok bool) {
	before, limit, ok = listParams(w, r)
	if ok && limit > threadListMax {
		limit = threadListMax
	}
	return
}

func (s *Server) writeThreads(w http.ResponseWriter, c *reqCtx, mine bool, box, filter, q string, before int64, limit int) {
	var sums []store.ThreadSummary
	var now = s.db.Now()
	var aerr *apiError
	err := s.db.View(func(tx *store.Tx) (err error) {
		now = tx.Now()
		if aerr = adminNoMail(tx, c.person); aerr != nil { // 관리자 계정은 본문(미리보기)을 볼 수 없다
			return nil
		}
		sums, err = tx.ThreadSummaries(c.person, mine, box, filter, q, before, limit+1)
		return
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if aerr != nil {
		writeErr(w, aerr)
		return
	}
	next := int64(0)
	if len(sums) > limit {
		sums = sums[:limit]
		next = sums[len(sums)-1].Last.Seq
	}
	out := make([]threadSummaryJSON, 0, len(sums))
	for _, t := range sums {
		var states []string
		for _, r := range t.LastRecv {
			states = append(states, consoleState(r.DeliveredAt, r.ReadAt, r.AckedAt, r.DLQReason, t.Last.ExpiresAt, now, t.Last.AckRequired))
		}
		l := threadLastJSON{ID: t.Last.ID, Seq: t.Last.Seq, From: fromJSON{t.Last.FromPerson, t.Last.FromSession},
			CreatedAt: fmtTime(t.Last.CreatedAt), Kind: t.Last.Kind, AckRequired: t.Last.AckRequired, State: messageState(states)}
		p := previewOf(t.Last.Text)
		l.Preview = &p
		parts := t.Participants
		if parts == nil {
			parts = []string{}
		}
		out = append(out, threadSummaryJSON{t.ThreadID, t.Subject, parts, t.Count, t.Unread, t.Frozen, l})
	}
	writeJSON(w, http.StatusOK, map[string]any{"threads": out, "next_before": next})
}

// handleConsoleMineThreads 는 GET /console/api/mine/threads?box=in|out|all 이다. 내가 당사자인 스레드(방 글 제외)를 마지막 글 순으로 준다.
func (s *Server) handleConsoleMineThreads(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	before, limit, ok := threadsParams(w, r)
	if !ok {
		return
	}
	box := r.URL.Query().Get("box")
	if box != "" && box != "in" && box != "out" && box != "all" {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "box 는 in|out|all 이어야 한다"))
		return
	}
	s.writeThreads(w, c, true, box, "", "", before, limit)
}

// handleConsoleTeamThreads 는 GET /console/api/team/threads?person=&q= 이다. 팀 목록과 같은 가시 범위(제목·참여자는 공개, 미리보기 포함 본문 전원 공개).
func (s *Server) handleConsoleTeamThreads(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	before, limit, ok := threadsParams(w, r)
	if !ok {
		return
	}
	filter := r.URL.Query().Get("person")
	if filter != "" && !store.PersonIDRe.MatchString(filter) {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "person 형식이 잘못됐다"))
		return
	}
	q := r.URL.Query().Get("q")
	if utf8.RuneCountInString(q) > maxSessionQueryRunes {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "q 는 64자 이하여야 한다"))
		return
	}
	// 스레드 목록은 q 가 없어도 무거운 조회로 친다(사람당 동시 1건).
	if !s.consoleRL.heavy.acquire(c.person) {
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "무거운 조회는 한 번에 하나만 할 수 있다. 앞 요청이 끝나면 다시 시도하라"))
		return
	}
	defer s.consoleRL.heavy.release(c.person)
	s.writeThreads(w, c, false, "", filter, q, before, limit)
}

// handleConsoleThreadRead 는 POST /console/api/threads/{tid}/read 다. 스레드에서 내가 받은 안 읽은 행을 모두 읽음으로 한다.
// 당사자가 아니거나 없는 스레드·방 글 스레드는 404 다(존재를 드러내지 않는다).
func (s *Server) handleConsoleThreadRead(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	tid := r.PathValue("tid")
	n, found := 0, false
	var aerr *apiError
	err := s.db.Update(func(tx *store.Tx) error {
		if aerr = adminNoMail(tx, c.person); aerr != nil {
			return nil
		}
		room, err := tx.ThreadIsRoom(tid)
		if err != nil || room {
			return err
		}
		if found, err = tx.PersonParticipates(tid, c.person); err != nil || !found {
			return err
		}
		if n, err = tx.MarkThreadReadByPerson(tid, c.person, "console"); err != nil {
			return err
		}
		return tx.Audit(c.person, "console.read_thread", tid, c.ip, map[string]int{"marked": n})
	})
	switch {
	case err != nil:
		internalErr(w, s.cfg.Logger, err)
	case aerr != nil:
		writeErr(w, aerr)
	case !found:
		writeErr(w, errf(http.StatusNotFound, "not_found", "없는 스레드"))
	default:
		writeJSON(w, http.StatusOK, map[string]int{"read": n})
	}
}
