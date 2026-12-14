package hook

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"baton/internal/client"
)

const sid = "sess-1"

func fakeCfg(t *testing.T, h http.HandlerFunc) client.Config {
	t.Helper()
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli") // 개발 환경의 값이 새어 들어오지 않게 고정한다(적격 세션). 부적격 시험은 직접 바꾼다.
	ts := httptest.NewTLSServer(h)
	t.Cleanup(ts.Close)
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := client.Config{ServerURL: ts.URL, Token: "btk_x_tok", CAPath: ca, DataDir: filepath.Join(dir, "data"), WakeMode: "hook"}
	if err := client.SaveState(cfg.DataDir, sid, client.SessionState{Name: "alice.mbp.api#1", SessionKey: "abc"}); err != nil {
		t.Fatal(err)
	}
	if err := client.SetJoined(cfg.DataDir, sid); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func runHook(t *testing.T, sub string, in Input, cfg client.Config) (int, string, string) {
	t.Helper()
	b, _ := json.Marshal(in)
	var so, se bytes.Buffer
	code := run(sub, bytes.NewReader(b), &so, &se, cfg)
	return code, so.String(), se.String()
}

// ageFile 은 파일 mtime 을 d 만큼 과거로 돌린다.
func ageFile(t *testing.T, path string, d time.Duration) {
	t.Helper()
	old := time.Now().Add(-d)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

func TestIsRewakePrompt(t *testing.T) {
	cases := []struct {
		p    string
		want bool
	}{
		{"<task-notification>\nStop hook blocking error: " + WakeHint + "\n</task-notification>", true},
		{"  <task-notification>x baton: 새 메시지가 도착했다", true},
		{"<task-notification>다른 알림</task-notification>", false},
		{"baton: 새 메시지가 도착했다 (래퍼가 바뀐 경우)", true},
		{"baton: 새 메일이 도착했다 (하위 호환: 0.3.7 이하 문구)", true},
		{"<system-reminder>Stop hook blocking error: " + WakeHint + "</system-reminder>", true},
		{"", false},
	}
	for _, c := range cases {
		if got := isRewakePrompt(c.p); got != c.want {
			t.Errorf("%q: got %v", c.p, got)
		}
	}
}

func TestIsHumanPrompt(t *testing.T) {
	for p, want := range map[string]bool{
		"안녕": true,
		"<task-notification>x</task-notification>": false,
		"<x>" + WakeHint + "</x>":                  false,
		"":                                         true,
	} {
		if got := isHumanPrompt(p); got != want {
			t.Errorf("%q: %v", p, got)
		}
	}
}

func TestPromptHeartbeat(t *testing.T) {
	var gotHuman []bool
	var gotMail []bool
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Human    bool
			MailTurn bool     `json:"mail_turn"`
			Features []string `json:"features"`
		}
		json.NewDecoder(r.Body).Decode(&b)
		if len(b.Features) != 3 || b.Features[0] != "rooms" || b.Features[1] != "files" || b.Features[2] != "files-large" {
			t.Errorf("heartbeat features: %v", b.Features)
		}
		gotHuman = append(gotHuman, b.Human)
		gotMail = append(gotMail, b.MailTurn)
		w.Write([]byte(`{"unread":3}`))
	})
	mt := mailturnPath(cfg, sid)
	client.WriteFile0600(mt, []byte("x"))

	// rewake 턴: human=false, mailturn 유지, 컨텍스트 없음.
	_, out, _ := runHook(t, "prompt", Input{SessionID: sid, Prompt: "<task-notification>" + WakeHint}, cfg)
	if len(gotHuman) != 1 || gotHuman[0] || out != "" {
		t.Fatalf("rewake: %v %q", gotHuman, out)
	}
	if !gotMail[0] {
		t.Fatal("rewake heartbeat 에 mail_turn:true 가 없다")
	}
	ageFile(t, mt, time.Minute)
	if _, err := os.Stat(mt); err != nil {
		t.Fatal("rewake 턴에 mailturn 이 지워졌다")
	}
	// 사람 턴: human=true, mailturn 삭제, unread 컨텍스트.
	_, out, _ = runHook(t, "prompt", Input{SessionID: sid, Prompt: "안녕"}, cfg)
	if gotMail[1] {
		t.Fatal("사람 턴에 mail_turn")
	}
	if len(gotHuman) != 2 || !gotHuman[1] || !strings.Contains(out, "읽지 않은 메시지 3건") {
		t.Fatalf("human: %v %q", gotHuman, out)
	}
	if _, err := os.Stat(mt); !os.IsNotExist(err) {
		t.Fatal("사람 턴에 mailturn 이 남았다")
	}
}

func TestPromptFailOpenStillClearsMailturn(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })
	mt := mailturnPath(cfg, sid)
	client.WriteFile0600(mt, []byte("x"))
	ageFile(t, mt, time.Minute)
	code, out, _ := runHook(t, "prompt", Input{SessionID: sid, Prompt: "hi"}, cfg)
	if code != 0 || out != "" {
		t.Fatal(code, out)
	}
	if _, err := os.Stat(mt); !os.IsNotExist(err) {
		t.Fatal("서버 실패여도 mailturn 은 지워야 한다")
	}
}

func TestPretool(t *testing.T) {
	cfg := client.Config{DataDir: t.TempDir()}
	const p = "mcp__plugin_baton_mail__"
	ok := json.RawMessage(`{"session_ref":"` + sid + `"}`)
	other := json.RawMessage(`{"session_ref":"other"}`)
	withAttach := func(v string) json.RawMessage {
		return json.RawMessage(`{"session_ref":"` + sid + `","attach":` + v + `}`)
	}
	cases := []struct {
		name string
		mail bool
		tool string
		ti   json.RawMessage
		want string // "", "deny", "ask", "allow"
	}{
		{"사람 턴 Bash", false, "Bash", nil, ""},
		{"사람 턴 send 일치", false, p + "send", ok, ""},
		{"사람 턴 reply 불일치", false, p + "reply", other, "deny"},
		{"사람 턴 send ref 없음", false, p + "send", json.RawMessage(`{}`), "deny"},
		{"사람 턴 inbox ref 불일치", false, p + "inbox", other, "deny"},
		{"사람 턴 ack ref 불일치", false, p + "ack", other, "deny"},
		{"메시지 턴 Bash", true, "Bash", nil, "deny"},
		{"메시지 턴 Read", true, "Read", nil, "deny"},
		{"메시지 턴 ToolSearch", true, "ToolSearch", nil, ""},
		{"사람 턴 inbox 는 allow 금지", false, p + "inbox", ok, ""},
		{"사람 턴 whoami 는 allow 금지", false, p + "whoami", ok, ""},
		{"메시지 턴 session_ref 대소문자 키", true, p + "inbox", json.RawMessage(`{"session_ref":"` + sid + `","Session_Ref":"other"}`), "deny"},
		{"사람 턴 session_ref 중복 키", false, p + "send", json.RawMessage(`{"session_ref":"other","session_ref":"` + sid + `"}`), "deny"},
		{"사람 턴 대문자 키만", false, p + "ack", json.RawMessage(`{"SESSION_REF":"` + sid + `"}`), "deny"},
		{"메시지 턴 inbox", true, p + "inbox", ok, "allow"},
		{"메시지 턴 inbox ref 불일치", true, p + "inbox", other, "deny"},
		{"메시지 턴 ack", true, p + "ack", ok, ""},
		{"메시지 턴 directory", true, p + "directory", ok, "allow"},
		{"메시지 턴 rooms", true, p + "rooms", ok, "allow"},
		{"메시지 턴 room_history", true, p + "room_history", ok, "allow"},
		{"사람 턴 room_history 는 allow 금지", false, p + "room_history", ok, ""},
		{"메시지 턴 room_history ref 불일치", true, p + "room_history", other, "deny"},
		{"메시지 턴 status 불허", true, p + "status", ok, "deny"},
		{"메시지 턴 send 는 ask", true, p + "send", ok, "ask"},
		{"메시지 턴 send attach 는 deny", true, p + "send", withAttach(`["a.txt"]`), "deny"},
		{"메시지 턴 reply attach 는 deny", true, p + "reply", withAttach(`["a.txt"]`), "deny"},
		{"메시지 턴 send attach 문자열 형식 오류도 deny", true, p + "send", withAttach(`"a.txt"`), "deny"},
		{"메시지 턴 send 빈 attach 는 ask", true, p + "send", withAttach(`[]`), "ask"},
		{"메시지 턴 send attach null 은 ask", true, p + "send", withAttach(`null`), "ask"},
		{"사람 턴 send attach 는 ask", false, p + "send", withAttach(`["a.txt"]`), "ask"},
		{"사람 턴 reply attach 는 ask", false, p + "reply", withAttach(`["a.txt"]`), "ask"},
		{"사람 턴 send 빈 attach 는 권한 흐름", false, p + "send", withAttach(`[]`), ""},
		{"사람 턴 send attach 형식 오류도 ask", false, p + "send", withAttach(`"a.txt"`), "ask"},
		{"메시지 턴 attachment_save 는 deny", true, p + "attachment_save", ok, "deny"},
		{"사람 턴 attachment_save 는 ask", false, p + "attachment_save", ok, "ask"},
		{"메시지 턴 attachment_view 는 allow", true, p + "attachment_view", ok, "allow"},
		{"사람 턴 attachment_view 는 allow 금지", false, p + "attachment_view", ok, ""},
		{"메시지 턴 attachment_view ref 불일치", true, p + "attachment_view", other, "deny"},
		{"메시지 턴 reply 는 ask", true, p + "reply", ok, "ask"},
		{"메시지 턴 reply 불일치", true, p + "reply", other, "deny"},
		{"메시지 턴 다른 MCP", true, "mcp__other__inbox", ok, "deny"},
		{"메시지 턴 접두 다른 baton", true, "mcp__baton__whoami", ok, "deny"},
	}
	for _, c := range cases {
		os.RemoveAll(filepath.Join(cfg.DataDir, "mailturn"))
		if c.mail {
			client.WriteFile0600(mailturnPath(cfg, sid), []byte("x"))
		}
		code, out, _ := runHook(t, "pretool", Input{SessionID: sid, ToolName: c.tool, ToolInput: c.ti, PermissionMode: "default"}, cfg)
		if code != 0 {
			t.Errorf("%s: exit %d", c.name, code)
		}
		got := ""
		for _, d := range []string{"deny", "ask", "allow"} {
			if strings.Contains(out, `"permissionDecision":"`+d+`"`) {
				got = d
			}
		}
		if got != c.want {
			t.Errorf("%s: got=%q want=%q out=%s", c.name, got, c.want, out)
		}
	}
}

func TestWaitSingleLock(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"wake":false,"cursor":0}`)) })
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	tp := filepath.Join(home, ".claude", "projects", "p", sid+".jsonl")

	lp := filepath.Join(cfg.DataDir, "wait", sid+".lock")
	os.MkdirAll(filepath.Dir(lp), 0o700)
	f, _ := os.OpenFile(lp, os.O_RDWR|os.O_CREATE, 0o600)
	defer f.Close()
	if ok, err := tryLock(f); !ok || err != nil {
		t.Fatal("선점 실패", ok, err)
	}
	done := make(chan int, 1)
	go func() {
		c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "PostToolUse"}, cfg)
		done <- c
	}()
	select {
	case c := <-done:
		if c != 0 {
			t.Fatal("exit", c)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("두 번째 대기자가 즉시 끝나지 않았다")
	}
}

func TestWaitIneligible(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { t.Error("서버 호출 금지") })
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "")
	for name, in := range map[string]Input{
		"transcript 밖":  {SessionID: sid, TranscriptPath: "/tmp/x.jsonl"},
		"transcript 없음": {SessionID: sid},
	} {
		if c, _, _ := runHook(t, "wait", in, cfg); c != 0 {
			t.Errorf("%s: exit %d", name, c)
		}
	}
	cfg.WakeMode = "channel"
	if c, _, _ := runHook(t, "wait", Input{SessionID: sid}, cfg); c != 0 {
		t.Error("channel 모드")
	}
}

func TestWaitWake(t *testing.T) {
	calls := 0
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Write([]byte(`{"wake":false,"cursor":2}`))
			return
		}
		w.Write([]byte(`{"wake":true,"cursor":5,"count":1}`))
	})
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	tp := filepath.Join(home, ".claude", "projects", "p", sid+".jsonl")

	// Stop: mailturn 생성.
	calls = 1
	code, _, se := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "Stop"}, cfg)
	if code != 2 || strings.TrimSpace(se) != WakeHint {
		t.Fatalf("code=%d stderr=%q", code, se)
	}
	if _, err := os.Stat(mailturnPath(cfg, sid)); err != nil {
		t.Fatal("Stop 대기자가 mailturn 을 만들지 않았다")
	}
	if st, _ := client.LoadState(cfg.DataDir, sid); st.Cursor != 0 {
		t.Fatalf("대기자가 상태 파일을 저장했다: cursor=%d", st.Cursor)
	}
}

func TestSessionStartAndEnd(t *testing.T) {
	var ended bool
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/sessions/register":
			var b map[string]any
			json.NewDecoder(r.Body).Decode(&b)
			if b["claude_session_id"] != "new-1" || b["prev_session_key"] != nil {
				t.Errorf("register 본문: %v", b)
			}
			w.Write([]byte(`{"name":"alice.mbp.proj#1","session_key":"k1","person":"alice"}`))
		case "/v1/sessions/end":
			ended = r.Header.Get("X-Baton-Session") == "k1"
			w.WriteHeader(204)
		}
	})
	client.SetJoined(cfg.DataDir, "new-1")
	code, out, _ := runHook(t, "session-start", Input{SessionID: "new-1", CWD: t.TempDir(), Source: "resume", TranscriptPath: eligibleEnv(t)}, cfg)
	if code != 0 || !strings.Contains(out, "alice.mbp.proj#1") || !strings.Contains(out, "session_ref new-1") {
		t.Fatalf("%d %q", code, out)
	}
	p, _ := client.StatePath(cfg.DataDir, "new-1")
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatal("상태 파일 권한", err)
	}
	if fi, _ := os.Stat(filepath.Dir(p)); fi.Mode().Perm() != 0o700 {
		t.Fatal("디렉터리 권한")
	}
	runHook(t, "session-end", Input{SessionID: "new-1"}, cfg)
	if !ended {
		t.Fatal("end 호출 안 됨")
	}
	// 서버 불통이면 조용히 exit 0.
	cfg.ServerURL = "https://127.0.0.1:1"
	client.SetJoined(cfg.DataDir, "new-2")
	if code, out, _ := runHook(t, "session-start", Input{SessionID: "new-2", CWD: t.TempDir(), TranscriptPath: eligibleEnv(t)}, cfg); code != 0 || out != "" {
		t.Fatal(code, out)
	}
}

func eligibleEnv(t *testing.T) string {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	return filepath.Join(home, ".claude", "projects", "p", sid+".jsonl")
}

// (a) PostToolUse 대기자가 잠금을 쥔 상태에서 Stop 이 오면 Stop 은 표식만 남기고 끝나고,
// 기존 대기자가 wake 하면 mailturn 이 생성돼야 한다.
func TestScenarioStopWhileOtherWaiterHoldsLock(t *testing.T) {
	release := make(chan struct{})
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Write([]byte(`{"wake":true,"cursor":1,"count":1}`))
	})
	tp := eligibleEnv(t)
	done := make(chan int, 1)
	go func() {
		c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "PostToolUse"}, cfg)
		done <- c
	}()
	// 첫 대기자가 잠금을 잡을 때까지 기다린다.
	lp := filepath.Join(cfg.DataDir, "wait", sid+".lock")
	for i := 0; i < 100; i++ {
		if fi, err := os.Stat(lp); err == nil && fi.Size() > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "Stop"}, cfg); c != 0 {
		t.Fatal("두 번째 대기자 exit", c)
	}
	if _, err := os.Stat(idlePath(cfg, sid)); err != nil {
		t.Fatal("잠금 실패한 Stop 이 표식을 남기지 않았다")
	}
	close(release)
	if c := <-done; c != 2 {
		t.Fatal("wake exit", c)
	}
	if _, err := os.Stat(mailturnPath(cfg, sid)); err != nil {
		t.Fatal("mailturn 미생성")
	}
}

// (b) 사람 턴 도중(유휴 표식 없음)에 wake 가 오면 exit 2 하지 않고 Stop 이 표식을 만들 때까지 기다린다.
// 표식이 생기면 mailturn 을 쓰고 exit 2 한다. 가드 없는 wake 는 없다.
func TestScenarioWakeDuringHumanTurnWaitsForStop(t *testing.T) {
	old := idleWaitPoll
	idleWaitPoll = 20 * time.Millisecond
	defer func() { idleWaitPoll = old }()
	release := make(chan struct{})
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/wait" {
			<-release
			w.Write([]byte(`{"wake":true,"cursor":1,"count":1}`))
			return
		}
		w.Write([]byte(`{"unread":0}`))
	})
	tp := eligibleEnv(t)
	done := make(chan int, 1)
	go func() {
		c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "Stop"}, cfg)
		done <- c
	}()
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(idlePath(cfg, sid)); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	runHook(t, "prompt", Input{SessionID: sid, Prompt: "사람 입력"}, cfg)
	if _, err := os.Stat(idlePath(cfg, sid)); !os.IsNotExist(err) {
		t.Fatal("사람 입력 후 표식이 남았다")
	}
	close(release)
	select {
	case c := <-done:
		t.Fatalf("표식 없이 wake 가 전달됐다: exit %d", c)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := os.Stat(mailturnPath(cfg, sid)); !os.IsNotExist(err) {
		t.Fatal("표식 없이 mailturn 생성")
	}
	markIdle(cfg, sid) // Stop
	select {
	case c := <-done:
		if c != 2 {
			t.Fatal("exit", c)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Stop 뒤에도 전달되지 않았다")
	}
	if _, err := os.Stat(mailturnPath(cfg, sid)); err != nil {
		t.Fatal("mailturn 미생성")
	}
}

func TestRewakePromptKeepsIdleMarker(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"unread":0}`)) })
	markIdle(cfg, sid)
	runHook(t, "prompt", Input{SessionID: sid, Prompt: "<task-notification>" + WakeHint}, cfg)
	if _, err := os.Stat(idlePath(cfg, sid)); err != nil {
		t.Fatal("rewake 턴이 표식을 지웠다")
	}
}

func TestWaitExitsOnAuthErrors(t *testing.T) {
	oldPoll, oldWin, oldEvery := keyRetryPoll, keyRetryWindow, keyRetryEvery
	keyRetryPoll, keyRetryWindow, keyRetryEvery = 10*time.Millisecond, 100*time.Millisecond, 30*time.Millisecond
	defer func() { keyRetryPoll, keyRetryWindow, keyRetryEvery = oldPoll, oldWin, oldEvery }()
	for _, st := range []int{401, 403, 410} {
		cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(st) })
		tp := eligibleEnv(t)
		done := make(chan int, 1)
		go func() {
			c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "PostToolUse"}, cfg)
			done <- c
		}()
		select {
		case c := <-done:
			if c != 0 {
				t.Fatal(st, c)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%d 에서 종료하지 않음", st)
		}
	}
}

func TestPathHasPrefixFold(t *testing.T) {
	root := `C:\Users\Me\.claude\projects\`
	p := `c:\users\me\.claude\projects\x\a.jsonl`
	if !pathHasPrefix(p, root, true) || pathHasPrefix(p, root, false) {
		t.Fatal("대소문자 무시 비교 오류")
	}
	if pathHasPrefix(`c:\other\a.jsonl`, root, true) {
		t.Fatal("오탐")
	}
}

func TestSessionStartMarksIdle(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"name":"j.h.p#1","session_key":"k","person":"j"}`))
	})
	client.SetJoined(cfg.DataDir, "s2")
	runHook(t, "session-start", Input{SessionID: "s2", CWD: t.TempDir(), Source: "resume", TranscriptPath: eligibleEnv(t)}, cfg)
	if _, err := os.Stat(idlePath(cfg, "s2")); err != nil {
		t.Fatal("session-start 가 표식을 만들지 않았다")
	}
}

func TestPretoolUnparsedStdinFailClosed(t *testing.T) {
	cfg := client.Config{DataDir: t.TempDir()}
	var so, se bytes.Buffer
	run("pretool", strings.NewReader("not json"), &so, &se, cfg)
	if so.Len() != 0 {
		t.Fatal("mailturn 이 없으면 통과해야 한다:", so.String())
	}
	client.WriteFile0600(mailturnPath(cfg, "other-sess"), []byte("x"))
	so.Reset()
	run("pretool", strings.NewReader("not json"), &so, &se, cfg)
	if !strings.Contains(so.String(), `"permissionDecision":"deny"`) {
		t.Fatal("mailturn 파일이 있으면 deny 해야 한다:", so.String())
	}
}

// 시나리오 1·2·3: prompt 훅의 rewake·task-notification·사람 입력 처리.
func TestScenarioPromptRewakeAndNotifications(t *testing.T) {
	var humans []bool
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Human bool }
		json.NewDecoder(r.Body).Decode(&b)
		humans = append(humans, b.Human)
		w.Write([]byte(`{"unread":2}`))
	})
	// 2: baton rewake prompt 가 mailturn 을 직접 만든다(idle 표식 없이도).
	_, out, _ := runHook(t, "prompt", Input{SessionID: sid, Prompt: "<task-notification>\n" + WakeHint}, cfg)
	if _, err := os.Stat(mailturnPath(cfg, sid)); err != nil {
		t.Fatal("rewake prompt 가 mailturn 을 만들지 않았다")
	}
	if out != "" {
		t.Fatal("rewake 턴에 컨텍스트 주입:", out)
	}
	// 3: 다른 task-notification 은 사람이 아니며 가드를 지우지 않는다.
	markIdle(cfg, sid)
	_, out, _ = runHook(t, "prompt", Input{SessionID: sid, Prompt: "<task-notification>백그라운드 작업 끝</task-notification>"}, cfg)
	if _, err := os.Stat(mailturnPath(cfg, sid)); err != nil {
		t.Fatal("일반 task-notification 이 mailturn 을 지웠다")
	}
	if _, err := os.Stat(idlePath(cfg, sid)); err != nil {
		t.Fatal("일반 task-notification 이 idle 표식을 지웠다")
	}
	if out != "" {
		t.Fatal(out)
	}
	if len(humans) != 2 || humans[0] || humans[1] {
		t.Fatalf("human 보고: %v", humans)
	}
	// 사람 입력만 가드를 해제하고, 안내문에는 확인 지시가 없다.
	ageFile(t, mailturnPath(cfg, sid), time.Minute)
	_, out, _ = runHook(t, "prompt", Input{SessionID: sid, Prompt: "안녕"}, cfg)
	for _, f := range []string{mailturnPath(cfg, sid), idlePath(cfg, sid)} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Fatal("사람 입력 뒤 남음:", f)
		}
	}
	if !strings.Contains(out, "사용자가 원하면 baton inbox 도구로 확인한다") {
		t.Fatal(out)
	}
}

func TestSessionStartCompactNoIdle(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"name":"j.h.p#1","session_key":"k","person":"j"}`))
	})
	client.SetJoined(cfg.DataDir, "s3")
	runHook(t, "session-start", Input{SessionID: "s3", CWD: t.TempDir(), Source: "compact", TranscriptPath: eligibleEnv(t)}, cfg)
	if _, err := os.Stat(idlePath(cfg, "s3")); !os.IsNotExist(err) {
		t.Fatal("compact 에서 표식 생성")
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "sessions", "s3.json")); err != nil {
		t.Fatal("등록은 돼야 한다")
	}
}

// 6: 403 을 받으면 상태 파일을 다시 읽어 키가 바뀌었으면 재시도, 같으면 종료한다.
func TestWaitRetriesWithNewKeyOn403(t *testing.T) {
	var cfg client.Config
	cfg = fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("X-Baton-Session") {
		case "abc":
			// resume 가 새 키를 기록한 상황을 흉내 낸다.
			client.SaveState(cfg.DataDir, sid, client.SessionState{Name: "n", SessionKey: "newkey"})
			w.WriteHeader(403)
		case "newkey":
			w.Write([]byte(`{"wake":true,"cursor":1,"count":1}`))
		default:
			w.WriteHeader(500)
		}
	})
	tp := eligibleEnv(t)
	markIdle(cfg, sid)
	if c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "PostToolUse"}, cfg); c != 2 {
		t.Fatal("새 키로 재시도하지 않았다:", c)
	}
	st, _ := client.LoadState(cfg.DataDir, sid)
	if st.SessionKey != "newkey" {
		t.Fatal("대기자가 상태 파일을 옛 키로 덮어썼다")
	}
}

func TestPretoolMailSendPermissionModes(t *testing.T) {
	cfg := client.Config{DataDir: t.TempDir()}
	client.WriteFile0600(mailturnPath(cfg, sid), []byte("x"))
	ti := json.RawMessage(`{"session_ref":"` + sid + `"}`)
	want := map[string]string{
		"default": "ask", "acceptEdits": "ask", "plan": "ask",
		"bypassPermissions": "deny", "auto": "deny", "dontAsk": "deny", "": "deny", "새모드": "deny",
	}
	for _, tool := range []string{"send", "reply"} {
		for mode, w := range want {
			_, out, _ := runHook(t, "pretool", Input{SessionID: sid, ToolName: batonPrefix + tool, ToolInput: ti, PermissionMode: mode}, cfg)
			if !strings.Contains(out, `"permissionDecision":"`+w+`"`) {
				t.Errorf("%s/%q: want %s, out=%s", tool, mode, w, out)
			}
			if w == "deny" && !strings.Contains(out, "이 권한 모드에서 막는다") {
				t.Errorf("%s/%q: 사유 불일치 %s", tool, mode, out)
			}
		}
	}
	// 사람 턴 발송은 모드와 무관하게 통과.
	os.Remove(mailturnPath(cfg, sid))
	if _, out, _ := runHook(t, "pretool", Input{SessionID: sid, ToolName: batonPrefix + "send", ToolInput: ti, PermissionMode: "bypassPermissions"}, cfg); out != "" {
		t.Fatal(out)
	}
}

func TestSessionStartIneligibleTranscript(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { t.Error("등록 호출 금지") })
	eligibleEnv(t)
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "")
	for _, tp := range []string{"", "/tmp/x.jsonl"} {
		if c, out, _ := runHook(t, "session-start", Input{SessionID: "p1", CWD: t.TempDir(), TranscriptPath: tp}, cfg); c != 0 || out != "" {
			t.Fatal(c, out)
		}
	}
}

func TestSessionStartSessionLimitNotice(t *testing.T) {
	for code, want := range map[string]string{
		"too_many_sessions": "세션 상한(16)에 걸려 이 세션은 메시지가 꺼져 있다. 관리자에게 알리거나 다른 세션을 종료한 뒤 /baton:join 으로 다시 등록하라.",
		"rate_limited":      "rate_limited",
	} {
		cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(429)
			w.Write([]byte(`{"error":"` + code + `","message":"x"}`))
		})
		client.SetJoined(cfg.DataDir, "l1")
		c, out, _ := runHook(t, "session-start", Input{SessionID: "l1", Source: "resume", CWD: t.TempDir(), TranscriptPath: eligibleEnv(t)}, cfg)
		if c != 0 || !strings.Contains(out, want) || !strings.Contains(out, "additionalContext") {
			t.Errorf("%s: %d %s", code, c, out)
		}
	}
}

// resume 순서 재현: 옛 상태 파일 + 410, 몇 초 뒤 새 키 저장 → 새 키로 재시도해 wake.
func TestWaitWaitsForNewKeyAfter410(t *testing.T) {
	oldPoll := keyRetryPoll
	keyRetryPoll = 20 * time.Millisecond
	defer func() { keyRetryPoll = oldPoll }()
	var cfg client.Config
	cfg = fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Baton-Session") == "abc" {
			w.WriteHeader(410)
			return
		}
		w.Write([]byte(`{"wake":true,"cursor":1,"count":1}`))
	})
	tp := eligibleEnv(t)
	markIdle(cfg, sid)
	go func() {
		time.Sleep(300 * time.Millisecond)
		client.SaveState(cfg.DataDir, sid, client.SessionState{Name: "n", SessionKey: "fresh"})
	}()
	if c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "PostToolUse"}, cfg); c != 2 {
		t.Fatal("새 키가 나올 때까지 기다리지 않았다:", c)
	}
}

func TestWaitExitsWhenKeyNeverChanges(t *testing.T) {
	oldPoll, oldWin, oldEvery := keyRetryPoll, keyRetryWindow, keyRetryEvery
	keyRetryPoll, keyRetryWindow, keyRetryEvery = 10*time.Millisecond, 150*time.Millisecond, 40*time.Millisecond
	defer func() { keyRetryPoll, keyRetryWindow, keyRetryEvery = oldPoll, oldWin, oldEvery }()
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) })
	tp := eligibleEnv(t)
	start := time.Now()
	if c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "PostToolUse"}, cfg); c != 0 {
		t.Fatal(c)
	}
	if time.Since(start) < 150*time.Millisecond {
		t.Fatal("대기 창을 기다리지 않고 종료")
	}
}

// 6: 창 안에서는 키가 같아도 주기적으로 재시도한다(/clear 의 같은 키 revive).
func TestWaitRetriesSameKeyWithinWindow(t *testing.T) {
	oldPoll, oldWin, oldEvery := keyRetryPoll, keyRetryWindow, keyRetryEvery
	keyRetryPoll, keyRetryWindow, keyRetryEvery = 10*time.Millisecond, 2*time.Second, 50*time.Millisecond
	defer func() { keyRetryPoll, keyRetryWindow, keyRetryEvery = oldPoll, oldWin, oldEvery }()
	var n atomic.Int32
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) < 3 {
			w.WriteHeader(410)
			return
		}
		w.Write([]byte(`{"wake":true,"cursor":1,"count":1}`))
	})
	tp := eligibleEnv(t)
	markIdle(cfg, sid)
	if c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "PostToolUse"}, cfg); c != 2 || n.Load() != 3 {
		t.Fatal(c, n.Load())
	}
}

// 1(보안 N4): 이미 위에서 mail_turn 확인. 2: transcript 가 조용하면 Stop 없이도 유휴로 본다.
func TestWaitIdleByQuietTranscript(t *testing.T) {
	old := idleWaitPoll
	idleWaitPoll = 20 * time.Millisecond
	defer func() { idleWaitPoll = old }()
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"wake":true,"cursor":1,"count":1}`)) })
	tp := eligibleEnv(t)
	os.MkdirAll(filepath.Dir(tp), 0o755)
	os.WriteFile(tp, []byte("{}\n"), 0o600)

	// 최근에 쓴 transcript: 표식이 없으면 계속 기다린다.
	done := make(chan int, 1)
	go func() {
		c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "PostToolUse"}, cfg)
		done <- c
	}()
	select {
	case c := <-done:
		t.Fatal("최근 활동 중인데 전달됨:", c)
	case <-time.After(300 * time.Millisecond):
	}
	// 120초 이상 조용해지면 유휴로 보고 mailturn 을 쓰고 전달한다.
	ageFile(t, tp, 130*time.Second)
	select {
	case c := <-done:
		if c != 2 {
			t.Fatal(c)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("조용한 transcript 인데 전달되지 않음")
	}
	if _, err := os.Stat(mailturnPath(cfg, sid)); err != nil {
		t.Fatal("mailturn 미생성")
	}
}

// 3: 방금 만든 mailturn 은 사람 prompt 가 지우지 않는다(유예). idle 표식은 지운다.
func TestPromptGraceKeepsFreshMailturn(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"unread":0}`)) })
	mt := mailturnPath(cfg, sid)
	client.WriteFile0600(mt, []byte("x"))
	markIdle(cfg, sid)
	runHook(t, "prompt", Input{SessionID: sid, Prompt: "사람"}, cfg)
	if _, err := os.Stat(mt); err != nil {
		t.Fatal("유예 안의 mailturn 이 지워졌다")
	}
	if _, err := os.Stat(idlePath(cfg, sid)); !os.IsNotExist(err) {
		t.Fatal("idle 표식은 지워야 한다")
	}
	ageFile(t, mt, 10*time.Second)
	runHook(t, "prompt", Input{SessionID: sid, Prompt: "사람"}, cfg)
	if _, err := os.Stat(mt); !os.IsNotExist(err) {
		t.Fatal("유예가 지난 mailturn 이 남았다")
	}
}

// 4: CLAUDE_CODE_ENTRYPOINT 는 cli 일 때만 동작한다. 비어 있으면 transcript 위치로 판정한다.
func TestEntrypointEligibility(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	good := filepath.Join(home, ".claude", "projects", "p", "a.jsonl")
	cases := []struct {
		ep, tp string
		want   bool
	}{
		{"cli", "", true},
		{"cli", good, true},
		{"claude-vscode", "", true},
		{"jetbrains", "/tmp/x.jsonl", true},
		{"sdk-cli", good, false},
		{"sdk-ts", good, false},
		{"sdk-py", "", false},
		{"", good, true},
		{"", "/tmp/x.jsonl", false},
		{"", "", false},
	}
	for _, c := range cases {
		t.Setenv("CLAUDE_CODE_ENTRYPOINT", c.ep)
		if got := eligible(Input{TranscriptPath: c.tp}); got != c.want {
			t.Errorf("%q %q: %v", c.ep, c.tp, got)
		}
	}
}

func TestSessionStartAndWaitSkipSDKEntrypoint(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { t.Error("서버 호출 금지") })
	tp := eligibleEnv(t)
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "sdk-cli")
	if c, out, _ := runHook(t, "session-start", Input{SessionID: "q1", CWD: t.TempDir(), TranscriptPath: tp}, cfg); c != 0 || out != "" {
		t.Fatal(c, out)
	}
	if c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "Stop"}, cfg); c != 0 {
		t.Fatal(c)
	}
}

// 5: heartbeat 가 410 이면 안내한다.
func TestPromptNotifiesEndedSession(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(410) })
	_, out, _ := runHook(t, "prompt", Input{SessionID: sid, Prompt: "hi"}, cfg)
	if !strings.Contains(out, "메시지 등록이 종료됐다(정리·상한 축출·관리자 종료 등). 다시 쓰려면 /baton:join 으로 등록하라.") {
		t.Fatal(out)
	}
}

// 2: rewake heartbeat 가 실패하면 한 번 재시도하고, 훅 전체는 3초를 넘지 않는다.
func TestPromptRewakeHeartbeatRetry(t *testing.T) {
	var n atomic.Int32
	var lastBody atomic.Value
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		lastBody.Store(b)
		if n.Add(1) == 1 {
			w.WriteHeader(500)
			return
		}
		w.Write([]byte(`{"unread":0}`))
	})
	runHook(t, "prompt", Input{SessionID: sid, Prompt: "<task-notification>" + WakeHint}, cfg)
	if n.Load() != 2 {
		t.Fatalf("시도 %d회", n.Load())
	}
	if b := lastBody.Load().(map[string]any); b["mail_turn"] != true || b["human"] != false {
		t.Fatal(b)
	}
	// 사람 prompt 는 재시도하지 않는다.
	n.Store(0)
	runHook(t, "prompt", Input{SessionID: sid, Prompt: "hi"}, cfg)
	if n.Load() != 1 {
		t.Fatalf("사람 턴 시도 %d회", n.Load())
	}
}

func TestPromptRewakeHeartbeatBudget(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body) // 본문을 읽어야 서버가 연결 종료(context 취소)를 감지한다.
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	})
	start := time.Now()
	runHook(t, "prompt", Input{SessionID: sid, Prompt: "<task-notification>" + WakeHint}, cfg)
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("훅 예산 초과: %v", el)
	}
}

// 시나리오: 옛 상태 파일이 있는 채로 resume 한다.
// session-start 는 옛 키를 prev_session_key 로 싣고, SessionStart 대기자는 새로 쓰인 상태 파일의 키만 쓴다.
func TestScenarioResumeWithStaleState(t *testing.T) {
	oldPoll := keyRetryPoll
	keyRetryPoll = 10 * time.Millisecond
	defer func() { keyRetryPoll = oldPoll }()
	var prev atomic.Value
	var waitKeys sync.Map
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/sessions/register":
			var b map[string]any
			json.NewDecoder(r.Body).Decode(&b)
			prev.Store(b["prev_session_key"])
			w.Write([]byte(`{"name":"j.h.p#1","session_key":"newkey","person":"j"}`))
		case "/v1/wait":
			waitKeys.Store(r.Header.Get("X-Baton-Session"), true)
			w.Write([]byte(`{"wake":true,"cursor":1,"count":1}`))
		}
	})
	tp := eligibleEnv(t)
	// fakeCfg 가 만든 옛 상태 파일(키 abc)을 과거 mtime 으로 만든다.
	oldPath, _ := client.StatePath(cfg.DataDir, sid)
	ageFile(t, oldPath, time.Minute)
	markIdle(cfg, sid)

	done := make(chan int, 1)
	go func() {
		c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "SessionStart"}, cfg)
		done <- c
	}()
	time.Sleep(150 * time.Millisecond) // 대기자가 옛 파일을 보고 기다리는 중
	if _, ok := waitKeys.Load("abc"); ok {
		t.Fatal("대기자가 옛 키로 폴링했다")
	}
	runHook(t, "session-start", Input{SessionID: sid, CWD: t.TempDir(), Source: "resume", TranscriptPath: tp}, cfg)
	if prev.Load() != "abc" {
		t.Fatalf("prev_session_key=%v", prev.Load())
	}
	if c := <-done; c != 2 {
		t.Fatal("wake exit", c)
	}
	if _, ok := waitKeys.Load("abc"); ok {
		t.Fatal("대기자가 옛 키를 썼다")
	}
	if _, ok := waitKeys.Load("newkey"); !ok {
		t.Fatal("대기자가 새 키를 쓰지 않았다")
	}
}

func TestWaitStateFallsBackToStaleAfterTimeout(t *testing.T) {
	oldPoll, oldState := keyRetryPoll, stateWait
	keyRetryPoll, stateWait = 10*time.Millisecond, 100*time.Millisecond
	defer func() { keyRetryPoll, stateWait = oldPoll, oldState }()
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"wake":true,"cursor":1,"count":1}`)) })
	tp := eligibleEnv(t)
	p, _ := client.StatePath(cfg.DataDir, sid)
	ageFile(t, p, time.Minute)
	markIdle(cfg, sid)
	if c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "SessionStart"}, cfg); c != 2 {
		t.Fatal(c)
	}
}

// ---- 수동 join ----

// registerRecorder 는 register·end 호출을 기록하는 가짜 서버다. 등록 본문은 bodies 에 쌓는다.
type registerRecorder struct {
	mu     sync.Mutex
	bodies []map[string]any
	ends   []string
}

func (rr *registerRecorder) handler(key string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/sessions/register":
			var b map[string]any
			json.NewDecoder(r.Body).Decode(&b)
			rr.mu.Lock()
			rr.bodies = append(rr.bodies, b)
			rr.mu.Unlock()
			w.Write([]byte(`{"name":"alice.mbp.api#2","session_key":"` + key + `"}`))
		case "/v1/sessions/end":
			rr.mu.Lock()
			rr.ends = append(rr.ends, r.Header.Get("X-Baton-Session"))
			rr.mu.Unlock()
			w.WriteHeader(204)
		default:
			w.WriteHeader(404)
		}
	}
}

func (rr *registerRecorder) count() int {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return len(rr.bodies)
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// joinSession 은 sid 를 join 한 상태(상태 파일 + join 기록)로 만든다.
func joinSession(t *testing.T, cfg client.Config, id, key string) {
	t.Helper()
	if err := client.SaveState(cfg.DataDir, id, client.SessionState{Name: "alice.mbp.api#1", SessionKey: key}); err != nil {
		t.Fatal(err)
	}
	if err := client.SetJoined(cfg.DataDir, id); err != nil {
		t.Fatal(err)
	}
}

func fastCarry(t *testing.T) {
	t.Helper()
	ow, op := carryWait, carryPoll
	carryWait, carryPoll = 150*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { carryWait, carryPoll = ow, op })
}

func TestSessionStartUnjoinedNoServerCall(t *testing.T) {
	// 등록·세션 API 는 부르지 않는다. 토큰 확인용 GET /v1/directory 한 번만 허용한다.
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/directory" {
			t.Errorf("서버 호출 금지: %s %s", r.Method, r.URL.Path)
		}
		w.Write([]byte(`{}`))
	})
	cwd := t.TempDir()
	code, out, _ := runHook(t, "session-start", Input{SessionID: "frank-1", CWD: cwd, Source: "startup", TranscriptPath: eligibleEnv(t)}, cfg)
	if code != 0 || out != "" {
		t.Fatalf("%d %q", code, out)
	}
	seen, err := client.LoadSeen(cfg.DataDir, "frank-1")
	if err != nil || seen.CWD != cwd || seen.Source != "startup" {
		t.Fatalf("seen: %+v %v", seen, err)
	}
	if client.IsJoined(cfg.DataDir, "frank-1") || fileExists(filepath.Join(cfg.DataDir, "sessions", "frank-1.json")) {
		t.Fatal("미등록 세션에 기록이 생겼다")
	}
}

func TestSessionStartResumeJoinedReregisters(t *testing.T) {
	rr := &registerRecorder{}
	cfg := fakeCfg(t, rr.handler("k-new"))
	joinSession(t, cfg, "grace-1", "k-old")
	_, out, _ := runHook(t, "session-start", Input{SessionID: "grace-1", CWD: t.TempDir(), Source: "resume", TranscriptPath: eligibleEnv(t)}, cfg)
	if rr.count() != 1 || rr.bodies[0]["prev_session_key"] != "k-old" || rr.bodies[0]["source"] != "resume" {
		t.Fatalf("register 본문: %v", rr.bodies)
	}
	if !strings.Contains(out, "session_ref grace-1") {
		t.Fatal(out)
	}
	if st, _ := client.LoadState(cfg.DataDir, "grace-1"); st.SessionKey != "k-new" {
		t.Fatalf("키 갱신 안 됨: %+v", st)
	}
	if !client.IsJoined(cfg.DataDir, "grace-1") || !fileExists(idlePath(cfg, "grace-1")) {
		t.Fatal("join 기록 또는 idle 표식 없음")
	}
}

func TestSessionStartCompactJoinedKeepsKey(t *testing.T) {
	rr := &registerRecorder{}
	cfg := fakeCfg(t, rr.handler("k-same"))
	joinSession(t, cfg, "grace-2", "k-same")
	runHook(t, "session-start", Input{SessionID: "grace-2", CWD: t.TempDir(), Source: "compact", TranscriptPath: eligibleEnv(t)}, cfg)
	if rr.count() != 1 || rr.bodies[0]["prev_session_key"] != "k-same" {
		t.Fatalf("register 본문: %v", rr.bodies)
	}
	if fileExists(idlePath(cfg, "grace-2")) {
		t.Fatal("compact 에서 idle 표식 생성")
	}
	if !client.IsJoined(cfg.DataDir, "grace-2") {
		t.Fatal("join 기록이 사라졌다")
	}
}

func TestSessionStartLegacyStateNotRegistered(t *testing.T) {
	var endKey atomic.Value
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/directory" { // 토큰 확인
			w.Write([]byte(`{}`))
			return
		}
		if r.URL.Path != "/v1/sessions/end" {
			t.Errorf("서버 호출 금지: %s", r.URL.Path)
		}
		endKey.Store(r.Header.Get("X-Baton-Session"))
		w.WriteHeader(403) // 오류는 무시한다.
	})
	// 옛 자동 등록 상태 파일만 있고 join 기록은 없다.
	client.SaveState(cfg.DataDir, "bob-1", client.SessionState{Name: "alice.mbp.api#1", SessionKey: "legacy"})
	in := Input{SessionID: "bob-1", CWD: t.TempDir(), Source: "resume", TranscriptPath: eligibleEnv(t)}
	_, out, _ := runHook(t, "session-start", in, cfg)
	if !strings.Contains(out, "systemMessage") || !strings.Contains(out, "/baton:join") || strings.Contains(out, "hookSpecificOutput") {
		t.Fatalf("안내가 없다: %q", out)
	}
	if fileExists(filepath.Join(cfg.DataDir, "sessions", "bob-1.json")) || client.IsJoined(cfg.DataDir, "bob-1") {
		t.Fatal("옛 상태 파일이 남았거나 join 처리됐다")
	}
	if k, _ := endKey.Load().(string); k != "legacy" {
		t.Fatalf("옛 키로 /end 를 보내지 않았다: %q", k)
	}
	// 한 번만 안내한다.
	if _, out, _ = runHook(t, "session-start", in, cfg); out != "" {
		t.Fatalf("두 번째 안내: %q", out)
	}
}

func TestSessionStartForkNotRegistered(t *testing.T) {
	cfg := fakeCfg(t, onlyTokenCheck(t))
	// fork 는 새 대화다. 같은 sid 의 join 기록이 어떻게든 있어도 등록하지 않는다.
	joinSession(t, cfg, "bob-2", "k")
	_, out, _ := runHook(t, "session-start", Input{SessionID: "bob-2", CWD: t.TempDir(), Source: "fork", TranscriptPath: eligibleEnv(t)}, cfg)
	if out != "" {
		t.Fatalf("%q", out)
	}
	if _, out, _ = runHook(t, "session-start", Input{SessionID: "bob-3", CWD: t.TempDir(), Source: "fork", TranscriptPath: eligibleEnv(t)}, cfg); out != "" {
		t.Fatalf("%q", out)
	}
	if client.IsJoined(cfg.DataDir, "bob-3") {
		t.Fatal("fork 가 join 됐다")
	}
}

func TestSessionStartIneligibleNoSeen(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("서버 호출 금지: %s", r.URL.Path) })
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "sdk-cli")
	runHook(t, "session-start", Input{SessionID: "frank-2", CWD: t.TempDir(), Source: "startup", TranscriptPath: eligibleEnv(t)}, cfg)
	if _, err := client.LoadSeen(cfg.DataDir, "frank-2"); !os.IsNotExist(err) {
		t.Fatalf("-p·SDK 세션에 seen 이 생겼다: %v", err)
	}
}

func TestClearCarrySamePid(t *testing.T) {
	fastCarry(t)
	t.Setenv("BATON_PARENT_PID", "4242")
	rr := &registerRecorder{}
	cfg := fakeCfg(t, rr.handler("k-new"))
	joinSession(t, cfg, "alice-old", "k-old")
	if err := client.SaveCarry(cfg.DataDir, 4242, client.Carry{OldSID: "alice-old"}); err != nil {
		t.Fatal(err)
	}
	_, out, _ := runHook(t, "session-start", Input{SessionID: "alice-new", CWD: t.TempDir(), Source: "clear", TranscriptPath: eligibleEnv(t)}, cfg)
	if rr.count() != 1 || rr.bodies[0]["prev_session_key"] != "k-old" || rr.bodies[0]["source"] != "clear" {
		t.Fatalf("register 본문: %v", rr.bodies)
	}
	if !strings.Contains(out, "session_ref alice-new") || !client.IsJoined(cfg.DataDir, "alice-new") {
		t.Fatalf("새 sid 가 등록되지 않았다: %q", out)
	}
	if client.IsJoined(cfg.DataDir, "alice-old") || fileExists(filepath.Join(cfg.DataDir, "sessions", "alice-old.json")) {
		t.Fatal("옛 sid 기록이 남았다")
	}
	if fileExists(filepath.Join(cfg.DataDir, "carry", "4242.json")) {
		t.Fatal("인계 기록이 소비되지 않았다")
	}
}

func TestClearCarryOtherPidIgnored(t *testing.T) {
	fastCarry(t)
	t.Setenv("BATON_PARENT_PID", "4242")
	cfg := fakeCfg(t, onlyTokenCheck(t))
	joinSession(t, cfg, "alice-old", "k-old")
	client.SaveCarry(cfg.DataDir, 4243, client.Carry{OldSID: "alice-old"})
	_, out, _ := runHook(t, "session-start", Input{SessionID: "alice-new", CWD: t.TempDir(), Source: "clear", TranscriptPath: eligibleEnv(t)}, cfg)
	if out != "" || client.IsJoined(cfg.DataDir, "alice-new") {
		t.Fatalf("다른 pid 의 인계를 받았다: %q", out)
	}
	if !fileExists(filepath.Join(cfg.DataDir, "carry", "4243.json")) || !client.IsJoined(cfg.DataDir, "alice-old") {
		t.Fatal("남의 인계 기록을 건드렸다")
	}
}

func TestClearCarryStale(t *testing.T) {
	fastCarry(t)
	t.Setenv("BATON_PARENT_PID", "4242")
	cfg := fakeCfg(t, onlyTokenCheck(t))
	joinSession(t, cfg, "alice-old", "k-old")
	client.SaveCarry(cfg.DataDir, 4242, client.Carry{OldSID: "alice-old", At: time.Now().Add(-2 * time.Minute)})
	_, out, _ := runHook(t, "session-start", Input{SessionID: "alice-new", CWD: t.TempDir(), Source: "clear", TranscriptPath: eligibleEnv(t)}, cfg)
	if out != "" || client.IsJoined(cfg.DataDir, "alice-new") {
		t.Fatalf("오래된 인계를 받았다: %q", out)
	}
}

func TestClearCarryFallbackAmbiguousRejected(t *testing.T) {
	fastCarry(t)
	t.Setenv("BATON_PARENT_PID", "") // pid 를 모르는 폴백
	cfg := fakeCfg(t, onlyTokenCheck(t))
	tp := eligibleEnv(t)
	dir := filepath.Dir(tp)
	joinSession(t, cfg, "alice-old1", "k1")
	joinSession(t, cfg, "alice-old2", "k2")
	client.SaveCarry(cfg.DataDir, 0, client.Carry{OldSID: "alice-old1", TranscriptDir: dir})
	client.SaveCarry(cfg.DataDir, 0, client.Carry{OldSID: "alice-old2", TranscriptDir: dir})
	_, out, _ := runHook(t, "session-start", Input{SessionID: "alice-new", CWD: t.TempDir(), Source: "clear", TranscriptPath: tp}, cfg)
	if out != "" || client.IsJoined(cfg.DataDir, "alice-new") {
		t.Fatalf("모호한데 인계했다: %q", out)
	}
	if !client.IsJoined(cfg.DataDir, "alice-old1") || !client.IsJoined(cfg.DataDir, "alice-old2") {
		t.Fatal("옛 기록이 지워졌다")
	}
}

func TestClearCarryFallbackUnique(t *testing.T) {
	fastCarry(t)
	t.Setenv("BATON_PARENT_PID", "")
	rr := &registerRecorder{}
	cfg := fakeCfg(t, rr.handler("k-new"))
	tp := eligibleEnv(t)
	joinSession(t, cfg, "alice-old1", "k1")
	client.SaveCarry(cfg.DataDir, 0, client.Carry{OldSID: "alice-old1", TranscriptDir: filepath.Dir(tp)})
	// 다른 프로젝트 디렉터리의 후보는 세지 않는다.
	client.SaveCarry(cfg.DataDir, 0, client.Carry{OldSID: "alice-old2", TranscriptDir: "/elsewhere"})
	runHook(t, "session-start", Input{SessionID: "alice-new", CWD: t.TempDir(), Source: "clear", TranscriptPath: tp}, cfg)
	if rr.count() != 1 || rr.bodies[0]["prev_session_key"] != "k1" || !client.IsJoined(cfg.DataDir, "alice-new") {
		t.Fatalf("유일 후보 인계 실패: %v", rr.bodies)
	}
}

func TestSessionEndClearWritesCarryWithoutEnd(t *testing.T) {
	t.Setenv("BATON_PARENT_PID", "4242")
	var ends atomic.Int32
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/sessions/end" {
			ends.Add(1)
		}
		w.WriteHeader(204)
	})
	tp := eligibleEnv(t)
	runHook(t, "session-end", Input{SessionID: sid, Reason: "clear", TranscriptPath: tp}, cfg)
	if ends.Load() != 0 {
		t.Fatal("clear 인데 /end 를 보냈다(인계 경쟁)")
	}
	if !client.IsJoined(cfg.DataDir, sid) || !fileExists(filepath.Join(cfg.DataDir, "sessions", sid+".json")) {
		t.Fatal("SessionEnd 가 join 기록을 지웠다")
	}
	c, ok := client.TakeCarry(cfg.DataDir, 4242, "", time.Now())
	if !ok || c.OldSID != sid || c.TranscriptDir != filepath.Dir(tp) {
		t.Fatalf("인계 내용: %+v %v", c, ok)
	}
	// clear 가 아니면 인계 기록 없이 /end 를 보내고 표식을 남긴다.
	runHook(t, "session-end", Input{SessionID: sid, Reason: "other", TranscriptPath: tp}, cfg)
	if fileExists(filepath.Join(cfg.DataDir, "carry", "4242.json")) {
		t.Fatal("clear 가 아닌데 인계 기록을 남겼다")
	}
	if ends.Load() != 1 {
		t.Fatal("clear 가 아니면 /end 를 보내야 한다")
	}
	if st, _ := client.LoadState(cfg.DataDir, sid); !st.EndedBySelf {
		t.Fatal("내가 끝냄 표식이 없다")
	}
}

// clear 인계에서 어느 순서로 와도 서버에는 /end 가 가지 않아 되살린 세션이 끝나지 않는다.
func TestClearHandoffRaceNewSessionSurvives(t *testing.T) {
	fastCarry(t)
	t.Setenv("BATON_PARENT_PID", "4242")
	rr := &registerRecorder{}
	cfg := fakeCfg(t, rr.handler("k-old")) // 재키 없이 같은 키를 돌려주는 서버
	tp := eligibleEnv(t)
	joinSession(t, cfg, "alice-old", "k-old")
	runHook(t, "session-end", Input{SessionID: "alice-old", Reason: "clear", TranscriptPath: tp}, cfg)
	runHook(t, "session-start", Input{SessionID: "alice-new", CWD: t.TempDir(), Source: "clear", TranscriptPath: tp}, cfg)
	if !client.IsJoined(cfg.DataDir, "alice-new") {
		t.Fatal("새 대화가 이어받지 못했다")
	}
	rr.mu.Lock()
	defer rr.mu.Unlock()
	if len(rr.ends) != 0 {
		t.Fatalf("옛 대화의 SessionEnd 가 /end 를 보냈다: %v", rr.ends)
	}
}

// SessionStart(clear)가 먼저 인계를 끝낸 뒤 옛 대화의 SessionEnd(clear)가 와도 인계 기록이 남지 않는다.
func TestClearHandoffRaceStartBeforeEndLeavesNoCarry(t *testing.T) {
	t.Setenv("BATON_PARENT_PID", "4242")
	rr := &registerRecorder{}
	cfg := fakeCfg(t, rr.handler("k-old"))
	tp := eligibleEnv(t)
	joinSession(t, cfg, "alice-old", "k-old")
	client.SaveCurrent(cfg.DataDir, 4242, "alice-old")
	client.SaveSeen(cfg.DataDir, "alice-old", client.Seen{CWD: "/x", TranscriptPath: tp})
	runHook(t, "session-start", Input{SessionID: "alice-new", CWD: t.TempDir(), Source: "clear", TranscriptPath: tp}, cfg)
	runHook(t, "session-end", Input{SessionID: "alice-old", Reason: "clear", TranscriptPath: tp}, cfg)
	if !client.IsJoined(cfg.DataDir, "alice-new") {
		t.Fatal("새 대화가 이어받지 못했다")
	}
	if ents, _ := os.ReadDir(filepath.Join(cfg.DataDir, "carry")); len(ents) != 0 {
		t.Fatalf("인계 기록이 남았다: %v", ents)
	}
	// 60초가 지나 정리가 돌아도 이어받은 키를 끊지 않는다.
	runHook(t, "session-start", Input{SessionID: "frank-9", CWD: t.TempDir(), Source: "startup", TranscriptPath: tp}, cfg)
	if len(rr.ends) != 0 {
		t.Fatalf("/end 호출: %v", rr.ends)
	}
}

// 인계가 끝난 뒤 옛 sid 앞으로 남은 인계 기록(다른 pid·pid 없음)도 함께 지운다.
func TestClearHandoffDropsOldSidCarries(t *testing.T) {
	t.Setenv("BATON_PARENT_PID", "4242")
	cfg := fakeCfg(t, (&registerRecorder{}).handler("k-old"))
	tp := eligibleEnv(t)
	joinSession(t, cfg, "alice-old", "k-old")
	client.SaveCurrent(cfg.DataDir, 4242, "alice-old")
	client.SaveSeen(cfg.DataDir, "alice-old", client.Seen{CWD: "/x", TranscriptPath: tp})
	client.SaveCarry(cfg.DataDir, 0, client.Carry{OldSID: "alice-old", Key: "k-old", TranscriptDir: filepath.Dir(tp)})
	runHook(t, "session-start", Input{SessionID: "alice-new", CWD: t.TempDir(), Source: "clear", TranscriptPath: tp}, cfg)
	if ents, _ := os.ReadDir(filepath.Join(cfg.DataDir, "carry")); len(ents) != 0 {
		t.Fatalf("옛 sid 의 인계 기록이 남았다: %v", ents)
	}
}

// 인계 실패로 되살린 인계 기록의 옛 대화가 resume 으로 되살아나면 그 인계 기록을 지운다(60초 뒤 /end 금지).
func TestResumeDropsCarryOfSameSessionAndKey(t *testing.T) {
	t.Setenv("BATON_PARENT_PID", "4242")
	rr := &registerRecorder{}
	cfg := fakeCfg(t, rr.handler("k-old"))
	tp := eligibleEnv(t)
	joinSession(t, cfg, "alice-old", "k-old")
	client.SaveCarry(cfg.DataDir, 11, client.Carry{OldSID: "alice-old", Key: "k-old", At: time.Now().Add(-30 * time.Second)})
	client.SaveCarry(cfg.DataDir, 12, client.Carry{OldSID: "alice-other", Key: "k-old", At: time.Now().Add(-30 * time.Second)})
	client.SaveCarry(cfg.DataDir, 13, client.Carry{OldSID: "alice-keep", Key: "k-keep", At: time.Now().Add(-30 * time.Second)})
	runHook(t, "session-start", Input{SessionID: "alice-old", CWD: t.TempDir(), Source: "resume", TranscriptPath: tp}, cfg)
	for _, n := range []string{"11.json", "12.json"} {
		if fileExists(filepath.Join(cfg.DataDir, "carry", n)) {
			t.Fatalf("낡은 인계 기록 %s 가 남았다", n)
		}
	}
	if !fileExists(filepath.Join(cfg.DataDir, "carry", "13.json")) {
		t.Fatal("무관한 인계 기록을 지웠다")
	}
}

// 정리 시점에 옛 대화가 이미 되살아났으면(join 기록 + 인계 이후에 쓴 상태 파일) /end 를 보내지 않는다.
func TestStaleCarrySkippedWhenOldSessionRevived(t *testing.T) {
	rr := &registerRecorder{}
	cfg := fakeCfg(t, rr.handler("k-x"))
	now := time.Now()
	joinSession(t, cfg, "alice-back", "k-back") // 상태 파일 mtime = 지금(인계 기록보다 나중)
	joinSession(t, cfg, "alice-gone", "k-gone")
	ageFile(t, filepath.Join(cfg.DataDir, "sessions", "alice-gone.json"), 10*time.Minute) // 인계 기록보다 먼저
	client.SaveCarry(cfg.DataDir, 11, client.Carry{OldSID: "alice-back", Key: "k-back", At: now.Add(-90 * time.Second)})
	client.SaveCarry(cfg.DataDir, 12, client.Carry{OldSID: "alice-gone", Key: "k-gone", At: now.Add(-90 * time.Second)})
	runHook(t, "session-start", Input{SessionID: "frank-3", CWD: t.TempDir(), Source: "startup", TranscriptPath: eligibleEnv(t)}, cfg)
	if len(rr.ends) != 1 || rr.ends[0] != "k-gone" {
		t.Fatalf("/end 호출: %v", rr.ends)
	}
	if fileExists(filepath.Join(cfg.DataDir, "carry", "11.json")) {
		t.Fatal("건너뛴 인계 기록이 남았다")
	}
}

// 429 는 등록 실패다. 인계 기록을 되살리고 안내한다.
func TestClearHandoff429KeepsCarry(t *testing.T) {
	t.Setenv("BATON_PARENT_PID", "4242")
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(429)
		w.Write([]byte(`{"error":{"code":"rate_limited"}}`))
	})
	tp := eligibleEnv(t)
	joinSession(t, cfg, "alice-old", "k-old")
	client.SaveCurrent(cfg.DataDir, 4242, "alice-old")
	client.SaveSeen(cfg.DataDir, "alice-old", client.Seen{CWD: "/x", TranscriptPath: tp})
	_, out, _ := runHook(t, "session-start", Input{SessionID: "alice-new", CWD: t.TempDir(), Source: "clear", TranscriptPath: tp}, cfg)
	c, ok := client.TakeCarry(cfg.DataDir, 4242, "", time.Now())
	if !ok || c.OldSID != "alice-old" || c.Key != "k-old" {
		t.Fatalf("인계 기록이 남지 않았다: %+v %v", c, ok)
	}
	if !strings.Contains(out, "rate_limited") || !strings.Contains(out, msgCarryFailed) {
		t.Fatalf("안내가 없다: %q", out)
	}
	if client.IsJoined(cfg.DataDir, "alice-new") || !client.IsJoined(cfg.DataDir, "alice-old") {
		t.Fatal("join 기록이 잘못 바뀌었다")
	}
}

// pid 가 재사용돼 직전 sid 의 transcript 디렉터리가 다르면 인계하지 않는다.
func TestClearDirectHandoffRequiresSameTranscriptDir(t *testing.T) {
	for name, seen := range map[string]*client.Seen{
		"디렉터리 다름": {CWD: "/x", TranscriptPath: "/elsewhere/projects/q/alice-old.jsonl"},
		"seen 없음": nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("BATON_PARENT_PID", "4242")
			cfg := fakeCfg(t, onlyTokenCheck(t))
			joinSession(t, cfg, "alice-old", "k-old")
			client.SaveCurrent(cfg.DataDir, 4242, "alice-old")
			if seen != nil {
				client.SaveSeen(cfg.DataDir, "alice-old", *seen)
			}
			runHook(t, "session-start", Input{SessionID: "alice-new", CWD: t.TempDir(), Source: "clear", TranscriptPath: eligibleEnv(t)}, cfg)
			if client.IsJoined(cfg.DataDir, "alice-new") || !client.IsJoined(cfg.DataDir, "alice-old") {
				t.Fatal("인계하면 안 되는데 인계했다")
			}
		})
	}
}

// heartbeat 가 성공하면 join 기록 mtime 을 갱신한다(90일 정리 방지).
func TestPromptTouchesJoined(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"unread":0}`)) })
	p := filepath.Join(cfg.DataDir, "joined", sid)
	ageFile(t, p, 100*24*time.Hour)
	runHook(t, "prompt", Input{SessionID: sid, CWD: t.TempDir(), Prompt: "hi", TranscriptPath: eligibleEnv(t)}, cfg)
	if fi, err := os.Stat(p); err != nil || time.Since(fi.ModTime()) > time.Minute {
		t.Fatalf("joined mtime 이 갱신되지 않았다: %v", err)
	}
}

// 인계 직후 옛 대기자가 받은 wake 는 새 대화로 넘긴다(서버 wake_cursor 가 이미 올랐다).
func TestWaitHandoffPassesWakeToNewSession(t *testing.T) {
	oldIdle := idleWaitPoll
	idleWaitPoll = 10 * time.Millisecond
	defer func() { idleWaitPoll = oldIdle }()
	pid := os.Getpid()
	t.Setenv("BATON_PARENT_PID", strconv.Itoa(pid))
	var cfg client.Config
	cfg = fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		// 대기 중에 /clear 인계가 끝났다: 새 대화가 join 하고 옛 기록이 사라졌다.
		client.SaveCurrent(cfg.DataDir, pid, "alice-new")
		joinSession(t, cfg, "alice-new", "k-new")
		markIdle(cfg, "alice-new")
		client.RemoveSession(cfg.DataDir, sid)
		w.Write([]byte(`{"wake":true,"cursor":1,"count":1}`))
	})
	client.SaveCurrent(cfg.DataDir, pid, sid)
	tp := eligibleEnv(t)
	markIdle(cfg, sid)
	c, _, se := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "Stop"}, cfg)
	if c != 2 || !strings.Contains(se, "baton:") {
		t.Fatalf("code=%d %q", c, se)
	}
	if !fileExists(mailturnPath(cfg, "alice-new")) || fileExists(mailturnPath(cfg, sid)) {
		t.Fatal("mailturn 은 새 sid 로 써야 한다")
	}
}

// 새 대화가 미등록이면(leave 등) wake 를 넘기지 않는다.
func TestWaitWakeDroppedWhenNewSessionUnjoined(t *testing.T) {
	oldIdle := idleWaitPoll
	idleWaitPoll = 10 * time.Millisecond
	defer func() { idleWaitPoll = oldIdle }()
	pid := os.Getpid()
	t.Setenv("BATON_PARENT_PID", strconv.Itoa(pid))
	var cfg client.Config
	cfg = fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		client.SaveCurrent(cfg.DataDir, pid, "alice-new")
		client.RemoveSession(cfg.DataDir, sid)
		w.Write([]byte(`{"wake":true,"cursor":1,"count":1}`))
	})
	client.SaveCurrent(cfg.DataDir, pid, sid)
	tp := eligibleEnv(t)
	markIdle(cfg, sid)
	c, _, se := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "Stop"}, cfg)
	if c != 0 || se != "" || fileExists(mailturnPath(cfg, "alice-new")) {
		t.Fatalf("code=%d %q", c, se)
	}
}

func TestSessionEndUnjoinedNoCallNoCarry(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("서버 호출 금지: %s", r.URL.Path) })
	t.Setenv("BATON_PARENT_PID", "4242")
	runHook(t, "session-end", Input{SessionID: "frank-3", Reason: "clear", TranscriptPath: eligibleEnv(t)}, cfg)
	if fileExists(filepath.Join(cfg.DataDir, "carry", "4242.json")) {
		t.Fatal("미등록 세션이 인계 기록을 남겼다")
	}
}

func TestWaitUnjoinedSessionStartExitsFast(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("서버 호출 금지: %s", r.URL.Path) })
	tp := eligibleEnv(t)
	for _, src := range []string{"startup", "fork", "resume", "compact"} {
		begin := time.Now()
		c, _, _ := runHook(t, "wait", Input{SessionID: "frank-4", TranscriptPath: tp, HookEventName: "SessionStart", Source: src}, cfg)
		if c != 0 || time.Since(begin) > time.Second {
			t.Fatalf("%s: code=%d %v", src, c, time.Since(begin))
		}
	}
	// join 한 대화라도 startup·fork 는 상태 파일을 기다리지 않는다.
	joinSession(t, cfg, "frank-5", "k")
	ageFile(t, filepath.Join(cfg.DataDir, "sessions", "frank-5.json"), time.Hour)
	for _, src := range []string{"startup", "fork"} {
		begin := time.Now()
		if c, _, _ := runHook(t, "wait", Input{SessionID: "frank-5", TranscriptPath: tp, HookEventName: "SessionStart", Source: src}, cfg); c != 0 || time.Since(begin) > time.Second {
			t.Fatalf("%s: code=%d %v", src, c, time.Since(begin))
		}
	}
}

func TestWaitLegacyStateNoPoll(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("서버 호출 금지: %s", r.URL.Path) })
	client.SaveState(cfg.DataDir, "bob-4", client.SessionState{Name: "alice.mbp.api#1", SessionKey: "legacy"})
	tp := eligibleEnv(t)
	for _, ev := range []string{"PostToolUse", "Stop"} {
		begin := time.Now()
		if c, _, _ := runHook(t, "wait", Input{SessionID: "bob-4", TranscriptPath: tp, HookEventName: ev}, cfg); c != 0 || time.Since(begin) > time.Second {
			t.Fatalf("%s: code=%d", ev, c)
		}
	}
}

func TestWaitPostToolUseAfterJoinPolls(t *testing.T) {
	var polls atomic.Int32
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		polls.Add(1)
		w.Write([]byte(`{"wake":true,"cursor":1,"count":1}`))
	})
	// join 도구 직후: 상태 파일과 join 기록이 막 생겼다. 유휴 표식이 있어 바로 wake 한다.
	joinSession(t, cfg, "grace-3", "k")
	markIdle(cfg, "grace-3")
	c, _, se := runHook(t, "wait", Input{SessionID: "grace-3", TranscriptPath: eligibleEnv(t), HookEventName: "PostToolUse"}, cfg)
	if c != 2 || polls.Load() != 1 || strings.TrimSpace(se) != WakeHint {
		t.Fatalf("code=%d polls=%d %q", c, polls.Load(), se)
	}
}

func TestWaitLeaveExitsWithoutRetryWindow(t *testing.T) {
	oldPoll, oldWin, oldEvery := keyRetryPoll, keyRetryWindow, keyRetryEvery
	keyRetryPoll, keyRetryWindow, keyRetryEvery = 10*time.Millisecond, time.Minute, time.Minute
	defer func() { keyRetryPoll, keyRetryWindow, keyRetryEvery = oldPoll, oldWin, oldEvery }()
	var cfg client.Config
	cfg = fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		// leave: 서버 종료와 함께 기록이 지워진 뒤 long-poll 이 410 으로 돌아온다.
		client.RemoveSession(cfg.DataDir, sid)
		w.WriteHeader(410)
	})
	tp := eligibleEnv(t)
	done := make(chan int, 1)
	go func() {
		c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "PostToolUse"}, cfg)
		done <- c
	}()
	select {
	case c := <-done:
		if c != 0 {
			t.Fatal(c)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leave 뒤에도 재시도 창에 머문다")
	}
}

func TestPromptUnjoinedNoHeartbeatButClearsMailturn(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("서버 호출 금지: %s", r.URL.Path) })
	client.SaveState(cfg.DataDir, "bob-5", client.SessionState{Name: "alice.mbp.api#1", SessionKey: "legacy"})
	mt := mailturnPath(cfg, "bob-5")
	client.WriteFile0600(mt, []byte("x"))
	ageFile(t, mt, time.Minute)
	client.WriteFile0600(idlePath(cfg, "bob-5"), []byte("x"))
	code, out, _ := runHook(t, "prompt", Input{SessionID: "bob-5", Prompt: "hi"}, cfg)
	if code != 0 || out != "" {
		t.Fatal(code, out)
	}
	if fileExists(mt) || fileExists(idlePath(cfg, "bob-5")) {
		t.Fatal("미등록 세션에서 mailturn·idle 이 남았다")
	}
}

func TestPrompt410DropsJoined(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(410) })
	_, out, _ := runHook(t, "prompt", Input{SessionID: sid, Prompt: "hi"}, cfg)
	if !strings.Contains(out, "/baton:join") {
		t.Fatal(out)
	}
	if client.IsJoined(cfg.DataDir, sid) || fileExists(filepath.Join(cfg.DataDir, "sessions", sid+".json")) {
		t.Fatal("410 뒤에도 join 기록이 남았다")
	}
	// 이어서 재개해도 되살리지 않는다.
	if _, out, _ = runHook(t, "prompt", Input{SessionID: sid, Prompt: "again"}, cfg); out != "" {
		t.Fatalf("두 번째: %q", out)
	}
}

func TestPretoolJoinRefMismatchDenied(t *testing.T) {
	cfg := client.Config{DataDir: t.TempDir()}
	const p = "mcp__plugin_baton_mail__"
	for _, tool := range []string{"join", "leave"} {
		for _, ti := range []json.RawMessage{
			json.RawMessage(`{"session_ref":"other"}`), json.RawMessage(`{}`), nil,
		} {
			_, out, _ := runHook(t, "pretool", Input{SessionID: sid, ToolName: p + tool, ToolInput: ti, PermissionMode: "default"}, cfg)
			if !strings.Contains(out, `"permissionDecision":"deny"`) {
				t.Errorf("%s %s: %s", tool, ti, out)
			}
		}
		_, out, _ := runHook(t, "pretool", Input{SessionID: sid, ToolName: p + tool, ToolInput: json.RawMessage(`{"session_ref":"` + sid + `"}`), PermissionMode: "default"}, cfg)
		if out != "" {
			t.Errorf("%s 일치인데 막혔다: %s", tool, out)
		}
	}
}

func TestPretoolJoinLeaveDeniedInMailTurn(t *testing.T) {
	cfg := client.Config{DataDir: t.TempDir()}
	client.WriteFile0600(mailturnPath(cfg, sid), []byte("x"))
	const p = "mcp__plugin_baton_mail__"
	for _, tool := range []string{"join", "leave"} {
		_, out, _ := runHook(t, "pretool", Input{SessionID: sid, ToolName: p + tool, ToolInput: json.RawMessage(`{"session_ref":"` + sid + `"}`), PermissionMode: "default"}, cfg)
		if !strings.Contains(out, `"permissionDecision":"deny"`) {
			t.Errorf("%s: 메시지 턴에서 허용됐다: %s", tool, out)
		}
	}
}

func TestSessionEndIneligibleNoCall(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("서버 호출 금지: %s", r.URL.Path) })
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "sdk-cli")
	t.Setenv("BATON_PARENT_PID", "4242")
	runHook(t, "session-end", Input{SessionID: sid, Reason: "other"}, cfg)
	runHook(t, "session-end", Input{SessionID: sid, Reason: "clear"}, cfg)
	if fileExists(filepath.Join(cfg.DataDir, "carry", "4242.json")) {
		t.Fatal("부적격 세션이 인계 기록을 남겼다")
	}
}

func TestPromptIneligibleNoHeartbeat(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("서버 호출 금지: %s", r.URL.Path) })
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "sdk-cli")
	if code, out, _ := runHook(t, "prompt", Input{SessionID: sid, Prompt: "hi"}, cfg); code != 0 || out != "" {
		t.Fatal(code, out)
	}
}

// SessionEnd 가 끝낸 등록이 재개 때 되살려지지 못했다면, prompt 의 410 은 같은 sid·prev 키로 재등록한다.
func TestPrompt410AfterSelfEndReregisters(t *testing.T) {
	rr := &registerRecorder{}
	reg := rr.handler("k-new")
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/sessions/heartbeat" {
			w.WriteHeader(410)
			return
		}
		reg(w, r)
	})
	st, _ := client.LoadState(cfg.DataDir, sid)
	st.EndedBySelf = true
	client.SaveState(cfg.DataDir, sid, st)
	_, out, _ := runHook(t, "prompt", Input{SessionID: sid, CWD: t.TempDir(), Prompt: "hi"}, cfg)
	if out != "" {
		t.Fatalf("조용히 복구돼야 한다: %q", out)
	}
	if rr.count() != 1 || rr.bodies[0]["prev_session_key"] != "abc" || rr.bodies[0]["claude_session_id"] != sid {
		t.Fatalf("register 본문: %v", rr.bodies)
	}
	if st, _ := client.LoadState(cfg.DataDir, sid); st.SessionKey != "k-new" || st.EndedBySelf || !client.IsJoined(cfg.DataDir, sid) {
		t.Fatalf("상태: %+v", st)
	}
}

func TestPrompt410AfterSelfEndReregisterFails(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/sessions/heartbeat" {
			w.WriteHeader(410)
			return
		}
		w.WriteHeader(500)
	})
	st, _ := client.LoadState(cfg.DataDir, sid)
	st.EndedBySelf = true
	client.SaveState(cfg.DataDir, sid, st)
	_, out, _ := runHook(t, "prompt", Input{SessionID: sid, CWD: t.TempDir(), Prompt: "hi"}, cfg)
	if !strings.Contains(out, "/baton:join") {
		t.Fatalf("안내가 없다: %q", out)
	}
	if !client.IsJoined(cfg.DataDir, sid) {
		t.Fatal("재등록 실패에 join 기록을 지웠다")
	}
}

// 토큰을 바꾼 뒤 열려 있던 대화(상태 파일의 토큰 지문이 현재 토큰과 다름)의 410 은 같은 키로 조용히 재등록한다.
func TestPrompt410AfterTokenChangeReregisters(t *testing.T) {
	rr := &registerRecorder{}
	reg := rr.handler("k-new")
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/sessions/heartbeat" {
			w.WriteHeader(410)
			return
		}
		reg(w, r)
	})
	st, _ := client.LoadState(cfg.DataDir, sid)
	st.TokenFP = client.TokenFP("btk_old_" + strings.Repeat("A", 43))
	client.SaveState(cfg.DataDir, sid, st)
	_, out, _ := runHook(t, "prompt", Input{SessionID: sid, CWD: t.TempDir(), Prompt: "hi"}, cfg)
	if out != "" || rr.count() != 1 || rr.bodies[0]["prev_session_key"] != "abc" {
		t.Fatalf("조용히 재등록돼야 한다: out=%q bodies=%v", out, rr.bodies)
	}
	if st, _ := client.LoadState(cfg.DataDir, sid); st.SessionKey != "k-new" || st.TokenFP != client.TokenFP(cfg.Token) {
		t.Fatalf("상태: %+v", st)
	}
}

// 토큰이 그대로인 410(관리자 종료 등)은 재등록하지 않는다.
func TestPrompt410SameTokenDoesNotReregister(t *testing.T) {
	rr := &registerRecorder{}
	reg := rr.handler("k-new")
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/sessions/heartbeat" {
			w.WriteHeader(410)
			return
		}
		reg(w, r)
	})
	st, _ := client.LoadState(cfg.DataDir, sid)
	st.TokenFP = client.TokenFP(cfg.Token)
	client.SaveState(cfg.DataDir, sid, st)
	_, out, _ := runHook(t, "prompt", Input{SessionID: sid, CWD: t.TempDir(), Prompt: "hi"}, cfg)
	if rr.count() != 0 || !strings.Contains(out, "/baton:join") {
		t.Fatalf("재등록하면 안 된다: out=%q n=%d", out, rr.count())
	}
}

// 서버가 연속으로 응답하지 않으면 쿨다운 동안 prompt 가 서버를 부르지 않는다. 서버가 응답하면 풀린다.
func TestPromptServerDownCooldown(t *testing.T) {
	var calls int
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(200)
		w.Write([]byte(`{"unread":0}`))
	})
	for i := 0; i < client.DownAfter; i++ {
		client.NoteServerFailure(cfg.DataDir, time.Now())
	}
	runHook(t, "prompt", Input{SessionID: sid, CWD: t.TempDir(), Prompt: "hi"}, cfg)
	if calls != 0 {
		t.Fatalf("쿨다운 중에 서버를 불렀다: %d", calls)
	}
	// 쿨다운이 지난 뒤(마지막 실패가 오래전)에는 부르고, 응답하면 기록이 지워진다.
	client.NoteServerFailure(cfg.DataDir, time.Now().Add(-time.Hour))
	runHook(t, "prompt", Input{SessionID: sid, CWD: t.TempDir(), Prompt: "hi"}, cfg)
	if calls != 1 || client.ServerDown(cfg.DataDir, time.Now()) {
		t.Fatalf("쿨다운 해제: calls=%d", calls)
	}
}

// 세션 도중 토큰이 폐기돼 heartbeat 가 401 이면 사람 입력에서 한 번만 안내한다(상태 표식으로 반복 방지).
func TestPromptTokenRevoked401NoticeOnce(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		w.Write([]byte(`{"error":"unauthorized"}`))
	})
	_, out, _ := runHook(t, "prompt", Input{SessionID: sid, CWD: t.TempDir(), Prompt: "hi"}, cfg)
	if !strings.Contains(out, "/baton:token") {
		t.Fatalf("첫 401 에 안내가 없다: %q", out)
	}
	_, out, _ = runHook(t, "prompt", Input{SessionID: sid, CWD: t.TempDir(), Prompt: "again"}, cfg)
	if out != "" {
		t.Fatalf("같은 토큰의 401 안내가 반복됐다: %q", out)
	}
}

// 미가입 세션의 시작 토큰 확인은 몇 분 캐시하고 compact 시작에서는 건너뛴다.
func TestSessionStartTokenCheckCachedAndSkippedOnCompact(t *testing.T) {
	var calls int
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Write([]byte(`{}`))
	})
	client.RemoveSession(cfg.DataDir, sid) // 미가입
	in := Input{SessionID: sid, CWD: t.TempDir(), Source: "startup", TranscriptPath: eligibleEnv(t)}
	runHook(t, "session-start", in, cfg)
	runHook(t, "session-start", in, cfg)
	if calls != 1 {
		t.Fatalf("캐시 안에서 directory 를 %d번 불렀다", calls)
	}
	cfg2 := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { calls++; w.Write([]byte(`{}`)) })
	client.RemoveSession(cfg2.DataDir, sid)
	calls = 0
	in.Source = "compact"
	runHook(t, "session-start", in, cfg2)
	if calls != 0 {
		t.Fatalf("compact 시작이 토큰을 확인했다: %d", calls)
	}
}

func TestClearNoJoinedSkipsCarryWait(t *testing.T) {
	ow, op := carryWait, carryPoll
	carryWait, carryPoll = 5*time.Second, 10*time.Millisecond
	t.Cleanup(func() { carryWait, carryPoll = ow, op })
	t.Setenv("BATON_PARENT_PID", "4242")
	cfg := fakeCfg(t, onlyTokenCheck(t))
	client.RemoveSession(cfg.DataDir, sid) // join 기록이 하나도 없다.
	begin := time.Now()
	runHook(t, "session-start", Input{SessionID: "frank-9", CWD: t.TempDir(), Source: "clear", TranscriptPath: eligibleEnv(t)}, cfg)
	if d := time.Since(begin); d > 2*time.Second {
		t.Fatalf("join 기록이 없는데 인계를 기다렸다: %v", d)
	}
}

func TestClearCarryRegisterFailureNotice(t *testing.T) {
	fastCarry(t)
	t.Setenv("BATON_PARENT_PID", "4242")
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })
	joinSession(t, cfg, "alice-old", "k-old")
	client.SaveCarry(cfg.DataDir, 4242, client.Carry{OldSID: "alice-old"})
	_, out, _ := runHook(t, "session-start", Input{SessionID: "alice-new", CWD: t.TempDir(), Source: "clear", TranscriptPath: eligibleEnv(t)}, cfg)
	if !strings.Contains(out, "systemMessage") || !strings.Contains(out, "/baton:join") {
		t.Fatalf("실패 안내가 없다: %q", out)
	}
}

func TestSessionStartGCsStaleRecords(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {})
	client.SaveSeen(cfg.DataDir, "old-seen", client.Seen{})
	ageFile(t, filepath.Join(cfg.DataDir, "seen", "old-seen.json"), 31*24*time.Hour)
	runHook(t, "session-start", Input{SessionID: "frank-8", CWD: t.TempDir(), Source: "startup", TranscriptPath: eligibleEnv(t)}, cfg)
	if fileExists(filepath.Join(cfg.DataDir, "seen", "old-seen.json")) {
		t.Fatal("오래된 seen 이 남았다")
	}
	if _, err := client.LoadSeen(cfg.DataDir, "frank-8"); err != nil {
		t.Fatal("새 seen 이 지워졌다")
	}
}

// 인계 뒤 옛 sid 의 대기자는 깨우지 않고 끝난다(새 대화가 같은 키를 쓴다).
func TestWaitWakeAfterHandoffDoesNotWake(t *testing.T) {
	oldIdle := idleWaitPoll
	idleWaitPoll = 10 * time.Millisecond
	defer func() { idleWaitPoll = oldIdle }()
	var cfg client.Config
	cfg = fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		client.RemoveSession(cfg.DataDir, sid) // 대기 중에 인계가 일어났다.
		w.Write([]byte(`{"wake":true,"cursor":1,"count":1}`))
	})
	tp := eligibleEnv(t)
	markIdle(cfg, sid)
	c, _, se := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "PostToolUse"}, cfg)
	if c != 0 || se != "" {
		t.Fatalf("code=%d %q", c, se)
	}
	if fileExists(mailturnPath(cfg, sid)) {
		t.Fatal("mailturn 이 생겼다")
	}
}

func TestWaitExitsAtLoopStartAfterHandoff(t *testing.T) {
	oldB := backoffBase
	backoffBase = 10 * time.Millisecond
	defer func() { backoffBase = oldB }()
	var cfg client.Config
	var polls atomic.Int32
	cfg = fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		if polls.Add(1) == 1 {
			client.RemoveSession(cfg.DataDir, sid)
		}
		w.Write([]byte(`{"wake":false,"cursor":0,"count":0}`))
	})
	tp := eligibleEnv(t)
	done := make(chan int, 1)
	go func() {
		c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "PostToolUse"}, cfg)
		done <- c
	}()
	select {
	case c := <-done:
		if c != 0 || polls.Load() != 1 {
			t.Fatal(c, polls.Load())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("인계 뒤에도 계속 poll 한다")
	}
}

func TestSessionStartWritesCurrent(t *testing.T) {
	t.Setenv("BATON_PARENT_PID", "4242")
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {})
	runHook(t, "session-start", Input{SessionID: "frank-1", CWD: t.TempDir(), Source: "startup", TranscriptPath: eligibleEnv(t)}, cfg)
	if got, ok := client.LoadCurrent(cfg.DataDir, 4242); !ok || got != "frank-1" {
		t.Fatalf("current: %q %v", got, ok)
	}
	// 부적격(-p·SDK) 세션은 남기지 않는다.
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "sdk-cli")
	t.Setenv("BATON_PARENT_PID", "4343")
	runHook(t, "session-start", Input{SessionID: "frank-2", CWD: t.TempDir(), Source: "startup", TranscriptPath: eligibleEnv(t)}, cfg)
	if _, ok := client.LoadCurrent(cfg.DataDir, 4343); ok {
		t.Fatal("부적격 세션이 current 를 남겼다")
	}
}

func TestWaitSupersededExitsWithoutPolling(t *testing.T) {
	pid := os.Getpid() // 살아 있는 부모로 쓴다.
	t.Setenv("BATON_PARENT_PID", strconv.Itoa(pid))
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("서버 호출 금지: %s", r.URL.Path) })
	client.SaveCurrent(cfg.DataDir, pid, "alice-new") // 같은 Claude 가 다른 대화로 넘어갔다.
	tp := eligibleEnv(t)
	c, _, se := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "Stop"}, cfg)
	if c != 0 || se != "" {
		t.Fatalf("code=%d %q", c, se)
	}
}

func TestWaitSupersededDuringPollDoesNotWake(t *testing.T) {
	oldIdle := idleWaitPoll
	idleWaitPoll = 10 * time.Millisecond
	defer func() { idleWaitPoll = oldIdle }()
	pid := os.Getpid() // 살아 있는 부모로 쓴다.
	t.Setenv("BATON_PARENT_PID", strconv.Itoa(pid))
	var cfg client.Config
	cfg = fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		client.SaveCurrent(cfg.DataDir, pid, "alice-new") // 대기 중에 새 대화가 시작됐다.
		w.Write([]byte(`{"wake":true,"cursor":1,"count":1}`))
	})
	client.SaveCurrent(cfg.DataDir, pid, sid)
	tp := eligibleEnv(t)
	markIdle(cfg, sid)
	c, _, se := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "Stop"}, cfg)
	if c != 0 || se != "" || fileExists(mailturnPath(cfg, sid)) {
		t.Fatalf("code=%d %q mailturn=%v", c, se, fileExists(mailturnPath(cfg, sid)))
	}
}

func TestWaitCurrentMissingOrSameStillWakes(t *testing.T) {
	oldIdle := idleWaitPoll
	idleWaitPoll = 10 * time.Millisecond
	defer func() { idleWaitPoll = oldIdle }()
	pid := os.Getpid()
	for name, setCur := range map[string]bool{"기록 없음": false, "같은 sid": true} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("BATON_PARENT_PID", strconv.Itoa(pid))
			cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte(`{"wake":true,"cursor":1,"count":1}`))
			})
			if setCur {
				client.SaveCurrent(cfg.DataDir, pid, sid)
			}
			tp := eligibleEnv(t)
			markIdle(cfg, sid)
			c, _, se := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "Stop"}, cfg)
			if c != 2 || !strings.Contains(se, "baton:") {
				t.Fatalf("code=%d %q", c, se)
			}
		})
	}
}

func TestSessionStartEndsStaleCarry(t *testing.T) {
	rr := &registerRecorder{}
	cfg := fakeCfg(t, rr.handler("k-x"))
	now := time.Now()
	client.SaveCarry(cfg.DataDir, 11, client.Carry{OldSID: "alice-stale", Key: "k-stale", At: now.Add(-90 * time.Second)})
	client.SaveCarry(cfg.DataDir, 12, client.Carry{OldSID: "alice-fresh", Key: "k-fresh", At: now.Add(-5 * time.Second)})
	client.SaveCarry(cfg.DataDir, 13, client.Carry{OldSID: "alice-nokey", At: now.Add(-90 * time.Second)})
	runHook(t, "session-start", Input{SessionID: "frank-3", CWD: t.TempDir(), Source: "startup", TranscriptPath: eligibleEnv(t)}, cfg)
	if len(rr.ends) != 1 || rr.ends[0] != "k-stale" {
		t.Fatalf("/end 호출: %v", rr.ends)
	}
	if fileExists(filepath.Join(cfg.DataDir, "carry", "11.json")) || fileExists(filepath.Join(cfg.DataDir, "carry", "13.json")) {
		t.Fatal("정리한 인계 기록이 남았다")
	}
	if !fileExists(filepath.Join(cfg.DataDir, "carry", "12.json")) {
		t.Fatal("신선한 인계 기록을 지웠다")
	}
}

func TestSessionEndClearCarryHasKey(t *testing.T) {
	t.Setenv("BATON_PARENT_PID", "4242")
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("서버 호출 금지: %s", r.URL.Path) })
	joinSession(t, cfg, "alice-old", "k-old")
	runHook(t, "session-end", Input{SessionID: "alice-old", Reason: "clear", TranscriptPath: eligibleEnv(t)}, cfg)
	c, ok := client.TakeCarry(cfg.DataDir, 4242, "", time.Now())
	if !ok || c.OldSID != "alice-old" || c.Key != "k-old" {
		t.Fatalf("%+v %v", c, ok)
	}
}

// current 로 직전 sid 를 알면 carry 를 기다리지 않고 바로 잇는다.
func TestClearDirectHandoffFromCurrent(t *testing.T) {
	ow, op := carryWait, carryPoll
	carryWait, carryPoll = 5*time.Second, 10*time.Millisecond
	t.Cleanup(func() { carryWait, carryPoll = ow, op })
	t.Setenv("BATON_PARENT_PID", "4242")
	rr := &registerRecorder{}
	cfg := fakeCfg(t, rr.handler("k-new"))
	joinSession(t, cfg, "alice-old", "k-old")
	markIdle(cfg, "alice-old")
	client.SaveCurrent(cfg.DataDir, 4242, "alice-old")
	tp := eligibleEnv(t)
	client.SaveSeen(cfg.DataDir, "alice-old", client.Seen{CWD: "/x", TranscriptPath: filepath.Join(filepath.Dir(tp), "alice-old.jsonl")})
	begin := time.Now()
	_, out, _ := runHook(t, "session-start", Input{SessionID: "alice-new", CWD: t.TempDir(), Source: "clear", TranscriptPath: tp}, cfg)
	if d := time.Since(begin); d > 2*time.Second {
		t.Fatalf("직전 sid 를 아는데 기다렸다: %v", d)
	}
	if rr.count() != 1 || rr.bodies[0]["prev_session_key"] != "k-old" || !strings.Contains(out, "session_ref alice-new") {
		t.Fatalf("register: %v %q", rr.bodies, out)
	}
	if client.IsJoined(cfg.DataDir, "alice-old") || fileExists(idlePath(cfg, "alice-old")) {
		t.Fatal("옛 sid 의 join 기록 또는 idle 표식이 남았다")
	}
	if got, _ := client.LoadCurrent(cfg.DataDir, 4242); got != "alice-new" {
		t.Fatalf("current: %q", got)
	}
}

// 직전 sid 가 미등록이면 인계를 기다리지 않는다(다른 join 기록이 있어도).
func TestClearPrevUnjoinedNoWait(t *testing.T) {
	ow, op := carryWait, carryPoll
	carryWait, carryPoll = 5*time.Second, 10*time.Millisecond
	t.Cleanup(func() { carryWait, carryPoll = ow, op })
	t.Setenv("BATON_PARENT_PID", "4242")
	cfg := fakeCfg(t, onlyTokenCheck(t))
	client.SaveCurrent(cfg.DataDir, 4242, "frank-old") // sess-1 은 join 상태지만 이 프로세스의 직전 대화가 아니다.
	begin := time.Now()
	_, out, _ := runHook(t, "session-start", Input{SessionID: "frank-new", CWD: t.TempDir(), Source: "clear", TranscriptPath: eligibleEnv(t)}, cfg)
	if d := time.Since(begin); d > 2*time.Second || out != "" {
		t.Fatalf("기다렸거나 출력이 있다: %v %q", d, out)
	}
	if client.IsJoined(cfg.DataDir, "frank-new") {
		t.Fatal("미등록 대화가 등록됐다")
	}
}

func TestPromptTouchesSeen(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"unread":0}`)) })
	client.SaveSeen(cfg.DataDir, "frank-5", client.Seen{CWD: "/x"})
	p := filepath.Join(cfg.DataDir, "seen", "frank-5.json")
	ageFile(t, p, 20*24*time.Hour)
	runHook(t, "prompt", Input{SessionID: "frank-5", CWD: t.TempDir(), Prompt: "hi", TranscriptPath: eligibleEnv(t)}, cfg) // 미등록이어도 갱신한다.
	if fi, err := os.Stat(p); err != nil || time.Since(fi.ModTime()) > time.Minute {
		t.Fatalf("seen mtime 이 갱신되지 않았다: %v", err)
	}
}

// 인계가 실패하면(등록 실패) 옛 세션이 유령으로 남지 않도록 인계 기록을 되살려 정리 대상으로 만든다.
func TestClearHandoffFailureKeepsCarryForGC(t *testing.T) {
	for name, direct := range map[string]bool{"직전 sid 로 직접": true, "carry 폴링": false} {
		t.Run(name, func(t *testing.T) {
			fastCarry(t)
			t.Setenv("BATON_PARENT_PID", "4242")
			cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })
			joinSession(t, cfg, "alice-old", "k-old")
			tp := eligibleEnv(t)
			if direct {
				client.SaveCurrent(cfg.DataDir, 4242, "alice-old")
				client.SaveSeen(cfg.DataDir, "alice-old", client.Seen{CWD: "/x", TranscriptPath: filepath.Join(filepath.Dir(tp), "alice-old.jsonl")})
			} else {
				client.SaveCarry(cfg.DataDir, 4242, client.Carry{OldSID: "alice-old", Key: "k-old"})
			}
			runHook(t, "session-start", Input{SessionID: "alice-new", CWD: t.TempDir(), Source: "clear", TranscriptPath: tp}, cfg)
			c, ok := client.TakeCarry(cfg.DataDir, 4242, "", time.Now())
			if !ok || c.OldSID != "alice-old" || c.Key != "k-old" {
				t.Fatalf("인계 기록이 남지 않았다: %+v %v", c, ok)
			}
			if !client.IsJoined(cfg.DataDir, "alice-old") {
				t.Fatal("실패한 인계가 옛 join 기록을 지웠다")
			}
		})
	}
}

// 세션 시작에서 서버가 토큰을 401 로 거부하면 사용자에게 보이는 systemMessage 로 /baton:token 을 안내한다.
// 미등록 세션은 GET /v1/directory 로, 등록 세션은 재등록 응답 401 로 알아낸다(서버를 두 번 부르지 않는다).
func TestSessionStartTokenRejectedNotice(t *testing.T) {
	for _, joined := range []bool{false, true} {
		calls := 0
		cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(401)
			w.Write([]byte(`{"error":"unauthorized"}`))
		})
		id := "tk-" + map[bool]string{false: "u", true: "j"}[joined]
		if joined {
			client.SetJoined(cfg.DataDir, id)
		}
		c, out, _ := runHook(t, "session-start", Input{SessionID: id, Source: "resume", CWD: t.TempDir(), TranscriptPath: eligibleEnv(t)}, cfg)
		var doc map[string]any
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("joined=%v: 출력 %q", joined, out)
		}
		msg, _ := doc["systemMessage"].(string)
		if c != 0 || !strings.Contains(msg, "/baton:token") || !strings.Contains(msg, "거부") || strings.Contains(out, cfg.Token) {
			t.Errorf("joined=%v: %d %s", joined, c, out)
		}
		if calls != 1 {
			t.Errorf("joined=%v: 서버 호출 %d회(1회여야 한다)", joined, calls)
		}
	}
}

// 서버 오류(500)·연결 불가는 토큰 거부로 오인시키지 않는다. 토큰 미설정은 서버를 부르지 않는다.
func TestSessionStartNoTokenNoticeOnOtherFailures(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })
	_, out, _ := runHook(t, "session-start", Input{SessionID: "tk-5", Source: "startup", CWD: t.TempDir(), TranscriptPath: eligibleEnv(t)}, cfg)
	if strings.Contains(out, "/baton:token") {
		t.Errorf("500 이 토큰 거부로 안내됐다: %s", out)
	}
	cfg.ServerURL = "https://127.0.0.1:1" // 연결 거부
	_, out, _ = runHook(t, "session-start", Input{SessionID: "tk-6", Source: "startup", CWD: t.TempDir(), TranscriptPath: eligibleEnv(t)}, cfg)
	if strings.Contains(out, "/baton:token") {
		t.Errorf("연결 실패가 토큰 거부로 안내됐다: %s", out)
	}
	cfg = fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("토큰 미설정인데 서버 호출: %s", r.URL.Path)
	})
	cfg.Token = ""
	_, out, _ = runHook(t, "session-start", Input{SessionID: "tk-7", Source: "startup", CWD: t.TempDir(), TranscriptPath: eligibleEnv(t)}, cfg)
	if out != "" {
		t.Errorf("토큰 미설정 출력: %s", out)
	}
}

// onlyTokenCheck 는 등록·세션 API 를 금지하고 세션 시작의 토큰 확인(GET /v1/directory)만 허용하는 대역이다.
func onlyTokenCheck(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/directory" {
			t.Errorf("서버 호출 금지: %s %s", r.Method, r.URL.Path)
		}
		w.Write([]byte(`{}`))
	}
}
