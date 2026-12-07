package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// 본 바이너리 없이 훅을 판단하는 가드(DIST.md 9.3). internal/hook 의 pretool·prompt 와 같은 규칙을 최소한으로 복제한다.

const (
	pretoolDenyReason = "baton: 본 바이너리가 없어 메시지 턴 가드를 확인할 수 없다. 사람이 메시지를 입력하면 풀린다. 사용자에게 알려라."
	// mailturnGrace 는 사람 prompt 가 방금 만들어진 mailturn 을 지우지 않는 유예 시간이다(internal/hook/prompt.go).
	mailturnGrace = 3 * time.Second
	wakeHintStart = "baton: 새 메시지가 도착했다"
	// legacyWakeHintStart 는 하위 호환용이다: 0.3.7 이하가 낸 문구.
	legacyWakeHintStart = "baton: 새 메일이 도착했다"
	maxHookInput        = 4 << 20
)

// sidRe 는 internal/client.ValidSID 와 같다.
var sidRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// hookInput 은 internal/hook.Input 과 같은 필드·형식이다. 필드 하나라도 형식이 다르면 본 바이너리는
// 해석 실패로 보므로(fail-closed) 같은 필드를 같은 타입으로 둔다.
type hookInput struct {
	SessionID      string          `json:"session_id"`
	CWD            string          `json:"cwd"`
	Source         string          `json:"source"`
	TranscriptPath string          `json:"transcript_path"`
	HookEventName  string          `json:"hook_event_name"`
	PermissionMode string          `json:"permission_mode"`
	Prompt         string          `json:"prompt"`
	ToolName       string          `json:"tool_name"`
	ToolInput      json.RawMessage `json:"tool_input"`
}

// readHookInput 은 훅 stdin 을 최대 4MiB 까지 읽는다. 읽은 만큼만 돌려준다.
func readHookInput(r io.Reader) []byte {
	b, _ := io.ReadAll(io.LimitReader(r, maxHookInput))
	return b
}

// parseHookInput 은 stdin 을 해석한다. 해석하지 못하면 ok 가 false 다.
func parseHookInput(b []byte) (in hookInput, ok bool) {
	if json.Unmarshal(b, &in) != nil {
		return hookInput{}, false
	}
	return in, true
}

func mailturnFile(data, sid string) string { return filepath.Join(data, "mailturn", sid) }

// anyMailturn 은 mailturn 디렉터리에 항목이 있거나 읽지 못하면(없음 제외) true 다.
func anyMailturn(data string) bool {
	ents, err := os.ReadDir(filepath.Join(data, "mailturn"))
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	return len(ents) > 0
}

// pretoolGuard 는 본 바이너리 없이 하는 hook pretool 이다. 이 세션의 mailturn 이 있거나 확인할 수 없으면
// 도구 호출을 거부하고, 아니면 조용히 통과시킨다. session_id 를 얻지 못할 때만 디렉터리 전체를 본다.
// 어느 쪽이든 종료 코드는 0 이다.
func (a *app) pretoolGuard(cfg config, input []byte) int {
	if cfg.data == "" {
		return 0
	}
	in, ok := parseHookInput(input)
	var block bool
	if !ok || !sidRe.MatchString(in.SessionID) {
		block = anyMailturn(cfg.data)
	} else if _, err := os.Stat(mailturnFile(cfg.data, in.SessionID)); err == nil {
		block = true
	} else {
		block = !errors.Is(err, os.ErrNotExist) // 읽을 수 없으면 fail-closed
	}
	if block {
		a.stdout.Write(append(asciiJSON(map[string]any{"hookSpecificOutput": map[string]string{
			"hookEventName":            "PreToolUse",
			"permissionDecision":       "deny",
			"permissionDecisionReason": pretoolDenyReason,
		}}), '\n'))
	}
	return 0
}

// promptNoBinary 는 본 바이너리 없이 하는 hook prompt 다. 사람 입력이면 이 세션의 mailturn·idle 표식을 지워
// pretool 가드가 풀리게 한다(internal/hook/prompt.go 와 같은 규칙: 방금 만든 mailturn 은 유예).
func (a *app) promptNoBinary(cfg config, input []byte) int {
	in, ok := parseHookInput(input)
	if !ok || cfg.data == "" || !sidRe.MatchString(in.SessionID) {
		return 0
	}
	human := !strings.HasPrefix(strings.TrimSpace(in.Prompt), "<task-notification>") && !strings.Contains(in.Prompt, wakeHintStart) && !strings.Contains(in.Prompt, legacyWakeHintStart)
	if !human {
		return 0
	}
	mt := mailturnFile(cfg.data, in.SessionID)
	if fi, err := os.Stat(mt); err == nil && a.now().Sub(fi.ModTime()) < mailturnGrace {
		// 유지
	} else {
		_ = os.Remove(mt)
	}
	_ = os.Remove(filepath.Join(cfg.data, "idle", in.SessionID))
	return 0
}
