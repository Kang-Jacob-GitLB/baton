package hook

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"baton/internal/client"
)

// mailturnGrace 는 사람 prompt 가 mailturn 을 지우지 않는 유예 시간이다.
var mailturnGrace = 3 * time.Second

func prompt(in Input, stdout io.Writer, cfg client.Config) int {
	if !client.ValidSID(in.SessionID) || cfg.DataDir == "" {
		return 0
	}
	// <task-notification> 이거나 baton 힌트를 담았으면 사람 입력이 아니다.
	human := isHumanPrompt(in.Prompt)
	if human {
		// 사람 입력이면 서버 보고 성공 여부와 무관하게 메일 턴 캐시를 지운다.
		// 방금(유예 mailturnGrace 이내) 만들어진 mailturn 은 지우지 않는다. wake 직후 도착한
		// 사람 입력 경합으로 가드가 벗겨지는 것을 막는다. idle 표식은 항상 지운다.
		mt := mailturnPath(cfg, in.SessionID)
		if fi, err := os.Stat(mt); err == nil && time.Since(fi.ModTime()) < mailturnGrace {
			// 유지
		} else {
			_ = os.Remove(mt)
		}
		_ = os.Remove(idlePath(cfg, in.SessionID))
	} else if isRewakePrompt(in.Prompt) {
		// baton rewake 턴: 대기자의 idle 판정과 별개로 여기서도 메일 턴을 표시한다(이중 장치).
		_ = client.WriteFile0600(mailturnPath(cfg, in.SessionID), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"))
	}
	st, err := client.LoadState(cfg.DataDir, in.SessionID)
	if err != nil {
		return 0
	}
	cl, err := client.New(cfg)
	if err != nil {
		return 0
	}
	// 훅 전체 예산은 3초다. rewake heartbeat 는 서버의 메일 턴 기록에 필요하므로 실패하면
	// 남은 예산 안에서 한 번 재시도한다. 첫 시도는 1.5초로 제한한다.
	begin := time.Now()
	const total = 2500 * time.Millisecond
	var resp struct {
		Unread int `json:"unread"`
	}
	body := map[string]any{"human": human}
	rewake := !human && isRewakePrompt(in.Prompt)
	if rewake {
		body["mail_turn"] = true // 서버도 이 시점에 메일 턴으로 기록한다.
	}
	attempt := func(d time.Duration) error {
		ctx, cancel := timeoutCtx(d)
		defer cancel()
		return cl.Do(ctx, "POST", "/v1/sessions/heartbeat", st.SessionKey, body, &resp)
	}
	err = attempt(1500 * time.Millisecond)
	var ae *client.APIError
	if err != nil && rewake && !(errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500) {
		if left := total - time.Since(begin); left > 0 {
			err = attempt(left)
		}
	}
	if err != nil {
		if errors.As(err, &ae) && ae.Status == 410 {
			writeJSON(stdout, map[string]any{"hookSpecificOutput": map[string]any{
				"hookEventName":     "UserPromptSubmit",
				"additionalContext": "baton: 이 세션의 메일 등록이 종료됐다(정리·상한 축출·관리자 종료 등). 세션을 다시 시작하면 메일이 켜진다.",
			}})
		}
		return 0
	}
	if resp.Unread > 0 && human {
		writeJSON(stdout, map[string]any{"hookSpecificOutput": map[string]any{
			"hookEventName":     "UserPromptSubmit",
			"additionalContext": fmt.Sprintf("[baton] 읽지 않은 메일 %d건. 사용자가 원하면 baton inbox 도구로 확인한다.", resp.Unread),
		}})
	}
	return 0
}
