//go:build console

package server_test

import (
	"strings"
	"testing"
	"time"
)

// 콘솔 자산이 embed 된 빌드(-tags console)에서만 도는 시험이다.
func TestConsoleStaticAndNotFound(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	for _, p := range []string{"/console/", "/console/invite", "/console/reset", "/console/guide", "/console/releases", "/console/static/releases.json", "/console/static/app.js", "/console/static/app.css", "/console/static/icon.svg", "/console/static/icon-16.svg"} {
		r := e.c(creq{method: "GET", path: p})
		if r.status != 200 || r.hdr.Get("Content-Security-Policy") == "" || r.hdr.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s = %d %v", p, r.status, r.hdr)
		}
	}
	for _, p := range []string{"/console/static/icon.svg", "/console/static/icon-16.svg"} {
		r := e.c(creq{method: "GET", path: p})
		if r.hdr.Get("Content-Type") != "image/svg+xml" || r.hdr.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s 헤더 = %v", p, r.hdr)
		}
	}
	for p, ct := range map[string]string{"/console/releases": "text/html; charset=utf-8", "/console/static/releases.json": "application/json; charset=utf-8"} {
		if r := e.c(creq{method: "GET", path: p}); r.hdr.Get("Content-Type") != ct || r.hdr.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s 헤더 = %v", p, r.hdr)
		}
	}
	if r := e.c(creq{method: "GET", path: "/console"}); r.status != 308 || r.hdr.Get("Location") != "/console/" {
		t.Fatalf("/console = %d %q", r.status, r.hdr.Get("Location"))
	}
	for _, p := range []string{"/console/static/", "/console/static/index.html", "/console/nope", "/console/static/app.js/x", "/console/api/nope"} {
		if r := e.c(creq{method: "GET", path: p}); r.status != 404 {
			t.Fatalf("%s = %d", p, r.status)
		}
	}
	if r := e.c(creq{method: "GET", path: "/console/nope"}); r.hdr.Get("X-Frame-Options") != "DENY" {
		t.Fatal("404 응답에 보안 헤더가 없다")
	}
}

// 글꼴(woff2)은 허용 목록의 5개만 서빙하고, 글꼴만 하루 캐시를 허용한다(나머지 콘솔 응답은 no-store).
func TestConsoleFontsServed(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	for _, n := range []string{"barlow-condensed-700", "barlow-condensed-800", "noto-sans-kr-400", "noto-sans-kr-500", "noto-sans-kr-700"} {
		p := "/console/static/fonts/" + n + ".woff2"
		r := e.c(creq{method: "GET", path: p})
		h := r.hdr
		if r.status != 200 || h.Get("Content-Type") != "font/woff2" || h.Get("Cache-Control") != "public, max-age=86400" ||
			h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'self'") ||
			len(r.raw) < 4 || string(r.raw[:4]) != "wOF2" {
			t.Fatalf("%s = %d %v", p, r.status, h)
		}
	}
	for _, p := range []string{"/console/static/fonts/x.woff2", "/console/static/fonts/", "/console/static/fonts/README.md", "/console/static/fonts/OFL-NotoSansKR.txt"} {
		if r := e.c(creq{method: "GET", path: p}); r.status != 404 {
			t.Fatalf("%s = %d", p, r.status)
		}
	}
	if r := e.c(creq{method: "GET", path: "/console/static/app.css"}); r.hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("글꼴이 아닌 정적 자산은 no-store 여야 한다: %v", r.hdr)
	}
}

// 콘솔이 들어 있는 빌드의 info 는 console=true 를 낸다.
func TestConsoleInfoHasConsole(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	if r := e.c(creq{method: "GET", path: "/console/api/info"}); r.status != 200 || r.body["console"] != true {
		t.Fatalf("/console/api/info = %d %s", r.status, r.raw)
	}
}
