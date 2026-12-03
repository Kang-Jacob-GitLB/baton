//go:build !windows

package hook

import (
	"os"
	"os/exec"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// BATON_PARENT_PID 가 있으면 ppid 가 아니라 그 pid 의 생존을 본다.
func TestWatchParentUsesEnvPID(t *testing.T) {
	origPpid, origAlive := getppid, pidAlive
	defer func() { getppid, pidAlive = origPpid, origAlive }()
	getppid = func() int { return 1 } // 런처가 바뀌어도 영향이 없어야 한다
	alive := true
	var asked atomic.Int32
	pidAlive = func(pid int) bool {
		asked.Store(int32(pid))
		return alive
	}
	t.Setenv("BATON_PARENT_PID", "4321")
	w := watchParent()
	if !w() || asked.Load() != 4321 {
		t.Fatal("생존 중인데 종료로 판정:", asked.Load())
	}
	alive = false
	if w() {
		t.Fatal("부모가 죽었는데 계속 살아 있다고 판정")
	}
}

// 값이 잘못됐으면 getppid 로 돌아간다.
func TestWatchParentInvalidEnvFallsBack(t *testing.T) {
	origPpid, origAlive := getppid, pidAlive
	defer func() { getppid, pidAlive = origPpid, origAlive }()
	pidAlive = func(int) bool { t.Error("잘못된 값인데 pid 생존을 확인했다"); return true }
	cur := 4242
	getppid = func() int { return cur }
	for _, v := range []string{"", "abc", "0", "-5"} {
		t.Setenv("BATON_PARENT_PID", v)
		cur = 4242
		w := watchParent()
		if !w() {
			t.Fatal(v, "ppid 불변인데 종료로 판정")
		}
		cur = 1
		if w() {
			t.Fatal(v, "ppid 가 바뀌었는데 계속")
		}
	}
}

func TestPidAliveReal(t *testing.T) {
	if !pidAlive(os.Getpid()) {
		t.Fatal("자기 자신이 죽은 것으로 판정")
	}
}

// BATON_LAUNCHER_PID 가 있으면 부모(BATON_PARENT_PID 또는 ppid)와 함께 그 pid 도 본다. 둘 중 하나라도 죽으면 종료다.
func TestWatchParentAlsoWatchesLauncherPID(t *testing.T) {
	origPpid, origAlive := getppid, pidAlive
	defer func() { getppid, pidAlive = origPpid, origAlive }()
	getppid = func() int { return 1 }
	alive := map[int]bool{4321: true, 5555: true}
	pidAlive = func(pid int) bool { return alive[pid] }
	t.Setenv("BATON_PARENT_PID", "4321")
	t.Setenv("BATON_LAUNCHER_PID", "5555")
	w := watchParent()
	if !w() {
		t.Fatal("둘 다 살아 있는데 종료로 판정")
	}
	alive[5555] = false
	if w() {
		t.Fatal("런처가 죽었는데 계속 살아 있다고 판정")
	}
	alive[5555], alive[4321] = true, false
	if w() {
		t.Fatal("부모가 죽었는데 계속 살아 있다고 판정")
	}
}

// BATON_PARENT_PID 가 없어도 BATON_LAUNCHER_PID 는 ppid 비교와 함께 본다.
func TestWatchParentLauncherPIDWithoutParentEnv(t *testing.T) {
	origPpid, origAlive := getppid, pidAlive
	defer func() { getppid, pidAlive = origPpid, origAlive }()
	cur := 4242
	getppid = func() int { return cur }
	launcherAlive := true
	pidAlive = func(pid int) bool { return pid == 5555 && launcherAlive }
	t.Setenv("BATON_PARENT_PID", "")
	t.Setenv("BATON_LAUNCHER_PID", "5555")
	w := watchParent()
	if !w() {
		t.Fatal("살아 있는데 종료로 판정")
	}
	launcherAlive = false
	if w() {
		t.Fatal("런처가 죽었는데 계속")
	}
	launcherAlive = true
	cur = 1
	if w() {
		t.Fatal("ppid 가 바뀌었는데 계속")
	}
}

// 잘못된 BATON_LAUNCHER_PID 는 무시한다.
func TestWatchParentInvalidLauncherPIDIgnored(t *testing.T) {
	origAlive := pidAlive
	defer func() { pidAlive = origAlive }()
	pidAlive = func(int) bool { t.Error("잘못된 값인데 pid 생존을 확인했다"); return false }
	t.Setenv("BATON_PARENT_PID", "")
	for _, v := range []string{"", "abc", "0", "-5"} {
		t.Setenv("BATON_LAUNCHER_PID", v)
		if !watchParent()() {
			t.Fatal(v, "무시해야 하는데 종료로 판정")
		}
	}
}

func TestStatIsZombie(t *testing.T) {
	cases := map[string]bool{
		"123 (sh) S 1 123 123 0 -1": false,
		"123 (sh) Z 1 123 123 0 -1": true,
		"123 (sh) X 1 123 123 0 -1": true,
		"123 (a) Z (b) S 1 2":       false, // comm 안의 ") Z" 에 속지 않는다
		"123 (we ird) ) Z) Z 1 2":   true,
		"123 (sh)":                  false,
		"garbage":                   false,
		"":                          false,
	}
	for in, want := range cases {
		if got := statIsZombie([]byte(in)); got != want {
			t.Errorf("%q: 기대 %v 실제 %v", in, want, got)
		}
	}
}

// 회수되지 않은 자식(좀비)은 죽은 것으로 본다(리눅스).
func TestPidAliveZombie(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("리눅스 /proc 만")
	}
	cmd := exec.Command("sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	defer cmd.Wait()
	deadline := time.Now().Add(3 * time.Second)
	for pidAlive(cmd.Process.Pid) {
		if time.Now().After(deadline) {
			t.Fatal("종료했지만 회수하지 않은 자식을 계속 살아 있다고 판정")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cmd.Wait()
	if pidAlive(cmd.Process.Pid) {
		t.Fatal("회수된 프로세스를 살아 있다고 판정")
	}
}
