package main

import (
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"baton/internal/client"
)

// fakeToken 은 형식(btk_<이름>_<43자>)에 맞는 시험용 토큰이다.
var fakeToken = "btk_alice_" + strings.Repeat("A", 43)

type call struct {
	stdin []byte
	args  []string
}

type fixture struct {
	deps   tokenDeps
	calls  []call
	stdout bytes.Buffer
	stderr bytes.Buffer
	verify []client.Config
}

// newFixture 는 claude 가 있고 configure --json 이 server_url·ca_sha256 을 돌려주는 기본 대역이다.
// 출력의 inputs.token 에는 일부러 값을 넣어 읽지도 출력하지도 않는지 본다.
func newFixture(stdin string, tty bool) *fixture {
	f := &fixture{}
	f.deps = tokenDeps{
		stdin:      strings.NewReader(stdin),
		stdout:     &f.stdout,
		stderr:     &f.stderr,
		isTTY:      func() bool { return tty },
		readSecret: func() (string, error) { return strings.TrimSpace(stdin), nil },
		findClaude: func() (string, error) { return "/fake/claude", nil },
		getenv:     func(string) string { return "" },
		run: func(_ context.Context, in []byte, name string, args ...string) ([]byte, error) {
			f.calls = append(f.calls, call{stdin: in, args: append([]string{name}, args...)})
			if args[len(args)-1] == "--json" {
				return []byte(`{"inputs":{"server_url":"https://baton.example:7443","token":"OLD-SECRET-TOKEN","ca_sha256":" ` + strings.Repeat("AB", 32) + ` ","wake_mode":""}}`), nil
			}
			return []byte("saved"), nil
		},
		verify: func(_ context.Context, cfg client.Config) error {
			f.verify = append(f.verify, cfg)
			return nil
		},
	}
	return f
}

func (f *fixture) configureCalls() []call {
	var out []call
	for _, c := range f.calls {
		if c.args[len(c.args)-1] == "--values-stdin" {
			out = append(out, c)
		}
	}
	return out
}

func TestTokenSavesViaStdinOnly(t *testing.T) {
	f := newFixture(fakeToken+"\n", true)
	if rc := tokenMain(nil, f.deps); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, f.stderr.String())
	}
	cc := f.configureCalls()
	if len(cc) != 1 {
		t.Fatalf("configure 호출 %d회", len(cc))
	}
	if want := `{"token":"` + fakeToken + `"}` + "\n"; string(cc[0].stdin) != want {
		t.Fatalf("stdin=%q", cc[0].stdin)
	}
	// 토큰은 argv·출력 어디에도 없어야 한다. 기존 설정의 토큰도 출력하지 않는다.
	for _, c := range f.calls {
		if strings.Contains(strings.Join(c.args, " "), fakeToken) {
			t.Fatalf("argv 에 토큰: %v", c.args)
		}
	}
	for _, s := range []string{f.stdout.String(), f.stderr.String()} {
		if strings.Contains(s, fakeToken) || strings.Contains(s, "OLD-SECRET-TOKEN") {
			t.Fatalf("출력에 토큰: %q", s)
		}
	}
	if !strings.Contains(f.stdout.String(), "/baton:join") {
		t.Fatalf("안내 없음: %q", f.stdout.String())
	}
	// 서버 확인은 플러그인 설정값(정규화한 ca_sha256)과 새 토큰으로 한다.
	v := f.verify[0]
	if v.ServerURL != "https://baton.example:7443" || v.CASHA256 != strings.Repeat("ab", 32) || v.Token != fakeToken {
		t.Fatalf("verify cfg=%+v", v)
	}
}

func TestTokenRejectedDoesNotSave(t *testing.T) {
	f := newFixture(fakeToken+"\n", true)
	f.deps.verify = func(context.Context, client.Config) error {
		return &client.APIError{Status: http.StatusUnauthorized, Code: "unauthorized"}
	}
	if rc := tokenMain(nil, f.deps); rc == 0 {
		t.Fatal("거부된 토큰이 성공 처리됐다")
	}
	if len(f.configureCalls()) != 0 {
		t.Fatal("거부된 토큰으로 configure 를 불렀다")
	}
	if !strings.Contains(f.stderr.String(), "거부") || strings.Contains(f.stderr.String(), fakeToken) {
		t.Fatalf("stderr=%q", f.stderr.String())
	}
}

func TestTokenBadFormatNoNetworkNoSave(t *testing.T) {
	f := newFixture("not-a-token\n", true)
	if rc := tokenMain(nil, f.deps); rc == 0 {
		t.Fatal("형식 오류가 성공 처리됐다")
	}
	if len(f.verify) != 0 || len(f.configureCalls()) != 0 {
		t.Fatal("형식 오류인데 서버 확인·저장을 했다")
	}
	if strings.Contains(f.stderr.String(), "not-a-token") {
		t.Fatalf("입력값이 메시지에 에코됨: %q", f.stderr.String())
	}
}

func TestTokenNonTTYNeedsStdinFlag(t *testing.T) {
	f := newFixture(fakeToken+"\n", false)
	if rc := tokenMain(nil, f.deps); rc == 0 || len(f.configureCalls()) != 0 {
		t.Fatalf("비TTY·--stdin 없음인데 진행: rc=%d", rc)
	}
	f = newFixture(fakeToken+"\r\n", false)
	if rc := tokenMain([]string{"--stdin"}, f.deps); rc != 0 || len(f.configureCalls()) != 1 {
		t.Fatalf("--stdin rc=%d stderr=%s", rc, f.stderr.String())
	}
	// 개행 없는 마지막 줄도 받는다.
	f = newFixture(fakeToken, false)
	if rc := tokenMain([]string{"--stdin"}, f.deps); rc != 0 {
		t.Fatalf("개행 없는 입력 rc=%d", rc)
	}
}

func TestTokenNoClaude(t *testing.T) {
	f := newFixture(fakeToken+"\n", true)
	f.deps.findClaude = func() (string, error) { return "", errors.New("x") }
	if rc := tokenMain(nil, f.deps); rc == 0 || !strings.Contains(f.stderr.String(), "claude CLI") {
		t.Fatalf("rc=%d stderr=%q", rc, f.stderr.String())
	}
}

func TestTokenConfigureFailureRedactsToken(t *testing.T) {
	f := newFixture(fakeToken+"\n", true)
	base := f.deps.run
	f.deps.run = func(ctx context.Context, in []byte, name string, args ...string) ([]byte, error) {
		if args[len(args)-1] == "--values-stdin" {
			return []byte("bad value " + fakeToken), errors.New("exit status 1")
		}
		return base(ctx, in, name, args...)
	}
	if rc := tokenMain(nil, f.deps); rc == 0 {
		t.Fatal("저장 실패가 성공 처리됐다")
	}
	if strings.Contains(f.stderr.String(), fakeToken) || strings.Contains(f.stdout.String(), "바꿨다") {
		t.Fatalf("stderr=%q stdout=%q", f.stderr.String(), f.stdout.String())
	}
}

func TestTokenEnvOverridesAndDataDir(t *testing.T) {
	f := newFixture(fakeToken+"\n", true)
	f.deps.getenv = func(k string) string {
		return map[string]string{"BATON_SERVER": "https://other.example:1", "BATON_DATA": "/d"}[k]
	}
	if rc := tokenMain(nil, f.deps); rc != 0 {
		t.Fatalf("rc=%d", rc)
	}
	v := f.verify[0]
	if v.ServerURL != "https://other.example:1" || v.CAPath != filepath.Join("/d", "ca.pem") {
		t.Fatalf("cfg=%+v", v)
	}
}

// 실제 verifyToken: 고정한 CA 로 TLS 서버에 붙어 401 이 APIError 로 나오는지 본다.
func TestVerifyTokenAgainstServer(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+fakeToken {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{}`))
	}))
	srv.StartTLS()
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(ca, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := client.Config{ServerURL: srv.URL, CAPath: ca, Token: fakeToken}
	if err := verifyToken(context.Background(), cfg); err != nil {
		t.Fatalf("유효 토큰: %v", err)
	}
	cfg.Token = "btk_alice_" + strings.Repeat("B", 43)
	var ae *client.APIError
	if err := verifyToken(context.Background(), cfg); !errors.As(err, &ae) || ae.Status != http.StatusUnauthorized {
		t.Fatalf("무효 토큰: %v", err)
	}
	cfg.CASHA256 = strings.Repeat("0", 64)
	if err := verifyToken(context.Background(), cfg); !errors.Is(err, client.ErrCAMismatch) {
		t.Fatalf("CA 불일치: %v", err)
	}
}

func TestTokenFormat(t *testing.T) {
	for tok, ok := range map[string]bool{
		fakeToken:                                    true,
		fakeToken + "x":                              false,
		"btk_alice_" + strings.Repeat("A", 42):       false,
		"xbtk_alice_" + strings.Repeat("A", 43):      false,
		"btk_Alice_" + strings.Repeat("A", 43):       false,
		"btk_alice_" + strings.Repeat("A", 42) + "!": false,
	} {
		if tokenFormat.MatchString(tok) != ok {
			t.Errorf("%q: want %v", tok, ok)
		}
	}
}

// redact 는 입력한 토큰이 아니어도 btk_ 형식이면 모두 가린다(설정 조회 출력 등).
func TestRedactAnyTokenPattern(t *testing.T) {
	other := "btk_bob_" + strings.Repeat("A", 43)
	got := redact("실패: "+other+" 그리고 "+other+"x", "")
	if strings.Contains(got, "btk_bob_") {
		t.Fatalf("토큰이 남았다: %q", got)
	}
	if got := redact("토큰 없음", "tok"); got != "토큰 없음" {
		t.Fatalf("%q", got)
	}
}
