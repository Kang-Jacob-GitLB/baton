package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// `launcher version|check|reinstall` (DIST.md 8.1·8.4·4.4). 출력은 PowerShell 도구가 코드 페이지로
// 읽을 수 있도록 ASCII 만 쓴다(한국어 원인 문구는 \u 이스케이프로 보인다).

func (a *app) cmdLauncher(args []string) int {
	if len(args) == 0 {
		a.errf("launcher 하위 명령이 필요함: version|check|reinstall")
		return 1
	}
	switch args[0] {
	case "version":
		fmt.Fprintf(a.stdout, "launcher=%s abi=%d\n", launcherVersion, launcherABI)
		return 0
	case "check", "reinstall":
		f, err := parseLauncherFlags(args[1:])
		if err != nil {
			a.errf("%v", err)
			return 1
		}
		cfg := a.config(f)
		if args[0] == "check" {
			return a.launcherCheck(cfg)
		}
		return a.launcherReinstall(cfg)
	}
	a.errf("알 수 없는 launcher 하위 명령 %q", args[0])
	return 1
}

func (a *app) say(format string, args ...any) {
	fmt.Fprintf(a.stdout, format+"\n", args...)
}

func quote(s string) string { return strconv.QuoteToASCII(s) }

// launcherCheck 는 네트워크 없이 설치 상태를 진단한다(해시 재계산·실행 확인 포함).
func (a *app) launcherCheck(cfg config) int {
	problem := false
	a.say("launcher=%s abi=%d", launcherVersion, launcherABI)
	a.say("root=%s", quote(cfg.root))
	a.say("data=%s", quote(cfg.data))
	a.say("server=%s", quote(cfg.server))
	if cfg.caSHA == "" {
		a.say("ca_sha256_setting=unset")
		problem = true
	} else if !isHex64(cfg.caSHA) {
		a.say("ca_sha256_setting=malformed")
		problem = true
	} else {
		a.say("ca_sha256_setting=set")
	}
	if cfg.data == "" {
		a.say("data_dir=unknown")
		a.say("result=PROBLEM")
		return 1
	}

	if b, err := os.ReadFile(filepath.Join(cfg.data, "ca.pem")); err != nil {
		a.say("ca_pem=missing")
		problem = true
	} else if cfg.caSHA != "" && sha256Hex(b) != cfg.caSHA {
		a.say("ca_pem=MISMATCH actual=%s", sha256Hex(b)[:12])
		problem = true
	} else {
		a.say("ca_pem=ok")
	}

	sha, err := manifestSHA(cfg.root)
	if err != nil {
		a.say("manifest=error %s", quote(err.Error()))
		problem = true
	} else {
		a.say("manifest=ok expected_sha=%s", sha)
		path := binaryPath(cfg.data, sha)
		a.say("binary=%s", quote(path))
		b, err := os.ReadFile(path)
		switch {
		case err != nil:
			a.say("binary_present=no")
			problem = true
		default:
			got := sha256Hex(b)
			if got != sha {
				a.say("binary_sha=MISMATCH actual=%s", got)
				problem = true
			} else {
				a.say("binary_sha=ok")
				if out, err := a.probeVersion(path); err != nil {
					a.say("binary_exec=FAILED %s", quote(err.Error()))
					problem = true
				} else {
					a.say("binary_exec=ok %s", quote(out))
				}
			}
		}
	}

	if b, err := os.ReadFile(errorFile(cfg.data)); err == nil {
		first, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n") // 둘째 줄은 쿨다운용 설정 키다
		a.say("last_error=%s", quote(first))
	}
	if problem {
		a.say("result=PROBLEM (try: launcher reinstall)")
		return 1
	}
	a.say("result=OK")
	return 0
}

// probeVersion 은 본 바이너리의 `version` 을 실행해 실제로 뜨는지 본다.
func (a *app) probeVersion(path string) (string, error) {
	return a.probe(path, 10*time.Second)
}

// probe 는 stdin 없이 `<bin> version` 을 timeout 안에 실행한다. 시작 실패·rc≠0·시간 초과는 오류다.
func (a *app) probe(path string, timeout time.Duration) (string, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var out []byte
	// 방금 받은 exe 를 Defender 가 검사하는 중이면 시작이 ERROR_SHARING_VIOLATION 으로 실패한다(runChild 와 같다). 2초까지 재시도하되 timeout 안에서만 한다.
	err := retrySharing(func(err error) bool { return ctx.Err() == nil && isSharingViolation(err) }, time.Now, time.Sleep, 2*time.Second, func() error {
		cmd := exec.CommandContext(ctx, path, "version")
		cmd.Env = childEnv(a.environ(), os.Getppid(), false)
		cmd.WaitDelay = time.Second // 손자 프로세스가 파이프를 쥐어도 Output 이 끝나게 한다
		var err error
		out, err = cmd.Output()
		return err
	})
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return line, err
}

// retrySharing 은 try 가 isRetry 인 오류로 실패하는 동안 limit 안에서 100ms 간격으로 다시 시도한다. 마지막 결과를 돌려준다.
func retrySharing(isRetry func(error) bool, now func() time.Time, sleep func(time.Duration), limit time.Duration, try func() error) error {
	deadline := now().Add(limit)
	for {
		err := try()
		if err == nil || !isRetry(err) || now().After(deadline) {
			return err
		}
		sleep(100 * time.Millisecond)
	}
}

// launcherReinstall 은 새 바이너리를 받아 검증한 뒤에만 옛것을 bin/old/ 로 rename-away 하고 바꾼다(8.4).
// 설치에 실패하면 옛것은 제자리에 남는다. 실행 중인 exe 의 이름 바꾸기가 막히면 다른 세션을 닫으라고 안내한다.
func (a *app) launcherReinstall(cfg config) int {
	sha, e := a.prepare(cfg)
	if e != nil {
		a.say("result=FAILED code=%s %s", e.code, quote(e.msg))
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), a.waitInstallBudget)
	defer cancel()
	// cleanup=true: 지난 재설치 잔재 정리는 설치 잠금 안에서 한다.
	if _, e := a.installMark(ctx, cfg, sha, true, true, false); e != nil {
		a.recordFailure(cfg, e)
		a.say("result=FAILED code=%s %s", e.code, quote(e.msg))
		if e.code == "rename" {
			a.say("hint=close all other Claude Code sessions and run again")
		}
		return 1
	}
	a.clearFailure(cfg)
	a.say("result=OK installed=%s", sha)
	a.say("hint=restart Claude Code")
	return 0
}
