package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

// v4 DB 에 사람이 있는 상태에서 v5 로 올리면 admin 은 모두 0 이고 켜고 끌 수 있다.
func TestMigrateV4ToV5Admin(t *testing.T) {
	p := filepath.Join(t.TempDir(), "mail.db")
	raw, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE schema_version(version INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for v := 0; v < 4; v++ {
		if _, err := raw.Exec(migrations[v]); err != nil {
			t.Fatalf("v%d: %v", v+1, err)
		}
		raw.Exec(`INSERT INTO schema_version(version) VALUES(?)`, v+1)
	}
	if _, err := raw.Exec(`INSERT INTO persons(id, created) VALUES('frank', 1), ('grace', 1)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	d, err := Open(p)
	if err != nil {
		t.Fatalf("v5 마이그레이션: %v", err)
	}
	defer d.Close()
	var v int
	d.sql.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&v)
	if v != SchemaVersion() {
		t.Fatalf("version = %d", v)
	}
	err = d.Update(func(tx *Tx) error {
		for _, id := range []string{"frank", "grace"} {
			if on, err := tx.PersonAdmin(id); err != nil || on {
				t.Fatalf("%s 기본 admin = %v %v", id, on, err)
			}
		}
		if err := tx.SetPersonAdmin("frank", true); err != nil {
			return err
		}
		if on, _ := tx.PersonAdmin("frank"); !on {
			t.Fatal("켜기 실패")
		}
		if on, _ := tx.PersonAdmin("grace"); on {
			t.Fatal("다른 사람이 켜졌다")
		}
		if err := tx.SetPersonAdmin("ghost", true); !errors.Is(err, ErrNotFound) {
			t.Fatalf("없는 사람 = %v", err)
		}
		return tx.SetPersonAdmin("frank", false)
	})
	if err != nil {
		t.Fatal(err)
	}
}
