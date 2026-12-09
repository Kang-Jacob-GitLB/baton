package store

import (
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// 이름 붙은 방(docs/ROOMS-PLAN.md). 방 글은 messages 한 행(room_id<>0)이고, 접근은 수신 행이 아니라 room_members 로 판정한다.

const (
	RoomPublic  = "public"
	RoomPrivate = "private"

	RoleOwner  = "owner"
	RoleMember = "member"

	// 한도(ROOMS-PLAN 4절).
	MaxRoomMembers    = 64  // 방당 참여자
	MaxOwnedRooms     = 20  // 사람당 owner 로 가질 수 있는 보관 안 한 방
	MaxRoomsPerPerson = 50  // 사람당 참여 방
	MaxActiveRooms    = 200 // 보관하지 않은 방 전체
	MaxRoomsPerDay    = 10  // 사람당 하루 방 만들기
	RoomPageMax       = 100 // 기록 조회 한 쪽

	// RoomTopicMax 는 주제 길이 상한(글자 수)이다.
	RoomTopicMax = 120
)

var (
	ErrRoomExists     = errors.New("이미 있는 방 이름이다")
	ErrRoomName       = errors.New("방 이름이 잘못됐거나 예약어다")
	ErrRoomLimit      = errors.New("방 개수 한도를 넘었다")
	ErrRoomFull       = errors.New("방 참여자가 상한에 도달했다")
	ErrTooManyRooms   = errors.New("사람당 참여 방 상한에 도달했다")
	ErrTooManyOwned   = errors.New("사람당 만들 수 있는 방 상한에 도달했다")
	ErrAlreadyMember  = errors.New("이미 참여자다")
	ErrRoomNotFound   = errors.New("없는 방이다")
	ErrNotRoomMember  = errors.New("방 참여자가 아니다")
	ErrRoomArchived   = errors.New("보관된 방이다")
	ErrRoomRateExceed = errors.New("방 생성 한도를 넘었다")
)

var roomSlugRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)

var reservedRoomNames = map[string]bool{
	"all": true, "everyone": true, "here": true, "admin": true, "system": true, "console": true, "baton": true,
}

// ValidRoomSlug 는 방 저장 슬러그 형식을 검사한다: `^[a-z][a-z0-9-]{1,31}$`, 끝 `-`·`--` 금지.
func ValidRoomSlug(s string) bool {
	return roomSlugRe.MatchString(s) && !strings.HasSuffix(s, "-") && !strings.Contains(s, "--")
}

// Room 은 방 한 개다.
type Room struct {
	ID         int64
	Slug       string
	Topic      string
	Visibility string
	Owner      string
	Created    time.Time
	ArchivedAt time.Time
	AIStreak   int
	LastPostAt time.Time
}

// Archived 는 보관된 방인지 알려 준다.
func (r Room) Archived() bool { return !r.ArchivedAt.IsZero() }

// RoomMember 는 방 참여자 한 명이다.
type RoomMember struct {
	Person      string
	Role        string
	Joined      time.Time
	LastReadSeq int64
}

const roomCols = `id, slug, topic, visibility, owner, created, archived_at, ai_streak, last_post_at`

func scanRoom(r rowScanner) (Room, error) {
	var x Room
	var cr, ar, lp int64
	if err := r.Scan(&x.ID, &x.Slug, &x.Topic, &x.Visibility, &x.Owner, &cr, &ar, &x.AIStreak, &lp); err != nil {
		return Room{}, err
	}
	x.Created, x.ArchivedAt, x.LastPostAt = fromTS(cr), fromTS(ar), fromTS(lp)
	return x, nil
}

// RoomBySlug 는 슬러그로 방을 찾는다.
func (t *Tx) RoomBySlug(slug string) (Room, bool, error) {
	r, err := scanRoom(t.tx.QueryRow(`SELECT `+roomCols+` FROM rooms WHERE slug=?`, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return Room{}, false, nil
	}
	return r, err == nil, err
}

// RoomByID 는 id 로 방을 찾는다.
func (t *Tx) RoomByID(id int64) (Room, bool, error) {
	r, err := scanRoom(t.tx.QueryRow(`SELECT `+roomCols+` FROM rooms WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Room{}, false, nil
	}
	return r, err == nil, err
}

// CreateRoom 은 방을 만들고 만든 사람을 owner 로 넣는다. 이름 형식·예약어(기존 사람 id 와 같은 이름 포함)·중복·한도를 검사한다.
// 하루 한도는 감사 기록(room.create)으로 센다.
func (t *Tx) CreateRoom(slug, topic, visibility, owner string) (Room, error) {
	if !ValidRoomSlug(slug) || reservedRoomNames[slug] {
		return Room{}, ErrRoomName
	}
	if ok, err := t.PersonExists(slug); err != nil {
		return Room{}, err
	} else if ok {
		return Room{}, ErrRoomName
	}
	if visibility != RoomPublic && visibility != RoomPrivate {
		return Room{}, fmt.Errorf("visibility 는 public|private 여야 한다")
	}
	// 한도 검사가 이름 중복 검사보다 앞이다: 한도를 다 쓴 사용자가 오류 코드 차이로 남의 비공개 방 이름을 확인하지 못하게 한다.
	var n int
	if err := t.tx.QueryRow(`SELECT COUNT(*) FROM rooms WHERE archived_at=0`).Scan(&n); err != nil {
		return Room{}, err
	}
	if n >= MaxActiveRooms {
		return Room{}, ErrRoomLimit
	}
	if err := t.tx.QueryRow(`SELECT COUNT(*) FROM audit WHERE actor=? AND action='room.create' AND at>?`,
		owner, ts(t.now.Add(-24*time.Hour))).Scan(&n); err != nil {
		return Room{}, err
	}
	if n >= MaxRoomsPerDay {
		return Room{}, ErrRoomRateExceed
	}
	// 만들기 상한은 참여 수가 아니라 방 owner 로 가진 보관 안 한 방 수로 센다(참여만 많은 사람이 막히지 않고, 한 사람이 방을 쌓지 못한다).
	if err := t.tx.QueryRow(`SELECT COUNT(*) FROM rooms WHERE owner=? AND archived_at=0`, owner).Scan(&n); err != nil {
		return Room{}, err
	}
	if n >= MaxOwnedRooms {
		return Room{}, ErrTooManyOwned
	}
	if _, ok, err := t.RoomBySlug(slug); err != nil {
		return Room{}, err
	} else if ok {
		return Room{}, ErrRoomExists
	}
	res, err := t.tx.Exec(`INSERT INTO rooms(slug, topic, visibility, owner, created) VALUES(?,?,?,?,?)`,
		slug, topic, visibility, owner, ts(t.now))
	if err != nil {
		return Room{}, err
	}
	id, _ := res.LastInsertId()
	if _, err := t.tx.Exec(`INSERT INTO room_members(room_id, person, role, joined) VALUES(?,?,?,?)`, id, owner, RoleOwner, ts(t.now)); err != nil {
		return Room{}, err
	}
	r, _, err := t.RoomByID(id)
	return r, err
}

func (t *Tx) roomCountOf(person string) (int, error) {
	var n int
	err := t.tx.QueryRow(`SELECT COUNT(*) FROM room_members WHERE person=?`, person).Scan(&n)
	return n, err
}

// IsRoomMember 는 사람이 방의 현재 참여자인지 알려 준다(접근 판정의 유일한 근거).
func (t *Tx) IsRoomMember(roomID int64, person string) (bool, error) {
	var n int
	err := t.tx.QueryRow(`SELECT COUNT(*) FROM room_members WHERE room_id=? AND person=?`, roomID, person).Scan(&n)
	return n > 0, err
}

// RoomReadable 은 사람이 방의 글을 읽을 수 있는지 알려 준다: 공개 방이거나 현재 참여자다(읽기 가시성의 유일한 근거).
// 없는 방은 false 다. 쓰기 판정에는 IsRoomMember 를 쓴다.
func (t *Tx) RoomReadable(roomID int64, person string) (bool, error) {
	var n int
	err := t.tx.QueryRow(`SELECT COUNT(*) FROM rooms ro WHERE ro.id=? AND (ro.visibility=?
		OR EXISTS(SELECT 1 FROM room_members x WHERE x.room_id=ro.id AND x.person=?))`, roomID, RoomPublic, person).Scan(&n)
	return n > 0, err
}

// RoomRole 은 사람의 방 역할을 돌려준다. 참여자가 아니면 ok=false.
func (t *Tx) RoomRole(roomID int64, person string) (role string, ok bool, err error) {
	err = t.tx.QueryRow(`SELECT role FROM room_members WHERE room_id=? AND person=?`, roomID, person).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return role, err == nil, err
}

// RoomMembers 는 방 참여자를 들어온 순서로 돌려준다.
func (t *Tx) RoomMembers(roomID int64) ([]RoomMember, error) {
	rows, err := t.tx.Query(`SELECT person, role, joined, last_read_seq FROM room_members WHERE room_id=? ORDER BY joined, person`, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RoomMember
	for rows.Next() {
		var m RoomMember
		var j int64
		if err := rows.Scan(&m.Person, &m.Role, &j, &m.LastReadSeq); err != nil {
			return nil, err
		}
		m.Joined = fromTS(j)
		out = append(out, m)
	}
	return out, rows.Err()
}

// AddRoomMember 는 참여자를 넣는다. 읽음 커서는 현재 방 끝으로 둔다(기록은 전부 보이지만 안 읽음 배지가 폭주하지 않게).
func (t *Tx) AddRoomMember(roomID int64, person, role string) error {
	if ok, err := t.IsRoomMember(roomID, person); err != nil {
		return err
	} else if ok {
		return ErrAlreadyMember
	}
	var n int
	if err := t.tx.QueryRow(`SELECT COUNT(*) FROM room_members WHERE room_id=?`, roomID).Scan(&n); err != nil {
		return err
	}
	if n >= MaxRoomMembers {
		return ErrRoomFull
	}
	if cnt, err := t.roomCountOf(person); err != nil {
		return err
	} else if cnt >= MaxRoomsPerPerson {
		return ErrTooManyRooms
	}
	_, err := t.tx.Exec(`INSERT INTO room_members(room_id, person, role, joined, last_read_seq)
		VALUES(?,?,?,?,(SELECT COALESCE(MAX(seq),0) FROM messages WHERE room_id=? AND room_id<>0))`, roomID, person, role, ts(t.now), roomID)
	return err
}

// RemoveRoomMember 는 참여 행을 지우고 그 사람의 그 방 미배달 수신 행을 반송 없이 DLQ(left_room)로 옮긴다.
// 참여자가 아니었으면 removed=false. dlq 는 옮긴 수신 행 수다.
func (t *Tx) RemoveRoomMember(roomID int64, person string) (removed bool, dlq int, err error) {
	res, err := t.tx.Exec(`DELETE FROM room_members WHERE room_id=? AND person=?`, roomID, person)
	if err != nil {
		return false, 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, 0, nil
	}
	const pending = `person=? AND dlq_reason='' AND delivered_at=0 AND read_at=0 AND message_id IN (SELECT id FROM messages WHERE room_id=?)`
	if _, err := t.tx.Exec(`INSERT OR IGNORE INTO dlq(message_id, reason, at)
		SELECT message_id, 'left_room', ? FROM recipients WHERE `+pending, ts(t.now), person, roomID); err != nil {
		return true, 0, err
	}
	r, err := t.tx.Exec(`UPDATE recipients SET dlq_reason='left_room' WHERE `+pending, person, roomID)
	if err != nil {
		return true, 0, err
	}
	n, _ := r.RowsAffected()
	return true, int(n), nil
}

// RemoveFromAllRooms 는 사람을 모든 방에서 내보낸다(퇴사). 내보낸 방의 슬러그를 돌려준다.
func (t *Tx) RemoveFromAllRooms(person string) ([]string, error) {
	rows, err := t.tx.Query(`SELECT r.id, r.slug FROM room_members m JOIN rooms r ON r.id=m.room_id WHERE m.person=? ORDER BY r.id`, person)
	if err != nil {
		return nil, err
	}
	type idSlug struct {
		id   int64
		slug string
	}
	var rs []idSlug
	for rows.Next() {
		var x idSlug
		if err := rows.Scan(&x.id, &x.slug); err != nil {
			rows.Close()
			return nil, err
		}
		rs = append(rs, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []string
	for _, x := range rs {
		if _, _, err := t.RemoveRoomMember(x.id, person); err != nil {
			return nil, err
		}
		out = append(out, x.slug)
	}
	return out, nil
}

// SetRoomOwner 는 owner 를 바꾼다. 새 owner 는 현재 참여자여야 한다(아니면 ErrNotRoomMember).
func (t *Tx) SetRoomOwner(roomID int64, person string) error {
	if ok, err := t.IsRoomMember(roomID, person); err != nil {
		return err
	} else if !ok {
		return ErrNotRoomMember // 관리자가 비참여자를 참여시켜 방 기록을 읽는 경로를 만들지 않는다
	}
	if _, err := t.tx.Exec(`UPDATE room_members SET role='member' WHERE room_id=? AND role='owner' AND person<>?`, roomID, person); err != nil {
		return err
	}
	if _, err := t.tx.Exec(`UPDATE room_members SET role='owner' WHERE room_id=? AND person=?`, roomID, person); err != nil {
		return err
	}
	_, err := t.tx.Exec(`UPDATE rooms SET owner=? WHERE id=?`, person, roomID)
	return err
}

// ArchiveRoom 은 방을 보관한다(읽기 전용, 이름은 계속 예약). 이미 보관됐으면 false.
func (t *Tx) ArchiveRoom(roomID int64) (bool, error) {
	r, err := t.tx.Exec(`UPDATE rooms SET archived_at=? WHERE id=? AND archived_at=0`, ts(t.now), roomID)
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n > 0, nil
}

// SetRoomRead 는 읽음 커서를 앞으로만 옮긴다(방의 마지막 seq 를 넘지 않는다). 참여자가 아니면 아무 일도 하지 않는다.
func (t *Tx) SetRoomRead(roomID int64, person string, seq int64) error {
	_, err := t.tx.Exec(`UPDATE room_members SET last_read_seq=MAX(last_read_seq, MIN(?, (SELECT COALESCE(MAX(seq),0) FROM messages WHERE room_id=? AND room_id<>0)))
		WHERE room_id=? AND person=?`, seq, roomID, roomID, person)
	if err != nil {
		return err
	}
	// 방에서 읽은 곳까지의 내 콘솔 수신함 언급 행도 읽음으로 찍는다(콘솔 수신함 알림·(N)이 같이 줄어든다). Claude 세션 행은 건드리지 않는다.
	_, err = t.tx.Exec(`UPDATE recipients SET read_at=?, read_via='console', delivered_at=CASE WHEN delivered_at=0 THEN ? ELSE delivered_at END
		WHERE person=? AND session_name=? AND read_at=0 AND dlq_reason='' AND message_id IN (
			SELECT m.id FROM messages m JOIN room_members rm ON rm.room_id=m.room_id AND rm.person=?
			WHERE m.room_id=? AND m.room_id<>0 AND m.seq<=rm.last_read_seq)`,
		ts(t.now), ts(t.now), person, person+".console", person, roomID)
	return err
}

// SetRoomStreak 는 방의 AI 연속 글 수를 기록한다.
func (t *Tx) SetRoomStreak(roomID int64, streak int) error {
	_, err := t.tx.Exec(`UPDATE rooms SET ai_streak=? WHERE id=?`, streak, roomID)
	return err
}

// TouchRoomPost 는 방의 마지막 글 시각을 now 로 둔다.
func (t *Tx) TouchRoomPost(roomID int64) error {
	_, err := t.tx.Exec(`UPDATE rooms SET last_post_at=? WHERE id=?`, ts(t.now), roomID)
	return err
}

// CountRoomPosts 는 방에 since 이후 사람·AI 가 쓴 글 수다(system 제외). 방 속도 한도용이다.
func (t *Tx) CountRoomPosts(roomID int64, since time.Time) (int, error) {
	var n int
	err := t.tx.QueryRow(`SELECT COUNT(*) FROM messages WHERE room_id=? AND room_id<>0 AND kind<>'system' AND created_at>?`, roomID, ts(since)).Scan(&n)
	return n, err
}

// InsertRoomSystem 은 방 타임라인에 system 글을 한 개 넣는다(수신 행 없음, 아무도 깨우지 않는다).
func (t *Tx) InsertRoomSystem(roomID int64, subject, text string) (Message, error) {
	id := NewULID(t.now)
	return t.InsertMessage(Message{
		ID: id, ThreadID: id, FromPerson: "system", FromSession: "system", Kind: KindSystem,
		Subject: subject, Text: text, TTLSeconds: int(DefaultTTL / time.Second), ExpiresAt: t.now.Add(DefaultTTL),
		Origin: "system", CreatedAt: t.now, RoomID: roomID,
	})
}

// RoomMessages 는 방 글을 seq 오름차순으로 돌려준다. before>0 이면 seq<before 인 것 중 가장 새로운 limit 건이다.
// more 는 더 오래된 글이 남았는지다. 부작용이 없다(읽음 커서를 옮기지 않는다).
func (t *Tx) RoomMessages(roomID int64, before int64, limit int) (msgs []Message, more bool, err error) {
	if limit < 1 || limit > RoomPageMax {
		limit = RoomPageMax
	}
	q := `SELECT ` + msgCols + ` FROM messages m WHERE m.room_id=? AND m.room_id<>0`
	args := []any{roomID}
	if before > 0 {
		q += ` AND m.seq<?`
		args = append(args, before)
	}
	q += ` ORDER BY m.seq DESC LIMIT ?`
	args = append(args, limit+1)
	ms, err := t.queryMessages(q, args...)
	if err != nil {
		return nil, false, err
	}
	if len(ms) > limit {
		more = true
		ms = ms[:limit]
	}
	for i, j := 0, len(ms)-1; i < j; i, j = i+1, j-1 {
		ms[i], ms[j] = ms[j], ms[i]
	}
	return ms, more, nil
}

// MessageRoom 은 메시지의 room_id 를 돌려준다(없는 메시지는 0).
func (t *Tx) MessageRoom(id string) (int64, error) {
	var room int64
	err := t.tx.QueryRow(`SELECT room_id FROM messages WHERE id=?`, id).Scan(&room)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return room, err
}

// threadRoom 은 스레드가 속한 방 id 다(방 글 스레드가 아니면 0). 한 스레드는 한 방에서만 이어진다.
func (t *Tx) threadRoom(threadID string) (int64, error) {
	var room int64
	err := t.tx.QueryRow(`SELECT COALESCE(MAX(room_id),0) FROM messages WHERE thread_id=?`, threadID).Scan(&room)
	return room, err
}

// RoomInfo 는 방 목록의 한 항목이다(사람 기준).
type RoomInfo struct {
	Room
	Members  int
	Member   bool
	Role     string
	Unread   int
	Mentions int
}

// RoomsFor 는 사람이 참여한 방과 스스로 들어갈 수 있는 공개 방(보관 안 한 것)을 마지막 글 순으로 돌려준다.
func (t *Tx) RoomsFor(person string) ([]RoomInfo, error) {
	return t.roomInfos(person, `WHERE r.id IN (SELECT room_id FROM room_members WHERE person=?) OR (r.visibility='public' AND r.archived_at=0)`, person)
}

// AllRooms 는 관리 화면용 전체 방이다(제목·본문은 읽지 않는다).
func (t *Tx) AllRooms() ([]RoomInfo, error) {
	return t.roomInfos("", ``)
}

func (t *Tx) roomInfos(person, where string, args ...any) ([]RoomInfo, error) {
	rows, err := t.tx.Query(`SELECT r.id, r.slug, r.topic, r.visibility, r.owner, r.created, r.archived_at, r.ai_streak, r.last_post_at,
			(SELECT COUNT(*) FROM room_members m WHERE m.room_id=r.id)
		FROM rooms r `+where+` ORDER BY r.last_post_at DESC, r.id DESC`, args...)
	if err != nil {
		return nil, err
	}
	var out []RoomInfo
	for rows.Next() {
		var x RoomInfo
		var cr, ar, lp int64
		if err := rows.Scan(&x.ID, &x.Slug, &x.Topic, &x.Visibility, &x.Owner, &cr, &ar, &x.AIStreak, &lp, &x.Members); err != nil {
			rows.Close()
			return nil, err
		}
		x.Created, x.ArchivedAt, x.LastPostAt = fromTS(cr), fromTS(ar), fromTS(lp)
		out = append(out, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if person == "" {
		return out, nil
	}
	unread, err := t.roomUnread(person)
	if err != nil {
		return nil, err
	}
	mentions, err := t.roomMentions(person)
	if err != nil {
		return nil, err
	}
	for i := range out {
		role, ok, err := t.RoomRole(out[i].ID, person)
		if err != nil {
			return nil, err
		}
		out[i].Member, out[i].Role = ok, role
		if ok {
			out[i].Unread, out[i].Mentions = unread[out[i].ID], mentions[out[i].ID]
		}
	}
	return out, nil
}

// roomUnread 는 사람의 방별 안 읽은 글 수다(본인 글 제외).
func (t *Tx) roomUnread(person string) (map[int64]int, error) {
	rows, err := t.tx.Query(`SELECT rm.room_id, COUNT(m.seq) FROM room_members rm
		LEFT JOIN messages m ON m.room_id=rm.room_id AND m.room_id<>0 AND m.seq>rm.last_read_seq AND m.from_person<>rm.person
		WHERE rm.person=? GROUP BY rm.room_id`, person)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// roomMentions 는 사람의 방별 안 읽은 언급(수신 행) 수다.
func (t *Tx) roomMentions(person string) (map[int64]int, error) {
	// 언급 수 = 내 수신 행이 달린 방 글 중 읽음 커서(last_read_seq) 뒤의 글 수다. 방에서 읽으면 줄어든다.
	rows, err := t.tx.Query(`SELECT m.room_id, COUNT(DISTINCT m.id) FROM recipients r JOIN messages m ON m.id=r.message_id
		JOIN room_members rm ON rm.room_id=m.room_id AND rm.person=r.person
		WHERE r.person=? AND m.room_id<>0 AND m.seq>rm.last_read_seq AND r.dlq_reason='' GROUP BY m.room_id`, person)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// RecipientWakes 는 메시지의 수신 행별 깨우기 여부(wake=1)다.
func (t *Tx) RecipientWakes(id string) (map[string]bool, error) {
	rows, err := t.tx.Query(`SELECT session_name, wake FROM recipients WHERE message_id=?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var n string
		var w int
		if err := rows.Scan(&n, &w); err != nil {
			return nil, err
		}
		out[n] = w != 0
	}
	return out, rows.Err()
}

// CountRoomWakes 는 방에 since 이후 만들어진 깨우기 수신 행(wake=1) 수다. 방 깨우기 예산용이다.
// `<사람>.console` 행은 세션을 깨우지 않으므로 세지 않는다.
func (t *Tx) CountRoomWakes(roomID int64, since time.Time) (int, error) {
	var n int
	err := t.tx.QueryRow(`SELECT COUNT(*) FROM recipients r JOIN messages m ON m.id=r.message_id
		WHERE m.room_id=? AND m.room_id<>0 AND m.created_at>? AND r.wake=1 AND r.session_name NOT LIKE '%.console'`, roomID, ts(since)).Scan(&n)
	return n, err
}

// CountRoomWakesBy 는 CountRoomWakes 중 발신 사람이 person 인 것이다(발신자별 깨우기 몫).
func (t *Tx) CountRoomWakesBy(roomID int64, person string, since time.Time) (int, error) {
	var n int
	err := t.tx.QueryRow(`SELECT COUNT(*) FROM recipients r JOIN messages m ON m.id=r.message_id
		WHERE m.room_id=? AND m.room_id<>0 AND m.from_person=? AND m.created_at>? AND r.wake=1 AND r.session_name NOT LIKE '%.console'`,
		roomID, person, ts(since)).Scan(&n)
	return n, err
}

// LiveSessionsOf 는 사람들의 살아 있는 Claude 세션을 사람·host·project·n 순으로 돌려준다(방에서 언급할 수 있는 세션).
func (t *Tx) LiveSessionsOf(people []string) ([]Session, error) {
	var out []Session
	for _, p := range people {
		ss, err := t.LiveSessions(p, "", "")
		if err != nil {
			return nil, err
		}
		out = append(out, ss...)
	}
	return out, nil
}
