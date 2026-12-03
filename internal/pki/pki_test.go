package pki

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readCert(t *testing.T, p string) *x509.Certificate {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	blk, _ := pem.Decode(b)
	c, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCAAndServerCert(t *testing.T) {
	dir := t.TempDir()
	ca, out := filepath.Join(dir, "ca"), filepath.Join(dir, "tls")
	now := time.Now()
	if err := InitCA(ca, now); err != nil {
		t.Fatal(err)
	}
	if err := InitCA(ca, now); err == nil {
		t.Fatal("CA 덮어쓰기 허용")
	}
	if err := IssueServer(ca, nil, nil, out, now, false); err == nil {
		t.Fatal("SAN 없이 발급됨")
	}
	if err := IssueServer(ca, []string{"baton.internal"}, []string{"127.0.0.1"}, out, now, false); err != nil {
		t.Fatal(err)
	}
	if err := IssueServer(ca, []string{"baton.internal"}, nil, out, now, false); err == nil {
		t.Fatal("서버 인증서 덮어쓰기 허용")
	}
	for _, f := range []string{CACert, CAKey} {
		if st, _ := os.Stat(filepath.Join(ca, f)); st.Mode().Perm() != 0o600 {
			t.Fatalf("%s 권한 %v", f, st.Mode().Perm())
		}
	}
	for _, f := range []string{ServerCert, ServerKey} {
		if st, _ := os.Stat(filepath.Join(out, f)); st.Mode().Perm() != 0o600 {
			t.Fatalf("%s 권한 %v", f, st.Mode().Perm())
		}
	}
	caC, srv := readCert(t, filepath.Join(ca, CACert)), readCert(t, filepath.Join(out, ServerCert))
	pool := x509.NewCertPool()
	pool.AddCert(caC)
	if _, err := srv.Verify(x509.VerifyOptions{Roots: pool, DNSName: "baton.internal", CurrentTime: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Verify(x509.VerifyOptions{Roots: pool, DNSName: "127.0.0.1", CurrentTime: now}); err != nil {
		t.Fatal(err)
	}
	if y := caC.NotAfter.Sub(caC.NotBefore).Hours() / 24 / 365; y < 9.9 || y > 10.1 {
		t.Fatalf("CA 유효기간 %.2f년", y)
	}
	if y := srv.NotAfter.Sub(srv.NotBefore).Hours() / 24 / 365; y < 2.9 || y > 3.1 {
		t.Fatalf("서버 유효기간 %.2f년", y)
	}
}

func TestNoPartialWrite(t *testing.T) {
	dir := t.TempDir()
	ca, out := filepath.Join(dir, "ca"), filepath.Join(dir, "tls")
	now := time.Now()
	if err := InitCA(ca, now); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	// key 만 있는 상태에서 발급하면 cert 도 쓰지 않고 실패한다.
	if err := os.WriteFile(filepath.Join(out, ServerKey), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := IssueServer(ca, []string{"x"}, nil, out, now, false); err == nil {
		t.Fatal("기존 key 가 있는데 발급됨")
	}
	if _, err := os.Stat(filepath.Join(out, ServerCert)); err == nil {
		t.Fatal("부분 쓰기: server.crt 가 생김")
	}
	if b, _ := os.ReadFile(filepath.Join(out, ServerKey)); string(b) != "old" {
		t.Fatal("기존 key 가 덮어써짐")
	}
	// CA 도 마찬가지: ca.key 만 있으면 ca.pem 을 만들지 않는다.
	ca2 := filepath.Join(dir, "ca2")
	os.MkdirAll(ca2, 0o700)
	os.WriteFile(filepath.Join(ca2, CACert), []byte("old"), 0o600)
	if err := InitCA(ca2, now); err == nil {
		t.Fatal("기존 ca.pem 이 있는데 생성됨")
	}
	if _, err := os.Stat(filepath.Join(ca2, CAKey)); err == nil {
		t.Fatal("부분 쓰기: ca.key 가 생김")
	}
}

func TestForceReissueConsistentAndRollback(t *testing.T) {
	dir := t.TempDir()
	ca, out := filepath.Join(dir, "ca"), filepath.Join(dir, "tls")
	now := time.Now()
	if err := InitCA(ca, now); err != nil {
		t.Fatal(err)
	}
	if err := IssueServer(ca, []string{"a"}, nil, out, now, false); err != nil {
		t.Fatal(err)
	}
	crt, key := filepath.Join(out, ServerCert), filepath.Join(out, ServerKey)
	if err := IssueServer(ca, []string{"b"}, nil, out, now, true); err != nil {
		t.Fatal(err)
	}
	if _, err := tls.LoadX509KeyPair(crt, key); err != nil { // 짝이 맞아야 로드된다
		t.Fatalf("force 후 짝 불일치: %v", err)
	}
	// 두 번째 설치 단계가 실패하면 먼저 설치한 키는 원래대로 복원되고 임시·백업 파일이 남지 않는다.
	oldKey, _ := os.ReadFile(key)
	os.Remove(crt)
	os.MkdirAll(filepath.Join(crt, "x"), 0o700) // 인증서 자리를 비어 있지 않은 디렉터리로 막는다
	if err := IssueServer(ca, []string{"c"}, nil, out, now, true); err == nil {
		t.Fatal("설치 실패가 보고되지 않음")
	}
	if gotKey, _ := os.ReadFile(key); string(gotKey) != string(oldKey) {
		t.Fatal("실패 후 키가 복원되지 않음")
	}
	ents, _ := os.ReadDir(out)
	for _, e := range ents {
		if strings.Contains(e.Name(), ".tmp") || strings.Contains(e.Name(), ".bak") {
			t.Fatalf("잔여 파일: %s", e.Name())
		}
	}
}

func TestFingerprintCanonical(t *testing.T) {
	dir := t.TempDir()
	if err := InitCA(dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, CACert))
	blk, _ := pem.Decode(raw)

	// CRLF·앞쪽 주석·뒤 공백으로 흩뜨려도 같은 정규 바이트와 지문이 나온다.
	messy := "# 설명\r\n" + strings.ReplaceAll(strings.TrimSpace(string(raw)), "\n", "\r\n") + "\r\n\r\n"
	c1, h1, err := Fingerprint(raw)
	if err != nil {
		t.Fatal(err)
	}
	c2, h2, err := Fingerprint([]byte(messy))
	if err != nil {
		t.Fatal(err)
	}
	if string(c1) != string(c2) || h1 != h2 {
		t.Fatal("정규화 결과가 입력 표기에 따라 달라진다")
	}
	if string(c1) != string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: blk.Bytes})) {
		t.Fatal("정규 PEM 이 pem.Encode 결과와 다르다")
	}
	sum := sha256.Sum256(c1)
	if h1 != hex.EncodeToString(sum[:]) || len(h1) != 64 {
		t.Fatalf("지문 형식·값 불일치: %s", h1)
	}
}

func TestFingerprintRejects(t *testing.T) {
	dir := t.TempDir()
	if err := InitCA(dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	cert, _ := os.ReadFile(filepath.Join(dir, CACert))
	key, _ := os.ReadFile(filepath.Join(dir, CAKey))
	bad := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not der")})
	cases := map[string][]byte{
		"빈 입력":      nil,
		"PEM 아님":    []byte("hello"),
		"개인 키만":     key,
		"인증서+개인 키":  append(append([]byte{}, cert...), key...),
		"DER 깨짐":    bad,
		"뒤에 잔여 바이트": append(append([]byte{}, cert...), []byte("trailing garbage")...),
	}
	for name, in := range cases {
		if _, _, err := Fingerprint(in); err == nil {
			t.Errorf("%s: 오류여야 한다", name)
		}
	}
}
