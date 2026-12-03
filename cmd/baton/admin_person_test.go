package main

import (
	"path/filepath"
	"strings"
	"testing"

	"baton/internal/store"
)

// 첫 관리자는 CLI 로만 지정한다: person add --admin(초대 없음), person admin on|off.
func TestAdminPersonAdminFlag(t *testing.T) {
	db := filepath.Join(t.TempDir(), "mail.db")
	if c, _ := adminOut(t, "init", "--db", db); c != 0 {
		t.Fatalf("init = %d", c)
	}
	if c, out := adminOut(t, "person", "add", "frank", "--admin", "--db", db, "--url", "https://h:7443"); c != 0 || strings.Contains(out, "bti_") || !strings.Contains(out, "password set") {
		t.Fatalf("add --admin = %d %q", c, out)
	}
	if c, _ := adminOut(t, "person", "add", "grace", "--db", db, "--url", "https://h:7443"); c != 0 {
		t.Fatalf("add = %d", c)
	}
	isAdmin := func(id string) bool {
		d, err := store.Open(db)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		var on bool
		d.View(func(tx *store.Tx) (err error) { on, err = tx.PersonAdmin(id); return })
		return on
	}
	if !isAdmin("frank") || isAdmin("grace") {
		t.Fatal("--admin 이 반영되지 않았다")
	}
	if c, _ := adminOut(t, "person", "admin", "grace", "on", "--db", db); c != 0 || !isAdmin("grace") {
		t.Fatalf("on = %d", c)
	}
	if c, _ := adminOut(t, "person", "admin", "grace", "off", "--db", db); c != 0 || isAdmin("grace") {
		t.Fatalf("off = %d", c)
	}
	if c, _ := adminOut(t, "person", "admin", "ghost", "on", "--db", db); c == 0 {
		t.Fatal("없는 사람이 성공했다")
	}
	if c, _ := adminOut(t, "person", "admin", "grace", "maybe", "--db", db); c == 0 {
		t.Fatal("잘못된 인자가 성공했다")
	}
	d, _ := store.Open(db)
	defer d.Close()
	var acts []string
	d.View(func(tx *store.Tx) error {
		rows, _ := tx.ListAudit(50)
		for _, r := range rows {
			acts = append(acts, r.Action+" "+r.Target+" "+r.Detail)
		}
		return nil
	})
	all := strings.Join(acts, "\n")
	if !strings.Contains(all, `person.admin grace {"admin":true,"admin_sessions":0,"console_sessions":0,"ended_sessions":0,"invites_revoked":1,"tokens_revoked":0}`) || !strings.Contains(all, `person.admin grace {"admin":false,"admin_sessions":0,"invites_revoked":0}`) {
		t.Fatalf("감사 = %s", all)
	}
}
