package server

import (
	"testing"
	"time"
)

func TestConsoleStateTable(t *testing.T) {
	now := time.Unix(1000, 0)
	ts := func(n int64) time.Time { return time.Unix(n, 0) }
	var z time.Time
	future, past := ts(2000), ts(500)
	cases := []struct {
		name                   string
		delivered, read, acked time.Time
		dlq                    string
		exp                    time.Time
		want                   string
		ackReq                 bool
	}{
		{"대기", z, z, z, "", future, stPending, true},
		{"전달됨", ts(10), z, z, "", future, stDelivered, true},
		{"읽음", z, ts(10), z, "", future, stRead, true},
		{"읽음+전달", ts(10), ts(11), z, "", future, stRead, true},
		{"확인이 우선", ts(10), ts(11), ts(12), "", future, stAcked, true},
		{"확인이 거부보다 우선", z, z, ts(12), "evicted", future, stAcked, true},
		{"거부", ts(10), z, z, "evicted", future, stRejected, true},
		{"만료 DLQ", z, z, z, "expired", future, stExpired, true},
		{"만료 보정", z, z, z, "", past, stExpired, true},
		{"읽었으면 만료 아님", z, ts(10), z, "", past, stRead, true},
		{"전달됐으면 만료 아님", ts(10), z, z, "", past, stDelivered, true},
		{"읽은 ack 불요 메시지는 DLQ 여도 읽음", z, ts(10), z, "evicted", future, stRead, false},
		{"읽은 ack 불요 메시지는 만료 DLQ 여도 읽음", z, ts(10), z, "expired", future, stRead, false},
		{"읽은 ack 필요 메시지는 DLQ 면 거부", ts(9), ts(10), z, "evicted", future, stRejected, true},
		{"안 읽은 ack 불요 메시지는 DLQ 면 거부", z, z, z, "evicted", future, stRejected, false},
	}
	for _, c := range cases {
		if got := consoleState(c.delivered, c.read, c.acked, c.dlq, c.exp, now, c.ackReq); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	sum := []struct {
		in   []string
		want string
	}{
		{nil, stPending},
		{[]string{stAcked, stRead}, stRead},
		{[]string{stAcked, stPending}, stPending},
		{[]string{stDelivered, stExpired}, stDelivered},
		{[]string{stExpired, stExpired}, stExpired},
		{[]string{stExpired, stRejected}, stRejected},
	}
	for _, c := range sum {
		if got := messageState(c.in); got != c.want {
			t.Errorf("%v: %s, want %s", c.in, got, c.want)
		}
	}
}
