package hook

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"baton/internal/client"
	"baton/internal/fetch"
)

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func writeManifest(t *testing.T, root, hexsha string) {
	t.Helper()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	line := hexsha + "  " + fetch.ManifestName(runtime.GOOS, runtime.GOARCH) + "\n"
	if err := os.WriteFile(filepath.Join(root, "dist.sha256"), []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeVersion 은 root 에 plugin.json(version 만)을 쓴다.
func writeVersion(t *testing.T, root, ver string) {
	t.Helper()
	d := filepath.Join(root, ".claude-plugin")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "plugin.json"), []byte(`{"version":"`+ver+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestParentPIDEnv(t *testing.T) {
	for v, want := range map[string]int{"": 0, "x": 0, "-3": 0, "0": 0, "1234": 1234} {
		t.Setenv("BATON_PARENT_PID", v)
		if got, ok := envParentPID(); got != want || ok != (want != 0) {
			t.Errorf("%q: %d %v", v, got, ok)
		}
	}
}

// session-start: ca.pem 이 없으면 /dist/ca.pem 을 받아 지문을 대조하고 등록까지 진행한다.
func TestSessionStartRefetchesCA(t *testing.T) {
	var caBytes []byte
	var registers, caFetches atomic.Int32
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dist/ca.pem":
			caFetches.Add(1)
			w.Write(caBytes)
		case "/v1/sessions/register":
			registers.Add(1)
			w.Write([]byte(`{"name":"alice.mbp.api#1","session_key":"k1"}`))
		default:
			w.WriteHeader(404)
		}
	})
	caBytes, _ = os.ReadFile(cfg.CAPath)
	cfg.CASHA256 = sha(caBytes)
	os.Remove(cfg.CAPath)
	tp := eligibleEnv(t)
	t.Setenv("BATON_JUST_INSTALLED", "1")
	client.SetJoined(cfg.DataDir, "new-1")
	client.SetJoined(cfg.DataDir, "new-2")

	code, out, _ := runHook(t, "session-start", Input{SessionID: "new-1", CWD: t.TempDir(), Source: "resume", TranscriptPath: tp}, cfg)
	if code != 0 || caFetches.Load() != 1 || registers.Load() != 1 {
		t.Fatal(code, caFetches.Load(), registers.Load(), out)
	}
	var got struct {
		SystemMessage string         `json:"systemMessage"`
		HSO           map[string]any `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || !strings.Contains(got.SystemMessage, "설치 완료") || !strings.Contains(got.SystemMessage, "이 세션에서 /baton:join") || strings.Contains(got.SystemMessage, "/restart") || got.HSO["additionalContext"] == nil {
		t.Fatalf("합쳐진 출력이 아니다: %q %v", out, err)
	}
	if b, _ := os.ReadFile(cfg.CAPath); string(b) != string(caBytes) {
		t.Fatal("ca.pem 이 복구되지 않았다")
	}
	// 지문이 맞으면 다시 받지 않는다.
	runHook(t, "session-start", Input{SessionID: "new-2", CWD: t.TempDir(), Source: "resume", TranscriptPath: tp}, cfg)
	if caFetches.Load() != 1 {
		t.Fatal("지문이 맞는데 다시 받았다")
	}
}

func TestSessionStartCAMismatchStopsRegistration(t *testing.T) {
	var registers atomic.Int32
	var caBytes []byte
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dist/ca.pem":
			w.Write(caBytes)
		case "/v1/sessions/register":
			registers.Add(1)
			w.Write([]byte(`{"name":"n","session_key":"k"}`))
		}
	})
	caBytes, _ = os.ReadFile(cfg.CAPath)
	cfg.CASHA256 = strings.Repeat("0", 64) // 서버가 준 것과 다른 지문
	tp := eligibleEnv(t)
	code, out, _ := runHook(t, "session-start", Input{SessionID: "new-1", CWD: t.TempDir(), Source: "startup", TranscriptPath: tp}, cfg)
	if code != 0 || registers.Load() != 0 || !strings.Contains(out, "CA 지문 불일치") || strings.Contains(out, "hookSpecificOutput") {
		t.Fatal(code, registers.Load(), out)
	}
}

func TestSessionStartUsedAndGC(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })
	base := t.TempDir()
	root := filepath.Join(base, "1.0.0")
	sib := filepath.Join(base, "1.1.0")
	cur, kept, stale, fresh := sha([]byte("cur")), sha([]byte("kept")), sha([]byte("stale")), sha([]byte("fresh"))
	writeManifest(t, root, cur)
	writeManifest(t, sib, kept)
	cfg.RootDir = root
	vdir := filepath.Join(cfg.DataDir, "bin", "v")
	for _, s := range []string{cur, kept, stale, fresh} {
		os.MkdirAll(filepath.Join(vdir, s), 0o700)
		os.WriteFile(filepath.Join(vdir, s, ".used"), nil, 0o600)
	}
	old := 15 * 24 * time.Hour
	for _, s := range []string{cur, kept, stale} {
		ageFile(t, filepath.Join(vdir, s, ".used"), old)
	}
	touchUsedAndGC(cfg)
	if fi, _ := os.Stat(filepath.Join(vdir, cur, ".used")); time.Since(fi.ModTime()) > time.Minute {
		t.Fatal("현재 플랫폼 SHA 의 .used 가 갱신되지 않았다")
	}
	if _, err := os.Stat(filepath.Join(vdir, stale)); err == nil {
		t.Fatal("오래되고 매니페스트에 없는 버전이 남았다")
	}
	for _, s := range []string{kept, fresh, cur} {
		if _, err := os.Stat(filepath.Join(vdir, s)); err != nil {
			t.Fatalf("지우면 안 되는 %s", s[:8])
		}
	}
}

// 선반입: 형제 ROOT 둘 중 DATA 에 없는 SHA 만 받는다.
func TestPrefetchOnlyMissing(t *testing.T) {
	haveBody, needBody := []byte("have"), []byte("need")
	var got []string
	var mu atomic.Int32
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Add(1)
		got = append(got, r.URL.Path)
		w.Write(needBody)
	})
	base := t.TempDir()
	root, sibHave, sibNeed := filepath.Join(base, "1.0.0"), filepath.Join(base, "1.1.0"), filepath.Join(base, "1.2.0")
	writeManifest(t, root, sha([]byte("own")))
	writeManifest(t, sibHave, sha(haveBody))
	writeManifest(t, sibNeed, sha(needBody))
	for r, v := range map[string]string{root: "1.0.0", sibHave: "1.1.0", sibNeed: "1.2.0"} {
		writeVersion(t, r, v)
	}
	cfg.RootDir = root
	// own 과 have 는 이미 설치돼 있다.
	for _, b := range [][]byte{[]byte("own"), haveBody} {
		p := fetch.BinPath(cfg.DataDir, sha(b), runtime.GOOS)
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, b, 0o755)
	}
	prefetchOnce(t.Context(), cfg)
	if mu.Load() != 1 || len(got) != 1 || got[0] != "/dist/sha256/"+sha(needBody) {
		t.Fatalf("요청: %v", got)
	}
	if _, err := os.Stat(fetch.BinPath(cfg.DataDir, sha(needBody), runtime.GOOS)); err != nil {
		t.Fatal("받은 바이너리가 설치되지 않았다")
	}
	if _, err := os.Stat(filepath.Join(root, "bin")); err == nil {
		t.Fatal("ROOT 에 썼다")
	}
}

// DIST 8 불변식: hook wait 는 stdout 에 쓰지 않고, wake 가 아니면 2 로 끝나지 않으며, 선반입이 stdout·stderr 를 더럽히지 않는다.
func TestWaitPrefetchKeepsInvariants(t *testing.T) {
	body := []byte("prefetched")
	var fetched atomic.Int32
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/dist/sha256/"):
			fetched.Add(1)
			w.Write(body)
		case r.URL.Path == "/v1/wait":
			w.WriteHeader(401) // 토큰 회수 → 즉시 종료
		}
	})
	base := t.TempDir()
	root, sib := filepath.Join(base, "1.0.0"), filepath.Join(base, "1.1.0")
	writeManifest(t, root, sha([]byte("own")))
	writeManifest(t, sib, sha(body))
	writeVersion(t, root, "1.0.0")
	writeVersion(t, sib, "1.1.0")
	cfg.RootDir = root
	tp := eligibleEnv(t)
	oldEvery := prefetchEvery
	prefetchEvery = time.Hour
	defer func() { prefetchEvery = oldEvery }()

	// 401 로 곧 끝나는 wait 가 선반입 고루틴과 경합해도 출력·종료 코드가 불변이어야 한다.
	code, stdout, stderr := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "PostToolUse"}, cfg)
	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	// 오래 도는 wait(long-poll)에서는 선반입이 실제로 일어난다.
	var cfg2 client.Config
	hold := make(chan struct{})
	cfg2 = fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/dist/sha256/"):
			fetched.Add(1)
			w.Write(body)
		case r.URL.Path == "/v1/wait":
			<-hold
			w.WriteHeader(401)
		}
	})
	cfg2.RootDir = root
	done := make(chan [3]any, 1)
	go func() {
		c, o, e := runHook(t, "wait", Input{SessionID: sid, TranscriptPath: tp, HookEventName: "PostToolUse"}, cfg2)
		done <- [3]any{c, o, e}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for fetched.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if fetched.Load() == 0 {
		t.Fatal("선반입이 일어나지 않았다")
	}
	close(hold)
	r := <-done
	if r[0].(int) != 0 || r[1].(string) != "" || r[2].(string) != "" {
		t.Fatalf("%v", r)
	}
}

// DIST 8.3-6: wait 는 wake 가 아닌 어떤 경로에서도 2 로 끝나지 않는다.
func TestWaitNeverExits2Unprovoked(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) })
	tp := eligibleEnv(t)
	cases := map[string]struct {
		in  Input
		cfg client.Config
	}{
		"파싱 불가 입력":    {Input{unparsed: true}, cfg},
		"적격 아님":       {Input{SessionID: sid, TranscriptPath: "/nowhere"}, cfg},
		"토큰 없음":       {Input{SessionID: sid, TranscriptPath: tp}, func() client.Config { c := cfg; c.Token = ""; return c }()},
		"401 토큰 회수":   {Input{SessionID: sid, TranscriptPath: tp, HookEventName: "PostToolUse"}, cfg},
		"wake_mode 끔": {Input{SessionID: sid, TranscriptPath: tp}, func() client.Config { c := cfg; c.WakeMode = "off"; return c }()},
	}
	for name, c := range cases {
		code, stdout, stderr := runHook(t, "wait", c.in, c.cfg)
		if code != 0 || stdout != "" || stderr != "" {
			t.Errorf("%s: code=%d stdout=%q stderr=%q", name, code, stdout, stderr)
		}
	}
}

// 선반입은 현재보다 새 버전만 대상으로 하고, 비교 불가·같거나 낮은 버전은 건너뛴다.
func TestPrefetchOnlyNewerVersions(t *testing.T) {
	var got []string
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path)
		w.Write([]byte("x"))
	})
	base := t.TempDir()
	root := filepath.Join(base, "1.10.0")
	writeManifest(t, root, sha([]byte("own")))
	writeVersion(t, root, "1.10.0")
	cfg.RootDir = root
	sibs := map[string]string{"1.9.0": "1.9.0", "1.10.0-b": "1.10.0", "2.0.0": "2.0.0", "weird": "abc", "newer": "1.11.0"}
	for dir, ver := range sibs {
		r := filepath.Join(base, dir)
		writeManifest(t, r, sha([]byte("sib-"+dir)))
		writeVersion(t, r, ver)
	}
	noPJ := filepath.Join(base, "nopj")
	writeManifest(t, noPJ, sha([]byte("sib-nopj")))
	prefetchOnce(t.Context(), cfg)
	want := map[string]bool{"/dist/sha256/" + sha([]byte("sib-2.0.0")): true, "/dist/sha256/" + sha([]byte("sib-newer")): true}
	if len(got) != 2 || !want[got[0]] || !want[got[1]] {
		t.Fatalf("요청: %v", got)
	}
}

// 선반입은 DATA 타임스탬프 기준 1시간에 한 번이다.
func TestPrefetchOncePerHour(t *testing.T) {
	var n atomic.Int32
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { n.Add(1); w.Write([]byte("new")) })
	base := t.TempDir()
	root, sib := filepath.Join(base, "1.0.0"), filepath.Join(base, "1.1.0")
	writeManifest(t, root, sha([]byte("own")))
	writeManifest(t, sib, sha([]byte("new")))
	writeVersion(t, root, "1.0.0")
	writeVersion(t, sib, "1.1.0")
	cfg.RootDir = root
	prefetchOnce(t.Context(), cfg)
	if n.Load() != 1 {
		t.Fatalf("첫 실행 요청 %d", n.Load())
	}
	// 받은 바이너리를 지워도 1시간 안에는 다시 돌지 않는다.
	os.RemoveAll(filepath.Join(cfg.DataDir, "bin", "v"))
	prefetchOnce(t.Context(), cfg)
	if n.Load() != 1 {
		t.Fatalf("1시간 안에 다시 받았다: %d", n.Load())
	}
	ageFile(t, filepath.Join(cfg.DataDir, "bin", ".prefetch"), 61*time.Minute)
	prefetchOnce(t.Context(), cfg)
	if n.Load() != 2 {
		t.Fatalf("1시간 뒤에 다시 받지 않았다: %d", n.Load())
	}
}

// GC: 매니페스트 하나라도 파싱에 실패하면 아무것도 지우지 않는다.
func TestGCSkippedOnBrokenManifest(t *testing.T) {
	for _, broken := range []string{"sibling", "own"} {
		cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })
		base := t.TempDir()
		root, sib := filepath.Join(base, "1.0.0"), filepath.Join(base, "1.1.0")
		stale := sha([]byte("stale"))
		writeManifest(t, root, sha([]byte("cur")))
		writeManifest(t, sib, sha([]byte("kept")))
		bad := sib
		if broken == "own" {
			bad = root
		}
		os.WriteFile(filepath.Join(bad, "dist.sha256"), []byte("garbage\n"), 0o644)
		cfg.RootDir = root
		d := filepath.Join(cfg.DataDir, "bin", "v", stale)
		os.MkdirAll(d, 0o700)
		os.WriteFile(filepath.Join(d, ".used"), nil, 0o600)
		ageFile(t, filepath.Join(d, ".used"), 30*24*time.Hour)
		touchUsedAndGC(cfg)
		if _, err := os.Stat(d); err != nil {
			t.Fatalf("%s 매니페스트가 깨졌는데 지웠다", broken)
		}
	}
}

// ca_sha256 이 64자 hex 가 아니면 등록을 멈추고 안내한다.
func TestSessionStartCABadFormatStopsRegistration(t *testing.T) {
	var registers atomic.Int32
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/sessions/register" {
			registers.Add(1)
			w.Write([]byte(`{"name":"n","session_key":"k"}`))
		}
	})
	cfg.CASHA256 = "abc123" // 너무 짧다
	tp := eligibleEnv(t)
	code, out, _ := runHook(t, "session-start", Input{SessionID: "new-1", CWD: t.TempDir(), Source: "startup", TranscriptPath: tp}, cfg)
	if code != 0 || registers.Load() != 0 || !strings.Contains(out, "ca_sha256 형식 오류 — /plugin 에서 다시 입력") || strings.Contains(out, "hookSpecificOutput") {
		t.Fatal(code, registers.Load(), out)
	}
}

// 동시에 여럿이 불러도 선반입은 하나만 true 다.
func TestPrefetchDueRace(t *testing.T) {
	for round := 0; round < 50; round++ {
		d := t.TempDir()
		var n atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if prefetchDue(d) {
					n.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if n.Load() != 1 {
			t.Fatalf("round %d: true %d개", round, n.Load())
		}
		if prefetchDue(d) {
			t.Fatal("직후 다시 true")
		}
	}
}

// 1분 넘은 claim 이 남아 있어도 한 라운드의 승자는 정확히 하나다(낡은 claim 은 지우지 않고 다음 이름으로 넘어간다).
// 만에 하나 아무도 못 이겼다면 이어지는 호출이 이긴다.
func TestPrefetchDueStaleClaim(t *testing.T) {
	for round := 0; round < 300; round++ {
		d := t.TempDir()
		cl := prefetchClaimName(filepath.Join(d, "bin", ".prefetch"), 0, 0) // 타임스탬프가 없을 때의 첫 claim 이름
		os.MkdirAll(cl, 0o700)
		old := time.Now().Add(-2 * time.Minute)
		os.Chtimes(cl, old, old)
		var n atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if prefetchDue(d) {
					n.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if n.Load() > 1 {
			t.Fatalf("round %d: 승자 %d개", round, n.Load())
		}
		if again := prefetchDue(d); again != (n.Load() == 0) {
			t.Fatalf("round %d: 라운드 승자 %d개인데 이어진 호출=%v", round, n.Load(), again)
		}
		if prefetchDue(d) {
			t.Fatalf("round %d: 갱신 직후 다시 true", round)
		}
	}
}

// 형제 매니페스트가 비었으면(유효 줄 0) 지킬 것을 알 수 없으니 GC 하지 않는다.
func TestGCSkippedOnEmptySiblingManifest(t *testing.T) {
	cfg := client.Config{DataDir: t.TempDir()}
	base := t.TempDir()
	root, sib := filepath.Join(base, "1.0.0"), filepath.Join(base, "1.1.0")
	os.MkdirAll(root, 0o755)
	os.MkdirAll(sib, 0o755)
	os.WriteFile(filepath.Join(root, "dist.sha256"), []byte(strings.Repeat("1", 64)+"  baton-linux-amd64\n"), 0o644)
	os.WriteFile(filepath.Join(sib, "dist.sha256"), nil, 0o644)
	cfg.RootDir = root
	d := filepath.Join(cfg.DataDir, "bin", "v", strings.Repeat("2", 64))
	os.MkdirAll(d, 0o700)
	os.WriteFile(filepath.Join(d, ".used"), nil, 0o600)
	past := time.Now().Add(-30 * 24 * time.Hour)
	os.Chtimes(filepath.Join(d, ".used"), past, past)
	touchUsedAndGC(cfg)
	if _, err := os.Stat(d); err != nil {
		t.Fatal("빈 매니페스트인데 지웠다")
	}
}

// bridge 가 먼저 설치해 표식만 남은 경우(BATON_JUST_INSTALLED 없음): 첫 session-start 가 안내를 한 번 낸다.
func TestSessionStartJustInstalledMarker(t *testing.T) {
	cfg := fakeCfg(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) })
	t.Setenv("BATON_JUST_INSTALLED", "")
	marker := justInstalledPath(cfg.DataDir)
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	start := func(sid string) string {
		tp := eligibleEnv(t)
		_, out, _ := runHook(t, "session-start", Input{SessionID: sid, CWD: t.TempDir(), Source: "startup", TranscriptPath: tp}, cfg)
		return out
	}
	os.WriteFile(marker, nil, 0o600)
	if out := start("s-1"); !strings.Contains(out, "설치 완료") {
		t.Fatalf("표식이 있는데 안내가 없다: %q", out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("표식이 남았다")
	}
	if out := start("s-2"); strings.Contains(out, "설치 완료") {
		t.Fatalf("안내가 되풀이됐다: %q", out)
	}
	// 낡은 표식은 안내 없이 지운다.
	os.WriteFile(marker, nil, 0o600)
	ageFile(t, marker, 2*time.Hour)
	if out := start("s-3"); strings.Contains(out, "설치 완료") {
		t.Fatalf("낡은 표식으로 안내했다: %q", out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("낡은 표식이 남았다")
	}
	// 환경 변수 경로와 표식이 겹쳐도 안내는 한 번이고 표식은 소비된다.
	t.Setenv("BATON_JUST_INSTALLED", "1")
	os.WriteFile(marker, nil, 0o600)
	if out := start("s-4"); strings.Count(out, "설치 완료") != 1 {
		t.Fatalf("중복 안내: %q", out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("표식이 남았다")
	}
}
