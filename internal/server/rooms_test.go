package server_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"baton/internal/store"
)

// roomWorld 는 방 시험의 공통 준비다: frank·grace·carol·dave·erin 과 관리자 boss.
type roomWorld struct {
	*env
	tok  map[string]string
	cs   map[string]csess
	ac   asess
	sess map[string]sess // frank·grace 의 Claude 세션
}

func newRoomWorld(t *testing.T) *roomWorld {
	t.Helper()
	e := newEnv(t, 300*time.Millisecond, time.Millisecond)
	w := &roomWorld{env: e, tok: map[string]string{}, cs: map[string]csess{}, sess: map[string]sess{}}
	for _, p := range []string{"frank", "grace", "carol", "dave", "erin"} {
		w.tok[p] = e.person(p)
		w.cs[p] = e.consoleLogin(w.tok[p], p)
	}
	w.ac = e.adminLogin("boss")
	w.sess["frank"] = e.register(w.tok["frank"], "f1", "mbp", "api")
	w.sess["grace"] = e.register(w.tok["grace"], "g1", "ws01", "web")
	return w
}

func (w *roomWorld) mk(who, slug, vis string) cresp {
	w.t.Helper()
	return w.post(w.cs[who], "/console/api/rooms", map[string]any{"slug": slug, "topic": "주제 " + slug, "visibility": vis})
}

func (w *roomWorld) say(who, slug, text string, replyTo string) cresp {
	w.t.Helper()
	b := map[string]any{"text": text}
	if replyTo != "" {
		b["reply_to"] = replyTo
	}
	return w.post(w.cs[who], "/console/api/rooms/"+slug+"/messages", b)
}

func (w *roomWorld) join(who, slug string) cresp {
	return w.post(w.cs[who], "/console/api/rooms/"+slug+"/join", map[string]any{})
}

func (w *roomWorld) audit(sub string) bool { return w.hasAudit(sub) }

// 방 이름 규칙: 형식·예약어·기존 사람 id·중복(보관 포함), 방 만들기 한도.
func TestRoomCreateNames(t *testing.T) {
	w := newRoomWorld(t)
	if r := w.mk("frank", "web-team", "public"); r.status != 201 || r.body["slug"] != "web-team" || r.body["role"] != "owner" || r.body["member"] != true {
		t.Fatalf("만들기 = %d %s", r.status, r.raw)
	}
	for _, bad := range []string{"a", "Web", "web_team", "web--team", "web-", "1web", "all", "everyone", "here", "admin", "system", "console", "baton", "grace", "frank", strings.Repeat("a", 33)} {
		if r := w.mk("frank", bad, "public"); r.status != 400 || r.body["error"] != "invalid_room_name" {
			t.Errorf("%q = %d %s", bad, r.status, r.raw)
		}
	}
	if r := w.mk("grace", "web-team", "public"); r.status != 409 || r.body["error"] != "room_exists" {
		t.Errorf("중복 = %d %s", r.status, r.raw)
	}
	if r := w.mk("frank", "ok-room", "secret"); r.status != 400 {
		t.Errorf("visibility = %d", r.status)
	}
	// 보관한 방 이름도 계속 예약된다.
	if r := w.post(w.cs["frank"], "/console/api/rooms/web-team/archive", map[string]any{}); r.status != 200 {
		t.Fatalf("보관 = %d %s", r.status, r.raw)
	}
	if r := w.mk("grace", "web-team", "public"); r.status != 409 || r.body["error"] != "room_exists" {
		t.Errorf("보관된 이름 재사용 = %d %s", r.status, r.raw)
	}
	// 사람당 하루 10개.
	for i := 0; i < 9; i++ {
		if r := w.mk("carol", fmt.Sprintf("room-%c", 'a'+i), "public"); r.status != 201 {
			t.Fatalf("carol %d = %d %s", i, r.status, r.raw)
		}
	}
	if r := w.mk("carol", "room-z", "public"); r.status != 201 {
		t.Fatalf("10번째 = %d %s", r.status, r.raw)
	}
	if r := w.mk("carol", "room-y", "public"); r.status != 429 || r.body["error"] != "rate_limited" {
		t.Fatalf("11번째 = %d %s", r.status, r.raw)
	}
	if !w.audit("room.create") {
		t.Fatal("room.create 감사 없음")
	}
	// 주제의 토큰 패턴은 거부한다.
	if r := w.post(w.cs["dave"], "/console/api/rooms", map[string]any{"slug": "tok-room", "topic": "btk_x_" + strings.Repeat("A", 43)}); r.status != 422 {
		t.Errorf("토큰 주제 = %d %s", r.status, r.raw)
	}
}

// 참여·나가기·owner 관리·보관과 공개 범위.
func TestRoomMembership(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "pub", "public")
	w.mk("frank", "priv", "private")

	// 공개 방은 비참여자에게도 보이고 스스로 들어갈 수 있다. 비공개 방은 존재도 모른다.
	if r := w.get(w.cs["carol"], "/console/api/rooms"); r.status != 200 {
		t.Fatal(r.status)
	} else if raw := string(r.raw); !strings.Contains(raw, `"pub"`) || strings.Contains(raw, "priv") {
		t.Fatalf("carol 의 방 목록 = %s", raw)
	}
	if r := w.get(w.cs["carol"], "/console/api/rooms/pub"); r.status != 200 || r.body["members"] == nil {
		t.Fatalf("공개 방 상세 = %d %s", r.status, r.raw)
	}
	if r := w.get(w.cs["carol"], "/console/api/rooms/priv"); r.status != 404 || r.body["error"] != "room_not_found" {
		t.Fatalf("비공개 방 상세 = %d %s", r.status, r.raw)
	}
	if r := w.get(w.cs["carol"], "/console/api/rooms/nope"); r.status != 404 {
		t.Fatalf("없는 방 = %d", r.status)
	}
	for _, p := range []string{"/console/api/rooms/priv/join", "/console/api/rooms/priv/leave", "/console/api/rooms/priv/archive", "/console/api/rooms/priv/messages"} {
		var r cresp
		if strings.HasSuffix(p, "messages") {
			r = w.get(w.cs["carol"], p)
		} else {
			r = w.post(w.cs["carol"], p, map[string]any{})
		}
		if r.status != 404 {
			t.Errorf("%s = %d %s", p, r.status, r.raw)
		}
	}
	if r := w.join("carol", "priv"); r.status != 404 {
		t.Fatalf("비공개 join = %d", r.status)
	}
	if r := w.join("carol", "pub"); r.status != 200 || r.body["member"] != true {
		t.Fatalf("공개 join = %d %s", r.status, r.raw)
	}
	if r := w.join("carol", "pub"); r.status != 409 || r.body["error"] != "already_member" {
		t.Fatalf("중복 join = %d %s", r.status, r.raw)
	}

	// owner 만 추가·내보내기·보관. 관리자·비활성 사람은 넣을 수 없다.
	add := func(who, slug, person string) cresp {
		return w.post(w.cs[who], "/console/api/rooms/"+slug+"/members", map[string]any{"person": person})
	}
	if r := add("carol", "pub", "dave"); r.status != 403 || r.body["error"] != "not_owner" {
		t.Fatalf("비owner 추가 = %d %s", r.status, r.raw)
	}
	if r := add("frank", "priv", "dave"); r.status != 200 {
		t.Fatalf("owner 추가 = %d %s", r.status, r.raw)
	}
	if r := add("frank", "priv", "dave"); r.status != 409 {
		t.Fatalf("중복 추가 = %d", r.status)
	}
	if r := add("frank", "priv", "boss"); r.status != 403 || r.body["error"] != "target_admin" {
		t.Fatalf("관리자 추가 = %d %s", r.status, r.raw)
	}
	if r := add("frank", "priv", "nobody"); r.status != 404 {
		t.Fatalf("없는 사람 추가 = %d", r.status)
	}
	w.db.Update(func(tx *store.Tx) error { _, err := tx.DisablePerson("erin"); return err })
	if r := add("frank", "priv", "erin"); r.status != 409 || r.body["error"] != "person_disabled" {
		t.Fatalf("비활성 추가 = %d %s", r.status, r.raw)
	}
	// 비공개 방 참여자는 이제 방을 본다.
	if r := w.get(w.cs["dave"], "/console/api/rooms/priv"); r.status != 200 {
		t.Fatalf("추가된 사람 = %d", r.status)
	}
	rm := func(who, slug, person string) cresp {
		return w.post(w.cs[who], "/console/api/rooms/"+slug+"/members/"+person+"/remove", map[string]any{})
	}
	if r := rm("dave", "priv", "frank"); r.status != 403 || r.body["error"] != "not_owner" {
		t.Fatalf("비owner 내보내기 = %d %s", r.status, r.raw)
	}
	if r := rm("frank", "priv", "dave"); r.status != 200 {
		t.Fatalf("내보내기 = %d %s", r.status, r.raw)
	}
	if r := rm("frank", "priv", "dave"); r.status != 404 {
		t.Fatalf("없는 참여자 내보내기 = %d", r.status)
	}
	if r := w.get(w.cs["dave"], "/console/api/rooms/priv"); r.status != 404 {
		t.Fatalf("내보낸 뒤 비공개 방 = %d", r.status)
	}
	// 나가기와 보관: 보관한 방은 읽기 전용이고 들어가기·추가가 막힌다.
	if r := w.post(w.cs["carol"], "/console/api/rooms/pub/leave", map[string]any{}); r.status != 200 {
		t.Fatalf("나가기 = %d %s", r.status, r.raw)
	}
	if r := w.post(w.cs["carol"], "/console/api/rooms/pub/leave", map[string]any{}); r.status != 403 || r.body["error"] != "not_member" {
		t.Fatalf("두 번 나가기 = %d %s", r.status, r.raw)
	}
	if r := w.post(w.cs["carol"], "/console/api/rooms/pub/archive", map[string]any{}); r.status != 403 {
		t.Fatalf("비참여자 보관 = %d", r.status)
	}
	if r := w.post(w.cs["frank"], "/console/api/rooms/pub/archive", map[string]any{}); r.status != 200 {
		t.Fatalf("보관 = %d %s", r.status, r.raw)
	}
	if r := w.join("carol", "pub"); r.status != 409 || r.body["error"] != "room_archived" {
		t.Fatalf("보관된 방 join = %d %s", r.status, r.raw)
	}
	if r := add("frank", "pub", "dave"); r.status != 409 || r.body["error"] != "room_archived" {
		t.Fatalf("보관된 방 추가 = %d %s", r.status, r.raw)
	}
	if r := w.say("frank", "pub", "보관 뒤 글", ""); r.status != 409 || r.body["error"] != "room_archived" {
		t.Fatalf("보관된 방 글 = %d %s", r.status, r.raw)
	}
	if r := w.get(w.cs["frank"], "/console/api/rooms/pub/messages"); r.status != 200 {
		t.Fatalf("보관된 방 읽기 = %d", r.status)
	}
	for _, a := range []string{"room.member_add", "room.member_remove", "room.archive"} {
		if !w.audit(a) {
			t.Errorf("감사 %s 없음", a)
		}
	}
	// 보관된 공개 방은 비참여자 목록에 나오지 않는다.
	if r := w.get(w.cs["dave"], "/console/api/rooms"); strings.Contains(string(r.raw), `"pub"`) {
		t.Errorf("보관된 공개 방이 목록에 있다: %s", r.raw)
	}
}

// 방 글쓰기: 콘솔·세션, 입력 거부(섞기·ack·참여·보관·형식), 기록 페이지네이션, 읽음 커서.
func TestRoomPostingAndHistory(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	fs, gs := w.sess["frank"], w.sess["grace"]

	r := w.say("frank", "web", "첫 글", "")
	if r.status != 201 || r.body["room"] != "web" {
		t.Fatalf("콘솔 글 = %d %s", r.status, r.raw)
	}
	if to := r.body["to"].([]any); len(to) != 1 || to[0] != "#web" {
		t.Fatalf("to = %v", to)
	}
	root := r.body["id"].(string)
	tid := r.body["thread_id"].(string)
	// 세션 글(사람 턴)과 답장.
	sr := w.send(gs, map[string]any{"to": []string{"#web"}, "text": "세션 글", "subject": ""})
	if sr.status != 201 || sr.body["room"] != "web" {
		t.Fatalf("세션 글 = %d %v", sr.status, sr.body)
	}
	rr := w.send(gs, map[string]any{"to": []string{"#web"}, "kind": "reply", "reply_to": root, "text": "답글"})
	if rr.status != 201 || rr.body["thread_id"] != tid {
		t.Fatalf("답장 = %d %v", rr.status, rr.body)
	}
	if rr.body["ai_hop"].(float64) != 0 {
		t.Fatalf("사람 턴 hop = %v", rr.body["ai_hop"])
	}

	// 입력 거부.
	for _, c := range []struct {
		name   string
		body   map[string]any
		status int
		code   string
	}{
		{"섞기", map[string]any{"to": []string{"#web", "grace"}}, 400, "room_exclusive"},
		{"섞기2", map[string]any{"to": []string{"frank.mbp.api", "#web"}}, 400, "room_exclusive"},
		{"ack", map[string]any{"to": []string{"#web"}, "ack_required": true}, 400, "room_no_ack"},
		{"없는 방", map[string]any{"to": []string{"#nope"}}, 404, "room_not_found"},
		{"형식", map[string]any{"to": []string{"#Bad_Name"}}, 400, "invalid_recipient"},
		{"방 밖 답장 대상", map[string]any{"to": []string{"#web"}, "kind": "reply", "reply_to": "01NOSUCHMESSAGE"}, 400, "invalid_reply_to"},
	} {
		r := w.send(fs, c.body)
		if r.status != c.status || r.body["error"] != c.code {
			t.Errorf("%s = %d %v", c.name, r.status, r.body)
		}
	}
	// 다른 방의 글에는 답장할 수 없고, 방 글에는 방 밖 수신자로 답장할 수 없다.
	w.mk("grace", "other", "public")
	if r := w.send(gs, map[string]any{"to": []string{"#other"}, "kind": "reply", "reply_to": root, "text": "x"}); r.status != 400 || r.body["error"] != "invalid_reply_to" {
		t.Errorf("다른 방 답장 = %d %v", r.status, r.body)
	}
	if r := w.send(gs, map[string]any{"to": []string{fs.name}, "kind": "reply", "reply_to": root, "text": "x"}); r.status != 400 || r.body["error"] != "invalid_reply_to" {
		t.Errorf("방 글에 방 밖 답장 = %d %v", r.status, r.body)
	}
	// 비참여자는 쓸 수 없다(공개 방 403, 비공개 방 404).
	cs := w.register(w.tok["carol"], "c1", "pc", "x")
	if r := w.send(cs, map[string]any{"to": []string{"#web"}}); r.status != 403 || r.body["error"] != "not_member" {
		t.Errorf("비참여자 = %d %v", r.status, r.body)
	}
	w.mk("frank", "secret", "private")
	if r := w.send(cs, map[string]any{"to": []string{"#secret"}}); r.status != 404 || r.body["error"] != "room_not_found" {
		t.Errorf("비공개 비참여자 = %d %v", r.status, r.body)
	}
	if r := w.say("carol", "web", "x", ""); r.status != 403 || r.body["error"] != "not_member" {
		t.Errorf("콘솔 비참여자 = %d %s", r.status, r.raw)
	}
	// dedup 재요청에도 방 응답이 유지된다.
	d1 := w.send(fs, map[string]any{"to": []string{"#web"}, "text": "dd", "dedup_key": "k1"})
	d2 := w.send(fs, map[string]any{"to": []string{"#web"}, "text": "dd", "dedup_key": "k1"})
	if d1.status != 201 || d2.status != 200 || d2.body["id"] != d1.body["id"] || d2.body["room"] != "web" {
		t.Errorf("dedup = %d %v / %d %v", d1.status, d1.body, d2.status, d2.body)
	}

	// 기록: 오름차순 한 쪽, next_before 로 더 오래된 글. 새 참여자도 전체 기록을 본다.
	for i := 0; i < 5; i++ {
		w.say("frank", "web", fmt.Sprintf("글 %d", i), "")
	}
	pg := w.get(w.cs["grace"], "/console/api/rooms/web/messages?limit=3")
	msgs := pg.body["messages"].([]any)
	if pg.status != 200 || len(msgs) != 3 || msgs[2].(map[string]any)["text"] != "글 4" || pg.body["next_before"].(float64) == 0 {
		t.Fatalf("첫 쪽 = %d %s", pg.status, pg.raw)
	}
	nb := int64(pg.body["next_before"].(float64))
	pg2 := w.get(w.cs["grace"], fmt.Sprintf("/console/api/rooms/web/messages?limit=100&before=%d", nb))
	older := pg2.body["messages"].([]any)
	if pg2.status != 200 || len(older) == 0 || older[0].(map[string]any)["text"] != "첫 글" || pg2.body["next_before"].(float64) != 0 {
		t.Fatalf("둘째 쪽 = %d %s", pg2.status, pg2.raw)
	}
	if x := w.get(w.cs["grace"], "/console/api/rooms/web/messages?limit=0"); x.status != 400 {
		t.Errorf("limit=0 = %d", x.status)
	}
	w.join("dave", "web")
	if x := w.get(w.cs["dave"], "/console/api/rooms/web/messages"); !bytes.Contains(x.raw, []byte("첫 글")) {
		t.Errorf("나중에 들어온 사람이 기록을 못 본다: %s", x.raw)
	}

	// 안 읽음과 읽음 커서(앞으로만, 감사는 1분 1행).
	room := w.get(w.cs["grace"], "/console/api/rooms/web")
	if room.status != 200 {
		t.Fatal(room.status)
	}
	list := w.get(w.cs["dave"], "/console/api/rooms")
	var unread float64 = -1
	for _, x := range list.body["rooms"].([]any) {
		if x.(map[string]any)["slug"] == "web" {
			unread = x.(map[string]any)["unread"].(float64)
		}
	}
	if unread != 0 { // 방금 들어온 사람은 기존 기록이 안 읽음이 아니다
		t.Errorf("새 참여자 unread = %v", unread)
	}
	w.say("frank", "web", "새 글", "")
	x := w.post(w.cs["dave"], "/console/api/rooms/web/read", map[string]any{"seq": 0})
	if x.status != 200 || x.body["unread"].(float64) != 1 {
		t.Fatalf("read(0) = %d %s", x.status, x.raw)
	}
	x = w.post(w.cs["dave"], "/console/api/rooms/web/read", map[string]any{"seq": 1 << 40})
	if x.status != 200 || x.body["unread"].(float64) != 0 {
		t.Fatalf("read(끝) = %d %s", x.status, x.raw)
	}
	x = w.post(w.cs["dave"], "/console/api/rooms/web/read", map[string]any{"seq": 1})
	if x.status != 200 || x.body["unread"].(float64) != 0 {
		t.Fatalf("커서가 뒤로 갔다 = %d %s", x.status, x.raw)
	}
	if x := w.post(w.cs["carol"], "/console/api/rooms/web/read", map[string]any{"seq": 1}); x.status != 403 {
		t.Errorf("비참여자 read = %d", x.status)
	}
	if !w.audit("room.read") {
		t.Error("room.read 감사 없음")
	}
	if !w.audit(`"room":"web"`) {
		t.Error("send 감사에 room 이 없다")
	}
}

// addMember 는 비공개 방에도 참여자를 넣는다(초대 흐름이 없어 저장소에 직접 넣는다).
func (w *roomWorld) addMember(who, slug string) {
	w.t.Helper()
	err := w.db.Update(func(tx *store.Tx) error {
		room, ok, err := tx.RoomBySlug(slug)
		if err != nil || !ok {
			return fmt.Errorf("방 없음 %s %v", slug, err)
		}
		return tx.AddRoomMember(room.ID, who, store.RoleMember)
	})
	if err != nil {
		w.t.Fatal(err)
	}
}

// 비공개 방: 비참여자·나간 사람·퇴사자·관리자는 방 글의 본문을 어떤 엔드포인트로도 얻지 못한다(봉투도 보이지 않는다).
// 공개 방: 비참여자·나간 사람도 읽기는 되지만(party=false) 쓰기·답장·ack 는 거부된다. 퇴사자·관리자는 어느 쪽이든 막힌다.
func TestRoomAccessDenied(t *testing.T) {
	t.Run("private", func(t *testing.T) { roomAccessDenied(t, "private") })
	t.Run("public", func(t *testing.T) { roomAccessDenied(t, "public") })
}

func roomAccessDenied(t *testing.T, vis string) {
	w := newRoomWorld(t)
	w.mk("frank", "web", vis)
	for _, p := range []string{"grace", "dave", "erin"} {
		w.addMember(p, "web")
	}
	const secret = "SECRET-ROOM-TEXT"
	root := w.say("frank", "web", secret+"-1", "")
	id, tid := root.body["id"].(string), root.body["thread_id"].(string)
	w.send(w.sess["grace"], map[string]any{"to": []string{"#web"}, "kind": "reply", "reply_to": id, "text": secret + "-2"})
	w.send(w.sess["grace"], map[string]any{"to": []string{"#web"}, "subject": secret + "-subject", "text": "t"})

	// 참여자는 본다.
	if x := w.get(w.cs["grace"], "/console/api/messages/"+id); x.status != 200 || x.body["text"] != secret+"-1" {
		t.Fatalf("참여자 열람 = %d %s", x.status, x.raw)
	}
	if x := w.get(w.cs["grace"], "/console/api/threads/"+tid); x.status != 200 || !bytes.Contains(x.raw, []byte(secret+"-2")) {
		t.Fatalf("참여자 스레드 = %d %s", x.status, x.raw)
	}
	// dave 는 나가고 erin 은 퇴사한다.
	if x := w.post(w.cs["dave"], "/console/api/rooms/web/leave", map[string]any{}); x.status != 200 {
		t.Fatal(x.status)
	}
	daveSess := w.register(w.tok["dave"], "d1", "pc", "x")
	carolSess := w.register(w.tok["carol"], "c1", "pc", "x")
	erinSess := w.register(w.tok["erin"], "e1", "pc", "x")
	if err := w.db.Update(func(tx *store.Tx) error { _, err := tx.DisablePerson("erin"); return err }); err != nil {
		t.Fatal(err)
	}

	deny := func(name string, r cresp, want ...int) {
		t.Helper()
		ok := false
		for _, s := range want {
			ok = ok || r.status == s
		}
		if !ok {
			t.Errorf("%s = %d %s (기대 %v)", name, r.status, r.raw, want)
		}
		if bytes.Contains(r.raw, []byte("SECRET")) || bytes.Contains(r.raw, []byte(id)) && r.status < 300 {
			t.Errorf("%s 응답에 방 글이 있다: %s", name, r.raw)
		}
		if r.body != nil && hasTextKey(r.body) {
			t.Errorf("%s 응답에 text 키가 있다: %s", name, r.raw)
		}
	}
	// read 는 읽기 경로의 기대다: 비공개 방은 404(존재 숨김), 공개 방은 200 이고 본문이 보인다.
	read := func(name string, r cresp) {
		t.Helper()
		if vis == "public" {
			if r.status != 200 || !bytes.Contains(r.raw, []byte("SECRET")) {
				t.Errorf("%s = %d %s (공개 방 읽기)", name, r.status, r.raw)
			}
			return
		}
		deny(name, r, 404)
	}
	for _, who := range []string{"carol", "dave"} { // 비참여자, 나간 사람: 콘솔 세션은 살아 있다
		c := w.cs[who]
		read(who+" message", w.get(c, "/console/api/messages/"+id))
		if vis == "public" { // envelope 은 본문 없는 봉투다
			if x := w.get(c, "/console/api/envelopes/"+id); x.status != 200 || x.body["party"] != false {
				t.Errorf("%s envelope = %d %s", who, x.status, x.raw)
			}
		} else {
			deny(who+" envelope", w.get(c, "/console/api/envelopes/"+id), 404)
		}
		read(who+" thread", w.get(c, "/console/api/threads/"+tid))
		deny(who+" reply", w.post(c, "/console/api/messages/"+id+"/reply", map[string]any{"text": "x"}), 403, 404)
		deny(who+" ack", w.post(c, "/console/api/messages/"+id+"/ack", map[string]any{}), 403, 404)
		read(who+" room messages", w.get(c, "/console/api/rooms/web/messages"))
		deny(who+" room post", w.say(who, "web", "x", ""), 403, 404)
		deny(who+" room reply", w.say(who, "web", "x", id), 403, 404)
		if r := w.post(c, "/console/api/rooms/web/read", map[string]any{"seq": 1}); r.status != 403 && r.status != 404 {
			t.Errorf("%s room read = %d %s", who, r.status, r.raw)
		}
		for _, p := range []string{"/console/api/team", "/console/api/mine?box=in", "/console/api/mine?box=out", "/console/api/team?person=frank", "/console/api/team/summary", "/console/api/team/kpi"} {
			deny(who+" "+p, w.get(c, p), 200)
			if x := w.get(c, p); bytes.Contains(x.raw, []byte(id)) {
				t.Errorf("%s %s 에 방 글 id 가 있다", who, p)
			}
		}
	}
	// 퇴사자: 콘솔 세션·토큰이 모두 무효다.
	deny("erin message", w.get(w.cs["erin"], "/console/api/messages/"+id), 401)
	deny("erin room", w.get(w.cs["erin"], "/console/api/rooms/web/messages"), 401)
	if r := w.send(erinSess, map[string]any{"to": []string{"#web"}}); r.status != 401 {
		t.Errorf("erin v1 send = %d %v", r.status, r.body)
	}
	// 관리자: 개인 콘솔 세션이 없다. 관리 화면은 메타데이터만 준다.
	boss := csess{"boss", w.ac.cookie, w.ac.csrf}
	deny("boss message", w.get(boss, "/console/api/messages/"+id), 401)
	deny("boss rooms", w.get(boss, "/console/api/rooms"), 401)
	deny("boss room messages", w.get(boss, "/console/api/rooms/web/messages"), 401)
	ar := w.aget(w.ac, "/console/api/admin/rooms")
	deny("admin rooms", ar, 200)
	if ar.status != 200 || !bytes.Contains(ar.raw, []byte(`"web"`)) {
		t.Errorf("관리자 방 목록 = %d %s", ar.status, ar.raw)
	}
	if bytes.Contains(ar.raw, []byte("subject")) {
		t.Errorf("관리자 방 목록에 제목이 있다: %s", ar.raw)
	}
	if x := w.aget(w.ac, "/console/api/admin/audit"); x.status != 200 || bytes.Contains(x.raw, []byte("SECRET")) {
		t.Errorf("관리자 감사 = %d (본문 노출 확인)", x.status)
	}
	// 일반 사람은 관리 API 를 쓸 수 없다.
	deny("carol admin rooms", w.get(w.cs["carol"], "/console/api/admin/rooms"), 401, 403)

	// 세션 API(/v1): 비참여자의 세션.
	for name, s := range map[string]sess{"carol": carolSess, "dave": daveSess} {
		for _, p := range []string{"/v1/messages/" + id, "/v1/threads/" + tid} {
			r := w.do("GET", p, s.tok, s.key, nil)
			if vis == "public" && (r.status != 200 || !mapHas(r.body, "SECRET")) {
				t.Errorf("%s v1 %s = %d %v (공개 방 읽기)", name, p, r.status, r.body)
			}
			if vis == "private" && (r.status != 404 || mapHas(r.body, "SECRET")) {
				t.Errorf("%s v1 %s = %d %v", name, p, r.status, r.body)
			}
		}
		r := w.send(s, map[string]any{"to": []string{"#web"}, "kind": "reply", "reply_to": id})
		if vis == "public" && (r.status != 403 || r.body["error"] != "not_member") {
			t.Errorf("%s v1 reply = %d %v", name, r.status, r.body)
		}
		if vis == "private" && r.status != 403 && r.status != 404 {
			t.Errorf("%s v1 reply = %d %v", name, r.status, r.body)
		}
	}
	// 참여자의 세션은 읽는다.
	if r := w.do("GET", "/v1/messages/"+id, w.sess["grace"].tok, w.sess["grace"].key, nil); r.status != 200 || r.body["room"] != "web" {
		t.Errorf("참여자 v1 message = %d %v", r.status, r.body)
	}
	// inbox 는 방 글을 수신 행 없이 주지 않는다.
	for _, s := range []sess{w.sess["frank"], w.sess["grace"], carolSess} {
		if in := w.inbox(s); len(in) != 0 {
			t.Errorf("%s inbox = %v", s.name, in)
		}
	}
}

func mapHas(m map[string]any, sub string) bool { return strings.Contains(fmt.Sprint(m), sub) }

// 방 글은 팀 현황·요약·KPI·변경 커서에 나타나지 않고, 참여하지 않은 방의 글은 커서도 바꾸지 않는다.
func TestRoomExcludedFromTeamViews(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.mk("grace", "mine", "public")
	before := w.get(w.cs["carol"], "/console/api/changes").body["cursor"]
	sumBefore := w.get(w.cs["carol"], "/console/api/team/summary").raw
	kpiBefore := w.get(w.cs["carol"], "/console/api/team/kpi").raw

	for i := 0; i < 3; i++ {
		w.say("frank", "web", fmt.Sprintf("t%d", i), "")
	}
	w.send(w.sess["grace"], map[string]any{"to": []string{"#mine"}, "text": "g"})

	if after := w.get(w.cs["carol"], "/console/api/changes").body["cursor"]; after != before {
		t.Errorf("참여하지 않은 방의 글이 커서를 바꿨다: %v -> %v", before, after)
	}
	if string(w.get(w.cs["carol"], "/console/api/team/summary").raw) != string(sumBefore) {
		t.Errorf("요약이 방 글로 바뀌었다")
	}
	if string(w.get(w.cs["carol"], "/console/api/team/kpi").raw) != string(kpiBefore) {
		t.Errorf("KPI 가 방 글로 바뀌었다")
	}
	for _, c := range []string{"frank", "grace", "carol"} {
		for _, p := range []string{"/console/api/team", "/console/api/mine?box=out"} {
			x := w.get(w.cs[c], p)
			if ms, _ := x.body["messages"].([]any); len(ms) != 0 {
				t.Errorf("%s %s 에 방 글이 있다: %s", c, p, x.raw)
			}
		}
	}
	// 참여한 방의 글은 그 사람의 커서를 바꾼다(콘솔이 방을 다시 읽게 한다). 방에 들어가도 바뀐다.
	cur := w.get(w.cs["grace"], "/console/api/changes").body["cursor"]
	w.say("frank", "web", "또", "")
	if w.get(w.cs["grace"], "/console/api/changes").body["cursor"] != cur {
		t.Errorf("참여하지 않은 grace 커서가 바뀌었다")
	}
	w.join("grace", "web")
	cur = w.get(w.cs["grace"], "/console/api/changes").body["cursor"]
	w.say("frank", "web", "또또", "")
	if w.get(w.cs["grace"], "/console/api/changes").body["cursor"] == cur {
		t.Errorf("참여한 방의 글이 커서를 안 바꿨다")
	}
	// 요약의 보낸 수에도 방 글이 없다.
	sum := w.get(w.cs["carol"], "/console/api/team/summary")
	for _, p := range sum.body["people"].([]any) {
		if p.(map[string]any)["sent"].(float64) != 0 {
			t.Errorf("요약 sent = %v", p)
		}
	}
}

// 퇴사하면 모든 방에서 내보낸다. 재활성화해도 되살리지 않는다. 방과 owner 표기는 남고 관리자가 owner 를 지정한다.
func TestRoomDisableRemovesAndAdminOwner(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.mk("frank", "priv", "private")
	w.post(w.cs["frank"], "/console/api/rooms/priv/members", map[string]any{"person": "grace"})
	w.join("grace", "web")

	if x := w.apost(w.ac, "/console/api/admin/persons/frank/disable", map[string]any{"confirm": "frank"}); x.status != 200 {
		t.Fatalf("퇴사 = %d %s", x.status, x.raw)
	}
	if !w.audit(`"via":"disable"`) {
		t.Error("퇴사 방 내보내기 감사 없음")
	}
	var n int
	w.rawDB().QueryRow(`SELECT COUNT(*) FROM room_members WHERE person='frank'`).Scan(&n)
	if n != 0 {
		t.Fatalf("퇴사자가 방에 남았다: %d", n)
	}
	if x := w.apost(w.ac, "/console/api/admin/persons/frank/enable", map[string]any{}); x.status != 200 {
		t.Fatalf("재활성화 = %d", x.status)
	}
	w.rawDB().QueryRow(`SELECT COUNT(*) FROM room_members WHERE person='frank'`).Scan(&n)
	if n != 0 {
		t.Fatal("재활성화가 방 참여를 되살렸다")
	}
	// 관리 화면: 목록·owner 지정·내보내기·보관.
	ls := w.aget(w.ac, "/console/api/admin/rooms")
	if ls.status != 200 || !bytes.Contains(ls.raw, []byte(`"priv"`)) || !bytes.Contains(ls.raw, []byte(`"owner":"frank"`)) {
		t.Fatalf("관리자 목록 = %d %s", ls.status, ls.raw)
	}
	if x := w.apost(w.ac, "/console/api/admin/rooms/priv/owner", map[string]any{"person": "boss"}); x.status != 403 {
		t.Fatalf("관리자를 owner 로 = %d %s", x.status, x.raw)
	}
	if x := w.apost(w.ac, "/console/api/admin/rooms/priv/owner", map[string]any{"person": "grace"}); x.status != 200 {
		t.Fatalf("owner 지정 = %d %s", x.status, x.raw)
	}
	if x := w.post(w.cs["grace"], "/console/api/rooms/priv/members", map[string]any{"person": "carol"}); x.status != 200 {
		t.Fatalf("새 owner 의 추가 = %d %s", x.status, x.raw)
	}
	if x := w.apost(w.ac, "/console/api/admin/rooms/priv/members/carol/remove", map[string]any{}); x.status != 200 {
		t.Fatalf("관리자 내보내기 = %d %s", x.status, x.raw)
	}
	if x := w.apost(w.ac, "/console/api/admin/rooms/priv/members/carol/remove", map[string]any{}); x.status != 404 {
		t.Fatalf("없는 참여자 = %d", x.status)
	}
	if x := w.apost(w.ac, "/console/api/admin/rooms/web/archive", map[string]any{}); x.status != 200 {
		t.Fatalf("관리자 보관 = %d", x.status)
	}
	if x := w.apost(w.ac, "/console/api/admin/rooms/nope/archive", map[string]any{}); x.status != 404 {
		t.Fatalf("없는 방 보관 = %d", x.status)
	}
	for _, a := range []string{"room.owner_set", "room.archive"} {
		if !w.audit(a) {
			t.Errorf("감사 %s 없음", a)
		}
	}
}

// 방 속도: 방당 10분 60건(여러 사람이 채운다). 61번째는 429, 감사 room.rate_limited.
func TestRoomRateLimit(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	people := []string{"grace", "carol", "dave"}
	for _, p := range people {
		w.join(p, "web")
	}
	people = append([]string{"frank"}, people...)
	n := 0
	for _, p := range people[:3] { // 사람당 세션 한도(20)까지 세 사람이 60건을 채운다
		for i := 0; i < 20; i++ {
			if r := w.say(p, "web", fmt.Sprintf("%s-%d", p, i), ""); r.status != 201 {
				t.Fatalf("%s %d번째 = %d %s", p, i, r.status, r.raw)
			}
			n++
		}
	}
	if r := w.say("dave", "web", "61", ""); r.status != 429 || r.body["error"] != "rate_limited" {
		t.Fatalf("61번째(%d건 뒤) = %d %s", n, r.status, r.raw)
	}
	if !w.audit("room.rate_limited") {
		t.Error("room.rate_limited 감사 없음")
	}
	// 10분이 지나면 다시 쓸 수 있다.
	w.clock.Advance(11 * time.Minute)
	if r := w.say("dave", "web", "다시", ""); r.status != 201 {
		t.Fatalf("창이 지난 뒤 = %d %s", r.status, r.raw)
	}
}

// AI 연속 상한: 사람 글 없이 이어진 Claude 세션 글이 8건이면 9번째는 409 room_hop_cap, 타임라인에 system 글은 한 번만, 사람 글이 풀어 준다.
func TestRoomAIStreakCap(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	var ss []sess
	for _, p := range []string{"grace", "carol", "dave"} {
		w.join(p, "web")
		ss = append(ss, w.register(w.tok[p], p[:1]+"1", "pc"+p, "x"))
	}
	post := func(s sess, i int) resp {
		return w.send(s, map[string]any{"to": []string{"#web"}, "text": fmt.Sprintf("ai-%d", i), "mail_turn": true})
	}
	// 세션당 메시지 턴 발송은 4건이 상한이라 세 세션이 3·3·2건을 나눠 8건을 채운다.
	i := 0
	for _, c := range []struct {
		s sess
		n int
	}{{ss[0], 3}, {ss[1], 3}, {ss[2], 2}} {
		for k := 0; k < c.n; k++ {
			i++
			if r := post(c.s, i); r.status != 201 {
				t.Fatalf("AI 글 %d = %d %v", i, r.status, r.body)
			}
		}
	}
	r := post(ss[2], 9)
	if r.status != 409 || r.body["error"] != "room_hop_cap" {
		t.Fatalf("9번째 = %d %v", r.status, r.body)
	}
	if r := post(ss[2], 10); r.status != 409 || r.body["error"] != "room_hop_cap" {
		t.Fatalf("10번째 = %d %v", r.status, r.body)
	}
	hist := w.get(w.cs["frank"], "/console/api/rooms/web/messages")
	if c := strings.Count(string(hist.raw), `"kind":"system"`); c != 1 {
		t.Fatalf("system 글 = %d: %s", c, hist.raw)
	}
	if !w.audit("room.hop_cap") {
		t.Error("room.hop_cap 감사 없음")
	}
	// system 글은 아무도 깨우지 않는다(수신 행 없음).
	for _, s := range ss {
		if in := w.inbox(s); len(in) != 0 {
			t.Errorf("%s inbox = %v", s.name, in)
		}
	}
	// 사람 글이 상한을 풀어 준다.
	if r := w.say("frank", "web", "사람 글", ""); r.status != 201 {
		t.Fatalf("사람 글 = %d", r.status)
	}
	if r := post(ss[0], 11); r.status != 201 {
		t.Fatalf("풀린 뒤 AI 글 = %d %v", r.status, r.body)
	}
}

// 스레드 hop: 방 스레드에서도 AI 턴 답장이 5번째면 409 hop_cap 이고, 알림은 스레드에 글을 쓴 세션에게만 간다.
func TestRoomThreadHopCapNotifiesWritersOnly(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	w.join("carol", "web")
	fs, gs := w.sess["frank"], w.sess["grace"]
	cs := w.register(w.tok["carol"], "c1", "pc", "x") // 방 참여자지만 스레드에는 쓰지 않는다
	root := w.say("frank", "web", "시작", "")
	parent := root.body["id"].(string)
	turns := []sess{gs, fs, gs, fs}
	for i, s := range turns {
		r := w.send(s, map[string]any{"to": []string{"#web"}, "kind": "reply", "reply_to": parent, "text": fmt.Sprintf("r%d", i), "mail_turn": true})
		if r.status != 201 || r.body["ai_hop"].(float64) != float64(i+1) {
			t.Fatalf("답장 %d = %d %v", i, r.status, r.body)
		}
		parent = r.body["id"].(string)
	}
	// 스레드에 쓴 뒤 방을 나간 세션은 알림을 받지 않는다.
	if x := w.post(w.cs["grace"], "/console/api/rooms/web/leave", map[string]any{}); x.status != 200 {
		t.Fatalf("leave = %d %s", x.status, x.raw)
	}
	r := w.send(fs, map[string]any{"to": []string{"#web"}, "kind": "reply", "reply_to": parent, "text": "5번째", "mail_turn": true})
	if r.status != 409 || r.body["error"] != "hop_cap" {
		t.Fatalf("5번째 = %d %v", r.status, r.body)
	}
	// 방 타임라인에는 room_id 를 단 system 글이 정확히 1건이다(작성 세션 수만큼 쌓이지 않는다).
	hist := w.get(w.cs["frank"], "/console/api/rooms/web/messages")
	if c := strings.Count(string(hist.raw), `"kind":"system"`); c != 1 {
		t.Errorf("타임라인 system 글 = %d: %s", c, hist.raw)
	}
	var sysRoom int
	w.rawDB().QueryRow(`SELECT COUNT(*) FROM messages WHERE kind='system' AND room_id<>0 AND thread_id=?`, root.body["thread_id"]).Scan(&sysRoom)
	if sysRoom != 1 {
		t.Errorf("room_id 단 system 글 = %d", sysRoom)
	}
	var dm int
	w.rawDB().QueryRow(`SELECT COUNT(*) FROM messages WHERE kind='system' AND room_id=0 AND thread_id=?`, root.body["thread_id"]).Scan(&dm)
	if dm != 0 {
		t.Errorf("방 밖 system 글 = %d", dm)
	}
	hasSystem := func(s sess) bool {
		for _, m := range w.inbox(s) {
			if m.(map[string]any)["kind"] == "system" {
				return true
			}
		}
		return false
	}
	if !hasSystem(fs) {
		t.Error("스레드에 쓴 세션이 hop_cap 알림을 못 받았다")
	}
	if hasSystem(gs) {
		t.Error("방을 나간 세션이 알림을 받았다")
	}
	if hasSystem(cs) {
		t.Error("스레드에 쓰지 않은 방 참여자 세션이 알림을 받았다")
	}
}

// 방 글에는 콘솔의 일반 답장 경로(/messages/{id}/reply)도 같은 방으로 간다.
func TestRoomConsoleReplyEndpointGoesToRoom(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	root := w.say("frank", "web", "질문", "")
	x := w.post(w.cs["grace"], "/console/api/messages/"+root.body["id"].(string)+"/reply", map[string]any{"text": "답"})
	if x.status != 201 || x.body["room"] != "web" || x.body["thread_id"] != root.body["thread_id"] {
		t.Fatalf("방 글 답장 = %d %s", x.status, x.raw)
	}
	th := w.get(w.cs["frank"], "/console/api/threads/"+root.body["thread_id"].(string))
	if th.status != 200 || len(th.body["messages"].([]any)) != 2 || !bytes.Contains(th.raw, []byte(`"room":"web"`)) {
		t.Fatalf("스레드 = %d %s", th.status, th.raw)
	}
}
