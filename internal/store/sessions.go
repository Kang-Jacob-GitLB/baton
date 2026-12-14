package store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	StateActive = "active"
	StateIdle   = "idle"
	StateEnded  = "ended"

	// SessionIdleAfter 는 무신호 idle 전이 시간, SessionEndAfter 는 ended 전이 시간이다(PLAN 5.5).
	SessionIdleAfter = 24 * time.Hour
	SessionEndAfter  = 7 * 24 * time.Hour
)

// Session 은 서버가 아는 세션 한 건이다.
type Session struct {
	ID              int64
	Name            string
	Person          string
	Host            string
	Project         string
	N               int
	ProjectKey      string
	ClaudeSessionID string
	State           string
	Created         time.Time
	LastSeen        time.Time
	WakeCursor      int64
	LastWakeAt      time.Time // 클라이언트가 보고한 메시지 턴 시작 시각(턴 판정용)
	LastNotifiedAt  time.Time // 서버가 /wait 로 마지막 wake 를 통지한 시각(합치기용)
	LastHumanAt     time.Time
	Kind            string // claude | console(사람별 가짜 발신 세션 `<사람>.console`)
	Features        string // 클라이언트가 등록·heartbeat 로 알린 기능 목록(쉼표 구분, 예: "rooms")
}

// HasFeature 는 세션이 그 기능을 알린 적이 있는지 알려 준다.
func (s Session) HasFeature(f string) bool {
	for _, x := range strings.Split(s.Features, ",") {
		if x == f {
			return true
		}
	}
	return false
}

// MaxLiveSessions 는 사람당 살아 있는(ended 아님) 세션 상한이다.
const MaxLiveSessions = 16

// ErrTooManySessions 는 살아 있는 세션이 상한에 도달했을 때 돌려준다.
var ErrTooManySessions = errors.New("살아 있는 세션이 상한(16개)에 도달했다")

func (t *Tx) liveCount(person string) (int, error) {
	var n int
	err := t.tx.QueryRow(`SELECT COUNT(*) FROM sessions WHERE person=? AND state<>'ended' AND kind='claude'`, person).Scan(&n)
	return n, err
}

// checkRoom 은 새로 살아 있는 세션을 하나 늘려도 되는지 검사한다.
// 상한이면 idle 세션 중 last_seen 이 가장 오래된 것을 종료(session.evicted)하고 진행한다.
// active 세션만으로 찬 경우에만 ErrTooManySessions.
func (t *Tx) checkRoom(person string) error {
	n, err := t.liveCount(person)
	if err != nil {
		return err
	}
	if n < MaxLiveSessions {
		return nil
	}
	var id int64
	var name string
	err = t.tx.QueryRow(`SELECT id, name FROM sessions WHERE person=? AND state='idle' AND kind='claude' ORDER BY last_seen, id LIMIT 1`, person).Scan(&id, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTooManySessions
	}
	if err != nil {
		return err
	}
	if err := t.EndSession(id); err != nil {
		return err
	}
	if err := t.Audit(person, "session.evicted", name, "", nil); err != nil {
		return err
	}
	// 그 이름을 새로 받은 세션이 옛 세션의 미배달 메시지를 이어받지 않게 DLQ(evicted)로 보낸다.
	if _, err := t.DeadLetterFor(name, "evicted", "세션이 상한 때문에 정리돼", "세션 상한 축출"); err != nil {
		return err
	}
	others, err := t.LiveSessions(person, "", "")
	if err != nil {
		return err
	}
	tid := NewULID(t.now)
	for _, o := range others {
		if o.ID == id {
			continue
		}
		if _, err := t.InsertSystem(tid, o.Name, "세션 정리",
			fmt.Sprintf("세션 %s 이(가) 상한 때문에 정리됐다.", name), 0); err != nil {
			return err
		}
	}
	return nil
}

// Live 는 idle 포함 살아 있는 세션인지 알려 준다.
func (s Session) Live() bool { return s.State != StateEnded }

const sessionCols = `id, name, person, host, project, n, project_key, claude_session_id, state, created, last_seen, wake_cursor, last_wake_at, last_human_at, last_notified_at, kind, features`

type rowScanner interface{ Scan(...any) error }

func scanSession(r rowScanner) (Session, error) {
	var s Session
	var cr, ls, lw, lh, ln int64
	err := r.Scan(&s.ID, &s.Name, &s.Person, &s.Host, &s.Project, &s.N, &s.ProjectKey, &s.ClaudeSessionID,
		&s.State, &cr, &ls, &s.WakeCursor, &lw, &lh, &ln, &s.Kind, &s.Features)
	if err != nil {
		return Session{}, err
	}
	s.Created, s.LastSeen, s.LastWakeAt, s.LastHumanAt, s.LastNotifiedAt = fromTS(cr), fromTS(ls), fromTS(lw), fromTS(lh), fromTS(ln)
	return s, nil
}

func (t *Tx) oneSession(where string, args ...any) (Session, bool, error) {
	s, err := scanSession(t.tx.QueryRow(`SELECT `+sessionCols+` FROM sessions WHERE `+where+` LIMIT 1`, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, false, nil
	}
	return s, err == nil, err
}

func (t *Tx) manySessions(where string, args ...any) ([]Session, error) {
	rows, err := t.tx.Query(`SELECT `+sessionCols+` FROM sessions WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		s, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// NormalizeLabel 은 호스트·프로젝트 이름을 `[a-z0-9-]` 20자 이하로 정규화한다(PLAN 5.5).
// 허용 문자만으로 된 이름은 예전 그대로다. 허용 밖 문자(비ASCII 포함)가 있으면 그 연속을 `-` 하나로 접고
// 앞뒤 `-` 를 뗀다. 결과가 비면(한글만 등) 원래 이름의 해시 앞 6자 `h-xxxxxx` 로 대신한다(같은 입력은 늘 같은 값).
func NormalizeLabel(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return "unknown"
	}
	var b strings.Builder
	dirty := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
			continue
		}
		dirty = true
		if !strings.HasSuffix(b.String(), "-") {
			b.WriteByte('-')
		}
	}
	out := b.String()
	if dirty {
		out = strings.Trim(out, "-")
		if len(out) > 20 {
			out = strings.TrimRight(out[:20], "-")
		}
		if out == "" {
			sum := sha256.Sum256([]byte(s))
			return "h-" + hex.EncodeToString(sum[:])[:6]
		}
		return out
	}
	if len(out) > 20 {
		out = out[:20]
	}
	return out
}

// NormalizeHost 는 짧은 hostname(첫 `.` 앞)을 정규화한다.
func NormalizeHost(s string) string {
	if i := strings.Index(s, "."); i > 0 {
		s = s[:i]
	}
	return NormalizeLabel(s)
}

func newSessionKey() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// ValidSessionKey 는 session_key 형식(hex 32자)을 검사한다.
func ValidSessionKey(k string) bool {
	if len(k) != 32 {
		return false
	}
	for _, c := range k {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// RegisterInput 은 세션 등록 입력이다. host·project 는 원본이며 여기서 정규화한다.
type RegisterInput struct {
	Person          string
	ClaudeSessionID string
	Host            string
	Project         string
	ProjectKey      string
	PrevKey         string
	TokenHash       string // 등록에 쓴 토큰의 해시(회수 시 세션 종료용)
}

func (t *Tx) liveHolder(name string) (Session, bool, error) {
	return t.oneSession(`name=? AND state<>'ended'`, name)
}

func (t *Tx) revive(id int64, claudeSID, newKey, tokenHash string) error {
	if newKey != "" {
		_, err := t.tx.Exec(`UPDATE sessions SET state='active', last_seen=?, claude_session_id=?, key_hash=?, token_hash=? WHERE id=?`,
			ts(t.now), claudeSID, HashKey(newKey), tokenHash, id)
		return err
	}
	_, err := t.tx.Exec(`UPDATE sessions SET state='active', last_seen=?, claude_session_id=?, token_hash=? WHERE id=?`,
		ts(t.now), claudeSID, tokenHash, id)
	return err
}

// RegisterSession 은 PLAN 5.5 의 이름 부여 규칙으로 세션을 등록하고 session_key 평문을 돌려준다.
//  1. prev_session_key 가 같은 사람의 세션이면 그 세션을 이어받는다(키 유지).
//     이전 세션이 이미 ended 라면 그 이름을 다른 살아 있는 세션이 쥐지 않았을 때만 되살린다.
//  2. 같은 claude_session_id(resume)면 원래 이름을 재사용한다. 점유 중이면 새 최소 n.
//  3. 그 밖에는 사람·호스트·프로젝트의 비어 있는 최소 n.
func (t *Tx) RegisterSession(in RegisterInput) (Session, string, error) {
	host, project := NormalizeHost(in.Host), NormalizeLabel(in.Project)

	if ValidSessionKey(in.PrevKey) {
		prev, ok, err := t.oneSession(`key_hash=?`, HashKey(in.PrevKey))
		if err != nil {
			return Session{}, "", err
		}
		if ok && prev.Person == in.Person {
			free := true
			if !prev.Live() {
				h, held, err := t.liveHolder(prev.Name)
				if err != nil {
					return Session{}, "", err
				}
				free = !held || h.ID == prev.ID
			}
			if free {
				if !prev.Live() {
					if err := t.checkRoom(in.Person); err != nil {
						return Session{}, "", err
					}
				}
				if err := t.revive(prev.ID, in.ClaudeSessionID, "", in.TokenHash); err != nil {
					return Session{}, "", err
				}
				s, _, err := t.oneSession(`id=?`, prev.ID)
				return s, in.PrevKey, err
			}
		}
	}

	key, err := newSessionKey()
	if err != nil {
		return Session{}, "", err
	}

	old, ok, err := t.oneSession(`person=? AND claude_session_id=? ORDER BY id DESC`, in.Person, in.ClaudeSessionID)
	if err != nil {
		return Session{}, "", err
	}
	// 종료된 세션의 resume 만 같은 행을 되살린다. 살아 있는 세션은 claude_session_id 만으로 재키하지 않는다
	// (재키는 prev_session_key 가 맞을 때만). 이름이 점유 중이면 새 최소 n 을 받는다.
	if ok && !old.Live() {
		_, held, err := t.liveHolder(old.Name)
		if err != nil {
			return Session{}, "", err
		}
		if !held {
			if err := t.checkRoom(in.Person); err != nil {
				return Session{}, "", err
			}
			if err := t.revive(old.ID, in.ClaudeSessionID, key, in.TokenHash); err != nil {
				return Session{}, "", err
			}
			s, _, err := t.oneSession(`id=?`, old.ID)
			return s, key, err
		}
	}

	if err := t.checkRoom(in.Person); err != nil {
		return Session{}, "", err
	}
	live, err := t.manySessions(`person=? AND host=? AND project=? AND state<>'ended'`, in.Person, host, project)
	if err != nil {
		return Session{}, "", err
	}
	used := map[int]bool{}
	for _, s := range live {
		used[s.N] = true
	}
	n := 1
	for used[n] {
		n++
	}
	name := fmt.Sprintf("%s.%s.%s#%d", in.Person, host, project, n)
	res, err := t.tx.Exec(`INSERT INTO sessions(name, person, host, project, n, project_key, claude_session_id, key_hash, token_hash, state, created, last_seen)
		VALUES(?,?,?,?,?,?,?,?,?,'active',?,?)`,
		name, in.Person, host, project, n, in.ProjectKey, in.ClaudeSessionID, HashKey(key), in.TokenHash, ts(t.now), ts(t.now))
	if err != nil {
		return Session{}, "", err
	}
	id, _ := res.LastInsertId()
	s, _, err := t.oneSession(`id=?`, id)
	return s, key, err
}

// SessionByKey 는 session_key 평문으로 세션을 찾는다(상태 무관).
func (t *Tx) SessionByKey(key string) (Session, bool, error) {
	if !ValidSessionKey(key) {
		return Session{}, false, nil
	}
	return t.oneSession(`key_hash=?`, HashKey(key))
}

func (t *Tx) SessionByID(id int64) (Session, bool, error) { return t.oneSession(`id=?`, id) }

// SessionByName 은 그 이름의 살아 있는 보유자를, 없으면 가장 최근 세션을 돌려준다.
func (t *Tx) SessionByName(name string) (Session, bool, error) {
	return t.oneSession(`name=? ORDER BY (state<>'ended') DESC, id DESC`, name)
}

// LiveSessions 는 조건에 맞는 살아 있는 Claude 세션(콘솔 가짜 세션 제외)을 이름순으로 돌려준다. 빈 문자열은 조건 없음이다.
func (t *Tx) LiveSessions(person, host, project string) ([]Session, error) {
	where, args := `state<>'ended' AND kind='claude'`, []any{}
	if person != "" {
		where += ` AND person=?`
		args = append(args, person)
	}
	if host != "" {
		where += ` AND host=?`
		args = append(args, host)
	}
	if project != "" {
		where += ` AND project=?`
		args = append(args, project)
	}
	return t.manySessions(where+` ORDER BY person, host, project, n`, args...)
}

// TouchSession 은 last_seen 을 갱신하고 idle 이면 active 로 되돌린다.
// human 이면 last_human_at 을, mailTurn 이면 last_wake_at(메시지 턴 시작)을 now 로 기록한다.
// 둘 다 오면 사람 입력이 우선이다(mailTurn 무시).
func (t *Tx) TouchSession(id int64, human, mailTurn bool) error {
	q := `UPDATE sessions SET last_seen=?, state='active'`
	args := []any{ts(t.now)}
	switch {
	case human:
		q += `, last_human_at=?`
		args = append(args, ts(t.now))
	case mailTurn:
		q += `, last_wake_at=?`
		args = append(args, ts(t.now))
	}
	q += ` WHERE id=? AND state<>'ended'`
	args = append(args, id)
	_, err := t.tx.Exec(q, args...)
	return err
}

func (t *Tx) EndSession(id int64) error {
	_, err := t.tx.Exec(`UPDATE sessions SET state='ended' WHERE id=?`, id)
	return err
}

// SweepSessions 는 무신호 세션을 idle(24h)·ended(7d)로 전이시키고 전이한 건수를 돌려준다.
func (t *Tx) SweepSessions() (idled, ended int64, err error) {
	r, err := t.tx.Exec(`UPDATE sessions SET state='ended' WHERE state<>'ended' AND kind='claude' AND last_seen<?`,
		ts(t.now.Add(-SessionEndAfter)))
	if err != nil {
		return 0, 0, err
	}
	ended, _ = r.RowsAffected()
	r, err = t.tx.Exec(`UPDATE sessions SET state='idle' WHERE state='active' AND kind='claude' AND last_seen<?`,
		ts(t.now.Add(-SessionIdleAfter)))
	if err != nil {
		return 0, 0, err
	}
	idled, _ = r.RowsAffected()
	return idled, ended, nil
}

// EndSessionsByToken 은 그 토큰으로 등록한 살아 있는 세션을 모두 ended 로 바꾸고 건수를 돌려준다.
func (t *Tx) EndSessionsByToken(tokenHash string) (int, error) {
	r, err := t.tx.Exec(`UPDATE sessions SET state='ended' WHERE token_hash=? AND state<>'ended'`, tokenHash)
	if err != nil {
		return 0, err
	}
	n, _ := r.RowsAffected()
	return int(n), nil
}

// EndSessionsByPerson 은 사람의 살아 있는 세션을 모두 종료한다(관리자용).
func (t *Tx) EndSessionsByPerson(person string) ([]string, error) {
	live, err := t.LiveSessions(person, "", "")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, s := range live {
		if err := t.EndSession(s.ID); err != nil {
			return nil, err
		}
		names = append(names, s.Name)
	}
	return names, nil
}

// EndSessionByName 은 그 이름을 쥔 살아 있는 세션을 종료한다. 없으면 ErrNotFound.
func (t *Tx) EndSessionByName(name string) error {
	s, ok, err := t.liveHolder(name)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	return t.EndSession(s.ID)
}

// endForRevokedToken 은 회수한 토큰의 세션을 종료하고, 그 사람에게 활성 토큰이 더 없으면
// token_hash 가 빈 세션(v1 에서 넘어온 세션)도 함께 종료한다. 종료한 세션 수를 돌려준다.
func (t *Tx) endForRevokedToken(hash, person string) (int, error) {
	n, err := t.EndSessionsByToken(hash)
	if err != nil {
		return 0, err
	}
	var active int
	if err := t.tx.QueryRow(`SELECT COUNT(*) FROM tokens WHERE person=? AND revoked=0 AND expires>?`, person, ts(t.now)).Scan(&active); err != nil {
		return 0, err
	}
	if active == 0 {
		r, err := t.tx.Exec(`UPDATE sessions SET state='ended' WHERE person=? AND token_hash='' AND state<>'ended' AND kind='claude'`, person)
		if err != nil {
			return 0, err
		}
		m, _ := r.RowsAffected()
		n += int(m)
	}
	return n, nil
}

// KnownFeatures 는 서버가 저장하는 클라이언트 기능 이름이다(모르는 이름은 버린다).
var KnownFeatures = map[string]bool{"rooms": true, "files": true, "files-large": true}

// NormalizeFeatures 는 요청의 features 를 알려진 이름만, 중복 없이, 정렬해 쉼표로 합친다.
func NormalizeFeatures(in []string) string {
	seen := map[string]bool{}
	var out []string
	for _, f := range in {
		f = strings.ToLower(strings.TrimSpace(f))
		if KnownFeatures[f] && !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// SetSessionFeatures 는 세션이 알린 기능 목록을 덮어쓴다(등록·heartbeat 가 부른다).
func (t *Tx) SetSessionFeatures(id int64, features string) error {
	_, err := t.tx.Exec(`UPDATE sessions SET features=? WHERE id=?`, features, id)
	return err
}
