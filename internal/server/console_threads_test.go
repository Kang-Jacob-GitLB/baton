package server_test

import (
	"bytes"
	"fmt"
	"testing"
)

func threadsOf(r cresp) []map[string]any {
	var out []map[string]any
	if l, ok := r.body["threads"].([]any); ok {
		for _, x := range l {
			out = append(out, x.(map[string]any))
		}
	}
	return out
}

func TestConsoleThreadSummaries(t *testing.T) {
	w := newRoomWorld(t)
	fs, gs := w.sess["frank"], w.sess["grace"]
	// 스레드 1: frank → grace, grace 의 답장.
	m1 := w.send(fs, map[string]any{"to": []string{gs.name}, "subject": "배포 일정", "text": "\n첫 줄 안내\n둘째 줄", "kind": "question"})
	if m1.status != 201 {
		t.Fatalf("send = %d %v", m1.status, m1.body)
	}
	tid := m1.body["thread_id"].(string)
	m2 := w.send(gs, map[string]any{"to": []string{fs.name}, "subject": "Re: 배포 일정", "text": "알겠다", "kind": "reply", "reply_to": m1.body["id"]})
	if m2.status != 201 {
		t.Fatalf("reply = %d %v", m2.status, m2.body)
	}
	// 방 글은 목록에 없다.
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	w.say("frank", "web", "방 글입니다", "")

	// frank: 스레드 1개, 글 2개, 안 읽음 1(grace 의 답장), 마지막 글 미리보기.
	r := w.get(w.cs["frank"], "/console/api/mine/threads")
	ts := threadsOf(r)
	if r.status != 200 || len(ts) != 1 {
		t.Fatalf("frank 목록 = %d %s", r.status, r.raw)
	}
	th := ts[0]
	last := th["last"].(map[string]any)
	if th["thread_id"] != tid || th["subject"] != "배포 일정" || th["count"] != float64(2) || th["unread"] != float64(1) || last["ack_required"] != false || th["frozen"] != false ||
		last["id"] != m2.body["id"] || last["preview"] != "알겠다" || last["kind"] != "reply" || last["state"] == "" {
		t.Errorf("frank 항목 = %v", th)
	}
	if ps := fmt.Sprint(th["participants"]); ps != "[frank grace]" {
		t.Errorf("participants = %s", ps)
	}
	// 안 읽음은 콘솔 isUnread 와 같다: 내가 받은 행(세션 행 포함) 중 read_at·acked_at 이 모두 빈 행이 있는 글. 내가 보낸 글은 세지 않는다.
	gt := threadsOf(w.get(w.cs["grace"], "/console/api/mine/threads"))
	if len(gt) != 1 || gt[0]["unread"] != float64(1) {
		t.Errorf("grace 항목 = %v", gt)
	}
	// box 구분.
	if n := len(threadsOf(w.get(w.cs["frank"], "/console/api/mine/threads?box=in"))); n != 1 {
		t.Errorf("box=in = %d", n)
	}
	if n := len(threadsOf(w.get(w.cs["frank"], "/console/api/mine/threads?box=out"))); n != 1 {
		t.Errorf("box=out = %d", n)
	}
	if r := w.get(w.cs["frank"], "/console/api/mine/threads?box=zzz"); r.status != 400 {
		t.Errorf("box=zzz = %d", r.status)
	}
	// 보내기만 한 사람: grace 가 carol 에게 보낸 스레드는 grace 의 out 에만 있다.
	cs := w.register(w.tok["carol"], "c1", "pc", "x")
	m3 := w.send(gs, map[string]any{"to": []string{cs.name}, "subject": "비밀 주제", "text": "비밀 본문"})
	if m3.status != 201 {
		t.Fatalf("m3 = %d", m3.status)
	}
	if n := len(threadsOf(w.get(w.cs["grace"], "/console/api/mine/threads?box=out"))); n != 2 {
		t.Errorf("grace out = %d", n)
	}
	if n := len(threadsOf(w.get(w.cs["grace"], "/console/api/mine/threads?box=in"))); n != 1 {
		t.Errorf("grace in = %d", n)
	}
	// 비당사자 frank 의 팀 목록: 제목·참여자는 보이고 미리보기 키는 없다(본문도 없다).
	tr := w.get(w.cs["frank"], "/console/api/team/threads")
	if tr.status != 200 || len(threadsOf(tr)) != 2 {
		t.Fatalf("team = %d %s", tr.status, tr.raw)
	}
	for _, x := range threadsOf(tr) {
		l := x["last"].(map[string]any)
		if x["thread_id"] == m3.body["thread_id"] {
			if _, has := l["preview"]; has || x["subject"] != "비밀 주제" || x["unread"] != float64(0) {
				t.Errorf("비당사자 항목 = %v", x)
			}
		} else if l["preview"] == nil {
			t.Errorf("당사자 항목에 미리보기가 없다: %v", x)
		}
	}
	if bytes.Contains(tr.raw, []byte("비밀 본문")) || bytes.Contains(tr.raw, []byte("방 글입니다")) || bytes.Contains(tr.raw, []byte("attachments")) {
		t.Errorf("team 응답에 본문·방 글·첨부가 있다: %s", tr.raw)
	}
	// person 필터·q 필터.
	if n := len(threadsOf(w.get(w.cs["frank"], "/console/api/team/threads?person=carol"))); n != 1 {
		t.Errorf("person=carol = %d", n)
	}
	if n := len(threadsOf(w.get(w.cs["frank"], "/console/api/team/threads?q=ws01"))); n != 2 {
		t.Errorf("q=ws01 = %d", n)
	}
	if r := w.get(w.cs["frank"], "/console/api/team/threads?person=BAD!"); r.status != 400 {
		t.Errorf("person=BAD = %d", r.status)
	}

	// 읽음: 비당사자 404, 방 스레드 404, 당사자는 안 읽음이 0 이 된다.
	if r := w.post(w.cs["carol"], "/console/api/threads/"+tid+"/read", map[string]any{}); r.status != 404 {
		t.Errorf("비당사자 read = %d", r.status)
	}
	if r := w.post(w.cs["frank"], "/console/api/threads/nope/read", map[string]any{}); r.status != 404 {
		t.Errorf("없는 스레드 read = %d", r.status)
	}
	var roomTid string
	if h := w.get(w.cs["frank"], "/console/api/rooms/web/messages"); len(h.body["messages"].([]any)) == 1 {
		roomTid = h.body["messages"].([]any)[0].(map[string]any)["thread_id"].(string)
	}
	if r := w.post(w.cs["frank"], "/console/api/threads/"+roomTid+"/read", map[string]any{}); roomTid == "" || r.status != 404 {
		t.Errorf("방 스레드 read = %d (%q)", r.status, roomTid)
	}
	// 콘솔에서 스레드를 읽으면 내가 받은 모든 행(세션 행 포함)이 읽음이 되어 그 글들은 세션을 깨우지 않는다(단건 읽음과 같다).
	if r := w.post(w.cs["grace"], "/console/api/threads/"+tid+"/read", map[string]any{}); r.status != 200 || r.body["read"] != float64(1) {
		t.Errorf("grace read = %d %s", r.status, r.raw)
	}
	for _, x := range threadsOf(w.get(w.cs["grace"], "/console/api/mine/threads")) {
		if x["thread_id"] == tid && x["unread"] != float64(0) {
			t.Errorf("grace 읽은 뒤 unread = %v", x["unread"])
		}
	}
	if r := w.post(w.cs["frank"], "/console/api/threads/"+tid+"/read", map[string]any{}); r.status != 200 || r.body["read"] != float64(1) {
		t.Errorf("frank read = %d %s", r.status, r.raw) // 내가 보낸 첫 글의 행(grace 것)은 건드리지 않는다
	}
	if ts := threadsOf(w.get(w.cs["frank"], "/console/api/mine/threads")); ts[len(ts)-1]["unread"] != float64(0) {
		t.Errorf("frank 읽은 뒤 unread = %v", ts[len(ts)-1]["unread"])
	}
	// 세션이 없는 dave 에게는 `dave.console` 행으로 간다: 안 읽음 1, 읽으면 0.
	dm := w.send(fs, map[string]any{"to": []string{"dave"}, "subject": "콘솔 수신", "text": "dave 에게"})
	if dm.status != 201 {
		t.Fatalf("dave 발송 = %d %v", dm.status, dm.body)
	}
	dtid := dm.body["thread_id"].(string)
	if dt := threadsOf(w.get(w.cs["dave"], "/console/api/mine/threads")); len(dt) != 1 || dt[0]["unread"] != float64(1) {
		t.Fatalf("dave 목록 = %v", dt)
	}
	if r := w.post(w.cs["dave"], "/console/api/threads/"+dtid+"/read", map[string]any{}); r.status != 200 || r.body["read"] != float64(1) {
		t.Errorf("read = %d %s", r.status, r.raw)
	}
	if r := w.post(w.cs["dave"], "/console/api/threads/"+dtid+"/read", map[string]any{}); r.body["read"] != float64(0) {
		t.Errorf("두 번째 read = %s", r.raw)
	}
	if dt := threadsOf(w.get(w.cs["dave"], "/console/api/mine/threads")); dt[0]["unread"] != float64(0) {
		t.Errorf("읽은 뒤 unread = %v", dt[0]["unread"])
	}
	if r := w.c(creq{method: "POST", path: "/console/api/threads/" + tid + "/read", cookie: w.cs["frank"].cookie, body: map[string]any{}}); r.status != 403 {
		t.Errorf("CSRF 없는 read = %d", r.status)
	}
	// 세션 없음·퇴사자.
	if r := w.c(creq{method: "GET", path: "/console/api/mine/threads"}); r.status != 401 {
		t.Errorf("무세션 = %d", r.status)
	}
	w.apost(w.ac, "/console/api/admin/persons/frank/disable", map[string]any{"confirm": "frank"})
	if r := w.get(w.cs["frank"], "/console/api/team/threads"); r.status != 401 {
		t.Errorf("퇴사자 = %d", r.status)
	}
}

func TestConsoleThreadsPaging(t *testing.T) {
	w := newRoomWorld(t)
	fs, gs := w.sess["frank"], w.sess["grace"]
	var tids []string
	for i := 0; i < 5; i++ {
		r := w.send(fs, map[string]any{"to": []string{gs.name}, "subject": fmt.Sprintf("s%d", i), "text": "x"})
		if r.status != 201 {
			t.Fatalf("send %d = %d", i, r.status)
		}
		tids = append(tids, r.body["thread_id"].(string))
	}
	// 가장 오래된 스레드에 답장하면 맨 위로 올라온다.
	w.send(gs, map[string]any{"to": []string{fs.name}, "subject": "Re", "text": "y", "kind": "reply", "reply_to": mustID(w, tids[0])})
	p1 := w.get(w.cs["grace"], "/console/api/mine/threads?limit=2")
	t1 := threadsOf(p1)
	if len(t1) != 2 || t1[0]["thread_id"] != tids[0] || t1[1]["thread_id"] != tids[4] || p1.body["next_before"] == float64(0) {
		t.Fatalf("1쪽 = %s", p1.raw)
	}
	p2 := w.get(w.cs["grace"], fmt.Sprintf("/console/api/mine/threads?limit=2&before=%d", int64(p1.body["next_before"].(float64))))
	t2 := threadsOf(p2)
	if len(t2) != 2 || t2[0]["thread_id"] != tids[3] || t2[1]["thread_id"] != tids[2] {
		t.Fatalf("2쪽 = %s", p2.raw)
	}
	p3 := w.get(w.cs["grace"], fmt.Sprintf("/console/api/mine/threads?limit=2&before=%d", int64(p2.body["next_before"].(float64))))
	if t3 := threadsOf(p3); len(t3) != 1 || t3[0]["thread_id"] != tids[1] || p3.body["next_before"] != float64(0) {
		t.Fatalf("3쪽 = %s", p3.raw)
	}
	if r := w.get(w.cs["grace"], "/console/api/mine/threads?limit=1000"); r.status != 200 || len(threadsOf(r)) != 5 {
		t.Errorf("limit 상한 = %d", r.status)
	}
}

// mustID 는 스레드 첫 글의 id 다(스레드 id 는 원글 id 와 같다).
func mustID(w *roomWorld, tid string) string { return tid }
