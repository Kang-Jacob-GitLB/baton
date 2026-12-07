package hook

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"baton/internal/client"
)

// 테스트에서 줄일 수 있도록 변수로 둔다.
var (
	pollDeadline      = 360 * time.Second // 클라이언트 long-poll 데드라인(서버 최대 300초)
	backoffBase       = time.Second
	backoffMax        = 60 * time.Second
	parentPoll        = time.Second            // 부모 생존 확인 주기
	idleWaitPoll      = 500 * time.Millisecond // wake 후 유휴 표식을 기다리는 간격
	keyRetryWindow    = 20 * time.Second       // 403·410 후 새 키를 기다리는 최대 시간
	keyRetryEvery     = 2 * time.Second        // 403·410 창 안에서 같은 키로 재시도하는 간격
	idleTranscriptAge = 120 * time.Second      // transcript 가 이만큼 조용하면 Stop 이 없어도 유휴로 본다
	keyRetryPoll      = 500 * time.Millisecond
	stateWait         = 20 * time.Second // SessionStart 대기자가 상태 파일을 기다리는 최대 시간
	fastReturn        = time.Second      // 이보다 빨리 돌아온 wake:false 는 서버가 즉시 끝낸 것으로 보고 쉰다
)

// transcriptEligible 은 transcript_path 가 ~/.claude/projects 아래인지 본다(-p·SDK 세션 제외).
func transcriptEligible(p string) bool {
	if p == "" {
		return false
	}
	base := os.Getenv("CLAUDE_CONFIG_DIR")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		base = filepath.Join(home, ".claude")
	}
	root := filepath.Join(filepath.Clean(base), "projects") + string(filepath.Separator)
	return pathHasPrefix(filepath.Clean(p), root, runtime.GOOS == "windows")
}

// pathHasPrefix 는 경로 접두 비교다. fold 면 대소문자를 무시한다(Windows).
func pathHasPrefix(p, prefix string, fold bool) bool {
	if !fold {
		return strings.HasPrefix(p, prefix)
	}
	return len(p) >= len(prefix) && strings.EqualFold(p[:len(prefix)], prefix)
}

// eligible 은 이 세션에서 baton 훅이 동작해도 되는지 본다.
// CLAUDE_CODE_ENTRYPOINT 가 sdk 로 시작하면(-p 는 sdk-cli 등) 동작하지 않는다.
// 값이 없으면(구버전) transcript 위치로 판정하고, 그 밖의 값(cli, IDE 확장 등)은 적격이다.
func eligible(in Input) bool {
	ep := os.Getenv("CLAUDE_CODE_ENTRYPOINT")
	switch {
	case ep == "":
		return transcriptEligible(in.TranscriptPath)
	case strings.HasPrefix(ep, "sdk"):
		return false
	}
	return true // cli, IDE 확장 등 그 밖의 값은 적격이다.
}

// waitState 는 대기자가 쓸 상태 파일이 준비될 때까지 기다린다. 준비되지 않으면 false.
// SessionStart 에서는 등록 훅(session-start)과 이 대기자가 동시에 뜬다. 등록이 상태 파일을 쓰기 전의
// 옛 파일(resume·크래시 후 재시작의 이전 키)을 쓰지 않도록, 이 프로세스가 시작된 뒤에 쓰인 파일만 인정하고
// 최대 stateWait 동안 갱신을 기다린다. 끝내 갱신되지 않으면 있는 파일을 그대로 쓴다(이후 403·410 재시도가 보완).
func waitState(cfg client.Config, in Input, started time.Time) bool {
	// join 하지 않은 세션은 기다리지 않는다. SessionStart 대기자는 같은 대화의 재개(resume·compact)와
	// /clear(인계로 join 이 이어질 수 있다)만 상태 파일을 기다린다. 새 대화(startup)와 fork 는 바로 끝난다.
	isStart := in.HookEventName == "SessionStart"
	joined := client.IsJoined(cfg.DataDir, in.SessionID)
	if isStart {
		if in.Source == "startup" || in.Source == "fork" || (in.Source != "clear" && !joined) {
			return false
		}
	} else if !joined {
		return false
	}
	fresh := func() (exists, ok bool) {
		if !client.IsJoined(cfg.DataDir, in.SessionID) {
			return false, false
		}
		p, err := client.StatePath(cfg.DataDir, in.SessionID)
		if err != nil {
			return false, false
		}
		fi, err := os.Stat(p)
		if err != nil {
			return false, false
		}
		if _, err := client.LoadState(cfg.DataDir, in.SessionID); err != nil {
			return false, false
		}
		return true, !isStart || !fi.ModTime().Before(started)
	}
	exists, ok := fresh()
	if ok {
		return true
	}
	if !isStart {
		return false
	}
	for deadline := time.Now().Add(stateWait); time.Now().Before(deadline); {
		time.Sleep(keyRetryPoll)
		if exists, ok = fresh(); ok {
			return true
		}
	}
	return exists
}

// superseded 는 같은 Claude 프로세스가 이 sid 가 아닌 다른 대화로 넘어갔는지 본다(current/<BATON_PARENT_PID>).
// 인계가 실패해도 옛 sid 의 대기자가 새 대화를 깨우지 못하게 한다. pid 를 모르거나 기록이 없으면 false(기존 동작).
func superseded(cfg client.Config, sid string) bool {
	pid, ok := envParentPID()
	if !ok {
		return false
	}
	cur, ok := client.LoadCurrent(cfg.DataDir, pid)
	return ok && cur != sid
}

// wakeTarget 은 지금 받은 wake 로 깨울 대화를 정한다.
// 이 대화가 join 상태고 같은 Claude 가 다른 대화로 넘어가지 않았으면 이 대화다.
// /clear 인계로 이 sid 의 join 이 끝났고 같은 Claude 프로세스(current/<pid>)의 새 대화가 join 상태면 새 대화다.
// 서버는 wake 를 이미 소비해 wake_cursor 를 올렸으므로, 버리면 알림이 유실된다. 그 밖에는 (빈 값, false)다.
func wakeTarget(cfg client.Config, in Input) (string, bool) {
	if client.IsJoined(cfg.DataDir, in.SessionID) {
		if superseded(cfg, in.SessionID) {
			return "", false
		}
		return in.SessionID, true
	}
	pid, ok := envParentPID()
	if !ok {
		return "", false
	}
	cur, ok := client.LoadCurrent(cfg.DataDir, pid)
	if !ok || cur == in.SessionID || !client.IsJoined(cfg.DataDir, cur) {
		return "", false
	}
	return cur, true
}

func wait(in Input, stderr io.Writer, cfg client.Config) int {
	// 부모 PID 는 들어오자마자 기록한다(상태 대기·잠금 획득 중에 부모가 바뀌어도 알아채도록).
	parentAlive := watchParent()
	started := time.Now()
	if !client.ValidSID(in.SessionID) || cfg.DataDir == "" || cfg.Token == "" {
		return 0
	}
	if cfg.WakeMode != "" && cfg.WakeMode != "hook" {
		return 0
	}
	if !eligible(in) {
		return 0
	}
	if !waitState(cfg, in, started) {
		return 0
	}
	cl, err := client.New(cfg)
	if err != nil {
		return 0
	}
	// 유휴 표식은 잠금보다 먼저 만든다(PostToolUse 대기자가 잠금을 쥐고 있어도 Stop 은 표식을 남긴다).
	if in.HookEventName == "Stop" {
		markIdle(cfg, in.SessionID)
	}

	lockPath := filepath.Join(cfg.DataDir, "wait", in.SessionID+".lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return 0
	}
	lf, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return 0
	}
	defer lf.Close()
	if ok, err := tryLock(lf); err != nil || !ok {
		return 0
	}
	defer unlock(lf)
	// 진단용: PID 와 시작 시각.
	_ = lf.Truncate(0)
	_, _ = lf.WriteAt([]byte(fmt.Sprintf("pid=%d started=%s event=%s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339), in.HookEventName)), 0)

	// 부모 감시는 고루틴으로 돌려 진행 중인 long-poll 도 취소한다(고아가 wake 를 가져가지 않게).
	// 고루틴이 끝난 뒤에 반환한다(전역 테스트 변수를 건드리는 경합 방지). defer 는 LIFO 라 stop 이 먼저 돈다.
	var wg sync.WaitGroup
	defer wg.Wait()
	root, stop := context.WithCancel(context.Background())
	defer stop()
	poll := parentPoll
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(poll)
		defer t.Stop()
		for {
			select {
			case <-root.Done():
				return
			case <-t.C:
				if !parentAlive() {
					stop()
					return
				}
			}
		}
	}()

	// 선반입(DIST 8.2): 형제 버전의 본 바이너리를 미리 받아 둔다. 출력은 없고 대기와 무관하게 돈다.
	if cfg.RootDir != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			prefetchLoop(root, cfg)
		}()
	}

	st, err := client.LoadState(cfg.DataDir, in.SessionID)
	if err != nil {
		return 0
	}
	// 상태 파일은 읽기만 한다(register 가 쓴 값을 옛 키로 덮어쓰지 않는다). 서버는 cursor 를 무시한다.
	key, cursor := st.SessionKey, st.Cursor
	backoff := backoffBase
	var authFailSince time.Time
	if !parentAlive() {
		return 0
	}
	for {
		if root.Err() != nil {
			return 0
		}
		// /clear 인계·leave 로 이 대화의 join 이 사라졌으면 같은 키를 붙들고 있지 않는다.
		if !client.IsJoined(cfg.DataDir, in.SessionID) || superseded(cfg, in.SessionID) {
			return 0
		}
		ctx, cancel := context.WithTimeout(root, pollDeadline)
		began := time.Now()
		var resp struct {
			Wake   bool  `json:"wake"`
			Cursor int64 `json:"cursor"`
			Count  int   `json:"count"`
		}
		err = cl.Do(ctx, "GET", fmt.Sprintf("/v1/wait?cursor=%d", cursor), key, nil, &resp)
		cancel()
		if root.Err() != nil {
			return 0
		}
		if err != nil {
			var ae *client.APIError
			if errors.As(err, &ae) {
				switch ae.Status {
				case 401:
					return 0 // 토큰 회수
				case 403, 410:
					// 옛 키로 시작한 대기자(SessionStart 이외의 이벤트가 resume 직전 키를 읽은 경우 등)는 410 을 받고
					// 새 키는 몇 초 뒤 저장된다. /clear 처럼 같은 키가 되살아나는 경우도 있다. 첫 실패부터 keyRetryWindow 동안은 상태 파일을 다시 읽어
					// 새 키가 나오면 즉시, 아니면 keyRetryEvery 간격으로 같은 키로 재시도한다. 창이 지나면 종료.
					// leave·410 정리로 join 기록이 없어졌으면 새 키를 기다릴 이유가 없다.
					if !client.IsJoined(cfg.DataDir, in.SessionID) {
						return 0
					}
					if authFailSince.IsZero() {
						authFailSince = time.Now()
					}
					if time.Since(authFailSince) > keyRetryWindow {
						return 0
					}
					for until := time.Now().Add(keyRetryEvery); time.Now().Before(until); {
						if cur, lerr := client.LoadState(cfg.DataDir, in.SessionID); lerr == nil && cur.SessionKey != key {
							key = cur.SessionKey
							break
						}
						select {
						case <-time.After(keyRetryPoll):
						case <-root.Done():
							return 0
						}
					}
					continue
				}
			}
			select {
			case <-time.After(backoff):
			case <-root.Done():
				return 0
			}
			if backoff *= 2; backoff > backoffMax {
				backoff = backoffMax
			}
			continue
		}
		authFailSince = time.Time{}
		if resp.Cursor > cursor {
			cursor = resp.Cursor
		}
		if !resp.Wake {
			// 즉시 끝난 wake:false(superseded 등)가 이어지면 바쁜 루프가 되므로 백오프한다.
			// 정상 long-poll 시간 초과면 리셋한다.
			if time.Since(began) < fastReturn {
				select {
				case <-time.After(backoff):
				case <-root.Done():
					return 0
				}
				if backoff *= 2; backoff > backoffMax {
					backoff = backoffMax
				}
			} else {
				backoff = backoffBase
			}
			continue
		}
		backoff = backoffBase
		// 모든 wake 는 메시지 턴이어야 한다. 사람 턴 도중(유휴 표식 없음)이면 Stop 이 표식을 만들 때까지
		// 부모 생존을 확인하며 기다린다(알림이 늦어질 뿐 가드 없는 wake 는 없다).
		// Stop 없이 중단(Esc)된 턴을 위해, transcript 가 idleTranscriptAge 동안 조용하면 유휴로 본다.
		// 쓰기가 없는 긴 사람 턴(긴 Bash 실행 등)도 유휴로 오판될 수 있지만, 그 경우 사람 턴의 도구가
		// 막히는 쪽으로만 틀리므로 허용한다.
		// 깨울 대화는 기다리는 사이 바뀔 수 있다(/clear 인계). 매 바퀴 다시 정한다.
		var target string
		for {
			var ok bool
			if target, ok = wakeTarget(cfg, in); !ok {
				return 0
			}
			if _, err := os.Stat(idlePath(cfg, target)); err == nil {
				break
			}
			// transcript 는 이 대기자의 대화 것이라 인계된 새 대화에는 쓰지 않는다.
			if target == in.SessionID {
				if fi, err := os.Stat(in.TranscriptPath); err == nil && time.Since(fi.ModTime()) >= idleTranscriptAge {
					break
				}
			}
			select {
			case <-time.After(idleWaitPoll):
			case <-root.Done():
				return 0
			}
		}
		// 기다리는 사이 인계·leave 로 join 이 사라졌으면 깨우지 않는다(새 대화의 메시지를 가로채지 않는다).
		if t, ok := wakeTarget(cfg, in); !ok || t != target {
			return 0
		}
		_ = client.WriteFile0600(mailturnPath(cfg, target), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"))
		fmt.Fprintln(stderr, WakeHint)
		return 2
	}
}
