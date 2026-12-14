package server

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"

	"baton/internal/store"
)

// 비밀번호 기반 콘솔 인증(login·login/setup·invite/redeem·invite/reset·password/change·token/reissue).
// 해시 계산(PBKDF2, 수백 ms)은 반드시 DB 트랜잭션 밖에서 한다: 연결이 1개라 계산 중 트랜잭션을 잡고 있으면 서버 전체가 멈춘다.
// 검증 경로는 읽기 tx 로 저장 해시를 읽고 → tx 밖에서 검증하고 → 쓰기 tx 에서 저장 해시가 그대로인지 다시 확인한다.

var (
	errInvalidCreds = func() *apiError {
		return errf(http.StatusUnauthorized, "invalid_credentials", "아이디 또는 비밀번호(토큰)가 맞지 않다")
	}
	errBusy = func() *apiError {
		return errf(http.StatusTooManyRequests, "rate_limited", "서버가 바쁘다. 잠시 뒤 다시 시도하라")
	}
	errWeak = func() *apiError {
		return errf(http.StatusBadRequest, "weak_password", "비밀번호는 10~128바이트이고 아이디를 포함하면 안 된다")
	}
	errChanged = func() *apiError {
		return errf(http.StatusConflict, "password_changed", "그 사이 계정 상태가 바뀌었다. 다시 시도하라")
	}
	// errWrongID 는 코드는 유효한데 아이디만 다를 때다. 코드는 소모하지 않고 실패로 센다(프런트가 폼을 유지할 수 있게 한다).
	errWrongID = func() *apiError {
		return errf(http.StatusBadRequest, "wrong_id", "초대받은 아이디와 다르다")
	}
	errInviteInvalid = func() *apiError {
		return errf(http.StatusBadRequest, "invite_invalid", "초대 코드가 유효하지 않다")
	}
)

// inviteReasonErr 는 초대 거절 사유를 응답 오류로 바꾼다: 아이디만 틀린 것은 wrong_id, 나머지는 invite_invalid 다.
func inviteReasonErr(reason string) *apiError {
	if reason == "id_mismatch" {
		return errWrongID()
	}
	return errInviteInvalid()
}

func normID(id string) string { return strings.ToLower(strings.TrimSpace(id)) }

// attempt 는 자격 추측 시도 한 건의 속도 제한 기록이다. 시도를 먼저 세고(같은 락 안에서 판정) 성공·무관한 오류면 되돌린다.
type attempt struct {
	s               *Server
	lim             *loginLimiter
	ipK, pairK, idK string
}

// beginAttempt 는 개인 로그인 계열의 시도를 센다(관리 로그인은 beginAdminAttempt).
func (s *Server) beginAttempt(w http.ResponseWriter, ip, id, target string) *attempt {
	return s.begin(w, &s.consoleRL.user, ip, id, target)
}

// begin 은 IP(/64) 실패 카운터에 시도를 세고, IP 한도 안일 때만 아이디 카운터((아이디, IP/64) 쌍·아이디 전체)에 센다.
// IP 한도를 넘은 요청은 아이디 카운터를 올리지 않고 즉시 429 다(한 호스트가 남의 아이디를 잠그지 못하게).
// 카운터 키는 아이디 규칙에 맞는 값만 쓴다(임의 문자열이 맵에 쌓이지 않게).
func (s *Server) begin(w http.ResponseWriter, lim *loginLimiter, ip, id, target string) *attempt {
	now := s.db.Now()
	a := &attempt{s: s, lim: lim, ipK: ipKey(ip)}
	over := lim.ip.add(a.ipK, now) > loginFailLimit
	if !over && store.PersonIDRe.MatchString(id) {
		a.idK, a.pairK = id, id+"\x00"+a.ipK
		pairOver := lim.pair.add(a.pairK, now) > idFailLimit
		allOver := lim.id.add(id, now) > idAllFailLimit
		over = pairOver || allOver
	}
	if over {
		_ = s.db.Update(func(tx *store.Tx) error {
			return s.auditReject(tx, "anonymous", "console.rate_limited", target, ip, s.idDetail(tx, id, nil))
		})
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "시도가 너무 많다. 잠시 뒤 다시 시도하라"))
		return nil
	}
	return a
}

// idDetail 은 존재하는 아이디면 감사 detail 에 {"id": ..} 를 넣는다(없는 아이디는 넣지 않는다: 감사 로그에 추측 문자열이 쌓이지 않게).
func (s *Server) idDetail(tx *store.Tx, id string, detail map[string]any) map[string]any {
	if ok, err := tx.PersonExists(id); err != nil || !ok {
		return detail
	}
	if detail == nil {
		detail = map[string]any{}
	}
	detail["id"] = id
	return detail
}

// release 는 이 시도를 실패 한도에서 뺀다(성공했거나 자격 추측이 아닌 거절).
func (a *attempt) release() {
	now := a.s.db.Now()
	a.lim.ip.sub(a.ipK, now)
	if a.idK != "" {
		a.lim.pair.sub(a.pairK, now)
		a.lim.id.sub(a.idK, now)
	}
}

// runHash 는 해시 계산 구간이다. 동시 계산 세마포어를 잡지 못하면 fn 을 돌리지 않고 false 를 돌려준다.
func (s *Server) runHash(fn func()) bool {
	select {
	case s.consoleRL.hashSem <- struct{}{}:
	default:
		return false
	}
	defer func() { <-s.consoleRL.hashSem }()
	if s.hashHook != nil {
		s.hashHook()
	}
	fn()
	return true
}

// busy 는 세마포어 초과 응답이다. 자격 실패가 아니니 시도를 되돌린다.
func (a *attempt) busy(w http.ResponseWriter) {
	a.release()
	writeErr(w, errBusy())
}

// 콘솔 세션-토큰 묶음 규칙: 토큰을 증명으로 만든 세션(login/setup·invite/reset)만 그 토큰에 묶는다(그 토큰이 DLP 로
// 회수되면 함께 끊긴다). 비밀번호로 만든 세션(login·redeem·reissue)은 토큰에 묶지 않는다: 비밀번호가 독립 자격이라
// 토큰이 만료·개별 회수돼도 웹 로그인은 막히지 않는다(막다른 길 방지). 계정 침해 대응(전부 회수·비활성화)은
// 콘솔 세션과 비밀번호를 함께 지워 막는다(handleAdminTokensRevoke, DisablePerson).
const unboundToken = ""

// rejectAudit 는 거부 감사를 1분 1행으로 남긴다.
func (s *Server) rejectAudit(action, target, ip string, detail map[string]any) error {
	return s.db.Update(func(tx *store.Tx) error {
		return s.auditReject(tx, "anonymous", action, target, ip, detail)
	})
}

// rejectAuditID 는 rejectAudit 에 존재하는 아이디면 {"id": ..} 를 더한다(아이디별 탐지).
func (s *Server) rejectAuditID(action, target, ip, id string) error {
	return s.db.Update(func(tx *store.Tx) error {
		return s.auditReject(tx, "anonymous", action, target, ip, s.idDetail(tx, id, nil))
	})
}

// rejectAdminID 는 개인 로그인 계열에서 관리자 아이디로 시도하면 시도를 세지 않고 401 을 쓴다(관리자 아이디는 개인 로그인이
// 불가능하니 추측이 아니다. 세면 개인 경로로 관리자 잠금을 일으킬 수 있다). 쓴 경우 true.
func (s *Server) rejectAdminID(w http.ResponseWriter, ip, id, target string) bool {
	var admin bool
	if err := s.db.View(func(tx *store.Tx) (err error) { admin, err = tx.PersonAdmin(id); return }); err != nil {
		internalErr(w, s.cfg.Logger, err)
		return true
	}
	if !admin {
		return false
	}
	_ = s.rejectAuditID("console.login_fail", target, ip, id)
	writeErr(w, errInvalidCreds())
	return true
}

// finish 는 쓰기 tx 결과를 응답으로 옮긴다. err 는 내부 오류, aerr 는 API 오류, body 는 성공 본문이다.
// 성공이거나 자격과 무관한 거절(release=true)이면 시도 카운트를 되돌린다.
func (s *Server) finish(w http.ResponseWriter, a *attempt, err error, aerr *apiError, body map[string]any, release bool) {
	switch {
	case err != nil:
		clearSetCookie(w) // 롤백됐으니 쿠키를 내지 않는다
		a.release()
		internalErr(w, s.cfg.Logger, err)
	case aerr != nil:
		clearSetCookie(w)
		if release {
			a.release()
		}
		writeErr(w, aerr)
	default:
		a.release()
		writeJSON(w, http.StatusOK, body)
	}
}

// handleConsoleLogin 은 POST /console/api/login {id, password} 다.
func (s *Server) handleConsoleLogin(w http.ResponseWriter, r *http.Request) {
	if !checkPost(w, r) {
		return
	}
	var req struct {
		ID       string `json:"id"`
		Password string `json:"password"`
	}
	if !decodeMax(w, r, &req, maxConsoleBody) {
		return
	}
	id := normID(req.ID)
	if id == "" || req.Password == "" {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "id 와 password 가 필요하다"))
		return
	}
	ip := clientIP(r)
	if s.rejectAdminID(w, ip, id, "login") {
		return
	}
	a := s.beginAttempt(w, ip, id, "login")
	if a == nil {
		return
	}
	var stored string
	var admin bool
	if err := s.db.View(func(tx *store.Tx) (err error) {
		if stored, _, err = tx.PasswordHash(id); err != nil {
			return
		}
		admin, err = tx.PersonAdmin(id)
		return
	}); err != nil {
		a.release()
		internalErr(w, s.cfg.Logger, err)
		return
	}
	good := false
	if !s.runHash(func() { good = store.VerifyPassword(stored, req.Password) }) {
		a.busy(w)
		return
	}
	good = good && !admin // 관리자 id 는 관리 로그인 전용이다
	var body map[string]any
	err := s.db.Update(func(tx *store.Tx) error {
		if good {
			cur, _, err := tx.PasswordHash(id)
			if err != nil {
				return err
			}
			if dis, err := tx.PersonDisabled(id); err != nil {
				return err
			} else if cur == stored && !dis {
				cs, err := startConsole(w, tx, id, unboundToken, ip)
				if err != nil {
					return err
				}
				if body, err = sessionBody(tx, cs); err != nil {
					return err
				}
				return tx.Audit(id, "console.login", "", ip, map[string]string{"via": "password"})
			}
		}
		return s.auditReject(tx, "anonymous", "console.login_fail", "", ip, s.idDetail(tx, id, nil))
	})
	var aerr *apiError
	if err == nil && body == nil {
		aerr = errInvalidCreds()
	}
	s.finish(w, a, err, aerr, body, false)
}

// handleConsoleSetup 은 POST /console/api/login/setup {id, token, password} 다: 토큰만 있고 비밀번호가 없는 기존 사용자의 첫 설정.
func (s *Server) handleConsoleSetup(w http.ResponseWriter, r *http.Request) {
	if !checkPost(w, r) {
		return
	}
	var req struct {
		ID       string `json:"id"`
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if !decodeMax(w, r, &req, maxConsoleBody) {
		return
	}
	id, tokHash := normID(req.ID), store.HashToken(strings.TrimSpace(req.Token))
	if id == "" || req.Token == "" || req.Password == "" {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "id·token·password 가 필요하다"))
		return
	}
	ip := clientIP(r)
	if s.rejectAdminID(w, ip, id, "login/setup") {
		return
	}
	a := s.beginAttempt(w, ip, id, "login/setup")
	if a == nil {
		return
	}
	var tokOK, hasPW bool
	if err := s.db.View(func(tx *store.Tx) error {
		tk, ok, err := tx.LookupToken(tokHash)
		if err != nil {
			return err
		}
		admin, err := tx.PersonAdmin(id)
		if err != nil {
			return err
		}
		pw, _, err := tx.PasswordHash(id)
		tokOK, hasPW = ok && tk.Person == id && !admin, pw != ""
		return err
	}); err != nil {
		a.release()
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if !tokOK {
		_ = s.rejectAuditID("console.login_fail", "login/setup", ip, id)
		writeErr(w, errInvalidCreds())
		return
	}
	if hasPW { // 토큰이 맞는 사람에게만 알린다(토큰 없이 "id 존재 + 비번 있음"이 드러나지 않게)
		a.release()
		writeErr(w, errf(http.StatusConflict, "password_exists", "이미 비밀번호가 있다"))
		return
	}
	if store.CheckPassword(id, req.Password) != nil {
		a.release()
		writeErr(w, errWeak())
		return
	}
	var hash string
	var herr error
	if !s.runHash(func() { hash, herr = store.HashPassword(req.Password) }) {
		a.busy(w)
		return
	}
	if herr != nil {
		a.release()
		internalErr(w, s.cfg.Logger, herr)
		return
	}
	var body map[string]any
	var aerr *apiError
	release := false
	err := s.db.Update(func(tx *store.Tx) error {
		tk, ok, err := tx.LookupToken(tokHash)
		if err != nil {
			return err
		}
		if !ok || tk.Person != id {
			aerr = errInvalidCreds()
			return s.auditReject(tx, "anonymous", "console.login_fail", "login/setup", ip, s.idDetail(tx, id, nil))
		}
		if err := s.touchToken(tx, tk, tokHash, ip); err != nil {
			return err
		}
		set, err := tx.SetPasswordSetup(id, hash)
		if errors.Is(err, store.ErrPersonDisabled) { // 비활성화된 사람은 다른 실패와 같은 401 이다(500 으로 새지 않게)
			aerr = errInvalidCreds()
			return s.auditReject(tx, "anonymous", "console.login_fail", "login/setup", ip, s.idDetail(tx, id, nil))
		}
		if err != nil {
			return err
		}
		if !set {
			aerr, release = errf(http.StatusConflict, "password_exists", "이미 비밀번호가 있다"), true
			return nil
		}
		if err := tx.AssignRandomRunner(id); err != nil { // 마이그레이션 때 미가입이던 사람도 가입을 마치며 번호를 받는다
			return err
		}
		ended, err := tx.DeleteConsoleSessionsByPerson(id)
		if err != nil {
			return err
		}
		cs, err := startConsole(w, tx, id, tokHash, ip)
		if err != nil {
			return err
		}
		if body, err = sessionBody(tx, cs); err != nil {
			return err
		}
		if err := tx.Audit(id, "password.set", id, ip, map[string]any{"via": "setup", "ended_sessions": ended}); err != nil {
			return err
		}
		return tx.Audit(id, "console.login", "", ip, map[string]string{"via": "setup"})
	})
	s.finish(w, a, err, aerr, body, release)
}

// inviteCheck 는 코드가 kind 종류의 대기 초대이고 id 의 것인지 소모 없이 확인한다. 아니면 감사용 사유를 돌려준다.
func inviteCheck(tx *store.Tx, code, kind, id string) (reason string, err error) {
	person, k, reason, err := tx.InviteState(code)
	switch {
	case err != nil:
		return "", err
	case reason != "":
		return reason, nil
	case k != kind:
		return "kind_mismatch", nil
	case person != id:
		return "id_mismatch", nil
	}
	if dis, err := tx.PersonDisabled(person); err != nil {
		return "", err
	} else if dis {
		return "disabled", nil // 비활성화된 사람의 초대는 소모하지 않는다(가입·재설정·미리보기 공통)
	}
	return "", nil
}

// inviteFailDetail 은 invite.redeem_fail 감사 detail 이다. 모바일에서 붙여넣기·메신저 변형으로 코드가 깨져 "유효하지 않음"이 되는
// 경우를 가려내도록 받은 문자열의 모양만 남긴다: code_len(룬 수), code_head(앞 8자, 허용 밖 문자는 '?'),
// bad_chars(허용 문자 [A-Za-z0-9_-] 밖 문자 수, 있을 때만), has_ws(공백·줄바꿈 포함). 코드 전체는 절대 남기지 않는다.
// 1분 묶음 키는 그대로라 단서는 묶음의 첫 행에만 남는다.
func inviteFailDetail(reason, kind, raw string) map[string]any {
	head, bad, ws := make([]rune, 0, 8), 0, false
	n := 0
	for _, r := range raw {
		n++
		ok := r == '_' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		if !ok {
			bad++
			if unicode.IsSpace(r) {
				ws = true
			}
		}
		if len(head) < 8 && !unicode.IsSpace(r) {
			if !ok {
				r = '?'
			}
			head = append(head, r)
		}
	}
	d := map[string]any{"reason": reason, "kind": kind, "code_len": n, "code_head": string(head), "has_ws": ws}
	if bad > 0 {
		d["bad_chars"] = bad
	}
	return d
}

// handleConsoleInvitePeek 은 POST /console/api/invite/peek {code} 다. 코드를 소모하지 않고 초대받은 아이디와 종류를 돌려준다
// (초대 화면이 아이디 칸을 미리 채운다). 코드를 아는 사람만 아이디를 알 수 있고, 실패한 시도는 redeem 과 같은 IP 한도에 센다.
func (s *Server) handleConsoleInvitePeek(w http.ResponseWriter, r *http.Request) {
	if !checkPost(w, r) {
		return
	}
	ip := clientIP(r)
	rlKey, now := ipKey(ip), s.db.Now()
	if s.consoleRL.redeemIP.add(rlKey, now) > redeemFailLimit {
		_ = s.db.Update(func(tx *store.Tx) error {
			return s.auditReject(tx, "anonymous", "invite.rate_limited", "", ip, nil)
		})
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "초대 코드 시도가 너무 많다. 잠시 뒤 다시 시도하라"))
		return
	}
	release := func() { s.consoleRL.redeemIP.sub(rlKey, now) }
	var req struct {
		Code string `json:"code"`
	}
	if !decodeMax(w, r, &req, maxConsoleBody) {
		release()
		return
	}
	code := strings.TrimSpace(req.Code)
	if code == "" {
		release()
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "code 가 필요하다"))
		return
	}
	var person, kind, reason string
	var taken []int
	if err := s.db.View(func(tx *store.Tx) (err error) {
		if person, kind, reason, err = tx.InviteState(code); err != nil || reason != "" {
			return err
		}
		if dis, err := tx.PersonDisabled(person); err != nil {
			return err
		} else if dis {
			reason = "disabled" // 비활성화된 사람의 초대는 아이디도 알려 주지 않는다
			return nil
		}
		if kind == store.InviteJoin { // 번호만 준다. 누가 쓰는지는 비인증 경로에 내리지 않는다
			if taken, err = tx.TakenRunners(); err != nil {
				return err
			}
			// 초대받은 본인의 번호는 뺀다: 그 번호를 그대로 고를 수 있어야 한다
			own, has, err := tx.PersonRunner(person)
			if err != nil {
				return err
			}
			if has {
				kept := taken[:0]
				for _, n := range taken {
					if n != own {
						kept = append(kept, n)
					}
				}
				taken = kept
			}
		}
		return nil
	}); err != nil {
		release()
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if reason != "" {
		_ = s.rejectAudit("invite.peek_fail", "", ip, inviteFailDetail(reason, kind, req.Code))
		writeErr(w, inviteReasonErr(reason))
		return
	}
	release()
	body := map[string]any{"person": person, "kind": kind}
	if kind == store.InviteJoin {
		body["runners_taken"] = taken
	}
	writeJSON(w, http.StatusOK, body)
}

// handleConsoleRedeem 은 POST /console/api/invite/redeem {code, id, password} 다(가입 초대).
func (s *Server) handleConsoleRedeem(w http.ResponseWriter, r *http.Request) {
	if !checkPost(w, r) {
		return
	}
	ip := clientIP(r)
	rlKey, now := ipKey(ip), s.db.Now()
	// 차단은 IP(IPv6 는 /64) 단위만 한다. 전역 한도를 두면 한 곳의 추측 시도가 모든 사용자의 초대 사용을 막는다.
	if s.consoleRL.redeemIP.add(rlKey, now) > redeemFailLimit {
		_ = s.db.Update(func(tx *store.Tx) error {
			return s.auditReject(tx, "anonymous", "invite.rate_limited", "", ip, nil)
		})
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "초대 코드 시도가 너무 많다. 잠시 뒤 다시 시도하라"))
		return
	}
	release := func() { s.consoleRL.redeemIP.sub(rlKey, now) } // 성공·자격과 무관한 거절은 실패 한도에 세지 않는다
	var req struct {
		Code     string `json:"code"`
		ID       string `json:"id"`
		Password string `json:"password"`
		Runner   *int   `json:"runner"` // 선택: 없으면 남은 번호 중 무작위
	}
	if !decodeMax(w, r, &req, maxConsoleBody) {
		release()
		return
	}
	code, id := strings.TrimSpace(req.Code), normID(req.ID)
	if code == "" || id == "" || req.Password == "" {
		release()
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "code·id·password 가 필요하다"))
		return
	}
	if req.Runner != nil && (*req.Runner < 0 || *req.Runner >= store.RunnerCount) {
		release()
		writeErr(w, errRunnerRange())
		return
	}
	fail := func(reason string) {
		_ = s.rejectAudit("invite.redeem_fail", "", ip, inviteFailDetail(reason, store.InviteJoin, req.Code))
		writeErr(w, inviteReasonErr(reason))
	}
	var reason string
	if err := s.db.View(func(tx *store.Tx) (err error) {
		if reason, err = inviteCheck(tx, code, store.InviteJoin, id); err != nil || reason != "" {
			return
		}
		if admin, err := tx.PersonAdmin(id); err != nil {
			return err
		} else if admin {
			reason = "admin"
		}
		return nil
	}); err != nil {
		release()
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if reason != "" {
		fail(reason)
		return
	}
	if store.CheckPassword(id, req.Password) != nil {
		release()
		writeErr(w, errWeak())
		return
	}
	var hash string
	var herr error
	if !s.runHash(func() { hash, herr = store.HashPassword(req.Password) }) {
		release()
		writeErr(w, errBusy())
		return
	}
	if herr != nil {
		release()
		internalErr(w, s.cfg.Logger, herr)
		return
	}
	var resp map[string]any
	var txReason string
	err := s.db.Update(func(tx *store.Tx) error {
		rsn, err := inviteCheck(tx, code, store.InviteJoin, id) // 소모 전에 종류·id 를 확인한다
		if err != nil {
			return err
		}
		if rsn == "" {
			if admin, err := tx.PersonAdmin(id); err != nil {
				return err
			} else if admin {
				rsn = "admin"
			}
		}
		if rsn != "" {
			txReason = rsn
			return s.auditReject(tx, "anonymous", "invite.redeem_fail", "", ip, inviteFailDetail(rsn, store.InviteJoin, req.Code))
		}
		if req.Runner != nil { // 초대를 소모하기 전에 고른다: 선점됐으면 전체를 되돌려 초대를 남긴다
			if err := tx.SetRunner(id, *req.Runner); err != nil {
				return err
			}
		}
		person, rsn, ok, err := tx.RedeemInvite(code, store.InviteJoin, ip)
		if err != nil {
			return err
		}
		if !ok {
			txReason = rsn
			return s.auditReject(tx, "anonymous", "invite.redeem_fail", "", ip, inviteFailDetail(rsn, store.InviteJoin, req.Code))
		}
		if err := tx.AssignRandomRunner(person); err != nil {
			return err
		}
		var revoked, ended int
		if resp, revoked, ended, err = s.issueFresh(w, tx, person, ip); err != nil {
			return err
		}
		if err := tx.SetPassword(person, hash); err != nil {
			return err
		}
		detail := map[string]any{"kind": store.InviteJoin, "ended_sessions": ended}
		if by, at, found, err := tx.InviteOrigin(code); err != nil {
			return err
		} else if found {
			detail["invite_created_by"], detail["invite_created_at"] = by, fmtTime(at)
		}
		if err := tx.Audit(person, "invite.redeem", person, ip, detail); err != nil {
			return err
		}
		if err := tx.Audit(person, "token.issue", person, ip, map[string]any{"via": "invite", "revoked": revoked}); err != nil {
			return err
		}
		if err := tx.Audit(person, "password.set", person, ip, map[string]any{"via": "invite"}); err != nil {
			return err
		}
		return tx.Audit(person, "console.login", "", ip, map[string]string{"via": "invite"})
	})
	if errors.Is(err, store.ErrRunnerTaken) {
		release() // 자격 문제가 아니니 IP 실패 한도에 세지 않는다. 초대는 소모되지 않았다
		clearSetCookie(w)
		writeErr(w, errRunnerTaken())
		return
	}
	if err != nil {
		release()
		clearSetCookie(w) // 롤백됐으니 쿠키를 내지 않는다
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if resp == nil {
		writeErr(w, inviteReasonErr(txReason))
		return
	}
	release()
	writeJSON(w, http.StatusOK, resp)
}

// handleConsoleReset 은 POST /console/api/invite/reset {code, id, token, password} 다(재설정 초대).
// 코드·id·토큰이 모두 맞을 때만 코드를 소모하고, 토큰은 그대로 둔다.
func (s *Server) handleConsoleReset(w http.ResponseWriter, r *http.Request) {
	if !checkPost(w, r) {
		return
	}
	var req struct {
		Code     string `json:"code"`
		ID       string `json:"id"`
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if !decodeMax(w, r, &req, maxConsoleBody) {
		return
	}
	code, id, tokHash := strings.TrimSpace(req.Code), normID(req.ID), store.HashToken(strings.TrimSpace(req.Token))
	noToken := strings.TrimSpace(req.Token) == "" // 활성 토큰이 하나도 없는 사람만 링크만으로 재설정할 수 있다(check 에서 확인)
	if code == "" || id == "" || req.Password == "" {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "code·id·password 가 필요하다(token 은 활성 토큰이 있을 때)"))
		return
	}
	ip := clientIP(r)
	if s.rejectAdminID(w, ip, id, "invite/reset") {
		return
	}
	a := s.beginAttempt(w, ip, id, "invite/reset")
	if a == nil {
		return
	}
	// check 는 소모 없이 코드·토큰을 확인한다. 코드가 틀리면 400, 토큰이 틀리면 401(코드는 그대로).
	check := func(tx *store.Tx) (*apiError, string, error) {
		reason, err := inviteCheck(tx, code, store.InviteReset, id)
		if err != nil || reason != "" {
			return inviteReasonErr(reason), reason, err
		}
		if admin, err := tx.PersonAdmin(id); err != nil {
			return nil, "", err
		} else if admin {
			return errInviteInvalid(), "admin", nil
		}
		if dis, err := tx.PersonDisabled(id); err != nil {
			return nil, "", err
		} else if dis {
			return errInviteInvalid(), "disabled", nil
		}
		if noToken {
			// 링크만으로 재설정: 활성 토큰이 없는 사람에 한한다(토큰이 있는데 생략하면 토큰 불일치와 같은 401).
			n, err := tx.ActiveTokenCount(id)
			if err != nil {
				return nil, "", err
			}
			if n > 0 {
				return errInvalidCreds(), "token_missing", nil
			}
			return nil, "", nil
		}
		tk, ok, err := tx.LookupToken(tokHash)
		if err != nil {
			return nil, "", err
		}
		if !ok || tk.Person != id {
			return errInvalidCreds(), "token_mismatch", nil
		}
		return nil, "", nil
	}
	var aerr *apiError
	var reason string
	if err := s.db.View(func(tx *store.Tx) (err error) { aerr, reason, err = check(tx); return }); err != nil {
		a.release()
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if aerr != nil {
		_ = s.rejectAudit("invite.redeem_fail", "", ip, inviteFailDetail(reason, store.InviteReset, req.Code))
		writeErr(w, aerr)
		return
	}
	if store.CheckPassword(id, req.Password) != nil {
		a.release()
		writeErr(w, errWeak())
		return
	}
	var hash string
	var herr error
	if !s.runHash(func() { hash, herr = store.HashPassword(req.Password) }) {
		a.busy(w)
		return
	}
	if herr != nil {
		a.release()
		internalErr(w, s.cfg.Logger, herr)
		return
	}
	var body map[string]any
	err := s.db.Update(func(tx *store.Tx) error {
		var rsn string
		var err error
		if aerr, rsn, err = check(tx); err != nil || aerr != nil {
			if err == nil {
				err = s.auditReject(tx, "anonymous", "invite.redeem_fail", "", ip, inviteFailDetail(rsn, store.InviteReset, req.Code))
			}
			return err
		}
		if _, _, ok, err := tx.RedeemInvite(code, store.InviteReset, ip); err != nil || !ok {
			if err == nil {
				aerr = errInviteInvalid()
			}
			return err
		}
		// 링크만으로 재설정한 경우는 setup 과 같은 24시간 토큰 발급 지연을 건다(링크 유출로 새 토큰을 곧바로 만들지 못하게).
		via := ""
		if noToken {
			via = "setup"
		}
		if err := tx.SetPasswordVia(id, hash, via); err != nil {
			return err
		}
		ended, err := tx.DeleteConsoleSessionsByPerson(id)
		if err != nil {
			return err
		}
		bind := tokHash
		if noToken {
			bind = unboundToken
		}
		cs, err := startConsole(w, tx, id, bind, ip)
		if err != nil {
			return err
		}
		if body, err = sessionBody(tx, cs); err != nil {
			return err
		}
		detail := map[string]any{"kind": store.InviteReset, "ended_sessions": ended}
		if by, at, found, err := tx.InviteOrigin(code); err != nil {
			return err
		} else if found {
			detail["invite_created_by"], detail["invite_created_at"] = by, fmtTime(at)
		}
		if err := tx.Audit(id, "invite.redeem", id, ip, detail); err != nil {
			return err
		}
		if err := tx.Audit(id, "password.set", id, ip, map[string]any{"via": "reset", "link_only": noToken}); err != nil {
			return err
		}
		return tx.Audit(id, "console.login", "", ip, map[string]string{"via": "reset"})
	})
	s.finish(w, a, err, aerr, body, false)
}

// handleConsolePasswordChange 는 POST /console/api/password/change {current, new} 다. 다른 콘솔 세션은 지우고 현재 세션은 유지한다.
func (s *Server) handleConsolePasswordChange(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var req struct {
		Current      string `json:"current"`
		New          string `json:"new"`
		RevokeTokens *bool  `json:"revoke_tokens"` // 기본 true: 이 세션에 묶인 토큰 외 모든 토큰을 회수한다(비밀번호 탈취로 만든 토큰이 남지 않게)
	}
	if !decodeMax(w, r, &req, maxConsoleBody) {
		return
	}
	if req.Current == "" || req.New == "" {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "current 와 new 가 필요하다"))
		return
	}
	if store.CheckPassword(c.person, req.New) != nil {
		writeErr(w, errWeak())
		return
	}
	a := s.beginAttempt(w, c.ip, c.person, "password/change")
	if a == nil {
		return
	}
	stored, err := s.storedPassword(c.person)
	if err != nil {
		a.release()
		internalErr(w, s.cfg.Logger, err)
		return
	}
	good, newHash := false, ""
	var herr error
	if !s.runHash(func() {
		if good = store.VerifyPassword(stored, req.Current); good {
			newHash, herr = store.HashPassword(req.New)
		}
	}) {
		a.busy(w)
		return
	}
	if herr != nil {
		a.release()
		internalErr(w, s.cfg.Logger, herr)
		return
	}
	if !good {
		_ = s.rejectAudit("console.reauth_fail", "password/change", c.ip, nil)
		writeErr(w, errInvalidCreds())
		return
	}
	var aerr *apiError
	tokensRevoked := 0
	revokeTokens := req.RevokeTokens == nil || *req.RevokeTokens
	err = s.db.Update(func(tx *store.Tx) error {
		if _, ok, err := tx.ConsoleSessionByHash(c.cs.IDHash); err != nil || !ok {
			if err == nil {
				aerr = errChanged()
			}
			return err
		}
		set, err := tx.SetPasswordIf(c.person, stored, newHash)
		if err != nil {
			return err
		}
		if !set {
			aerr = errChanged()
			return nil
		}
		ended, err := tx.DeleteConsoleSessionsExcept(c.person, c.cs.IDHash)
		if err != nil {
			return err
		}
		if revokeTokens {
			if tokensRevoked, _, err = tx.RevokeAllExcept(c.person, c.cs.TokenHash); err != nil {
				return err
			}
		}
		return tx.Audit(c.person, "password.change", c.person, c.ip, map[string]int{"ended_sessions": ended, "tokens_revoked": tokensRevoked})
	})
	switch {
	case err != nil:
		a.release()
		internalErr(w, s.cfg.Logger, err)
	case aerr != nil:
		a.release()
		writeErr(w, aerr)
	default:
		a.release()
		writeJSON(w, http.StatusOK, map[string]int{"tokens_revoked": tokensRevoked})
	}
}

// errCooldown 은 setup 으로 비밀번호를 정한 직후의 토큰 재발급 거절이다.
func errCooldown(left time.Duration) *apiError {
	return errf(http.StatusForbidden, "reissue_cooldown", fmt.Sprintf("비밀번호를 처음 정한 뒤 %d시간 동안은 토큰을 재발급할 수 없다(남은 시간 약 %d시간)",
		int(store.SetupCooldown/time.Hour), int(left/time.Hour)+1))
}

func (s *Server) reissueCooldown(person string) (left time.Duration, err error) {
	err = s.db.View(func(tx *store.Tx) (err error) {
		left, err = tx.ReissueCooldown(person)
		return
	})
	return
}

func (s *Server) storedPassword(person string) (stored string, err error) {
	err = s.db.View(func(tx *store.Tx) (err error) {
		stored, _, err = tx.PasswordHash(person)
		return
	})
	return
}

// reauth 는 콘솔 세션 안에서 현재 비밀번호를 다시 확인한다(재발급·토큰 추가 공용). 실패하면 응답을 쓰고 ok=false,
// 맞으면 확인에 쓴 저장 해시(쓰기 tx 에서 그대로인지 다시 비교한다)를 돌려준다. 틀린 시도는 실패 한도에 센다.
func (s *Server) reauth(w http.ResponseWriter, c *reqCtx, password, target string) (stored string, ok bool) {
	a := s.beginAttempt(w, c.ip, c.person, target)
	if a == nil {
		return "", false
	}
	stored, err := s.storedPassword(c.person)
	if err != nil {
		a.release()
		internalErr(w, s.cfg.Logger, err)
		return "", false
	}
	good := false
	if !s.runHash(func() { good = store.VerifyPassword(stored, password) }) {
		a.busy(w)
		return "", false
	}
	if !good {
		_ = s.rejectAudit("console.reauth_fail", target, c.ip, nil)
		writeErr(w, errInvalidCreds())
		return "", false
	}
	a.release() // 비밀번호가 맞았으니 실패가 아니다
	return stored, true
}

// handleConsoleReissue 는 POST /console/api/token/reissue {password} 다. 현재 비밀번호로 확인한다.
func (s *Server) handleConsoleReissue(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var req struct {
		Password string `json:"password"`
	}
	if !decodeMax(w, r, &req, maxConsoleBody) {
		return
	}
	if req.Password == "" {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "password 가 필요하다"))
		return
	}
	stored, ok := s.reauth(w, c, req.Password, "token/reissue")
	if !ok {
		return
	}
	if left, err := s.reissueCooldown(c.person); err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	} else if left > 0 {
		writeErr(w, errCooldown(left))
		return
	}
	if !s.consoleRL.reissue.allow(c.person, s.db.Now(), reissueLimit) {
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "토큰 재발급은 사람당 1시간 3회까지다"))
		return
	}
	var resp map[string]any
	gone, changed := false, false
	var cooldown time.Duration
	err := s.db.Update(func(tx *store.Tx) error {
		// 인증 검사와 이 트랜잭션 사이에 이 세션이 지워졌을 수 있다(동시 재발급·로그아웃·회수). 없으면 발급하지 않는다.
		if _, ok, err := tx.ConsoleSessionByHash(c.cs.IDHash); err != nil || !ok {
			gone = !ok
			return err
		}
		if cur, _, err := tx.PasswordHash(c.person); err != nil || cur != stored {
			changed = err == nil
			return err
		}
		if left, err := tx.ReissueCooldown(c.person); err != nil || left > 0 {
			if err == nil {
				cooldown = left
			}
			return err
		}
		var revoked, ended int
		var err error
		if resp, revoked, ended, err = s.issueFresh(w, tx, c.person, c.ip); err != nil {
			return err
		}
		return tx.Audit(c.person, "token.reissue", c.person, c.ip, map[string]int{"revoked": revoked, "ended_sessions": ended})
	})
	if err != nil || gone || changed || cooldown > 0 { // 발급하지 못한 시도는 발급 한도를 소모하지 않는다
		s.consoleRL.reissue.sub(c.person, s.db.Now())
	}
	switch {
	case err != nil:
		clearSetCookie(w)
		internalErr(w, s.cfg.Logger, err)
	case gone:
		sessionInvalid(w)
	case changed:
		writeErr(w, errChanged())
	case cooldown > 0:
		writeErr(w, errCooldown(cooldown))
	default:
		writeJSON(w, http.StatusOK, resp)
	}
}
