package server

import (
	"fmt"
	"net/http"

	"baton/internal/store"
)

// dlpHit 는 본문·첨부에서 baton 토큰·초대 코드 패턴이 나왔을 때의 공용 처리다(발송과 첨부 업로드가 함께 쓴다).
// 실재하는 활성 토큰·대기 초대는 회수·폐기하고 감사와 토큰 주인 세션 알림을 남긴다. 거부 사유는 한도 초과(429)와 일반(422) 둘 중 하나이며
// 항상 aerr 를 돌려준다(DB 오류만 err). wake 는 system 알림이 저장돼 /wait 대기자를 깨워야 하는지다.
// action 은 감사 접두(send·attachment), what 은 거부 문구의 대상("본문"·"첨부 파일")이다.
func (s *Server) dlpHit(tx *store.Tx, c *reqCtx, sess store.Session, toks []string, overGate bool, action, what string) (wake bool, aerr *apiError, err error) {
	now := tx.Now()
	where := what
	if action == "send" {
		where = "메시지 " + what
	}
	type revokedTok struct {
		Prefix string `json:"prefix"`
		Person string `json:"person"`
		Ended  int    `json:"ended_sessions"`
	}
	var revoked []revokedTok
	var invites []string // 폐기한 대기 초대의 사람 id
	persons := map[string]bool{}
	for _, t := range toks[:min(len(toks), maxDLPLookups)] {
		if isInviteCode(t) {
			if person, did, err := tx.RevokeInviteByHash(store.HashToken(t)); err != nil {
				return false, nil, err
			} else if did {
				invites = append(invites, person)
				if err := tx.Audit(c.person, "invite.dlp_revoked", person, c.ip, map[string]string{"session": sess.Name}); err != nil {
					return false, nil, err
				}
			}
			continue
		}
		if tk, did, err := tx.RevokeHash(store.HashToken(t)); err != nil {
			return false, nil, err
		} else if did {
			revoked = append(revoked, revokedTok{t[:min(12, len(t))], tk.Person, tk.EndedSessions})
			persons[tk.Person] = true
		}
	}
	detail := map[string]any{"matches": len(toks), "revoked": revoked}
	if len(invites) > 0 {
		detail["invites_revoked"] = invites
	}
	if len(revoked)+len(invites) > 0 { // 회수·폐기가 일어난 거부만 즉시 기록한다
		if err := tx.Audit(c.person, action+".dlp_blocked", sess.Name, c.ip, detail); err != nil {
			return false, nil, err
		}
	} else if err := s.auditReject(tx, c.person, action+".dlp_blocked", sess.Name, c.ip, detail); err != nil {
		return false, nil, err
	}
	for _, rv := range revoked { // 토큰 주인의 살아 있는 세션에 알린다(wake 안 함)
		if !persons[rv.Person] {
			continue
		}
		persons[rv.Person] = false
		live, err := tx.LiveSessions(rv.Person, "", "")
		if err != nil {
			return false, nil, err
		}
		for _, l := range live {
			if _, err := tx.InsertSystem(store.NewULID(now), l.Name, "토큰 회수",
				fmt.Sprintf("토큰 %s… 이 %s에서 발견돼 회수됐다. 새 토큰을 발급받아라.", rv.Prefix, where), 0); err != nil {
				return false, nil, err
			}
		}
	}
	if overGate { // 회수 조회 뒤에 거부 사유를 정한다: 한도 초과면 429, 아니면 422
		if err := s.auditReject(tx, c.person, action+".rate_limited", sess.Name, c.ip, map[string]any{"via": "dlp"}); err != nil {
			return false, nil, err
		}
		return len(revoked) > 0, errf(http.StatusTooManyRequests, "rate_limited", "발송 시도가 한도를 넘었다(DLP 거부 포함)"), nil
	}
	msg := what + "에 baton 토큰·초대 코드 패턴이 있어 거부했다"
	if len(revoked) > 0 {
		msg += fmt.Sprintf(" (일치한 활성 토큰 %d개 자동 회수)", len(revoked))
	}
	if len(invites) > 0 {
		msg += fmt.Sprintf(" (일치한 대기 초대 %d개 자동 폐기)", len(invites))
	}
	return len(revoked) > 0, errf(http.StatusUnprocessableEntity, "dlp_blocked", msg), nil
}
