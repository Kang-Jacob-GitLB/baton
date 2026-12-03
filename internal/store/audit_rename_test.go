package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// openV4 는 v4 까지 적용한 DB 에 persons 와 audit(actor=admin, actor=frank) 행을 넣고 경로를 돌려준다.
func openV4(t *testing.T, persons string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "mail.db")
	raw, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`CREATE TABLE schema_version(version INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for v := 0; v < 4; v++ {
		if _, err := raw.Exec(migrations[v]); err != nil {
			t.Fatalf("v%d: %v", v+1, err)
		}
		raw.Exec(`INSERT INTO schema_version(version) VALUES(?)`, v+1)
	}
	if _, err := raw.Exec(persons); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO audit(at, actor, action, target) VALUES(1,'admin','person.add','x'), (1,'frank','ack','y')`); err != nil {
		t.Fatal(err)
	}
	return p
}

func auditCount(t *testing.T, d *DB, actor string) (n int) {
	t.Helper()
	d.sql.QueryRow(`SELECT COUNT(*) FROM audit WHERE actor=?`, actor).Scan(&n)
	return
}

// admin 사람이 없으면 옛 CLI 감사 행(actor=admin)이 cli 로 바뀌고, invites.created_by 가 생긴다.
func TestMigrateV5AuditActorRename(t *testing.T) {
	d, err := Open(openV4(t, `INSERT INTO persons(id, created) VALUES('frank', 1)`))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if a, c, j := auditCount(t, d, "admin"), auditCount(t, d, "cli"), auditCount(t, d, "frank"); a != 0 || c != 1 || j != 1 {
		t.Fatalf("admin=%d cli=%d frank=%d", a, c, j)
	}
	if _, err := d.sql.Exec(`SELECT created_by FROM invites`); err != nil {
		t.Fatalf("invites.created_by: %v", err)
	}
}

// 'admin' 사람이 있으면 그 사람의 감사 행일 수 있으므로 바꾸지 않는다.
func TestMigrateV5AuditActorKeptWhenAdminPerson(t *testing.T) {
	d, err := Open(openV4(t, `INSERT INTO persons(id, created) VALUES('admin', 1)`))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if a, c := auditCount(t, d, "admin"), auditCount(t, d, "cli"); a != 1 || c != 0 {
		t.Fatalf("admin=%d cli=%d", a, c)
	}
	if _, err := d.sql.Exec(`SELECT created_by FROM invites`); err != nil {
		t.Fatalf("invites.created_by: %v", err)
	}
}
