package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"baton/internal/store"
)

// redeemFailDetail 은 가입 초대 사용을 mk 가 만든 code 문자열로 실패시키고 invite.redeem_fail 감사 detail(JSON)을 돌려준다.
func redeemFailDetail(t *testing.T, mk func(valid string) string, id string) (detail, valid string) {
	t.Helper()
	s, db := limitEnv(t)
	db.Update(func(tx *store.Tx) (err error) { valid, err = tx.CreateInvite("frank", "cli"); return })
	body, _ := json.Marshal(map[string]string{"code": mk(valid), "id": id, "password": limitPW})
	if c := consolePost(s, "/console/api/invite/redeem", string(body), "198.51.100.30:1"); c != http.StatusBadRequest {
		t.Fatalf("상태 %d", c)
	}
	db.View(func(tx *store.Tx) error {
		rows, _ := tx.ListAudit(100)
		for _, r := range rows {
			if r.Action == "invite.redeem_fail" {
				detail = r.Detail
			}
		}
		return nil
	})
	if detail == "" {
		t.Fatal("invite.redeem_fail 감사 없음")
	}
	if strings.Contains(detail, valid) || strings.Contains(detail, valid[len(valid)-12:]) {
		t.Fatalf("감사에 코드 전체·꼬리가 있다: %s", detail)
	}
	return detail, valid
}

// 진단 단서: 잘린 코드, 공백 포함, 허용 밖 문자, 유효 코드의 다른 사유 실패.
func TestRedeemFailDiagnostics(t *testing.T) {
	for name, tc := range map[string]struct {
		mk   func(string) string
		id   string
		want []string
	}{
		"truncated": {func(v string) string { return v[:20] }, "frank",
			[]string{`"reason":"unknown"`, `"code_len":20`, `"has_ws":false`}},
		"inner_ws": {func(v string) string { return v[:12] + " \n" + v[12:] }, "frank",
			[]string{`"reason":"unknown"`, `"has_ws":true`, `"bad_chars":2`}},
		"bad_chars": {func(v string) string { return v[:12] + "。" + v[12:] + "=" }, "frank",
			[]string{`"reason":"unknown"`, `"has_ws":false`, `"bad_chars":2`}},
		"valid_wrong_id": {func(v string) string { return v }, "grace",
			[]string{`"reason":"id_mismatch"`, `"has_ws":false`}},
	} {
		t.Run(name, func(t *testing.T) {
			d, valid := redeemFailDetail(t, tc.mk, tc.id)
			for _, w := range append(tc.want, `"code_head":"`+valid[:8]+`"`) {
				if !strings.Contains(d, w) {
					t.Errorf("detail 에 %s 없음: %s", w, d)
				}
			}
		})
	}
}

// invite/peek: 코드를 소모하지 않고 초대받은 아이디·종류를 돌려준다. 무효 코드는 invite_invalid 이고 감사가 남는다.
func TestInvitePeek(t *testing.T) {
	s, db := limitEnv(t)
	var code string
	db.Update(func(tx *store.Tx) (err error) { code, err = tx.CreateInvite("frank", "cli"); return })
	peek := func(c string) (int, string) {
		req := httptest.NewRequest("POST", "/console/api/invite/peek", strings.NewReader(`{"code":"`+c+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "198.51.100.31:1"
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	for i := 0; i < 2; i++ { // 두 번 불러도 소모되지 않는다
		if c, b := peek(code); c != http.StatusOK || !strings.Contains(b, `"person":"frank"`) || !strings.Contains(b, `"kind":"join"`) {
			t.Fatalf("peek %d: %d %s", i, c, b)
		}
	}
	if c, b := peek(code[:20]); c != http.StatusBadRequest || !strings.Contains(b, "invite_invalid") {
		t.Fatalf("무효 코드: %d %s", c, b)
	}
	if n := countAudit(t, db, "invite.peek_fail"); n != 1 {
		t.Fatalf("peek_fail 감사 %d", n)
	}
	body, _ := json.Marshal(map[string]string{"code": code, "id": "frank", "password": limitPW})
	if c := consolePost(s, "/console/api/invite/redeem", string(body), "198.51.100.32:1"); c != http.StatusOK {
		t.Fatalf("peek 뒤 redeem 상태 %d", c)
	}
	if c, _ := peek(code); c != http.StatusBadRequest {
		t.Fatalf("사용된 코드 peek 상태 %d", c)
	}
}

// 아이디별로 묶인 거부 감사의 묶음 행은 action 에 NUL·아이디가 섞이지 않고, 아이디는 target 으로 남는다.
func TestRejectSuppressedSplitsID(t *testing.T) {
	s, db := limitEnv(t)
	for i := 0; i < 3; i++ {
		db.Update(func(tx *store.Tx) error {
			return s.auditReject(tx, "anonymous", "console.login_fail", "", "198.51.100.40", map[string]any{"id": "alice"})
		})
	}
	later := time.Now().UTC().Add(2 * time.Minute) // 묶음 창(1분)이 지난 뒤에 쏟아낸다
	db.Clock = func() time.Time { return later }
	if err := s.Sweep(); err != nil {
		t.Fatal(err)
	}
	found := false
	db.View(func(tx *store.Tx) error {
		rows, _ := tx.ListAudit(100)
		for _, r := range rows {
			if strings.Contains(r.Action, "\x00") {
				t.Errorf("action 에 NUL: %q", r.Action)
			}
			if r.Action == "console.login_fail.suppressed" && r.Target == "alice" {
				found = true
			}
		}
		return nil
	})
	if !found {
		t.Fatal("console.login_fail.suppressed(target=alice) 행 없음")
	}
}
