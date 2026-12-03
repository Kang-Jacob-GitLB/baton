//go:build !windows

package hook

import (
	"bytes"
	"errors"
	"os"
	"runtime"
	"strconv"
	"syscall"
)

var getppid = os.Getppid

// readProcStat 은 /proc/<pid>/stat 을 읽는다(시험에서 바꾼다).
var readProcStat = func(pid int) ([]byte, error) {
	return os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
}

// pidAlive 는 pid 프로세스가 살아 있는지 신호 0 으로 확인한다. 권한이 없어도(EPERM) 존재하는 것이다.
// 리눅스에서는 회수되지 않은 좀비(상태 Z)를 죽은 것으로 본다. 부모가 wait 하지 않은 채 남은 프로세스에도 신호 0 은 성공하기 때문이다.
var pidAlive = func(pid int) bool {
	err := syscall.Kill(pid, 0)
	if err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	return !(runtime.GOOS == "linux" && pidZombie(pid))
}

// pidZombie 는 /proc/<pid>/stat 의 상태가 Z(좀비) 또는 X(죽음)이면 true. 읽거나 해석하지 못하면 false(기존처럼 살아 있다고 본다).
func pidZombie(pid int) bool {
	b, err := readProcStat(pid)
	if err != nil {
		return false
	}
	return statIsZombie(b)
}

// statIsZombie 는 stat 한 줄("pid (comm) S ...")에서 상태 글자를 본다. comm 에 공백·괄호가 들어도 되므로 마지막 ')' 뒤를 읽는다.
func statIsZombie(b []byte) bool {
	i := bytes.LastIndexByte(b, ')')
	if i < 0 || i+2 >= len(b) {
		return false
	}
	return b[i+2] == 'Z' || b[i+2] == 'X'
}

// watchParent 는 감시 대상 부모가 사라지면(고아가 되면) false 를 돌려주는 함수를 만든다.
// sh 런처가 중간에 있으면 ppid 는 런처이므로 BATON_PARENT_PID(Claude)가 있을 때 그 pid 의 생존을 본다.
// 없으면 시작 시점의 부모 PID 를 기억하고 값이 바뀌었는지 비교한다(시작 시점 ppid 가 1 이어도 값 비교만 한다).
// BATON_LAUNCHER_PID(sh 런처 자신)가 있으면 그 생존도 본다. 둘 중 하나라도 사라지면 false.
func watchParent() func() bool {
	var parent func() bool
	if pid, ok := envParentPID(); ok {
		parent = func() bool { return pidAlive(pid) }
	} else {
		start := getppid()
		parent = func() bool { return getppid() == start }
	}
	lpid, ok := envLauncherPID()
	if !ok {
		return parent
	}
	return func() bool { return parent() && pidAlive(lpid) }
}
