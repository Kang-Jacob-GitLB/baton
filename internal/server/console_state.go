package server

import (
	"time"

	"baton/internal/store"
)

// 수신 행 상태(docs/API.md 팀 콘솔 절).
const (
	stPending   = "pending"
	stDelivered = "delivered"
	stRead      = "read"
	stAcked     = "acked"
	stExpired   = "expired"
	stRejected  = "rejected"
)

// consoleState 는 수신 행 하나의 상태를 정한다. 위에서부터 첫 번째로 맞는 것을 택한다.
// 콘솔에서 읽은 ack 불요 메시지는 세션이 정리돼 DLQ 로 옮겨져도 읽음으로 남는다(사람이 실제로 읽었고 반송 알림도 없다).
func consoleState(delivered, read, acked time.Time, dlq string, msgExpires, now time.Time, ackRequired bool) string {
	switch {
	case !acked.IsZero():
		return stAcked
	case !read.IsZero() && !ackRequired:
		return stRead
	case dlq != "" && dlq != "expired":
		return stRejected
	case dlq == "expired", delivered.IsZero() && read.IsZero() && !msgExpires.After(now):
		return stExpired
	case !read.IsZero():
		return stRead
	case !delivered.IsZero():
		return stDelivered
	}
	return stPending
}

var stateRank = map[string]int{stPending: 0, stDelivered: 1, stRead: 2, stAcked: 3}

// messageState 는 수신 행 상태들의 요약이다: 만료·거부를 뺀 진행 순위의 최솟값.
// 전원이 만료·거부이면 하나라도 거부일 때 거부, 아니면 만료. 수신자가 없으면 대기.
func messageState(states []string) string {
	best, found, rejected := "", false, false
	for _, st := range states {
		if st == stRejected {
			rejected = true
		}
		rank, ok := stateRank[st]
		if !ok {
			continue
		}
		if !found || rank < stateRank[best] {
			best, found = st, true
		}
	}
	switch {
	case found:
		return best
	case rejected:
		return stRejected
	case len(states) > 0:
		return stExpired
	}
	return stPending
}

type consoleRecipient struct {
	Session     string `json:"session"`
	Person      string `json:"person"`
	State       string `json:"state"`
	DeliveredAt string `json:"delivered_at"`
	ReadAt      string `json:"read_at"`
	ReadVia     string `json:"read_via"`
	AckedAt     string `json:"acked_at"`
}

// consoleEnvelope 는 본문 필드가 아예 없는 구조체다. 비당사자 응답은 이 형태만 쓴다.
type consoleEnvelope struct {
	ID           string             `json:"id"`
	Seq          int64              `json:"seq"`
	ThreadID     string             `json:"thread_id"`
	ReplyTo      string             `json:"reply_to"`
	From         fromJSON           `json:"from"`
	To           []string           `json:"to"`
	Kind         string             `json:"kind"`
	Subject      string             `json:"subject"`
	CreatedAt    string             `json:"created_at"`
	ExpiresAt    string             `json:"expires_at"`
	AckRequired  bool               `json:"ack_required"`
	AIHop        int                `json:"ai_hop"`
	ThreadAIHop  int                `json:"thread_ai_hop"`
	ThreadFrozen bool               `json:"thread_frozen"`
	Recipients   []consoleRecipient `json:"recipients"`
	State        string             `json:"state"`
	Party        bool               `json:"party"`
	Room         string             `json:"room,omitempty"` // 방 글이면 슬러그
}

// consoleMessage 는 봉투에 본문 하나를 더한 것이다. 당사자 경로에서만 만든다.
type consoleMessage struct {
	consoleEnvelope
	Text        string       `json:"text"`
	Attachments []attachJSON `json:"attachments,omitempty"` // 당사자에게만(비당사자 봉투에는 키가 없다)
}

func envelopeOf(e store.Envelope, now time.Time) consoleEnvelope {
	out := consoleEnvelope{
		ID: e.ID, Seq: e.Seq, ThreadID: e.ThreadID, ReplyTo: e.ReplyTo,
		From: fromJSON{e.FromPerson, e.FromSession}, To: e.To, Kind: e.Kind, Subject: e.Subject,
		CreatedAt: fmtTime(e.CreatedAt), ExpiresAt: fmtTime(e.ExpiresAt), AckRequired: e.AckRequired,
		AIHop: e.AIHop, ThreadAIHop: e.ThreadHop, ThreadFrozen: e.ThreadFrozen,
		Recipients: []consoleRecipient{}, Party: e.Party, Room: e.RoomSlug,
	}
	if out.To == nil {
		out.To = []string{}
	}
	var states []string
	for _, r := range e.Recipients {
		st := consoleState(r.DeliveredAt, r.ReadAt, r.AckedAt, r.DLQReason, e.ExpiresAt, now, e.AckRequired)
		states = append(states, st)
		out.Recipients = append(out.Recipients, consoleRecipient{r.Session, r.Person, st,
			fmtTime(r.DeliveredAt), fmtTime(r.ReadAt), r.ReadVia, fmtTime(r.AckedAt)})
	}
	out.State = messageState(states)
	return out
}

// consoleItem 은 당사자면 본문 포함 Message, 아니면 Envelope 를 돌려준다.
func consoleItem(e store.Envelope, now time.Time) any {
	env := envelopeOf(e, now)
	if e.Party {
		return consoleMessage{env, e.Text, attachJSONs(e.Attachments, now)}
	}
	return env
}
