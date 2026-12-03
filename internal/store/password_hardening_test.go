package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// v6 마이그레이션은 관리자의 활성 토큰과 대기 초대를 회수하고 일반 사람의 것은 그대로 둔다.
func TestMigrateV6RevokesAdminTokensAndInvites(t *testing.T) {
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
		`INSERT INTO tokens(hash, person, prefix, issued, expires) VALUES('tb','boss','p',1,99999999999999999), ('tm','grace','p',1,99999999999999999)`,
		`INSERT INTO invites(hash, person, created, expires, created_by) VALUES('ib','boss',1,99999999999999999,'cli'), ('im','grace',1,99999999999999999,'cli')`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	raw.Close()
	d, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	val := func(q string) (n int64) {
		d.sql.QueryRow(q).Scan(&n)
		return
	}
	if val(`SELECT revoked FROM tokens WHERE hash='tb'`) == 0 || val(`SELECT revoked FROM tokens WHERE hash='tm'`) != 0 {
		t.Fatal("관리자 토큰만 회수돼야 한다")
	}
	if val(`SELECT revoked_at FROM invites WHERE hash='ib'`) == 0 || val(`SELECT revoked_at FROM invites WHERE hash='im'`) != 0 {
		t.Fatal("관리자 대기 초대만 폐기돼야 한다")
	}
	if r := val(`SELECT revoked FROM tokens WHERE hash='tb'`); r < 1_000_000_000_000_000_000 {
		t.Fatalf("revoked 는 UnixNano 여야 한다: %d", r)
	}
}

// setup 으로 정한 비밀번호는 24시간 재발급 지연의 근거가 되고, 비밀번호 변경으로 풀리지 않으며, SetPassword(가입·재설정)는 지운다.
func TestReissueCooldown(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "mail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	d.Clock = func() time.Time { return now }
	left := func() (l time.Duration) {
		d.View(func(tx *Tx) (err error) { l, err = tx.ReissueCooldown("frank"); return })
		return
	}
	d.Update(func(tx *Tx) error { return tx.AddPerson("frank") })
	if left() != 0 {
		t.Fatal("비밀번호가 없는데 지연이 있다")
	}
	d.Update(func(tx *Tx) error {
		ok, err := tx.SetPasswordSetup("frank", "h1")
		if err != nil || !ok {
			t.Fatalf("setup = %v %v", ok, err)
		}
		if ok, _ := tx.SetPasswordSetup("frank", "h2"); ok {
			t.Fatal("이미 있는 비밀번호를 setup 이 덮었다")
		}
		return nil
	})
	if left() != SetupCooldown {
		t.Fatalf("지연 = %v", left())
	}
	now = now.Add(time.Hour)
	d.Update(func(tx *Tx) error {
		if ok, err := tx.SetPasswordIf("frank", "h1", "h3"); err != nil || !ok {
			t.Fatalf("change = %v %v", ok, err)
		}
		return nil
	})
	if left() != SetupCooldown-time.Hour {
		t.Fatalf("변경이 지연 시작점을 옮겼다: %v", left())
	}
	now = now.Add(SetupCooldown)
	if left() != 0 {
		t.Fatalf("지연이 끝나야 한다: %v", left())
	}
	d.Update(func(tx *Tx) error { _, err := tx.SetPasswordIf("frank", "h3", "h4"); return err })
	now = now.Add(time.Minute)
	if left() != 0 {
		t.Fatal("지연이 끝난 뒤 변경이 지연을 되살렸다")
	}
	d.Update(func(tx *Tx) error {
		tx.SetPasswordIf("frank", "h4", "h5")
		return tx.SetPassword("frank", "h6")
	})
	if left() != 0 {
		t.Fatal("SetPassword 는 지연을 지워야 한다")
	}
}
