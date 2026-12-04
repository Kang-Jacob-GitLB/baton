// baton-launcher 는 Windows 에서 훅·MCP 가 부르는 단일 진입점(libexec/baton.exe)이다.
// 매니페스트의 SHA 와 같은 본 바이너리가 DATA 에 있으면 실행하고, 없으면 설치하거나 스텁 MCP 로 응답한다.
// 설계는 docs/DIST.md 6.3·7.6·8절·10절. internal/* 와 외부 모듈을 import 하지 않는다(10.4).
package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

const (
	// launcherABI 는 본 바이너리와의 계약 번호다(10.4). 계약을 바꿀 때만 올린다.
	launcherABI = 1

	defaultServer = "https://127.0.0.1:7443"

	// 이 런처가 받는 본 바이너리. Windows 런처는 amd64 한 종류뿐이다.
	manifestName = "baton-windows-amd64.exe"
	binaryName   = "baton.exe"

	// 스텁 MCP 가 요청에서 protocolVersion 을 못 뽑을 때 쓰는 값(6.3).
	fallbackProtocol = "2025-06-18"
)

// launcherVersion 은 빌드 때 -X main.launcherVersion 으로 주입한다(scripts/build-launcher.sh).
var launcherVersion = "L4"

// app 은 외부 세계(env·stdio·시계)를 한곳에 모아 시험에서 바꿔 끼울 수 있게 한다.
type app struct {
	getenv   func(string) string
	environ  func() []string
	stdin    io.Reader
	stdout   io.Writer
	stderr   io.Writer
	execPath string
	// hookInput 은 hook pretool·prompt 가 본 바이너리를 띄우기 전에 미리 읽어 둔 stdin 이다.
	// 본 바이너리를 시작하지 못했을 때 같은 입력으로 무바이너리 판단을 한다.
	hookInput []byte
	// afterReclaimRename 은 시험이 reclaim 의 rename 직후 틈을 재현하는 훅이다. 운영에서는 nil 이다.
	afterReclaimRename func(tmp string)
	now                func() time.Time
	poll               time.Duration // 잠금 대기 폴링 간격
	// 예산(8.1 표). 시험에서 줄인다.
	sessionStartBudget time.Duration
	waitLockBudget     time.Duration
	waitInstallBudget  time.Duration
	bridgeBudget       time.Duration // bridge 가 본 바이너리 없이 뜰 때 설치를 기다리는 총 시간. session-start 의 잠금 대기(18초)보다 짧고, version 확인(5초)을 더해 20초 안이다
	probeTimeout       time.Duration // bridge·session-start 의 `version` 확인 제한(기본 5초)
}

func newApp() *app {
	self, _ := os.Executable()
	return &app{
		getenv:             os.Getenv,
		environ:            os.Environ,
		stdin:              os.Stdin,
		stdout:             os.Stdout,
		stderr:             os.Stderr,
		execPath:           self,
		now:                time.Now,
		poll:               100 * time.Millisecond,
		sessionStartBudget: 18 * time.Second,
		waitLockBudget:     60 * time.Second,
		waitInstallBudget:  120 * time.Second,
		bridgeBudget:       15 * time.Second,
		probeTimeout:       5 * time.Second,
	}
}

func main() {
	os.Exit(newApp().run(os.Args[1:]))
}

func (a *app) errf(format string, args ...any) {
	fmt.Fprintf(a.stderr, "baton-launcher: "+format+"\n", args...)
}

// run 은 8.1 표를 구현한다. 종료 코드를 돌려준다.
func (a *app) run(args []string) int {
	if len(args) > 0 && args[0] == "launcher" {
		return a.cmdLauncher(args[1:])
	}
	cfg := a.config(launcherFlags{})
	sub := subcommand(args)

	// 빠른 경로: 기대 SHA 의 본 바이너리가 있으면 모르는 하위 명령까지 그대로 넘긴다.
	if path, _ := a.expectedBinary(cfg); path != "" && fileExists(path) {
		// 깨진 본 바이너리는 실행 전에 걸러낸다. bridge 는 스텁으로 응답해 MCP 실패 캐시(15분)를 피하고,
		// session-start 는 replace 설치로 자가 복구한다. 다른 훅은 그대로 실행한다.
		if sub == "bridge" || sub == "hook session-start" {
			if _, err := a.probe(path, a.probeTimeout); err != nil {
				if sub == "bridge" {
					return a.bridgeBroken(cfg, err)
				}
				return a.hookSessionStart(cfg, args, true)
			}
		}
		if sub == "hook pretool" || sub == "hook prompt" {
			// 시작에 실패하면 이 입력으로 무바이너리 판단을 해야 하므로 먼저 읽어 자식에게 넘긴다.
			a.hookInput = readHookInput(a.stdin)
			a.stdin = bytes.NewReader(a.hookInput)
		}
		return a.execBinary(cfg, sub, path, args, false)
	}

	switch sub {
	case "hook session-start":
		return a.hookSessionStart(cfg, args, false)
	case "hook wait":
		return a.hookWait(cfg, args)
	case "hook pretool":
		return a.pretoolGuard(cfg, readHookInput(a.stdin))
	case "hook prompt":
		return a.promptNoBinary(cfg, readHookInput(a.stdin))
	case "hook session-end":
		return 0
	case "bridge":
		return a.bridgeBootstrap(cfg, args)
	}
	return a.fail(sub, "알 수 없는 명령 %q", sub)
}

// fail 은 런처 자체 오류다. 훅 경로는 exit 0 + stderr 1줄, 그 밖은 exit 1 이다(9.3).
func (a *app) fail(sub, format string, args ...any) int {
	a.errf(format, args...)
	if isHook(sub) {
		return 0
	}
	return 1
}

func isHook(sub string) bool { return strings.HasPrefix(sub, "hook") }

// subcommand 는 표의 키("hook wait", "bridge")를 만든다.
func subcommand(args []string) string {
	switch {
	case len(args) == 0:
		return ""
	case args[0] == "hook" && len(args) > 1:
		return "hook " + args[1]
	}
	return args[0]
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
