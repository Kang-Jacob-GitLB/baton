package main

import (
	"path/filepath"
	"strings"
	"testing"

	"baton/internal/store"
)

func reviewDB(t *testing.T) (string, *store.DB) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "mail.db")
	if c, _ := adminOut(t, "init", "--db", p); c != 0 {
		t.Fatal("init 실패")
	}
	d, err := store.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return p, d
}

// CLI 감사 actor 는 "cli" 이고, admin id 는 사람으로 만들 수 있으며 예약 id 는 거부한다.
func TestAdminCLIActorAndReservedIDs(t *testing.T) {
	p, d := reviewDB(t)
	if c, _ := adminOut(t, "person", "add", "admin", "--admin", "--db", p, "--url", "https://h:7443"); c != 0 {
		t.Fatal("admin id 추가 실패")
	}
	for _, id := range []string{"cli", "system", "anonymous"} {
		if c, _ := adminOut(t, "person", "add", id, "--db", p); c == 0 {
			t.Fatalf("예약 id %s 가 만들어졌다", id)
		}
	}
	d.View(func(tx *store.Tx) error {
		rows, _ := tx.ListAudit(50)
		if len(rows) == 0 {
			t.Fatal("감사 없음")
		}
		for _, r := range rows {
			if r.Actor != "cli" {
				t.Errorf("actor = %q (%s)", r.Actor, r.Action)
			}
		}
		return nil
	})
}

// person admin on 은 그 사람의 Claude 세션을 종료한다.
func TestAdminOnEndsSessions(t *testing.T) {
	p, d := reviewDB(t)
	adminOut(t, "person", "add", "grace", "--db", p, "--url", "https://h:7443")
	err := d.Update(func(tx *store.Tx) error {
		_, _, err := tx.RegisterSession(store.RegisterInput{Person: "grace", ClaudeSessionID: "c1", Host: "h", Project: "p"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	live := func() int {
		n := 0
		d.View(func(tx *store.Tx) error { l, _ := tx.LiveSessions("grace", "", ""); n = len(l); return nil })
		return n
	}
	if live() != 1 {
		t.Fatal("세션 준비 실패")
	}
	if c, _ := adminOut(t, "person", "admin", "grace", "on", "--db", p); c != 0 {
		t.Fatal("on 실패")
	}
	if live() != 0 {
		t.Fatal("관리자 전환 뒤에도 세션이 살아 있다")
	}
}

func redeemReason(t *testing.T, d *store.DB, code string) (reason string, ok bool) {
	t.Helper()
	if err := d.Update(func(tx *store.Tx) (err error) {
		_, reason, ok, err = tx.RedeemInvite(code, store.InviteJoin, "1.1.1.1")
		return
	}); err != nil {
		t.Fatal(err)
	}
	return
}

// 웹 관리자가 만든 대기 초대가 그 사람을 관리자로 올린 뒤 관리자 토큰으로 바뀌면 안 된다.
func TestAdminOnRevokesPendingInvites(t *testing.T) {
	p, d := reviewDB(t)
	adminOut(t, "person", "add", "boss", "--admin", "--db", p, "--url", "https://h:7443")
	adminOut(t, "person", "add", "pat", "--db", p, "--url", "https://h:7443")
	var code string
	if err := d.Update(func(tx *store.Tx) (err error) { code, err = tx.CreateInvite("pat", "boss"); return }); err != nil {
		t.Fatal(err)
	}
	if c, _ := adminOut(t, "person", "admin", "pat", "on", "--db", p); c != 0 {
		t.Fatal("on 실패")
	}
	if reason, ok := redeemReason(t, d, code); ok || reason != store.InviteRevoked {
		t.Fatalf("승격 뒤 대기 초대 redeem = %v %q", ok, reason)
	}
}

// 권한을 회수하면 그 사람이 발급한 대기 초대와 본인의 대기 초대가 폐기돼 redeem 이 실패한다. 남의(cli) 초대는 남는다.
func TestAdminOffRevokesInvites(t *testing.T) {
	p, d := reviewDB(t)
	adminOut(t, "person", "add", "boss", "--admin", "--db", p, "--url", "https://h:7443")
	adminOut(t, "person", "add", "carol", "--db", p, "--url", "https://h:7443")
	adminOut(t, "person", "add", "dave", "--db", p, "--url", "https://h:7443")
	var byBoss, own, byCLI string
	err := d.Update(func(tx *store.Tx) (err error) {
		if byBoss, err = tx.CreateInvite("carol", "boss"); err != nil {
			return
		}
		if byCLI, err = tx.CreateInvite("dave", "cli"); err != nil {
			return
		}
		own, err = tx.CreateInvite("boss", "cli")
		return
	})
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := adminOut(t, "person", "admin", "boss", "off", "--db", p); c != 0 {
		t.Fatal("off 실패")
	}
	for name, code := range map[string]string{"boss 발급": byBoss, "boss 본인": own} {
		if reason, ok := redeemReason(t, d, code); ok || reason != store.InviteRevoked {
			t.Fatalf("%s redeem = %v %q", name, ok, reason)
		}
	}
	if _, ok := redeemReason(t, d, byCLI); !ok {
		t.Fatal("cli 가 발급한 다른 사람의 초대까지 폐기됐다")
	}
}

// CLI token revoke 는 그 토큰 주인의 대기 초대도 폐기한다.
func TestAdminTokenRevokeRevokesPendingInvites(t *testing.T) {
	p, d := reviewDB(t)
	adminOut(t, "person", "add", "carol", "--db", p, "--url", "https://h:7443")
	var tok, code string
	err := d.Update(func(tx *store.Tx) (err error) {
		if tok, err = tx.IssueToken("carol"); err != nil {
			return
		}
		code, err = tx.CreateInvite("carol", "cli")
		return
	})
	if err != nil {
		t.Fatal(err)
	}
	prefix := tok[:len("btk_carol_")+6]
	if c, out := adminOut(t, "token", "revoke", prefix, "--db", p); c != 0 || !strings.Contains(out, "폐기한 대기 초대 1개") {
		t.Fatalf("revoke = %d %q", c, out)
	}
	if reason, ok := redeemReason(t, d, code); ok || reason != store.InviteRevoked {
		t.Fatalf("redeem = %v %q", ok, reason)
	}
}
