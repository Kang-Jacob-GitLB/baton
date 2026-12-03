package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
