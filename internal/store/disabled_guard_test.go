package store

import (
	"errors"
	"testing"
)

// 비활성(disabled=1) 사람에 대한 스토어 방어선: 비밀번호 설정(If·Setup)과 초대 소모. DisablePerson 은 초대를 먼저 폐기하므로
// 우회 경로(DB 직접 조작·경합)를 직접 만들어 가드만 시험한다.
func TestDisabledGuardsPasswordAndRedeem(t *testing.T) {
	d, _ := openTemp(t)
	var join, reset string
	if err := d.Update(func(tx *Tx) error {
		if err := tx.AddPerson("frank"); err != nil {
			return err
		}
		var err error
		if join, err = tx.CreateInviteKind("frank", "cli", InviteJoin); err != nil {
			return err
		}
		reset, err = tx.CreateInviteKind("frank", "cli", InviteReset)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.sql.Exec(`UPDATE persons SET disabled=1 WHERE id='frank'`); err != nil {
		t.Fatal(err)
	}
	d.Update(func(tx *Tx) error {
		if _, err := tx.SetPasswordIf("frank", "", "h"); !errors.Is(err, ErrPersonDisabled) {
			t.Errorf("SetPasswordIf = %v", err)
		}
		if _, err := tx.SetPasswordSetup("frank", "h"); !errors.Is(err, ErrPersonDisabled) {
			t.Errorf("SetPasswordSetup = %v", err)
		}
		for _, c := range []struct{ code, kind string }{{join, InviteJoin}, {reset, InviteReset}} {
			if _, _, ok, err := tx.RedeemInvite(c.code, c.kind, "ip"); !errors.Is(err, ErrPersonDisabled) || ok {
				t.Errorf("RedeemInvite(%s) = %v %v", c.kind, ok, err)
			}
		}
		return nil
	})
	d.View(func(tx *Tx) error {
		for _, c := range []string{join, reset} {
			if _, _, reason, _ := tx.InviteState(c); reason != "" {
				t.Errorf("가드가 있어도 초대가 소모됐다: %s", reason)
			}
		}
		if h, _, _ := tx.PasswordHash("frank"); h != "" {
			t.Error("비밀번호가 설정됐다")
		}
		return nil
	})
}
