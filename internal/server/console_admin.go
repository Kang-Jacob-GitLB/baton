package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"baton/internal/store"
)

// 관리 API(/console/api/admin/*)는 콘솔 세션 + CSRF 에 더해, 요청마다 DB 에서 admin 표시를 다시 읽는다
// (CLI 로 권한을 회수하면 곧바로 403 이다). 판정과 동작은 같은 트랜잭션이다.
const maxAdminBody = 4 << 10

// adminDo 는 관리자 확인 뒤 fn 을 한 트랜잭션으로 실행한다. fn 은 쓰기 전에 검증을 끝내고 aerr 를 돌려야 한다
// (aerr 만 돌려주면 커밋된다). 성공이면 status 와 응답 본문을 쓴다.
func (s *Server) adminDo(w http.ResponseWriter, r *http.Request, c *reqCtx, status int, fn func(tx *store.Tx) (any, *apiError, error)) {
	var out any
	var aerr *apiError
	err := s.db.Update(func(tx *store.Tx) error {
		ok, err := tx.PersonAdmin(c.person)
		if err != nil {
			return err
		}
		if !ok {
			aerr = errf(http.StatusForbidden, "not_admin", "관리자만 쓸 수 있다")
			return s.auditReject(tx, c.person, "admin.denied", clip(r.Method+" "+r.URL.Path, 120), c.ip, nil)
		}
		out, aerr, err = fn(tx)
		return err
	})
	switch {
	case err != nil:
		internalErr(w, s.cfg.Logger, err)
	case aerr != nil:
		writeErr(w, aerr)
	default:
		writeJSON(w, status, out)
	}
}

// readBody 는 요청 본문을 한도까지 읽는다. 해석은 관리자 확인 뒤에 하므로(비관리자는 항상 403) 여기서는 바이트만 읽는다.
func readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, bool) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeErr(w, errf(http.StatusRequestEntityTooLarge, "too_large", "요청 본문이 너무 크다"))
		} else {
			writeErr(w, errf(http.StatusBadRequest, "invalid_request", "요청 본문을 읽을 수 없다"))
		}
		return nil, false
	}
	return b, true
}

// parseBody 는 JSON 본문을 해석한다(빈 본문은 허용). strict 이면 알 수 없는 필드를 거부한다.
func parseBody(b []byte, v any, strict bool) *apiError {
	if len(bytes.TrimSpace(b)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(v); err != nil {
		return errf(http.StatusBadRequest, "invalid_request", "JSON 본문을 해석할 수 없거나 허용되지 않는 필드가 있다")
	}
	return nil
}

// targetNotAdmin 은 대상이 관리자이면 403 target_admin 을 돌려준다(관리자 계정 관리는 CLI 전용).
func targetNotAdmin(tx *store.Tx, id string) (*apiError, error) {
	adm, err := tx.PersonAdmin(id)
	if err != nil || !adm {
		return nil, err
	}
	return errf(http.StatusForbidden, "target_admin", "관리자 계정은 웹에서 관리할 수 없다(CLI 로만)"), nil
}

// targetEnabled 는 대상이 비활성화(퇴사)된 사람이면 409 person_disabled 를 돌려준다.
func targetEnabled(tx *store.Tx, id string) (*apiError, error) {
	dis, err := tx.PersonDisabled(id)
	if err != nil || !dis {
		return nil, err
	}
	return errf(http.StatusConflict, "person_disabled", "비활성화된 사람이다. 먼저 enable 하라"), nil
}

func inviteURL(r *http.Request, code string) string {
	return "https://" + r.Host + "/console/invite#" + code
}

func resetURL(r *http.Request, code string) string {
	return "https://" + r.Host + "/console/reset#" + code
}

func (s *Server) inviteBody(r *http.Request, tx *store.Tx, code string) map[string]any {
	return map[string]any{"invite_url": inviteURL(r, code), "expires_at": fmtTime(tx.Now().Add(store.InviteTTL)), "ca_sha256": s.CAFingerprint()}
}

var viaConsole = map[string]string{"via": "console"}

// inviteDetail 은 invite.create 감사 detail 이다.
func inviteDetail(kind string) map[string]string {
	return map[string]string{"via": "console", "kind": kind}
}

func (s *Server) handleAdminPersons(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.adminDo(w, r, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		rows, err := tx.AdminPersons()
		if err != nil {
			return nil, nil, err
		}
		people := make([]map[string]any, 0, len(rows))
		for _, p := range rows {
			people = append(people, map[string]any{
				"id": p.ID, "admin": p.Admin, "disabled": p.Disabled, "created_at": fmtTime(p.Created),
				"password_set": p.PasswordSet, "active_tokens": p.ActiveTokens, "live_sessions": p.LiveSessions,
				"invite": map[string]any{"state": p.InviteStatus, "expires_at": fmtTime(p.InviteExpiry), "used_at": fmtTime(p.InviteUsedAt)},
			})
		}
		return map[string]any{"people": people}, nil, nil
	})
}

func (s *Server) handleAdminAddPerson(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var req struct {
		ID string `json:"id"` // admin 등 다른 필드는 거부한다(관리자 지정은 CLI 전용)
	}
	raw, ok := readBody(w, r, maxAdminBody)
	if !ok {
		return
	}
	s.adminDo(w, r, c, http.StatusCreated, func(tx *store.Tx) (any, *apiError, error) {
		if aerr := parseBody(raw, &req, true); aerr != nil {
			return nil, aerr, nil
		}
		if !store.PersonIDRe.MatchString(req.ID) || store.ReservedPersonIDs[req.ID] {
			return nil, errf(http.StatusBadRequest, "invalid_request", "id 는 "+store.PersonIDRe.String()+" 규칙이어야 하고 cli·system·anonymous 는 쓸 수 없다"), nil
		}
		if err := tx.AddPerson(req.ID); errors.Is(err, store.ErrExists) {
			return nil, errf(http.StatusConflict, "person_exists", "이미 있는 사람이다"), nil
		} else if err != nil {
			return nil, nil, err
		}
		if err := tx.Audit(c.person, "person.add", req.ID, c.ip, viaConsole); err != nil {
			return nil, nil, err
		}
		code, err := tx.CreateInvite(req.ID, c.person)
		if err != nil {
			return nil, nil, err
		}
		if err := tx.Audit(c.person, "invite.create", req.ID, c.ip, inviteDetail(store.InviteJoin)); err != nil {
			return nil, nil, err
		}
		body := s.inviteBody(r, tx, code)
		body["id"] = req.ID
		body["active_tokens"] = 0
		return body, nil, nil
	})
}

// targetPerson 은 경로의 {id} 를 검증한다. 형식이 틀리거나 없는 사람이면 404 를 돌려준다.
func targetPerson(r *http.Request, tx *store.Tx) (string, *apiError, error) {
	id := r.PathValue("id")
	if !store.PersonIDRe.MatchString(id) {
		return "", errf(http.StatusNotFound, "not_found", "없는 사람"), nil
	}
	ok, err := tx.PersonExists(id)
	if err != nil || !ok {
		return "", errf(http.StatusNotFound, "not_found", "없는 사람"), err
	}
	return id, nil, nil
}

func (s *Server) handleAdminInvite(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.adminDo(w, r, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		id, aerr, err := targetPerson(r, tx)
		if aerr != nil || err != nil {
			return nil, aerr, err
		}
		if aerr, err := targetNotAdmin(tx, id); aerr != nil || err != nil {
			return nil, aerr, err
		}
		if aerr, err := targetEnabled(tx, id); aerr != nil || err != nil {
			return nil, aerr, err
		}
		code, err := tx.CreateInvite(id, c.person) // 이전 대기 초대는 안에서 폐기된다
		if err != nil {
			return nil, nil, err
		}
		if err := tx.Audit(c.person, "invite.create", id, c.ip, inviteDetail(store.InviteJoin)); err != nil {
			return nil, nil, err
		}
		body := s.inviteBody(r, tx, code)
		if body["active_tokens"], err = tx.ActiveTokenCount(id); err != nil {
			return nil, nil, err
		}
		hash, _, err := tx.PasswordHash(id)
		if err != nil {
			return nil, nil, err
		}
		body["password_set"] = hash != ""
		return body, nil, nil
	})
}

// handleAdminReset 은 POST /console/api/admin/persons/{id}/reset 이다: 비밀번호 재설정 링크(btr_, 24시간, 1회용)를 만든다.
// 사용하려면 본인의 플러그인 토큰이 필요하고 토큰은 그대로 남는다. 관리자 계정은 CLI 전용이라 403 target_admin.
func (s *Server) handleAdminReset(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.adminDo(w, r, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		id, aerr, err := targetPerson(r, tx)
		if aerr != nil || err != nil {
			return nil, aerr, err
		}
		if aerr, err := targetNotAdmin(tx, id); aerr != nil || err != nil {
			return nil, aerr, err
		}
		if aerr, err := targetEnabled(tx, id); aerr != nil || err != nil {
			return nil, aerr, err
		}
		code, err := tx.CreateInviteKind(id, c.person, store.InviteReset) // 이전 대기 재설정 초대는 안에서 폐기된다
		if err != nil {
			return nil, nil, err
		}
		if err := tx.Audit(c.person, "invite.create", id, c.ip, inviteDetail(store.InviteReset)); err != nil {
			return nil, nil, err
		}
		active, err := tx.ActiveTokenCount(id)
		if err != nil {
			return nil, nil, err
		}
		return map[string]any{"reset_url": resetURL(r, code), "expires_at": fmtTime(tx.Now().Add(store.InviteTTL)), "active_tokens": active}, nil, nil
	})
}

func (s *Server) handleAdminInviteRevoke(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.adminDo(w, r, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		id, aerr, err := targetPerson(r, tx)
		if aerr != nil || err != nil {
			return nil, aerr, err
		}
		if aerr, err := targetNotAdmin(tx, id); aerr != nil || err != nil {
			return nil, aerr, err
		}
		n, err := tx.RevokeInvites(id)
		if err != nil {
			return nil, nil, err
		}
		if err := tx.Audit(c.person, "invite.revoke", id, c.ip, map[string]any{"via": "console", "revoked": n}); err != nil {
			return nil, nil, err
		}
		return map[string]int{"revoked": n}, nil, nil
	})
}

func (s *Server) handleAdminTokensRevoke(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var req struct {
		Confirm string `json:"confirm"`
	}
	raw, ok := readBody(w, r, maxAdminBody)
	if !ok {
		return
	}
	s.adminDo(w, r, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		id, aerr, err := targetPerson(r, tx)
		if aerr != nil || err != nil {
			return nil, aerr, err
		}
		if id == c.person {
			return nil, errf(http.StatusBadRequest, "cannot_target_self", "자기 자신의 토큰은 회수할 수 없다(관리자 잠금 방지). 재발급을 쓰라"), nil
		}
		if aerr, err := targetNotAdmin(tx, id); aerr != nil || err != nil {
			return nil, aerr, err
		}
		if aerr := parseBody(raw, &req, false); aerr != nil {
			return nil, aerr, nil
		}
		if req.Confirm != id {
			return nil, errf(http.StatusBadRequest, "confirm_mismatch", "confirm 은 대상 사람 id 와 같아야 한다"), nil
		}
		// 계정 침해 대응이므로 토큰·콘솔 세션·대기 초대를 모두 회수하고 비밀번호도 지운다(복구는 새 가입 초대. CLI `token revoke --all` 과 같다).
		res, err := tx.RevokeAllAccess(id)
		if err != nil {
			return nil, nil, err
		}
		n, ended, sessions, invites := res.Revoked, res.EndedSessions, res.ConsoleSessions, res.InvitesRevoked
		if err := tx.Audit(c.person, "token.revoke", id, c.ip,
			map[string]any{"via": "console", "scope": "all", "revoked": n, "ended_sessions": ended, "console_sessions": sessions, "invites_revoked": invites, "password_cleared": true}); err != nil {
			return nil, nil, err
		}
		return map[string]int{"revoked": n, "invites_revoked": invites}, nil, nil
	})
}

// handleAdminDisable 은 POST /console/api/admin/persons/{id}/disable {confirm} 다(퇴사자 처리, 멱등).
func (s *Server) handleAdminDisable(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	var req struct {
		Confirm string `json:"confirm"`
	}
	raw, ok := readBody(w, r, maxAdminBody)
	if !ok {
		return
	}
	s.adminDo(w, r, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		id, aerr, err := targetPerson(r, tx)
		if aerr != nil || err != nil {
			return nil, aerr, err
		}
		if id == c.person {
			return nil, errf(http.StatusBadRequest, "cannot_target_self", "자기 자신은 비활성화할 수 없다"), nil
		}
		if aerr, err := targetNotAdmin(tx, id); aerr != nil || err != nil {
			return nil, aerr, err
		}
		if aerr := parseBody(raw, &req, false); aerr != nil {
			return nil, aerr, nil
		}
		if req.Confirm != id {
			return nil, errf(http.StatusBadRequest, "confirm_mismatch", "confirm 은 대상 사람 id 와 같아야 한다"), nil
		}
		res, err := tx.DisablePerson(id)
		if err != nil {
			return nil, nil, err
		}
		if err := tx.Audit(c.person, "person.disable", id, c.ip, map[string]any{"via": "console", "revoked": res.Revoked,
			"ended_sessions": res.EndedSessions, "console_sessions": res.ConsoleSessions, "invites_revoked": res.InvitesRevoked}); err != nil {
			return nil, nil, err
		}
		for _, slug := range res.Rooms {
			if err := tx.Audit(c.person, "room.member_remove", slug, c.ip, map[string]any{"person": id, "via": "disable"}); err != nil {
				return nil, nil, err
			}
		}
		return map[string]int{"revoked": res.Revoked, "ended_sessions": res.EndedSessions,
			"console_sessions": res.ConsoleSessions, "invites_revoked": res.InvitesRevoked}, nil, nil
	})
}

// handleAdminEnable 은 POST /console/api/admin/persons/{id}/enable 다. 토큰·비밀번호는 복구하지 않는다(다시 가입 초대).
func (s *Server) handleAdminEnable(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	s.adminDo(w, r, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		id, aerr, err := targetPerson(r, tx)
		if aerr != nil || err != nil {
			return nil, aerr, err
		}
		if aerr, err := targetNotAdmin(tx, id); aerr != nil || err != nil {
			return nil, aerr, err
		}
		if err := tx.EnablePerson(id); err != nil {
			return nil, nil, err
		}
		if err := tx.Audit(c.person, "person.enable", id, c.ip, viaConsole); err != nil {
			return nil, nil, err
		}
		return map[string]bool{"enabled": true}, nil, nil
	})
}

func (s *Server) handleAdminAudit(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	before, limit, ok := listParams(w, r)
	if !ok {
		return
	}
	s.adminDo(w, r, c, http.StatusOK, func(tx *store.Tx) (any, *apiError, error) {
		rows, err := tx.ListAuditBefore(before, limit+1)
		if err != nil {
			return nil, nil, err
		}
		next := int64(0)
		if len(rows) > limit {
			rows = rows[:limit]
			next = rows[len(rows)-1].ID
		}
		out := make([]map[string]any, 0, len(rows))
		for _, a := range rows {
			out = append(out, map[string]any{"at": fmtTime(a.At), "actor": a.Actor, "action": a.Action, "target": a.Target, "ip": a.IP, "detail": a.Detail})
		}
		return map[string]any{"entries": out, "next_before": next}, nil, nil
	})
}

const kpiDefaultDays = 1

// handleConsoleKPI 는 팀 현황 상단 숫자 띠다. 최근 days*24시간에 만들어진 non-system 메시지를 1건 단위로 센다.
func (s *Server) handleConsoleKPI(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	days, ok := daysParam(w, r, kpiDefaultDays)
	if !ok {
		return
	}
	var sent, pending, awaiting, expired, rejected int
	if !s.consoleRL.heavy.acquire(c.person) { // 무거운 조회는 사람당 동시 1건
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "무거운 조회는 한 번에 하나만 할 수 있다. 앞 요청이 끝나면 다시 시도하라"))
		return
	}
	defer s.consoleRL.heavy.release(c.person)
	if s.heavyHook != nil {
		s.heavyHook()
	}
	err := s.db.View(func(tx *store.Tx) error {
		now := tx.Now()
		rows, err := tx.MessageRecvRows(now.Add(-time.Duration(days) * 24 * time.Hour))
		if err != nil {
			return err
		}
		for i := 0; i < len(rows); {
			j := i
			var states []string
			for j < len(rows) && rows[j].ID == rows[i].ID {
				if rows[j].HasRecipient {
					rc := rows[j].Recv
					states = append(states, consoleState(rc.DeliveredAt, rc.ReadAt, rc.AckedAt, rc.DLQReason, rc.ExpiresAt, now, rc.AckRequired))
				}
				j++
			}
			if rows[i].FromSID > 0 {
				sent++
			}
			st := messageState(states)
			switch st {
			case stPending:
				pending++
			case stExpired:
				expired++
			case stRejected:
				rejected++
			}
			if rows[i].AckRequired && st != stAcked && st != stExpired && st != stRejected {
				awaiting++
			}
			i = j
		}
		return nil
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "sent_today": sent, "pending": pending, "awaiting_ack": awaiting, "expired": expired, "rejected": rejected})
}
