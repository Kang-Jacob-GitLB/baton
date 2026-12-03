//go:build !windows

package hook

import (
	"baton/internal/client"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func TestWaitExitsWhenParentChanges(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"wake":false,"cursor":0}`)) })
	tp := eligibleEnv(t)
	orig := getppid
	defer func() { getppid = orig }()
	var calls atomic.Int32
	getppid = func() int {
		if calls.Add(1) == 1 {
			return 4242
		}
		return 1
	}
	done := make(chan int, 1)
	go func() {
		c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "PostToolUse"}, cfg)
		done <- c
	}()
	select {
	case c := <-done:
		if c != 0 {
			t.Fatal(c)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("부모가 바뀌었는데 종료하지 않음")
	}
}

// 부모가 바뀌면 진행 중인 long-poll 도 취소돼 wake 를 가져가지 않는다.
func TestWaitOrphanCancelsInFlightPoll(t *testing.T) {
	oldPoll := parentPoll
	parentPoll = 20 * time.Millisecond
	defer func() { parentPoll = oldPoll }()
	hold := make(chan struct{})
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-hold:
		case <-r.Context().Done():
		}
		w.Write([]byte(`{"wake":true,"cursor":1,"count":1}`))
	})
	defer close(hold)
	tp := eligibleEnv(t)
	orig := getppid
	defer func() { getppid = orig }()
	var calls atomic.Int32
	getppid = func() int {
		if calls.Add(1) <= 1 {
			return 4242
		}
		return 1
	}
	done := make(chan int, 1)
	go func() {
		c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "PostToolUse"}, cfg)
		done <- c
	}()
	select {
	case c := <-done:
		if c != 0 {
			t.Fatal("고아가 wake 를 반환했다:", c)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("long-poll 이 취소되지 않았다")
	}
}

// 7: 시작 시점 ppid 가 1 이어도 값이 같으면 종료하지 않는다.
func TestWatchParentPID1Stable(t *testing.T) {
	orig := getppid
	defer func() { getppid = orig }()
	getppid = func() int { return 1 }
	if !watchParent()() {
		t.Fatal("ppid 1 로 시작했는데 종료로 판정")
	}
}

// 5: ppid 는 wait 진입 즉시 기록한다. 상태 대기 중에 부모가 바뀌어도 루프 진입 전에 종료한다.
func TestWaitRecordsPPIDBeforeStateWait(t *testing.T) {
	oldPoll, oldState := keyRetryPoll, stateWait
	keyRetryPoll, stateWait = 20*time.Millisecond, 3*time.Second
	defer func() { keyRetryPoll, stateWait = oldPoll, oldState }()
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { t.Error("고아 대기자가 서버를 호출했다") })
	tp := eligibleEnv(t)
	statePath, _ := client.StatePath(cfg.DataDir, sid)
	saved, _ := os.ReadFile(statePath)
	os.Remove(statePath)
	var changed atomic.Bool
	orig := getppid
	defer func() { getppid = orig }()
	getppid = func() int {
		if changed.Load() {
			return 1
		}
		return 4242
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		changed.Store(true) // 부모가 바뀐 뒤에 등록이 끝난다
		client.WriteFile0600(statePath, saved)
	}()
	if c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "SessionStart"}, cfg); c != 0 {
		t.Fatal(c)
	}
}
