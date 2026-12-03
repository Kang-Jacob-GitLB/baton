package main

import (
	"strings"
	"testing"

	"baton/internal/store"
)

// 이미 관리자인 계정에 person admin on 을 다시 실행하면 열려 있던 관리 세션을 끊는다. 관리자에게는 CLI 로 토큰도 발급하지 않는다.
// password set 은 실패하면 "설정했다"를 출력하지 않고 성공했을 때만 출력한다.
func TestAdminOnAgainEndsAdminSessionsAndNoToken(t *testing.T) {
	p, d := reviewDB(t)
	adminOut(t, "person", "add", "boss", "--admin", "--db", p)
	var idHash string
	d.Update(func(tx *store.Tx) error {
		cs, _, err := tx.NewAdminSession("boss", "")
		idHash = cs.IDHash
		return err
	})
	alive := func() (ok bool) {
		d.View(func(tx *store.Tx) (err error) { _, ok, err = tx.AdminSessionByHash(idHash); return })
		return
	}
	if !alive() {
		t.Fatal("관리 세션 준비 실패")
	}
	if c, _ := adminOut(t, "person", "admin", "boss", "on", "--db", p); c != 0 || alive() {
		t.Fatalf("on 재실행 = %d, 관리 세션 생존 = %v", c, alive())
	}
	if c, _ := adminOut(t, "token", "issue", "boss", "--db", p); c == 0 {
		t.Fatal("관리자에게 토큰이 발급됐다")
	}
	if c, out := adminIn(t, "long-enough-pw1\nlong-enough-pw2\n", "password", "set", "boss", "--db", p); c == 0 || strings.Contains(out, "설정했다") {
		t.Fatalf("실패한 set = %d %q", c, out)
	}
	if c, out := adminIn(t, "long-enough-pw1\nlong-enough-pw1\n", "password", "set", "boss", "--db", p); c != 0 || !strings.Contains(out, "boss 비밀번호를 설정했다") {
		t.Fatalf("set = %d %q", c, out)
	}
	if !strings.Contains(adminUsage, "대화형") {
		t.Fatal("사용법에 대화형 입력 안내가 없다")
	}
}
