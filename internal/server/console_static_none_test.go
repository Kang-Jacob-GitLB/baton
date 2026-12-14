//go:build !console

package server_test

import (
	"testing"
	"time"
)

// 콘솔 자산이 없는 빌드: 정적 페이지는 404 console_unavailable 이고 /v1·/dist·/console/api 는 그대로 돈다.
func TestConsoleStaticUnavailable(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	for _, p := range []string{"/console/", "/console/guide", "/console/invite", "/console/reset", "/console/releases", "/console/static/releases.json", "/console/static/app.js", "/console/static/fonts/noto-sans-kr-400.woff2"} {
		r := e.c(creq{method: "GET", path: p})
		if r.status != 404 || r.body["error"] != "console_unavailable" {
			t.Fatalf("%s = %d %s", p, r.status, r.raw)
		}
	}
	if r := e.c(creq{method: "GET", path: "/console"}); r.status != 308 || r.hdr.Get("Location") != "/console/" {
		t.Fatalf("/console = %d %q", r.status, r.hdr.Get("Location"))
	}
	if r := e.c(creq{method: "GET", path: "/console/api/info"}); r.status != 200 || r.body["console"] != false {
		t.Fatalf("/console/api/info = %d %s", r.status, r.raw)
	}
}
