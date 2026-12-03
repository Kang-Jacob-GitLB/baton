package fetch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 낡음 판정과 회수 사이에 다른 프로세스가 회수하고 새로 잡았다면(ABA) 그 잠금을 지우지 않는다.
func TestLockReclaimABA(t *testing.T) {
	dir := t.TempDir()
	lock := LockDir(dir)
	os.MkdirAll(lock, 0o700)
	os.WriteFile(filepath.Join(lock, "pid"), []byte("2147483646\n"), 0o600) // 죽은 pid
	reclaimHook = func() {
		// 다른 프로세스가 낡은 잠금을 치우고 새로 잡았다고 가정한다(살아 있는 자신의 pid).
		os.RemoveAll(lock)
		os.MkdirAll(lock, 0o700)
		os.WriteFile(filepath.Join(lock, "pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	}
	t.Cleanup(func() { reclaimHook = nil })
	if _, err := Lock(context.Background(), dir, 150*time.Millisecond); err == nil {
		t.Fatal("새로 잡힌 잠금을 회수했다")
	}
	if b, err := os.ReadFile(filepath.Join(lock, "pid")); err != nil || string(b) != strconv.Itoa(os.Getpid())+"\n" {
		t.Fatalf("새 소유자의 잠금이 훼손됐다: %q %v", b, err)
	}
}

// 해제는 자기 pid 일 때만 지운다.
func TestLockReleaseOnlyOwn(t *testing.T) {
	dir := t.TempDir()
	rel, err := Lock(context.Background(), dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	lock := LockDir(dir)
	os.WriteFile(filepath.Join(lock, "pid"), []byte("2147483646\n"), 0o600) // 남이 회수해 잡은 상태
	rel()
	if _, err := os.Stat(lock); err != nil {
		t.Fatal("남의 잠금을 지웠다")
	}
	os.WriteFile(filepath.Join(lock, "pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	rel()
	if _, err := os.Stat(lock); err == nil {
		t.Fatal("자기 잠금이 남았다")
	}
}

// Stat 이 실패하면(없거나 읽을 수 없으면) 낡았다고 보지 않는다. 없는 경우는 gone 이다.
func TestLockStateStatFailure(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "none")
	if _, stale, gone := lockState(missing); stale || !gone {
		t.Fatalf("없는 잠금: stale=%v gone=%v", stale, gone)
	}
	// 부모가 파일이면 Stat 이 ENOTDIR 로 실패한다. 낡음도 gone 도 아니다.
	f := filepath.Join(t.TempDir(), "file")
	os.WriteFile(f, nil, 0o600)
	if _, stale, gone := lockState(filepath.Join(f, "lock")); stale || gone {
		t.Fatalf("Stat 실패: stale=%v gone=%v", stale, gone)
	}
}

// 되돌리기 rename 이 실패해도(P1 재확인 → P2 회수·재잠금 → P1 rename → P3 mkdir) P2 의 잠금 내용을 지우지 않는다.
func TestLockReclaimRestoreFailKeepsTmp(t *testing.T) {
	data := t.TempDir()
	dir := LockDir(data)
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "pid"), []byte("2147483646\n"), 0o600) // 죽은 pid
	live := strconv.Itoa(os.Getppid())
	reclaimBeforeRename = func() { // P2
		os.RemoveAll(dir)
		os.Mkdir(dir, 0o700)
		os.WriteFile(filepath.Join(dir, "pid"), []byte(live+"\n"), 0o600)
	}
	reclaimRenamed = func() { // P3
		os.Mkdir(dir, 0o700)
		os.WriteFile(filepath.Join(dir, "pid"), []byte("P3\n"), 0o600)
	}
	t.Cleanup(func() { reclaimBeforeRename, reclaimRenamed = nil, nil })
	if reclaim(dir) {
		t.Fatal("남의 잠금이 있는데 회수했다고 답했다")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "pid")); string(b) != "P3\n" {
		t.Fatalf("P3 잠금이 훼손됐다: %q", b)
	}
	tmps, _ := filepath.Glob(dir + ".reclaim-*")
	if len(tmps) != 1 {
		t.Fatalf("P2 잠금이 남아 있어야 한다: %v", tmps)
	}
	if b, _ := os.ReadFile(filepath.Join(tmps[0], "pid")); string(b) != live+"\n" {
		t.Fatalf("P2 잠금 내용이 보존되지 않았다: %q", b)
	}
}

// 새 잠금 파일은 "<pid> <epoch 초>\n" 형식이다.
func TestLockFileFormat(t *testing.T) {
	data := t.TempDir()
	rel, err := Lock(context.Background(), data, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	b, _ := os.ReadFile(filepath.Join(LockDir(data), "pid"))
	var pid int
	var epoch int64
	if n, err := fmt.Sscanf(string(b), "%d %d\n", &pid, &epoch); n != 2 || err != nil || pid != os.Getpid() || !strings.HasSuffix(string(b), "\n") {
		t.Fatalf("형식 불량: %q", b)
	}
	if d := time.Now().Unix() - epoch; d < 0 || d > 5 {
		t.Fatalf("epoch 가 현재와 다르다: %d", epoch)
	}
}

// 낡음 판정: 죽은 pid 는 낡음, 산 pid 는 epoch 가 없으면(pid-only) 아무리 오래돼도 낡지 않고 epoch 가 180초를 넘으면 낡음.
// pid 를 못 읽으면 디렉터리 mtime 으로만 판단한다.
func TestLockStateRules(t *testing.T) {
	alive := os.Getpid()
	now := time.Now().Unix()
	old := time.Now().Add(-StaleAfter - 5*time.Second).Unix()
	cases := []struct {
		name, content string
		dirOld        bool
		stale         bool
	}{
		{"죽은 pid + 최신 epoch", fmt.Sprintf("2147483646 %d\n", now), false, true},
		{"죽은 pid-only", "2147483646\n", false, true},
		{"산 pid + 최신 epoch", fmt.Sprintf("%d %d\n", alive, now), false, false},
		{"산 pid + 오래된 epoch", fmt.Sprintf("%d %d\n", alive, old), false, true},
		{"산 pid-only, 디렉터리 오래됨", fmt.Sprintf("%d\n", alive), true, false},
		{"산 pid + 읽지 못할 epoch, 디렉터리 오래됨", fmt.Sprintf("%d xyz\n", alive), true, false},
		{"pid 불량 + 디렉터리 최신", "garbage\n", false, false},
		{"pid 불량 + 디렉터리 오래됨", "garbage\n", true, true},
		{"빈 파일 + 디렉터리 오래됨", "", true, true},
	}
	for _, c := range cases {
		dir := filepath.Join(t.TempDir(), "lock")
		os.Mkdir(dir, 0o700)
		os.WriteFile(filepath.Join(dir, "pid"), []byte(c.content), 0o600)
		if c.dirOld {
			o := time.Now().Add(-StaleAfter - 5*time.Second)
			os.Chtimes(dir, o, o)
		}
		if _, stale, gone := lockState(dir); stale != c.stale || gone {
			t.Errorf("%s: stale=%v gone=%v, want stale=%v", c.name, stale, gone, c.stale)
		}
	}
}
