package server_test

import (
	"strings"
	"testing"
	"time"

	"baton/internal/store"
)

func TestConsoleRunnerMeAndTeam(t *testing.T) {
	e, _, _, jc, mc, _ := consoleTrio(t)
	if x := e.get(jc, "/console/api/me"); x.status != 200 || x.body["runner"] != nil {
		t.Fatalf("미설정 /me = %d %s", x.status, x.raw)
	}
	cur := func() string { return e.get(jc, "/console/api/changes").body["cursor"].(string) }
	c0 := cur()
	if x := e.post(jc, "/console/api/me/runner", map[string]any{"runner": 7}); x.status != 200 || x.body["runner"] != float64(7) {
		t.Fatalf("set = %d %s", x.status, x.raw)
	}
	if cur() == c0 {
		t.Fatal("러너 변경에 cursor 가 그대로")
	}
	if x := e.get(jc, "/console/api/me"); x.body["runner"] != float64(7) {
		t.Fatalf("/me = %s", x.raw)
	}
	if x := e.post(jc, "/console/api/me/runner", map[string]any{"runner": 7}); x.status != 200 {
		t.Fatalf("같은 번호 = %d", x.status)
	}
	if x := e.post(mc, "/console/api/me/runner", map[string]any{"runner": 7}); x.status != 409 || x.body["error"] != "runner_taken" {
		t.Fatalf("충돌 = %d %s", x.status, x.raw)
	}
	for _, b := range []map[string]any{{"runner": 36}, {"runner": -1}, {}} {
		if x := e.post(mc, "/console/api/me/runner", b); x.status != 400 || x.body["error"] != "invalid_request" {
			t.Fatalf("범위 밖 %v = %d %s", b, x.status, x.raw)
		}
	}
	if x := e.post(jc, "/console/api/me/runner", map[string]any{"runner": 8}); x.status != 200 {
		t.Fatal(x.raw)
	}
	if x := e.post(mc, "/console/api/me/runner", map[string]any{"runner": 7}); x.status != 200 {
		t.Fatalf("풀린 번호 = %d %s", x.status, x.raw)
	}
	x := e.get(mc, "/console/api/team/runners")
	rs, _ := x.body["runners"].(map[string]any)
	if x.status != 200 || x.body["count"] != float64(36) || rs["frank"] != float64(8) || rs["grace"] != float64(7) || len(rs) != 2 {
		t.Fatalf("team/runners = %d %s", x.status, x.raw)
	}
	if !e.hasAudit("runner.change") {
		t.Fatalf("감사: %v", e.auditActions())
	}
	// 로그인 응답에도 runner 가 있다.
	if r := e.c(creq{method: "POST", path: "/console/api/login", body: e.loginBody("frank")}); r.body["runner"] != float64(8) {
		t.Fatalf("login = %s", r.raw)
	}
}

func TestConsoleRedeemRunner(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	for _, id := range []string{"frank", "grace", "carol"} {
		if err := e.db.Update(func(tx *store.Tx) error { return tx.AddPerson(id) }); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.db.Update(func(tx *store.Tx) error { return tx.SetRunner("grace", 3) }); err != nil {
		t.Fatal(err)
	}
	invite := func(id string) string {
		var code string
		if err := e.db.Update(func(tx *store.Tx) (err error) { code, err = tx.CreateInvite(id, "cli"); return }); err != nil {
			t.Fatal(err)
		}
		return code
	}
	redeem := func(code, id string, runner any) cresp {
		b := map[string]any{"code": code, "id": id, "password": testPassword}
		if runner != nil {
			b["runner"] = runner
		}
		return e.c(creq{method: "POST", path: "/console/api/invite/redeem", body: b})
	}
	code := invite("frank")
	// peek: 번호만, 이름 없음.
	p := e.c(creq{method: "POST", path: "/console/api/invite/peek", body: map[string]any{"code": code}})
	taken, _ := p.body["runners_taken"].([]any)
	if p.status != 200 || len(taken) != 1 || taken[0] != float64(3) || strings.Contains(string(p.raw), "grace") {
		t.Fatalf("peek = %d %s", p.status, p.raw)
	}
	// 선점 충돌: 409, 초대는 살아 있다.
	if x := redeem(code, "frank", 3); x.status != 409 || x.body["error"] != "runner_taken" || x.cookie != nil {
		t.Fatalf("선점 = %d %s", x.status, x.raw)
	}
	if x := redeem(code, "frank", 99); x.status != 400 {
		t.Fatalf("범위 밖 = %d %s", x.status, x.raw)
	}
	if x := redeem(code, "frank", 9); x.status != 200 || x.body["runner"] != float64(9) {
		t.Fatalf("지정 redeem = %d %s", x.status, x.raw)
	}
	// 생략하면 남은 번호 중 무작위.
	x := redeem(invite("carol"), "carol", nil)
	n, ok := x.body["runner"].(float64)
	if x.status != 200 || !ok || n == 3 || n == 9 || n < 0 || n >= 36 {
		t.Fatalf("무작위 redeem = %d %s", x.status, x.raw)
	}
	// reset 초대의 peek 에는 runners_taken 이 없다.
	var rc string
	if err := e.db.Update(func(tx *store.Tx) (err error) {
		rc, err = tx.CreateInviteKind("frank", "cli", store.InviteReset)
		return
	}); err != nil {
		t.Fatal(err)
	}
	if p := e.c(creq{method: "POST", path: "/console/api/invite/peek", body: map[string]any{"code": rc}}); p.status != 200 || p.body["kind"] != "reset" {
		t.Fatalf("reset peek = %d %s", p.status, p.raw)
	} else if _, has := p.body["runners_taken"]; has {
		t.Fatalf("reset 에 runners_taken: %s", p.raw)
	}
}

// login/setup 으로 가입을 마치는 사람도 번호를 받는다.
func TestConsoleSetupAssignsRunner(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	tok := e.person("frank")
	x := e.c(creq{method: "POST", path: "/console/api/login/setup", body: map[string]any{"id": "frank", "token": tok, "password": testPassword}})
	if n, ok := x.body["runner"].(float64); x.status != 200 || !ok || n < 0 || n >= 36 {
		t.Fatalf("setup = %d %s", x.status, x.raw)
	}
}

// peek 의 runners_taken 에서 본인 번호는 빠지고, 본인 번호로 redeem 해도 성공한다.
func TestConsoleRunnerOwnNumberOnInvite(t *testing.T) {
	e := newEnv(t, time.Second, time.Millisecond)
	for _, id := range []string{"frank", "grace"} {
		if err := e.db.Update(func(tx *store.Tx) error { return tx.AddPerson(id) }); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.db.Update(func(tx *store.Tx) error {
		if err := tx.SetRunner("frank", 4); err != nil {
			return err
		}
		return tx.SetRunner("grace", 5)
	}); err != nil {
		t.Fatal(err)
	}
	var code string
	if err := e.db.Update(func(tx *store.Tx) (err error) { code, err = tx.CreateInvite("frank", "cli"); return }); err != nil {
		t.Fatal(err)
	}
	p := e.c(creq{method: "POST", path: "/console/api/invite/peek", body: map[string]any{"code": code}})
	taken, _ := p.body["runners_taken"].([]any)
	if len(taken) != 1 || taken[0] != float64(5) {
		t.Fatalf("peek = %s", p.raw)
	}
	if x := e.c(creq{method: "POST", path: "/console/api/invite/redeem", body: map[string]any{"code": code, "id": "frank", "password": testPassword, "runner": 4}}); x.status != 200 || x.body["runner"] != float64(4) {
		t.Fatalf("본인 번호 redeem = %d %s", x.status, x.raw)
	}
}
