package hook

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"baton/internal/client"
)

// mailturnGrace 는 사람 prompt 가 mailturn 을 지우지 않는 유예 시간이다.
var mailturnGrace = 3 * time.Second

func prompt(in Input, stdout io.Writer, cfg client.Config) int {
	if !client.ValidSID(in.SessionID) || cfg.DataDir == "" {
		return 0
	}
	if !eligible(in) {
		return 0
	}
	// 오래 열어 둔 세션의 seen 기록이 정리되지 않게 mtime 만 갱신한다(로컬만, 서버 호출 없음).
	client.TouchSeen(cfg.DataDir, in.SessionID, time.Now())
	// <task-notification> 이거나 baton 힌트를 담았으면 사람 입력이 아니다.
	human := isHumanPrompt(in.Prompt)
	if human {
		// 사람 입력이면 서버 보고 성공 여부와 무관하게 메시지 턴 캐시를 지운다.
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
		// baton rewake 턴: 대기자의 idle 판정과 별개로 여기서도 메시지 턴을 표시한다(이중 장치).
		_ = client.WriteFile0600(mailturnPath(cfg, in.SessionID), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"))
	}
	// join 하지 않은 세션은 서버에 보고하지 않는다(위의 mailturn·idle 정리는 교착 방지라 게이트보다 앞에 둔다).
	if !client.IsJoined(cfg.DataDir, in.SessionID) {
		return 0
	}
	st, err := client.LoadState(cfg.DataDir, in.SessionID)
	if err != nil {
		return 0
	}
	cl, err := client.New(cfg)
	if err != nil {
		return 0
	}
	rewake := !human && isRewakePrompt(in.Prompt)
	// 서버가 연속으로 응답하지 않으면 쿨다운 동안 입력마다 시간 초과를 기다리지 않는다. rewake heartbeat 는 서버의 메시지 턴 기록에 필요해 건너뛰지 않는다.
	if !rewake && client.ServerDown(cfg.DataDir, time.Now()) {
		return 0
	}
	// 훅 전체 예산은 3초다. rewake heartbeat 는 서버의 메시지 턴 기록에 필요하므로 실패하면
	// 남은 예산 안에서 한 번 재시도한다. 첫 시도는 1.5초로 제한한다.
	begin := time.Now()
	const total = 2500 * time.Millisecond
	var resp struct {
		Unread int `json:"unread"`
	}
	body := map[string]any{"human": human, "features": client.Features}
	if rewake {
		body["mail_turn"] = true // 서버도 이 시점에 메시지 턴으로 기록한다.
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
	if client.IsUnreachable(err) {
		client.NoteServerFailure(cfg.DataDir, time.Now())
	} else {
		client.NoteServerOK(cfg.DataDir) // 서버가 (오류로라도) 응답했다
	}
	if err != nil {
		if errors.As(err, &ae) && ae.Status == 401 && human {
			// 세션 도중 토큰이 폐기됐다. 같은 토큰으로는 한 번만 알린다(DATA/token-rejected 에 토큰 지문을 남긴다).
			fpPath := filepath.Join(cfg.DataDir, "token-rejected")
			fp := client.TokenFP(cfg.Token)
			if b, rerr := os.ReadFile(fpPath); rerr != nil || strings.TrimSpace(string(b)) != fp {
				_ = client.WriteFile0600(fpPath, []byte(fp+"\n"))
				writeJSON(stdout, map[string]any{"hookSpecificOutput": map[string]any{
					"hookEventName":     "UserPromptSubmit",
					"additionalContext": msgTokenInvalid,
				}})
			}
			return 0
		}
		if errors.As(err, &ae) && ae.Status == 410 {
			msg := "baton: 이 세션의 메시지 등록이 종료됐다(정리·상한 축출·관리자 종료 등). 다시 쓰려면 /baton:join 으로 등록하라."
			// 토큰을 바꾼 뒤(/baton:token) 열려 있던 대화다: 옛 토큰을 회수하면 그 토큰의 세션이 함께 끝나므로 같은 키로 한 번 되살린다.
			tokenChanged := st.TokenFP != "" && st.TokenFP != client.TokenFP(cfg.Token)
			if st.EndedBySelf || tokenChanged {
				// SessionEnd 가 끝낸 등록(재개 때 재등록이 실패했던 것)이거나 토큰이 바뀌어 끊긴 등록이다. 같은 sid·키로 한 번 되살린다.
				if reregister(cl, cfg, in, st) {
					return 0
				}
				msg = "baton: 이 대화의 메시지 등록을 되살리지 못했다. /baton:join 으로 다시 등록하라."
				if tokenChanged {
					msg = "baton: 토큰이 바뀐 뒤 이 대화의 메시지 등록을 되살리지 못했다. Claude Code 를 다시 시작(/restart, Windows 는 /exit 후 claude --continue)한 뒤 /baton:join 으로 다시 등록하라."
				}
			} else {
				// 관리자 종료·상한 축출을 재개할 때마다 되살리지 않도록 join 기록도 지운다.
				client.RemoveSession(cfg.DataDir, in.SessionID)
			}
			writeJSON(stdout, map[string]any{"hookSpecificOutput": map[string]any{
				"hookEventName":     "UserPromptSubmit",
				"additionalContext": msg,
			}})
		}
		return 0
	}
	// 오래 열어 둔 대화의 join 기록이 90일 정리에 지워지지 않게 한다.
	client.TouchJoined(cfg.DataDir, in.SessionID, time.Now())
	if resp.Unread > 0 && human {
		writeJSON(stdout, map[string]any{"hookSpecificOutput": map[string]any{
			"hookEventName":     "UserPromptSubmit",
			"additionalContext": fmt.Sprintf("[baton] 읽지 않은 메시지 %d건. 사용자가 원하면 baton inbox 도구로 확인한다.", resp.Unread),
		}})
	}
	return 0
}

// reregister 는 우리가 끝낸 등록을 prev 키로 한 번 되살린다. 성공하면 상태 파일을 새 키로 갈아 쓴다.
func reregister(cl *client.Client, cfg client.Config, in Input, st client.SessionState) bool {
	ctx, cancel := timeoutCtx(1500 * time.Millisecond)
	defer cancel()
	resp, err := client.Register(ctx, cl, in.SessionID, in.CWD, "resume", st.SessionKey)
	if err != nil {
		return false
	}
	if err := client.SaveState(cfg.DataDir, in.SessionID, client.SessionState{
		Name: resp.Name, SessionKey: resp.SessionKey, Server: cfg.ServerURL, TokenFP: client.TokenFP(cfg.Token),
	}); err != nil {
		return false
	}
	return client.SetJoined(cfg.DataDir, in.SessionID) == nil
}
