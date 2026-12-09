package server_test

import (
	"fmt"
	"strings"
	"testing"
)

// regF 는 features:["rooms"] 를 알리고 등록한다(rooms 를 아는 새 클라이언트).
func (w *roomWorld) regF(who, claudeID, host, project string) sess {
	w.t.Helper()
	r := w.do("POST", "/v1/sessions/register", w.tok[who], "", map[string]any{
		"claude_session_id": claudeID, "host": host, "project_name": project, "source": "startup", "features": []string{"rooms"}})
	if r.status != 200 {
		w.t.Fatalf("register: %d %v", r.status, r.body)
	}
	return sess{r.body["name"].(string), r.body["session_key"].(string), w.tok[who]}
}

func strs(v any) []string {
	var out []string
	if a, ok := v.([]any); ok {
		for _, x := range a {
			out = append(out, x.(string))
		}
	}
	return out
}

func (w *roomWorld) recipientWake(msgID, session string) (wake int, found bool) {
	w.t.Helper()
	err := w.rawDB().QueryRow(`SELECT wake FROM recipients WHERE message_id=? AND session_name=?`, msgID, session).Scan(&wake)
	return wake, err == nil
}

// rooms 기능을 아는 세션은 언급으로 깨우고(wake=1), 기능을 모르는 세션은 `<사람>.console` 행으로 바뀐다(legacy).
func TestRoomMentionWakeAndLegacy(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	w.join("carol", "web")
	fs := w.feat("frank")
	gs := w.feat("grace")                                 // 새 클라이언트
	cs := w.register(w.tok["carol"], "c1", "ws03", "web") // features 없음: 옛 클라이언트

	r := w.send(fs, map[string]any{"to": []string{"#web"}, "text": "봐 줘", "mention": []string{"grace", "carol"}})
	if r.status != 201 {
		t.Fatalf("언급 글 = %d %v", r.status, r.body)
	}
	id := r.body["id"].(string)
	if got := strs(r.body["mentioned"]); len(got) != 1 || got[0] != gs.name {
		t.Errorf("mentioned = %v", got)
	}
	if got := strs(r.body["legacy"]); len(got) != 1 || got[0] != cs.name {
		t.Errorf("legacy = %v", got)
	}
	if q := strs(r.body["queued"]); len(q) != 1 || q[0] != "carol.console" {
		t.Errorf("queued = %v", q)
	}
	if wk, ok := w.recipientWake(id, gs.name); !ok || wk != 1 {
		t.Errorf("grace 행 wake=%d found=%v", wk, ok)
	}
	if _, ok := w.recipientWake(id, cs.name); ok {
		t.Error("옛 세션에 수신 행이 만들어졌다")
	}
	if _, ok := w.recipientWake(id, "carol.console"); !ok {
		t.Error("carol.console 행이 없다")
	}
	if in := w.inbox(gs); len(in) != 1 {
		t.Errorf("grace inbox = %v", in)
	}
	if in := w.inbox(cs); len(in) != 0 {
		t.Errorf("옛 세션 inbox = %v", in)
	}

	// heartbeat 가 features 를 갱신하면 그다음 글부터 세션 앞으로 간다.
	if hb := w.do("POST", "/v1/sessions/heartbeat", cs.tok, cs.key, map[string]any{"features": []string{"rooms"}}); hb.status != 200 {
		t.Fatalf("heartbeat = %d %v", hb.status, hb.body)
	}
	r = w.send(fs, map[string]any{"to": []string{"#web"}, "text": "다시", "mention": []string{"carol"}})
	if got := strs(r.body["mentioned"]); len(got) != 1 || got[0] != cs.name || r.body["legacy"] != nil {
		t.Errorf("heartbeat 뒤 = %v / %v", r.body["mentioned"], r.body["legacy"])
	}
}

func TestRoomMentionRejections(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	fs := w.feat("frank")
	w.feat("grace")
	code := func(r resp, status int, errc string) {
		t.Helper()
		if r.status != status || r.body["error"] != errc {
			t.Errorf("= %d %v (기대 %d %s)", r.status, r.body, status, errc)
		}
	}
	code(w.send(fs, map[string]any{"to": []string{"#web"}, "mention": []string{"dave"}}), 400, "not_member")
	code(w.send(fs, map[string]any{"to": []string{"#web"}, "mention": []string{"admin"}}), 400, "not_member")
	code(w.send(fs, map[string]any{"to": []string{"#web"}, "mention": []string{"grace", "grace", "grace", "grace", "grace"}}), 400, "too_many_mentions")
	code(w.send(fs, map[string]any{"to": []string{"#web"}, "mention": []string{"Bad Name"}}), 400, "invalid_recipient")
	code(w.send(fs, map[string]any{"to": []string{"grace"}, "mention": []string{"grace"}}), 400, "invalid_request")
	// 나간 사람은 언급할 수 없다.
	w.post(w.cs["grace"], "/console/api/rooms/web/leave", map[string]any{})
	code(w.send(fs, map[string]any{"to": []string{"#web"}, "mention": []string{"grace"}}), 400, "not_member")
	// 거절된 글은 저장되지 않는다.
	if h := w.get(w.cs["frank"], "/console/api/rooms/web/messages"); len(h.body["messages"].([]any)) != 0 {
		t.Errorf("거절된 글이 저장됐다: %s", h.raw)
	}
}

// AI 턴 글은 언급을 버리고(wake_suppressed) reply_to 원글 작성 세션 하나만 깨운다.
func TestRoomAITurnSuppressesMentions(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	w.join("carol", "web")
	fs := w.feat("frank")
	gs := w.feat("grace")
	cs := w.regF("carol", "c2", "ws03", "web")

	orig := w.send(gs, map[string]any{"to": []string{"#web"}, "text": "질문"})
	if orig.status != 201 {
		t.Fatalf("원글 = %d %v", orig.status, orig.body)
	}
	r := w.send(fs, map[string]any{"to": []string{"#web"}, "text": "AI 답", "mail_turn": true,
		"mention": []string{"carol"}, "reply_to": orig.body["id"]})
	if r.status != 201 {
		t.Fatalf("AI 답 = %d %v", r.status, r.body)
	}
	if r.body["wake_suppressed"] != true {
		t.Errorf("wake_suppressed = %v", r.body["wake_suppressed"])
	}
	if got := strs(r.body["mentioned"]); len(got) != 1 || got[0] != gs.name {
		t.Errorf("mentioned = %v (원글 작성 세션만)", got)
	}
	if in := w.inbox(cs); len(in) != 0 {
		t.Errorf("carol 이 깨워졌다: %v", in)
	}
	if in := w.inbox(gs); len(in) != 1 {
		t.Errorf("grace inbox = %v", in)
	}
	// reply_to 없는 AI 글은 아무도 깨우지 않는다.
	r = w.send(fs, map[string]any{"to": []string{"#web"}, "text": "혼잣말", "mail_turn": true, "mention": []string{"grace"}})
	if r.status != 201 || r.body["wake_suppressed"] != true || len(strs(r.body["mentioned"])) != 0 {
		t.Errorf("reply_to 없는 AI 글 = %d %v", r.status, r.body)
	}
}

// 콘솔 글에 답하면 원글 작성자의 `<사람>.console` 행이 생기고(세션을 깨우지 않는다), 자기 글에 답해도 자기를 깨우지 않는다.
func TestRoomReplyToConsolePost(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	gs := w.feat("grace")
	orig := w.say("grace", "web", "콘솔 글", "")
	if orig.status != 201 {
		t.Fatalf("콘솔 글 = %d %s", orig.status, orig.raw)
	}
	fs := w.feat("frank")
	r := w.send(fs, map[string]any{"to": []string{"#web"}, "text": "답", "reply_to": orig.body["id"]})
	if len(strs(r.body["mentioned"])) != 0 {
		t.Errorf("mentioned = %v", r.body["mentioned"])
	}
	if _, ok := w.recipientWake(r.body["id"].(string), "grace.console"); !ok {
		t.Error("grace.console 행이 없다")
	}
	if in := w.inbox(gs); len(in) != 0 {
		t.Errorf("grace 세션이 깨워졌다: %v", in)
	}
	own := w.send(fs, map[string]any{"to": []string{"#web"}, "text": "자문자답", "reply_to": r.body["id"]})
	if len(strs(own.body["mentioned"])) != 0 {
		t.Errorf("자기 글 답장 mentioned = %v", own.body["mentioned"])
	}
}

// 방 깨우기 예산: 방당 10분에 깨우기 행 12개, 13번째는 행만 저장하고 깨우지 않는다. 10분이 지나면 풀린다.
func TestRoomWakeBudget(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	gs := w.feat("grace")
	// 발신자별 몫(4)을 넘지 않게 네 사람이 3개씩 보낸다.
	senders := []sess{w.feat("frank")}
	for _, p := range []string{"carol", "dave", "erin"} {
		w.join(p, "web")
		senders = append(senders, w.regF(p, p+"1", "h"+p, "api"))
	}
	for i := 1; i <= 12; i++ {
		r := w.send(senders[i%4], map[string]any{"to": []string{"#web"}, "text": fmt.Sprintf("m%d", i), "mention": []string{"grace"}})
		if r.status != 201 || r.body["wake_limited"] != nil {
			t.Fatalf("%d번째 = %d %v", i, r.status, r.body)
		}
	}
	fs := senders[0]
	r := w.send(fs, map[string]any{"to": []string{"#web"}, "text": "m13", "mention": []string{"grace"}})
	if r.status != 201 || r.body["wake_limited"] != true {
		t.Fatalf("13번째 = %d %v", r.status, r.body)
	}
	if got := strs(r.body["mentioned"]); len(got) != 0 {
		t.Errorf("13번째 mentioned = %v", got)
	}
	if q := strs(r.body["queued"]); len(q) != 0 {
		t.Errorf("13번째 queued = %v", q)
	}
	if wk, ok := w.recipientWake(r.body["id"].(string), gs.name); !ok || wk != 0 {
		t.Errorf("13번째 행 wake=%d found=%v", wk, ok)
	}
	var wakeRows int
	w.rawDB().QueryRow(`SELECT COUNT(*) FROM recipients WHERE session_name=? AND wake=1`, gs.name).Scan(&wakeRows)
	if wakeRows != 12 {
		t.Errorf("wake=1 행 = %d", wakeRows)
	}
	w.clock.Advance(11 * 60 * 1e9)
	r = w.send(fs, map[string]any{"to": []string{"#web"}, "text": "m14", "mention": []string{"grace"}})
	if r.status != 201 || r.body["wake_limited"] != nil {
		t.Errorf("예산 창이 지난 뒤 = %d %v", r.status, r.body)
	}
}

// /v1/rooms* 는 세션 인증으로 공개 방은 누구에게나, 비공개 방은 참여자에게만 기록을 준다.
func TestRoomV1Endpoints(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	w.mk("frank", "secret", "private")
	gs := w.feat("grace")
	cs := w.regF("carol", "c2", "ws03", "web")
	w.say("frank", "web", "안녕", "")

	l := w.do("GET", "/v1/rooms", gs.tok, gs.key, nil)
	if l.status != 200 || len(l.body["rooms"].([]any)) != 1 {
		t.Fatalf("grace 방 목록 = %d %v", l.status, l.body)
	}
	h := w.do("GET", "/v1/rooms/web/messages", gs.tok, gs.key, nil)
	if h.status != 200 || len(h.body["messages"].([]any)) != 1 {
		t.Fatalf("grace 기록 = %d %v", h.status, h.body)
	}
	// 비참여자: 공개 방은 읽기 200(본문 공개), 비공개 방은 404 이고 본문이 없다.
	if r := w.do("GET", "/v1/rooms/web/messages", cs.tok, cs.key, nil); r.status != 200 || !mapHas(r.body, "안녕") {
		t.Errorf("carol 공개 방 기록 = %d %v", r.status, r.body)
	}
	if r := w.do("GET", "/v1/rooms/secret", cs.tok, cs.key, nil); r.status != 404 {
		t.Errorf("carol 비공개 방 = %d %v", r.status, r.body)
	}
	if r := w.do("GET", "/v1/rooms/secret/messages", cs.tok, cs.key, nil); r.status != 404 || hasTextKey(r.body) {
		t.Errorf("carol 비공개 방 기록 = %d %v", r.status, r.body)
	}
}

// 콘솔 글도 mention 을 받는다(사람 턴이므로 깨운다).
func TestRoomConsolePostMention(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	gs := w.feat("grace")
	r := w.post(w.cs["frank"], "/console/api/rooms/web/messages", map[string]any{"text": "grace 봐 줘", "mention": []string{"grace"}})
	if r.status != 201 {
		t.Fatalf("콘솔 언급 글 = %d %s", r.status, r.raw)
	}
	if got := strs(r.body["mentioned"]); len(got) != 1 || got[0] != gs.name {
		t.Errorf("mentioned = %v", got)
	}
	if in := w.inbox(gs); len(in) != 1 {
		t.Errorf("grace inbox = %v", in)
	}
}

// feat 는 월드가 미리 등록해 둔 세션이 rooms 기능을 알리게 한다(heartbeat).
func (w *roomWorld) feat(who string) sess {
	w.t.Helper()
	s := w.sess[who]
	if r := w.do("POST", "/v1/sessions/heartbeat", s.tok, s.key, map[string]any{"features": []string{"rooms"}}); r.status != 200 {
		w.t.Fatalf("heartbeat: %d %v", r.status, r.body)
	}
	return s
}

// 콘솔·브리지가 기대하는 응답 모양: 상세는 평평하고, 콘솔 글 응답은 기록 항목과 같으며, /v1 메시지에 seq 가 있다.
func TestRoomResponseShapes(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	gs := w.feat("grace")

	d := w.get(w.cs["grace"], "/console/api/rooms/web")
	if d.status != 200 || d.body["slug"] != "web" || d.body["role"] != "member" || d.body["owner"] != "frank" {
		t.Fatalf("상세 = %d %s", d.status, d.raw)
	}
	if d.body["room"] != nil {
		t.Errorf("중첩 room 이 있다: %v", d.body["room"])
	}
	if ms, ok := d.body["members"].([]any); !ok || len(ms) != 2 {
		t.Errorf("members = %v", d.body["members"])
	}
	if got := strs(d.body["mentionable_sessions"]); len(got) != 2 || got[1] != gs.name {
		t.Errorf("mentionable_sessions = %v", d.body["mentionable_sessions"])
	}
	// 비참여자: role "" 이고 언급 가능한 세션은 비어 있다.
	if d := w.get(w.cs["carol"], "/console/api/rooms/web"); d.status != 200 || d.body["role"] != "" || len(strs(d.body["mentionable_sessions"])) != 0 {
		t.Errorf("비참여자 상세 = %d %s", d.status, d.raw)
	}

	r := w.post(w.cs["frank"], "/console/api/rooms/web/messages", map[string]any{"text": "안녕", "mention": []string{"grace"}})
	if r.status != 201 || r.body["id"] == nil || r.body["seq"] == nil || r.body["thread_id"] == nil || r.body["created_at"] == nil || r.body["text"] != "안녕" {
		t.Fatalf("콘솔 글 응답 = %d %s", r.status, r.raw)
	}
	if f, _ := r.body["from"].(map[string]any); f == nil || f["person"] != "frank" {
		t.Errorf("from = %v", r.body["from"])
	}
	if got := strs(r.body["mentioned"]); len(got) != 1 || got[0] != gs.name {
		t.Errorf("mentioned = %v", r.body["mentioned"])
	}
	h := w.do("GET", "/v1/rooms/web/messages", gs.tok, gs.key, nil)
	if hm, _ := h.body["messages"].([]any); len(hm) != 1 || hm[0].(map[string]any)["room"] != "web" {
		t.Errorf("기록 room 필드 = %v", h.body)
	}
	if ch := w.get(w.cs["frank"], "/console/api/rooms/web/messages"); !strings.Contains(string(ch.raw), `"room":"web"`) {
		t.Errorf("콘솔 기록 room 필드 = %s", ch.raw)
	}
	m := w.do("GET", "/v1/messages/"+r.body["id"].(string), gs.tok, gs.key, nil)
	if m.status != 200 || m.body["seq"] != r.body["seq"] || m.body["room"] != "web" {
		t.Errorf("/v1/messages seq/room = %d %v", m.status, m.body)
	}
	// 방이 아닌 메시지에는 seq 를 싣지 않는다.
	o := w.send(w.sess["frank"], map[string]any{"to": []string{gs.name}})
	if om := w.do("GET", "/v1/messages/"+o.body["id"].(string), gs.tok, gs.key, nil); om.status != 200 || om.body["seq"] != nil {
		t.Errorf("일반 메시지 = %d %v", om.status, om.body)
	}
	if e := w.do("GET", "/v1/rooms/nope", gs.tok, gs.key, nil); e.status != 404 || e.body["error"] != "room_not_found" {
		t.Errorf("없는 방 = %d %v", e.status, e.body)
	}
}

// 발신자별 깨우기 몫: 한 사람은 방 예산이 남아 있어도 10분에 4개까지만 깨울 수 있다.
func TestRoomWakeSenderShare(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	gs := w.feat("grace")
	fs := w.feat("frank")
	for i := 1; i <= 5; i++ {
		r := w.send(fs, map[string]any{"to": []string{"#web"}, "text": fmt.Sprintf("m%d", i), "mention": []string{"grace"}})
		limited := r.body["wake_limited"] == true
		if r.status != 201 || limited != (i == 5) {
			t.Fatalf("%d번째 = %d %v", i, r.status, r.body)
		}
	}
	var n int
	w.rawDB().QueryRow(`SELECT COUNT(*) FROM recipients WHERE session_name=? AND wake=1`, gs.name).Scan(&n)
	if n != 4 {
		t.Errorf("wake=1 행 = %d", n)
	}
}

// 보안 리뷰 수정: 관리자는 비참여자를 owner 로 만들 수 없고, 방 만들기 상한은 owner 수로 센다.
func TestRoomOwnerAndLimitsHardening(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "secret", "private")
	if r := w.apost(w.ac, "/console/api/admin/rooms/secret/owner", map[string]any{"person": "carol"}); r.status != 400 || r.body["error"] != "not_member" {
		t.Fatalf("비참여자 owner = %d %s", r.status, r.raw)
	}
	if r := w.get(w.cs["carol"], "/console/api/rooms/secret/messages"); r.status != 404 {
		t.Errorf("carol 비공개 방 = %d", r.status)
	}
	w.post(w.cs["frank"], "/console/api/rooms/secret/members", map[string]any{"person": "grace"})
	if r := w.apost(w.ac, "/console/api/admin/rooms/secret/owner", map[string]any{"person": "grace"}); r.status != 200 {
		t.Fatalf("owner = %d %s", r.status, r.raw)
	}
	if h := w.get(w.cs["grace"], "/console/api/rooms/secret/messages"); !strings.Contains(string(h.raw), "owner 로 지정했다") {
		t.Errorf("system 글 없음: %s", h.raw)
	}
	// 만들기 상한은 owner 로 가진 방 수(20)이고, 하루 10개 한도가 먼저 걸리는 사람은 429 다.
	// 이름 중복 확인은 한도 뒤에 한다: 한도를 다 쓴 사람이 남의 비공개 방 이름을 알아낼 수 없다(둘 다 같은 오류).
	for i := 0; i < 10; i++ {
		w.mk("dave", fmt.Sprintf("dv-%c", 'a'+i), "public")
	}
	a := w.mk("dave", "secret", "public")
	b := w.mk("dave", "nonexist", "public")
	if a.status != 429 || a.status != b.status || a.body["error"] != b.body["error"] {
		t.Errorf("이름 존재 여부가 드러난다: %d %v / %d %v", a.status, a.body["error"], b.status, b.body["error"])
	}
}

// 보안 리뷰 수정: .console 언급 거부, /v1 에서 system 원글 답장 금지, 방 글 존재 은닉.
func TestRoomHardeningMisc(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	fs := w.feat("frank")
	if r := w.send(fs, map[string]any{"to": []string{"#web"}, "mention": []string{"grace.console"}}); r.status != 400 || r.body["error"] != "invalid_recipient" {
		t.Errorf(".console 언급 = %d %v", r.status, r.body)
	}
	r := w.say("frank", "web", "비밀", "")
	cs := w.register(w.tok["carol"], "c9", "pc", "x")
	x := w.send(cs, map[string]any{"to": []string{"grace"}, "kind": "reply", "reply_to": r.body["id"]})
	if x.status != 400 || x.body["error"] != "invalid_reply_to" || strings.Contains(fmt.Sprint(x.body["message"]), "방") {
		t.Errorf("비참여자 일반 reply_to = %d %v", x.status, x.body)
	}
	if a := w.do("POST", "/v1/messages/"+r.body["id"].(string)+"/ack", cs.tok, cs.key, nil); a.status != 404 {
		t.Errorf("비참여자 ack = %d", a.status)
	}
	gs := w.feat("grace")
	db := w.rawDB()
	if _, err := db.Exec(`INSERT INTO messages(id, thread_id, from_person, from_session, kind, subject, body, ttl_seconds, expires_at, origin, created_at)
		VALUES('SYS1','SYS1','system','system','system','s','b',60,4102444800000000000,'system',1)`); err != nil {
		t.Fatal(err)
	}
	db.Exec(`INSERT INTO recipients(message_id, session_name, person) VALUES('SYS1',?,'grace')`, gs.name)
	if x := w.send(gs, map[string]any{"to": []string{w.sess["frank"].name}, "kind": "reply", "reply_to": "SYS1"}); x.status != 400 || x.body["error"] != "cannot_reply_system" {
		t.Errorf("system 답장 = %d %v", x.status, x.body)
	}
}
