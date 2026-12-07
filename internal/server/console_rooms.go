package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"baton/internal/store"
)

// 방 콘솔 API(docs/ROOMS-PLAN.md 6절). 방 글의 제목·본문은 현재 참여자에게만 나가고, 관리자 화면은 메타데이터만 본다.

type roomItem struct {
	Slug       string `json:"slug"`
	Topic      string `json:"topic"`
	Visibility string `json:"visibility"`
	Owner      string `json:"owner"`
	Member     bool   `json:"member"`
	Role       string `json:"role"` // 참여자가 아니면 ""
	Members    int    `json:"members"`
	Archived   bool   `json:"archived"`
	CreatedAt  string `json:"created_at"`
	LastPostAt string `json:"last_post_at"`
	Unread     int    `json:"unread"`
	Mentions   int    `json:"mentions"`
}

// roomDetail 은 GET /rooms/{slug} 응답이다: 방 정보를 위로 펴고 명단·읽음 커서·언급 가능한 세션을 더한다.
// 언급 가능한 세션은 참여자에게만 준다(비참여자에게는 빈 배열).
type roomDetail struct {
	Slug                string           `json:"slug"`
	Topic               string           `json:"topic"`
	Visibility          string           `json:"visibility"`
	Owner               string           `json:"owner"`
	Archived            bool             `json:"archived"`
	Role                string           `json:"role"` // 참여자가 아니면 ""
	CreatedAt           string           `json:"created_at"`
	LastPostAt          string           `json:"last_post_at"`
	Unread              int              `json:"unread"`
	Mentions            int              `json:"mentions"`
	LastReadSeq         int64            `json:"last_read_seq"`
	Members             []roomMemberJSON `json:"members"`
	MentionableSessions []string         `json:"mentionable_sessions"`
}

func roomItemOf(r store.RoomInfo) roomItem {
	return roomItem{Slug: r.Slug, Topic: r.Topic, Visibility: r.Visibility, Owner: r.Owner, Member: r.Member, Role: r.Role,
		Members: r.Members, Archived: r.Archived(), CreatedAt: fmtTime(r.Created), LastPostAt: fmtTime(r.LastPostAt),
		Unread: r.Unread, Mentions: r.Mentions}
}

type roomMemberJSON struct {
	Person string `json:"person"`
	Role   string `json:"role"`
	Joined string `json:"joined"`
}

type roomMsgJSON struct {
	ID        string   `json:"id"`
	Room      string   `json:"room"`
	Seq       int64    `json:"seq"`
	ThreadID  string   `json:"thread_id"`
	ReplyTo   string   `json:"reply_to"`
	From      fromJSON `json:"from"`
	Kind      string   `json:"kind"`
	Origin    string   `json:"origin"`
	Subject   string   `json:"subject"`
	Text      string   `json:"text"`
	Mentions  []string `json:"mentions"`
	AIHop     int      `json:"ai_hop"`
	CreatedAt string   `json:"created_at"`
	// Attachments 는 글에 단 첨부(참여자에게만 나간다). 없으면 키가 없다.
	Attachments []attachJSON `json:"attachments,omitempty"`
}

func roomMsgOf(m store.Message, now time.Time) roomMsgJSON {
	mentions := m.To
	if mentions == nil {
		mentions = []string{}
	}
	return roomMsgJSON{ID: m.ID, Room: m.RoomSlug, Seq: m.Seq, ThreadID: m.ThreadID, ReplyTo: m.ReplyTo, From: fromJSON{m.FromPerson, m.FromSession},
		Kind: m.Kind, Origin: m.Origin, Subject: m.Subject, Text: m.Text, Mentions: mentions, AIHop: m.AIHop, CreatedAt: fmtTime(m.CreatedAt), Attachments: attachJSONs(m.Attachments, now)}
}

// roomErr 는 store 의 방 오류를 API 오류로 바꾼다. 알 수 없는 오류는 nil(호출자가 500 처리).
func roomErr(err error) *apiError {
	switch {
	case errors.Is(err, store.ErrRoomName):
		return errf(http.StatusBadRequest, "invalid_room_name", "방 이름은 영문 소문자로 시작하는 2~32자(소문자·숫자·-)여야 하고 예약어·사람 id 와 같을 수 없다")
	case errors.Is(err, store.ErrRoomExists):
		return errf(http.StatusConflict, "room_exists", "이미 있는 방 이름이다(보관한 방 이름도 예약돼 있다)")
	case errors.Is(err, store.ErrRoomLimit):
		return errf(http.StatusConflict, "room_limit", "방이 전체 상한(200개)에 도달했다")
	case errors.Is(err, store.ErrRoomRateExceed):
		return errf(http.StatusTooManyRequests, "rate_limited", "방은 사람당 하루 10개까지 만들 수 있다")
	case errors.Is(err, store.ErrTooManyOwned):
		return errf(http.StatusConflict, "too_many_rooms", "owner 로 가진 방이 상한(20개)에 도달했다. 쓰지 않는 방을 보관하라")
	case errors.Is(err, store.ErrTooManyRooms):
		return errf(http.StatusConflict, "too_many_rooms", "사람당 참여 방 상한(50개)에 도달했다")
	case errors.Is(err, store.ErrRoomFull):
		return errf(http.StatusConflict, "room_full", "방 참여자가 상한(64명)에 도달했다")
	case errors.Is(err, store.ErrAlreadyMember):
		return errf(http.StatusConflict, "already_member", "이미 참여자다")
	}
	return nil
}

// roomDo 는 consoleAuth 를 통과한 요청을 한 쓰기 트랜잭션에서 처리한다. 관리자 계정은 메시지 기능을 쓸 수 없다(admin_no_mail).
// fn 이 aerr 를 돌려주면 커밋된다(검증 뒤에만 쓴다).
func (s *Server) roomDo(w http.ResponseWriter, c *reqCtx, status int, fn func(tx *store.Tx) (any, *apiError, error)) {
	var out any
	var aerr *apiError
	err := s.db.Update(func(tx *store.Tx) error {
		if aerr = adminNoMail(tx, c.person); aerr != nil {
			return nil
		}
		var err error
		out, aerr, err = fn(tx)
		if err != nil {
			if ae := roomErr(err); ae != nil {
				aerr, err = ae, nil
			}
		}
		return err
	})
	switch {
	case err != nil:
		internalErr(w, s.cfg.Logger, err)
	case aerr != nil:
		writeErr(w, aerr)
	case out == nil:
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSON(w, status, out)
	}
}

func roomInfoFor(tx *store.Tx, person string, room store.Room) (store.RoomInfo, error) {
	infos, err := tx.RoomsFor(person)
	if err != nil {
		return store.RoomInfo{}, err
	}
	for _, i := range infos {
		if i.ID == room.ID {
			return i, nil
		}
	}
	// 보관된 공개 방의 비참여자처럼 목록에 안 나오는 방도 상세는 볼 수 있다.
	return store.RoomInfo{Room: room}, nil
}

// handleConsoleRooms 는 GET /console/api/rooms 다: 내 방과 스스로 들어갈 수 있는 공개 방.
func (s *Server) handleConsoleRooms(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.roomDo(w, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		infos, err := tx.RoomsFor(c.person)
		if err != nil {
			return nil, nil, err
		}
		out := make([]roomItem, 0, len(infos))
		for _, i := range infos {
			out = append(out, roomItemOf(i))
		}
		return map[string]any{"rooms": out}, nil, nil
	})
}

// handleConsoleRoomCreate 는 POST /console/api/rooms {slug, topic, visibility} 다. 만든 사람이 owner 다.
func (s *Server) handleConsoleRoomCreate(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var req struct {
		Slug       string `json:"slug"`
		Topic      string `json:"topic"`
		Visibility string `json:"visibility"`
	}
	if !decode(w, r, &req) {
		return
	}
	s.roomDo(w, c, http.StatusCreated, func(tx *store.Tx) (any, *apiError, error) {
		topic := neutralize(stripControl(req.Topic))
		if utf8.RuneCountInString(topic) > store.RoomTopicMax {
			return nil, errf(http.StatusBadRequest, "invalid_request", "topic 은 120자 이하여야 한다"), nil
		}
		if len(findTokens(req.Topic, topic)) > 0 {
			return nil, errf(http.StatusUnprocessableEntity, "dlp_blocked", "주제에 baton 토큰 패턴이 있어 거부했다"), nil
		}
		vis := req.Visibility
		if vis == "" {
			vis = store.RoomPublic
		}
		if vis != store.RoomPublic && vis != store.RoomPrivate {
			return nil, errf(http.StatusBadRequest, "invalid_request", "visibility 는 public|private 여야 한다"), nil
		}
		room, err := tx.CreateRoom(strings.TrimSpace(req.Slug), topic, vis, c.person)
		if err != nil {
			return nil, nil, err
		}
		if err := tx.Audit(c.person, "room.create", room.Slug, c.ip, map[string]any{"visibility": vis}); err != nil {
			return nil, nil, err
		}
		info, err := roomInfoFor(tx, c.person, room)
		return roomItemOf(info), nil, err
	})
}

// roomFromPath 는 경로의 방을 찾는다. 없거나 비공개인데 참여자가 아니면 404 room_not_found.
func roomFromPath(r *http.Request, tx *store.Tx, person string) (store.Room, *apiError) {
	slug := r.PathValue("slug")
	if !store.ValidRoomSlug(slug) {
		return store.Room{}, errf(http.StatusNotFound, "room_not_found", "없는 방이다")
	}
	return roomVisible(tx, person, slug)
}

// requireMember 는 참여자가 아니면 403 not_member 를 돌려준다(비공개 방의 비참여자는 roomVisible 이 이미 404 로 걸렀다).
func requireMember(tx *store.Tx, room store.Room, person string) (string, *apiError, error) {
	role, ok, err := tx.RoomRole(room.ID, person)
	if err != nil {
		return "", nil, err
	}
	if !ok {
		return "", errf(http.StatusForbidden, "not_member", "방 참여자만 할 수 있다"), nil
	}
	return role, nil, nil
}

// handleConsoleRoom 은 GET /console/api/rooms/{slug} 다: 방 정보·참여자 명단·내 역할·안 읽음. 공개 방은 비참여자도 볼 수 있다(글은 제외).
func (s *Server) handleConsoleRoom(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.roomDo(w, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		room, aerr := roomFromPath(r, tx, c.person)
		if aerr != nil {
			return nil, aerr, nil
		}
		info, err := roomInfoFor(tx, c.person, room)
		if err != nil {
			return nil, nil, err
		}
		ms, err := tx.RoomMembers(room.ID)
		if err != nil {
			return nil, nil, err
		}
		members := make([]roomMemberJSON, 0, len(ms))
		var lastRead int64
		isMember := false
		for _, m := range ms {
			members = append(members, roomMemberJSON{m.Person, m.Role, fmtTime(m.Joined)})
			if m.Person == c.person {
				lastRead = m.LastReadSeq
				isMember = true
			}
		}
		sessions := []string{}
		if isMember {
			names := make([]string, 0, len(ms))
			for _, m := range ms {
				names = append(names, m.Person)
			}
			live, err := tx.LiveSessionsOf(names)
			if err != nil {
				return nil, nil, err
			}
			for _, l := range live {
				sessions = append(sessions, l.Name)
			}
		}
		return roomDetail{Slug: info.Slug, Topic: info.Topic, Visibility: info.Visibility, Owner: info.Owner, Archived: info.Archived(),
			Role: info.Role, CreatedAt: fmtTime(info.Created), LastPostAt: fmtTime(info.LastPostAt), Unread: info.Unread, Mentions: info.Mentions,
			LastReadSeq: lastRead, Members: members, MentionableSessions: sessions}, nil, nil
	})
}

// handleConsoleRoomMessages 는 GET /console/api/rooms/{slug}/messages?before=&limit= 다. 참여자만, 부작용 없음(읽음 커서는 /read 로 옮긴다).
// 한 쪽은 seq 오름차순이고 next_before 는 더 오래된 글이 남았을 때 이 쪽의 가장 작은 seq 다(없으면 0).
func (s *Server) handleConsoleRoomMessages(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	before, limit, ok := roomPageParams(w, r)
	if !ok {
		return
	}
	s.roomDo(w, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		room, aerr := roomFromPath(r, tx, c.person)
		if aerr != nil {
			return nil, aerr, nil
		}
		if _, aerr, err := requireMember(tx, room, c.person); aerr != nil || err != nil {
			return nil, aerr, err
		}
		var legacy *store.Session // /v1 세션이면 files 를 모르는 플러그인에게 첨부 안내 한 줄을 붙인다
		if !c.console {
			legacy = &c.sess
		}
		return roomPage(tx, room, before, limit, legacy)
	})
}

// roomPageParams 는 before·limit(1~100) 쿼리를 읽는다. 잘못되면 400 을 쓰고 ok=false.
func roomPageParams(w http.ResponseWriter, r *http.Request) (before int64, limit int, ok bool) {
	limit = store.RoomPageMax
	q := r.URL.Query()
	if v := q.Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeErr(w, errf(http.StatusBadRequest, "invalid_request", "before 는 0 이상의 정수여야 한다"))
			return 0, 0, false
		}
		before = n
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeErr(w, errf(http.StatusBadRequest, "invalid_request", "limit 은 양의 정수여야 한다"))
			return 0, 0, false
		}
		limit = min(n, store.RoomPageMax)
	}
	return before, limit, true
}

func roomPage(tx *store.Tx, room store.Room, before int64, limit int, legacy *store.Session) (any, *apiError, error) {
	ms, more, err := tx.RoomMessages(room.ID, before, limit)
	if err != nil {
		return nil, nil, err
	}
	ptrs := make([]*store.Message, len(ms))
	for i := range ms {
		ptrs[i] = &ms[i]
	}
	if err := tx.FillAttachments(ptrs); err != nil { // 호출자가 참여자임을 확인했다
		return nil, nil, err
	}
	out := make([]roomMsgJSON, 0, len(ms))
	for _, m := range ms {
		if legacy != nil {
			legacyFilesNote(*legacy, &m)
		}
		out = append(out, roomMsgOf(m, tx.Now()))
	}
	next := int64(0)
	if more && len(ms) > 0 {
		next = ms[0].Seq
	}
	return map[string]any{"messages": out, "next_before": next}, nil, nil
}

// handleConsoleRoomPost 는 POST /console/api/rooms/{slug}/messages {text, subject?, reply_to?} 다. 발신자는 `<사람>.console`(사람 턴, hop 0)이고
// 기존 발송 경로(runSend)를 그대로 탄다.
func (s *Server) handleConsoleRoomPost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var body struct {
		Text    string   `json:"text"`
		Subject string   `json:"subject"`
		ReplyTo string   `json:"reply_to"`
		Mention []string `json:"mention"`
	}
	if !decodeMax(w, r, &body, maxSendBody) {
		return
	}
	var sess store.Session
	var aerr *apiError
	err := s.db.Update(func(tx *store.Tx) error {
		if aerr = adminNoMail(tx, c.person); aerr != nil {
			return nil
		}
		room, ae := roomFromPath(r, tx, c.person)
		if ae != nil {
			aerr = ae
			return nil
		}
		var err error
		if _, aerr, err = requireMember(tx, room, c.person); aerr != nil || err != nil {
			return err
		}
		if room.Archived() {
			aerr = errf(http.StatusConflict, "room_archived", "보관된 방이라 글을 쓸 수 없다")
			return nil
		}
		sess, err = tx.EnsureConsoleSession(c.person)
		return err
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if aerr != nil {
		writeErr(w, aerr)
		return
	}
	req := sendReq{To: []string{"#" + r.PathValue("slug")}, Kind: "info", Subject: body.Subject, Text: body.Text, ReplyTo: body.ReplyTo, Mention: body.Mention}
	if body.ReplyTo != "" {
		req.Kind = "reply"
	}
	sc := &reqCtx{person: c.person, tokenHash: c.tokenHash, ip: c.ip, sess: sess, console: true, cs: c.cs}
	if !s.acquireSend(sess.ID, c.person) {
		s.rejectNoTx(sc, "send.rate_limited", map[string]any{"via": "inflight"})
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "동시 발송 요청이 한도를 넘었다"))
		return
	}
	defer s.releaseSend(sess.ID, c.person)
	rec := &capture{h: http.Header{}, status: http.StatusOK}
	s.runSend(rec, sc, req)
	if rec.status != http.StatusCreated {
		rec.flushTo(w)
		return
	}
	// 201: 만든 글을 기록 항목과 같은 모양으로 주고, 발송 응답의 나머지 필드(mentioned·wake_limited 등)를 덧붙인다.
	var extra map[string]any
	var msg roomMsgJSON
	var found bool
	if json.Unmarshal(rec.body.Bytes(), &extra) == nil {
		id, _ := extra["id"].(string)
		err = s.db.View(func(tx *store.Tx) error {
			m, ok, err := tx.MessageByID(id)
			if ok {
				msg, found = roomMsgOf(m, tx.Now()), true
			}
			return err
		})
	}
	if err != nil || !found {
		rec.flushTo(w)
		return
	}
	b, _ := json.Marshal(msg)
	_ = json.Unmarshal(b, &extra)
	writeJSON(w, http.StatusCreated, extra)
}

// capture 는 runSend 의 응답을 붙잡아 가공하려는 ResponseWriter 다.
type capture struct {
	h      http.Header
	status int
	body   bytes.Buffer
}

func (c *capture) Header() http.Header         { return c.h }
func (c *capture) WriteHeader(code int)        { c.status = code }
func (c *capture) Write(p []byte) (int, error) { return c.body.Write(p) }

func (c *capture) flushTo(w http.ResponseWriter) {
	for k, v := range c.h {
		w.Header()[k] = v
	}
	w.WriteHeader(c.status)
	w.Write(c.body.Bytes())
}

// handleConsoleRoomRead 는 POST /console/api/rooms/{slug}/read {seq} 다. 읽음 커서를 앞으로만 옮긴다.
func (s *Server) handleConsoleRoomRead(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var req struct {
		Seq int64 `json:"seq"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Seq < 0 {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "seq 는 0 이상이어야 한다"))
		return
	}
	s.roomDo(w, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		room, aerr := roomFromPath(r, tx, c.person)
		if aerr != nil {
			return nil, aerr, nil
		}
		if _, aerr, err := requireMember(tx, room, c.person); aerr != nil || err != nil {
			return nil, aerr, err
		}
		if err := tx.SetRoomRead(room.ID, c.person, req.Seq); err != nil {
			return nil, nil, err
		}
		// 감사는 (사람, 방)별 1분 1행으로 묶는다.
		if write, prev := s.rejects.note(c.person+"\x00room.read\x00"+room.Slug, tx.Now()); write {
			detail := map[string]any{"seq": req.Seq}
			if prev > 0 {
				detail["suppressed_prev"] = prev
			}
			if err := tx.Audit(c.person, "room.read", room.Slug, c.ip, detail); err != nil {
				return nil, nil, err
			}
		}
		info, err := roomInfoFor(tx, c.person, room)
		return map[string]any{"unread": info.Unread, "mentions": info.Mentions}, nil, err
	})
}

// handleConsoleRoomJoin 은 POST /console/api/rooms/{slug}/join 이다: 공개 방에 스스로 들어간다.
func (s *Server) handleConsoleRoomJoin(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.roomDo(w, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		room, aerr := roomFromPath(r, tx, c.person)
		if aerr != nil {
			return nil, aerr, nil
		}
		if room.Visibility != store.RoomPublic {
			return nil, errf(http.StatusForbidden, "room_private", "비공개 방은 참여자가 추가해야 들어갈 수 있다"), nil
		}
		if room.Archived() {
			return nil, errf(http.StatusConflict, "room_archived", "보관된 방에는 들어갈 수 없다"), nil
		}
		if err := tx.AddRoomMember(room.ID, c.person, store.RoleMember); err != nil {
			return nil, nil, err
		}
		if err := tx.Audit(c.person, "room.member_add", room.Slug, c.ip, map[string]any{"person": c.person, "via": "self"}); err != nil {
			return nil, nil, err
		}
		info, err := roomInfoFor(tx, c.person, room)
		return roomItemOf(info), nil, err
	})
}

// handleConsoleRoomLeave 는 POST /console/api/rooms/{slug}/leave 다. 나가면 미배달 방 행은 반송 없이 DLQ(left_room)로 간다.
func (s *Server) handleConsoleRoomLeave(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.roomDo(w, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		room, aerr := roomFromPath(r, tx, c.person)
		if aerr != nil {
			return nil, aerr, nil
		}
		if _, aerr, err := requireMember(tx, room, c.person); aerr != nil || err != nil {
			return nil, aerr, err
		}
		if _, _, err := tx.RemoveRoomMember(room.ID, c.person); err != nil {
			return nil, nil, err
		}
		if err := tx.Audit(c.person, "room.member_remove", room.Slug, c.ip, map[string]any{"person": c.person, "via": "self"}); err != nil {
			return nil, nil, err
		}
		return map[string]bool{"left": true}, nil, nil
	})
}

// ownerOnly 는 owner 가 아니면 403 not_owner 를 돌려준다(참여자가 아니면 403 not_member).
func ownerOnly(tx *store.Tx, room store.Room, person string) (*apiError, error) {
	role, aerr, err := requireMember(tx, room, person)
	if aerr != nil || err != nil {
		return aerr, err
	}
	if role != store.RoleOwner {
		return errf(http.StatusForbidden, "not_owner", "방 owner 만 할 수 있다"), nil
	}
	return nil, nil
}

// roomTarget 은 방에 넣을 사람을 검증한다: 있는 사람, 비활성이 아님, 관리자가 아님.
func roomTarget(tx *store.Tx, id string) (*apiError, error) {
	if !store.PersonIDRe.MatchString(id) {
		return errf(http.StatusNotFound, "not_found", "없는 사람"), nil
	}
	ok, err := tx.PersonExists(id)
	if err != nil || !ok {
		return errf(http.StatusNotFound, "not_found", "없는 사람"), err
	}
	if aerr, err := targetEnabled(tx, id); aerr != nil || err != nil {
		return aerr, err
	}
	return targetNotAdmin(tx, id)
}

// handleConsoleRoomMemberAdd 는 POST /console/api/rooms/{slug}/members {person} 다(owner 만).
func (s *Server) handleConsoleRoomMemberAdd(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var req struct {
		Person string `json:"person"`
	}
	if !decode(w, r, &req) {
		return
	}
	s.roomDo(w, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		room, aerr := roomFromPath(r, tx, c.person)
		if aerr != nil {
			return nil, aerr, nil
		}
		if aerr, err := ownerOnly(tx, room, c.person); aerr != nil || err != nil {
			return nil, aerr, err
		}
		if room.Archived() {
			return nil, errf(http.StatusConflict, "room_archived", "보관된 방은 바꿀 수 없다"), nil
		}
		if aerr, err := roomTarget(tx, req.Person); aerr != nil || err != nil {
			return nil, aerr, err
		}
		if err := tx.AddRoomMember(room.ID, req.Person, store.RoleMember); err != nil {
			return nil, nil, err
		}
		if err := tx.Audit(c.person, "room.member_add", room.Slug, c.ip, map[string]any{"person": req.Person, "via": "owner"}); err != nil {
			return nil, nil, err
		}
		return map[string]string{"person": req.Person}, nil, nil
	})
}

// handleConsoleRoomMemberRemove 는 POST /console/api/rooms/{slug}/members/{p}/remove 다(owner 만).
func (s *Server) handleConsoleRoomMemberRemove(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.roomDo(w, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		room, aerr := roomFromPath(r, tx, c.person)
		if aerr != nil {
			return nil, aerr, nil
		}
		if aerr, err := ownerOnly(tx, room, c.person); aerr != nil || err != nil {
			return nil, aerr, err
		}
		if room.Archived() {
			return nil, errf(http.StatusConflict, "room_archived", "보관된 방은 바꿀 수 없다"), nil
		}
		target := r.PathValue("p")
		if target == c.person {
			return nil, errf(http.StatusBadRequest, "invalid_request", "자기 자신은 내보낼 수 없다. 나가려면 leave 를 쓴다"), nil
		}
		removed, _, err := tx.RemoveRoomMember(room.ID, target)
		if err != nil {
			return nil, nil, err
		}
		if !removed {
			return nil, errf(http.StatusNotFound, "not_member", "방 참여자가 아니다"), nil
		}
		if err := tx.Audit(c.person, "room.member_remove", room.Slug, c.ip, map[string]any{"person": target, "via": "owner"}); err != nil {
			return nil, nil, err
		}
		return map[string]string{"person": target}, nil, nil
	})
}

// handleConsoleRoomArchive 는 POST /console/api/rooms/{slug}/archive 다(owner 만). 보관한 방은 읽기 전용이고 이름은 계속 예약된다.
func (s *Server) handleConsoleRoomArchive(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.roomDo(w, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		room, aerr := roomFromPath(r, tx, c.person)
		if aerr != nil {
			return nil, aerr, nil
		}
		if aerr, err := ownerOnly(tx, room, c.person); aerr != nil || err != nil {
			return nil, aerr, err
		}
		did, err := tx.ArchiveRoom(room.ID)
		if err != nil {
			return nil, nil, err
		}
		if did {
			if err := tx.Audit(c.person, "room.archive", room.Slug, c.ip, map[string]any{"via": "owner"}); err != nil {
				return nil, nil, err
			}
		}
		return map[string]bool{"archived": true}, nil, nil
	})
}

// ---- 관리자 ----

type adminRoomItem struct {
	Slug       string `json:"slug"`
	Topic      string `json:"topic"`
	Visibility string `json:"visibility"`
	Owner      string `json:"owner"`
	Members    int    `json:"members"`
	Archived   bool   `json:"archived"`
	CreatedAt  string `json:"created_at"`
	LastPostAt string `json:"last_post_at"`
}

// handleAdminRooms 는 GET /console/api/admin/rooms 다. 이름·주제·참여자 수·owner·마지막 활동만 준다(제목·본문 없음).
func (s *Server) handleAdminRooms(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.adminDo(w, r, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		infos, err := tx.AllRooms()
		if err != nil {
			return nil, nil, err
		}
		out := make([]adminRoomItem, 0, len(infos))
		for _, i := range infos {
			out = append(out, adminRoomItem{i.Slug, i.Topic, i.Visibility, i.Owner, i.Members, i.Archived(), fmtTime(i.Created), fmtTime(i.LastPostAt)})
		}
		return map[string]any{"rooms": out}, nil, nil
	})
}

func adminRoom(r *http.Request, tx *store.Tx) (store.Room, *apiError, error) {
	slug := r.PathValue("slug")
	if !store.ValidRoomSlug(slug) {
		return store.Room{}, errf(http.StatusNotFound, "room_not_found", "없는 방이다"), nil
	}
	room, ok, err := tx.RoomBySlug(slug)
	if err != nil || !ok {
		return store.Room{}, errf(http.StatusNotFound, "room_not_found", "없는 방이다"), err
	}
	return room, nil, nil
}

// handleAdminRoomArchive 는 POST /console/api/admin/rooms/{slug}/archive 다.
func (s *Server) handleAdminRoomArchive(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.adminDo(w, r, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		room, aerr, err := adminRoom(r, tx)
		if aerr != nil || err != nil {
			return nil, aerr, err
		}
		did, err := tx.ArchiveRoom(room.ID)
		if err != nil {
			return nil, nil, err
		}
		if did {
			if err := tx.Audit(c.person, "room.archive", room.Slug, c.ip, map[string]any{"via": "admin"}); err != nil {
				return nil, nil, err
			}
		}
		return map[string]bool{"archived": true}, nil, nil
	})
}

// handleAdminRoomOwner 는 POST /console/api/admin/rooms/{slug}/owner {person} 다.
func (s *Server) handleAdminRoomOwner(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	raw, ok := readBody(w, r, 4<<10)
	if !ok {
		return
	}
	s.adminDo(w, r, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		var req struct {
			Person string `json:"person"`
		}
		if aerr := parseBody(raw, &req, false); aerr != nil {
			return nil, aerr, nil
		}
		room, aerr, err := adminRoom(r, tx)
		if aerr != nil || err != nil {
			return nil, aerr, err
		}
		if aerr, err := roomTarget(tx, req.Person); aerr != nil || err != nil {
			return nil, aerr, err
		}
		if member, err := tx.IsRoomMember(room.ID, req.Person); err != nil {
			return nil, nil, err
		} else if !member { // 관리자가 비참여자를 참여시켜 방 기록을 읽는 경로를 막는다
			return nil, errf(http.StatusBadRequest, "not_member", "owner 는 현재 참여자 중에서만 지정할 수 있다"), nil
		}
		if err := tx.SetRoomOwner(room.ID, req.Person); err != nil {
			if ae := roomErr(err); ae != nil {
				return nil, ae, nil
			}
			return nil, nil, err
		}
		if err := tx.Audit(c.person, "room.owner_set", room.Slug, c.ip, map[string]any{"person": req.Person, "from": room.Owner}); err != nil {
			return nil, nil, err
		}
		if _, err := tx.InsertRoomSystem(room.ID, "owner 지정", fmt.Sprintf("관리자가 %s 을(를) owner 로 지정했다.", req.Person)); err != nil {
			return nil, nil, err
		}
		return map[string]string{"owner": req.Person}, nil, nil
	})
}

// handleAdminRoomMemberRemove 는 POST /console/api/admin/rooms/{slug}/members/{p}/remove 다.
func (s *Server) handleAdminRoomMemberRemove(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.adminDo(w, r, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		room, aerr, err := adminRoom(r, tx)
		if aerr != nil || err != nil {
			return nil, aerr, err
		}
		target := r.PathValue("p")
		removed, _, err := tx.RemoveRoomMember(room.ID, target)
		if err != nil {
			return nil, nil, err
		}
		if !removed {
			return nil, errf(http.StatusNotFound, "not_member", "방 참여자가 아니다"), nil
		}
		if err := tx.Audit(c.person, "room.member_remove", room.Slug, c.ip, map[string]any{"person": target, "via": "admin"}); err != nil {
			return nil, nil, err
		}
		return map[string]string{"person": target}, nil, nil
	})
}
