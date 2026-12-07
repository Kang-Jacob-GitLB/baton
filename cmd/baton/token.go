package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"baton/internal/client"
)

// tokenFormat 은 baton 토큰 형식이다(internal/bridge 의 tokenRe 와 같은 모양을 전체 일치로 본다).
var tokenFormat = regexp.MustCompile(`^btk_[a-z0-9]+_[A-Za-z0-9_-]{43}$`)

const pluginID = "baton@baton"

const tokenUsage = `사용법: baton token [--stdin] [--data DIR]
       baton token pair-start [--label 이름] [--data DIR]   (PC 연결 요청을 만들고 콘솔 승인 코드·링크를 출력)
       baton token pair-wait [--timeout 9m] [--data DIR]    (콘솔 승인을 기다려 새 토큰을 저장. TTY 불필요)
  Claude Code 밖의 터미널에서 실행한다. 새 토큰을 에코 없이 입력받아 서버에서 유효한지 확인한 뒤
  플러그인 설정(claude plugin configure baton@baton)에 저장한다. 토큰은 인자·환경변수·출력에 쓰지 않는다.
  --stdin  TTY 가 아닌 표준입력(파이프)에서 한 줄을 읽는다
  --data   플러그인 데이터 디렉터리(ca.pem 위치). 기본은 BATON_DATA·CLAUDE_PLUGIN_DATA, 없으면 ~/.claude/plugins/data/baton-baton
`

// runFn 은 외부 명령 실행기다. stdin 으로 넘긴 바이트를 쓰고 합친 출력을 돌려준다.
type runFn func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)

// tokenDeps 는 baton token 의 외부 의존(입력·실행기·서버 확인)을 모은 것이다. 시험이 대역을 넣는다.
type tokenDeps struct {
	stdin      io.Reader
	stdout     io.Writer
	stderr     io.Writer
	isTTY      func() bool
	readSecret func() (string, error) // TTY 에서 에코 없이 한 줄을 읽는다
	run        runFn
	findClaude func() (string, error)
	getenv     func(string) string
	verify     func(ctx context.Context, cfg client.Config) error
	// 아래는 pair-start·pair-wait 용이다. 비면 운영 기본값을 쓴다.
	anon     func(cfg client.Config) (*client.Client, error) // 토큰 없이 서버를 부르는 클라이언트
	sleep    func(ctx context.Context, d time.Duration)
	now      func() time.Time
	hostname func() (string, error)
}

func runToken(args []string) int {
	return tokenMain(args, tokenDeps{
		stdin:      os.Stdin,
		stdout:     os.Stdout,
		stderr:     os.Stderr,
		isTTY:      func() bool { return isTerminal(os.Stdin) },
		readSecret: func() (string, error) { return readSecret(os.Stdin) },
		run:        execRun,
		findClaude: findClaude,
		getenv:     os.Getenv,
		verify:     verifyToken,
	})
}

func tokenMain(args []string, d tokenDeps) int {
	if len(args) > 0 && (args[0] == "pair-start" || args[0] == "pair-wait") {
		return pairMain(args[0], args[1:], d)
	}
	fs := flag.NewFlagSet("token", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	useStdin := fs.Bool("stdin", false, "")
	dataFlag := fs.String("data", "", "")
	pos, err := parseArgs(fs, args)
	if err != nil || len(pos) > 0 {
		fmt.Fprint(d.stderr, tokenUsage)
		return 2
	}
	say := func(format string, a ...any) { fmt.Fprintf(d.stderr, format+"\n", a...) }

	claude, err := d.findClaude()
	if err != nil {
		say("baton: claude CLI 를 찾을 수 없다. Claude Code 가 설치된 터미널(PATH 에 claude 가 있는 곳)에서 다시 실행하라.")
		return 1
	}

	tok, err := readToken(d, *useStdin)
	if err != nil {
		say("baton: %v", err)
		return 2
	}
	if !tokenFormat.MatchString(tok) {
		say("baton: 토큰 형식이 아니다(btk_<이름>_<43자>). 콘솔 계정 화면에서 발급한 값을 그대로 입력하라.")
		return 2
	}

	cfg, _, err := loadPluginConfig(d, claude, *dataFlag)
	if err != nil {
		say("baton: 플러그인 설정을 읽지 못했다: %v", redact(err.Error(), tok))
		return 1
	}
	cfg.Token = tok

	if rc := verifyAndSave(d, claude, cfg, say); rc != 0 {
		return rc
	}
	_ = client.SaveOwner(cfg.DataDir, client.OwnerOf(tok))
	fmt.Fprintln(d.stdout, "토큰을 바꿨다. Claude Code 를 다시 시작하고(/restart, Windows 는 /exit 후 claude --continue) 메시지 받을 세션에서 /baton:join 하라.")
	return 0
}

// verifyAndSave 는 cfg.Token 을 서버에서 확인(GET /v1/directory)하고 맞으면 플러그인 설정에 저장한다.
// 실패하면 안내를 say 로 내고 비0 을 돌려준다(설정은 바꾸지 않는다). 토큰은 argv·출력에 쓰지 않는다.
func verifyAndSave(d tokenDeps, claude string, cfg client.Config, say func(string, ...any)) int {
	tok := cfg.Token
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := d.verify(ctx, cfg); err != nil {
		var ae *client.APIError
		switch {
		case errors.As(err, &ae) && ae.Status == http.StatusUnauthorized:
			say("baton: 서버가 이 토큰을 거부했다(폐기됐거나 잘못된 토큰). 콘솔 계정 화면에서 토큰을 재발급받아 다시 실행하라. 설정은 바꾸지 않았다.")
		case errors.Is(err, client.ErrCAMismatch):
			say("baton: CA 지문이 맞지 않는다. 플러그인 설정(/plugin)의 ca_sha256 을 확인하라. 설정은 바꾸지 않았다.")
		case isCertErr(err):
			say("baton: ca_mismatch: 서버 인증서를 ca.pem 으로 검증하지 못했다. 서버 CA 가 교체됐을 수 있다: 관리자에게 새 ca_sha256 을 받아 플러그인 설정을 바꾼 뒤 다시 실행하라. 설정은 바꾸지 않았다.")
		default:
			say("baton: 서버에서 토큰을 확인하지 못했다: %v. 설정은 바꾸지 않았다.", redact(err.Error(), tok))
		}
		return 1
	}

	body, err := json.Marshal(map[string]string{"token": tok})
	if err != nil {
		say("baton: 토큰 인코딩 실패")
		return 1
	}
	saveCtx, saveCancel := context.WithTimeout(context.Background(), 30*time.Second) // 확인에 쓴 시간과 무관하게 저장 한도를 따로 준다
	defer saveCancel()
	out, err := d.run(saveCtx, append(body, '\n'), claude, "plugin", "configure", pluginID, "--values-stdin")
	if err != nil {
		say("baton: 설정 저장에 실패했다: %v", redact(err.Error(), tok))
		if s := strings.TrimSpace(redact(string(out), tok)); s != "" {
			say("%s", s)
		}
		return 1
	}
	return 0
}

// readToken 은 토큰 한 줄을 읽는다. TTY 면 에코 없이, 아니면 --stdin 일 때만 표준입력에서 읽는다.
func readToken(d tokenDeps, useStdin bool) (string, error) {
	var line string
	switch {
	case !useStdin && d.isTTY():
		fmt.Fprint(d.stderr, "새 토큰(입력은 화면에 보이지 않는다): ")
		s, err := d.readSecret()
		fmt.Fprintln(d.stderr)
		if err != nil {
			return "", errors.New("토큰 입력을 읽지 못했다")
		}
		line = s
	case useStdin:
		s, err := bufio.NewReader(io.LimitReader(d.stdin, 4096)).ReadString('\n')
		if err != nil && !(errors.Is(err, io.EOF) && s != "") {
			return "", errors.New("표준입력에서 토큰 한 줄을 읽지 못했다")
		}
		line = s
	default:
		return "", errors.New("표준입력이 터미널이 아니다. 터미널에서 직접 실행하거나 --stdin 으로 한 줄을 파이프하라")
	}
	return strings.TrimSpace(line), nil
}

// loadPluginConfig 는 `claude plugin configure --json` 의 inputs 에서 server_url·ca_sha256 을 읽고, 이 PC 의 토큰 소유자 id 를
// 돌려준다(pair 요청의 사람 힌트). 진짜 claude 는 token 을 마스킹해 내므로 DATA/owner 를 대신 읽는다. 토큰 값은 구조체에 담지 않고 어디에도 쓰지 않는다. BATON_* 환경변수가 있으면 그것이 우선한다.
func loadPluginConfig(d tokenDeps, claude, dataFlag string) (client.Config, string, error) {
	var cfg client.Config
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := d.run(ctx, nil, claude, "plugin", "configure", pluginID, "--json")
	if err != nil {
		// stdout 과 stderr 가 합쳐져 있어 원인(예: "No installed plugin…")을 그대로 보여 준다. 토큰 값이 섞였을 수 있어 redact 한다.
		detail := strings.TrimSpace(redact(string(out), ""))
		if len(detail) > 300 {
			detail = detail[:300] + "…"
		}
		msg := "claude plugin configure --json 실행 실패(baton@baton 플러그인이 설치돼 있는가?)"
		if detail != "" {
			msg += ": " + detail
		}
		return cfg, "", errors.New(msg)
	}
	out = jsonObject(out)
	var doc struct {
		Inputs struct {
			ServerURL string `json:"server_url"`
			CASHA256  string `json:"ca_sha256"`
			Token     string `json:"token"`
		} `json:"inputs"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return cfg, "", errors.New("claude plugin configure --json 출력을 해석하지 못했다")
	}
	cfg.ServerURL = firstNonEmpty(d.getenv("BATON_SERVER"), doc.Inputs.ServerURL, client.DefaultServer)
	cfg.CASHA256 = client.NormalizeSHA(firstNonEmpty(d.getenv("BATON_CA_SHA256"), doc.Inputs.CASHA256))
	cfg.DataDir = firstNonEmpty(dataFlag, d.getenv("BATON_DATA"), d.getenv("CLAUDE_PLUGIN_DATA"), defaultDataDir(d.getenv))
	cfg.CAPath = firstNonEmpty(d.getenv("BATON_CA"), filepath.Join(cfg.DataDir, "ca.pem"))
	hint := personHint(doc.Inputs.Token) // 진짜 claude 는 token 을 "" 로 마스킹하므로 보통 비어 있다
	if hint == "" {
		hint = client.LoadOwner(cfg.DataDir) // 훅·bridge·저장 성공 때 남긴 DATA/owner
	}
	return cfg, hint, nil
}

// personHint 는 기존 토큰에서 소유자 id(btk_<id>_ 접두)만 꺼낸다. 토큰의 나머지는 어디에도 담거나 쓰지 않는다.
func personHint(tok string) string {
	m := personPrefix.FindStringSubmatch(tok)
	if m == nil {
		return ""
	}
	return m[1]
}

var personPrefix = regexp.MustCompile(`^btk_([a-z][a-z0-9]{1,15})_`)

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// defaultDataDir 은 런처 환경이 없을 때 플러그인 데이터 디렉터리의 기본 위치다(baton@baton 이므로 baton-baton).
func defaultDataDir(getenv func(string) string) string {
	base := getenv("CLAUDE_CONFIG_DIR")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		base = filepath.Join(home, ".claude")
	}
	return filepath.Join(base, "plugins", "data", "baton-baton")
}

// verifyToken 은 등록 없이 토큰만으로 GET /v1/directory 를 불러 서버·CA·토큰을 확인한다(브리지 server_check 와 같다).
func verifyToken(ctx context.Context, cfg client.Config) error {
	cl, err := client.New(cfg)
	if err != nil {
		return err
	}
	return cl.Do(ctx, "GET", "/v1/directory", "", nil, nil)
}

// isCertErr 는 서버 인증서 검증 실패(client.CertError)인지 본다.
func isCertErr(err error) bool {
	var ce *client.CertError
	return errors.As(err, &ce)
}

// jsonObject 는 출력 앞뒤의 경고 줄을 건너뛰고 첫 '{' 부터 마지막 '}' 까지만 돌려준다.
func jsonObject(b []byte) []byte {
	i, j := bytes.IndexByte(b, '{'), bytes.LastIndexByte(b, '}')
	if i < 0 || j < i {
		return b
	}
	return b[i : j+1]
}

// redact 는 메시지에 토큰이 섞여 들어갔을 때를 대비해 지운다.
func redact(s, tok string) string {
	if tok != "" {
		s = strings.ReplaceAll(s, tok, "[토큰]")
	}
	return tokenPattern.ReplaceAllString(s, "[토큰]") // 입력한 토큰이 아닌 다른 토큰(설정 조회 출력 등)도 가린다
}

// tokenPattern 은 baton 토큰 어디서든 찾는 패턴이다(tokenFormat 은 전체 일치용).
var tokenPattern = regexp.MustCompile(`btk_[a-z0-9]+_[A-Za-z0-9_-]{43}`)

func execRun(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	return buf.Bytes(), err
}

// findClaude 는 PATH 에서 claude 를 찾고, 없으면 기본 설치 위치(~/.local/bin)를 본다.
func findClaude() (string, error) {
	if p, err := exec.LookPath("claude"); err == nil {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	name := "claude"
	if runtime.GOOS == "windows" {
		name = "claude.exe"
	}
	p := filepath.Join(home, ".local", "bin", name)
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		return p, nil
	}
	return "", exec.ErrNotFound
}
