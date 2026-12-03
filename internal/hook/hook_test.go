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
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "") // 개발 환경(Claude Code 안)의 값이 새어 들어오지 않게 한다.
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
		{"  <task-notification>x baton: 새 메일이 도착했다", true},
		{"<task-notification>다른 알림</task-notification>", false},
		{"baton: 새 메일이 도착했다 (래퍼가 바뀐 경우)", true},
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
			MailTurn bool `json:"mail_turn"`
		}
		json.NewDecoder(r.Body).Decode(&b)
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
	if len(gotHuman) != 2 || !gotHuman[1] || !strings.Contains(out, "읽지 않은 메일 3건") {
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
		{"메일 턴 Bash", true, "Bash", nil, "deny"},
		{"메일 턴 Read", true, "Read", nil, "deny"},
		{"메일 턴 ToolSearch", true, "ToolSearch", nil, ""},
		{"사람 턴 inbox 는 allow 금지", false, p + "inbox", ok, ""},
		{"사람 턴 whoami 는 allow 금지", false, p + "whoami", ok, ""},
		{"메일 턴 session_ref 대소문자 키", true, p + "inbox", json.RawMessage(`{"session_ref":"` + sid + `","Session_Ref":"other"}`), "deny"},
		{"사람 턴 session_ref 중복 키", false, p + "send", json.RawMessage(`{"session_ref":"other","session_ref":"` + sid + `"}`), "deny"},
		{"사람 턴 대문자 키만", false, p + "ack", json.RawMessage(`{"SESSION_REF":"` + sid + `"}`), "deny"},
		{"메일 턴 inbox", true, p + "inbox", ok, "allow"},
		{"메일 턴 inbox ref 불일치", true, p + "inbox", other, "deny"},
		{"메일 턴 ack", true, p + "ack", ok, ""},
		{"메일 턴 directory", true, p + "directory", ok, "allow"},
		{"메일 턴 status 불허", true, p + "status", ok, "deny"},
		{"메일 턴 send 는 ask", true, p + "send", ok, "ask"},
		{"메일 턴 reply 는 ask", true, p + "reply", ok, "ask"},
		{"메일 턴 reply 불일치", true, p + "reply", other, "deny"},
		{"메일 턴 다른 MCP", true, "mcp__other__inbox", ok, "deny"},
		{"메일 턴 접두 다른 baton", true, "mcp__baton__whoami", ok, "deny"},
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
	code, out, _ := runHook(t, "session-start", Input{SessionID: "new-1", CWD: t.TempDir(), Source: "startup", TranscriptPath: eligibleEnv(t)}, cfg)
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
	runHook(t, "session-start", Input{SessionID: "s2", CWD: t.TempDir(), Source: "startup", TranscriptPath: eligibleEnv(t)}, cfg)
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
	for _, tp := range []string{"", "/tmp/x.jsonl"} {
		if c, out, _ := runHook(t, "session-start", Input{SessionID: "p1", CWD: t.TempDir(), TranscriptPath: tp}, cfg); c != 0 || out != "" {
			t.Fatal(c, out)
		}
	}
}

func TestSessionStartSessionLimitNotice(t *testing.T) {
	for code, want := range map[string]string{
		"too_many_sessions": "세션 상한(16)에 걸려 이 세션은 메일이 꺼져 있다. 관리자에게 알리거나 다른 세션을 종료하라.",
		"rate_limited":      "rate_limited",
	} {
		cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(429)
			w.Write([]byte(`{"error":"` + code + `","message":"x"}`))
		})
		c, out, _ := runHook(t, "session-start", Input{SessionID: "l1", CWD: t.TempDir(), TranscriptPath: eligibleEnv(t)}, cfg)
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
	if !strings.Contains(out, "메일 등록이 종료됐다(정리·상한 축출·관리자 종료 등). 세션을 다시 시작하면 메일이 켜진다.") {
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
