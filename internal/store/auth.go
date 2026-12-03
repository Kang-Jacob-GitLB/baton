package store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// PersonIDRe 는 사람 id 규칙이다(PLAN 5.5).
var PersonIDRe = regexp.MustCompile(`^[a-z][a-z0-9]{1,15}$`)

const (
	// TokenTTL 은 토큰 기본 만료(180일)다.
	TokenTTL = 180 * 24 * time.Hour
	// MaxActiveTokens 는 사람당 활성 토큰 상한이다(교체 중 겹침 허용).
	MaxActiveTokens = 2
	prefixSecretLen = 6
)

// ReservedPersonIDs 는 감사 actor 로 쓰는 예약 id 다. 사람 id 로 만들 수 없다.
var ReservedPersonIDs = map[string]bool{"cli": true, "system": true, "anonymous": true}

// ErrReservedID 는 예약 id 로 사람을 만들려 할 때의 오류다.
var ErrReservedID = errors.New("예약된 id 다")

var ErrTooManyTokens = errors.New("활성 토큰이 이미 최대(2개)다")

// HashToken 은 토큰 평문의 SHA-256 hex 다.
func HashToken(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

// HashKey 는 session_key 의 해시다.
func HashKey(key string) string { return HashToken(key) }

type Token struct {
	Hash     string
	Person   string
	Prefix   string
	Issued   time.Time
	Expires  time.Time
	Revoked  time.Time
	LastUsed time.Time
	LastIP   string

	// EndedSessions 는 회수하면서 종료한 살아 있는 세션 수다(회수 직후에만 채워진다).
	EndedSessions int
}

func (t *Tx) AddPerson(id string) error {
	if !PersonIDRe.MatchString(id) {
		return fmt.Errorf("사람 id 는 %s 규칙이어야 한다", PersonIDRe)
	}
	if ReservedPersonIDs[id] {
		return fmt.Errorf("사람 id %q: %w", id, ErrReservedID)
	}
	_, err := t.tx.Exec(`INSERT INTO persons(id, created) VALUES(?,?)`, id, ts(t.now))
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return ErrExists
		}
		return err
	}
	return nil
}

func (t *Tx) PersonExists(id string) (bool, error) {
	var n int
	err := t.tx.QueryRow(`SELECT COUNT(*) FROM persons WHERE id=?`, id).Scan(&n)
	return n > 0, err
}

// PersonAdmin 은 사람이 웹 콘솔 관리자인지 알려 준다. 없는 사람은 false.
func (t *Tx) PersonAdmin(id string) (bool, error) {
	var n int
	err := t.tx.QueryRow(`SELECT COUNT(*) FROM persons WHERE id=? AND admin=1`, id).Scan(&n)
	return n > 0, err
}

// SetPersonAdmin 은 관리자 표시를 켜고 끈다. 없는 사람이면 ErrNotFound.
func (t *Tx) SetPersonAdmin(id string, on bool) error {
	v := 0
	if on {
		v = 1
	}
	r, err := t.tx.Exec(`UPDATE persons SET admin=? WHERE id=?`, v, id)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return fmt.Errorf("사람 %q 이 없다: %w", id, ErrNotFound)
	}
	return nil
}

// PersonRow 는 관리 화면의 사람 한 명이다. InviteStatus 는 가장 최근 가입 초대의 상태(없으면 "none")다.
type PersonRow struct {
	ID           string
	Admin        bool
	PasswordSet  bool
	Created      time.Time
	ActiveTokens int
	LiveSessions int
	InviteStatus string
	InviteExpiry time.Time
	InviteUsedAt time.Time
}

// AdminPersons 는 모든 사람의 관리 정보를 id 순으로 돌려준다.
func (t *Tx) AdminPersons() ([]PersonRow, error) {
	rows, err := t.tx.Query(`SELECT p.id, p.admin, p.created, p.pw_hash<>'',
		(SELECT COUNT(*) FROM tokens k WHERE k.person=p.id AND k.revoked=0 AND k.expires>?1),
		(SELECT COUNT(*) FROM sessions s WHERE s.person=p.id AND s.kind='claude' AND s.state<>'ended')
		FROM persons p ORDER BY p.id`, ts(t.now))
	if err != nil {
		return nil, err
	}
	var out []PersonRow
	for rows.Next() {
		var p PersonRow
		var adm, pw int
		var cr int64
		if err := rows.Scan(&p.ID, &adm, &cr, &pw, &p.ActiveTokens, &p.LiveSessions); err != nil {
			rows.Close()
			return nil, err
		}
		p.Admin, p.PasswordSet, p.Created = adm != 0, pw != 0, fromTS(cr)
		out = append(out, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	invs, err := t.ListInvites() // 최신순
	if err != nil {
		return nil, err
	}
	latest := map[string]Invite{}
	for _, i := range invs {
		if _, ok := latest[i.Person]; !ok && i.Kind == InviteJoin { // 상태 표시는 가입 초대만 본다(재설정 링크가 덮어쓰지 않게)
			latest[i.Person] = i
		}
	}
	for k := range out {
		p := &out[k]
		p.InviteStatus = "none"
		if i, ok := latest[p.ID]; ok {
			p.InviteStatus, p.InviteExpiry, p.InviteUsedAt = i.Status(t.now), i.Expires, i.UsedAt
		}
	}
	return out, nil
}

func (t *Tx) Persons() ([]string, error) {
	rows, err := t.tx.Query(`SELECT id FROM persons ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// IssueToken 은 새 토큰을 만들어 해시만 저장하고 평문을 돌려준다.
func (t *Tx) IssueToken(person string) (string, error) {
	ok, err := t.PersonExists(person)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("사람 %q 이 없다: %w", person, ErrNotFound)
	}
	var active int
	if err := t.tx.QueryRow(`SELECT COUNT(*) FROM tokens WHERE person=? AND revoked=0 AND expires>?`,
		person, ts(t.now)).Scan(&active); err != nil {
		return "", err
	}
	if active >= MaxActiveTokens {
		return "", ErrTooManyTokens
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	secret := base64.RawURLEncoding.EncodeToString(raw[:]) // 43자
	tok := "btk_" + person + "_" + secret
	prefix := "btk_" + person + "_" + secret[:prefixSecretLen]
	t.tokens = true
	_, err = t.tx.Exec(`INSERT INTO tokens(hash, person, prefix, issued, expires) VALUES(?,?,?,?,?)`,
		HashToken(tok), person, prefix, ts(t.now), ts(t.now.Add(TokenTTL)))
	if err != nil {
		return "", err
	}
	return tok, nil
}

// LookupToken 은 해시로 유효(미회수·미만료) 토큰을 찾는다.
func (t *Tx) LookupToken(hash string) (Token, bool, error) {
	var tk Token
	var iss, exp, rev, lu int64
	err := t.tx.QueryRow(`SELECT hash, person, prefix, issued, expires, revoked, last_used, last_ip FROM tokens
		WHERE hash=? AND revoked=0 AND expires>?`, hash, ts(t.now)).
		Scan(&tk.Hash, &tk.Person, &tk.Prefix, &iss, &exp, &rev, &lu, &tk.LastIP)
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, false, nil
	}
	if err != nil {
		return Token{}, false, err
	}
	tk.Issued, tk.Expires, tk.Revoked, tk.LastUsed = fromTS(iss), fromTS(exp), fromTS(rev), fromTS(lu)
	return tk, true, nil
}

// TouchToken 은 last_used·last_ip 를 갱신한다(IP 가 바뀌었거나 1분 넘게 지났을 때만 쓴다).
func (t *Tx) TouchToken(hash, ip string) error {
	_, err := t.tx.Exec(`UPDATE tokens SET last_used=?, last_ip=? WHERE hash=?`, ts(t.now), ip, hash)
	return err
}

// RevokeHash 는 해시와 일치하는 활성 토큰을 회수한다. 회수했으면 그 token 을 돌려준다.
func (t *Tx) RevokeHash(hash string) (Token, bool, error) {
	tk, ok, err := t.LookupToken(hash)
	if err != nil || !ok {
		return Token{}, false, err
	}
	t.tokens = true
	if _, err = t.tx.Exec(`UPDATE tokens SET revoked=? WHERE hash=?`, ts(t.now), hash); err != nil {
		return Token{}, false, err
	}
	tk.EndedSessions, err = t.endForRevokedToken(hash, tk.Person)
	return tk, err == nil, err
}

// RevokePrefix 는 prefix("btk_<person>_<앞 6자>" 의 앞부분)로 활성 토큰 정확히 1개를 회수한다.
func (t *Tx) RevokePrefix(prefix string) (Token, error) {
	if len(prefix) < len("btk_ab_")+2 {
		return Token{}, errors.New("prefix 가 너무 짧다")
	}
	rows, err := t.tx.Query(`SELECT hash, person, prefix FROM tokens WHERE revoked=0`)
	if err != nil {
		return Token{}, err
	}
	var hits []Token
	for rows.Next() {
		var tk Token
		if err := rows.Scan(&tk.Hash, &tk.Person, &tk.Prefix); err != nil {
			rows.Close()
			return Token{}, err
		}
		if strings.HasPrefix(tk.Prefix, prefix) {
			hits = append(hits, tk)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Token{}, err
	}
	switch len(hits) {
	case 0:
		return Token{}, ErrNotFound
	case 1:
		t.tokens = true
		if _, err := t.tx.Exec(`UPDATE tokens SET revoked=? WHERE hash=?`, ts(t.now), hits[0].Hash); err != nil {
			return Token{}, err
		}
		var err error
		hits[0].EndedSessions, err = t.endForRevokedToken(hits[0].Hash, hits[0].Person)
		return hits[0], err
	}
	return Token{}, fmt.Errorf("prefix %q 가 토큰 %d개와 일치한다. 더 길게 지정하라", prefix, len(hits))
}

// AuditRow 는 감사 로그 한 줄이다.
type AuditRow struct {
	ID     int64
	At     time.Time
	Actor  string
	Action string
	Target string
	IP     string
	Detail string
}

// Audit 은 감사 로그를 남긴다. detail 은 JSON 으로 직렬화한다(본문은 넣지 않는다).
func (t *Tx) Audit(actor, action, target, ip string, detail any) error {
	dj := ""
	if detail != nil {
		b, err := json.Marshal(detail)
		if err != nil {
			return err
		}
		dj = string(b)
	}
	_, err := t.tx.Exec(`INSERT INTO audit(at, actor, action, target, ip, detail_json) VALUES(?,?,?,?,?,?)`,
		ts(t.now), actor, action, target, ip, dj)
	return err
}

// ListAuditBefore 는 id<before(0 이면 처음부터)인 감사 행을 최신순으로 limit 건 돌려준다.
func (t *Tx) ListAuditBefore(before int64, limit int) ([]AuditRow, error) {
	if before <= 0 {
		before = 1<<62 - 1
	}
	rows, err := t.tx.Query(`SELECT id, at, actor, action, target, ip, detail_json FROM audit WHERE id<? ORDER BY id DESC LIMIT ?`, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditRow
	for rows.Next() {
		var r AuditRow
		var at int64
		if err := rows.Scan(&r.ID, &at, &r.Actor, &r.Action, &r.Target, &r.IP, &r.Detail); err != nil {
			return nil, err
		}
		r.At = fromTS(at)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListAudit 은 최근 limit 건을 최신순으로 돌려준다.
func (t *Tx) ListAudit(limit int) ([]AuditRow, error) {
	rows, err := t.tx.Query(`SELECT id, at, actor, action, target, ip, detail_json FROM audit ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditRow
	for rows.Next() {
		var r AuditRow
		var at int64
		if err := rows.Scan(&r.ID, &at, &r.Actor, &r.Action, &r.Target, &r.IP, &r.Detail); err != nil {
			return nil, err
		}
		r.At = fromTS(at)
		out = append(out, r)
	}
	return out, rows.Err()
}

// DataVersion 은 `PRAGMA data_version` 이다. 같은 연결에서는 다른 연결(다른 프로세스)이 커밋했을 때만 바뀐다.
func (t *Tx) DataVersion() (int64, error) {
	var v int64
	err := t.tx.QueryRow(`PRAGMA data_version`).Scan(&v)
	return v, err
}

// ActiveTokenHashes 는 미회수·미만료 토큰 해시 집합이다.
func (t *Tx) ActiveTokenHashes() (map[string]bool, error) {
	rows, err := t.tx.Query(`SELECT hash FROM tokens WHERE revoked=0 AND expires>?`, ts(t.now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		out[h] = true
	}
	return out, rows.Err()
}
