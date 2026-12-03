package naming

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestNormalizeOrigin(t *testing.T) {
	cases := map[string]string{
		"git@Git.Example.com:Owner/Repo.git":        "git:git.example.com/owner/repo",
		"https://github.com/Owner/Repo.git":         "git:github.com/owner/repo",
		"https://user:pw@gitlab.example.com/a/b/c/": "git:gitlab.example.com/a/b/c",
		"ssh://git@host.example:2222/Team/api.git":  "git:host.example/team/api",
		"ssh://git@host.example/team/api":           "git:host.example/team/api",
		"":                                          "",
		"nonsense":                                  "",
		"https://github.com/":                       "",
	}
	for in, want := range cases {
		if got := NormalizeOrigin(in); got != want {
			t.Errorf("NormalizeOrigin(%q)=%q want %q", in, got, want)
		}
	}
}

func TestProjectNameFromKey(t *testing.T) {
	if got := ProjectNameFromKey("git:h/o/my.repo"); got != "my-repo" {
		t.Fatal(got)
	}
}

func TestProjectFallbacks(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 없음")
	}
	dir := t.TempDir()
	plain := filepath.Join(dir, "my.plain")
	os.Mkdir(plain, 0o755)
	t.Setenv("GIT_CEILING_DIRECTORIES", dir)
	if key, name := Project(plain); key != "" || name != "my-plain" {
		t.Fatalf("git 밖: %q %q", key, name)
	}
	repo := filepath.Join(dir, "wt.root")
	os.Mkdir(repo, 0o755)
	if err := exec.Command("git", "-C", repo, "init", "-q").Run(); err != nil {
		t.Skip("git init 실패")
	}
	if key, name := Project(repo); key != "" || name != "wt-root" {
		t.Fatalf("origin 없음: %q %q", key, name)
	}
	exec.Command("git", "-C", repo, "remote", "add", "origin", "git@example.com:Foo/Bar.git").Run()
	if key, name := Project(repo); key != "git:example.com/foo/bar" || name != "bar" {
		t.Fatalf("origin: %q %q", key, name)
	}
}

func TestIsWSL(t *testing.T) {
	if !isWSL("Linux version 5.15.0-microsoft-standard-WSL2") || !isWSL("Linux version 4.4.0-19041-Microsoft") {
		t.Fatal("WSL 미검출")
	}
	if isWSL("Linux version 5.4.0-150-generic") || isWSL("") {
		t.Fatal("오검출")
	}
}

func TestHostNameWSL(t *testing.T) {
	if got := hostName("desktop-abcdefghijk", true); got != "desktop-abcdefgh-wsl" {
		t.Fatal(got)
	}
	if got := hostName("short", true); got != "short-wsl" {
		t.Fatal(got)
	}
	if got := hostName("desktop-abcdefghijk", false); got != "desktop-abcdefghijk" {
		t.Fatal(got)
	}
}
