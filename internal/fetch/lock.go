package fetch

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// StaleAfter 는 설치 잠금 디렉터리가 이보다 오래되면 낡은 잠금으로 본다(버전 간 공유 계약 DIST 8.3-3).
const StaleAfter = 180 * time.Second

const lockPoll = 50 * time.Millisecond

// LockDir 는 설치 잠금 디렉터리 경로다.
func LockDir(dataDir string) string { return filepath.Join(dataDir, "bin", ".install.lock") }

// reclaimHook 은 낡음 판정과 재확인 사이에 시험이 끼어들 자리다. 운영에서는 nil.
var reclaimHook func()

// reclaimBeforeRename 은 재확인과 rename 사이, reclaimRenamed 는 rename 과 되돌리기 사이에 시험이 끼어들 자리다. 운영에서는 nil.
var reclaimBeforeRename, reclaimRenamed func()

// Lock 은 `DATA/bin/.install.lock/` 을 mkdir 로 얻는다. 안에 "<pid> <epoch 초>\n" 한 줄의 pid 파일을 둔다(sh·Windows 런처와 같은 형식).
// 보유 pid 가 죽었거나, pid 가 살아 있어도 기록한 epoch 가 StaleAfter 보다 오래됐으면 낡은 잠금으로 회수한다(reclaim).
// wait 동안(ctx 가 먼저 끝나면 그 시점까지) 기다려도 못 얻으면 오류다. 반환값은 잠금을 푸는 함수다.
func Lock(ctx context.Context, dataDir string, wait time.Duration) (release func(), err error) {
	if err := os.MkdirAll(filepath.Join(dataDir, "bin"), 0o700); err != nil {
		return nil, err
	}
	dir := LockDir(dataDir)
	mine := strconv.Itoa(os.Getpid())
	deadline := time.Now().Add(wait)
	for {
		err := os.Mkdir(dir, 0o700)
		if err == nil {
			rec := fmt.Sprintf("%s %d\n", mine, time.Now().Unix())
			if err := os.WriteFile(filepath.Join(dir, "pid"), []byte(rec), 0o600); err != nil {
				_ = os.RemoveAll(dir)
				return nil, err
			}
			return func() { releaseLock(dir, mine) }, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		if reclaim(dir) {
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("설치 잠금을 얻지 못했다: %s", dir)
		}
		select {
		case <-time.After(lockPoll):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// releaseLock 은 pid 파일의 pid 가 자기 pid 일 때만 잠금을 지운다(남이 회수해 새로 잡은 잠금을 지우지 않는다).
func releaseLock(dir, mine string) {
	if b, err := os.ReadFile(filepath.Join(dir, "pid")); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 && f[0] == mine {
			_ = os.RemoveAll(dir)
		}
	}
}

// reclaim 은 낡은 잠금을 회수한다. 낡음을 판정할 때 본 pid 파일 내용을 기억해 두었다가 회수 직전에 다시 읽어
// 같을 때만 지운다(그 사이 다른 프로세스가 회수하고 새로 잡았다면 건드리지 않는다, ABA 방지).
// 디렉터리를 먼저 다른 이름으로 rename 한 뒤 지워, 지우는 도중에 새 잠금과 섞이지 않게 한다.
// 잠금이 이미 없어졌어도 true(다시 mkdir 하면 된다).
func reclaim(dir string) bool {
	id, stale, gone := lockState(dir)
	if gone {
		return true
	}
	if !stale {
		return false
	}
	if reclaimHook != nil {
		reclaimHook()
	}
	id2, stale2, gone2 := lockState(dir)
	if gone2 {
		return true
	}
	if !stale2 || id2 != id {
		return false
	}
	if reclaimBeforeRename != nil {
		reclaimBeforeRename()
	}
	tmp := fmt.Sprintf("%s.reclaim-%d-%d", dir, os.Getpid(), time.Now().UnixNano())
	if err := os.Rename(dir, tmp); err != nil {
		return errors.Is(err, fs.ErrNotExist) // 다른 프로세스가 먼저 치웠다
	}
	if reclaimRenamed != nil {
		reclaimRenamed()
	}
	// rename 직전에 새 소유자가 끼어들었다면 내용이 다르다. 되돌릴 수 있으면 되돌린다.
	// 되돌리지 못하면(그 사이 다른 프로세스가 같은 이름으로 새로 잡았다) tmp 를 지우지 않고 남긴다: 남의 잠금을 지우지 않는다.
	got := ""
	if b, err := os.ReadFile(filepath.Join(tmp, "pid")); err == nil {
		got = strings.TrimSpace(string(b))
	}
	if got != id {
		_ = os.Rename(tmp, dir)
		return false
	}
	_ = os.RemoveAll(tmp)
	return true
}

// parseLockRecord 는 pid 파일 내용 "<pid>[ <epoch 초>]" 를 읽는다. pid 만 있는 옛 형식도 읽는다.
// pid 를 못 읽으면 pid=0. epoch 가 없거나 읽지 못하면 hasEpoch=false.
func parseLockRecord(content string) (pid int, epoch int64, hasEpoch bool) {
	f := strings.Fields(content)
	if len(f) == 0 {
		return 0, 0, false
	}
	p, err := strconv.Atoi(f[0])
	if err != nil || p <= 0 {
		return 0, 0, false
	}
	if len(f) > 1 {
		if e, err := strconv.ParseInt(f[1], 10, 64); err == nil && e > 0 {
			return p, e, true
		}
	}
	return p, 0, false
}

// lockState 는 잠금의 pid 파일 내용(id)과 낡았는지를 돌려준다. 잠금이 없으면 gone.
// Stat 이 그 밖의 이유로 실패하면 낡았다고 보지 않는다.
// 낡음 판정: pid 가 죽었으면 낡음. 살아 있으면 낡지 않음, 단 epoch 가 있고 StaleAfter 를 넘었으면 낡음.
// pid 를 읽지 못하면(파일이 없거나 형식 불량) 디렉터리 mtime 이 StaleAfter 를 넘었을 때만 낡음이다(pid 를 쓰기 전일 수 있다).
func lockState(dir string) (id string, stale, gone bool) {
	fi, err := os.Stat(dir)
	if err != nil {
		return "", false, errors.Is(err, fs.ErrNotExist)
	}
	var pid int
	var epoch int64
	var hasEpoch bool
	if b, err := os.ReadFile(filepath.Join(dir, "pid")); err == nil {
		id = strings.TrimSpace(string(b))
		pid, epoch, hasEpoch = parseLockRecord(id)
	}
	if pid == 0 {
		return id, time.Since(fi.ModTime()) > StaleAfter, false
	}
	if !pidAlive(pid) {
		return id, true, false
	}
	return id, hasEpoch && time.Since(time.Unix(epoch, 0)) > StaleAfter, false
}
