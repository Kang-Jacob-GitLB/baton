package store

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

// v10 DB 에 사람을 넣어 두고 v11 로 올린다. joined 명은 가입을 마친(pw_hash<>”) 사람, pending 명은 미가입자다.
func openV10WithPersons(t *testing.T, joined, pending int, extra ...string) *DB {
	t.Helper()
	p := filepath.Join(t.TempDir(), "mail.db")
	raw, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE schema_version(version INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for v := 0; v < 10; v++ {
		if _, err := raw.Exec(migrations[v]); err != nil {
			t.Fatalf("v%d: %v", v+1, err)
		}
		raw.Exec(`INSERT INTO schema_version(version) VALUES(?)`, v+1)
	}
	for i := 0; i < joined; i++ {
		if _, err := raw.Exec(`INSERT INTO persons(id, created, pw_hash) VALUES(?,1,'h')`, fmt.Sprintf("user%02d", i)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < pending; i++ {
		if _, err := raw.Exec(`INSERT INTO persons(id, created) VALUES(?,1)`, fmt.Sprintf("wait%02d", i)); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range extra {
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	raw.Close()
	d, err := Open(p)
	if err != nil {
		t.Fatalf("v11 마이그레이션: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func runnerCounts(t *testing.T, d *DB) (assigned, nulls, distinct int) {
	t.Helper()
	if err := d.sql.QueryRow(`SELECT COUNT(runner), COUNT(*)-COUNT(runner), COUNT(DISTINCT runner) FROM persons`).Scan(&assigned, &nulls, &distinct); err != nil {
		t.Fatal(err)
	}
	return
}

func TestMigrateV11RunnersZeroAndOne(t *testing.T) {
	d := openV10WithPersons(t, 0, 2)
	if a, n, _ := runnerCounts(t, d); a != 0 || n != 2 {
		t.Fatalf("가입자 0명: 배정 %d NULL %d", a, n)
	}
	d = openV10WithPersons(t, 1, 1)
	var r sql.NullInt64
	if err := d.sql.QueryRow(`SELECT runner FROM persons WHERE id='user00'`).Scan(&r); err != nil || !r.Valid || r.Int64 < 0 || r.Int64 >= RunnerCount {
		t.Fatalf("가입자 1명 runner = %v %v", r, err)
	}
	if err := d.sql.QueryRow(`SELECT runner FROM persons WHERE id='wait00'`).Scan(&r); err != nil || r.Valid {
		t.Fatalf("미가입자는 NULL 이어야 한다: %v %v", r, err)
	}
	var v int
	d.sql.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&v)
	if v != 11 {
		t.Fatalf("버전 = %d", v)
	}
}

func TestMigrateV11Runners37(t *testing.T) {
	d := openV10WithPersons(t, 37, 3,
		`INSERT INTO persons(id, created, pw_hash, admin) VALUES('boss',1,'h',1)`,
		`INSERT INTO persons(id, created, pw_hash, disabled) VALUES('gone',1,'h',1)`)
	a, n, dist := runnerCounts(t, d)
	if a != RunnerCount || dist != RunnerCount || n != 37+3+2-RunnerCount {
		t.Fatalf("배정 %d 서로 다른 %d NULL %d", a, dist, n)
	}
	var bad int
	d.sql.QueryRow(`SELECT COUNT(*) FROM persons WHERE runner IS NOT NULL AND (pw_hash='' OR admin=1 OR disabled=1 OR runner<0 OR runner>=36)`).Scan(&bad)
	if bad != 0 {
		t.Fatalf("배정 대상이 아닌 사람에게 번호가 갔다: %d", bad)
	}
	// 앞 번호부터 차례로 주지 않았다(같은 순서면 user00..user35 가 0..35 가 된다).
	seq := 0
	for i := 0; i < 36; i++ {
		var r sql.NullInt64
		d.sql.QueryRow(`SELECT runner FROM persons WHERE id=?`, fmt.Sprintf("user%02d", i)).Scan(&r)
		if r.Valid && int(r.Int64) == i {
			seq++
		}
	}
	if seq == 36 {
		t.Fatal("번호가 순서대로 배정됐다")
	}
}

func TestRunnerSetAndRelease(t *testing.T) {
	d, _ := openTemp(t)
	err := d.Update(func(tx *Tx) error {
		for _, id := range []string{"alice", "bob"} {
			if err := tx.AddPerson(id); err != nil {
				return err
			}
		}
		if _, ok, _ := tx.PersonRunner("alice"); ok {
			t.Error("AddPerson 은 runner 를 NULL 로 둬야 한다")
		}
		if err := tx.SetRunner("alice", 5); err != nil {
			return err
		}
		if err := tx.SetRunner("alice", 5); err != nil {
			t.Errorf("같은 번호 재설정: %v", err)
		}
		if err := tx.SetRunner("bob", 5); !errors.Is(err, ErrRunnerTaken) {
			t.Errorf("충돌 = %v", err)
		}
		for _, n := range []int{-1, RunnerCount} {
			if err := tx.SetRunner("bob", n); !errors.Is(err, ErrRunnerRange) {
				t.Errorf("범위 밖 %d = %v", n, err)
			}
		}
		if err := tx.SetRunner("nobody", 1); !errors.Is(err, ErrNotFound) {
			t.Errorf("없는 사람 = %v", err)
		}
		// 바꾸면 이전 번호가 풀린다.
		if err := tx.SetRunner("alice", 6); err != nil {
			return err
		}
		if err := tx.SetRunner("bob", 5); err != nil {
			t.Errorf("풀린 번호: %v", err)
		}
		m, err := tx.Runners()
		if err != nil || m["alice"] != 6 || m["bob"] != 5 || len(m) != 2 {
			t.Errorf("Runners = %v %v", m, err)
		}
		if taken, _ := tx.TakenRunners(); len(taken) != 2 || taken[0] != 5 || taken[1] != 6 {
			t.Errorf("TakenRunners = %v", taken)
		}
		// disable 은 반납한다.
		if _, err := tx.DisablePerson("bob"); err != nil {
			return err
		}
		if _, ok, _ := tx.PersonRunner("bob"); ok {
			t.Error("비활성화했는데 번호가 남았다")
		}
		// enable 해도 러너는 배정하지 않는다(다시 redeem 할 때 받는다).
		if err := tx.EnablePerson("bob"); err != nil {
			return err
		}
		if _, ok, _ := tx.PersonRunner("bob"); ok {
			t.Error("재활성화로 번호가 배정됐다")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAssignRandomRunner(t *testing.T) {
	d, _ := openTemp(t)
	err := d.Update(func(tx *Tx) error {
		for i := 0; i < RunnerCount+1; i++ {
			if err := tx.AddPerson(fmt.Sprintf("user%02d", i)); err != nil {
				return err
			}
			if err := tx.AssignRandomRunner(fmt.Sprintf("user%02d", i)); err != nil {
				return err
			}
		}
		m, _ := tx.Runners()
		if len(m) != RunnerCount {
			t.Errorf("배정 수 = %d", len(m))
		}
		if _, ok, _ := tx.PersonRunner(fmt.Sprintf("user%02d", RunnerCount)); ok {
			t.Error("남은 번호가 없는데 배정됐다")
		}
		before := m["user00"]
		if err := tx.AssignRandomRunner("user00"); err != nil {
			return err
		}
		if n, _, _ := tx.PersonRunner("user00"); n != before {
			t.Error("이미 있는 번호가 바뀌었다")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// 관리자로 올리면 번호를 반납하고, 열 때 비활성·관리자의 번호를 정리한다.
func TestRunnerReleasedForAdminAndCleanedOnOpen(t *testing.T) {
	d, p := openTemp(t)
	if err := d.Update(func(tx *Tx) error {
		for i, id := range []string{"alice", "bob", "carol"} {
			if err := tx.AddPerson(id); err != nil {
				return err
			}
			if err := tx.SetRunner(id, i); err != nil {
				return err
			}
		}
		if err := tx.SetPersonAdmin("alice", true); err != nil {
			return err
		}
		if _, ok, _ := tx.PersonRunner("alice"); ok {
			t.Error("관리자로 올렸는데 번호가 남았다")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// v10 바이너리가 비활성화한 상황을 흉내 낸다.
	if _, err := d.sql.Exec(`UPDATE persons SET disabled=1 WHERE id='bob'`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.sql.Exec(`UPDATE persons SET admin=1 WHERE id='carol'`); err != nil {
		t.Fatal(err)
	}
	d.Close()
	d2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	if a, _, _ := runnerCounts(t, d2); a != 0 {
		t.Fatalf("정리 뒤 배정 = %d", a)
	}
}
