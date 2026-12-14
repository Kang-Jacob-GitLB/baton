package client

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConfigPriority(t *testing.T) {
	t.Setenv("BATON_SERVER", "")
	t.Setenv("CLAUDE_PLUGIN_OPTION_SERVER_URL", "https://opt")
	t.Setenv("BATON_TOKEN", "btk_env")
	t.Setenv("CLAUDE_PLUGIN_OPTION_TOKEN", "btk_opt")
	t.Setenv("BATON_CA", "")
	t.Setenv("CLAUDE_PLUGIN_ROOT", "/root")
	t.Setenv("BATON_DATA", "")
	t.Setenv("CLAUDE_PLUGIN_DATA", "/data")
	c := LoadConfig()
	if c.ServerURL != "https://opt" || c.Token != "btk_env" || c.CAPath != filepath.Join("/data", "ca.pem") || c.DataDir != "/data" {
		t.Fatalf("%+v", c)
	}
}

func TestOnlyCATrusted(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer btk_t" {
			w.WriteHeader(401)
			w.Write([]byte(`{"error":"unauthorized","message":"토큰 거부"}`))
			return
		}
		w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()
	dir := t.TempDir()
	good := filepath.Join(dir, "good.pem")
	os.WriteFile(good, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600)

	cl, err := New(Config{ServerURL: ts.URL, Token: "btk_t", CAPath: good})
	if err != nil {
		t.Fatal(err)
	}
	var out struct{ OK bool }
	if err := cl.Do(context.Background(), "GET", "/x", "", nil, &out); err != nil || !out.OK {
		t.Fatal(err)
	}
	cl, _ = New(Config{ServerURL: ts.URL, Token: "bad", CAPath: good})
	err = cl.Do(context.Background(), "GET", "/x", "", nil, nil)
	if ae, ok := err.(*APIError); !ok || ae.Status != 401 || ae.Code != "unauthorized" {
		t.Fatalf("%v", err)
	}
	// 서버와 무관한 다른 인증서만 신뢰하면 서버 인증서를 거부한다.
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "other"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	bad := filepath.Join(dir, "bad.pem")
	os.WriteFile(bad, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	cl, _ = New(Config{ServerURL: ts.URL, Token: "btk_t", CAPath: bad})
	err = cl.Do(context.Background(), "GET", "/x", "", nil, nil)
	var ce *CertError
	if err == nil || !errors.As(err, &ce) || !strings.Contains(err.Error(), "ca_mismatch") {
		t.Fatalf("신뢰하지 않는 CA 는 CertError(ca_mismatch)여야 한다: %v", err)
	}
	// 토큰 앞뒤 공백·개행은 지운다(붙여넣기로 딸려온 것).
	cl, _ = New(Config{ServerURL: ts.URL, Token: " btk_t\r\n", CAPath: good})
	if err := cl.Do(context.Background(), "GET", "/x", "", nil, nil); err != nil {
		t.Fatalf("공백이 붙은 토큰: %v", err)
	}
	t.Setenv("BATON_TOKEN", "\tbtk_env \n")
	if c := LoadConfig(); c.Token != "btk_env" {
		t.Fatalf("LoadConfig 토큰 = %q", c.Token)
	}
}

func TestServerDownCooldown(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	if ServerDown(dir, now) {
		t.Fatal("기록이 없는데 쿨다운")
	}
	NoteServerFailure(dir, now)
	if ServerDown(dir, now) {
		t.Fatal("한 번의 실패로 쿨다운에 들어갔다")
	}
	NoteServerFailure(dir, now)
	if !ServerDown(dir, now.Add(10*time.Second)) || ServerDown(dir, now.Add(31*time.Second)) {
		t.Fatal("두 번째 실패 뒤 30초 쿨다운이어야 한다")
	}
	NoteServerFailure(dir, now) // 3번째: 60초
	if !ServerDown(dir, now.Add(45*time.Second)) || ServerDown(dir, now.Add(61*time.Second)) {
		t.Fatal("세 번째 실패 뒤 60초 쿨다운이어야 한다")
	}
	for i := 0; i < 20; i++ {
		NoteServerFailure(dir, now)
	}
	if downFor(25) != downMax {
		t.Fatalf("상한 = %v", downFor(25))
	}
	NoteServerOK(dir)
	if ServerDown(dir, now) {
		t.Fatal("성공 뒤에도 쿨다운")
	}
	if !IsUnreachable(&net.OpError{Op: "dial", Err: errors.New("refused")}) || IsUnreachable(&APIError{Status: 500}) || IsUnreachable(&CertError{Err: errors.New("x")}) {
		t.Fatal("IsUnreachable 분류")
	}
}

func TestRejectNonHTTPS(t *testing.T) {
	for _, u := range []string{"http://127.0.0.1:7443", "127.0.0.1:7443", ""} {
		if _, err := New(Config{ServerURL: u, Token: "t", CAPath: "x"}); err == nil {
			t.Errorf("%q 허용됨", u)
		}
	}
}

func TestStrictObject(t *testing.T) {
	bad := []string{`{"a":1,"a":2}`, `{"session_ref":"x","Session_Ref":"y"}`, `[1]`, `{"a":1} {"b":2}`, `{`}
	for _, b := range bad {
		if _, err := StrictObject([]byte(b)); err == nil {
			t.Errorf("%s 허용됨", b)
		}
	}
	m, err := StrictObject([]byte(`{"session_ref":"x","n":{"A":1,"a":2}}`))
	if err != nil || string(m["session_ref"]) != `"x"` {
		t.Fatal(err, m)
	}
	if m, err := StrictObject(nil); err != nil || len(m) != 0 {
		t.Fatal("빈 입력")
	}
}

func TestDoDoesNotEscapeHTML(t *testing.T) {
	var got string
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		w.Write([]byte(`{}`))
	}))
	defer ts.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600)
	cl, err := New(Config{ServerURL: ts.URL, Token: "t", CAPath: ca})
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.Do(context.Background(), "POST", "/x", "", map[string]string{"text": "a&b<c>d"}, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `a&b<c>d`) {
		t.Fatalf("HTML 이스케이프됨: %s", got)
	}
}

func TestServerPriority(t *testing.T) {
	t.Setenv("BATON_SERVER", "")
	t.Setenv("CLAUDE_PLUGIN_OPTION_SERVER_URL", "")
	if got := LoadConfig().ServerURL; got != DefaultServer {
		t.Fatalf("옵션 env 없음: %q", got)
	}
	t.Setenv("CLAUDE_PLUGIN_OPTION_SERVER_URL", "https://opt")
	if got := LoadConfig().ServerURL; got != "https://opt" {
		t.Fatalf("옵션: %q", got)
	}
	t.Setenv("BATON_SERVER", "https://env")
	if got := LoadConfig().ServerURL; got != "https://env" {
		t.Fatalf("BATON_SERVER 우선: %q", got)
	}
}

func TestCASHA256ConfigAndPath(t *testing.T) {
	t.Setenv("BATON_CA", "")
	t.Setenv("BATON_DATA", "")
	t.Setenv("CLAUDE_PLUGIN_DATA", "/data")
	t.Setenv("CLAUDE_PLUGIN_ROOT", "/root")
	t.Setenv("BATON_CA_SHA256", "")
	t.Setenv("CLAUDE_PLUGIN_OPTION_CA_SHA256", "ABCD")
	c := LoadConfig()
	if c.CASHA256 != "abcd" || c.CAPath != filepath.Join("/data", "ca.pem") || c.RootDir != "/root" {
		t.Fatalf("%+v", c)
	}
	t.Setenv("BATON_CA_SHA256", "ef01")
	if got := LoadConfig().CASHA256; got != "ef01" {
		t.Fatalf("BATON_CA_SHA256 우선: %q", got)
	}
}

func TestTLSConfigFingerprint(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
	defer ts.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	b := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw})
	os.WriteFile(ca, b, 0o600)
	sum := sha256.Sum256(b)
	want := hex.EncodeToString(sum[:])

	tc, err := TLSConfig(ca, strings.ToUpper(want))
	if err != nil || tc.MinVersion != tls.VersionTLS13 {
		t.Fatal(err, tc)
	}
	if _, err := TLSConfig(ca, ""); err != nil {
		t.Fatal("지문이 없으면 대조하지 않는다:", err)
	}
	if _, err := TLSConfig(ca, strings.Repeat("0", 64)); !errors.Is(err, ErrCAMismatch) || !strings.Contains(err.Error(), "CA 지문 불일치") {
		t.Fatalf("불일치: %v", err)
	}
	if _, err := New(Config{ServerURL: ts.URL, Token: "t", CAPath: ca, CASHA256: strings.Repeat("0", 64)}); !errors.Is(err, ErrCAMismatch) {
		t.Fatalf("New 가 지문을 대조하지 않는다: %v", err)
	}
}

// 정규화는 ASCII 공백(" \t\r\n\v\f")만 자르고 ASCII 대문자만 소문자로 바꾼다. 유니코드 공백·문자는 그대로 둬 형식 검사에서 걸린다.
func TestNormalizeSHAASCIIOnly(t *testing.T) {
	cases := map[string]string{
		" \t\r\n\v\fAbC\f\v\n\r\t ": "abc",
		"\u00a0abc":                 "\u00a0abc", // NBSP 는 자르지 않는다
		"abc\u3000":                 "abc\u3000", // 전각 공백도
		"\u212a":                    "\u212a",    // 켈빈 기호는 소문자로 바꾸지 않는다
		"":                          "",
	}
	for in, want := range cases {
		if got := NormalizeSHA(in); got != want {
			t.Errorf("NormalizeSHA(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestCASHA256Normalized(t *testing.T) {
	t.Setenv("BATON_CA_SHA256", "  ABCDEF01\n")
	if got := LoadConfig().CASHA256; got != "abcdef01" {
		t.Fatalf("ASCII 공백 제거·소문자 정규화가 안 됐다: %q", got)
	}
	t.Setenv("BATON_CA_SHA256", "")
	t.Setenv("CLAUDE_PLUGIN_OPTION_CA_SHA256", " \tAB ")
	if got := LoadConfig().CASHA256; got != "ab" {
		t.Fatalf("옵션 값 정규화: %q", got)
	}
	t.Setenv("CLAUDE_PLUGIN_OPTION_CA_SHA256", "   ")
	if got := LoadConfig().CASHA256; got != "" {
		t.Fatalf("공백뿐이면 비어야 한다: %q", got)
	}
}

func TestRegisterSharedBody(t *testing.T) {
	var got map[string]any
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions/register" || r.Header.Get("X-Baton-Session") != "" {
			t.Errorf("경로·헤더: %s %q", r.URL.Path, r.Header.Get("X-Baton-Session"))
		}
		got = nil
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"name":"alice.mbp.api#1","session_key":"k1"}`))
	}))
	defer ts.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600)
	cl, err := New(Config{ServerURL: ts.URL, Token: "btk_x_tok", CAPath: ca, DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	res, err := Register(context.Background(), cl, "sess-1", dir, "join", "")
	if err != nil || res.Name != "alice.mbp.api#1" || res.SessionKey != "k1" {
		t.Fatalf("%+v %v", res, err)
	}
	for _, k := range []string{"claude_session_id", "host", "project_key", "project_name", "source", "features"} {
		if _, ok := got[k]; !ok {
			t.Errorf("본문에 %s 가 없다: %v", k, got)
		}
	}
	if got["claude_session_id"] != "sess-1" || got["source"] != "join" {
		t.Errorf("본문: %v", got)
	}
	if _, ok := got["prev_session_key"]; ok {
		t.Error("prev 가 비었는데 본문에 실렸다")
	}
	if _, err := Register(context.Background(), cl, "sess-1", dir, "resume", "kprev"); err != nil || got["prev_session_key"] != "kprev" || got["source"] != "resume" {
		t.Fatalf("prev: %v %v", got, err)
	}
}

func TestTakeCarryFallbackSingleConsumer(t *testing.T) {
	for i := 0; i < 30; i++ {
		dir := t.TempDir()
		if err := SaveCarry(dir, 0, Carry{OldSID: "alice-old", TranscriptDir: "/p"}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var got atomic.Int32
		start := make(chan struct{})
		for j := 0; j < 8; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if _, ok := TakeCarry(dir, 0, "/p", time.Now()); ok {
					got.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if got.Load() != 1 {
			t.Fatalf("소비자 %d 명이 성공했다", got.Load())
		}
	}
}

// 선점 중인 .claim 파일(다른 소비자가 이름을 바꿔 둔 것)은 후보가 아니다. 그것까지 집으면 같은 인계를 두 번 가져간다.
func TestTakeCarryIgnoresClaimFile(t *testing.T) {
	dir := t.TempDir()
	if err := SaveCarry(dir, 0, Carry{OldSID: "alice-old", TranscriptDir: "/p"}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "carry", "nopid-alice-old.json")
	if err := os.Rename(p, p+".claim"); err != nil {
		t.Fatal(err)
	}
	if _, ok := TakeCarry(dir, 0, "/p", time.Now()); ok {
		t.Fatal("다른 소비자가 선점한 .claim 파일을 가져갔다")
	}
}

func TestGCStale(t *testing.T) {
	dir := t.TempDir()
	age := func(p string, d time.Duration) {
		t.Helper()
		old := time.Now().Add(-d)
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	SaveSeen(dir, "old", Seen{})
	SaveSeen(dir, "new", Seen{})
	age(filepath.Join(dir, "seen", "old.json"), 31*24*time.Hour)
	SaveSeen(dir, "mid", Seen{})
	age(filepath.Join(dir, "seen", "mid.json"), 20*24*time.Hour)
	WriteFile0600(filepath.Join(dir, "idle", "grace-old"), []byte("x"))
	WriteFile0600(filepath.Join(dir, "idle", "grace-new"), []byte("x"))
	age(filepath.Join(dir, "idle", "grace-old"), 8*24*time.Hour)
	SaveCarry(dir, 11, Carry{OldSID: "alice-old"})
	SaveCarry(dir, 12, Carry{OldSID: "alice-new"})
	age(filepath.Join(dir, "carry", "11.json"), 2*time.Hour)
	SetJoined(dir, "frank-old")
	SetJoined(dir, "frank-new")
	age(filepath.Join(dir, "joined", "frank-old"), 91*24*time.Hour)
	GCStale(dir, time.Now())
	for p, want := range map[string]bool{
		"seen/old.json": false, "seen/new.json": true, "seen/mid.json": true,
		"idle/grace-old": false, "idle/grace-new": true,
		"carry/11.json": false, "carry/12.json": true,
		"joined/frank-old": false, "joined/frank-new": true,
	} {
		if _, err := os.Stat(filepath.Join(dir, p)); (err == nil) != want {
			t.Errorf("%s 존재=%v 기대=%v", p, err == nil, want)
		}
	}
}

func TestAnyJoined(t *testing.T) {
	dir := t.TempDir()
	if AnyJoined(dir) {
		t.Fatal("빈 디렉터리")
	}
	SetJoined(dir, "grace-1")
	if !AnyJoined(dir) {
		t.Fatal("join 기록이 있다")
	}
	RemoveSession(dir, "grace-1")
	if AnyJoined(dir) {
		t.Fatal("지운 뒤")
	}
}

func TestCurrentRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if _, ok := LoadCurrent(dir, 4242); ok {
		t.Fatal("기록이 없는데 읽혔다")
	}
	if err := SaveCurrent(dir, 4242, "alice-1"); err != nil {
		t.Fatal(err)
	}
	if got, ok := LoadCurrent(dir, 4242); !ok || got != "alice-1" {
		t.Fatalf("%q %v", got, ok)
	}
	if err := SaveCurrent(dir, 0, "alice-1"); err == nil {
		t.Fatal("pid 0 은 거부해야 한다")
	}
	if err := SaveCurrent(dir, 4242, "../x"); err == nil {
		t.Fatal("잘못된 sid 는 거부해야 한다")
	}
}

func TestTakeStaleCarries(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	SaveCarry(dir, 11, Carry{OldSID: "alice-stale", Key: "k1", At: now.Add(-90 * time.Second)})
	SaveCarry(dir, 12, Carry{OldSID: "alice-fresh", Key: "k2", At: now.Add(-10 * time.Second)})
	got := TakeStaleCarries(dir, now, 3)
	if len(got) != 1 || got[0].OldSID != "alice-stale" || got[0].Key != "k1" {
		t.Fatalf("%+v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "carry", "11.json")); err == nil {
		t.Fatal("정리한 인계 기록이 남았다")
	}
	if _, err := os.Stat(filepath.Join(dir, "carry", "12.json")); err != nil {
		t.Fatal("신선한 인계 기록을 지웠다")
	}
	if again := TakeStaleCarries(dir, now, 3); len(again) != 0 {
		t.Fatalf("두 번 돌려줬다: %+v", again)
	}
}

func TestTouchSeen(t *testing.T) {
	dir := t.TempDir()
	SaveSeen(dir, "frank-1", Seen{})
	p := filepath.Join(dir, "seen", "frank-1.json")
	old := time.Now().Add(-20 * 24 * time.Hour)
	os.Chtimes(p, old, old)
	TouchSeen(dir, "frank-1", time.Now())
	if fi, _ := os.Stat(p); time.Since(fi.ModTime()) > time.Minute {
		t.Fatal("mtime 이 갱신되지 않았다")
	}
	TouchSeen(dir, "no-such", time.Now()) // 없는 기록은 만들지 않는다.
	if _, err := os.Stat(filepath.Join(dir, "seen", "no-such.json")); err == nil {
		t.Fatal("없던 seen 이 생겼다")
	}
}

// 등록에 성공하면 토큰 소유자(사람 id, 비밀 아님)를 DATA/owner 에 남긴다. claude plugin configure --json 은 token 을 마스킹하므로
// PC 연결(pair)의 사람 힌트는 이 파일에서 읽는다. 토큰 자체는 파일에 없다.
func TestRegisterRecordsOwner(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"name":"n","session_key":"k1"}`))
	}))
	defer ts.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600)
	tok := "btk_alice_" + strings.Repeat("A", 43)
	cl, err := New(Config{ServerURL: ts.URL, Token: tok, CAPath: ca, DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if got := LoadOwner(dir); got != "" {
		t.Fatalf("등록 전 owner = %q", got)
	}
	if _, err := Register(context.Background(), cl, "s1", dir, "join", ""); err != nil {
		t.Fatal(err)
	}
	if got := LoadOwner(dir); got != "alice" {
		t.Fatalf("owner = %q", got)
	}
	st, err := os.Stat(filepath.Join(dir, "owner"))
	b, _ := os.ReadFile(filepath.Join(dir, "owner"))
	if err != nil || st.Mode().Perm() != 0o600 || strings.Contains(string(b), "AAAA") {
		t.Fatalf("owner 파일 = %v %q %v", st, b, err)
	}
}
