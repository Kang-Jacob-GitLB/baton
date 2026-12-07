package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"baton/internal/client"
)

// maxMention 은 방 글 하나가 언급할 수 있는 사람 수의 상한이다(서버와 같다).
const maxMention = 4

// errNoRoomSupport 는 옛 서버가 방 기능을 모를 때의 안내다.
var errNoRoomSupport = errors.New("서버가 방 기능을 모른다(서버 업데이트 필요)")

var roomSlugRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)

// isInvalidRecipient 는 서버가 수신자 형식을 거부(400 invalid_recipient)했는지 본다.
// 옛 서버는 `#slug` 에 이 코드를 쓰지만 방을 아는 서버도 방 이름·언급 형식 오류에 쓴다. 그래서 이 코드만으로는 옛 서버로 단정하지 않는다.
func isInvalidRecipient(err error) bool {
	var ae *client.APIError
	return errors.As(err, &ae) && ae.Status == http.StatusBadRequest && ae.Code == "invalid_recipient"
}

// oldServerCheck 는 방 송신이 invalid_recipient 로 거절됐을 때 옛 서버인지 GET /v1/rooms 로 한 번 확인한다.
// 경로 자체가 없는(JSON 아닌 404) 경우에만 "방 기능을 모른다"로 바꾸고, 아니면 서버 오류를 그대로 돌려준다.
func (s *Server) oldServerCheck(ctx context.Context, cl *client.Client, key string, err error) error {
	if !isInvalidRecipient(err) {
		return err
	}
	if perr := cl.Do(ctx, "GET", "/v1/rooms", key, nil, nil); isRouteMissing(perr) {
		return errNoRoomSupport
	}
	return err
}

// isRouteMissing 은 서버에 그 경로 자체가 없는지(옛 서버) 본다. 방을 아는 서버의 404 는 JSON 오류 코드를 주지만
// 옛 서버의 mux 404 는 JSON 이 아니라 client 가 상태 문구("Not Found")를 코드로 쓴다.
func isRouteMissing(err error) bool {
	var ae *client.APIError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound && ae.Code == http.StatusText(http.StatusNotFound)
}

// flexList 는 서버가 이름 배열 또는 개수로 준 값을 이름 목록과 개수로 읽는다. 값이 없으면 (nil, 0).
func flexList(raw json.RawMessage) ([]string, int) {
	if len(raw) == 0 {
		return nil, 0
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) == nil {
		var names []string
		for _, it := range items {
			var s string
			if json.Unmarshal(it, &s) == nil {
				names = append(names, s)
				continue
			}
			var o struct {
				Name    string `json:"name"`
				Session string `json:"session"`
				Person  string `json:"person"`
			}
			if json.Unmarshal(it, &o) == nil {
				for _, v := range []string{o.Name, o.Session, o.Person} {
					if v != "" {
						names = append(names, v)
						break
					}
				}
			}
		}
		return names, len(items)
	}
	var n int
	if json.Unmarshal(raw, &n) == nil && n > 0 {
		return nil, n
	}
	return nil, 0
}

// roomSlug 는 `#web-team`·`web-team` 을 slug 로 정규화한다. 형식이 틀리면 오류.
func roomSlug(s string) (string, error) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "#")
	if !roomSlugRe.MatchString(s) {
		return "", fmt.Errorf("방 이름 형식이 맞지 않는다: %q (예: #web-team)", s)
	}
	return s, nil
}

// roomsErr 는 방 조회 오류를 사람이 읽을 문구로 바꾼다. 경로가 없는 옛 서버는 방 기능을 모른다고 알린다.
func roomsErr(err error) error {
	if isRouteMissing(err) {
		return errNoRoomSupport
	}
	return err
}

func (s *Server) rooms(ctx context.Context, cl *client.Client, c callCtx) (string, error) {
	key := c.st.SessionKey
	if raw := c.str("room"); raw != "" {
		slug, err := roomSlug(raw)
		if err != nil {
			return "", err
		}
		var resp json.RawMessage
		if err := cl.Do(ctx, "GET", "/v1/rooms/"+url.PathEscape(slug), key, nil, &resp); err != nil {
			return "", roomsErr(err)
		}
		return renderData("rooms", c.st.Name, "#"+slug+"\n"+prettyJSON(resp)), nil
	}
	var resp struct {
		Rooms []struct {
			Slug       string `json:"slug"`
			Topic      string `json:"topic"`
			Visibility string `json:"visibility"`
			Member     bool   `json:"member"`
			Members    int    `json:"members"`
			LastPostAt string `json:"last_post_at"`
		} `json:"rooms"`
	}
	if err := cl.Do(ctx, "GET", "/v1/rooms", key, nil, &resp); err != nil {
		return "", roomsErr(err)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "방 %d개\n", len(resp.Rooms))
	for _, r := range resp.Rooms {
		role := "미참여"
		if r.Member {
			role = "참여"
		}
		fmt.Fprintf(&sb, "- #%s [%s·%s] 참여자 %d명 last_post_at=%s topic: %s\n",
			field(r.Slug), field(r.Visibility), role, r.Members, field(r.LastPostAt), field(r.Topic))
	}
	return renderData("rooms", c.st.Name, strings.TrimRight(sb.String(), "\n")), nil
}

func (s *Server) roomHistory(ctx context.Context, cl *client.Client, c callCtx) (string, error) {
	slug, err := roomSlug(c.str("room"))
	if err != nil {
		return "", err
	}
	q := url.Values{}
	var n int
	if json.Unmarshal(c.args["before"], &n) == nil && n > 0 {
		q.Set("before", fmt.Sprint(n))
	}
	if json.Unmarshal(c.args["limit"], &n) == nil && n > 0 && n <= 100 {
		q.Set("limit", fmt.Sprint(n))
	}
	path := "/v1/rooms/" + url.PathEscape(slug) + "/messages"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var resp struct {
		Messages   []Message `json:"messages"`
		NextBefore int64     `json:"next_before"`
	}
	if err := cl.Do(ctx, "GET", path, c.st.SessionKey, nil, &resp); err != nil {
		return "", roomsErr(err)
	}
	for i := range resp.Messages { // 서버가 room 을 주지만 옛 응답에 없을 때를 대비해 채운다(프레임 머리말과 reply 가 같은 방으로 가는 데 쓴다)
		if resp.Messages[i].Room == "" {
			resp.Messages[i].Room = slug
		}
	}
	s.remember(resp.Messages)
	out := renderFrame("room_history", c.st.Name, resp.Messages)
	if resp.NextBefore > 0 {
		out += fmt.Sprintf("더 이전 글이 있다: before=%d 로 이어서 읽는다.\n", resp.NextBefore)
	}
	return out, nil
}

// prettyJSON 은 서버 JSON 을 들여써서 보인다. 해석하지 못하면 원문을 그대로 쓴다.
func prettyJSON(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return string(raw)
	}
	return string(b)
}
