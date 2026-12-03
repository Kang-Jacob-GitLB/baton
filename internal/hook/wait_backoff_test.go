package hook

import (
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWaitBacksOffOnFastNoWake(t *testing.T) {
	oldBase, oldMax, oldFast := backoffBase, backoffMax, fastReturn
	backoffBase, backoffMax, fastReturn = 40*time.Millisecond, 200*time.Millisecond, time.Second
	defer func() { backoffBase, backoffMax, fastReturn = oldBase, oldMax, oldFast }()
	var n atomic.Int32
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) >= 6 {
			w.Write([]byte(`{"wake":true,"cursor":1,"count":1}`))
			return
		}
		w.Write([]byte(`{"wake":false,"cursor":0}`))
	})
	tp := eligibleEnv(t)
	markIdle(cfg, sid)
	start := time.Now()
	c, _, _ := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "PostToolUse"}, cfg)
	if c != 2 {
		t.Fatal(c)
	}
	// 5번의 즉시 wake:false 사이에 40+80+160+200+200ms 이상 쉬어야 한다.
	if el := time.Since(start); el < 600*time.Millisecond {
		t.Fatalf("백오프 없이 바쁘게 돌았다: %v", el)
	}
}

func TestWaitResetsBackoffAfterNormalPoll(t *testing.T) {
	oldBase, oldMax, oldFast := backoffBase, backoffMax, fastReturn
	backoffBase, backoffMax, fastReturn = 300*time.Millisecond, time.Second, 50*time.Millisecond
	defer func() { backoffBase, backoffMax, fastReturn = oldBase, oldMax, oldFast }()
	var n atomic.Int32
	var mu sync.Mutex
	var at []time.Time
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		at = append(at, time.Now())
		mu.Unlock()
		switch n.Add(1) {
		case 1: // 즉시 반환 → 300ms 쉬고 백오프는 600ms 로 증가
			w.Write([]byte(`{"wake":false,"cursor":0}`))
		case 2: // 정상 long-poll(느림) → 리셋
			time.Sleep(80 * time.Millisecond)
			w.Write([]byte(`{"wake":false,"cursor":0}`))
		case 3: // 즉시 반환 → 리셋됐다면 300ms 만 쉰다
			w.Write([]byte(`{"wake":false,"cursor":0}`))
		default:
			w.Write([]byte(`{"wake":true,"cursor":1,"count":1}`))
		}
	})
	tp := eligibleEnv(t)
	markIdle(cfg, sid)
	runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "PostToolUse"}, cfg)
	mu.Lock()
	defer mu.Unlock()
	if len(at) < 4 {
		t.Fatal("요청 수", len(at))
	}
	// 3번째와 4번째 요청 간격: 리셋됐다면 약 300ms, 안 됐다면 600ms 이상.
	if gap := at[3].Sub(at[2]); gap > 500*time.Millisecond {
		t.Fatalf("백오프가 리셋되지 않았다: %v", gap)
	}
}
