package bridge

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"baton/internal/client"
	"baton/internal/server"
	"baton/internal/store"
)

// 실제 internal/server 를 프로세스 안에서 띄워 브리지 도구를 끝까지 돌린다(네트워크 없음).
type liveWorld struct {
	t   *testing.T
	ts  *httptest.Server
	db  *store.DB
	ca  string
	tok map[string]string
}

func newLiveWorld(t *testing.T, people ...string) *liveWorld {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "mail.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv := server.New(server.Config{DB: db, FilesDir: filepath.Join(t.TempDir(), "files")})
	ts := httptest.NewTLSServer(srv.Handler())
	t.Cleanup(func() { ts.Close(); db.Close() })
	w := &liveWorld{t: t, ts: ts, db: db, tok: map[string]string{}}
	w.ca = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(w.ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range people {
		err := db.Update(func(tx *store.Tx) error {
			if err := tx.AddPerson(p); err != nil {
				return err
			}
			tok, err := tx.IssueToken(p)
			w.tok[p] = tok
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return w
}

// room 은 owner 가 만들고 members 를 참여시킨다(콘솔 API 대신 store 로 준비한다).
func (w *liveWorld) room(slug, owner string, members ...string) {
	w.t.Helper()
	err := w.db.Update(func(tx *store.Tx) error {
		r, err := tx.CreateRoom(slug, "주제 "+slug, store.RoomPublic, owner)
		if err != nil {
			return err
		}
		for _, m := range members {
			if err := tx.AddRoomMember(r.ID, m, "member"); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *liveWorld) privateRoom(slug, owner string) {
	w.t.Helper()
	err := w.db.Update(func(tx *store.Tx) error {
		_, err := tx.CreateRoom(slug, "비공개", store.RoomPrivate, owner)
		return err
	})
	if err != nil {
		w.t.Fatal(err)
	}
}

// actor 는 한 사람의 세션 하나를 등록하고 그 세션용 브리지를 돌려준다. features=false 면 옛 플러그인처럼 features 를 보내지 않는다.
func (w *liveWorld) actor(person, host string, features bool) (*Server, string) {
	w.t.Helper()
	if features {
		return w.actorWith(person, host, []string{"rooms", "files"})
	}
	return w.actorWith(person, host, nil)
}

// actorWith 는 지정한 기능 표시로 세션을 등록한다. nil 이면 옛 플러그인처럼 features 를 보내지 않는다.
func (w *liveWorld) actorWith(person, host string, features []string) (*Server, string) {
	w.t.Helper()
	body := map[string]any{"claude_session_id": "c-" + person, "host": host, "project_name": "web", "source": "startup"}
	if features != nil {
		body["features"] = features
	}
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", w.ts.URL+"/v1/sessions/register", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+w.tok[person])
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.ts.Client().Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	var reg struct{ Name, SessionKey string }
	var raw map[string]any
	json.NewDecoder(resp.Body).Decode(&raw)
	reg.Name, _ = raw["name"].(string)
	reg.SessionKey, _ = raw["session_key"].(string)
	if resp.StatusCode != 200 || reg.SessionKey == "" {
		w.t.Fatalf("register %s: %d %v", person, resp.StatusCode, raw)
	}
	dir := w.t.TempDir()
	sref := "s-" + person
	if err := client.SaveState(dir, sref, client.SessionState{Name: reg.Name, SessionKey: reg.SessionKey, Server: w.ts.URL}); err != nil {
		w.t.Fatal(err)
	}
	if err := client.SetJoined(dir, sref); err != nil {
		w.t.Fatal(err)
	}
	return NewServer(client.Config{ServerURL: w.ts.URL, Token: w.tok[person], CAPath: w.ca, DataDir: dir, WakeMode: "hook"}), sref
}

func call(t *testing.T, s *Server, ref, tool string, args map[string]any) (string, bool) {
	t.Helper()
	args["session_ref"] = ref
	b, _ := json.Marshal(args)
	return callText(t, s, tool, string(b))
}

var idRe = regexp.MustCompile(`id=(\S+) thread=`)

func TestLiveRoomFlow(t *testing.T) {
	w := newLiveWorld(t, "frank", "grace", "carol", "dave")
	w.room("web", "frank", "grace", "carol")
	fb, fref := w.actor("frank", "mbp", true)
	gb, gref := w.actor("grace", "ws01", true)
	cb, cref := w.actor("carol", "ws03", false) // features 없음: 옛 플러그인
	db, dref := w.actor("dave", "ws04", true)   // 방 비참여자

	// 방 글 + 언급: features 가 있는 grace 는 깨우고, 없는 carol 은 콘솔 수신함(legacy)으로 돌린다.
	out, isErr := call(t, fb, fref, "send", map[string]any{"to": []string{"#web"}, "kind": "info", "text": "배포 봐 줘", "mention": []string{"grace", "carol"}})
	if isErr || !strings.Contains(out, "#web 에 올렸다. 언급 1명을 깨웠다") || !strings.Contains(out, "옛 플러그인 세션 ") || strings.Contains(out, "오프라인 대기") {
		t.Fatalf("send: isError=%v\n%s", isErr, out)
	}
	if strings.Count(out, "콘솔 수신함") != 1 {
		t.Fatalf("콘솔 수신함 안내가 겹친다:\n%s", out)
	}
	m := idRe.FindStringSubmatch(out)
	if m == nil {
		t.Fatal(out)
	}

	// grace inbox 에는 room=#web 프레임이 보인다. carol 세션 inbox 는 비어 있다.
	in, isErr := call(t, gb, gref, "inbox", map[string]any{})
	if isErr || !strings.Contains(in, "room=#web") || !strings.Contains(in, "배포 봐 줘") {
		t.Fatalf("grace inbox: isError=%v\n%s", isErr, in)
	}
	if in, _ := call(t, cb, cref, "inbox", map[string]any{}); !strings.Contains(in, "count=0") {
		t.Fatalf("옛 세션 inbox 에 방 글이 왔다:\n%s", in)
	}

	// reply 는 같은 방으로 간다.
	out, isErr = call(t, gb, gref, "reply", map[string]any{"id": m[1], "text": "확인했다"})
	if isErr || !strings.Contains(out, "#web 에 올렸다") {
		t.Fatalf("reply: isError=%v\n%s", isErr, out)
	}

	// rooms / room_history 렌더와 before 페이지네이션.
	for i := 1; i <= 3; i++ {
		if out, isErr := call(t, fb, fref, "send", map[string]any{"to": []string{"#web"}, "kind": "info", "text": fmt.Sprintf("글 %d", i)}); isErr {
			t.Fatal(out)
		}
	}
	list, isErr := call(t, gb, gref, "rooms", map[string]any{})
	if isErr || !strings.Contains(list, "#web [public·참여]") {
		t.Fatalf("rooms: isError=%v\n%s", isErr, list)
	}
	detail, isErr := call(t, gb, gref, "rooms", map[string]any{"room": "#web"})
	if isErr || !strings.Contains(detail, "mentionable_sessions") || !strings.Contains(detail, "grace") {
		t.Fatalf("rooms detail: isError=%v\n%s", isErr, detail)
	}
	page1, isErr := call(t, gb, gref, "room_history", map[string]any{"room": "web", "limit": 2})
	nb := regexp.MustCompile(`before=(\d+) 로 이어서`).FindStringSubmatch(page1)
	if isErr || nb == nil || !strings.Contains(page1, "room=#web") || !strings.Contains(page1, "글 3") || strings.Contains(page1, "배포 봐 줘") {
		t.Fatalf("page1: isError=%v\n%s", isErr, page1)
	}
	before, _ := strconv.Atoi(nb[1])
	page2, isErr := call(t, gb, gref, "room_history", map[string]any{"room": "web", "before": before, "limit": 100})
	if isErr || !strings.Contains(page2, "배포 봐 줘") || !strings.Contains(page2, "확인했다") || strings.Contains(page2, "글 3") || strings.Contains(page2, "이어서 읽는다") {
		t.Fatalf("page2: isError=%v\n%s", isErr, page2)
	}

	// 공개 방 기록은 비참여자도 읽는다(전원 공개). 공개 방 상세(rooms)는 본문·언급 가능 세션을 싣지 않는다.
	if out, _ := call(t, db, dref, "rooms", map[string]any{"room": "web"}); strings.Contains(out, "배포 봐 줘") || strings.Contains(out, "ws01") {
		t.Fatalf("비참여자 rooms 상세 누출:\n%s", out)
	}
	out, isErr = call(t, db, dref, "room_history", map[string]any{"room": "web"})
	if isErr || !strings.Contains(out, "room=#web") || !strings.Contains(out, "배포 봐 줘") {
		t.Fatalf("공개 방 비참여자 room_history: isError=%v\n%s", isErr, out)
	}
	// 비공개 방은 비참여자에게 존재도 숨긴다(room_not_found).
	w.privateRoom("secret", "frank")
	for _, tool := range []string{"room_history", "rooms"} {
		out, isErr := call(t, db, dref, tool, map[string]any{"room": "secret"})
		if !isErr || !strings.Contains(out, "room_not_found") || strings.Contains(out, "모른다") {
			t.Fatalf("비공개 방 %s: isError=%v\n%s", tool, isErr, out)
		}
	}
}

// 방 깨우기 예산: 서버가 wake_limited 를 주면 글은 올라갔고 깨우지 않았다고 알린다(대역 서버).
func TestSendRoomWakeLimitedNote(t *testing.T) {
	s := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		w.Write([]byte(`{"id":"M7","thread_id":"M7","to":["#web-team"],"room":"web-team","wake_limited":true,"queued":["bob.ws.web#1"],"ai_hop":0}`))
	})
	out, isErr := callText(t, s, "send", `{"session_ref":"`+sid+`","to":["#web-team"],"kind":"info","text":"t","mention":["bob"]}`)
	if isErr || !strings.Contains(out, "방 깨우기 한도") || !strings.Contains(out, "글은 올라갔다") || strings.Contains(out, "언급 ") {
		t.Fatalf("isError=%v %s", isErr, out)
	}
}

// 실제 서버로 첨부 보내기·받기를 끝까지 돌린다: 올리기 → 연결 → 수신자 inbox 의 [첨부] 줄 → attachment_save.
func TestLiveAttachmentFlow(t *testing.T) {
	w := newLiveWorld(t, "frank", "grace", "dave")
	fb, fref := w.actor("frank", "mbp", true)
	gb, gref := w.actor("grace", "ws01", true)
	db, dref := w.actor("dave", "ws04", true)

	cwd := t.TempDir()
	content := "# 보고서\n배포 결과\n"
	if err := os.WriteFile(filepath.Join(cwd, "report.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := client.SaveSeen(fb.cfg.DataDir, fref, client.Seen{CWD: cwd, Source: "startup", At: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	out, isErr := call(t, fb, fref, "send", map[string]any{"to": []string{"grace"}, "kind": "info", "subject": "보고", "text": "첨부 봐", "attach": []string{"report.md"}})
	if isErr || !strings.Contains(out, "첨부 1개: report.md") {
		t.Fatalf("send: isError=%v\n%s", isErr, out)
	}

	in, isErr := call(t, gb, gref, "inbox", map[string]any{})
	if isErr || !strings.Contains(in, `[첨부 `) || !strings.Contains(in, `name="report.md"`) || !strings.Contains(in, "attachment_save") {
		t.Fatalf("inbox: isError=%v\n%s", isErr, in)
	}
	id := regexp.MustCompile(`\[첨부 [0-9a-f]+\] id=(\S+) `).FindStringSubmatch(in)
	if id == nil {
		t.Fatal(in)
	}
	saved, isErr := call(t, gb, gref, "attachment_save", map[string]any{"id": id[1]})
	path := filepath.Join(gb.cfg.DataDir, "received", id[1], "report.md")
	if isErr || !strings.Contains(saved, path) {
		t.Fatalf("save: isError=%v\n%s", isErr, saved)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != content {
		t.Fatalf("저장 내용: %v %q", err, b)
	}

	// 브리지가 다시 시작돼 캐시가 없어도 id 만으로 서버의 응답 헤더로 검증해 저장한다.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	fresh := NewServer(gb.cfg)
	if saved, isErr := call(t, fresh, gref, "attachment_save", map[string]any{"id": id[1]}); isErr || !strings.Contains(saved, "응답 헤더") {
		t.Fatalf("캐시 없는 저장: isError=%v\n%s", isErr, saved)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != content {
		t.Fatalf("캐시 없는 저장 내용: %v %q", err, b)
	}

	// 당사자가 아닌 세션도 첨부를 받을 수 있다(본문·첨부 전원 공개).
	saved, isErr = call(t, db, dref, "attachment_save", map[string]any{"id": id[1]})
	dpath := filepath.Join(db.cfg.DataDir, "received", id[1], "report.md")
	if isErr || !strings.Contains(saved, dpath) {
		t.Fatalf("비당사자 저장: isError=%v\n%s", isErr, saved)
	}
	if b, err := os.ReadFile(dpath); err != nil || string(b) != content {
		t.Fatalf("비당사자 저장 내용: %v %q", err, b)
	}
	// 허용 목록 밖 형식은 서버가 거부하고, 옛 서버 문구로 오판하지 않는다.
	if err := os.WriteFile(filepath.Join(cwd, "tool.exe"), []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, isErr := call(t, fb, fref, "send", map[string]any{"to": []string{"grace"}, "kind": "info", "subject": "s", "text": "t", "attach": []string{"tool.exe"}}); !isErr || strings.Contains(out, "모른다") {
		t.Fatalf("실행 파일: isError=%v\n%s", isErr, out)
	}
}

// dedup_key 가 같은 재시도: 서버는 200 + deduped:true + 원래 첨부를 주고, 재시도가 새로 올린 첨부는 지운다.
func TestLiveAttachmentDedupRetry(t *testing.T) {
	w := newLiveWorld(t, "frank", "grace")
	fb, fref := w.actor("frank", "mbp", true)
	gb, gref := w.actor("grace", "ws01", true)
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "report.md"), []byte("# 보고서\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := client.SaveSeen(fb.cfg.DataDir, fref, client.Seen{CWD: cwd, Source: "startup", At: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"to": []string{"grace"}, "kind": "info", "subject": "보고", "text": "첨부 봐", "dedup_key": "k1", "attach": []string{"report.md"}}
	first, isErr := call(t, fb, fref, "send", args)
	if isErr || !strings.Contains(first, "첨부 1개: report.md") || strings.Contains(first, "이미 보낸") {
		t.Fatalf("첫 전송: isError=%v\n%s", isErr, first)
	}
	second, isErr := call(t, fb, fref, "send", args)
	if isErr || !strings.Contains(second, "이미 보낸 메시지다") || !strings.Contains(second, "원래 연결된 첨부 1개: report.md") || strings.Contains(second, "주의") {
		t.Fatalf("재시도: isError=%v\n%s", isErr, second)
	}
	// 수신자는 메시지 1건, 첨부 1개만 본다.
	in, _ := call(t, gb, gref, "inbox", map[string]any{})
	if strings.Count(in, "<<<BATON-DATA nonce=") != 1 || strings.Count(in, "] id=") != 1 {
		t.Fatalf("수신 inbox:\n%s", in)
	}
}
