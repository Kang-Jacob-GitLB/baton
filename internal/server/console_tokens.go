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
	if aerr, err := s.issueGate(c); err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	} else if aerr != nil {
		writeErr(w, aerr)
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
		tok, id, ae, err := s.issuePCToken(tx, c, label, "console", nil)
		if err != nil || ae != nil {
			aerr = ae
			return err
		}
		resp = map[string]any{"token": tok, "id": id, "label": label, "ca_sha256": s.CAFingerprint(),
			"expires_at": fmtTime(tx.Now().Add(store.TokenTTL))}
		return nil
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

// issueGate 는 PC 용 토큰 발급 전에 거는 공통 관문이다: setup 직후 지연과 사람당 시간당 발급 한도(재발급과 합산).
// 거절하면 apiError 를 돌려준다. 통과하면 한도를 하나 썼으니, 발급하지 못한 시도는 호출자가 consoleRL.reissue.sub 로 되돌린다.
func (s *Server) issueGate(c *reqCtx) (*apiError, error) {
	left, err := s.reissueCooldown(c.person)
	if err != nil {
		return nil, err
	}
	if left > 0 {
		return errCooldown(left), nil
	}
	if !s.consoleRL.reissue.allow(c.person, s.db.Now(), reissueLimit) {
		return errf(http.StatusTooManyRequests, "rate_limited", "토큰 발급은 사람당 1시간 3회까지다(재발급과 합산)"), nil
	}
	return nil, nil
}

// issuePCToken 은 쓰기 tx 안에서 이 사람의 PC 용 토큰 하나를 발급하고 다른 PC 의 살아 있는 세션에 알린 뒤 감사를 남긴다.
// via 는 발급 경로(console·pair)이고 extra 는 감사 detail 에 더할 값이다. 상한을 넘으면 409 apiError 를 돌려준다.
func (s *Server) issuePCToken(tx *store.Tx, c *reqCtx, label, via string, extra map[string]any) (tok, id string, aerr *apiError, err error) {
	tok, err = tx.IssueTokenLabel(c.person, label)
	if errors.Is(err, store.ErrTooManyTokens) {
		return "", "", errf(http.StatusConflict, "too_many_tokens",
			fmt.Sprintf("활성 토큰이 이미 최대(%d개)다. 쓰지 않는 PC 의 토큰을 회수한 뒤 다시 발급하라", store.MaxActiveTokens)), nil
	}
	if err != nil {
		return "", "", nil, err
	}
	id = tok[:len("btk_"+c.person+"_")+6]
	// 다른 PC 의 살아 있는 세션에 알린다(비밀번호 탈취로 몰래 발급된 토큰을 본인이 알아챌 수 있게. wake 안 함).
	live, err := tx.LiveSessions(c.person, "", "")
	if err != nil {
		return "", "", nil, err
	}
	text := fmt.Sprintf("콘솔에서 새 토큰 %s…(라벨 %q)이 발급됐다. 본인이 아니면 비밀번호를 바꾸고 콘솔에서 그 토큰을 회수하라.", id, label)
	if via == "pair" { // 라벨은 요청한 PC 가 밝힌 이름일 뿐 확인된 값이 아니다
		text = fmt.Sprintf("PC 연결 승인으로 새 토큰 %s…이 발급됐다(요청 IP %v, PC 가 밝힌 이름 %q). 본인이 승인한 것이 아니면 비밀번호를 바꾸고 콘솔에서 그 토큰을 회수하라.", id, extra["ip"], label)
	}
	for _, l := range live {
		if _, err := tx.InsertSystem(store.NewULID(tx.Now()), l.Name, "토큰 발급", text, 0); err != nil {
			return "", "", nil, err
		}
	}
	detail := map[string]any{"via": via, "label": label, "prefix": id}
	for k, v := range extra {
		detail[k] = v
	}
	if err := tx.Audit(c.person, "token.issue", c.person, c.ip, detail); err != nil {
		return "", "", nil, err
	}
	return tok, id, nil, nil
}
