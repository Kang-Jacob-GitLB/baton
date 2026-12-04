package server

import (
	"crypto/subtle"
	"net/http"
	"time"

	"baton/internal/store"
)

// 관리 세션: 관리자(persons.admin=1)는 토큰이 없고, 개인 콘솔 로그인과 별개인 관리 세션(쿠키 adminCookie, 2시간)으로만
// /console/api/admin/* 를 쓴다. 개인 세션의 상태와 무관하다. 인가 헤더는 X-Admin-CSRF 다.

func clearAdminCookie(w http.ResponseWriter) { setNamedCookie(w, adminCookie, "", -1) }

func adminSessionInvalid(w http.ResponseWriter) {
	clearAdminCookie(w)
	writeErr(w, errf(http.StatusUnauthorized, "admin_session_invalid", "관리자 로그인이 필요하다"))
}

func adminBody(cs store.ConsoleSession) map[string]any {
	return map[string]any{"admin_id": cs.Person, "csrf": cs.CSRF, "expires_at": fmtTime(cs.Expires)}
}

// adminAuth 는 관리 세션 쿠키와 X-Admin-CSRF 를 확인하는 래퍼다. csrfExempt 는 읽기 전용 /admin/me(새로고침 복원)만 쓴다:
// 개인 /me 와 같은 이유로(쿠키가 SameSite=Strict 이고 CORS 가 없다) 쿠키만으로 세션 정보를 돌려준다. 매 요청 persons.admin=1 을 다시 읽는다
// (CLI 로 권한을 회수하면 곧바로 무효). 감사 actor 는 관리자 id 다.
func (s *Server) adminAuth(h handler, csrfExempt bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && !checkPost(w, r) {
			return
		}
		cookie, ok := cookieValue(r, adminCookie)
		if !ok {
			adminSessionInvalid(w)
			return
		}
		var c *reqCtx
		err := s.db.Update(func(tx *store.Tx) error {
			cs, ok, err := tx.AdminSessionByHash(store.HashToken(cookie))
			if err != nil || !ok {
				return err
			}
			if adm, err := tx.PersonAdmin(cs.Person); err != nil {
				return err
			} else if !adm {
				return tx.DeleteAdminSession(cs.IDHash)
			}
			if dis, err := tx.PersonDisabled(cs.Person); err != nil {
				return err
			} else if dis {
				return tx.DeleteAdminSession(cs.IDHash)
			}
			c = &reqCtx{person: cs.Person, ip: clientIP(r), cs: cs}
			return nil
		})
		if err != nil {
			internalErr(w, s.cfg.Logger, err)
			return
		}
		if c == nil {
			adminSessionInvalid(w)
			return
		}
		if !csrfExempt && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Admin-CSRF")), []byte(c.cs.CSRF)) != 1 {
			writeErr(w, errf(http.StatusForbidden, "csrf_invalid", "X-Admin-CSRF 가 없거나 다르다"))
			return
		}
		h(w, r, c)
	}
}

// handleAdminLogin 은 POST /console/api/admin/login {id, password} 다.
func (s *Server) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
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
	a := s.begin(w, &s.consoleRL.admin, ip, id, "admin/login")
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
	var body map[string]any
	err := s.db.Update(func(tx *store.Tx) error {
		if dis, err := tx.PersonDisabled(id); err != nil {
			return err
		} else if dis {
			good = false
		}
		if good && admin {
			cur, _, err := tx.PasswordHash(id)
			if err != nil {
				return err
			}
			if adm, err := tx.PersonAdmin(id); err != nil {
				return err
			} else if adm && cur == stored {
				cs, cookie, err := tx.NewAdminSession(id, ip)
				if err != nil {
					return err
				}
				setNamedCookie(w, adminCookie, cookie, int(store.AdminSessionTTL/time.Second))
				body = adminBody(cs)
				return tx.Audit(id, "admin.login", "", ip, nil)
			}
		}
		return s.auditReject(tx, "anonymous", "admin.login_fail", "", ip, s.idDetail(tx, id, nil))
	})
	var aerr *apiError
	if err == nil && body == nil {
		aerr = errInvalidCreds()
	}
	s.finish(w, a, err, aerr, body, false)
}

func (s *Server) handleAdminMe(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	writeJSON(w, http.StatusOK, adminBody(c.cs))
}

func (s *Server) handleAdminLogout(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	err := s.db.Update(func(tx *store.Tx) error {
		if err := tx.DeleteAdminSession(c.cs.IDHash); err != nil {
			return err
		}
		return tx.Audit(c.person, "admin.logout", "", c.ip, nil)
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	clearAdminCookie(w)
	w.WriteHeader(http.StatusNoContent)
}
