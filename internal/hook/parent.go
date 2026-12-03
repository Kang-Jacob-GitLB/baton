package hook

import (
	"os"
	"strconv"
)

// envParentPID 는 BATON_PARENT_PID(런처가 자신의 부모, 곧 Claude 의 pid 로 준다)를 읽는다.
// 없거나 양의 정수가 아니면 (0, false).
func envParentPID() (int, bool) {
	n, err := strconv.Atoi(os.Getenv("BATON_PARENT_PID"))
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// envLauncherPID 는 BATON_LAUNCHER_PID(sh 런처가 자신의 pid 로 준다)를 읽는다.
// 런처가 SIGKILL 되면 정리 trap 이 돌지 못하므로, 대기자는 이 pid 도 감시해 런처가 죽으면 스스로 끝난다.
// 없거나 양의 정수가 아니면 (0, false). Go 런처(Windows)는 주지 않는다.
func envLauncherPID() (int, bool) {
	n, err := strconv.Atoi(os.Getenv("BATON_LAUNCHER_PID"))
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}
