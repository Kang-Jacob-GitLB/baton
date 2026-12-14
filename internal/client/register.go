package client

import (
	"context"
	"errors"

	"baton/internal/naming"
)

// Features 는 이 클라이언트가 처리하는 서버 기능 목록이다. 등록·heartbeat 에 싣는다(옛 서버는 무시한다).
// "rooms" 가 있어야 서버가 방 언급을 이 세션의 수신 행으로 만들고, "files" 가 있어야 첨부 달린 메시지를 안내 없이 준다.
// "files-large" 가 있어야 대용량 첨부의 메타를 주고 내려받기를 허락한다(이어 올리기·이어 받기를 아는 클라이언트다).
var Features = []string{"rooms", "files", "files-large"}

// RegisterResult 는 /v1/sessions/register 응답에서 쓰는 필드다.
type RegisterResult struct {
	Name       string `json:"name"`
	SessionKey string `json:"session_key"`
}

// Register 는 서버에 세션을 등록한다. hook(재등록)과 bridge(join)가 같은 본문을 쓰도록 한곳에 둔다.
// prevKey 가 비어 있지 않으면 prev_session_key 로 싣는다. 서버는 살아 있는 세션을 claude_session_id 만으로는
// 재키하지 않고 prev 키가 맞을 때만 재키한다(키를 가졌다는 증명이다).
// 상태 파일은 쓰지 않는다. 호출자가 SaveState·SetJoined 를 한다.
func Register(ctx context.Context, cl *Client, sid, cwd, source, prevKey string) (RegisterResult, error) {
	var res RegisterResult
	key, name := naming.Project(cwd)
	req := map[string]any{
		"claude_session_id": sid,
		"host":              naming.ShortHost(),
		"project_key":       key,
		"project_name":      name,
		"source":            source,
		"features":          Features,
	}
	if prevKey != "" {
		req["prev_session_key"] = prevKey
	}
	if err := cl.Do(ctx, "POST", "/v1/sessions/register", "", req, &res); err != nil {
		return RegisterResult{}, err
	}
	if res.SessionKey == "" {
		return RegisterResult{}, errors.New("baton: 서버 응답에 session_key 가 없다")
	}
	cl.recordOwner() // 서버가 토큰을 받아들였다: 소유자 id 를 DATA/owner 에 남긴다(pair 의 사람 힌트)
	return res, nil
}
