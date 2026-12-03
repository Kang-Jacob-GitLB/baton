// Package naming 은 git origin 정규화, 프로젝트 이름, 호스트 이름 규칙을 구현한다(PLAN 5.5).
package naming

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// NormalizeOrigin 은 origin URL 을 `git:host/owner/repo`(소문자)로 바꾼다. 해석 불가면 "".
func NormalizeOrigin(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var host, p string
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return ""
		}
		host, p = u.Hostname(), u.Path
	} else if i := strings.Index(raw, ":"); i > 0 {
		// scp 형: [user@]host:owner/repo.git
		h := raw[:i]
		if at := strings.LastIndex(h, "@"); at >= 0 {
			h = h[at+1:]
		}
		host, p = h, raw[i+1:]
	} else {
		return ""
	}
	p = strings.Trim(p, "/")
	p = strings.TrimSuffix(p, ".git")
	p = strings.Trim(p, "/")
	if host == "" || p == "" {
		return ""
	}
	return strings.ToLower("git:" + host + "/" + p)
}

// ProjectNameFromKey 는 정규화된 project_key 의 마지막 세그먼트를 돌려준다.
func ProjectNameFromKey(key string) string {
	if key == "" {
		return ""
	}
	return sanitize(path.Base(key))
}

// sanitize 는 `.` 을 `-` 로 바꿔 이름 파싱이 모호해지지 않게 한다.
func sanitize(s string) string {
	return strings.ReplaceAll(s, ".", "-")
}

// ShortHost 는 짧은 hostname(첫 `.` 앞)을 돌려준다. 정규화는 서버가 한다.
func ShortHost() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "host"
	}
	if i := strings.Index(h, "."); i > 0 {
		h = h[:i]
	}
	return hostName(h, isWSL(procVersion()))
}

// hostName 은 WSL 이면 기본 호스트명을 16자로 자른 뒤 `-wsl` 을 붙인다(서버 20자 제한 안에서 접미사를 지키기 위해).
func hostName(h string, wsl bool) string {
	if !wsl {
		return h
	}
	if len(h) > 16 {
		h = h[:16]
	}
	return h + "-wsl"
}

func procVersion() string {
	b, err := os.ReadFile("/proc/version")
	if err != nil {
		return ""
	}
	return string(b)
}

// isWSL 은 /proc/version 내용에 microsoft 가 있으면 WSL 로 본다.
func isWSL(procVersion string) bool {
	return strings.Contains(strings.ToLower(procVersion), "microsoft")
}

func git(cwd string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", cwd}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// Project 는 cwd 에서 project_key 와 project_name 을 구한다.
// origin 마지막 세그먼트 → worktree 루트 basename → cwd basename 순이다. git 이 없으면 건너뛴다.
func Project(cwd string) (key, name string) {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if origin := git(cwd, "config", "--get", "remote.origin.url"); origin != "" {
		key = NormalizeOrigin(origin)
		if n := ProjectNameFromKey(key); n != "" {
			return key, n
		}
	}
	if top := git(cwd, "rev-parse", "--show-toplevel"); top != "" {
		if b := filepath.Base(filepath.FromSlash(top)); b != "" && b != "." && b != string(filepath.Separator) {
			return key, sanitize(b)
		}
	}
	b := filepath.Base(cwd)
	if b == "" || b == "." || b == string(filepath.Separator) {
		b = "project"
	}
	return key, sanitize(b)
}
