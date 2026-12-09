package server_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"baton/internal/store"
)

// 본문 전원 공개: 쓰기·상태 변경은 당사자만, 읽기는 로그인한 팀원 전원(system·비공개 방 제외).

// pubWorld 는 frank→grace DM(첨부 1개)과 grace 앞 system 글을 준비한다. carol 은 비당사자다.
type pubWorld struct {
	*roomWorld
	fs, gs, ks sess // ks 는 비당사자 carol 의 Claude 세션
	dmID, tid  string
	attID      string
}

func newPubWorld(t *testing.T) *pubWorld {
	t.Helper()
	w := &pubWorld{roomWorld: newRoomWorld(t)}
	w.fs, w.gs = w.sess["frank"], w.sess["grace"]
	w.ks = w.register(w.tok["carol"], "c1", "pc", "x")
	w.attID = w.mustUp(w.fs, "plan.txt", []byte("PLAN-CONTENT"))
	r := w.send(w.fs, map[string]any{"to": []string{w.gs.name}, "text": "DM-BODY", "subject": "제목", "attachments": []string{w.attID}})
	if r.status != 201 {
		t.Fatalf("send = %d %v", r.status, r.body)
	}
	w.dmID, w.tid = r.body["id"].(string), r.body["thread_id"].(string)
	return w
}

// systemTo 는 grace 세션 앞으로 room_id=0 system 글을 넣는다(threadID 가 비면 새 스레드).
func (w *pubWorld) systemTo(threadID string) store.Message {
	w.t.Helper()
	var m store.Message
	err := w.db.Update(func(tx *store.Tx) (err error) {
		if threadID == "" {
			threadID = store.NewULID(tx.Now())
		}
		m, err = tx.InsertSystem(threadID, w.gs.name, "토큰 발급", "앞부분 SYS-SECRET 192.0.2.7", 0)
		return
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return m
}

func (w *pubWorld) recvState(msgID, session string) (delivered, read int64) {
	w.t.Helper()
	if err := w.rawDB().QueryRow(`SELECT delivered_at, read_at FROM recipients WHERE message_id=? AND session_name=?`, msgID, session).Scan(&delivered, &read); err != nil {
		w.t.Fatal(err)
	}
	return
}

func (w *pubWorld) auditCount(action string) (n int) {
	w.t.Helper()
	if err := w.rawDB().QueryRow(`SELECT COUNT(*) FROM audit WHERE action=?`, action).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return
}

func (w *pubWorld) unread(s sess) float64 {
	w.t.Helper()
	hb := w.do("POST", "/v1/sessions/heartbeat", s.tok, s.key, map[string]any{})
	if hb.status != 200 {
		w.t.Fatalf("heartbeat = %d", hb.status)
	}
	return hb.body["unread"].(float64)
}

// H1: 비당사자가 콘솔로 열면 200 본문·첨부이고, 읽음·배달·감사·unread 는 그대로다.
func TestPublicConsoleMessageNonPartyNoSideEffects(t *testing.T) {
	w := newPubWorld(t)
	unreadBefore := w.unread(w.gs)
	reads := w.auditCount("console.read")
	x := w.get(w.roomWorld.cs["carol"], "/console/api/messages/"+w.dmID)
	at, _ := x.body["attachments"].([]any)
	if x.status != 200 || x.body["text"] != "DM-BODY" || x.body["party"] != false || len(at) != 1 || at[0].(map[string]any)["name"] != "plan.txt" {
		t.Fatalf("비당사자 열람 = %d %s", x.status, x.raw)
	}
	if d, r := w.recvState(w.dmID, w.gs.name); r != 0 || d != 0 {
		t.Errorf("수신 행이 바뀌었다 delivered=%d read=%d", d, r)
	}
	if got := w.auditCount("console.read"); got != reads {
		t.Errorf("비당사자 열람이 감사에 남았다 %d → %d", reads, got)
	}
	if got := w.unread(w.gs); got != unreadBefore {
		t.Errorf("heartbeat unread %v → %v", unreadBefore, got)
	}
	// 수신자 본인이 열면 읽음과 감사가 남는다(회귀 방지).
	if x := w.get(w.roomWorld.cs["grace"], "/console/api/messages/"+w.dmID); x.status != 200 || x.body["party"] != true {
		t.Fatalf("수신자 열람 = %d %s", x.status, x.raw)
	}
	if _, r := w.recvState(w.dmID, w.gs.name); r == 0 {
		t.Error("수신자 열람이 읽음으로 기록되지 않았다")
	}
	if got := w.auditCount("console.read"); got != reads+1 {
		t.Errorf("수신자 감사 = %d", got)
	}
	if x := w.get(w.roomWorld.cs["carol"], "/console/api/messages/nope"); x.status != 404 {
		t.Errorf("없는 메시지 = %d", x.status)
	}
}

// H2: 비참여 스레드도 200 이고, system 글만 든 스레드는 타인에게 404 이며 섞인 스레드는 남의 system 글이 빠진다.
func TestPublicThreadsNonParticipant(t *testing.T) {
	w := newPubWorld(t)
	if x := w.get(w.roomWorld.cs["carol"], "/console/api/threads/"+w.tid); x.status != 200 || !bytes.Contains(x.raw, []byte("DM-BODY")) || !bytes.Contains(x.raw, []byte("plan.txt")) {
		t.Fatalf("콘솔 비참여 스레드 = %d %s", x.status, x.raw)
	}
	if x := w.do("GET", "/v1/threads/"+w.tid, w.ks.tok, w.ks.key, nil); x.status != 200 || !strings.Contains(fmt.Sprint(x.body), "DM-BODY") {
		t.Fatalf("/v1 비참여 스레드 = %d %v", x.status, x.body)
	}
	sysOnly := w.systemTo("")
	for _, p := range []string{"/console/api/threads/" + sysOnly.ThreadID, "/console/api/messages/" + sysOnly.ID, "/console/api/envelopes/" + sysOnly.ID} {
		if x := w.get(w.roomWorld.cs["carol"], p); x.status != 404 || bytes.Contains(x.raw, []byte("SYS-SECRET")) || bytes.Contains(x.raw, []byte("192.0.2.7")) {
			t.Errorf("carol %s = %d %s", p, x.status, x.raw)
		}
	}
	for _, p := range []string{"/v1/threads/" + sysOnly.ThreadID, "/v1/messages/" + sysOnly.ID} {
		if x := w.do("GET", p, w.ks.tok, w.ks.key, nil); x.status != 404 || mapHas(x.body, "SYS-SECRET") {
			t.Errorf("carol %s = %d %v", p, x.status, x.body)
		}
	}
	if x := w.get(w.roomWorld.cs["grace"], "/console/api/threads/"+sysOnly.ThreadID); x.status != 200 || !bytes.Contains(x.raw, []byte("SYS-SECRET")) {
		t.Errorf("수신자 system 스레드 = %d %s", x.status, x.raw)
	}
	mix := w.systemTo(w.tid)
	if x := w.get(w.roomWorld.cs["carol"], "/console/api/threads/"+w.tid); x.status != 200 || bytes.Contains(x.raw, []byte("SYS-SECRET")) || bytes.Contains(x.raw, []byte(mix.ID)) || !bytes.Contains(x.raw, []byte("DM-BODY")) {
		t.Errorf("섞인 스레드(콘솔) = %d %s", x.status, x.raw)
	}
	if x := w.do("GET", "/v1/threads/"+w.tid, w.ks.tok, w.ks.key, nil); x.status != 200 || mapHas(x.body, "SYS-SECRET") || !strings.Contains(fmt.Sprint(x.body), "DM-BODY") {
		t.Errorf("섞인 스레드(/v1) = %d %v", x.status, x.body)
	}
	if x := w.get(w.roomWorld.cs["grace"], "/console/api/threads/"+w.tid); !bytes.Contains(x.raw, []byte("SYS-SECRET")) {
		t.Errorf("수신자의 섞인 스레드에 system 글이 없다: %s", x.raw)
	}
}

// H3: /v1 get·thread 는 비당사자에게도 본문·첨부를 주고 수신 상태를 바꾸지 않는다.
func TestPublicV1GetNonParty(t *testing.T) {
	w := newPubWorld(t)
	before := w.unread(w.gs)
	x := w.do("GET", "/v1/messages/"+w.dmID, w.ks.tok, w.ks.key, nil)
	at, _ := x.body["attachments"].([]any)
	if x.status != 200 || !strings.Contains(fmt.Sprint(x.body["text"]), "DM-BODY") || len(at) != 1 {
		t.Fatalf("비당사자 get = %d %v", x.status, x.body)
	}
	th := w.do("GET", "/v1/threads/"+w.tid, w.ks.tok, w.ks.key, nil)
	if th.status != 200 || !strings.Contains(fmt.Sprint(th.body), "plan.txt") {
		t.Fatalf("비당사자 thread = %d %v", th.status, th.body)
	}
	if d, r := w.recvState(w.dmID, w.gs.name); d != 0 || r != 0 {
		t.Errorf("수신 행이 바뀌었다 delivered=%d read=%d", d, r)
	}
	if got := w.unread(w.gs); got != before {
		t.Errorf("unread %v → %v", before, got)
	}
	if in := w.inbox(w.ks); len(in) != 0 {
		t.Errorf("비당사자 inbox = %v", in)
	}
	if in := w.inbox(w.gs); len(in) != 1 {
		t.Errorf("수신자 inbox 가 영향을 받았다 = %v", in)
	}
}

// H4: 연결된 첨부는 비당사자도 받는다(세션·콘솔). 다른 세션의 미연결 업로드는 못 받는다.
func TestPublicAttachmentDownloadNonParty(t *testing.T) {
	w := newPubWorld(t)
	if st, _, b := w.download(w.ks, w.attID); st != 200 || string(b) != "PLAN-CONTENT" {
		t.Errorf("비당사자 세션 내려받기 = %d %q", st, b)
	}
	if r := w.c(creq{method: "GET", path: "/console/api/attachments/" + w.attID, cookie: w.roomWorld.cs["carol"].cookie}); r.status != 200 || string(r.raw) != "PLAN-CONTENT" {
		t.Errorf("비당사자 콘솔 내려받기 = %d %q", r.status, r.raw)
	}
	un := w.mustUp(w.fs, "un.txt", []byte("U"))
	if st, _, _ := w.download(w.ks, un); st != 404 {
		t.Errorf("남의 미연결 업로드 = %d", st)
	}
	if r := w.c(creq{method: "GET", path: "/console/api/attachments/" + un, cookie: w.roomWorld.cs["carol"].cookie}); r.status != 404 {
		t.Errorf("콘솔 미연결 = %d", r.status)
	}
	// 남의 system 글에 달린 첨부는 없지만, 비공개 방 글의 첨부는 비참여자에게 404 다.
	w.mk("frank", "secret", "private")
	rid := w.mustUp(w.fs, "room.txt", []byte("ROOM"))
	if r := w.send(w.fs, map[string]any{"to": []string{"#secret"}, "text": "t", "attachments": []string{rid}}); r.status != 201 {
		t.Fatalf("방 글 = %d %v", r.status, r.body)
	}
	if st, _, _ := w.download(w.ks, rid); st != 404 {
		t.Errorf("비공개 방 첨부 = %d", st)
	}
	if r := w.c(creq{method: "GET", path: "/console/api/attachments/" + rid, cookie: w.roomWorld.cs["carol"].cookie}); r.status != 404 {
		t.Errorf("비공개 방 첨부(콘솔) = %d", r.status)
	}
}

// H5: 공개 방 비참여자는 기록을 읽되 글쓰기·/read·언급은 403, 비공개 방은 404 다. 읽어도 참여자가 되지 않는다.
func TestPublicRoomHistoryNonMember(t *testing.T) {
	w := newPubWorld(t)
	w.mk("frank", "web", "public")
	w.mk("frank", "vip", "private")
	w.join("grace", "web")
	w.say("frank", "web", "PUB-ROOM-TEXT", "")
	w.say("frank", "vip", "PRIV-ROOM-TEXT", "")
	carol := w.roomWorld.cs["carol"]

	x := w.get(carol, "/console/api/rooms/web/messages")
	if x.status != 200 || !bytes.Contains(x.raw, []byte("PUB-ROOM-TEXT")) {
		t.Fatalf("콘솔 공개 방 기록 = %d %s", x.status, x.raw)
	}
	v := w.do("GET", "/v1/rooms/web/messages", w.ks.tok, w.ks.key, nil)
	if v.status != 200 || !mapHas(v.body, "PUB-ROOM-TEXT") {
		t.Fatalf("/v1 공개 방 기록 = %d %v", v.status, v.body)
	}
	if r := w.say("carol", "web", "x", ""); r.status != 403 || r.body["error"] != "not_member" {
		t.Errorf("글쓰기 = %d %s", r.status, r.raw)
	}
	if r := w.post(carol, "/console/api/rooms/web/read", map[string]any{"seq": 1}); r.status != 403 {
		t.Errorf("/read = %d %s", r.status, r.raw)
	}
	if r := w.send(w.ks, map[string]any{"to": []string{"#web"}, "text": "x", "mention": []string{"grace"}}); r.status != 403 || r.body["error"] != "not_member" {
		t.Errorf("언급 글 = %d %v", r.status, r.body)
	}
	for _, p := range []string{"/console/api/rooms/vip/messages", "/console/api/rooms/vip"} {
		if r := w.get(carol, p); r.status != 404 || bytes.Contains(r.raw, []byte("PRIV-ROOM-TEXT")) {
			t.Errorf("비공개 방 %s = %d %s", p, r.status, r.raw)
		}
	}
	if r := w.do("GET", "/v1/rooms/vip/messages", w.ks.tok, w.ks.key, nil); r.status != 404 || mapHas(r.body, "PRIV-ROOM-TEXT") {
		t.Errorf("/v1 비공개 방 기록 = %d %v", r.status, r.body)
	}
	// 방 상세: 공개 방 비참여자도 200 이고 role 은 비고 unread·mentions·last_read_seq 는 0 이다(읽기만으로 참여자가 되지 않는다).
	d := w.get(carol, "/console/api/rooms/web")
	if d.status != 200 || d.body["role"] != "" || d.body["unread"] != float64(0) || d.body["mentions"] != float64(0) || d.body["last_read_seq"] != float64(0) {
		t.Errorf("비참여자 방 상세 = %d %s", d.status, d.raw)
	}
	if l := w.get(carol, "/console/api/rooms"); l.status != 200 || !bytes.Contains(l.raw, []byte(`"member":false`)) {
		t.Errorf("비참여자 방 목록 = %d %s", l.status, l.raw)
	}
}

// 방 글의 단건·스레드 조회: 공개 방은 비참여자에게 200(Party=false), 비공개 방은 404. 남의 방 글을 읽어도 읽음 커서는 그대로다.
func TestPublicRoomMessageNonMember(t *testing.T) {
	w := newPubWorld(t)
	w.mk("frank", "web", "public")
	w.mk("frank", "vip", "private")
	pub := w.say("frank", "web", "PUB-ROOM-TEXT", "")
	priv := w.say("frank", "vip", "PRIV-ROOM-TEXT", "")
	carol := w.roomWorld.cs["carol"]
	pid, ptid := pub.body["id"].(string), pub.body["thread_id"].(string)
	if x := w.get(carol, "/console/api/messages/"+pid); x.status != 200 || x.body["text"] != "PUB-ROOM-TEXT" || x.body["party"] != false {
		t.Errorf("공개 방 단건 = %d %s", x.status, x.raw)
	}
	if x := w.get(carol, "/console/api/threads/"+ptid); x.status != 200 || !bytes.Contains(x.raw, []byte("PUB-ROOM-TEXT")) {
		t.Errorf("공개 방 스레드 = %d %s", x.status, x.raw)
	}
	if x := w.do("GET", "/v1/messages/"+pid, w.ks.tok, w.ks.key, nil); x.status != 200 {
		t.Errorf("/v1 공개 방 단건 = %d", x.status)
	}
	vid, vtid := priv.body["id"].(string), priv.body["thread_id"].(string)
	for _, p := range []string{"/console/api/messages/" + vid, "/console/api/threads/" + vtid, "/console/api/envelopes/" + vid} {
		if x := w.get(carol, p); x.status != 404 || bytes.Contains(x.raw, []byte("PRIV-ROOM-TEXT")) {
			t.Errorf("비공개 방 %s = %d %s", p, x.status, x.raw)
		}
	}
	for _, p := range []string{"/v1/messages/" + vid, "/v1/threads/" + vtid} {
		if x := w.do("GET", p, w.ks.tok, w.ks.key, nil); x.status != 404 {
			t.Errorf("/v1 비공개 방 %s = %d", p, x.status)
		}
	}
}

// H6: 팀 스레드 목록의 미리보기는 비당사자에게도 나간다.
func TestPublicTeamThreadsPreviewNonParty(t *testing.T) {
	w := newPubWorld(t)
	x := w.get(w.roomWorld.cs["carol"], "/console/api/team/threads")
	if x.status != 200 || !bytes.Contains(x.raw, []byte(`"preview":"DM-BODY"`)) {
		t.Fatalf("team/threads = %d %s", x.status, x.raw)
	}
	// 목록(team·mine)은 여전히 본문 키가 없다.
	if y := w.get(w.roomWorld.cs["carol"], "/console/api/team"); y.status != 200 || hasTextKey(y.body) || bytes.Contains(y.raw, []byte("DM-BODY")) {
		t.Errorf("team 목록 본문 노출 = %d %s", y.status, y.raw)
	}
}

// H7: 쓰기 규칙은 그대로다. 비당사자는 reply·ack·스레드 읽음을 못 하고, 읽기만 열렸다.
func TestPublicWritesStillPartyOnly(t *testing.T) {
	w := newPubWorld(t)
	carol := w.roomWorld.cs["carol"]
	if r := w.post(carol, "/console/api/messages/"+w.dmID+"/reply", map[string]any{"text": "끼어들기"}); r.status != 403 {
		t.Errorf("비당사자 reply = %d %s", r.status, r.raw)
	}
	if r := w.post(carol, "/console/api/messages/"+w.dmID+"/ack", map[string]any{}); r.status != 403 && r.status != 404 {
		t.Errorf("비당사자 ack = %d %s", r.status, r.raw)
	}
	if r := w.post(carol, "/console/api/threads/"+w.tid+"/read", map[string]any{}); r.status != 403 && r.status != 404 {
		t.Errorf("비당사자 스레드 읽음 = %d %s", r.status, r.raw)
	}
	if r := w.send(w.ks, map[string]any{"to": []string{w.fs.name}, "kind": "reply", "reply_to": w.dmID}); r.status != 400 && r.status != 403 && r.status != 404 {
		t.Errorf("비당사자 /v1 reply = %d %v", r.status, r.body)
	}
	if d, r := w.recvState(w.dmID, w.gs.name); d != 0 || r != 0 {
		t.Errorf("쓰기 시도가 수신 행을 바꿨다 delivered=%d read=%d", d, r)
	}
}

// H8: 관리자 표시 계정은 콘솔에서 본문(단건·스레드)도 못 본다. 관리자는 운영 전용이다.
func TestPublicAdminNoMailBodies(t *testing.T) {
	w := newPubWorld(t)
	w.setAdmin("carol", true)
	for _, p := range []string{"/console/api/messages/" + w.dmID, "/console/api/threads/" + w.tid} {
		x := w.get(w.roomWorld.cs["carol"], p)
		if x.status != 403 || x.body["error"] != "admin_no_mail" || bytes.Contains(x.raw, []byte("DM-BODY")) {
			t.Errorf("관리자 %s = %d %s", p, x.status, x.raw)
		}
	}
	for _, p := range []string{"/console/api/team/threads", "/console/api/mine/threads?box=all"} {
		x := w.get(w.roomWorld.cs["carol"], p)
		if x.status != 403 || x.body["error"] != "admin_no_mail" || bytes.Contains(x.raw, []byte("DM-BODY")) {
			t.Errorf("관리자 %s = %d %s", p, x.status, x.raw)
		}
	}
	w.setAdmin("carol", false)
	if x := w.get(w.roomWorld.cs["carol"], "/console/api/messages/"+w.dmID); x.status != 200 {
		t.Errorf("회수 뒤 = %d", x.status)
	}
}
