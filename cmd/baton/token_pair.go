package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"baton/internal/client"
	"baton/internal/store"
)

// 장치 승인(PC 연결) 방식 토큰 교체: `baton token pair-start` 가 요청을 만들어 승인 코드·링크를 출력하고,
// 사람이 콘솔에서 승인하면 `baton token pair-wait` 가 새 토큰을 받아 플러그인 설정에 저장한다.
// 토큰은 화면·argv·로그에 나오지 않는다. 계약은 docs/API.md 의 "장치 승인".

// pairFinishReserve 는 대기 한도에서 미리 빼 두는 후처리(poll·확인·저장) 몫이다.
const pairFinishReserve = 90 * time.Second

const pairStateFile = "pair-state" // 데이터 디렉터리 안(0600). device_code 가 들어 있다

var userCodeFormat = regexp.MustCompile(`^[2-9A-HJ-NP-Z]{4}-[2-9A-HJ-NP-Z]{4}$`)

// pairState 는 pair-start 가 남기고 pair-wait 가 읽는 파일이다.
type pairState struct {
	Server     string    `json:"server"`
	DeviceCode string    `json:"device_code"`
	UserCode   string    `json:"user_code"`
	Label      string    `json:"label"`
	Person     string    `json:"person,omitempty"` // 요청 때 밝힌 기존 토큰 소유자(없으면 새 PC)
	ExpiresAt  time.Time `json:"expires_at"`
	Interval   int       `json:"interval"`
}

func pairMain(sub string, args []string, d tokenDeps) int {
	if d.anon == nil {
		d.anon = client.NewAnonymous
	}
	if d.sleep == nil {
		d.sleep = sleepCtx
	}
	if d.now == nil {
		d.now = time.Now
	}
	if d.hostname == nil {
		d.hostname = os.Hostname
	}
	fs := flag.NewFlagSet(sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dataFlag := fs.String("data", "", "")
	label := fs.String("label", "", "")
	timeout := fs.Duration("timeout", 9*time.Minute, "")
	pos, err := parseArgs(fs, args)
	if err != nil || len(pos) > 0 || (sub == "pair-wait" && *label != "") || (sub == "pair-start" && *timeout != 9*time.Minute) {
		fmt.Fprint(d.stderr, tokenUsage)
		return 2
	}
	say := func(format string, a ...any) { fmt.Fprintf(d.stderr, format+"\n", a...) }
	claude, err := d.findClaude()
	if err != nil {
		say("baton: claude CLI 를 찾을 수 없다. Claude Code 가 설치된 터미널(PATH 에 claude 가 있는 곳)에서 다시 실행하라.")
		return 1
	}
	cfg, hint, err := loadPluginConfig(d, claude, *dataFlag)
	if err != nil {
		say("baton: 플러그인 설정을 읽지 못했다: %v", redact(err.Error(), ""))
		return 1
	}
	if cfg.DataDir == "" {
		say("baton: 플러그인 데이터 디렉터리를 알 수 없다. --data 로 지정하라.")
		return 1
	}
	cl, err := d.anon(cfg)
	if err != nil {
		say("baton: 서버 연결을 준비하지 못했다: %v", err)
		return 1
	}
	if sub == "pair-start" {
		return pairStart(d, cl, cfg, *label, hint, say)
	}
	return pairWait(d, claude, cl, cfg, *timeout, say)
}

func sleepCtx(ctx context.Context, dur time.Duration) {
	t := time.NewTimer(dur)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// cleanLabel 은 PC 이름을 서버 라벨 규칙(40자 이하, 제어문자 없음)에 맞춘다.
func cleanLabel(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) { // 방향 전환·폭 0 같은 서식 문자도 서버가 거부한다
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	for utf8.RuneCountInString(s) > store.MaxTokenLabel {
		_, n := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-n]
	}
	return strings.TrimSpace(s)
}

// serverErr 는 서버 호출 오류를 사람이 읽을 안내로 바꾼다.
func serverErr(err error) string {
	switch {
	case errors.Is(err, client.ErrCAMismatch):
		return "CA 지문이 맞지 않는다. 플러그인 설정(/plugin)의 ca_sha256 을 확인하라."
	case isCertErr(err):
		return "ca_mismatch: 서버 인증서를 ca.pem 으로 검증하지 못했다. 서버 CA 가 교체됐을 수 있다: 관리자에게 새 ca_sha256 을 받아 플러그인 설정을 바꾼 뒤 다시 실행하라."
	}
	return redact(err.Error(), "")
}

func pairStart(d tokenDeps, cl *client.Client, cfg client.Config, label, hint string, say func(string, ...any)) int {
	if label == "" {
		h, _ := d.hostname()
		label = h
	}
	label = cleanLabel(label)
	if label == "" {
		label = "PC"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var out struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
		ExpiresIn  int    `json:"expires_in"`
		Interval   int    `json:"interval"`
		IP         string `json:"ip"`
	}
	req := map[string]string{"label": label}
	if hint != "" {
		req["person"] = hint
	}
	if err := cl.Do(ctx, "POST", "/v1/pair/start", "", req, &out); err != nil {
		var ae *client.APIError
		if errors.As(err, &ae) && ae.Message != "" {
			say("baton: PC 연결 요청을 만들지 못했다: %s", redact(ae.Message, ""))
		} else {
			say("baton: PC 연결 요청을 만들지 못했다: %s", serverErr(err))
		}
		return 1
	}
	if !userCodeFormat.MatchString(out.UserCode) || out.DeviceCode == "" || out.ExpiresIn <= 0 {
		say("baton: 서버 응답이 이상하다(user_code·device_code 형식). 서버 버전을 확인하라.")
		return 1
	}
	if out.Interval < 1 {
		out.Interval = 5
	}
	st := pairState{Server: cfg.ServerURL, DeviceCode: out.DeviceCode, UserCode: out.UserCode, Label: label, Person: hint,
		ExpiresAt: d.now().Add(time.Duration(out.ExpiresIn) * time.Second), Interval: out.Interval}
	b, err := json.Marshal(st)
	if err != nil {
		say("baton: 상태 인코딩 실패")
		return 1
	}
	if err := client.WriteFile0600(filepath.Join(cfg.DataDir, pairStateFile), b); err != nil {
		say("baton: %s 를 저장하지 못했다: %v", pairStateFile, err)
		return 1
	}
	link := strings.TrimRight(cfg.ServerURL, "/") + "/console/#/pair?code=" + url.QueryEscape(out.UserCode)
	fmt.Fprintf(d.stdout, "PC 연결 요청을 만들었다.\n요청 PC 이름(이 PC 가 밝힌 값): %s\n승인 코드: %s\n승인 링크: %s\n유효 시간: %d분\n", label, out.UserCode, link, out.ExpiresIn/60)
	if net.ParseIP(out.IP) != nil {
		fmt.Fprintf(d.stdout, "서버가 본 이 PC 주소: %s — 콘솔 승인 화면의 요청 IP 와 같은지 확인하라\n", out.IP)
	}
	if hint != "" {
		fmt.Fprintf(d.stdout, "이 PC 의 기존 토큰 소유자: %s — 이 계정으로만 승인할 수 있다\n", hint)
	}
	fmt.Fprintln(d.stdout, "콘솔에 로그인해 링크를 열고, 화면의 요청 IP 가 위 주소와 같을 때만 승인하라(다르면 거절). 승인 뒤 `baton token pair-wait` 로 결과를 기다린다.")
	return 0
}

func loadPairState(path string) (pairState, error) {
	var st pairState
	b, err := os.ReadFile(path)
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, errors.New("pair-state 를 해석하지 못했다")
	}
	return st, nil
}

func pairWait(d tokenDeps, claude string, cl *client.Client, cfg client.Config, timeout time.Duration, say func(string, ...any)) int {
	path := filepath.Join(cfg.DataDir, pairStateFile)
	st, err := loadPairState(path)
	if errors.Is(err, os.ErrNotExist) {
		say("baton: 진행 중인 PC 연결 요청이 없다. `baton token pair-start` 부터 하라.")
		return 1
	}
	if err != nil {
		os.Remove(path)
		say("baton: %v. `baton token pair-start` 부터 다시 하라.", err)
		return 1
	}
	if st.Server != cfg.ServerURL {
		os.Remove(path)
		say("baton: 요청을 만든 뒤 서버 주소 설정이 바뀌었다. `baton token pair-start` 부터 다시 하라.")
		return 1
	}
	// 대기 한도는 Bash 도구의 제한(10분)을 지키려는 로컬 timeout 에서 후처리(마지막 poll·서버 확인·저장) 90초 몫을 뺀 값이다.
	// 요청 만료는 로컬에서 판단하지 않는다: 만료·회수는 서버가 410 으로 알린다(승인된 요청은 만료 뒤 서버 말미 동안도 받을 수 있다).
	deadline := d.now().Add(timeout - pairFinishReserve)
	interval := time.Duration(max(st.Interval, 1)) * time.Second

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	transient := 0
	sawErr := false // 일시 오류가 있었다: 그 사이 승인된 토큰이 전달 응답을 잃었을 수 있다
	for {
		d.sleep(ctx, interval)
		if ctx.Err() != nil {
			say("baton: 중단했다. 요청은 만료 전까지 유효하니 `baton token pair-wait` 로 다시 기다릴 수 있다.")
			return 1
		}
		pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		var out struct {
			Token  string `json:"token"`
			Person string `json:"person"`
		}
		err := cl.Do(pctx, "POST", "/v1/pair/poll", "", map[string]string{"device_code": st.DeviceCode}, &out)
		cancel()
		if err == nil {
			rc := pairSave(d, claude, cfg, out.Token, out.Person, st, say)
			if rc == 0 {
				os.Remove(path) // 저장에 성공한 뒤에만 지운다
			}
			return rc
		}
		var ae *client.APIError
		switch {
		case errors.As(err, &ae) && ae.Status == http.StatusPreconditionRequired:
			transient = 0
		case errors.As(err, &ae) && ae.Status == http.StatusTooManyRequests:
			interval += 5 * time.Second // slow_down·rate_limited: 간격을 늘린다
		case errors.As(err, &ae) && ae.Status == http.StatusGone:
			os.Remove(path)
			if ae.Code == "pair_denied" {
				say("baton: 콘솔에서 이 PC 연결을 거절했다. 설정은 바꾸지 않았다.")
			} else {
				say("baton: PC 연결 요청이 만료됐거나 이미 처리됐다. 설정은 바꾸지 않았다. `baton token pair-start` 부터 다시 하라.")
				if sawErr {
					say("baton: 연결이 불안정했던 사이 승인된 토큰을 못 받았을 수 있다. 콘솔 토큰 목록에서 라벨 %q 의 새 토큰이 있으면 회수하라.", st.Label)
				}
			}
			return 1
		case errors.Is(err, client.ErrCAMismatch) || isCertErr(err):
			say("baton: %s", serverErr(err))
			return 1
		default:
			sawErr = true
			if transient++; transient >= 5 {
				say("baton: 서버에 연속으로 연결하지 못했다: %s. 요청은 만료 전까지 유효하니 `baton token pair-wait` 로 다시 기다릴 수 있다.", serverErr(err))
				return 1
			}
		}
		if !d.now().Before(deadline) { // poll 을 한 뒤에 한도를 본다: 짧은 timeout 이어도 최소 한 번은 묻는다
			return pairTimeout(d, path, st, say)
		}
	}
}

// pairSave 는 받은 토큰을 기존 token 명령과 같은 경로(서버 확인 뒤 플러그인 설정 저장)로 저장한다.
// 요청 때 기존 토큰 소유자를 밝혔는데 다른 사람의 토큰이 오면 저장하지 않는다(다른 사람 계정으로 연결되는 것을 막는다).
func pairSave(d tokenDeps, claude string, cfg client.Config, tok, person string, st pairState, say func(string, ...any)) int {
	revoke := func() {
		say("baton: 토큰은 서버가 한 번만 전달해 다시 받을 수 없다. 콘솔 토큰 목록에서 방금 발급된 토큰(라벨 %q)을 회수하고 `baton token pair-start` 부터 다시 하라.", st.Label)
	}
	if !tokenFormat.MatchString(tok) || !strings.HasPrefix(tok, "btk_"+person+"_") || !personPrefix.MatchString(tok) {
		say("baton: 서버가 준 토큰의 형식이 이상하다.")
		revoke()
		return 1
	}
	if st.Person != "" && person != st.Person {
		say("baton: 이 PC 는 %s 의 토큰을 쓰는데 %s 의 토큰이 승인됐다. 저장하지 않았다. 설정은 바꾸지 않았다.", st.Person, person)
		revoke()
		return 1
	}
	cfg.Token = tok
	if rc := verifyAndSave(d, claude, cfg, say); rc != 0 {
		revoke()
		return rc
	}
	fmt.Fprintf(d.stdout, "%s 의 토큰을 저장했다(PC %q). Claude Code 를 다시 시작하라(/restart, Windows 는 /exit 후 claude --continue). 다시 시작하지 않으면 열린 대화는 옛 토큰으로 돌아 메시지가 오지 않는다.\n", person, st.Label)
	_ = client.SaveOwner(cfg.DataDir, person)
	if st.Person == "" {
		fmt.Fprintf(d.stdout, "이 PC 의 이전 토큰 소유자를 알 수 없어 확인하지 못했다 — 저장한 토큰은 %s 의 것이다. 본인이 아니면 콘솔에서 그 토큰(라벨 %q)을 회수하라.\n", person, st.Label)
	}
	return 0
}

// pairTimeout 은 승인 없이 대기 한도에 닿았을 때의 안내다. 코드가 아직 유효하면 남은 시간과 함께 다시 기다리라고 하고,
// 남은 시간이 없으면 요청을 지우고 처음부터 하라고 한다.
func pairTimeout(d tokenDeps, path string, st pairState, say func(string, ...any)) int {
	left := st.ExpiresAt.Sub(d.now())
	if left <= 0 {
		os.Remove(path)
		say("baton: 승인 없이 요청이 만료됐다. `/baton:token`(또는 `baton token pair-start`)부터 처음부터 다시 하라.")
		return 1
	}
	say("baton: 아직 승인되지 않았다. 코드가 유효한 동안(남은 시간 %d분 %02d초) 다시 기다리려면 `baton token pair-wait` 를 다시 실행하라.", int(left/time.Minute), int(left%time.Minute/time.Second))
	return 1
}
