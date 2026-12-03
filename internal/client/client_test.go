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
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
	if err := cl.Do(context.Background(), "GET", "/x", "", nil, nil); err == nil {
		t.Fatal("신뢰하지 않는 CA 인데 성공")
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
