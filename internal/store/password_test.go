package store

import (
	"database/sql"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestHashPasswordFormat(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^pbkdf2-sha256\$600000\$[A-Za-z0-9+/]{22}\$[A-Za-z0-9+/]{43}$`).MatchString(h) {
		t.Fatalf("해시 형식 = %q", h)
	}
	if strings.Contains(h, "correct horse") {
		t.Fatal("평문이 해시에 들어 있다")
	}
	h2, _ := HashPassword("correct horse battery")
	if h == h2 {
		t.Fatal("salt 가 매번 달라야 한다")
	}
	if !VerifyPassword(h, "correct horse battery") || VerifyPassword(h, "correct horse batterz") {
		t.Fatal("검증 결과가 틀렸다")
	}
	for _, bad := range []string{"", "x", "pbkdf2-sha256$0$AA$AA", "pbkdf2-sha256$600000$!!$!!", "md5$1$AA$AA"} {
		if VerifyPassword(bad, "whatever-pass") {
			t.Fatalf("깨진 해시 %q 가 통과했다", bad)
		}
	}
}

func TestCheckPassword(t *testing.T) {
	for _, tc := range []struct {
		id, pw string
		ok     bool
	}{
		{"frank", "0123456789", true},
		{"frank", "012345678", false},
		{"frank", strings.Repeat("a", 128), true},
		{"frank", strings.Repeat("a", 129), false},
		{"frank", "xxFRANKxxxx", false}, // 아이디 포함(대소문자 무시)
		{"frank", "한글비밀번호네자", true},     // 21바이트
		{"frank", "가나다", false},         // 9바이트
	} {
		if err := CheckPassword(tc.id, tc.pw); (err == nil) != tc.ok {
			t.Errorf("CheckPassword(%q,%q) = %v", tc.id, tc.pw, err)
		}
	}
}

func TestPasswordSetAndConditional(t *testing.T) {
	d, _ := openTemp(t)
	PasswordIterations = 1000
	t.Cleanup(func() { PasswordIterations = 600000 })
	if err := d.Update(func(tx *Tx) error { return tx.AddPerson("grace") }); err != nil {
		t.Fatal(err)
	}
	h1, _ := HashPassword("first-password")
	h2, _ := HashPassword("second-password")
	if err := d.Update(func(tx *Tx) error {
		if ok, err := tx.SetPasswordIf("grace", "", h1); err != nil || !ok {
			t.Fatalf("미설정 → 설정 = %v %v", ok, err)
		}
		if ok, _ := tx.SetPasswordIf("grace", "", h2); ok {
			t.Fatal("이미 있는데 미설정 조건이 통과했다")
		}
		if ok, _ := tx.SetPasswordIf("grace", h2, h2); ok {
			t.Fatal("옛 해시가 다른데 통과했다")
		}
		if ok, _ := tx.SetPasswordIf("grace", h1, h2); !ok {
			t.Fatal("옛 해시가 같으면 바뀌어야 한다")
		}
		if err := tx.SetPassword("ghost", h1); err == nil {
			t.Fatal("없는 사람에게 설정됨")
		}
		got, ok, _ := tx.PasswordHash("grace")
		if !ok || got != h2 {
			t.Fatal("저장 값이 다르다")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// 관리 목록에는 해시가 없고 설정 여부만 있다
	d.View(func(tx *Tx) error {
		rows, _ := tx.AdminPersons()
		if len(rows) != 1 || !rows[0].PasswordSet {
			t.Fatalf("AdminPersons = %+v", rows)
		}
		return nil
	})
}

func TestInviteKinds(t *testing.T) {
	d, _ := openTemp(t)
	if err := d.Update(func(tx *Tx) error { return tx.AddPerson("grace") }); err != nil {
		t.Fatal(err)
	}
	var join, reset, reset2 string
	if err := d.Update(func(tx *Tx) (err error) {
		if join, err = tx.CreateInvite("grace", "cli"); err != nil {
			return
		}
		if reset, err = tx.CreateInviteKind("grace", "cli", InviteReset); err != nil {
			return
		}
		reset2, err = tx.CreateInviteKind("grace", "cli", InviteReset) // 같은 종류의 이전 대기는 폐기
		return
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(join, "bti_") || !strings.HasPrefix(reset, "btr_") || len(reset) != 4+43 {
		t.Fatalf("접두 %q %q", join, reset)
	}
	d.Update(func(tx *Tx) error {
		if _, _, reason, _ := tx.InviteState(join); reason != "" {
			t.Fatalf("가입 초대가 재설정 발급으로 폐기됐다: %q", reason)
		}
		if _, _, reason, _ := tx.InviteState(reset); reason != InviteRevoked {
			t.Fatalf("옛 재설정 = %q", reason)
		}
		// 종류가 다른 코드는 소모하지 않는다
		if _, reason, ok, _ := tx.RedeemInvite(reset2, InviteJoin, "1.1.1.1"); ok || reason != InviteUnknown {
			t.Fatalf("종류 불일치 = %v %q", ok, reason)
		}
		if _, _, reason, _ := tx.InviteState(reset2); reason != "" {
			t.Fatalf("종류 불일치 시도가 코드를 소모했다: %q", reason)
		}
		if p, _, ok, _ := tx.RedeemInvite(reset2, InviteReset, "1.1.1.1"); !ok || p != "grace" {
			t.Fatal("재설정 코드 사용 실패")
		}
		// 폐기는 종류 무관
		if n, _ := tx.RevokeInvites("grace"); n != 1 {
			t.Fatalf("폐기 = %d", n)
		}
		return nil
	})
}

func TestAdminSessions(t *testing.T) {
	d, _ := openTemp(t)
	d.Update(func(tx *Tx) error { return tx.AddPerson("boss") })
	var hash string
	if err := d.Update(func(tx *Tx) error {
		cs, cookie, err := tx.NewAdminSession("boss", "1.1.1.1")
		hash = HashToken(cookie)
		if err != nil || cs.IDHash != hash || !cs.Expires.Equal(cs.Created.Add(2*time.Hour)) {
			t.Fatalf("관리 세션 = %+v %v", cs, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d.Clock = func() time.Time { return time.Now().UTC().Add(2*time.Hour + time.Second) }
	d.Update(func(tx *Tx) error {
		if _, ok, _ := tx.AdminSessionByHash(hash); ok {
			t.Fatal("2시간이 지난 관리 세션이 살아 있다")
		}
		return tx.SweepConsole()
	})
	var n int
	d.sql.QueryRow(`SELECT COUNT(*) FROM admin_sessions`).Scan(&n)
	if n != 0 {
		t.Fatalf("Sweep 뒤 %d행", n)
	}
}

// v5 DB 에서 v6 으로 올리면 기존 사람은 비밀번호가 없고 기존 초대는 join 이며, 관리자의 옛 개인 콘솔 세션은 지워진다.
func TestMigrateV5ToV6Password(t *testing.T) {
	p := filepath.Join(t.TempDir(), "mail.db")
	raw, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE schema_version(version INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for v := 0; v < 5; v++ {
		if _, err := raw.Exec(migrations[v]); err != nil {
			t.Fatalf("v%d: %v", v+1, err)
		}
		raw.Exec(`INSERT INTO schema_version(version) VALUES(?)`, v+1)
	}
	for _, q := range []string{
		`INSERT INTO persons(id, created, admin) VALUES('boss', 1, 1), ('grace', 1, 0)`,
		`INSERT INTO invites(hash, person, created, expires, created_by) VALUES('h1', 'grace', 1, 99999999999999999, 'cli')`,
		`INSERT INTO console_sessions(id_hash, person, token_hash, csrf, created, expires) VALUES('s1','boss','t','c',1,99999999999999999), ('s2','grace','t','c',1,99999999999999999)`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	raw.Close()

	d, err := Open(p)
	if err != nil {
		t.Fatalf("v6 마이그레이션: %v", err)
	}
	defer d.Close()
	var v int
	d.sql.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&v)
	if v != 10 || SchemaVersion() != 10 {
		t.Fatalf("version = %d / %d", v, SchemaVersion())
	}
	var pw, kind string
	var setAt, sess int
	d.sql.QueryRow(`SELECT pw_hash, pw_set_at FROM persons WHERE id='grace'`).Scan(&pw, &setAt)
	d.sql.QueryRow(`SELECT kind FROM invites WHERE hash='h1'`).Scan(&kind)
	d.sql.QueryRow(`SELECT COUNT(*) FROM console_sessions`).Scan(&sess)
	if pw != "" || setAt != 0 || kind != InviteJoin || sess != 1 {
		t.Fatalf("pw=%q set_at=%d kind=%q sessions=%d", pw, setAt, kind, sess)
	}
	d.Update(func(tx *Tx) error {
		rows, err := tx.AdminPersons()
		if err != nil || len(rows) != 2 || rows[0].PasswordSet || rows[1].PasswordSet {
			t.Fatalf("AdminPersons = %+v %v", rows, err)
		}
		return nil
	})
}
