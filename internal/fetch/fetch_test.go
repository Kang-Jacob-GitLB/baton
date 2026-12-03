package fetch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"fmt"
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

func shaOf(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func newServer(t *testing.T, h http.HandlerFunc) (*httptest.Server, string) {
	t.Helper()
	ts := httptest.NewTLSServer(h)
	t.Cleanup(ts.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return ts, ca
}

func fetcher(t *testing.T, ts *httptest.Server, ca string) Fetcher {
	t.Helper()
	tc, err := client.TLSConfig(ca, "")
	if err != nil {
		t.Fatal(err)
	}
	return Fetcher{Server: ts.URL, TLS: tc, DataDir: t.TempDir()}
}

func TestInstallVerifiesAndRenames(t *testing.T) {
	body := []byte("binary-bytes")
	sha := shaOf(body)
	ts, ca := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/dist/sha256/"+sha {
			w.WriteHeader(404)
			return
		}
		w.Write(body)
	})
	f := fetcher(t, ts, ca)
	p, err := f.Install(context.Background(), sha, "linux")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	if string(got) != string(body) || p != BinPath(f.DataDir, sha, "linux") {
		t.Fatal(p, string(got))
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o755 {
		t.Fatal(fi.Mode())
	}
}

func TestInstallSHAMismatchLeavesNothing(t *testing.T) {
	ts, ca := newServer(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("tampered")) })
	f := fetcher(t, ts, ca)
	sha := shaOf([]byte("expected"))
	if _, err := f.Install(context.Background(), sha, "linux"); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.DataDir, "bin", "v", sha)); err == nil {
		t.Fatal("검증 실패인데 디렉터리가 남았다")
	}
	ents, _ := os.ReadDir(filepath.Join(f.DataDir, "bin"))
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Fatal("임시 파일 잔여:", e.Name())
		}
	}
}

func TestInstallErrorCode(t *testing.T) {
	ts, ca := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		w.Write([]byte(`{"error":"dist_disabled","message":"x"}`))
	})
	f := fetcher(t, ts, ca)
	_, err := f.Install(context.Background(), shaOf([]byte("a")), "linux")
	if err == nil || !strings.Contains(err.Error(), "404 dist_disabled") {
		t.Fatal(err)
	}
}

func TestConcurrentInstallDownloadsOnce(t *testing.T) {
	body := []byte("once")
	sha := shaOf(body)
	var hits atomic.Int32
	ts, ca := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(200 * time.Millisecond)
		w.Write(body)
	})
	f := fetcher(t, ts, ca)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := f.Install(context.Background(), sha, "linux"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if hits.Load() != 1 {
		t.Fatalf("요청 %d회", hits.Load())
	}
	if _, err := os.Stat(LockDir(f.DataDir)); err == nil {
		t.Fatal("잠금이 남았다")
	}
}

func TestStaleLockReclaimed(t *testing.T) {
	dir := t.TempDir()
	lock := LockDir(dir)
	os.MkdirAll(lock, 0o700)
	// 존재하지 않을 pid(매우 큰 값).
	os.WriteFile(filepath.Join(lock, "pid"), []byte("2147483646\n"), 0o600)
	rel, err := Lock(context.Background(), dir, time.Second)
	if err != nil {
		t.Fatal("죽은 pid 의 잠금을 회수하지 못함:", err)
	}
	rel()

	// 오래된 잠금(pid 는 살아 있는 자신, epoch 가 180초 넘음).
	os.MkdirAll(lock, 0o700)
	oldEpoch := time.Now().Add(-StaleAfter - time.Second).Unix()
	os.WriteFile(filepath.Join(lock, "pid"), []byte(fmt.Sprintf("%d %d\n", os.Getpid(), oldEpoch)), 0o600)
	rel, err = Lock(context.Background(), dir, time.Second)
	if err != nil {
		t.Fatal("오래된 잠금을 회수하지 못함:", err)
	}
	rel()

	// 살아 있는 최신 잠금은 못 얻는다.
	rel, err = Lock(context.Background(), dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	if _, err := Lock(context.Background(), dir, 150*time.Millisecond); err == nil {
		t.Fatal("살아 있는 잠금을 가로챘다")
	}
}

func TestFetchCA(t *testing.T) {
	canon := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("ca-der")})
	var calls atomic.Int32
	ts, ca := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/dist/ca.pem" {
			w.WriteHeader(404)
			return
		}
		w.Write(canon)
	})
	f := fetcher(t, ts, ca) // 서버 인증서를 신뢰하지 않아도(InsecureSkipVerify) 받아야 하므로 TLS 는 쓰지 않는다.
	f.TLS = nil
	if err := f.FetchCA(context.Background(), strings.Repeat("0", 64)); err == nil || !strings.Contains(err.Error(), "CA 지문 불일치") {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.DataDir, "ca.pem")); err == nil {
		t.Fatal("불일치인데 ca.pem 이 생겼다")
	}
	if err := f.FetchCA(context.Background(), strings.ToUpper(shaOf(canon))); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(f.DataDir, "ca.pem"))
	if string(got) != string(canon) {
		t.Fatal("ca.pem 내용")
	}
}

func TestParseManifest(t *testing.T) {
	h := strings.Repeat("a", 64)
	ok := h + "  baton-linux-amd64\r\n\n" + strings.Repeat("b", 64) + " *baton-windows-amd64.exe\n"
	m, err := ParseManifest(strings.NewReader(ok))
	if err != nil || m["baton-linux-amd64"] != h || m["baton-windows-amd64.exe"] != strings.Repeat("b", 64) {
		t.Fatal(err, m)
	}
	for _, bad := range []string{
		h + "  baton-linux-amd64\n" + h + "  baton-linux-amd64\n",
		h + "  evil\n",
		strings.ToUpper(h) + "  baton-linux-amd64\n",
		h[:63] + "  baton-linux-amd64\n",
		h + " baton-linux-amd64\n",
		h + "  baton-linux-amd64\n   \n",  // 공백만 있는 줄
		h + "  baton-linux-amd64\n\t\n",   // 탭만 있는 줄
		h + "  baton-linux-amd64\r\r\n",   // CR 두 개
		h + "  baton-linux-amd64\x00\n",   // NUL
		h + "  baton-linux-amd64\n\x00\n", // NUL 줄
		h[:10] + "\x00" + h[10:] + "  baton-linux-amd64\n",
		h + "  baton-linux-amd64\r\r", // 개행 없는 끝의 CR 두 개
	} {
		if _, err := ParseManifest(strings.NewReader(bad)); err == nil {
			t.Errorf("허용됨: %q", bad)
		}
	}
	if ManifestName("windows", "amd64") != "baton-windows-amd64.exe" || ManifestName("darwin", "arm64") != "baton-darwin-arm64" {
		t.Fatal("ManifestName")
	}
}
