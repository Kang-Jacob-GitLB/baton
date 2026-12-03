package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"baton/internal/store"
)

func init() { store.PasswordIterations = 1000 } // 시험 속도(운영 기본값은 store 시험이 확인한다)

// adminIn 은 표준입력을 in 으로 바꿔 runAdmin 을 돌린다.
func adminIn(t *testing.T, in string, args ...string) (int, string) {
	t.Helper()
	old := os.Stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	w.WriteString(in)
	w.Close()
	os.Stdin = r
	defer func() { os.Stdin = old; r.Close() }()
	return adminOut(t, args...)
}

func TestAdminPasswordSet(t *testing.T) {
	p, d := reviewDB(t)
	adminOut(t, "person", "add", "boss", "--admin", "--db", p)
	adminOut(t, "person", "add", "grace", "--db", p, "--url", "https://h")
	hashOf := func(id string) (h string) {
		d.View(func(tx *store.Tx) (err error) { h, _, err = tx.PasswordHash(id); return })
		return
	}
	// 관리자가 아닌 계정은 거부
	if c, _ := adminIn(t, "long-enough-pw1\nlong-enough-pw1\n", "password", "set", "grace", "--db", p); c == 0 || hashOf("grace") != "" {
		t.Fatalf("일반 사람에게 비밀번호가 설정됐다 (%d)", c)
	}
	// 두 번 입력이 다르면 거부, 약하면 거부, 입력 없으면 거부
	for name, in := range map[string]string{"불일치": "long-enough-pw1\nlong-enough-pw2\n", "짧음": "short\nshort\n", "id 포함": "xx-boss-xxxxxx\nxx-boss-xxxxxx\n", "빈 입력": ""} {
		if c, _ := adminIn(t, in, "password", "set", "boss", "--db", p); c == 0 || hashOf("boss") != "" {
			t.Fatalf("%s 가 통과했다", name)
		}
	}
	if c, out := adminIn(t, "long-enough-pw1\nlong-enough-pw1\n", "password", "set", "boss", "--db", p); c != 0 || strings.Contains(out, "long-enough") {
		t.Fatalf("set = %d %q", c, out)
	}
	h := hashOf("boss")
	if !strings.HasPrefix(h, "pbkdf2-sha256$") || strings.Contains(h, "long-enough") || !store.VerifyPassword(h, "long-enough-pw1") {
		t.Fatalf("저장 해시 = %q", h)
	}
	// 감사에 비밀번호·해시가 없다
	d.View(func(tx *store.Tx) error {
		rows, _ := tx.ListAudit(50)
		found := false
		for _, r := range rows {
			if strings.Contains(r.Detail+r.Target, "long-enough") || strings.Contains(r.Detail, "pbkdf2") {
				t.Fatalf("감사에 비밀번호: %+v", r)
			}
			if r.Action == "password.set" && r.Target == "boss" {
				found = true
			}
		}
		if !found {
			t.Fatal("password.set 감사 없음")
		}
		return nil
	})
}

func TestAdminInviteResetAndAdminRefused(t *testing.T) {
	db := filepath.Join(t.TempDir(), "mail.db")
	adminOut(t, "init", "--db", db)
	adminOut(t, "person", "add", "boss", "--admin", "--db", db)
	adminOut(t, "person", "add", "grace", "--db", db, "--url", "https://h")
	c, out := adminOut(t, "invite", "issue", "grace", "--reset", "--db", db, "--url", "https://h:7443")
	if c != 0 || !strings.Contains(out, "https://h:7443/console/reset#btr_") {
		t.Fatalf("--reset = %d %q", c, out)
	}
	// 종류별로 대기 초대가 1개씩 남는다(가입 초대와 재설정 초대가 서로를 폐기하지 않는다)
	c, out = adminOut(t, "invite", "list", "--db", db)
	if c != 0 || !strings.Contains(out, "grace\tjoin\tpending") || !strings.Contains(out, "grace\treset\tpending") {
		t.Fatalf("list = %d %q", c, out)
	}
	// 관리자 계정에는 초대를 발급하지 않는다
	for _, a := range [][]string{{"invite", "issue", "boss"}, {"invite", "issue", "boss", "--reset"}} {
		if c, out := adminOut(t, append(a, "--db", db, "--url", "https://h")...); c == 0 || strings.Contains(out, "#bt") {
			t.Fatalf("관리자 초대 %v = %d %q", a, c, out)
		}
	}
}

// 승격은 토큰·초대·개인 비밀번호를 모두 회수하고, 강등은 관리 비밀번호를 지운다.
func TestAdminOnRevokesTokensAndPassword(t *testing.T) {
	p, d := reviewDB(t)
	adminOut(t, "person", "add", "pat", "--db", p, "--url", "https://h")
	var tok string
	hash, _ := store.HashPassword("pat-personal-pw")
	if err := d.Update(func(tx *store.Tx) (err error) {
		if tok, err = tx.IssueToken("pat"); err != nil {
			return
		}
		return tx.SetPassword("pat", hash)
	}); err != nil {
		t.Fatal(err)
	}
	if c, _ := adminOut(t, "person", "admin", "pat", "on", "--db", p); c != 0 {
		t.Fatal("on 실패")
	}
	d.View(func(tx *store.Tx) error {
		if _, ok, _ := tx.LookupToken(store.HashToken(tok)); ok {
			t.Fatal("승격 뒤에도 토큰이 살아 있다")
		}
		if h, _, _ := tx.PasswordHash("pat"); h != "" {
			t.Fatal("개인 비밀번호가 남았다")
		}
		return nil
	})
	if c, _ := adminIn(t, "admin-secret-pw1\nadmin-secret-pw1\n", "password", "set", "pat", "--db", p); c != 0 {
		t.Fatal("관리자 비밀번호 설정 실패")
	}
	adminOut(t, "person", "admin", "pat", "off", "--db", p)
	d.View(func(tx *store.Tx) error {
		if h, _, _ := tx.PasswordHash("pat"); h != "" {
			t.Fatal("강등 뒤 관리 비밀번호가 남았다")
		}
		return nil
	})
}
