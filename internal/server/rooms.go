package server

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"baton/internal/store"
)

const (
	// roomWindow·roomPostLimit: 방 글 속도. 방당 10분 60건을 넘으면 429 rate_limited.
	roomWindow    = 10 * time.Minute
	roomPostLimit = 60
	// maxRoomAIStreak: 사람 글 없이 이어질 수 있는 AI 턴 글 수. 이 값에 이미 닿은 방에 AI 글이 또 오면 409 room_hop_cap.
	maxRoomAIStreak = 8
)

// roomSlugOf 는 수신자 표기 "#slug" 에서 슬러그를 뽑는다.
func roomSlugOf(raw string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), "#"))
}

// roomForPost 는 글을 쓸 방을 찾아 접근을 판정한다. 없는 방·비공개 방의 비참여자는 같은 404(존재를 숨긴다), 공개 방의 비참여자는 403,
// 보관된 방은 409 다.
func roomForPost(tx *store.Tx, person, raw string) (store.Room, *apiError) {
	slug := roomSlugOf(raw)
	if !store.ValidRoomSlug(slug) {
		return store.Room{}, errf(http.StatusBadRequest, "invalid_recipient", fmt.Sprintf("방 이름 형식이 잘못됐다: %q", raw))
	}
	room, aerr := roomVisible(tx, person, slug)
	if aerr != nil {
		return store.Room{}, aerr
	}
	member, err := tx.IsRoomMember(room.ID, person)
	if err != nil {
		return store.Room{}, errf(http.StatusInternalServerError, "internal", err.Error())
	}
	if !member {
		return store.Room{}, errf(http.StatusForbidden, "not_member", "방 참여자만 글을 쓸 수 있다")
	}
	if room.Archived() {
		return store.Room{}, errf(http.StatusConflict, "room_archived", "보관된 방이라 글을 쓸 수 없다")
	}
	return room, nil
}

// roomVisible 은 사람에게 보이는 방을 찾는다. 없거나 비공개인데 참여자가 아니면 404 room_not_found.
func roomVisible(tx *store.Tx, person, slug string) (store.Room, *apiError) {
	room, ok, err := tx.RoomBySlug(slug)
	if err != nil {
		return store.Room{}, errf(http.StatusInternalServerError, "internal", err.Error())
	}
	if ok && room.Visibility == store.RoomPrivate {
		if member, err := tx.IsRoomMember(room.ID, person); err != nil {
			return store.Room{}, errf(http.StatusInternalServerError, "internal", err.Error())
		} else if !member {
			ok = false
		}
	}
	if !ok {
		return store.Room{}, errf(http.StatusNotFound, "room_not_found", "없는 방이다")
	}
	return room, nil
}

// roomPostGates 는 방 글의 AI 연속 상한과 방 속도를 검사한다. 거부하면 감사를 남기고 aerr 를 돌려준다(호출자는 커밋한다).
// 반환 error 는 DB 오류다.
func (s *Server) roomPostGates(tx *store.Tx, c *reqCtx, session string, room store.Room, ai bool, now time.Time) (*apiError, error) {
	if ai && room.AIStreak >= maxRoomAIStreak {
		if room.AIStreak == maxRoomAIStreak { // 방 타임라인에 system 글은 한 번만 남긴다
			if _, err := tx.InsertRoomSystem(room.ID, "자동 왕복 상한",
				fmt.Sprintf("사람 글 없이 Claude 세션 글이 %d건 이어져 자동 글을 멈췄다. 사람이 글을 쓰면 다시 열린다.", maxRoomAIStreak)); err != nil {
				return nil, err
			}
			if err := tx.SetRoomStreak(room.ID, maxRoomAIStreak+1); err != nil {
				return nil, err
			}
		}
		if err := s.auditReject(tx, c.person, "room.hop_cap", room.Slug, c.ip, map[string]any{"session": session}); err != nil {
			return nil, err
		}
		return errf(http.StatusConflict, "room_hop_cap", "사람 글 없이 이어진 Claude 세션 글이 방 상한(8건)에 닿았다. 사람이 방에 글을 쓴 뒤에 다시 보내라"), nil
	}
	n, err := tx.CountRoomPosts(room.ID, now.Add(-roomWindow))
	if err != nil {
		return nil, err
	}
	if n >= roomPostLimit {
		if err := s.auditReject(tx, c.person, "room.rate_limited", room.Slug, c.ip, map[string]any{"session": session}); err != nil {
			return nil, err
		}
		return errf(http.StatusTooManyRequests, "rate_limited", "방당 10분 60건 한도를 넘었다"), nil
	}
	return nil, nil
}
