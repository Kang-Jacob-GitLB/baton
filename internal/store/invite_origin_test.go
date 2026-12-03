package store

import (
	"errors"
	"path/filepath"
	"testing"
)

func openOriginTestDB(t *testing.T) *DB {
	t.Helper()
	d, err := Open(filepath.Join(t.TempDir(), "mail.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// 예약 id(cli·system·anonymous)는 사람으로 만들 수 없고 admin 은 만들 수 있다.
func TestAddPersonReservedIDs(t *testing.T) {
	d := openOriginTestDB(t)
	for _, id := range []string{"cli", "system", "anonymous"} {
		err := d.Update(func(tx *Tx) error { return tx.AddPerson(id) })
		if !errors.Is(err, ErrReservedID) {
			t.Fatalf("%s = %v", id, err)
		}
	}
	if err := d.Update(func(tx *Tx) error { return tx.AddPerson("admin") }); err != nil {
		t.Fatalf("admin id = %v", err)
	}
}

// 초대는 발급 주체를 기록하고, 주체별 일괄 폐기는 사용 전 초대만 대상으로 한다.
func TestInviteCreatedByAndRevokeByCreator(t *testing.T) {
	d := openOriginTestDB(t)
	var c1, c2, c3 string
	err := d.Update(func(tx *Tx) (err error) {
		for _, p := range []string{"boss", "carol", "dave", "erin"} {
			if err = tx.AddPerson(p); err != nil {
				return
			}
		}
		if c1, err = tx.CreateInvite("carol", "boss"); err != nil {
			return
		}
		if c2, err = tx.CreateInvite("dave", "boss"); err != nil {
			return
		}
		c3, err = tx.CreateInvite("erin", "cli")
		return
	})
	if err != nil {
		t.Fatal(err)
	}
	err = d.Update(func(tx *Tx) error {
		by, at, ok, err := tx.InviteOrigin(c1)
		if err != nil || !ok || by != "boss" || at.IsZero() {
			t.Fatalf("origin = %q %v %v %v", by, at, ok, err)
		}
		if _, _, ok, _ := tx.InviteOrigin("bti_nope"); ok {
			t.Fatal("없는 코드가 있다")
		}
		if _, _, ok, err := tx.RedeemInvite(c2, InviteJoin, "1.1.1.1"); !ok || err != nil { // 사용한 초대는 폐기 대상이 아니다
			t.Fatalf("redeem = %v %v", ok, err)
		}
		n, err := tx.RevokeInvitesCreatedBy("boss")
		if err != nil || n != 1 {
			t.Fatalf("revoke = %d %v", n, err)
		}
		if p, _ := tx.InvitePending(HashToken(c1)); p {
			t.Fatal("boss 가 발급한 초대가 남았다")
		}
		if p, _ := tx.InvitePending(HashToken(c3)); !p {
			t.Fatal("cli 초대가 폐기됐다")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
