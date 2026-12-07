package server_test

import (
	"fmt"
	"testing"
)

func (w *roomWorld) roomItem(who, slug string) map[string]any {
	w.t.Helper()
	r := w.get(w.cs[who], "/console/api/rooms")
	for _, x := range r.body["rooms"].([]any) {
		if m := x.(map[string]any); m["slug"] == slug {
			return m
		}
	}
	w.t.Fatalf("%s 의 방 목록에 %s 없음: %s", who, slug, r.raw)
	return nil
}

// 언급 수는 읽음 커서 뒤의 내 언급 글 수다: 방에서 읽으면 줄고, 콘솔 수신함 행도 읽음으로 찍힌다.
func TestRoomMentionCountFollowsReadCursor(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	fs := w.feat("frank")
	w.regF("grace", "gx", "wsx", "web")
	// grace 의 세션이 둘이라 사람 이름만으로는 모호하다: 세션이 없는 사람처럼 콘솔로 가는 carol 을 쓴다.
	w.join("carol", "web")
	for i := 0; i < 3; i++ {
		r := w.send(fs, map[string]any{"to": []string{"#web"}, "text": fmt.Sprintf("c%d", i), "mention": []string{"carol"}})
		if r.status != 201 {
			t.Fatalf("언급 = %d %v", r.status, r.body)
		}
	}
	if it := w.roomItem("carol", "web"); it["mentions"] != float64(3) {
		t.Fatalf("읽기 전 mentions = %v", it["mentions"])
	}
	hist := w.get(w.cs["carol"], "/console/api/rooms/web/messages").body["messages"].([]any)
	second := hist[1].(map[string]any)["seq"]
	if r := w.post(w.cs["carol"], "/console/api/rooms/web/read", map[string]any{"seq": second}); r.status != 200 || r.body["mentions"] != float64(1) {
		t.Fatalf("두 번째까지 읽음 = %d %s", r.status, r.raw)
	}
	var unreadRows int
	w.rawDB().QueryRow(`SELECT COUNT(*) FROM recipients WHERE session_name='carol.console' AND read_at=0`).Scan(&unreadRows)
	if unreadRows != 1 {
		t.Errorf("읽지 않은 콘솔 수신함 행 = %d (1이어야 한다)", unreadRows)
	}
	if r := w.post(w.cs["carol"], "/console/api/rooms/web/read", map[string]any{"seq": hist[2].(map[string]any)["seq"]}); r.body["mentions"] != float64(0) {
		t.Errorf("끝까지 읽음 = %s", r.raw)
	}
}

// 종료된 세션 언급은 깨우지 않고 ended 로 알리며, 자기 자신으로 풀리는 언급은 응답에서 뺀다. 같은 요청의 재시도(dedup)는 같은 응답을 준다.
func TestRoomMentionEndedSelfAndDedup(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	fs := w.feat("frank")
	gs := w.feat("grace")
	cs := w.regF("carol", "c1", "pc", "x")
	w.join("carol", "web")
	if r := w.do("POST", "/v1/sessions/end", cs.tok, cs.key, nil); r.status != 204 {
		t.Fatalf("end = %d", r.status)
	}
	r := w.send(fs, map[string]any{"to": []string{"#web"}, "mention": []string{cs.name, gs.name}, "dedup_key": "k1"})
	if r.status != 201 {
		t.Fatalf("언급 = %d %v", r.status, r.body)
	}
	if got := strs(r.body["ended"]); len(got) != 1 || got[0] != cs.name {
		t.Errorf("ended = %v", r.body["ended"])
	}
	if got := strs(r.body["mentioned"]); len(got) != 1 || got[0] != gs.name {
		t.Errorf("mentioned = %v", got)
	}
	if _, ok := w.recipientWake(r.body["id"].(string), cs.name); ok {
		t.Error("종료 세션에 수신 행이 만들어졌다")
	}
	// 자기 자신 언급은 mentioned·legacy·console_fallback 어디에도 나오지 않는다.
	self := w.send(fs, map[string]any{"to": []string{"#web"}, "mention": []string{fs.name}})
	if self.status != 201 || len(strs(self.body["mentioned"])) != 0 || self.body["legacy"] != nil || self.body["console_fallback"] != nil {
		t.Errorf("자기 언급 = %d %v", self.status, self.body)
	}
	// dedup 재요청은 원래와 같은 mentioned 를 준다.
	again := w.send(fs, map[string]any{"to": []string{"#web"}, "mention": []string{cs.name, gs.name}, "dedup_key": "k1"})
	if again.status != 200 || again.body["id"] != r.body["id"] {
		t.Fatalf("dedup = %d %v", again.status, again.body)
	}
	if got := strs(again.body["mentioned"]); len(got) != 1 || got[0] != gs.name {
		t.Errorf("dedup mentioned = %v", got)
	}
}

// 발신자 몫을 넘어 깨우지 못한 글을 dedup 으로 다시 보내도 wake_limited 가 복원된다.
func TestRoomDedupRestoresWakeLimited(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	fs := w.feat("frank")
	w.feat("grace")
	var last resp
	for i := 1; i <= 5; i++ {
		last = w.send(fs, map[string]any{"to": []string{"#web"}, "text": fmt.Sprintf("m%d", i), "mention": []string{"grace"}, "dedup_key": fmt.Sprintf("d%d", i)})
	}
	if last.body["wake_limited"] != true {
		t.Fatalf("5번째 = %v", last.body)
	}
	again := w.send(fs, map[string]any{"to": []string{"#web"}, "text": "m5", "mention": []string{"grace"}, "dedup_key": "d5"})
	if again.status != 200 || again.body["wake_limited"] != true || len(strs(again.body["mentioned"])) != 0 {
		t.Errorf("dedup 응답 = %d %v", again.status, again.body)
	}
}

// owner 는 자기 자신을 내보내기 API 로 내보낼 수 없다(나가기는 leave).
func TestRoomOwnerCannotRemoveSelf(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	if r := w.post(w.cs["frank"], "/console/api/rooms/web/members/frank/remove", map[string]any{}); r.status != 400 {
		t.Errorf("자기 내보내기 = %d %s", r.status, r.raw)
	}
	if r := w.get(w.cs["frank"], "/console/api/rooms/web"); r.body["role"] != "owner" {
		t.Errorf("owner 가 사라졌다: %s", r.raw)
	}
}

// 방 글이 seq 를 소비해도 변경 커서의 DM 감시 창이 줄지 않는다: 방 글에 밀려 창 밖으로 나갔을 오래된 DM 의 읽음 변화도 (팀 전체를 보는 다른 사람의) 커서에 반영된다.
func TestRoomTrafficDoesNotShrinkChangeWindow(t *testing.T) {
	w := newRoomWorld(t)
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	fs, gs := w.sess["frank"], w.sess["grace"]
	dm := w.send(fs, map[string]any{"to": []string{gs.name}, "text": "dm"})
	if dm.status != 201 {
		t.Fatalf("dm = %d", dm.status)
	}
	cur := func() string {
		r := w.get(w.cs["carol"], "/console/api/changes")
		if r.status != 200 {
			t.Fatalf("changes = %d %s", r.status, r.raw)
		}
		return fmt.Sprint(r.body["cursor"])
	}
	for i := 0; i < 205; i++ { // changeWindow(200) 보다 많은 방 글
		if r := w.say("frank", "web", fmt.Sprintf("x%d", i), ""); r.status != 201 {
			t.Fatalf("방 글 %d = %d %s", i, r.status, r.raw)
		}
		if i%15 == 14 { // 세션 10분 20건·방 10분 60건 한도를 피한다
			w.clock.Advance(11 * 60 * 1e9)
		}
	}
	if r := w.send(fs, map[string]any{"to": []string{gs.name}, "text": "dm2"}); r.status != 201 {
		t.Fatalf("dm2 = %d", r.status)
	}
	before := cur()
	if cur() != before {
		t.Fatal("커서가 저절로 바뀐다")
	}
	// grace 가 콘솔에서 그 DM 을 열어 읽으면 보낸 쪽 수신 상태가 바뀌어 커서가 달라져야 한다.
	if r := w.get(w.cs["grace"], "/console/api/messages/"+dm.body["id"].(string)); r.status != 200 {
		t.Fatalf("read = %d %s", r.status, r.raw)
	}
	if cur() == before {
		t.Error("방 글이 많아지자 DM 변화가 변경 커서에서 빠졌다")
	}
}
