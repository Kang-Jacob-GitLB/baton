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

// person admin on 은 그 사람을 모든 방에서 뺀다(관리자가 방 기록을 읽을 수 있는 경로를 남기지 않는다).
func TestAdminPersonAdminOnRemovesFromRooms(t *testing.T) {
	db := filepath.Join(t.TempDir(), "mail.db")
	adminOut(t, "init", "--db", db)
	adminOut(t, "person", "add", "frank", "--db", db, "--url", "https://h:7443")
	adminOut(t, "person", "add", "grace", "--db", db, "--url", "https://h:7443")
	d, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	var roomID int64
	err = d.Update(func(tx *store.Tx) error {
		r, err := tx.CreateRoom("web", "t", store.RoomPrivate, "frank")
		if err != nil {
			return err
		}
		roomID = r.ID
		return tx.AddRoomMember(r.ID, "grace", store.RoleMember)
	})
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	if c, _ := adminOut(t, "person", "admin", "grace", "on", "--db", db); c != 0 {
		t.Fatalf("on = %d", c)
	}
	d, _ = store.Open(db)
	defer d.Close()
	var member bool
	var audited bool
	d.View(func(tx *store.Tx) error {
		member, _ = tx.IsRoomMember(roomID, "grace")
		rows, _ := tx.ListAudit(50)
		for _, r := range rows {
			if r.Action == "room.member_remove" && r.Target == "web" && strings.Contains(r.Detail, `"via":"admin_on"`) {
				audited = true
			}
		}
		return nil
	})
	if member || !audited {
		t.Fatalf("member=%v audited=%v", member, audited)
	}
}

// person disable 도 방에서 빼고 room.member_remove{via:disable} 를 감사한다.
func TestAdminPersonDisableAuditsRooms(t *testing.T) {
	db := filepath.Join(t.TempDir(), "mail.db")
	adminOut(t, "init", "--db", db)
	adminOut(t, "person", "add", "frank", "--db", db, "--url", "https://h:7443")
	adminOut(t, "person", "add", "grace", "--db", db, "--url", "https://h:7443")
	d, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	err = d.Update(func(tx *store.Tx) error {
		r, err := tx.CreateRoom("web", "t", store.RoomPrivate, "frank")
		if err != nil {
			return err
		}
		return tx.AddRoomMember(r.ID, "grace", store.RoleMember)
	})
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	if c, _ := adminOut(t, "person", "disable", "grace", "--db", db); c != 0 {
		t.Fatalf("disable = %d", c)
	}
	d, _ = store.Open(db)
	defer d.Close()
	audited := false
	d.View(func(tx *store.Tx) error {
		rows, _ := tx.ListAudit(50)
		for _, r := range rows {
			if r.Action == "room.member_remove" && r.Target == "web" && strings.Contains(r.Detail, `"via":"disable"`) {
				audited = true
			}
		}
		return nil
	})
	if !audited {
		t.Fatal("room.member_remove 감사가 없다")
	}
}
