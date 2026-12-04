package server

import (
	"encoding/json"
	"io/fs"
	"net/http"

	"baton/internal/console"
)

// consoleHeaders 는 /console 아래 모든 응답에 보안 헤더를 단다(docs/API.md 팀 콘솔 절).
func consoleHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "no-referrer")
		hd.Set("X-Frame-Options", "DENY")
		hd.Set("Cross-Origin-Opener-Policy", "same-origin")
		hd.Set("Cache-Control", "no-store")
		h.ServeHTTP(w, r)
	})
}

// consoleAssets 는 허용 목록이다. 이 밖의 파일은 서빙하지 않는다(FileServer·디렉터리 목록 없음).
var consoleAssets = map[string]string{
	"index.html":  "text/html; charset=utf-8",
	"app.js":      "text/javascript; charset=utf-8",
	"app.css":     "text/css; charset=utf-8",
	"icon.svg":    "image/svg+xml",
	"icon-16.svg": "image/svg+xml",
}

func serveConsoleAsset(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, err := fs.ReadFile(console.FS(), name)
		if err != nil {
			writeErr(w, errf(http.StatusNotFound, "not_found", "없는 경로"))
			return
		}
		w.Header().Set("Content-Type", consoleAssets[name])
		w.Write(b)
	}
}

func consoleNotFound(w http.ResponseWriter, r *http.Request) {
	writeErr(w, errf(http.StatusNotFound, "not_found", "없는 경로"))
}

// consoleStaticRoutes 는 정적 페이지 라우트를 등록한다.
func consoleStaticRoutes(mux *http.ServeMux) {
	mux.Handle("GET /console", consoleHeaders(http.RedirectHandler("/console/", http.StatusPermanentRedirect)))
	mux.Handle("GET /console/{$}", consoleHeaders(serveConsoleAsset("index.html")))
	mux.Handle("GET /console/invite", consoleHeaders(serveConsoleAsset("index.html")))
	mux.Handle("GET /console/guide", consoleHeaders(serveConsoleAsset("index.html")))
	mux.Handle("GET /console/reset", consoleHeaders(serveConsoleAsset("index.html")))
	mux.Handle("GET /console/static/app.js", consoleHeaders(serveConsoleAsset("app.js")))
	mux.Handle("GET /console/static/app.css", consoleHeaders(serveConsoleAsset("app.css")))
	mux.Handle("GET /console/static/icon.svg", consoleHeaders(serveConsoleAsset("icon.svg")))
	mux.Handle("GET /console/static/icon-16.svg", consoleHeaders(serveConsoleAsset("icon-16.svg")))
	mux.Handle("/console/", consoleHeaders(http.HandlerFunc(consoleNotFound)))
}

// handleConsoleInfo 는 GET /console/api/info 다. 로그인 없이 보는 구조 안내 페이지가 서버 버전을 보여 줄 때 쓴다.
// 모두 공개 값이다(CA 지문·서버 주소·마켓플레이스 이름·버전·빌드 커밋).
func (s *Server) handleConsoleInfo(w http.ResponseWriter, r *http.Request) {
	v := s.cfg.Version
	if v == "" {
		v = "dev"
	}
	c := s.cfg.Commit
	if c == "" {
		c = "unknown"
	}
	b, _ := json.Marshal(map[string]string{
		"server_url":  "https://" + r.Host,
		"ca_sha256":   s.CAFingerprint(),
		"marketplace": "Kang-Jacob-GitLB/baton",
		"plugin":      "baton@baton",
		"version":     v,
		"commit":      c,
	})
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Write(b)
}
