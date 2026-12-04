package server

import (
	"errors"
	"fmt"
	"net/http"

	"baton/internal/store"
)

// PC별 토큰 관리 API(GET·POST /console/api/tokens, POST /console/api/tokens/revoke). 토큰 평문은 발급 응답에서만 나간다.

// handleConsoleTokens 는 GET /console/api/tokens 다: 이 사람의 활성 토큰 목록(평문·해시 없음).
func (s *Server) handleConsoleTokens(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var list []store.TokenInfo
	err := s.db.View(func(tx *store.Tx) (err error) {
		list, err = tx.ListTokens(c.person)
		return
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, k := range list {
		out = append(out, map[string]any{
			"id": k.ID, "label": k.Label, "issued_at": fmtTime(k.Issued), "last_used_at": fmtTime(k.LastUsed), "last_ip": k.LastIP,
			"expires_at": fmtTime(k.Expires), "current": k.Hash == c.cs.TokenHash && c.cs.TokenHash != unboundToken,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": out, "max": store.MaxActiveTokens})
}

// handleConsoleTokenAdd 는 POST /console/api/tokens {password,label} 다: 기존 토큰을 두고 이 PC 용 토큰을 하나 더 발급한다.
func (s *Server) handleConsoleTokenAdd(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var req struct {
		Password string `json:"password"`
		Label    string `json:"label"`
	}
	if !decodeMax(w, r, &req, maxConsoleBody) {
		return
	}
	if req.Password == "" {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "password 가 필요하다"))
		return
	}
	label, err := store.CleanLabel(req.Label)
	if err != nil {
		writeErr(w, errf(http.StatusBadRequest, "invalid_label", err.Error()))
		return
	}
	stored, ok := s.reauth(w, c, req.Password, "tokens/add")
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
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "토큰 발급은 사람당 1시간 3회까지다(재발급과 합산)"))
		return
	}
	var resp map[string]any
	var aerr *apiError
	err = s.db.Update(func(tx *store.Tx) error {
		if _, ok, err := tx.ConsoleSessionByHash(c.cs.IDHash); err != nil || !ok {
			if err == nil {
				aerr = errf(http.StatusUnauthorized, "console_session_invalid", "콘솔 로그인이 필요하다")
			}
			return err
		}
		if cur, _, err := tx.PasswordHash(c.person); err != nil || cur != stored {
			if err == nil {
				aerr = errChanged()
			}
			return err
		}
		tok, err := tx.IssueTokenLabel(c.person, label)
		if errors.Is(err, store.ErrTooManyTokens) {
			aerr = errf(http.StatusConflict, "too_many_tokens",
				fmt.Sprintf("활성 토큰이 이미 최대(%d개)다. 쓰지 않는 PC 의 토큰을 회수한 뒤 다시 발급하라", store.MaxActiveTokens))
			return nil
		}
		if err != nil {
			return err
		}
		id := tok[:len("btk_"+c.person+"_")+6]
		resp = map[string]any{"token": tok, "id": id, "label": label, "ca_sha256": s.CAFingerprint(),
			"expires_at": fmtTime(tx.Now().Add(store.TokenTTL))}
		// 다른 PC 의 살아 있는 세션에 알린다(비밀번호 탈취로 몰래 발급된 토큰을 본인이 알아챌 수 있게. wake 안 함).
		live, err := tx.LiveSessions(c.person, "", "")
		if err != nil {
			return err
		}
		for _, l := range live {
			if _, err := tx.InsertSystem(store.NewULID(tx.Now()), l.Name, "토큰 발급",
				fmt.Sprintf("콘솔에서 새 토큰 %s…(라벨 %q)이 발급됐다. 본인이 아니면 비밀번호를 바꾸고 콘솔에서 그 토큰을 회수하라.", id, label), 0); err != nil {
				return err
			}
		}
		return tx.Audit(c.person, "token.issue", c.person, c.ip, map[string]any{"via": "console", "label": label, "prefix": id})
	})
	if err != nil || aerr != nil { // 발급하지 못한 시도(상한 409·password_changed·session_gone)는 발급 한도를 소모하지 않는다
		s.consoleRL.reissue.sub(c.person, s.db.Now())
	}
	switch {
	case err != nil:
		internalErr(w, s.cfg.Logger, err)
	case aerr != nil:
		if aerr.Code == "console_session_invalid" {
			sessionInvalid(w)
			return
		}
		writeErr(w, aerr)
	default:
		writeJSON(w, http.StatusCreated, resp)
	}
}

// handleConsoleTokenRevoke 는 POST /console/api/tokens/revoke {id} 다: 자기 토큰 1개를 회수한다.
func (s *Server) handleConsoleTokenRevoke(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var req struct {
		ID string `json:"id"`
	}
	if !decodeMax(w, r, &req, maxConsoleBody) {
		return
	}
	if req.ID == "" {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "id 가 필요하다"))
		return
	}
	var tk store.Token
	var found bool
	err := s.db.Update(func(tx *store.Tx) (err error) {
		if tk, found, err = tx.RevokeOwnToken(c.person, req.ID); err != nil || !found {
			return
		}
		return tx.Audit(c.person, "token.revoke", c.person, c.ip,
			map[string]any{"via": "console", "scope": "one", "prefix": tk.Prefix, "ended_sessions": tk.EndedSessions})
	})
	switch {
	case err != nil:
		internalErr(w, s.cfg.Logger, err)
	case !found:
		writeErr(w, errf(http.StatusNotFound, "token_not_found", "그런 활성 토큰이 없다"))
	default:
		writeJSON(w, http.StatusOK, map[string]int{"revoked": 1, "ended_sessions": tk.EndedSessions})
	}
}
