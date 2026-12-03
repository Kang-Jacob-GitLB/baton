package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 설치 잠금(DIST.md 8.3-3): DATA/bin/.install.lock/ 를 mkdir 로 얻고 안의 pid 파일에 "<pid> <epoch 초>\n" 한 줄을 둔다
// (bootstrap.sh 와 같은 형식). 보유 pid 가 죽었거나 기록한 epoch 로부터 180초가 넘으면 낡은 잠금이다.
// pid 만 있는 옛 형식도 읽는다(pid 가 살아 있으면 낡지 않음).

const (
	lockStaleAge = 180 * time.Second
	// lockNoPIDGrace: pid 파일이 없거나 깨졌을 때(mkdir 직후 기록 전이거나 쓰다 죽음) 디렉터리 mtime 이 이만큼 지나야 낡았다고 본다.
	// sh 의 "기다린 지 5초"와 같은 값이다.
	lockNoPIDGrace = 5 * time.Second
)

func lockDir(data string) string { return filepath.Join(data, "bin", ".install.lock") }

// readPID 는 잠금 안 pid 파일의 첫 줄(공백 제거)을 읽는다. 없으면 ok 가 false 다.
func readPID(dir string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(dir, "pid"))
	if err != nil {
		return "", false
	}
	line, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimSpace(line), true
}

// parseLockLine 은 "<pid>[ <epoch>]" 를 읽는다. pid 를 못 읽으면 ok 가 false, epoch 가 없으면 epoch 는 0 이다.
func parseLockLine(line string) (pid int, epoch int64, ok bool) {
	f := strings.Fields(line)
	if len(f) == 0 {
		return 0, 0, false
	}
	pid, err := strconv.Atoi(f[0])
	if err != nil || pid <= 0 {
		return 0, 0, false
	}
	if len(f) > 1 {
		if e, err := strconv.ParseInt(f[1], 10, 64); err == nil && e > 0 {
			epoch = e
		}
	}
	return pid, epoch, true
}

// lockStale 은 낡은 잠금인지 본다. 낡았다면 판단 근거가 된 pid 파일 내용(없으면 "")을 함께 돌려준다 —
// reclaim 이 그 사이 잠금 주인이 바뀌지 않았는지 확인하는 데 쓴다. Stat 이 실패하면 낡은 것이 아니다.
func (a *app) lockStale(dir string) (observed string, stale bool) {
	st, err := os.Stat(dir)
	if err != nil {
		return "", false
	}
	observed, _ = readPID(dir)
	pid, epoch, ok := parseLockLine(observed)
	if !ok {
		// 기록 시각을 알 수 없다. 막 만들어져 쓰는 중일 수 있으니 잠시 기다린 뒤에만 낡았다고 본다.
		return observed, a.now().Sub(st.ModTime()) > lockNoPIDGrace
	}
	if !pidAlive(pid) {
		return observed, true
	}
	return observed, epoch > 0 && a.now().Unix()-epoch > int64(lockStaleAge/time.Second)
}

// reclaim 은 낡은 잠금을 고유한 이름으로 rename 해 치운다. rename 은 한 쪽만 성공하므로
// 두 프로세스가 동시에 회수해도 새로 얻은 잠금을 지우지 않는다. 다만 판단(lockStale)과 rename 사이에
// 낡은 잠금이 치워지고 다른 프로세스가 새로 얻었을 수 있으므로(ABA), 직전에 pid 파일을 다시 읽어
// 관찰한 값과 같을 때만 회수한다. 그래도 남는 좁은 틈은 rename 뒤 확인해 되돌린다.
func (a *app) reclaim(dir, observed string) {
	if cur, _ := readPID(dir); cur != observed {
		return
	}
	tmp := dir + ".stale-" + strconv.Itoa(os.Getpid()) + "-" + strconv.FormatInt(a.now().UnixNano(), 36)
	if os.Rename(dir, tmp) != nil {
		return
	}
	if a.afterReclaimRename != nil {
		a.afterReclaimRename(tmp)
	}
	if cur, _ := readPID(tmp); cur != observed {
		// 남의 새 잠금을 가져왔다. 자리가 비어 있으면 되돌린다. 되돌리지 못해도 남의 잠금이므로 지우지 않고 남긴다.
		if _, err := os.Stat(dir); err != nil {
			_ = os.Rename(tmp, dir)
		}
		return
	}
	os.RemoveAll(tmp)
}

// releaseLock 은 pid 파일이 아직 내 것일 때만 잠금을 지운다. 내 잠금이 낡았다고 회수되고
// 다른 프로세스가 새로 얻었다면 그것을 지우지 않는다.
func releaseLock(dir, self string) {
	if cur, _ := readPID(dir); cur == self {
		os.RemoveAll(dir)
	}
}

var errLockTimeout = errors.New("설치 잠금 대기 시간 초과")

// acquireLock 은 ctx 가 끝날 때까지 잠금을 기다린다.
func (a *app) acquireLock(ctx context.Context, data string) (release func(), err error) {
	if err := os.MkdirAll(filepath.Join(data, "bin"), 0o700); err != nil {
		return nil, err
	}
	dir := lockDir(data)
	for {
		err := os.Mkdir(dir, 0o700)
		if err == nil {
			self := strconv.Itoa(os.Getpid()) + " " + strconv.FormatInt(a.now().Unix(), 10)
			if err := os.WriteFile(filepath.Join(dir, "pid"), []byte(self+"\n"), 0o600); err != nil {
				os.RemoveAll(dir)
				return nil, err
			}
			return func() { releaseLock(dir, self) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if observed, stale := a.lockStale(dir); stale {
			a.reclaim(dir, observed)
			continue
		}
		if !a.sleep(ctx) {
			return nil, errLockTimeout
		}
	}
}

// waitUnlocked 는 잠금이 풀리기를 ctx 가 끝날 때까지 기다린다. 풀렸으면 true.
func (a *app) waitUnlocked(ctx context.Context, data string) bool {
	dir := lockDir(data)
	for {
		if _, err := os.Stat(dir); err != nil {
			return true
		}
		if observed, stale := a.lockStale(dir); stale {
			a.reclaim(dir, observed)
			continue
		}
		if !a.sleep(ctx) {
			return false
		}
	}
}

// sleep 은 폴링 간격만큼 쉬고, 그 사이 ctx 가 끝났으면 false 다.
func (a *app) sleep(ctx context.Context) bool {
	t := time.NewTimer(a.poll)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
