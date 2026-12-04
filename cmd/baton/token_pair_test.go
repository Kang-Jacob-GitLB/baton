package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const fakeDevice = "DEVICE-CODE-SECRET-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

type pairFixture struct {
	t        *testing.T
	f        *fixture
	dir      string
	mu       sync.Mutex
	polls    int
	pollFn   func(n int) (int, string) // n 번째 poll 의 상태·본문
	started  []string                  // start 요청 본문
	sleeps   []time.Duration
	clock    time.Time
	oldToken string // configure --json 이 내는 token. 진짜 claude 는 sensitive 값을 "" 로 마스킹한다
}

func newPairFixture(t *testing.T) *pairFixture {
	t.Helper()
	p := &pairFixture{t: t, oldToken: "", dir: t.TempDir(), clock: time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/pair/start", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("무인증 호출에 Authorization 이 실렸다")
		}
		var b bytes.Buffer
		b.ReadFrom(r.Body)
		p.mu.Lock()
		p.started = append(p.started, b.String())
		p.mu.Unlock()
		w.Write([]byte(`{"device_code":"` + fakeDevice + `","user_code":"ABCD-2345","expires_in":600,"interval":5,"ip":"192.0.2.10"}`))
	})
	mux.HandleFunc("POST /v1/pair/poll", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("무인증 호출에 Authorization 이 실렸다")
		}
		p.mu.Lock()
		p.polls++
		n := p.polls
		p.mu.Unlock()
		st, body := p.pollFn(n)
		w.WriteHeader(st)
		w.Write([]byte(body))
	})
	ts := httptest.NewTLSServer(mux)
	t.Cleanup(ts.Close)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw})
	if err := os.WriteFile(filepath.Join(p.dir, "ca.pem"), pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(pemBytes)
	f := newFixture("", false)
	f.deps.run = func(_ context.Context, in []byte, name string, args ...string) ([]byte, error) {
		f.calls = append(f.calls, call{stdin: in, args: append([]string{name}, args...)})
		if args[len(args)-1] == "--json" {
			return []byte(`{"inputs":{"server_url":"` + ts.URL + `","token":"` + p.oldToken + `","ca_sha256":"` + hex.EncodeToString(sum[:]) + `"}}`), nil
		}
		return []byte("saved"), nil
	}
	f.deps.getenv = func(k string) string {
		if k == "BATON_DATA" {
			return p.dir
		}
		return ""
	}
	f.deps.hostname = func() (string, error) { return "work-pc", nil }
	f.deps.now = func() time.Time { return p.clock }
	f.deps.sleep = func(_ context.Context, d time.Duration) { p.sleeps = append(p.sleeps, d); p.clock = p.clock.Add(d) }
	p.f = f
	return p
}

func (p *pairFixture) noSecrets(t *testing.T) {
	t.Helper()
	for _, s := range []string{p.f.stdout.String(), p.f.stderr.String()} {
		for _, bad := range []string{"btk_", fakeDevice, "OLD-SECRET-TOKEN"} {
			if strings.Contains(s, bad) {
				t.Fatalf("출력에 비밀(%s): %q", bad, s)
			}
		}
	}
	for _, c := range p.f.calls {
		if strings.Contains(strings.Join(c.args, " "), "btk_") || strings.Contains(strings.Join(c.args, " "), fakeDevice) {
			t.Fatalf("argv 에 비밀: %v", c.args)
		}
	}
}

func TestPairStartWritesStateAndPrintsOnlyCode(t *testing.T) {
	p := newPairFixture(t)
	if rc := tokenMain([]string{"pair-start"}, p.f.deps); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, p.f.stderr.String())
	}
	out := p.f.stdout.String()
	if !strings.Contains(out, "ABCD-2345") || !strings.Contains(out, "/console/#/pair?code=ABCD-2345") || !strings.Contains(out, "work-pc") {
		t.Fatalf("출력 = %q", out)
	}
	p.noSecrets(t)
	if len(p.started) != 1 || p.started[0] != `{"label":"work-pc"}`+"\n" {
		t.Fatalf("start 본문 = %q", p.started)
	}
	path := filepath.Join(p.dir, "pair-state")
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("pair-state = %v %v", st, err)
	}
	var ps pairState
	b, _ := os.ReadFile(path)
	if json.Unmarshal(b, &ps) != nil || ps.DeviceCode != fakeDevice || ps.UserCode != "ABCD-2345" {
		t.Fatalf("상태 = %s", b)
	}
	// --label 은 라벨 규칙에 맞게 정리된다.
	p.f.stdout.Reset()
	if rc := tokenMain([]string{"pair-start", "--label", "  집\tPC  "}, p.f.deps); rc != 0 {
		t.Fatalf("rc=%d", rc)
	}
	if p.started[1] != `{"label":"집PC"}`+"\n" {
		t.Fatalf("라벨 = %q", p.started[1])
	}
}

func TestPairWaitSavesTokenAndDeletesState(t *testing.T) {
	p := newPairFixture(t)
	p.pollFn = func(n int) (int, string) {
		switch n {
		case 1:
			return 428, `{"error":"authorization_pending","message":"x"}`
		case 2:
			return 429, `{"error":"slow_down","message":"x","interval":5}`
		}
		return 200, `{"token":"` + fakeToken + `","id":"btk_alice_AAAAAA","person":"alice"}`
	}
	if rc := tokenMain([]string{"pair-start"}, p.f.deps); rc != 0 {
		t.Fatalf("start rc=%d %s", rc, p.f.stderr.String())
	}
	p.f.stdout.Reset()
	if rc := tokenMain([]string{"pair-wait"}, p.f.deps); rc != 0 {
		t.Fatalf("wait rc=%d %s", rc, p.f.stderr.String())
	}
	cc := p.f.configureCalls()
	if len(cc) != 1 || string(cc[0].stdin) != `{"token":"`+fakeToken+`"}`+"\n" {
		t.Fatalf("저장 호출 = %+v", cc)
	}
	if len(p.f.verify) != 1 || p.f.verify[0].Token != fakeToken {
		t.Fatalf("서버 확인 = %+v", p.f.verify)
	}
	if !strings.Contains(p.f.stdout.String(), "/restart") {
		t.Fatalf("안내 = %q", p.f.stdout.String())
	}
	p.noSecrets(t)
	if _, err := os.Stat(filepath.Join(p.dir, "pair-state")); !os.IsNotExist(err) {
		t.Fatalf("pair-state 가 남았다: %v", err)
	}
	// slow_down 뒤에는 간격이 늘어난다(5s, 5s, 10s).
	if len(p.sleeps) != 3 || p.sleeps[0] != 5*time.Second || p.sleeps[2] != 10*time.Second {
		t.Fatalf("sleep = %v", p.sleeps)
	}
}

func TestPairWaitDeniedAndExpired(t *testing.T) {
	for code, want := range map[string]string{"pair_denied": "거절", "pair_expired": "만료"} {
		p := newPairFixture(t)
		p.pollFn = func(int) (int, string) { return 410, `{"error":"` + code + `","message":"m"}` }
		tokenMain([]string{"pair-start"}, p.f.deps)
		p.f.stderr.Reset()
		if rc := tokenMain([]string{"pair-wait"}, p.f.deps); rc != 1 || !strings.Contains(p.f.stderr.String(), want) {
			t.Fatalf("%s: rc=%d stderr=%q", code, rc, p.f.stderr.String())
		}
		if len(p.f.configureCalls()) != 0 {
			t.Fatalf("%s: 설정을 건드렸다", code)
		}
		if _, err := os.Stat(filepath.Join(p.dir, "pair-state")); !os.IsNotExist(err) {
			t.Fatalf("%s: pair-state 가 남았다", code)
		}
		p.noSecrets(t)
	}
}

func TestPairWaitTimeoutKeepsState(t *testing.T) {
	p := newPairFixture(t)
	p.pollFn = func(int) (int, string) { return 428, `{"error":"authorization_pending","message":"m"}` }
	tokenMain([]string{"pair-start"}, p.f.deps)
	p.f.stderr.Reset()
	if rc := tokenMain([]string{"pair-wait", "--timeout", "3m"}, p.f.deps); rc != 1 || !strings.Contains(p.f.stderr.String(), "아직 승인되지 않았다") || !strings.Contains(p.f.stderr.String(), "남은 시간") {
		t.Fatalf("rc=%d stderr=%q", rc, p.f.stderr.String())
	}
	if _, err := os.Stat(filepath.Join(p.dir, "pair-state")); err != nil {
		t.Fatalf("시간 초과로 요청을 지우면 안 된다: %v", err)
	}
	if p.polls != 18 { // 3분 - 후처리 몫 90초 = 90초 동안 5초마다, 마지막 poll 뒤에 한도를 본다
		t.Fatalf("poll %d회", p.polls)
	}
}

func TestPairWaitSaveFailureTellsToRevoke(t *testing.T) {
	p := newPairFixture(t)
	p.pollFn = func(int) (int, string) { return 200, `{"token":"` + fakeToken + `","person":"alice"}` }
	tokenMain([]string{"pair-start"}, p.f.deps)
	inner := p.f.deps.run
	p.f.deps.run = func(ctx context.Context, in []byte, name string, args ...string) ([]byte, error) {
		if args[len(args)-1] == "--values-stdin" {
			return []byte("boom " + fakeToken), os.ErrPermission
		}
		return inner(ctx, in, name, args...)
	}
	p.f.stderr.Reset()
	if rc := tokenMain([]string{"pair-wait"}, p.f.deps); rc != 1 || !strings.Contains(p.f.stderr.String(), "회수") {
		t.Fatalf("rc=%d stderr=%q", rc, p.f.stderr.String())
	}
	p.noSecrets(t)
	if _, err := os.Stat(filepath.Join(p.dir, "pair-state")); err != nil {
		t.Fatalf("저장 실패 때 pair-state 를 저장 전에 지웠다: %v", err)
	}
}

func TestPairWaitNoState(t *testing.T) {
	p := newPairFixture(t)
	if rc := tokenMain([]string{"pair-wait"}, p.f.deps); rc != 1 || !strings.Contains(p.f.stderr.String(), "pair-start") {
		t.Fatalf("rc=%d stderr=%q", rc, p.f.stderr.String())
	}
}

func TestPairStartRejectsCAMismatch(t *testing.T) {
	p := newPairFixture(t)
	inner := p.f.deps.run
	p.f.deps.run = func(ctx context.Context, in []byte, name string, args ...string) ([]byte, error) {
		if args[len(args)-1] == "--json" {
			return []byte(`{"inputs":{"server_url":"https://127.0.0.1:1","ca_sha256":"` + strings.Repeat("0", 64) + `"}}`), nil
		}
		return inner(ctx, in, name, args...)
	}
	if rc := tokenMain([]string{"pair-start"}, p.f.deps); rc != 1 || !strings.Contains(p.f.stderr.String(), "CA 지문") {
		t.Fatalf("rc=%d stderr=%q", rc, p.f.stderr.String())
	}
}

func TestPairStartShowsServerSeenIPAndSendsPersonHintOnly(t *testing.T) {
	p := newPairFixture(t)
	if err := os.WriteFile(filepath.Join(p.dir, "owner"), []byte("alice\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := tokenMain([]string{"pair-start"}, p.f.deps); rc != 0 {
		t.Fatalf("rc=%d %s", rc, p.f.stderr.String())
	}
	if !strings.Contains(p.f.stdout.String(), "서버가 본 이 PC 주소: 192.0.2.10") || !strings.Contains(p.f.stdout.String(), "alice") {
		t.Fatalf("출력 = %q", p.f.stdout.String())
	}
	if strings.Contains(p.started[0], "ZZZZ") || !strings.Contains(p.started[0], `"person":"alice"`) {
		t.Fatalf("start 본문에는 사람 id 만: %q", p.started[0])
	}
	if strings.Contains(p.f.stdout.String()+p.f.stderr.String(), "ZZZZ") {
		t.Fatal("기존 토큰이 출력에 나왔다")
	}
	b, _ := os.ReadFile(filepath.Join(p.dir, "pair-state"))
	if strings.Contains(string(b), "ZZZZ") || !strings.Contains(string(b), `"person":"alice"`) {
		t.Fatalf("pair-state = %s", b)
	}
}

func TestPairWaitRefusesOtherPersonsToken(t *testing.T) {
	p := newPairFixture(t)
	os.WriteFile(filepath.Join(p.dir, "owner"), []byte("bobby\n"), 0o600)
	p.pollFn = func(int) (int, string) { return 200, `{"token":"` + fakeToken + `","person":"alice"}` }
	tokenMain([]string{"pair-start"}, p.f.deps)
	p.f.stderr.Reset()
	if rc := tokenMain([]string{"pair-wait"}, p.f.deps); rc != 1 || !strings.Contains(p.f.stderr.String(), "저장하지 않았다") || !strings.Contains(p.f.stderr.String(), "회수") {
		t.Fatalf("rc=%d stderr=%q", rc, p.f.stderr.String())
	}
	if len(p.f.configureCalls()) != 0 || len(p.f.verify) != 0 {
		t.Fatal("다른 사람 토큰을 저장하려 했다")
	}
	p.noSecrets(t)
}

func TestPairWaitGoneAfterTransientErrorWarns(t *testing.T) {
	p := newPairFixture(t)
	p.pollFn = func(n int) (int, string) {
		if n == 1 {
			return 500, `{"error":"internal"}`
		}
		return 410, `{"error":"pair_expired","message":"m"}`
	}
	tokenMain([]string{"pair-start"}, p.f.deps)
	p.f.stderr.Reset()
	if rc := tokenMain([]string{"pair-wait"}, p.f.deps); rc != 1 || !strings.Contains(p.f.stderr.String(), "라벨") {
		t.Fatalf("rc=%d stderr=%q", rc, p.f.stderr.String())
	}
}

func TestPairStartStripsFormatChars(t *testing.T) {
	p := newPairFixture(t)
	tokenMain([]string{"pair-start", "--label", "a\u202Eb\u200Bc"}, p.f.deps)
	if p.started[0] != `{"label":"abc"}`+"\n" {
		t.Fatalf("라벨 = %q", p.started[0])
	}
}

// 마스킹돼 token 이 비어 있고 owner 파일도 없으면 힌트 없이 진행하되, 저장 뒤 정직하게 알리고 owner 를 기록한다.
func TestPairWaitWithoutHintSaysSoAndRecordsOwner(t *testing.T) {
	p := newPairFixture(t)
	p.pollFn = func(int) (int, string) { return 200, `{"token":"` + fakeToken + `","person":"alice"}` }
	tokenMain([]string{"pair-start"}, p.f.deps)
	if strings.Contains(p.started[0], "person") {
		t.Fatalf("힌트가 없는데 person 을 보냈다: %q", p.started[0])
	}
	p.f.stdout.Reset()
	if rc := tokenMain([]string{"pair-wait"}, p.f.deps); rc != 0 {
		t.Fatalf("rc=%d %s", rc, p.f.stderr.String())
	}
	out := p.f.stdout.String()
	if !strings.Contains(out, "소유자를 알 수 없어 확인하지 못했다") || !strings.Contains(out, "alice") || strings.Contains(out, "이전 토큰이 없어") {
		t.Fatalf("출력 = %q", out)
	}
	if b, _ := os.ReadFile(filepath.Join(p.dir, "owner")); strings.TrimSpace(string(b)) != "alice" {
		t.Fatalf("owner = %q", b)
	}
}

func TestTokenTerminalSaveRecordsOwner(t *testing.T) {
	p := newPairFixture(t)
	p.f.deps.stdin = strings.NewReader(fakeToken + "\n")
	if rc := tokenMain([]string{"--stdin"}, p.f.deps); rc != 0 {
		t.Fatalf("rc=%d %s", rc, p.f.stderr.String())
	}
	if b, _ := os.ReadFile(filepath.Join(p.dir, "owner")); strings.TrimSpace(string(b)) != "alice" {
		t.Fatalf("owner = %q", b)
	}
}

// 짧은 --timeout 이나 만료 직전이어도 poll 은 최소 한 번 한다(승인된 요청은 서버 말미 동안 만료 뒤에도 받을 수 있다).
func TestPairWaitAlwaysPollsBeforeDeadline(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		advance time.Duration
	}{
		{"60s", []string{"pair-wait", "--timeout", "60s"}, 0},
		{"95s", []string{"pair-wait", "--timeout", "95s"}, 0},
		{"남은 84초", []string{"pair-wait"}, 516 * time.Second},
		{"만료 뒤", []string{"pair-wait"}, 11 * time.Minute},
	} {
		p := newPairFixture(t)
		p.pollFn = func(int) (int, string) { return 200, `{"token":"` + fakeToken + `","person":"alice"}` }
		tokenMain([]string{"pair-start"}, p.f.deps)
		p.clock = p.clock.Add(tc.advance)
		if rc := tokenMain(tc.args, p.f.deps); rc != 0 || p.polls != 1 {
			t.Fatalf("%s: rc=%d polls=%d stderr=%q", tc.name, rc, p.polls, p.f.stderr.String())
		}
	}
}

func TestPairWaitTimeoutMessageWithoutRemainingTime(t *testing.T) {
	p := newPairFixture(t)
	p.pollFn = func(int) (int, string) { return 428, `{"error":"authorization_pending","message":"m"}` }
	tokenMain([]string{"pair-start"}, p.f.deps)
	p.clock = p.clock.Add(9 * time.Minute) // 요청 만료까지 1분, 대기 한도는 이미 지났다
	p.f.stderr.Reset()
	if rc := tokenMain([]string{"pair-wait", "--timeout", "1m"}, p.f.deps); rc != 1 {
		t.Fatalf("rc=%d", rc)
	}
	p.clock = p.clock.Add(2 * time.Minute)
	p.f.stderr.Reset()
	p.pollFn = func(int) (int, string) { return 428, `{"error":"authorization_pending","message":"m"}` }
	tokenMain([]string{"pair-wait", "--timeout", "1m"}, p.f.deps)
	if strings.Contains(p.f.stderr.String(), "pair-wait` 를 다시") || !strings.Contains(p.f.stderr.String(), "/baton:token") {
		t.Fatalf("남은 시간이 없으면 다시 기다리라고 하면 안 된다: %q", p.f.stderr.String())
	}
}
