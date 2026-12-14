package server

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/netip"
	"time"

	"baton/internal/store"
)

const (
	// consoleCookie 는 __Host- 접두 쿠키다: Secure·Path=/·Domain 없음이 브라우저에서 강제돼, 같은 호스트의
	// 다른 포트·경로에서 더 긴 Path 의 같은 이름 쿠키를 심어 세션을 고정하는 공격을 막는다.
	consoleCookie = "__Host-baton_console"
	// adminCookie 는 개인 로그인과 별개인 관리 세션 쿠키다(같은 __Host- 규칙, 2시간).
	adminCookie = "__Host-baton_admin"

	maxConsoleBody = 4 << 10 // login·redeem·reissue 본문 상한

	loginFailLimit    = 30  // IP 별 로그인·설정·재설정 실패 한도(15분 창)
	idFailLimit       = 10  // (아이디, IP/64) 쌍 별 같은 실패 한도(15분 창): 한 호스트가 남의 아이디를 잠그기 어렵게 한다
	idAllFailLimit    = 100 // 아이디 전체(모든 IP 합) 실패 한도(15분 창)
	loginFailWindow   = 15 * time.Minute
	redeemFailLimit   = 10 // IP 별 초대 사용 실패 한도(10분 창)
	reissueLimit      = 3  // 사람별 재발급 한도(1시간 창)
	consoleFailWindow = 10 * time.Minute

	defaultHashConcurrency = 2 // 동시에 PBKDF2 를 계산하는 요청 수(CPU·메모리 소진 방지)
)

// loginLimiter 는 자격 추측 실패 카운터 묶음이다: IP(/64)별, (아이디, IP/64) 쌍별, 아이디 전체.
type loginLimiter struct {
	ip, pair, id *rateCounter
}

func newLoginLimiter() loginLimiter {
	return loginLimiter{ip: newRateCounter(loginFailWindow), pair: newRateCounter(loginFailWindow), id: newRateCounter(loginFailWindow)}
}

// consoleLimits 는 콘솔 속도 제한 카운터(메모리, 재시작하면 리셋)다.
type consoleLimits struct {
	user     loginLimiter // 개인 로그인 계열(login·setup·reset·change·reissue)
	admin    loginLimiter // 관리 로그인(admin/login) 전용: 개인 로그인 실패가 관리 로그인을 막지 않는다
	redeemIP *rateCounter
	reissue  *rateCounter
	heavy    heavyGate
	hashSem  chan struct{} // 동시 해시 계산 세마포어
}

func newConsoleLimits(hashConcurrency int) consoleLimits {
	if hashConcurrency <= 0 {
		hashConcurrency = defaultHashConcurrency
	}
	return consoleLimits{
		user: newLoginLimiter(), admin: newLoginLimiter(),
		redeemIP: newRateCounter(consoleFailWindow), reissue: newRateCounter(time.Hour),
		hashSem: make(chan struct{}, hashConcurrency),
	}
}

// consoleRoutes 는 /console 아래 모든 라우트를 등록한다.
func (s *Server) consoleRoutes(mux *http.ServeMux) {
	consoleStaticRoutes(mux)
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, consoleHeaders(h)) }
	api("GET /console/api/info", s.handleConsoleInfo)
	api("POST /console/api/login", s.handleConsoleLogin)
	api("POST /console/api/login/setup", s.handleConsoleSetup)
	api("POST /console/api/invite/redeem", s.handleConsoleRedeem)
	api("POST /console/api/invite/peek", s.handleConsoleInvitePeek)
	api("POST /console/api/invite/reset", s.handleConsoleReset)
	api("GET /console/api/me", s.consoleAuth(s.handleConsoleMe, true))
	api("POST /console/api/me/runner", s.consoleAuth(s.handleConsoleRunnerSet, false))
	api("POST /console/api/logout", s.consoleAuth(s.handleConsoleLogout, false))
	api("GET /console/api/tokens", s.consoleAuth(s.handleConsoleTokens, false))
	api("POST /console/api/tokens", s.consoleAuth(s.handleConsoleTokenAdd, false))
	api("POST /console/api/tokens/revoke", s.consoleAuth(s.handleConsoleTokenRevoke, false))
	api("POST /console/api/pair/lookup", s.consoleAuth(s.handleConsolePairLookup, false))
	api("POST /console/api/pair/approve", s.consoleAuth(s.handleConsolePairApprove, false))
	api("POST /console/api/pair/deny", s.consoleAuth(s.handleConsolePairDeny, false))
	api("POST /console/api/token/reissue", s.consoleAuth(s.handleConsoleReissue, false))
	api("POST /console/api/password/change", s.consoleAuth(s.handleConsolePasswordChange, false))
	api("GET /console/api/team", s.consoleAuth(s.handleConsoleTeam, false))
	api("GET /console/api/team/runners", s.consoleAuth(s.handleConsoleTeamRunners, false))
	api("GET /console/api/team/summary", s.consoleAuth(s.handleConsoleSummary, false))
	api("GET /console/api/team/kpi", s.consoleAuth(s.handleConsoleKPI, false))
	api("GET /console/api/team/sessions", s.consoleAuth(s.handleConsoleSessions, false))
	api("GET /console/api/changes", s.consoleAuth(s.handleConsoleChanges, false))
	api("GET /console/api/mine", s.consoleAuth(s.handleConsoleMine, false))
	api("GET /console/api/mine/threads", s.consoleAuth(s.handleConsoleMineThreads, false))
	api("GET /console/api/team/threads", s.consoleAuth(s.handleConsoleTeamThreads, false))
	api("POST /console/api/threads/{tid}/read", s.consoleAuth(s.handleConsoleThreadRead, false))
	api("GET /console/api/envelopes/{id}", s.consoleAuth(s.handleConsoleEnvelope, false))
	api("GET /console/api/messages/{id}", s.consoleAuth(s.handleConsoleMessage, false))
	api("GET /console/api/attachments/{id}", s.consoleAuth(s.handleConsoleAttachment, true)) // <a download> 용: CSRF 헤더 대신 Sec-Fetch-Site 검사
	api("GET /console/api/threads/{tid}", s.consoleAuth(s.handleConsoleThread, false))
	api("POST /console/api/messages/{id}/reply", s.consoleAuth(s.handleConsoleReply, false))
	api("POST /console/api/messages/{id}/ack", s.consoleAuth(s.handleConsoleAck, false))
	api("GET /console/api/rooms", s.consoleAuth(s.handleConsoleRooms, false))
	api("POST /console/api/rooms", s.consoleAuth(s.handleConsoleRoomCreate, false))
	api("GET /console/api/rooms/{slug}", s.consoleAuth(s.handleConsoleRoom, false))
	api("GET /console/api/rooms/{slug}/messages", s.consoleAuth(s.handleConsoleRoomMessages, false))
	api("POST /console/api/rooms/{slug}/messages", s.consoleAuth(s.handleConsoleRoomPost, false))
	api("POST /console/api/rooms/{slug}/read", s.consoleAuth(s.handleConsoleRoomRead, false))
	api("POST /console/api/rooms/{slug}/join", s.consoleAuth(s.handleConsoleRoomJoin, false))
	api("POST /console/api/rooms/{slug}/leave", s.consoleAuth(s.handleConsoleRoomLeave, false))
	api("POST /console/api/rooms/{slug}/members", s.consoleAuth(s.handleConsoleRoomMemberAdd, false))
	api("POST /console/api/rooms/{slug}/members/{p}/remove", s.consoleAuth(s.handleConsoleRoomMemberRemove, false))
	api("POST /console/api/rooms/{slug}/archive", s.consoleAuth(s.handleConsoleRoomArchive, false))
	api("POST /console/api/admin/login", s.handleAdminLogin)
	api("GET /console/api/admin/me", s.adminAuth(s.handleAdminMe, true))
	api("POST /console/api/admin/logout", s.adminAuth(s.handleAdminLogout, false))
	api("GET /console/api/admin/persons", s.adminAuth(s.handleAdminPersons, false))
	api("POST /console/api/admin/persons", s.adminAuth(s.handleAdminAddPerson, false))
	api("POST /console/api/admin/persons/{id}/invite", s.adminAuth(s.handleAdminInvite, false))
	api("POST /console/api/admin/persons/{id}/reset", s.adminAuth(s.handleAdminReset, false))
	api("POST /console/api/admin/persons/{id}/invite/revoke", s.adminAuth(s.handleAdminInviteRevoke, false))
	api("POST /console/api/admin/persons/{id}/tokens/revoke", s.adminAuth(s.handleAdminTokensRevoke, false))
	api("POST /console/api/admin/persons/{id}/disable", s.adminAuth(s.handleAdminDisable, false))
	api("POST /console/api/admin/persons/{id}/enable", s.adminAuth(s.handleAdminEnable, false))
	api("GET /console/api/admin/audit", s.adminAuth(s.handleAdminAudit, false))
	api("GET /console/api/admin/rooms", s.adminAuth(s.handleAdminRooms, false))
	api("POST /console/api/admin/rooms/{slug}/archive", s.adminAuth(s.handleAdminRoomArchive, false))
	api("POST /console/api/admin/rooms/{slug}/owner", s.adminAuth(s.handleAdminRoomOwner, false))
	api("POST /console/api/admin/rooms/{slug}/members/{p}/remove", s.adminAuth(s.handleAdminRoomMemberRemove, false))
}

func setNamedCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
}

func setConsoleCookie(w http.ResponseWriter, value string, maxAge int) {
	setNamedCookie(w, consoleCookie, value, maxAge)
}

func clearConsoleCookie(w http.ResponseWriter) { setNamedCookie(w, consoleCookie, "", -1) }

// checkPost 는 모든 콘솔 POST 에 거는 교차 출처·Content-Type 검사다. 통과하지 못하면 응답을 쓰고 false.
func checkPost(w http.ResponseWriter, r *http.Request) bool {
	if o := r.Header.Get("Origin"); o != "" && o != "https://"+r.Host {
		writeErr(w, errf(http.StatusForbidden, "cross_origin", "교차 출처 요청이다"))
		return false
	}
	if f := r.Header.Get("Sec-Fetch-Site"); f != "" && f != "same-origin" {
		writeErr(w, errf(http.StatusForbidden, "cross_origin", "교차 출처 요청이다"))
		return false
	}
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		writeErr(w, errf(http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type 은 application/json 이어야 한다"))
		return false
	}
	return true
}

func sessionInvalid(w http.ResponseWriter) {
	clearConsoleCookie(w)
	writeErr(w, errf(http.StatusUnauthorized, "console_session_invalid", "콘솔 로그인이 필요하다"))
}

// consoleAuth 는 쿠키 세션을 확인하는 래퍼다. 매 요청마다 세션이 묶인 토큰을 다시 검증하고
// (admin 회수·DLP 회수·만료·재발급이 모두 여기서 걸린다), csrfExempt 가 아니면 X-CSRF-Token 도 요구한다.
func (s *Server) consoleAuth(h handler, csrfExempt bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && !checkPost(w, r) {
			return
		}
		cookie, ok := consoleCookieValue(r)
		if !ok {
			sessionInvalid(w)
			return
		}
		var c *reqCtx
		err := s.db.Update(func(tx *store.Tx) error {
			cs, ok, err := tx.ConsoleSessionByHash(store.HashToken(cookie))
			if err != nil || !ok {
				return err
			}
			if dis, err := tx.PersonDisabled(cs.Person); err != nil {
				return err
			} else if dis {
				return tx.DeleteConsoleSession(cs.IDHash)
			}
			if cs.TokenHash != unboundToken { // 토큰에 묶인 세션만 토큰을 다시 검증한다
				if _, valid, err := tx.LookupToken(cs.TokenHash); err != nil {
					return err
				} else if !valid {
					return tx.DeleteConsoleSession(cs.IDHash)
				}
			}
			c = &reqCtx{person: cs.Person, tokenHash: cs.TokenHash, ip: clientIP(r), console: true, cs: cs}
			return nil
		})
		if err != nil {
			internalErr(w, s.cfg.Logger, err)
			return
		}
		if c == nil {
			sessionInvalid(w)
			return
		}
		if !csrfExempt && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(c.cs.CSRF)) != 1 {
			writeErr(w, errf(http.StatusForbidden, "csrf_invalid", "X-CSRF-Token 이 없거나 다르다"))
			return
		}
		h(w, r, c)
	}
}

// consoleCookieValue 는 요청의 콘솔 쿠키 값을 돌려준다. 같은 이름의 쿠키가 둘 이상이거나 값이 비면 ok=false 다
// (다른 경로·포트에서 심은 쿠키가 섞인 요청은 어느 쪽이 진짜인지 알 수 없으니 세션을 무효로 본다).
func consoleCookieValue(r *http.Request) (string, bool) { return cookieValue(r, consoleCookie) }

func cookieValue(r *http.Request, name string) (string, bool) {
	val, n := "", 0
	for _, ck := range r.Cookies() {
		if ck.Name == name {
			val = ck.Value
			n++
		}
	}
	return val, n == 1 && val != ""
}

// ipKey 는 속도 제한 키를 만든다. IPv6 는 /64 로 묶는다(한 가입자가 /64 안에서 주소를 바꿔 한도를 피하지 못하게).
func ipKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	a = a.Unmap().WithZone("")
	if a.Is6() {
		if p, err := a.Prefix(64); err == nil {
			return p.String()
		}
	}
	return a.String()
}

// startConsole 은 새 콘솔 세션을 만들어 응답 쿠키를 낸다.
func startConsole(w http.ResponseWriter, tx *store.Tx, person, tokenHash, ip string) (store.ConsoleSession, error) {
	cs, cookie, err := tx.NewConsoleSession(person, tokenHash, ip)
	if err != nil {
		return cs, err
	}
	setConsoleCookie(w, cookie, int(store.ConsoleSessionTTL/time.Second))
	return cs, nil
}

// sessionBody 는 로그인·/me 응답 본문이다. runner 는 러너 캐릭터 번호이고 아직 없으면 null 이다.
func sessionBody(tx *store.Tx, cs store.ConsoleSession) (map[string]any, error) {
	body := map[string]any{"person": cs.Person, "csrf": cs.CSRF, "expires_at": fmtTime(cs.Expires), "runner": nil}
	n, ok, err := tx.PersonRunner(cs.Person)
	if err != nil {
		return nil, err
	}
	if ok {
		body["runner"] = n
	}
	return body, nil
}

// issueFresh 는 사람의 옛 토큰·콘솔 세션을 모두 무효화하고 새 토큰 1개와 새 콘솔 세션을 만든다(redeem·reissue 공용).
func (s *Server) issueFresh(w http.ResponseWriter, tx *store.Tx, person, ip string) (resp map[string]any, revoked, ended int, err error) {
	if revoked, ended, err = tx.RevokeAllTokens(person); err != nil {
		return
	}
	if _, err = tx.DeleteConsoleSessionsByPerson(person); err != nil {
		return
	}
	tok, err := tx.IssueToken(person)
	if err != nil {
		return
	}
	cs, err := startConsole(w, tx, person, unboundToken, ip)
	if err != nil {
		return
	}
	if resp, err = sessionBody(tx, cs); err != nil {
		return
	}
	resp["token"] = tok
	resp["ca_sha256"] = s.CAFingerprint()
	return
}

// clearSetCookie 는 이미 달아 둔 Set-Cookie 를 버린다(트랜잭션이 롤백된 경우).
func clearSetCookie(w http.ResponseWriter) { w.Header().Del("Set-Cookie") }

func (s *Server) handleConsoleMe(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var body map[string]any
	err := s.db.View(func(tx *store.Tx) (err error) {
		body, err = sessionBody(tx, c.cs)
		return err
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// handleConsoleTeamRunners 는 GET /console/api/team/runners 다. 러너 번호가 있는 모든 사람의 번호를 준다(세션 없는 사람 포함).
func (s *Server) handleConsoleTeamRunners(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var m map[string]int
	err := s.db.View(func(tx *store.Tx) (err error) {
		m, err = tx.Runners()
		return err
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": store.RunnerCount, "runners": m})
}

// handleConsoleRunnerSet 은 POST /console/api/me/runner {runner} 다. 남이 쓰는 번호면 409 runner_taken.
func (s *Server) handleConsoleRunnerSet(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var req struct {
		Runner *int `json:"runner"`
	}
	if !decodeMax(w, r, &req, maxConsoleBody) {
		return
	}
	if req.Runner == nil || *req.Runner < 0 || *req.Runner >= store.RunnerCount {
		writeErr(w, errRunnerRange())
		return
	}
	err := s.db.Update(func(tx *store.Tx) error {
		from, had, err := tx.PersonRunner(c.person)
		if err != nil {
			return err
		}
		if err := tx.SetRunner(c.person, *req.Runner); err != nil {
			return err
		}
		detail := map[string]any{"to": *req.Runner, "from": nil}
		if had {
			detail["from"] = from
		}
		return tx.Audit(c.person, "runner.change", c.person, c.ip, detail)
	})
	if errors.Is(err, store.ErrRunnerTaken) {
		writeErr(w, errRunnerTaken())
		return
	}
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runner": *req.Runner})
}

func errRunnerTaken() *apiError {
	return errf(http.StatusConflict, "runner_taken", "이미 다른 사람이 쓰는 러너 캐릭터다")
}

func errRunnerRange() *apiError {
	return errf(http.StatusBadRequest, "invalid_request", fmt.Sprintf("runner 는 0~%d 정수여야 한다", store.RunnerCount-1))
}

func (s *Server) handleConsoleLogout(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	err := s.db.Update(func(tx *store.Tx) error {
		if err := tx.DeleteConsoleSession(c.cs.IDHash); err != nil {
			return err
		}
		return tx.Audit(c.person, "console.logout", "", c.ip, nil)
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	clearConsoleCookie(w)
	w.WriteHeader(http.StatusNoContent)
}
