package server

import (
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"baton/internal/store"
)

// nameRe 는 수신자 표기다: person | person.host.project | person.host.project#n.
var nameRe = regexp.MustCompile(`^([a-z][a-z0-9]{1,15})(?:\.([a-z0-9-]{1,20})\.([a-z0-9-]{1,20})(?:#([1-9][0-9]{0,8}))?)?$`)

// consoleRe 는 사람의 콘솔 수신함 `person.console` 표기다.
var consoleRe = regexp.MustCompile(`^([a-z][a-z0-9]{1,15})\.console$`)

// maxRecipients 는 한 메시지의 수신자 상한이다.
const maxRecipients = 4

// personRecipient 는 사람이 있고 비활성화(퇴사)되지 않았는지 확인한다. 없으면 404 recipient_not_found, 비활성이면 404 person_disabled 다
// (후자는 "/baton:join 해야 받는다"는 안내가 붙는 recipient_not_found 와 구분한다).
func personRecipient(tx *store.Tx, person string) *apiError {
	ok, err := tx.PersonExists(person)
	if err != nil {
		return errf(http.StatusInternalServerError, "internal", err.Error())
	}
	if ok {
		if dis, err := tx.PersonDisabled(person); err != nil {
			return errf(http.StatusInternalServerError, "internal", err.Error())
		} else if dis {
			return errf(http.StatusNotFound, "person_disabled", fmt.Sprintf("퇴사·비활성 사람에게는 보낼 수 없다: %s", person))
		}
	}
	if !ok {
		return errf(http.StatusNotFound, "recipient_not_found", fmt.Sprintf("없는 사람: %s", person))
	}
	return nil
}

// resolveRecipients 는 PLAN 5.6 으로 수신자를 정식 세션 이름으로 푼다. 중복은 합친다.
// 사람 이름만 적었고 살아 있는 세션이 없으면 `<사람>.console`(콘솔 수신함)로 푼다.
func resolveRecipients(tx *store.Tx, raw []string) (out, fallback []string, aerr *apiError) {
	seen := map[string]bool{}
	for _, in := range raw {
		in = strings.ToLower(strings.TrimSpace(in))
		if cm := consoleRe.FindStringSubmatch(in); cm != nil { // 사람이 있는지만 본다
			if aerr := personRecipient(tx, cm[1]); aerr != nil {
				return nil, nil, aerr
			}
			if !seen[in] {
				seen[in] = true
				out = append(out, in)
			}
			continue
		}
		m := nameRe.FindStringSubmatch(in)
		if m == nil {
			return nil, nil, errf(http.StatusBadRequest, "invalid_recipient", fmt.Sprintf("수신자 형식이 잘못됐다: %q", in))
		}
		person, host, project, nstr := m[1], m[2], m[3], m[4]
		var name string
		isFallback := false
		switch {
		case host == "": // 사람만
			if aerr := personRecipient(tx, person); aerr != nil {
				return nil, nil, aerr
			}
			live, err := tx.LiveSessions(person, "", "")
			if err != nil {
				return nil, nil, errf(http.StatusInternalServerError, "internal", err.Error())
			}
			switch len(live) {
			case 0: // 받을 세션이 없으면 사람이 콘솔에서 읽는 수신함으로 보낸다. 관리자·콘솔에 로그인할 수 없는 사람은 제외한다.
				admin, err := tx.PersonAdmin(person)
				if err != nil {
					return nil, nil, errf(http.StatusInternalServerError, "internal", err.Error())
				}
				if admin { // admin_no_mail: 관리자는 콘솔 메시지를 받지 않는다
					return nil, nil, errf(http.StatusNotFound, "recipient_admin", "관리자 계정에는 메시지를 보낼 수 없다: "+person)
				}
				pw, _, err := tx.PasswordHash(person)
				if err != nil {
					return nil, nil, errf(http.StatusInternalServerError, "internal", err.Error())
				}
				if pw == "" { // 콘솔 비밀번호가 없으면 읽을 방법이 없다
					return nil, nil, errf(http.StatusNotFound, "recipient_not_found", fmt.Sprintf("%s 의 살아 있는 세션이 없다", person))
				}
				name = person + ".console"
				isFallback = true
			case 1:
				name = live[0].Name
			default:
				e := errf(http.StatusConflict, "ambiguous_recipient", fmt.Sprintf("%s 의 세션이 여럿이다. 후보 중에서 고르라", person))
				for _, s := range live {
					e.Candidates = append(e.Candidates, s.Name)
				}
				return nil, nil, e
			}
		case nstr != "": // 정식 이름
			if aerr := personRecipient(tx, person); aerr != nil { // 비활성 사람의 옛 세션 이름으로도 보내지 못한다
				return nil, nil, aerr
			}
			n, _ := strconv.Atoi(nstr)
			name = fmt.Sprintf("%s.%s.%s#%d", person, host, project, n)
			_, ok, err := tx.SessionByName(name)
			if err != nil {
				return nil, nil, errf(http.StatusInternalServerError, "internal", err.Error())
			}
			if !ok {
				return nil, nil, errf(http.StatusNotFound, "recipient_not_found", fmt.Sprintf("없는 세션: %s", name))
			}
		default: // person.host.project
			live, err := tx.LiveSessions(person, host, project)
			if err != nil {
				return nil, nil, errf(http.StatusInternalServerError, "internal", err.Error())
			}
			if len(live) == 0 {
				return nil, nil, errf(http.StatusNotFound, "recipient_not_found", fmt.Sprintf("살아 있는 세션이 없다: %s.%s.%s", person, host, project))
			}
			name = live[0].Name // n 오름차순 첫 번째(보통 #1)
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
			if isFallback {
				fallback = append(fallback, name)
			}
		}
	}
	return out, fallback, nil
}
