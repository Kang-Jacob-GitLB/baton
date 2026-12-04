package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"baton/internal/store"
)

// adminOut 은 runAdmin 을 돌리고 종료 코드와 표준 출력을 돌려준다.
func adminOut(t *testing.T, args ...string) (int, string) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := runAdmin(args)
	w.Close()
	os.Stdout = old
	b, _ := io.ReadAll(r)
	return code, string(b)
}

// C8: 사람 추가 메시지와 초대 링크는 커밋이 성공한 뒤에만 출력한다. 실패한 명령은 링크를 출력하지 않는다.
func TestAdminPrintsInviteOnlyAfterCommit(t *testing.T) {
	db := filepath.Join(t.TempDir(), "mail.db")
	if c, _ := adminOut(t, "init", "--db", db); c != 0 {
		t.Fatalf("init = %d", c)
	}
	c, out := adminOut(t, "person", "add", "frank", "--db", db, "--url", "https://h:7443")
	if c != 0 || !strings.Contains(out, "사람 추가: frank") || !strings.Contains(out, "https://h:7443/console/invite#bti_") {
		t.Fatalf("person add = %d %q", c, out)
	}
	c, out = adminOut(t, "invite", "issue", "frank", "--db", db, "--url", "https://h:7443/")
	if c != 0 || !strings.Contains(out, "https://h:7443/console/invite#bti_") {
		t.Fatalf("invite issue = %d %q", c, out)
	}
	// 없는 사람이면 실패하고 링크는 출력하지 않는다.
	if c, out = adminOut(t, "invite", "issue", "ghost", "--db", db, "--url", "https://h:7443"); c == 0 || strings.Contains(out, "bti_") {
		t.Fatalf("없는 사람 invite issue = %d %q", c, out)
	}
	// 이미 있는 사람 추가는 실패하고 "사람 추가" 도 링크도 출력하지 않는다.
	if c, out = adminOut(t, "person", "add", "frank", "--db", db, "--url", "https://h:7443"); c == 0 || strings.Contains(out, "사람 추가") || strings.Contains(out, "bti_") {
		t.Fatalf("중복 person add = %d %q", c, out)
	}
}

// person disable 은 접근 수단을 회수하고, enable 은 복구하지 않는다. 없는 사람은 실패한다.
func TestAdminPersonDisableEnable(t *testing.T) {
	db := filepath.Join(t.TempDir(), "mail.db")
	adminOut(t, "init", "--db", db)
	adminOut(t, "person", "add", "frank", "--db", db, "--url", "https://h:7443")
	if c, _ := adminOut(t, "token", "issue", "frank", "--db", db); c != 0 {
		t.Fatalf("token issue = %d", c)
	}
	c, out := adminOut(t, "person", "disable", "frank", "--db", db)
	if c != 0 || !strings.Contains(out, "토큰 1개 회수") || !strings.Contains(out, "대기 초대 1개 폐기") {
		t.Fatalf("disable = %d %q", c, out)
	}
	if c, _ = adminOut(t, "person", "disable", "ghost", "--db", db); c == 0 {
		t.Fatal("없는 사람 disable 이 성공했다")
	}
	if c, out = adminOut(t, "person", "enable", "frank", "--db", db); c != 0 || !strings.Contains(out, "복구되지 않는다") {
		t.Fatalf("enable = %d %q", c, out)
	}
	if c, out = adminOut(t, "audit", "--db", db); c != 0 || !strings.Contains(out, "person.disable") || !strings.Contains(out, "person.enable") {
		t.Fatalf("audit = %d %q", c, out)
	}
}

// token revoke --all: 토큰 전부·콘솔 세션·초대를 회수하고 비밀번호를 지운다(콘솔 "전부 회수"와 같다). DB 상태까지 본다.
func TestAdminTokenRevokeAll(t *testing.T) {
	p, d := reviewDB(t)
	adminOut(t, "person", "add", "frank", "--db", p)
	var toks []string
	hash, _ := store.HashPassword("frank-personal-pw")
	if err := d.Update(func(tx *store.Tx) error {
		for i := 0; i < 2; i++ {
			tok, err := tx.IssueToken("frank")
			if err != nil {
				return err
			}
			toks = append(toks, tok)
		}
		if _, _, err := tx.NewConsoleSession("frank", "", "ip"); err != nil {
			return err
		}
		return tx.SetPassword("frank", hash)
	}); err != nil {
		t.Fatal(err)
	}
	c, out := adminOut(t, "token", "revoke", "--all", "frank", "--db", p)
	if c != 0 || !strings.Contains(out, "토큰 2개") || !strings.Contains(out, "비밀번호 삭제") || !strings.Contains(out, "invite issue frank") {
		t.Fatalf("revoke --all = %d %q", c, out)
	}
	d.View(func(tx *store.Tx) error {
		for _, tok := range toks {
			if _, ok, _ := tx.LookupToken(store.HashToken(tok)); ok {
				t.Error("토큰이 남았다")
			}
		}
		if h, _, _ := tx.PasswordHash("frank"); h != "" {
			t.Error("비밀번호가 남았다")
		}
		if n, _ := tx.DeleteConsoleSessionsByPerson("frank"); n != 0 {
			t.Errorf("콘솔 세션 %d개가 남았다", n)
		}
		if n, _ := tx.RevokeInvites("frank"); n != 0 {
			t.Errorf("대기 초대 %d개가 남았다", n)
		}
		return nil
	})
	if c, _ = adminOut(t, "token", "revoke", "--all", "ghost", "--db", p); c == 0 {
		t.Fatal("없는 사람이 성공했다")
	}
	if c, out = adminOut(t, "audit", "--db", p); !strings.Contains(out, "password_cleared") {
		t.Fatalf("audit = %d %q", c, out)
	}
}

// token revoke --all 은 관리자를 거부한다(관리자는 password set 으로 비밀번호를 바꾸고 관리 세션을 끊는다).
// password set 은 기존 관리 세션을 지운다.
func TestAdminRevokeAllRejectsAdminAndPasswordSetEndsAdminSessions(t *testing.T) {
	p, d := reviewDB(t)
	adminOut(t, "person", "add", "boss", "--admin", "--db", p)
	if c, out := adminIn(t, "long-enough-pw1\nlong-enough-pw1\n", "password", "set", "boss", "--db", p); c != 0 {
		t.Fatalf("password set = %d %q", c, out)
	}
	var idHash string
	if err := d.Update(func(tx *store.Tx) error {
		cs, _, err := tx.NewAdminSession("boss", "ip")
		idHash = cs.IDHash
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if c, _ := adminOut(t, "token", "revoke", "--all", "boss", "--db", p); c != 1 {
		t.Fatalf("관리자 대상 rc = %d", c)
	}
	d.View(func(tx *store.Tx) error {
		if h, _, _ := tx.PasswordHash("boss"); h == "" {
			t.Error("거부됐는데 관리자 비밀번호가 지워졌다")
		}
		if _, ok, _ := tx.AdminSessionByHash(idHash); !ok {
			t.Error("거부됐는데 관리 세션이 지워졌다")
		}
		return nil
	})
	if c, _ := adminIn(t, "another-long-pw2\nanother-long-pw2\n", "password", "set", "boss", "--db", p); c != 0 {
		t.Fatal("password set 실패")
	}
	d.View(func(tx *store.Tx) error {
		if _, ok, _ := tx.AdminSessionByHash(idHash); ok {
			t.Error("password set 이 기존 관리 세션을 끊지 않았다")
		}
		return nil
	})
}

// 비활성화된 사람에게는 CLI 의 invite issue·token issue·password set 도 실패하고 아무것도 만들지 않는다.
func TestAdminDisabledPersonRefusals(t *testing.T) {
	p, d := reviewDB(t)
	adminOut(t, "person", "add", "frank", "--db", p)
	adminOut(t, "person", "add", "boss", "--admin", "--db", p)
	adminOut(t, "person", "disable", "frank", "--db", p)
	if err := d.Update(func(tx *store.Tx) error { _, err := tx.DisablePerson("boss"); return err }); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"invite", "issue", "frank", "--db", p},
		{"invite", "issue", "frank", "--reset", "--db", p},
		{"token", "issue", "frank", "--db", p},
	} {
		if c, out := adminOut(t, args...); c == 0 || strings.Contains(out, "btk_") || strings.Contains(out, "#bt") {
			t.Errorf("%v = %d %q", args, c, out)
		}
	}
	if c, _ := adminIn(t, "long-enough-pw1\nlong-enough-pw1\n", "password", "set", "boss", "--db", p); c == 0 {
		t.Error("비활성 관리자에게 비밀번호가 설정됐다")
	}
	d.View(func(tx *store.Tx) error {
		if n, _ := tx.ActiveTokenCount("frank"); n != 0 {
			t.Error("토큰이 만들어졌다")
		}
		if h, _, _ := tx.PasswordHash("boss"); h != "" {
			t.Error("비밀번호가 저장됐다")
		}
		if n, _ := tx.RevokeInvites("frank"); n != 0 {
			t.Errorf("초대 %d개가 만들어졌다", n)
		}
		return nil
	})
}

// invite issue --reset 출력: 활성 토큰이 없으면 링크만으로 재설정하고 24시간 발급 지연이 있다고 알린다.
func TestAdminResetInviteOutputByActiveTokens(t *testing.T) {
	p, _ := reviewDB(t)
	adminOut(t, "person", "add", "frank", "--db", p, "--url", "https://h:7443")
	c, out := adminOut(t, "invite", "issue", "frank", "--reset", "--db", p, "--url", "https://h:7443")
	if c != 0 || !strings.Contains(out, "링크만으로 재설정") || !strings.Contains(out, "24시간") || strings.Contains(out, "본인의 플러그인 토큰이 필요") {
		t.Fatalf("토큰 0 = %d %q", c, out)
	}
	adminOut(t, "token", "issue", "frank", "--db", p)
	c, out = adminOut(t, "invite", "issue", "frank", "--reset", "--db", p, "--url", "https://h:7443")
	if c != 0 || !strings.Contains(out, "본인의 플러그인 토큰이 필요") || strings.Contains(out, "링크만으로") {
		t.Fatalf("토큰 있음 = %d %q", c, out)
	}
}
