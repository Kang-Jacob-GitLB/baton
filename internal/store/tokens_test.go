package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// fakeClock 은 DB 시계를 손으로 움직이게 한다.
func fakeClock(d *DB, start time.Time) *time.Time {
	now := start
	d.Clock = func() time.Time { return now }
	return &now
}

func TestTokenExpirySlidesAtMostDaily(t *testing.T) {
	d, _ := openTemp(t)
	now := fakeClock(d, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	var tok string
	if err := d.Update(func(tx *Tx) error {
		if err := tx.AddPerson("frank"); err != nil {
			return err
		}
		var err error
		tok, err = tx.IssueToken("frank")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h := HashToken(tok)
	expires := func() time.Time {
		var tk Token
		if err := d.View(func(tx *Tx) (err error) { tk, _, err = tx.LookupToken(h); return }); err != nil {
			t.Fatal(err)
		}
		return tk.Expires
	}
	touch := func() {
		if err := d.Update(func(tx *Tx) error { return tx.TouchToken(h, "192.0.2.1") }); err != nil {
			t.Fatal(err)
		}
	}
	first := expires()
	// 1시간 뒤: 하루가 안 됐으니 만료일은 그대로다.
	*now = now.Add(time.Hour)
	touch()
	if got := expires(); !got.Equal(first) {
		t.Fatalf("1시간 뒤 만료일이 바뀜: %v -> %v", first, got)
	}
	// 이틀 뒤(계속 쓰는 중): now+180일 로 밀린다.
	*now = now.Add(48 * time.Hour)
	touch()
	want := now.Add(TokenTTL)
	if got := expires(); !got.Equal(want) {
		t.Fatalf("이틀 뒤 만료일 = %v, want %v", got, want)
	}
	// 179일 쓰지 않아도 아직 유효하고, 181일째에는 만료다.
	*now = now.Add(179 * 24 * time.Hour)
	if got := expires(); got.IsZero() {
		t.Fatal("179일 뒤에도 유효해야 한다")
	}
	*now = now.Add(2 * 24 * time.Hour)
	if got := expires(); !got.IsZero() {
		t.Fatalf("181일 뒤 만료여야 한다: %v", got)
	}
}

func TestTokenLabelListAndRevokeOwn(t *testing.T) {
	d, _ := openTemp(t)
	var t1, t2 string
	if err := d.Update(func(tx *Tx) error {
		for _, p := range []string{"frank", "grace"} {
			if err := tx.AddPerson(p); err != nil {
				return err
			}
		}
		var err error
		if t1, err = tx.IssueTokenLabel("frank", "집 PC"); err != nil {
			return err
		}
		t2, err = tx.IssueTokenLabel("frank", "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var list []TokenInfo
	if err := d.View(func(tx *Tx) (err error) { list, err = tx.ListTokens("frank"); return }); err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != t2[:len("btk_frank_")+6] || list[1].Label != "집 PC" {
		t.Fatalf("목록 = %+v", list)
	}
	// 남의 id 로는 회수할 수 없다.
	err := d.Update(func(tx *Tx) error {
		_, ok, err := tx.RevokeOwnToken("grace", list[1].ID)
		if ok {
			t.Error("남의 토큰이 회수됨")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = d.Update(func(tx *Tx) error {
		_, ok, err := tx.RevokeOwnToken("frank", list[1].ID)
		if !ok {
			t.Error("자기 토큰 회수 실패")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	d.View(func(tx *Tx) error {
		if _, ok, _ := tx.LookupToken(HashToken(t1)); ok {
			t.Error("회수한 토큰이 유효하다")
		}
		if _, ok, _ := tx.LookupToken(HashToken(t2)); !ok {
			t.Error("다른 토큰까지 회수됨")
		}
		return nil
	})
	if _, err := CleanLabel("a\nb"); err == nil {
		t.Error("제어문자 라벨 허용됨")
	}
	if l, err := CleanLabel("  내 PC "); err != nil || l != "내 PC" {
		t.Errorf("CleanLabel = %q %v", l, err)
	}
}

func TestDisablePerson(t *testing.T) {
	d, _ := openTemp(t)
	var tok string
	err := d.Update(func(tx *Tx) error {
		if err := tx.AddPerson("frank"); err != nil {
			return err
		}
		var err error
		if tok, err = tx.IssueToken("frank"); err != nil {
			return err
		}
		if err := tx.SetPassword("frank", "x"); err != nil {
			return err
		}
		if _, _, err := tx.NewConsoleSession("frank", "", "192.0.2.1"); err != nil {
			return err
		}
		if _, err := tx.CreateInvite("frank", "cli"); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var res DisableResult
	if err := d.Update(func(tx *Tx) (err error) { res, err = tx.DisablePerson("frank"); return }); err != nil {
		t.Fatal(err)
	}
	if res.Revoked != 1 || res.ConsoleSessions != 1 || res.InvitesRevoked != 1 {
		t.Fatalf("res = %+v", res)
	}
	d.View(func(tx *Tx) error {
		if _, ok, _ := tx.LookupToken(HashToken(tok)); ok {
			t.Error("토큰이 남음")
		}
		if h, _, _ := tx.PasswordHash("frank"); h != "" {
			t.Error("비밀번호가 남음")
		}
		if dis, _ := tx.PersonDisabled("frank"); !dis {
			t.Error("disabled 아님")
		}
		if ps, _ := tx.Persons(); len(ps) != 0 {
			t.Errorf("Persons = %v", ps)
		}
		return nil
	})
	// 멱등, 없는 사람은 ErrNotFound, enable 은 토큰을 되살리지 않는다.
	if err := d.Update(func(tx *Tx) error { _, err := tx.DisablePerson("frank"); return err }); err != nil {
		t.Fatalf("재실행 = %v", err)
	}
	if err := d.Update(func(tx *Tx) error { _, err := tx.DisablePerson("nobody"); return err }); err == nil {
		t.Fatal("없는 사람 허용됨")
	}
	if err := d.Update(func(tx *Tx) error { return tx.EnablePerson("frank") }); err != nil {
		t.Fatal(err)
	}
	d.View(func(tx *Tx) error {
		if _, ok, _ := tx.LookupToken(HashToken(tok)); ok {
			t.Error("enable 이 토큰을 되살림")
		}
		if n, _ := tx.ActiveTokenCount("frank"); n != 0 {
			t.Errorf("활성 토큰 %d", n)
		}
		return nil
	})
}

// v6 DB 가 v7 로 올라가면 새 컬럼이 기본값으로 채워지고, v7 행만 지우면 v6 코드가 읽는 컬럼은 그대로다(되돌림 가능성).
func TestMigrateV6ToV7(t *testing.T) {
	p := filepath.Join(t.TempDir(), "mail.db")
	raw, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE schema_version(version INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for v := 0; v < 6; v++ {
		if _, err := raw.Exec(migrations[v]); err != nil {
			t.Fatalf("v%d: %v", v+1, err)
		}
		raw.Exec(`INSERT INTO schema_version(version) VALUES(?)`, v+1)
	}
	for _, q := range []string{
		`INSERT INTO persons(id, created) VALUES('frank', 1)`,
		`INSERT INTO tokens(hash, person, prefix, issued, expires) VALUES('h','frank','btk_frank_abcdef',1,9223372036854775807)`,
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
	var label string
	var dis int
	if err := d.sql.QueryRow(`SELECT t.label, p.disabled FROM tokens t JOIN persons p ON p.id=t.person`).Scan(&label, &dis); err != nil || label != "" || dis != 0 {
		t.Fatalf("기본값: %q %d %v", label, dis, err)
	}
}

// 슬라이딩 연장은 발급일 기준 365일을 넘지 못한다.
func TestTokenMaxLife(t *testing.T) {
	d, _ := openTemp(t)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := fakeClock(d, start)
	var tok string
	if err := d.Update(func(tx *Tx) error {
		if err := tx.AddPerson("frank"); err != nil {
			return err
		}
		var err error
		tok, err = tx.IssueToken("frank")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h := HashToken(tok)
	for i := 0; i < 8; i++ { // 100일마다 사용: 800일
		*now = now.Add(100 * 24 * time.Hour)
		d.Update(func(tx *Tx) error { tx.TouchToken(h, "192.0.2.1"); return nil })
		var ok bool
		var exp time.Time
		d.View(func(tx *Tx) error { tk, o, _ := tx.LookupToken(h); ok, exp = o, tk.Expires; return nil })
		if ok && exp.After(start.Add(TokenMaxLife)) {
			t.Fatalf("%d번째: 만료 %v 가 발급+365일을 넘었다", i, exp)
		}
		if !ok && now.Before(start.Add(TokenMaxLife)) {
			t.Fatalf("%d번째: 상한 전에 만료됐다", i)
		}
	}
	if err := d.View(func(tx *Tx) error {
		if _, ok, _ := tx.LookupToken(h); ok {
			t.Error("365일이 지나도 유효하다")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
