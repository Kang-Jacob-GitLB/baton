package fetch

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// 대상 파일이 이미 있어도 SHA 가 다르면 다시 받아 교체하고, 맞으면 받지 않는다.
func TestInstallReplacesCorruptExisting(t *testing.T) {
	body := []byte("good-binary")
	sha := shaOf(body)
	var hits atomic.Int32
	ts, ca := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write(body)
	})
	f := fetcher(t, ts, ca)
	dst := BinPath(f.DataDir, sha, "linux")
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("tampered"), 0o755); err != nil {
		t.Fatal(err)
	}
	p, err := f.Install(context.Background(), sha, "linux")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); string(got) != string(body) || hits.Load() != 1 {
		t.Fatal(string(got), hits.Load())
	}
	if _, err := f.Install(context.Background(), sha, "linux"); err != nil || hits.Load() != 1 {
		t.Fatal("SHA 가 맞는 기존 파일인데 다시 받았다", err, hits.Load())
	}
}

// 다시 받기에 실패하면 불일치 기존 파일을 성공으로 돌려주지 않는다.
func TestInstallCorruptExistingDownloadFails(t *testing.T) {
	sha := shaOf([]byte("good"))
	ts, ca := newServer(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("still-bad")) })
	f := fetcher(t, ts, ca)
	dst := BinPath(f.DataDir, sha, "linux")
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("tampered"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Install(context.Background(), sha, "linux"); err == nil {
		t.Fatal("불일치 파일을 성공으로 처리했다")
	}
}
