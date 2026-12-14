package bridge

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// CR7: 잠금 시각을 주기적으로 갱신해 오래 걸리는 저장의 잠금이 죽은 것으로 보이지 않고, 해제는 자기 잠금일 때만 한다.
func TestLockRefreshAndOwnerCheck(t *testing.T) {
	oldS, oldT, oldW := lockStale, lockTouch, lockWait
	lockStale, lockTouch, lockWait = 300*time.Millisecond, 50*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { lockStale, lockTouch, lockWait = oldS, oldT, oldW })
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	release, err := acquireLock(context.Background(), root, ".")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond) // lockStale 의 두 배 넘게 쥐고 있다
	if rel2, err := acquireLock(context.Background(), root, "."); err == nil {
		rel2()
		t.Fatal("갱신되는 잠금을 죽은 것으로 보고 가져갔다")
	}
	// 남이 가져간 잠금(내용이 다르다)은 해제가 지우지 않는다.
	os.WriteFile(filepath.Join(dir, lockName), []byte("other"), 0o600)
	release()
	if _, err := os.Stat(filepath.Join(dir, lockName)); err != nil {
		t.Error("남의 잠금을 지웠다")
	}
	// 자기 잠금이면 지운다.
	os.Remove(filepath.Join(dir, lockName))
	release2, err := acquireLock(context.Background(), root, ".")
	if err != nil {
		t.Fatal(err)
	}
	release2()
	if _, err := os.Stat(filepath.Join(dir, lockName)); err == nil {
		t.Error("자기 잠금이 남았다")
	}
}
