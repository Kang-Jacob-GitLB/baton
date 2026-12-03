package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const (
	hexA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hexB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func TestParseManifest(t *testing.T) {
	ok := hexA + "  baton-linux-amd64\n" + hexB + " *baton-windows-amd64.exe\r\n\n"
	m, err := parseManifest([]byte(ok))
	if err != nil || m["baton-linux-amd64"] != hexA || m["baton-windows-amd64.exe"] != hexB || len(m) != 2 {
		t.Fatalf("정상 매니페스트: %v %v", m, err)
	}
	bad := map[string]string{
		"대문자 hex":    strings.ToUpper(hexA) + "  baton-linux-amd64\n",
		"63자":        hexA[:63] + "  baton-linux-amd64\n",
		"공백 한 칸":     hexA + " baton-linux-amd64\n",
		"허용 밖 이름":    hexA + "  baton-plan9-amd64\n",
		"이름 중복":      hexA + "  baton-linux-amd64\n" + hexB + "  baton-linux-amd64\n",
		"이름 없음":      hexA + "  \n",
		"앞 공백":       " " + hexA + "  baton-linux-amd64\n",
		"주석":         "# x\n",
		"경로 포함 이름":   hexA + "  ../baton-linux-amd64\n",
		"탭 구분":       hexA + "\tbaton-linux-amd64\n",
		"별표 뒤 공백 이름": hexA + " * baton-linux-amd64\n",
		"CR 두 개":     hexA + "  baton-linux-amd64\r\r\n",
		"끝 NUL":      hexA + "  baton-linux-amd64\x00\n",
		"줄 중간 NUL":   hexA[:10] + "\x00" + hexA[11:] + "  baton-linux-amd64\n",
		"NUL 만 있는 줄": "\x00\n",
		"공백만 있는 줄":   hexA + "  baton-linux-amd64\n   \n",
		"탭만 있는 줄":    "\t\n",
		"CR 뒤 공백":    hexA + "  baton-linux-amd64\r \n",
	}
	for name, in := range bad {
		if _, err := parseManifest([]byte(in)); err == nil {
			t.Errorf("%s: 거부돼야 함", name)
		}
	}
}

func TestManifestSHA(t *testing.T) {
	root := t.TempDir()
	if _, err := manifestSHA(root); err == nil {
		t.Fatal("파일 없음은 오류")
	}
	os.WriteFile(filepath.Join(root, "dist.sha256"), []byte(hexA+"  baton-linux-amd64\n"), 0o644)
	if _, err := manifestSHA(root); err == nil {
		t.Fatal("windows 줄 없음은 오류")
	}
	os.WriteFile(filepath.Join(root, "dist.sha256"), []byte(hexA+"  baton-linux-amd64\n"+hexB+"  baton-windows-amd64.exe\n"), 0o644)
	if sha, err := manifestSHA(root); err != nil || sha != hexB {
		t.Fatalf("sha=%q err=%v", sha, err)
	}
}

// stubTalk 는 입력 줄들을 스텁에 주고 출력 줄들과 종료 코드를 돌려준다.
func stubTalk(t *testing.T, in string) ([]map[string]any, string, int) {
	t.Helper()
	var out bytes.Buffer
	code := runStub(strings.NewReader(in), &out)
	for _, c := range out.Bytes() {
		if c >= 0x80 {
			t.Fatalf("출력이 ASCII 가 아님: %q", out.String())
		}
	}
	var msgs []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("응답이 JSON 이 아님 %q: %v", l, err)
		}
		msgs = append(msgs, m)
	}
	return msgs, out.String(), code
}

func TestStubHandshake(t *testing.T) {
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","method":"server/discover","id":0}`,
		`{"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"x","id":"inner-id"}},"jsonrpc":"2.0","id":1}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"abc-1","method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":4,"method":"resources/list"}`,
		`not json at all`,
		`{"jsonrpc":"2.0","id":5,"result":{}}`,
	}, "\n") + "\n"
	msgs, _, code := stubTalk(t, in)
	if code != 0 {
		t.Fatalf("EOF 는 exit 0: %d", code)
	}
	if len(msgs) != 5 {
		t.Fatalf("응답 5개(알림·잡음 무응답)여야 함: %d %v", len(msgs), msgs)
	}
	if e := msgs[0]["error"].(map[string]any); e["code"].(float64) != -32601 || msgs[0]["id"].(float64) != 0 {
		t.Errorf("server/discover: %v", msgs[0])
	}
	r := msgs[1]["result"].(map[string]any)
	if msgs[1]["id"].(float64) != 1 || r["protocolVersion"] != "2025-03-26" {
		t.Errorf("initialize(params 안의 id 키 무시, 버전 회신): %v", msgs[1])
	}
	if r["serverInfo"].(map[string]any)["name"] != "baton-setup" || r["instructions"] == "" {
		t.Errorf("serverInfo/instructions: %v", r)
	}
	if tools, ok := r["capabilities"].(map[string]any)["tools"].(map[string]any); !ok || len(tools) != 0 {
		t.Errorf("capabilities.tools 는 빈 객체: %v", r["capabilities"])
	}
	if msgs[2]["id"] != "abc-1" || len(msgs[2]["result"].(map[string]any)["tools"].([]any)) != 0 {
		t.Errorf("tools/list 빈 목록, 문자열 id 회신: %v", msgs[2])
	}
	if len(msgs[3]["result"].(map[string]any)) != 0 {
		t.Errorf("ping 빈 결과: %v", msgs[3])
	}
	if msgs[4]["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Errorf("모르는 요청 -32601: %v", msgs[4])
	}
}

func TestStubDefaultsAndEdges(t *testing.T) {
	msgs, _, _ := stubTalk(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`) // 줄바꿈 없는 마지막 줄
	if len(msgs) != 1 || msgs[0]["result"].(map[string]any)["protocolVersion"] != "2025-06-18" {
		t.Fatalf("protocolVersion 상수 폴백: %v", msgs)
	}
	// params 가 배열이거나 id 가 null·객체면 응답 없이 넘어간다.
	msgs, _, code := stubTalk(t, `{"id":1,"method":"initialize","params":[1]}`+"\n"+`{"id":null,"method":"ping"}`+"\n"+`{"id":{},"method":"ping"}`+"\n")
	if code != 0 || len(msgs) != 1 {
		t.Fatalf("params 배열은 폴백 응답, null/객체 id 는 무응답: %d %v", len(msgs), msgs)
	}
	// 긴 줄(1MiB)도 처리한다.
	long := `{"id":9,"method":"ping","params":{"x":"` + strings.Repeat("a", 1<<20) + `"}}` + "\n"
	if msgs, _, _ := stubTalk(t, long); len(msgs) != 1 {
		t.Fatalf("긴 줄: %d", len(msgs))
	}
	// 비 ASCII id 문자열은 이스케이프돼 나간다.
	msgs, raw, _ := stubTalk(t, `{"id":"한글","method":"ping"}`+"\n")
	if len(msgs) != 1 || msgs[0]["id"] != "한글" || !strings.Contains(raw, "\\ud55c") {
		t.Fatalf("비 ASCII 이스케이프: %s", raw)
	}
	// 바이트가 없는 입력은 응답 없이 exit 0.
	if msgs, _, code := stubTalk(t, ""); len(msgs) != 0 || code != 0 {
		t.Fatal("빈 입력")
	}
}

func TestEscapeNonASCII(t *testing.T) {
	got := string(escapeNonASCII([]byte(`{"a":"한😀x"}`)))
	if got != "{\"a\":\"\\ud55c\\ud83d\\ude00x\"}" {
		t.Fatalf("%s", got)
	}
}

func TestChildEnv(t *testing.T) {
	base := []string{"PATH=x", "baton_parent_pid=1", "BATON_LAUNCHED=0", "BATON_JUST_INSTALLED=1", "BATON_TOKEN=t"}
	got := childEnv(base, 42, false)
	want := []string{"PATH=x", "BATON_TOKEN=t", "BATON_LAUNCHED=1", "BATON_LAUNCHER_ABI=1", "BATON_PARENT_PID=42"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %v", got)
	}
	got = childEnv(base, 42, true)
	if got[len(got)-1] != "BATON_JUST_INSTALLED=1" {
		t.Fatalf("got %v", got)
	}
}

func TestConfigPrecedence(t *testing.T) {
	env := map[string]string{
		"CLAUDE_PLUGIN_OPTION_SERVER_URL": "https://opt:1/",
		"CLAUDE_PLUGIN_OPTION_CA_SHA256":  strings.ToUpper(hexA),
		"CLAUDE_PLUGIN_DATA":              "/plugin-data",
	}
	a := &app{getenv: func(k string) string { return env[k] }, execPath: filepath.Join("r", "libexec", "baton.exe")}
	c := a.config(launcherFlags{})
	if c.server != "https://opt:1" || c.caSHA != hexA || c.data != "/plugin-data" || c.root != "r" {
		t.Fatalf("옵션 env: %+v", c)
	}
	env["BATON_SERVER"], env["BATON_CA_SHA256"], env["BATON_DATA"] = "https://b:2", hexB, "/baton-data"
	c = a.config(launcherFlags{})
	if c.server != "https://b:2" || c.caSHA != hexB || c.data != "/baton-data" {
		t.Fatalf("BATON_* 가 우선: %+v", c)
	}
	c = a.config(launcherFlags{server: "https://f:3", data: "/fd", caSHA: hexA})
	if c.server != "https://f:3" || c.data != "/fd" || c.caSHA != hexA {
		t.Fatalf("인자가 최우선: %+v", c)
	}
	if c := (&app{getenv: func(string) string { return "" }}).config(launcherFlags{}); c.server != defaultServer {
		t.Fatalf("기본값: %+v", c)
	}
}

func TestParseLauncherFlags(t *testing.T) {
	f, err := parseLauncherFlags([]string{"--data", "D", "--server=S", "--ca-sha256", ""})
	if err != nil || f.data != "D" || f.server != "S" || f.caSHA != "" {
		t.Fatalf("%+v %v", f, err)
	}
	for _, bad := range [][]string{{"--nope"}, {"--data"}} {
		if _, err := parseLauncherFlags(bad); err == nil {
			t.Errorf("%v 는 오류", bad)
		}
	}
}

// findGo 는 go 실행 파일을 찾는다. 못 찾으면 시험을 실패시킨다(건너뛰면 의존성 검사가 조용히 사라진다).
func findGo(t *testing.T) string {
	t.Helper()
	var cands []string
	if r := runtime.GOROOT(); r != "" {
		cands = append(cands, filepath.Join(r, "bin", "go"))
	}
	if r := os.Getenv("GOROOT"); r != "" {
		cands = append(cands, filepath.Join(r, "bin", "go"))
	}
	if g := os.Getenv("GO"); g != "" {
		cands = append(cands, g)
	}
	if p, err := exec.LookPath("go"); err == nil {
		cands = append(cands, p)
	}
	for _, c := range cands {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	t.Fatalf("go 도구를 찾지 못함(GOROOT·GO·PATH 확인): %v", cands)
	return ""
}

// TestNoInternalDeps 는 런처가 저장소 내부 패키지와 외부 모듈을 가져오지 않음을 고정한다(10.4).
func TestNoInternalDeps(t *testing.T) {
	goBin := findGo(t)
	for _, goos := range []string{"windows", "linux"} {
		cmd := exec.Command(goBin, "list", "-deps", "-f", "{{.ImportPath}} {{.Standard}}", ".")
		cmd.Env = append(os.Environ(), "GOOS="+goos)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list(%s): %v", goos, err)
		}
		for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			f := strings.Fields(l)
			if len(f) != 2 {
				continue
			}
			if f[1] != "true" && f[0] != "baton/cmd/baton-launcher" {
				t.Errorf("%s: 표준 라이브러리가 아닌 의존성 %s", goos, f[0])
			}
		}
	}
}
