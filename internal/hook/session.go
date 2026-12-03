package hook

import (
	"errors"
	"io"
	"os"
	"time"

	"baton/internal/client"
	"baton/internal/naming"
)

// sessionStart 는 CA 확인·설치 안내(systemMessage)와 세션 등록을 합쳐 JSON 한 개로 낸다(DIST 7.4).
func sessionStart(in Input, stdout io.Writer, cfg client.Config) int {
	if !client.ValidSID(in.SessionID) || cfg.DataDir == "" {
		return 0
	}
	// -p·SDK 세션은 등록하지 않는다(대기자와 같은 적격성 기준).
	if !eligible(in) {
		return 0
	}
	begin := time.Now()
	out := map[string]any{}
	if os.Getenv("BATON_JUST_INSTALLED") == "1" {
		out["systemMessage"] = msgJustInstalled
	}
	touchUsedAndGC(cfg)
	caCtx, caCancel := timeoutCtx(4 * time.Second)
	caMsg := checkCA(caCtx, cfg)
	caCancel()
	if caMsg != "" {
		out["systemMessage"] = caMsg
	} else if hso := register(in, cfg, begin); hso != nil {
		out["hookSpecificOutput"] = hso
	}
	if len(out) > 0 {
		writeJSON(stdout, out)
	}
	return 0
}

// register 는 서버에 세션을 등록하고 상태 파일을 쓴 뒤 hookSpecificOutput 을 돌려준다. 실패하면 nil(fail-open).
func register(in Input, cfg client.Config, begin time.Time) map[string]any {
	cl, err := client.New(cfg)
	if err != nil {
		return nil
	}
	key, name := naming.Project(in.CWD)
	req := map[string]any{
		"claude_session_id": in.SessionID,
		"host":              naming.ShortHost(),
		"project_key":       key,
		"project_name":      name,
		"source":            in.Source,
	}
	// 같은 session_id 의 상태 파일이 있으면 source 와 무관하게 그 session_key 를 prev_session_key 로 싣는다.
	// 서버는 살아 있는 세션을 claude_session_id 만으로는 재키하지 않고 prev 키가 맞을 때만 재키한다.
	// (크래시 후 resume 에서 옛 세션이 좀비 #1 로 남는 것을 막는다. 키를 가졌다는 증명이라 보안 의도도 지킨다.)
	if prev, err := client.LoadState(cfg.DataDir, in.SessionID); err == nil {
		req["prev_session_key"] = prev.SessionKey
	}
	var resp struct {
		Name       string `json:"name"`
		SessionKey string `json:"session_key"`
	}
	// 전체 예산 10초: git 조회는 각 1초, register 는 남은 시간 안에서 최대 6초.
	budget := 10*time.Second - time.Since(begin) - 500*time.Millisecond
	if budget > 6*time.Second {
		budget = 6 * time.Second
	}
	if budget <= 0 {
		return nil
	}
	ctx, cancel := timeoutCtx(budget)
	defer cancel()
	if err := cl.Do(ctx, "POST", "/v1/sessions/register", "", req, &resp); err != nil || resp.SessionKey == "" {
		var ae *client.APIError
		if errors.As(err, &ae) && ae.Status == 429 {
			msg := "baton: 서버가 요청 빈도를 제한했다(rate_limited). 이 세션은 메일이 꺼져 있다. 잠시 뒤 다시 시작하라."
			if ae.Code == "too_many_sessions" {
				msg = "baton: 세션 상한(16)에 걸려 이 세션은 메일이 꺼져 있다. 관리자에게 알리거나 다른 세션을 종료하라."
			}
			return map[string]any{"hookEventName": "SessionStart", "additionalContext": msg}
		}
		return nil // fail-open
	}
	if err := client.SaveState(cfg.DataDir, in.SessionID, client.SessionState{
		Name: resp.Name, SessionKey: resp.SessionKey, Server: cfg.ServerURL,
	}); err != nil {
		return nil
	}
	// compact 는 턴 중간에 일어나므로 유휴 표식을 만들지 않는다.
	if in.Source != "compact" {
		markIdle(cfg, in.SessionID)
	}
	return map[string]any{
		"hookEventName": "SessionStart",
		"additionalContext": "baton: 이 세션 이름 " + resp.Name + ", session_ref " + in.SessionID +
			". baton 도구는 session_ref 인자로 이 값을 쓴다.",
	}
}

func sessionEnd(in Input, cfg client.Config) int {
	if !client.ValidSID(in.SessionID) || cfg.DataDir == "" {
		return 0
	}
	_ = os.Remove(mailturnPath(cfg, in.SessionID))
	st, err := client.LoadState(cfg.DataDir, in.SessionID)
	if err != nil {
		return 0
	}
	cl, err := client.New(cfg)
	if err != nil {
		return 0
	}
	ctx, cancel := timeoutCtx(4 * time.Second)
	defer cancel()
	_ = cl.Do(ctx, "POST", "/v1/sessions/end", st.SessionKey, nil, nil)
	return 0
}
