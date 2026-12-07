package hook

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"baton/internal/client"
)

// /clear 인계 대기(SessionEnd 와 SessionStart 의 순서는 보장되지 않는다). 테스트에서 줄인다.
var (
	carryWait = 2 * time.Second
	carryPoll = 100 * time.Millisecond
)

const msgCarryFailed = "baton: 이 대화는 baton 에 다시 등록되지 않았다. /baton:join 으로 등록하라."

const msgTokenInvalid = "baton 토큰이 서버에서 거부됐다(재가입·재발급으로 폐기됐을 수 있다). /baton:token 으로 새 토큰을 넣어라."

// tokenCheckTimeout 은 미등록 세션의 토큰 확인(GET /v1/directory) 한도다. 세션 시작을 이보다 오래 붙잡지 않는다.
const tokenCheckTimeout = 2 * time.Second

const msgLegacyState = "baton: 이 세션은 예전 자동 등록 상태라 메시지가 꺼져 있다. 쓰려면 /baton:join 으로 등록하라."

// sessionStart 는 CA 확인·설치 안내(systemMessage)와 join 한 세션의 재등록을 합쳐 JSON 한 개로 낸다(DIST 7.4).
// join 하지 않은 세션은 seen 기록만 남기고 서버에 등록하지 않는다.
func sessionStart(in Input, stdout io.Writer, cfg client.Config) int {
	if !client.ValidSID(in.SessionID) || cfg.DataDir == "" {
		return 0
	}
	// -p·SDK 세션은 등록하지 않는다(대기자와 같은 적격성 기준).
	if !eligible(in) {
		return 0
	}
	begin := time.Now()
	// 이 Claude 프로세스가 지금 돌리는 대화를 남긴다. 옛 sid 의 대기자가 낡았음을 알고 끝나게 하고,
	// /clear 가 직전 sid 를 알아내는 근거도 된다(덮어쓰기 전에 직전 값을 읽는다).
	prevCur := ""
	if pid, ok := envParentPID(); ok {
		prevCur, _ = client.LoadCurrent(cfg.DataDir, pid)
		_ = client.SaveCurrent(cfg.DataDir, pid, in.SessionID)
	}
	// join 도구가 cwd 를 알 수 있도록 네트워크 없이 남긴다.
	_ = client.SaveSeen(cfg.DataDir, in.SessionID, client.Seen{CWD: in.CWD, TranscriptPath: in.TranscriptPath, Source: in.Source})
	out := map[string]any{}
	// 표식은 환경 변수 경로여도 항상 소비해 다음 session-start 에서 안내가 되풀이되지 않게 한다.
	marked := consumeJustInstalled(cfg.DataDir)
	if marked || os.Getenv("BATON_JUST_INSTALLED") == "1" {
		out["systemMessage"] = msgJustInstalled
	}
	touchUsedAndGC(cfg)
	client.GCStale(cfg.DataDir, time.Now())
	caCtx, caCancel := timeoutCtx(4 * time.Second)
	caMsg := checkCA(caCtx, cfg)
	caCancel()
	if caMsg != "" {
		out["systemMessage"] = caMsg
	} else {
		prev, oldSID, ok, note := decideRejoin(in, cfg, prevCur)
		if note != "" {
			if m, _ := out["systemMessage"].(string); m != "" {
				note = m + "\n" + note
			}
			out["systemMessage"] = note
		}
		rejected := false
		if ok {
			var hso map[string]any
			var registered bool
			hso, registered, rejected = register(in, cfg, begin, prev, oldSID)
			if hso != nil {
				out["hookSpecificOutput"] = hso
			}
			if !registered && oldSID != "" {
				// 인계 기록을 소비했는데 등록이 안 됐다(429 포함). 조용히 미등록으로 남기지 않는다.
				// 옛 세션이 서버에 유령으로 남지 않도록 인계 기록을 되살려 다음 SessionStart 의 정리가 끝내게 한다.
				pid, _ := envParentPID()
				c := client.Carry{OldSID: oldSID, Key: prev, At: time.Now()}
				if in.TranscriptPath != "" {
					c.TranscriptDir = filepath.Dir(in.TranscriptPath)
				}
				_ = client.SaveCarry(cfg.DataDir, pid, c)
				msg := msgCarryFailed
				if m, _ := out["systemMessage"].(string); m != "" {
					msg = m + "\n" + msg
				}
				out["systemMessage"] = msg
			}
		} else {
			// 등록하지 않는 세션은 서버를 부르지 않던 자리다. 토큰이 폐기됐는지만 가볍게 한 번 본다.
			// compact 는 같은 대화의 중간이라 건너뛰고, 그 밖에는 결과를 tokenCheckTTL 동안 DATA 에 캐시한다.
			if in.Source != "compact" {
				rejected = tokenRejectedCached(cfg, time.Now())
			}
		}
		if rejected {
			msg := msgTokenInvalid
			if m, _ := out["systemMessage"].(string); m != "" {
				msg = m + "\n" + msg
			}
			out["systemMessage"] = msg
		}
	}
	if len(out) > 0 {
		writeJSON(stdout, out)
	}
	endStaleCarries(cfg, begin)
	return 0
}

// tokenRejected 는 GET /v1/directory 로 토큰이 서버에서 401 로 거부되는지만 본다(등록 없이 토큰만 확인).
// 서버 불통·시간 초과·5xx·CA 오류·토큰 미설정은 모두 false 다(토큰 문제로 오인시키지 않는다).
func tokenRejected(cfg client.Config) bool {
	cl, err := client.New(cfg)
	if err != nil {
		return false
	}
	ctx, cancel := timeoutCtx(tokenCheckTimeout)
	defer cancel()
	return isUnauthorized(cl.Do(ctx, "GET", "/v1/directory", "", nil, nil))
}

// tokenCheckTTL 은 미가입 세션의 토큰 확인 결과를 재사용하는 시간이다.
const tokenCheckTTL = 5 * time.Minute

// tokenRejectedCached 는 tokenRejected 결과를 DATA/token-check 에 "<epoch> <0|1> <토큰 지문>" 으로 남겨 TTL 안에서 재사용한다.
// 토큰이 바뀌면(지문이 다르면) 다시 확인한다.
func tokenRejectedCached(cfg client.Config, now time.Time) bool {
	p := filepath.Join(cfg.DataDir, "token-check")
	fp := client.TokenFP(cfg.Token)
	if b, err := os.ReadFile(p); err == nil {
		var epoch int64
		var rej int
		var gotFP string
		if n, _ := fmt.Sscanf(string(b), "%d %d %s", &epoch, &rej, &gotFP); n == 3 && gotFP == fp && now.Sub(time.Unix(epoch, 0)) < tokenCheckTTL && now.After(time.Unix(epoch, 0)) {
			return rej == 1
		}
	}
	rejected := tokenRejected(cfg)
	v := 0
	if rejected {
		v = 1
	}
	_ = client.WriteFile0600(p, []byte(fmt.Sprintf("%d %d %s\n", now.Unix(), v, fp)))
	return rejected
}

func isUnauthorized(err error) bool {
	var ae *client.APIError
	return errors.As(err, &ae) && ae.Status == 401
}

// endStaleCarries 는 아무도 소비하지 않은 인계 기록의 옛 대화를 서버에서 끝낸다(최선 노력, 오류 무시).
// 인계가 실패한 옛 세션은 서버에 24시간 유령으로 남기 때문이다. 훅 예산 안에서 최대 세 건만 처리한다.
func endStaleCarries(cfg client.Config, begin time.Time) {
	if time.Since(begin) > 6*time.Second {
		return
	}
	stale := client.TakeStaleCarries(cfg.DataDir, time.Now(), 3)
	if len(stale) == 0 {
		return
	}
	cl, err := client.New(cfg)
	if err != nil {
		return
	}
	for _, c := range stale {
		if c.Key == "" {
			continue
		}
		// 그사이 옛 대화가 resume 으로 되살아났으면(join 기록이 있고 상태 파일이 인계 기록보다 새롭다) 끊지 않는다.
		if client.IsJoined(cfg.DataDir, c.OldSID) {
			if mt, ok := client.StateModTime(cfg.DataDir, c.OldSID); ok && mt.After(c.At) {
				continue
			}
		}
		ctx, cancel := timeoutCtx(2 * time.Second)
		_ = cl.Do(ctx, "POST", "/v1/sessions/end", c.Key, nil, nil)
		cancel()
	}
}

// decideRejoin 은 이 SessionStart 에서 재등록할지 정한다.
// join 기록이 있는 같은 대화(resume·continue·compact·/restart)만 등록한다. fork 와 새 대화는 등록하지 않는다.
// /clear 는 sid 가 바뀌므로 인계 기록(carry)으로 옛 대화의 join 을 잇는다. 이때 oldSID 는 옮겨 올 옛 sid 다.
// 옛 자동 등록 상태 파일만 있으면 안내(note)를 내고 그 파일을 지운다.
// prevCur 는 같은 Claude 프로세스(current/<pid>)의 직전 sid 다. /clear 에서 이게 있으면 carry 를 기다리지 않고
// 그 sid 가 join 상태일 때만 바로 잇는다(미등록이면 기다림 없이 끝). 모르면(빈 값) carry 폴링으로 폴백한다.
func decideRejoin(in Input, cfg client.Config, prevCur string) (prev, oldSID string, ok bool, note string) {
	if in.Source == "fork" {
		return "", "", false, ""
	}
	if client.IsJoined(cfg.DataDir, in.SessionID) {
		if st, err := client.LoadState(cfg.DataDir, in.SessionID); err == nil {
			prev = st.SessionKey
		}
		return prev, "", true, ""
	}
	if in.Source == "clear" && prevCur != "" && prevCur != in.SessionID {
		if !client.IsJoined(cfg.DataDir, prevCur) || !sameTranscriptDir(cfg, prevCur, in) {
			return "", "", false, ""
		}
		if pid, ok := envParentPID(); ok {
			client.TakeCarry(cfg.DataDir, pid, "", time.Now()) // 이미 써 둔 인계 기록은 필요 없다.
		}
		if st, err := client.LoadState(cfg.DataDir, prevCur); err == nil {
			prev = st.SessionKey
		}
		return prev, prevCur, true, ""
	}
	if in.Source == "clear" {
		c, found := waitCarry(in, cfg)
		if !found {
			return "", "", false, ""
		}
		if st, err := client.LoadState(cfg.DataDir, c.OldSID); err == nil {
			prev = st.SessionKey
		}
		return prev, c.OldSID, true, ""
	}
	if _, err := client.LoadState(cfg.DataDir, in.SessionID); err == nil {
		endLegacy(cfg, in.SessionID)
		if p, perr := client.StatePath(cfg.DataDir, in.SessionID); perr == nil {
			_ = os.Remove(p)
		}
		return "", "", false, msgLegacyState
	}
	return "", "", false, ""
}

// sameTranscriptDir 는 prevSID 대화의 transcript 디렉터리가 새 세션의 것과 같은지 본다.
// /clear 는 같은 프로젝트에서 일어나므로, 다르면 pid 가 재사용된 다른 Claude 로 보고 인계하지 않는다.
func sameTranscriptDir(cfg client.Config, prevSID string, in Input) bool {
	seen, err := client.LoadSeen(cfg.DataDir, prevSID)
	if err != nil || seen.TranscriptPath == "" || in.TranscriptPath == "" {
		return false
	}
	return filepath.Dir(seen.TranscriptPath) == filepath.Dir(in.TranscriptPath)
}

// endLegacy 는 옛 자동 등록 상태의 키로 서버 등록을 끝낸다(최선 노력, 403·410 등 오류는 무시).
func endLegacy(cfg client.Config, sid string) {
	st, err := client.LoadState(cfg.DataDir, sid)
	if err != nil {
		return
	}
	cl, err := client.New(cfg)
	if err != nil {
		return
	}
	ctx, cancel := timeoutCtx(2 * time.Second)
	defer cancel()
	_ = cl.Do(ctx, "POST", "/v1/sessions/end", st.SessionKey, nil, nil)
}

// waitCarry 는 /clear 인계 기록을 최대 carryWait 동안 기다려 소비한다.
func waitCarry(in Input, cfg client.Config) (client.Carry, bool) {
	// join 기록이 하나도 없으면 인계 기록이 있을 수 없다(SessionEnd 는 join 한 세션만 남긴다).
	if !client.AnyJoined(cfg.DataDir) {
		return client.Carry{}, false
	}
	pid, _ := envParentPID()
	dir := ""
	if in.TranscriptPath != "" {
		dir = filepath.Dir(in.TranscriptPath)
	}
	for deadline := time.Now().Add(carryWait); ; {
		if c, ok := client.TakeCarry(cfg.DataDir, pid, dir, time.Now()); ok {
			return c, true
		}
		if !time.Now().Before(deadline) {
			return client.Carry{}, false
		}
		time.Sleep(carryPoll)
	}
}

// register 는 서버에 세션을 등록하고 상태 파일·join 기록을 쓴 뒤 hookSpecificOutput 과 등록 성공 여부를 돌려준다.
// 실패하면 출력은 nil(fail-open)이거나 429 안내문이고 성공 여부는 false 다. 429 도 등록이 안 된 것이다.
// prev 는 prev_session_key 로 싣는다(크래시 후 resume 에서 옛 세션이 좀비 #1 로 남는 것을 막는다).
// oldSID 가 있으면(/clear 인계) 등록이 끝난 뒤 옛 sid 의 기록을 지워 두 대화가 키 하나를 나눠 갖지 않게 한다.
// 세 번째 값은 서버가 토큰을 401 로 거부했는지다(호출부가 /baton:token 안내를 낸다).
func register(in Input, cfg client.Config, begin time.Time, prev, oldSID string) (map[string]any, bool, bool) {
	cl, err := client.New(cfg)
	if err != nil {
		return nil, false, false
	}
	// 전체 예산 10초: git 조회는 각 1초, register 는 남은 시간 안에서 최대 6초.
	budget := 10*time.Second - time.Since(begin) - 500*time.Millisecond
	if budget > 6*time.Second {
		budget = 6 * time.Second
	}
	if budget <= 0 {
		return nil, false, false
	}
	ctx, cancel := timeoutCtx(budget)
	defer cancel()
	resp, err := client.Register(ctx, cl, in.SessionID, in.CWD, in.Source, prev)
	if err != nil {
		var ae *client.APIError
		if errors.As(err, &ae) && ae.Status == 429 {
			msg := "baton: 서버가 요청 빈도를 제한했다(rate_limited). 이 세션은 메시지가 꺼져 있다. 잠시 뒤 /baton:join 으로 다시 등록하라."
			if ae.Code == "too_many_sessions" {
				msg = "baton: 세션 상한(16)에 걸려 이 세션은 메시지가 꺼져 있다. 관리자에게 알리거나 다른 세션을 종료한 뒤 /baton:join 으로 다시 등록하라."
			}
			return map[string]any{"hookEventName": "SessionStart", "additionalContext": msg}, false, false
		}
		return nil, false, isUnauthorized(err) // fail-open
	}
	if err := client.SaveState(cfg.DataDir, in.SessionID, client.SessionState{
		Name: resp.Name, SessionKey: resp.SessionKey, Server: cfg.ServerURL, TokenFP: client.TokenFP(cfg.Token),
	}); err != nil {
		return nil, false, false
	}
	if err := client.SetJoined(cfg.DataDir, in.SessionID); err != nil {
		return nil, false, false
	}
	// 이 대화가 되살아났으니 같은 대화·같은 키를 가리키는 인계 기록은 낡았다(60초 뒤 /end 로 이 키를 끊지 않게).
	client.DropCarries(cfg.DataDir, in.SessionID, resp.SessionKey)
	if oldSID != "" && oldSID != in.SessionID {
		client.RemoveSession(cfg.DataDir, oldSID)
		_ = os.Remove(idlePath(cfg, oldSID))
		// 옛 대화의 SessionEnd 가 방금 인계 기록을 썼을 수 있다. join 기록을 지운 뒤에 한 번 더 지운다.
		client.DropCarries(cfg.DataDir, oldSID, "")
	}
	// compact 는 턴 중간에 일어나므로 유휴 표식을 만들지 않는다.
	if in.Source != "compact" {
		markIdle(cfg, in.SessionID)
	}
	return map[string]any{
		"hookEventName": "SessionStart",
		"additionalContext": "baton: 이 세션 이름 " + resp.Name + ", session_ref " + in.SessionID +
			". baton 도구는 session_ref 인자로 이 값을 쓴다.",
	}, true, false
}

// sessionEnd 는 join 한 세션의 서버 등록만 끝낸다. join 기록은 남겨 재개 때 자동 재등록한다.
// reason=clear 면 인계 기록만 남기고 /end 는 보내지 않는다. SessionStart(clear)의 재등록(prev 키)이
// 이 /end 보다 먼저 서버에 닿으면 되살린 세션이 바로 끝나기 때문이다. 이어받는 대화가 없으면 서버 sweep 이 정리한다.
func sessionEnd(in Input, cfg client.Config) int {
	if !client.ValidSID(in.SessionID) || cfg.DataDir == "" {
		return 0
	}
	if !eligible(in) {
		return 0
	}
	_ = os.Remove(mailturnPath(cfg, in.SessionID))
	if !client.IsJoined(cfg.DataDir, in.SessionID) {
		return 0
	}
	if in.Reason == "clear" {
		pid, _ := envParentPID()
		c := client.Carry{OldSID: in.SessionID, At: time.Now()}
		if st, err := client.LoadState(cfg.DataDir, in.SessionID); err == nil {
			c.Key = st.SessionKey
		}
		if in.TranscriptPath != "" {
			c.TranscriptDir = filepath.Dir(in.TranscriptPath)
		}
		_ = client.SaveCarry(cfg.DataDir, pid, c)
		// 쓰는 사이 SessionStart 가 인계를 끝내 이 대화의 join 기록을 지웠다면 인계 기록은 낡았다.
		if !client.IsJoined(cfg.DataDir, in.SessionID) {
			client.DropCarries(cfg.DataDir, in.SessionID, "")
		}
		return 0
	}
	st, err := client.LoadState(cfg.DataDir, in.SessionID)
	if err != nil {
		return 0
	}
	// 우리가 끝냈다는 표식을 먼저 남긴다. 재개 때 재등록이 실패해도 prompt 가 410 을 복구 경로로 본다.
	st.EndedBySelf = true
	_ = client.SaveState(cfg.DataDir, in.SessionID, st)
	cl, err := client.New(cfg)
	if err != nil {
		return 0
	}
	ctx, cancel := timeoutCtx(4 * time.Second)
	defer cancel()
	_ = cl.Do(ctx, "POST", "/v1/sessions/end", st.SessionKey, nil, nil)
	return 0
}
