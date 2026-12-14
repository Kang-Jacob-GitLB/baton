// Package store 는 baton 서버의 SQLite 저장소다(PLAN 5.9).
// WAL + synchronous=FULL, 파일 0600. 연결은 1개로 고정해 모든 트랜잭션을 직렬화한다.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrExists   = errors.New("이미 존재한다")
	ErrNotFound = errors.New("찾을 수 없다")
)

// DB 는 저장소 핸들이다. Clock 은 테스트에서 시각을 주입할 때 쓴다.
type DB struct {
	sql      *sql.DB
	Clock    func() time.Time
	tokenGen atomic.Int64 // 이 프로세스가 토큰 테이블을 바꿀 때마다 올라간다(활성 토큰 캐시 무효화용)
}

// TokenGen 은 토큰 변경 세대다. 다른 프로세스(admin CLI)의 변경은 Tx.DataVersion 으로 본다.
func (d *DB) TokenGen() int64 { return d.tokenGen.Load() }

// Tx 는 한 트랜잭션이다. now 는 트랜잭션 시작 시각으로 고정된다.
type Tx struct {
	tx     *sql.Tx
	now    time.Time
	tokens bool // 이 트랜잭션이 토큰 테이블을 바꿨다
}

// Now 는 트랜잭션 기준 시각이다.
func (t *Tx) Now() time.Time { return t.now }

// 시각은 UnixNano 정수로 저장하고 0 은 "없음"이다.
func ts(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func fromTS(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n).UTC()
}

// Open 은 DB 파일을 0600 으로 만들고(없으면) 열어 마이그레이션한다.
func Open(path string) (*DB, error) {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(FULL)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Set("_txlock", "immediate")
	dsn := "file:" + (&url.URL{Path: path}).EscapedPath() + "?" + q.Encode()
	s, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	s.SetMaxOpenConns(1)
	d := &DB{sql: s, Clock: func() time.Time { return time.Now().UTC() }}
	if err := d.migrate(); err != nil {
		s.Close()
		return nil, fmt.Errorf("마이그레이션: %w", err)
	}
	return d, nil
}

func (d *DB) Close() error { return d.sql.Close() }

// Now 는 DB 시계의 현재 시각이다.
func (d *DB) Now() time.Time { return d.Clock().UTC() }

// Update 는 fn 을 한 트랜잭션으로 실행한다. fn 이 오류를 돌려주면 롤백한다.
func (d *DB) Update(fn func(*Tx) error) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	t := &Tx{tx: tx, now: d.Now()}
	if err := fn(t); err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if t.tokens {
		d.tokenGen.Add(1)
	}
	return nil
}

// View 는 fn 을 읽기 전용 트랜잭션으로 실행한다. 연결을 고정하고 `PRAGMA query_only` 를 켜서
// 쓰기를 시도하면 오류가 난다. 끝나면 반드시 끈다(연결이 하나뿐이라 안 끄면 이후 Update 가 막힌다).
func (d *DB) View(fn func(*Tx) error) error {
	ctx := context.Background()
	conn, err := d.sql.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA query_only=1`); err != nil {
		return err
	}
	defer conn.ExecContext(ctx, `PRAGMA query_only=0`)
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return fn(&Tx{tx: tx, now: d.Now()})
}

var migrations = []string{
	// v1
	`CREATE TABLE persons(
		id TEXT PRIMARY KEY,
		created INTEGER NOT NULL
	);
	CREATE TABLE tokens(
		hash TEXT PRIMARY KEY,
		person TEXT NOT NULL REFERENCES persons(id),
		prefix TEXT NOT NULL,
		issued INTEGER NOT NULL,
		expires INTEGER NOT NULL,
		revoked INTEGER NOT NULL DEFAULT 0,
		last_used INTEGER NOT NULL DEFAULT 0,
		last_ip TEXT NOT NULL DEFAULT '',
		last_host TEXT NOT NULL DEFAULT ''
	);
	CREATE TABLE sessions(
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		person TEXT NOT NULL,
		host TEXT NOT NULL,
		project TEXT NOT NULL,
		n INTEGER NOT NULL,
		project_key TEXT NOT NULL DEFAULT '',
		claude_session_id TEXT NOT NULL,
		key_hash TEXT NOT NULL UNIQUE,
		state TEXT NOT NULL,
		created INTEGER NOT NULL,
		last_seen INTEGER NOT NULL,
		wake_cursor INTEGER NOT NULL DEFAULT 0,
		last_wake_at INTEGER NOT NULL DEFAULT 0,
		last_human_at INTEGER NOT NULL DEFAULT 0
	);
	CREATE UNIQUE INDEX sessions_live_name ON sessions(name) WHERE state <> 'ended';
	CREATE INDEX sessions_claude ON sessions(person, claude_session_id);
	CREATE INDEX sessions_triple ON sessions(person, host, project);
	CREATE TABLE messages(
		seq INTEGER PRIMARY KEY AUTOINCREMENT,
		id TEXT NOT NULL UNIQUE,
		thread_id TEXT NOT NULL,
		reply_to TEXT NOT NULL DEFAULT '',
		from_person TEXT NOT NULL,
		from_session TEXT NOT NULL,
		from_sid INTEGER NOT NULL DEFAULT 0,
		kind TEXT NOT NULL,
		subject TEXT NOT NULL,
		body TEXT NOT NULL,
		ack_required INTEGER NOT NULL DEFAULT 0,
		ttl_seconds INTEGER NOT NULL,
		expires_at INTEGER NOT NULL,
		dedup_key TEXT NOT NULL DEFAULT '',
		origin TEXT NOT NULL,
		ai_hop INTEGER NOT NULL DEFAULT 0,
		auto INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL
	);
	CREATE INDEX messages_thread ON messages(thread_id, seq);
	CREATE INDEX messages_from ON messages(from_sid, created_at);
	CREATE TABLE recipients(
		message_id TEXT NOT NULL REFERENCES messages(id),
		session_name TEXT NOT NULL,
		delivered_at INTEGER NOT NULL DEFAULT 0,
		acked_at INTEGER NOT NULL DEFAULT 0,
		dlq_reason TEXT NOT NULL DEFAULT '',
		PRIMARY KEY(message_id, session_name)
	);
	CREATE INDEX recipients_name ON recipients(session_name);
	CREATE TABLE threads(
		thread_id TEXT PRIMARY KEY,
		ai_hop INTEGER NOT NULL DEFAULT 0,
		frozen INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE dedup(
		person TEXT NOT NULL,
		key TEXT NOT NULL,
		message_id TEXT NOT NULL,
		created INTEGER NOT NULL,
		PRIMARY KEY(person, key)
	);
	CREATE TABLE dlq(
		message_id TEXT PRIMARY KEY,
		reason TEXT NOT NULL,
		at INTEGER NOT NULL
	);
	CREATE TABLE audit(
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		at INTEGER NOT NULL,
		actor TEXT NOT NULL,
		action TEXT NOT NULL,
		target TEXT NOT NULL DEFAULT '',
		ip TEXT NOT NULL DEFAULT '',
		detail_json TEXT NOT NULL DEFAULT ''
	);`,
	// v2: 세션을 등록한 토큰 기록(토큰 회수 시 세션 종료), 감사 조회 인덱스
	`ALTER TABLE sessions ADD COLUMN token_hash TEXT NOT NULL DEFAULT '';
	CREATE INDEX sessions_token ON sessions(token_hash) WHERE token_hash <> '';
	CREATE INDEX audit_actor_action ON audit(actor, action, at);`,
	// v3: wake 합치기 기준(last_notified_at)을 메시지 턴 판정(last_wake_at, 클라이언트 보고)과 분리
	`ALTER TABLE sessions ADD COLUMN last_notified_at INTEGER NOT NULL DEFAULT 0;`,
	// v4: 팀 콘솔(수신자 사람·읽음 기록, 세션 종류, 콘솔 세션, 초대). 적용 뒤에는 옛 바이너리가 기동을 거부한다.
	`ALTER TABLE recipients ADD COLUMN person TEXT NOT NULL DEFAULT '';
	UPDATE recipients SET person = substr(session_name, 1, instr(session_name, '.') - 1) WHERE instr(session_name, '.') > 0;
	CREATE INDEX recipients_person ON recipients(person, message_id);
	ALTER TABLE recipients ADD COLUMN read_at INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE recipients ADD COLUMN read_via TEXT NOT NULL DEFAULT '';
	ALTER TABLE sessions ADD COLUMN kind TEXT NOT NULL DEFAULT 'claude';
	CREATE INDEX messages_from_person ON messages(from_person, seq);
	CREATE TABLE console_sessions(
		id_hash TEXT PRIMARY KEY,
		person TEXT NOT NULL,
		token_hash TEXT NOT NULL,
		csrf TEXT NOT NULL,
		created INTEGER NOT NULL,
		expires INTEGER NOT NULL,
		ip TEXT NOT NULL DEFAULT ''
	);
	CREATE INDEX console_sessions_person ON console_sessions(person);
	CREATE TABLE invites(
		hash TEXT PRIMARY KEY,
		person TEXT NOT NULL REFERENCES persons(id),
		created INTEGER NOT NULL,
		expires INTEGER NOT NULL,
		used_at INTEGER NOT NULL DEFAULT 0,
		used_ip TEXT NOT NULL DEFAULT '',
		revoked_at INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX invites_person ON invites(person);`,
	// v5: 웹 콘솔 관리자 표시. 적용 뒤에는 옛 바이너리가 기동을 거부한다.
	// invites.created_by 는 초대를 발급한 주체다('cli' 또는 웹 관리자의 사람 id, 옛 행은 '').
	`ALTER TABLE persons ADD COLUMN admin INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE invites ADD COLUMN created_by TEXT NOT NULL DEFAULT '';
	CREATE INDEX invites_created_by ON invites(created_by);
	-- CLI 감사 actor 는 'cli' 로 바뀌었다. 'admin' 사람이 없을 때만 옛 CLI 행을 맞춘다.
	UPDATE audit SET actor='cli' WHERE actor='admin' AND NOT EXISTS (SELECT 1 FROM persons WHERE id='admin');`,
	// v6: 콘솔 비밀번호 로그인. pw_hash 는 PBKDF2-SHA256 해시 문자열이다(빈 문자열 = 아직 없음).
	// invites.kind 는 초대 종류('join' 가입, 'reset' 비밀번호 재설정, 옛 행은 'join'). 적용 뒤에는 옛 바이너리가 기동을 거부한다.
	`ALTER TABLE persons ADD COLUMN pw_hash TEXT NOT NULL DEFAULT '';
	ALTER TABLE persons ADD COLUMN pw_set_at INTEGER NOT NULL DEFAULT 0;
	-- pw_set_via: 비밀번호를 정한 경로('setup' = 토큰으로 직접 설정, 그 밖은 ''). setup 직후 토큰 재발급 지연(SetupCooldown)의 근거다.
	ALTER TABLE persons ADD COLUMN pw_set_via TEXT NOT NULL DEFAULT '';
	ALTER TABLE invites ADD COLUMN kind TEXT NOT NULL DEFAULT 'join';
	-- 관리자는 개인 로그인과 별개인 관리 세션(2시간)으로만 관리한다. 옛 관리자 개인 세션은 더는 쓸 수 없다.
	CREATE TABLE admin_sessions(
		id_hash TEXT PRIMARY KEY,
		person TEXT NOT NULL,
		csrf TEXT NOT NULL,
		created INTEGER NOT NULL,
		expires INTEGER NOT NULL,
		ip TEXT NOT NULL DEFAULT ''
	);
	CREATE INDEX admin_sessions_person ON admin_sessions(person);
	DELETE FROM console_sessions WHERE person IN (SELECT id FROM persons WHERE admin=1);
	-- 관리자는 토큰·초대를 쓰지 않는다: 남아 있는 관리자의 활성 토큰과 대기 초대를 회수한다(RevokeHash·RevokeInvites 와 같은 컬럼·값).
	UPDATE tokens SET revoked=CAST(strftime('%s','now') AS INTEGER)*1000000000
		WHERE revoked=0 AND person IN (SELECT id FROM persons WHERE admin=1);
	UPDATE invites SET revoked_at=CAST(strftime('%s','now') AS INTEGER)*1000000000
		WHERE used_at=0 AND revoked_at=0 AND person IN (SELECT id FROM persons WHERE admin=1);`,
	// v7: PC별 토큰 라벨, 사람 비활성화(퇴사). 컬럼 추가뿐이라 옛 바이너리로 되돌릴 때는 schema_version 의 v7 행만 지우면 된다
	// (docs/SERVER.md). 되돌리면 옛 바이너리는 disabled 를 모르지만, 비활성화는 토큰·비밀번호·초대를 이미 회수해 두므로 접근은 열리지 않는다.
	`ALTER TABLE tokens ADD COLUMN label TEXT NOT NULL DEFAULT '';
	ALTER TABLE persons ADD COLUMN disabled INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE persons ADD COLUMN disabled_at INTEGER NOT NULL DEFAULT 0;
	-- 0.3.4 의 "토큰 전부 회수"는 비밀번호를 지우지 않았고(0.3.4 는 비밀번호 로그인이 최신 활성 토큰에 묶여 이 상태가 접근을 막았다),
	-- 0.3.5 는 비밀번호 로그인을 토큰과 분리한다. 그대로 올리면 막혔던 계정이 되살아나므로 활성 토큰이 없는 비관리자의 비밀번호를 초기화한다
	-- (복구는 새 초대). 대상 수는 감사에 남긴다.
	INSERT INTO audit(at, actor, action, target, ip, detail_json)
		SELECT CAST(strftime('%s','now') AS INTEGER)*1000000000, 'system', 'password.migrate_reset', '', '', '{"count":'||COUNT(*)||'}'
		FROM persons WHERE admin=0 AND pw_hash<>'' AND NOT EXISTS(SELECT 1 FROM tokens k WHERE k.person=persons.id AND k.revoked=0 AND k.expires>CAST(strftime('%s','now') AS INTEGER)*1000000000)
		HAVING COUNT(*)>0;
	DELETE FROM console_sessions WHERE person IN (SELECT id FROM persons WHERE admin=0 AND pw_hash<>'' AND NOT EXISTS(SELECT 1 FROM tokens k WHERE k.person=persons.id AND k.revoked=0 AND k.expires>CAST(strftime('%s','now') AS INTEGER)*1000000000));
	UPDATE persons SET pw_hash='', pw_set_via=''
		WHERE admin=0 AND pw_hash<>'' AND NOT EXISTS(SELECT 1 FROM tokens k WHERE k.person=persons.id AND k.revoked=0 AND k.expires>CAST(strftime('%s','now') AS INTEGER)*1000000000);`,
	// v8: 이름 붙은 방(docs/ROOMS-PLAN.md). 추가만이라 옛 바이너리로 되돌릴 때는 schema_version 의 v8 행만 지우면 된다
	// (docs/SERVER.md 의 되돌리기 절차: 방 글 제목·본문을 먼저 지운다. 옛 바이너리는 room_id 를 몰라 방 글 봉투를 팀 현황에 보인다).
	// 방 글은 messages 한 행이고 수신 행은 만들지 않는다(언급만 recipients 행). 방 접근은 수신 행이 아니라 room_members 로 판정한다.
	`CREATE TABLE rooms(
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		slug TEXT NOT NULL UNIQUE,
		topic TEXT NOT NULL DEFAULT '',
		visibility TEXT NOT NULL DEFAULT 'public' CHECK(visibility IN ('public','private')),
		owner TEXT NOT NULL,
		created INTEGER NOT NULL,
		archived_at INTEGER NOT NULL DEFAULT 0,
		ai_streak INTEGER NOT NULL DEFAULT 0,
		last_post_at INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE room_members(
		room_id INTEGER NOT NULL REFERENCES rooms(id),
		person TEXT NOT NULL,
		role TEXT NOT NULL DEFAULT 'member' CHECK(role IN ('owner','member')),
		joined INTEGER NOT NULL,
		last_read_seq INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY(room_id, person)
	);
	CREATE INDEX room_members_person ON room_members(person);
	ALTER TABLE messages ADD COLUMN room_id INTEGER NOT NULL DEFAULT 0;
	CREATE INDEX messages_room ON messages(room_id, seq) WHERE room_id<>0;
	ALTER TABLE recipients ADD COLUMN wake INTEGER NOT NULL DEFAULT 1;
	ALTER TABLE sessions ADD COLUMN features TEXT NOT NULL DEFAULT '';`,
	// v9: 첨부 파일(docs/FILES-PLAN.md). 추가만이라 옛 바이너리로 되돌릴 때는 schema_version 의 v9 행만 지우면 된다
	// (docs/SERVER.md). 내용은 서버 디스크 files/<id> 에 있고 이 표는 메타만 갖는다. message_id='' 는 미연결 업로드,
	// purged_at≠0 은 보존 기간이 지나 내용만 지운 행이다.
	`CREATE TABLE attachments(
		id TEXT PRIMARY KEY,
		person TEXT NOT NULL,
		session_id INTEGER NOT NULL,
		session_name TEXT NOT NULL,
		name TEXT NOT NULL,
		size INTEGER NOT NULL,
		sha256 TEXT NOT NULL,
		type TEXT NOT NULL,
		kind TEXT NOT NULL,
		message_id TEXT NOT NULL DEFAULT '',
		created INTEGER NOT NULL,
		expires_at INTEGER NOT NULL,
		purged_at INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX attachments_message ON attachments(message_id) WHERE message_id<>'';
	CREATE INDEX attachments_person ON attachments(person);
	CREATE INDEX attachments_expiry ON attachments(expires_at) WHERE purged_at=0;`,
	// v10: 대용량 첨부(docs/FILES-PLAN.md 2단계). 추가만이라 옛 바이너리로 되돌릴 때는 uploads·upload_chunks 를 지우고
	// schema_version 의 v10 행을 지운다(docs/SERVER.md). class 컬럼은 둬도 된다(옛 코드의 컬럼 목록이 명시적이다).
	// 완성본은 attachments 에 class='large' 로 두고, 올리는 중인 상태는 uploads·upload_chunks 에 둔다(조각은 files/uploads/<id>.part).
	`ALTER TABLE attachments ADD COLUMN class TEXT NOT NULL DEFAULT 'normal' CHECK(class IN ('normal','large'));
	CREATE TABLE uploads(
		id TEXT PRIMARY KEY,
		person TEXT NOT NULL,
		session_id INTEGER NOT NULL,
		session_name TEXT NOT NULL,
		name TEXT NOT NULL,
		size INTEGER NOT NULL,
		sha256 TEXT NOT NULL,
		chunk_size INTEGER NOT NULL,
		created INTEGER NOT NULL,
		expires_at INTEGER NOT NULL
	);
	CREATE INDEX uploads_person ON uploads(person);
	CREATE INDEX uploads_expiry ON uploads(expires_at);
	CREATE TABLE upload_chunks(
		upload_id TEXT NOT NULL,
		idx INTEGER NOT NULL,
		size INTEGER NOT NULL,
		sha256 TEXT NOT NULL,
		PRIMARY KEY(upload_id, idx)
	);`,
	// v11: 러너 캐릭터(0~RunnerCount-1, 한 번호는 한 사람). 추가만이라 옛 바이너리로 되돌릴 때는 schema_version 의 v11 행만
	// 지우면 된다(docs/SERVER.md). runner 컬럼·persons_runner 인덱스는 둬도 된다(옛 코드의 INSERT·SELECT 가 컬럼을 명시한다).
	// 가입을 마친 일반 사람(pw_hash<>'' · 관리자·비활성 제외)만 무작위로 배정한다. 사람 순번과 번호 순열을 임시 표에 한 번
	// 물질화한 뒤 짝지어서, random() 이 행마다 다시 평가돼 번호가 겹치는 일이 없다. 37번째 사람부터는 NULL 로 남는다.
	`ALTER TABLE persons ADD COLUMN runner INTEGER;
	CREATE UNIQUE INDEX persons_runner ON persons(runner) WHERE runner IS NOT NULL;
	CREATE TEMP TABLE runner_people AS
		SELECT id, ROW_NUMBER() OVER (ORDER BY random()) AS n FROM persons WHERE pw_hash<>'' AND admin=0 AND disabled=0;
	CREATE TEMP TABLE runner_nums AS
		WITH RECURSIVE s(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM s WHERE i<35)
		SELECT i, ROW_NUMBER() OVER (ORDER BY random()) AS n FROM s;
	UPDATE persons SET runner=(SELECT rn.i FROM runner_people rp JOIN runner_nums rn ON rn.n=rp.n WHERE rp.id=persons.id)
		WHERE id IN (SELECT id FROM runner_people);
	DROP TABLE runner_people;
	DROP TABLE runner_nums;`,
}

// SchemaVersion 은 현재 코드가 기대하는 스키마 버전이다.
func SchemaVersion() int { return len(migrations) }

func (d *DB) migrate() error {
	if _, err := d.sql.Exec(`CREATE TABLE IF NOT EXISTS schema_version(version INTEGER NOT NULL)`); err != nil {
		return err
	}
	var cur int
	err := d.sql.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&cur)
	if err != nil {
		return err
	}
	if cur > len(migrations) {
		return fmt.Errorf("DB 스키마(v%d)가 이 바이너리(v%d)보다 새롭다", cur, len(migrations))
	}
	for v := cur; v < len(migrations); v++ {
		tx, err := d.sql.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[v]); err != nil {
			tx.Rollback()
			return fmt.Errorf("v%d: %w", v+1, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_version(version) VALUES(?)`, v+1); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	// 조회용 보조 인덱스는 스키마 버전을 올리지 않고 매번 보장한다(옛 바이너리로 되돌려도 DB 를 거부당하지 않는다).
	if _, err := d.sql.Exec(auxIndexes); err != nil {
		return fmt.Errorf("보조 인덱스: %w", err)
	}
	// 비활성·관리자는 러너 번호를 갖지 않는다. v10 바이너리로 돌아가 있던 동안 비활성화·승격된 사람의 번호를 매번 정리한다.
	if _, err := d.sql.Exec(`UPDATE persons SET runner=NULL WHERE runner IS NOT NULL AND (disabled=1 OR admin=1)`); err != nil {
		return fmt.Errorf("러너 정리: %w", err)
	}
	return nil
}

// auxIndexes 는 KPI(created_at 범위)와 변경 커서(사람별 수신 시각 MAX)용 인덱스다. 없으면 만들고 있으면 둔다.
const auxIndexes = `CREATE INDEX IF NOT EXISTS messages_created ON messages(created_at);
	CREATE INDEX IF NOT EXISTS recipients_person_delivered ON recipients(person, delivered_at);
	CREATE INDEX IF NOT EXISTS recipients_person_read ON recipients(person, read_at);
	CREATE INDEX IF NOT EXISTS recipients_person_acked ON recipients(person, acked_at);`

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// NewULID 는 26자 ULID(48비트 ms 시각 + 80비트 난수)를 만든다.
func NewULID(now time.Time) string {
	var b [16]byte
	ms := uint64(now.UnixMilli())
	for i := 0; i < 6; i++ {
		b[i] = byte(ms >> (8 * (5 - i)))
	}
	if _, err := rand.Read(b[6:]); err != nil {
		panic(err)
	}
	// 128비트를 5비트씩 26글자로(맨 앞 글자는 상위 3비트만).
	out := make([]byte, 26)
	var acc uint
	bits := 0
	idx := 25
	for i := 15; i >= 0; i-- {
		acc |= uint(b[i]) << bits
		bits += 8
		for bits >= 5 && idx >= 0 {
			out[idx] = crockford[acc&31]
			acc >>= 5
			bits -= 5
			idx--
		}
	}
	if idx >= 0 {
		out[idx] = crockford[acc&31]
	}
	return string(out)
}
