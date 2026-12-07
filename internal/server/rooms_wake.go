package server

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"baton/internal/store"
)

// 언급과 깨우기(docs/ROOMS-PLAN.md 4절).

const (
	maxMentions = 4
	// roomWakeWindow·roomWakeBudget: 방 깨우기 예산. 방당 10분에 깨우기 수신 행 12개까지, 넘으면 행만 저장하고 깨우지 않는다.
	roomWakeWindow = 10 * time.Minute
	roomWakeBudget = 12
	// roomWakeSenderShare: 한 사람(발신자)이 10분에 쓸 수 있는 방 깨우기 몫. 한 사람이 방 예산을 다 쓰지 못하게 한다.
	roomWakeSenderShare = 4
)

// roomMention 은 mention[] 을 푼 결과다.
type roomMention struct {
	names    []string // 수신 이름(중복 제거). rooms 기능이 없는 세션은 `<사람>.console` 로 바뀐 뒤의 이름이다
	fallback []string // 사람 이름만 적었는데 살아 있는 세션이 없어 `<사람>.console` 로 풀린 이름
	legacy   []string // rooms 기능을 모르는 세션이라 `<사람>.console` 로 바꾼 대상의 원래 이름
	ended    []string // 이미 종료된 세션이라 수신 행을 만들지 않은 이름
}

// resolveMentions 는 방 글의 mention[] 을 푼다. 언급 대상은 방의 현재 참여자여야 하고(아니면 400 not_member),
// 세션 해석은 기존 resolveRecipients 를 따른다(세션 1개→그 세션, 여럿→409 후보, 0개→콘솔 수신함 폴백, 관리자 거절).
func (s *Server) resolveMentions(tx *store.Tx, room store.Room, self string, entries []string) (roomMention, *apiError) {
	var m roomMention
	if len(entries) == 0 {
		return m, nil
	}
	if len(entries) > maxMentions {
		return m, errf(http.StatusBadRequest, "too_many_mentions", fmt.Sprintf("언급은 최대 %d명이다", maxMentions))
	}
	norm := make([]string, 0, len(entries))
	for _, e := range entries {
		e = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(e)), "@")
		person, _, _ := strings.Cut(e, ".")
		if consoleRe.MatchString(e) { // `<사람>.console` 은 서버 폴백으로만 생긴다
			return m, errf(http.StatusBadRequest, "invalid_recipient", "<사람>.console 은 언급할 수 없다")
		}
		if !store.PersonIDRe.MatchString(person) {
			return m, errf(http.StatusBadRequest, "invalid_recipient", fmt.Sprintf("언급 형식이 잘못됐다: %q", e))
		}
		member, err := tx.IsRoomMember(room.ID, person)
		if err != nil {
			return m, errf(http.StatusInternalServerError, "internal", err.Error())
		}
		if !member {
			return m, errf(http.StatusBadRequest, "not_member", fmt.Sprintf("언급 대상은 방 참여자여야 한다: %s", person))
		}
		norm = append(norm, e)
	}
	names, fallback, aerr := resolveRecipients(tx, norm)
	if aerr != nil {
		return m, aerr
	}
	for _, f := range fallback {
		if f != self { // 자기 자신으로 풀리는 언급은 응답에서도 뺀다
			m.fallback = append(m.fallback, f)
		}
	}
	seen := map[string]bool{}
	for _, n := range names {
		if n == self {
			continue
		}
		if !strings.HasSuffix(n, ".console") {
			holder, ok, err := tx.SessionByName(n)
			if err != nil {
				return m, errf(http.StatusInternalServerError, "internal", err.Error())
			}
			if ok && !holder.Live() { // 종료된 세션은 깨우지 않는다(응답 ended 로 알린다)
				m.ended = append(m.ended, n)
				continue
			}
			if ok && holder.Kind == store.KindClaude && !holder.HasFeature("rooms") {
				m.legacy = append(m.legacy, n)
				n = holder.Person + ".console"
			}
		}
		if !seen[n] {
			seen[n] = true
			m.names = append(m.names, n)
		}
	}
	return m, nil
}

// roomWake 는 방 글 한 건의 수신 행 계획이다.
type roomWake struct {
	names      []string        // 만들 수신 행(언급 + 원글 작성 세션)
	wakeOff    map[string]bool // 깨우기 예산 초과로 wake=0 으로 저장할 이름
	suppressed bool            // AI 턴이라 언급을 버렸다
	limited    bool            // 예산 초과가 있었다
	legacy     []string
	fallback   []string
}

// woke 는 실제로 깨우는(wake=1) 수신 행 이름이다.
func (p roomWake) woke() []string {
	out := []string{}
	for _, n := range p.names {
		if !p.wakeOff[n] {
			out = append(out, n)
		}
	}
	return out
}

// mentioned 는 응답의 mentioned 다: 실제로 깨운 Claude 세션 이름(콘솔 수신함 행은 뺀다).
func (p roomWake) mentioned() []string { return sessionNames(p.woke()) }

// sessionNames 는 `<사람>.console` 을 뺀 이름들이다.
func sessionNames(in []string) []string {
	out := []string{}
	for _, n := range in {
		if !strings.HasSuffix(n, ".console") {
			out = append(out, n)
		}
	}
	return out
}

// wakesSession 은 /wait 대기자를 깨울 수 있는 행(Claude 세션 앞, wake=1)이 있는지 알려 준다.
func (p roomWake) wakesSession() bool {
	for _, n := range p.woke() {
		if !strings.HasSuffix(n, ".console") {
			return true
		}
	}
	return false
}

// planRoomWake 는 방 글의 수신 행을 정한다(ROOMS-PLAN 4절).
//   - 사람 턴(콘솔·세션 사람 턴) 글만 언급 대상을 깨운다. AI 턴 글은 언급을 버린다(wake_suppressed).
//   - reply_to 가 있으면 원글 작성 세션을 깨운다(콘솔 글이면 `.console`). 작성자가 아직 참여자이고 보낸 세션 자신이 아닐 때만.
//     rooms 기능이 없거나 종료된 세션이면 그 사람의 `.console` 로 바꾼다.
//   - 방 깨우기 예산을 넘으면 행은 만들되 깨우지 않는다(wake=0).
func (s *Server) planRoomWake(tx *store.Tx, room store.Room, sess store.Session, mention roomMention, parent store.Message, ai bool, now time.Time) (roomWake, error) {
	p := roomWake{names: []string{}, wakeOff: map[string]bool{}}
	var cands []string
	if ai {
		p.suppressed = len(mention.names) > 0
	} else {
		cands = append(cands, mention.names...)
		p.legacy, p.fallback = mention.legacy, mention.fallback
	}
	if parent.ID != "" && parent.FromSID > 0 && parent.FromSession != sess.Name {
		member, err := tx.IsRoomMember(room.ID, parent.FromPerson)
		if err != nil {
			return p, err
		}
		if member {
			target := parent.FromSession
			if !strings.HasSuffix(target, ".console") {
				holder, ok, err := tx.SessionByName(target)
				if err != nil {
					return p, err
				}
				if !ok || !holder.Live() || !holder.HasFeature("rooms") {
					target = parent.FromPerson + ".console"
				}
			}
			cands = append(cands, target)
		}
	}
	used, err := tx.CountRoomWakes(room.ID, now.Add(-roomWakeWindow))
	if err != nil {
		return p, err
	}
	mine, err := tx.CountRoomWakesBy(room.ID, sess.Person, now.Add(-roomWakeWindow))
	if err != nil {
		return p, err
	}
	seen := map[string]bool{}
	for _, n := range cands {
		if n == sess.Name || seen[n] {
			continue
		}
		seen[n] = true
		p.names = append(p.names, n)
		if strings.HasSuffix(n, ".console") {
			continue // 콘솔 수신함 행은 세션을 깨우지 않으니 예산에 세지 않는다
		}
		if used >= roomWakeBudget || mine >= roomWakeSenderShare {
			p.wakeOff[n] = true
			p.limited = true
			continue
		}
		used++
		mine++
	}
	return p, nil
}
