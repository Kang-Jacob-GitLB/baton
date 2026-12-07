//go:build !windows

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 가짜 본 바이너리: 인자와 BATON_* env 를 찍고 FAKE_EXIT 로 종료한다.
const fakeBinary = "#!/bin/sh\n[ \"$1\" = version ] && exit 0\necho \"args=$*\"\nenv | grep '^BATON_' | sort\n[ -n \"$FAKE_ERR\" ] && echo \"$FAKE_ERR\" >&2\nexit ${FAKE_EXIT:-0}\n"

func sum(s string) string { return sha256Hex([]byte(s)) }

// dist 는 /dist 엔드포인트를 흉내 내는 TLS 시험 서버다.
type dist struct {
	*httptest.Server
	ca      []byte
	binSHA  string
	body    atomic.Value // []byte, 바이너리 경로의 응답 본문
	binHits atomic.Int32
	caHits  atomic.Int32
	status  atomic.Int32 // 0 이 아니면 바이너리 경로가 이 상태로 응답
}

func newDist(t *testing.T, bin string) *dist {
	t.Helper()
	d := &dist{binSHA: sum(bin)}
	d.body.Store([]byte(bin))
	d.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dist/ca.pem":
			d.caHits.Add(1)
			w.Write(d.ca)
		case "/dist/sha256/" + d.binSHA:
			d.binHits.Add(1)
			if st := int(d.status.Load()); st != 0 {
				w.WriteHeader(st)
				w.Write([]byte(`{"error":"not_found","message":"x"}`))
				return
			}
			time.Sleep(50 * time.Millisecond) // 동시 설치가 겹치게
			w.Write(d.body.Load().([]byte))
		default:
			w.WriteHeader(404)
			w.Write([]byte(`{"error":"not_found","message":"x"}`))
		}
	}))
	t.Cleanup(d.Close)
	d.ca = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: d.Certificate().Raw})
	return d
}

// rig 는 ROOT·DATA 와 env 를 갖춘 시험 환경이다.
type rig struct {
	t         *testing.T
	root      string
	data      string
	vars      map[string]string
	out, errb bytes.Buffer
	a         *app
	clock     time.Time
}

func newRig(t *testing.T, sha string) *rig {
	t.Helper()
	r := &rig{t: t, root: t.TempDir(), data: t.TempDir(), clock: time.Now(), vars: map[string]string{}}
	os.MkdirAll(filepath.Join(r.root, "libexec"), 0o755)
	os.WriteFile(filepath.Join(r.root, "dist.sha256"), []byte(sha+"  baton-windows-amd64.exe\n"), 0o644)
	r.vars["CLAUDE_PLUGIN_ROOT"] = r.root
	r.vars["CLAUDE_PLUGIN_DATA"] = r.data
	r.vars["PATH"] = os.Getenv("PATH")
	r.a = r.newApp()
	return r
}

func (r *rig) newApp() *app {
	a := &app{
		getenv: func(k string) string { return r.vars[k] },
		environ: func() []string {
			var e []string
			for k, v := range r.vars {
				e = append(e, k+"="+v)
			}
			return e
		},
		stdin:              strings.NewReader(""),
		stdout:             &r.out,
		stderr:             &r.errb,
		execPath:           filepath.Join(r.root, "libexec", "baton.exe"),
		now:                func() time.Time { return r.clock },
		poll:               10 * time.Millisecond,
		sessionStartBudget: 5 * time.Second,
		waitLockBudget:     300 * time.Millisecond,
		waitInstallBudget:  5 * time.Second,
		bridgeBudget:       5 * time.Second,
	}
	return a
}

func (r *rig) useServer(d *dist) {
	r.vars["BATON_SERVER"] = d.URL
	r.vars["BATON_CA_SHA256"] = sha256Hex(d.ca)
}

func (r *rig) run(args ...string) int {
	r.out.Reset()
	r.errb.Reset()
	return r.a.run(args)
}

func (r *rig) placeBinary(sha, body string) string {
	p := binaryPath(r.data, sha)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		r.t.Fatal(err)
	}
	return p
}

func (r *rig) batonEnv() map[string]string {
	m := map[string]string{}
	for _, l := range strings.Split(r.out.String(), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok && strings.HasPrefix(k, "BATON_") {
			m[k] = v
		}
	}
	return m
}

func TestFastPathExecAndEnv(t *testing.T) {
	sha := sum(fakeBinary)
	r := newRig(t, sha)
	r.placeBinary(sha, fakeBinary)
	r.vars["BATON_TOKEN"] = "tok"
	r.vars["BATON_JUST_INSTALLED"] = "1" // 상속된 값은 지워진다

	if code := r.run("hook", "prompt", "--x", "y"); code != 0 {
		t.Fatalf("code=%d err=%s", code, r.errb.String())
	}
	if !strings.Contains(r.out.String(), "args=hook prompt --x y") {
		t.Errorf("argv 가 그대로 넘어가야 함: %s", r.out.String())
	}
	got := r.batonEnv()
	want := map[string]string{
		"BATON_LAUNCHED":       "1",
		"BATON_LAUNCHER_ABI":   "1",
		"BATON_PARENT_PID":     strconv.Itoa(os.Getppid()),
		"BATON_TOKEN":          "tok",
		"BATON_JUST_INSTALLED": "", // 없어야 함
	}
	delete(want, "BATON_JUST_INSTALLED")
	if len(got) != len(want) {
		t.Errorf("자식 BATON_* env 가 정확히 같아야 함: got %v want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s=%q want %q", k, got[k], v)
		}
	}

	// 모르는 하위 명령도 본 바이너리에 그대로 넘긴다.
	if code := r.run("frobnicate", "a"); code != 0 || !strings.Contains(r.out.String(), "args=frobnicate a") {
		t.Errorf("모르는 명령 통과: %d %s", code, r.out.String())
	}
	// 훅이 아닌 명령(bridge)은 종료 코드 0·1·2 를 그대로 전달한다.
	for _, want := range []int{0, 1, 2} {
		r.vars["FAKE_EXIT"] = strconv.Itoa(want)
		if code := r.run("bridge"); code != want {
			t.Errorf("종료 코드 %d 가 %d 로 나옴", want, code)
		}
	}
}

func TestNoBinaryTable(t *testing.T) {
	r := newRig(t, hexA)
	for _, sub := range []string{"prompt", "pretool", "session-end"} {
		if code := r.run("hook", sub); code != 0 || r.out.Len() != 0 || r.errb.Len() != 0 {
			t.Errorf("hook %s: code=%d out=%q err=%q", sub, code, r.out.String(), r.errb.String())
		}
	}
	// 알 수 없는 hook: exit 0 + stderr 1줄. 그 밖: exit 1.
	if code := r.run("hook", "bogus"); code != 0 || strings.Count(r.errb.String(), "\n") != 1 || r.out.Len() != 0 {
		t.Errorf("hook bogus: %d %q", code, r.errb.String())
	}
	if code := r.run("bogus"); code != 1 || strings.Count(r.errb.String(), "\n") != 1 {
		t.Errorf("bogus: %d %q", code, r.errb.String())
	}
	if code := r.run(); code != 1 {
		t.Errorf("인자 없음: %d", code)
	}
	// bridge 는 스텁.
	r.a.stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}` + "\n")
	if code := r.run("bridge"); code != 0 || !strings.Contains(r.out.String(), `"baton-setup"`) {
		t.Errorf("bridge 스텁: %d %s", code, r.out.String())
	}
	// launcher version.
	if code := r.run("launcher", "version"); code != 0 || r.out.String() != "launcher=L5 abi=1\n" {
		t.Errorf("launcher version: %d %q", code, r.out.String())
	}
}

func TestSessionStartInstall(t *testing.T) {
	d := newDist(t, fakeBinary)
	r := newRig(t, d.binSHA)
	r.useServer(d)

	if code := r.run("hook", "session-start"); code != 0 {
		t.Fatalf("code=%d out=%s err=%s", code, r.out.String(), r.errb.String())
	}
	if got := r.batonEnv(); got["BATON_JUST_INSTALLED"] != "1" || got["BATON_LAUNCHED"] != "1" {
		t.Errorf("설치 직후 실행 env: %v", got)
	}
	if b, err := os.ReadFile(filepath.Join(r.data, "ca.pem")); err != nil || !bytes.Equal(b, d.ca) {
		t.Errorf("ca.pem 설치: %v", err)
	}
	if st, err := os.Stat(binaryPath(r.data, d.binSHA)); err != nil || st.Mode().Perm() != 0o755 {
		t.Errorf("바이너리 설치/권한: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.data, "bin", ".install.lock")); err == nil {
		t.Error("잠금이 남음")
	}
	if ms, _ := filepath.Glob(filepath.Join(r.data, "bin", ".tmp-*")); len(ms) != 0 {
		t.Errorf("임시 파일 잔여: %v", ms)
	}

	// 두 번째는 빠른 경로: 네트워크 없이 JUST_INSTALLED 없이.
	hits := d.binHits.Load() + d.caHits.Load()
	if code := r.run("hook", "session-start"); code != 0 {
		t.Fatal(code)
	}
	if got := r.batonEnv(); got["BATON_JUST_INSTALLED"] != "" {
		t.Errorf("재실행에는 JUST_INSTALLED 없음: %v", got)
	}
	if d.binHits.Load()+d.caHits.Load() != hits {
		t.Error("빠른 경로가 네트워크를 썼다")
	}
}

type failCase struct {
	name   string
	setup  func(t *testing.T, d *dist, r *rig)
	substr string // .bootstrap-error 에 들어갈 원인 문구 일부
}

func TestSessionStartFailures(t *testing.T) {
	cases := []failCase{
		{"바이너리 SHA 불일치", func(t *testing.T, d *dist, r *rig) { d.body.Store([]byte("tampered")) }, "SHA 불일치"},
		{"바이너리 404", func(t *testing.T, d *dist, r *rig) { d.status.Store(404) }, "404"},
		{"서버 429", func(t *testing.T, d *dist, r *rig) { d.status.Store(429) }, "429"},
		{"CA 지문 불일치", func(t *testing.T, d *dist, r *rig) { r.vars["BATON_CA_SHA256"] = hexA }, "지문이 설정값과 다름"},
		{"ca_sha256 미설정", func(t *testing.T, d *dist, r *rig) { delete(r.vars, "BATON_CA_SHA256") }, "ca_sha256"},
		{"http server_url", func(t *testing.T, d *dist, r *rig) { r.vars["BATON_SERVER"] = "http://127.0.0.1:1" }, "https://"},
		{"서버 불통", func(t *testing.T, d *dist, r *rig) { r.vars["BATON_SERVER"] = "https://127.0.0.1:1" }, "연결할 수 없음"},
		{"다른 CA 로 핀(TLS 실패)", func(t *testing.T, d *dist, r *rig) {
			other := otherCA(t)
			os.WriteFile(filepath.Join(r.data, "ca.pem"), other, 0o644)
			r.vars["BATON_CA_SHA256"] = sha256Hex(other)
		}, "TLS 검증 실패"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newDist(t, fakeBinary)
			r := newRig(t, d.binSHA)
			r.useServer(d)
			tc.setup(t, d, r)

			if code := r.run("hook", "session-start"); code != 0 {
				t.Fatalf("실패해도 exit 0: %d", code)
			}
			for _, c := range r.out.Bytes() {
				if c >= 0x80 {
					t.Fatalf("stdout 은 ASCII: %q", r.out.String())
				}
			}
			var msg struct {
				SystemMessage string `json:"systemMessage"`
			}
			if err := json.Unmarshal(bytes.TrimSpace(r.out.Bytes()), &msg); err != nil || !strings.HasPrefix(msg.SystemMessage, "baton: ") || !strings.Contains(msg.SystemMessage, "/baton:doctor") {
				t.Fatalf("systemMessage JSON 1줄이어야 함: %q %v", r.out.String(), err)
			}
			if !strings.Contains(msg.SystemMessage, tc.substr) {
				t.Errorf("원인 문구에 %q 가 있어야 함: %s", tc.substr, msg.SystemMessage)
			}
			if b, _ := os.ReadFile(errorFile(r.data)); !strings.Contains(string(b), tc.substr) || strings.Count(string(b), "\n") != 2 {
				t.Errorf(".bootstrap-error: %q", b)
			}
			if fileExists(binaryPath(r.data, d.binSHA)) {
				t.Error("실패했는데 바이너리가 설치됨")
			}
			if ms, _ := filepath.Glob(filepath.Join(r.data, "bin", ".tmp-*")); len(ms) != 0 {
				t.Errorf("임시 파일 잔여: %v", ms)
			}
			if _, err := os.Stat(lockDir(r.data)); err == nil {
				t.Error("잠금이 남음")
			}

			// 24시간 1회: 곧바로 다시 하면 조용하고, 25시간 뒤에는 다시 안내한다.
			r.run("hook", "session-start")
			if r.out.Len() != 0 {
				t.Errorf("24시간 안에는 조용해야 함: %q", r.out.String())
			}
			r.clock = r.clock.Add(25 * time.Hour)
			r.run("hook", "session-start")
			if r.out.Len() == 0 {
				t.Error("24시간 뒤에는 다시 안내해야 함")
			}
		})
	}
}

func TestSuccessClearsFailureFiles(t *testing.T) {
	d := newDist(t, fakeBinary)
	r := newRig(t, d.binSHA)
	r.useServer(d)
	d.status.Store(404)
	r.run("hook", "session-start")
	if !fileExists(errorFile(r.data)) || !fileExists(noticeFile(r.data)) {
		t.Fatal("실패 기록이 있어야 함")
	}
	d.status.Store(0)
	r.clock = r.clock.Add(6 * time.Minute) // session-start 쿨다운(5분)이 지난 뒤
	r.run("hook", "session-start")
	if fileExists(errorFile(r.data)) || fileExists(noticeFile(r.data)) {
		t.Error("성공하면 실패 기록을 지운다")
	}
}

func TestCARefetchOnMismatch(t *testing.T) {
	d := newDist(t, fakeBinary)
	r := newRig(t, d.binSHA)
	r.useServer(d)
	os.WriteFile(filepath.Join(r.data, "ca.pem"), []byte("stale"), 0o644)
	if code := r.run("hook", "session-start"); code != 0 || !fileExists(binaryPath(r.data, d.binSHA)) {
		t.Fatalf("code=%d out=%s", code, r.out.String())
	}
	if b, _ := os.ReadFile(filepath.Join(r.data, "ca.pem")); !bytes.Equal(b, d.ca) {
		t.Error("지문이 다른 ca.pem 은 다시 받아야 함")
	}
	if d.caHits.Load() != 1 {
		t.Errorf("ca 요청 수 %d", d.caHits.Load())
	}
}

func TestConcurrentInstallDownloadsOnce(t *testing.T) {
	d := newDist(t, fakeBinary)
	r := newRig(t, d.binSHA)
	r.useServer(d)
	var wg sync.WaitGroup
	codes := make([]int, 4)
	outs := make([]*bytes.Buffer, 4)
	for i := range codes {
		wg.Add(1)
		outs[i] = new(bytes.Buffer)
		go func() {
			defer wg.Done()
			a := r.newApp()
			a.stdout = outs[i]
			a.stderr = new(bytes.Buffer)
			codes[i] = a.run([]string{"hook", "session-start"})
		}()
	}
	wg.Wait()
	for i, c := range codes {
		if c != 0 || !strings.Contains(outs[i].String(), "BATON_JUST_INSTALLED=1") {
			t.Errorf("#%d code=%d out=%s", i, c, outs[i].String())
		}
	}
	if n := d.binHits.Load(); n != 1 {
		t.Errorf("바이너리 요청은 1회여야 함: %d", n)
	}
}

func deadPID(t *testing.T) int {
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Skip("true 를 실행할 수 없음")
	}
	return cmd.Process.Pid
}

func TestStaleLockReclaim(t *testing.T) {
	d := newDist(t, fakeBinary)
	for name, setup := range map[string]func(dir string){
		"죽은 pid": func(dir string) {
			os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(deadPID(t))+"\n"), 0o600)
		},
		"살아 있는 pid, epoch 180초 초과": func(dir string) {
			old := time.Now().Add(-5 * time.Minute).Unix()
			os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(os.Getpid())+" "+strconv.FormatInt(old, 10)+"\n"), 0o600)
		},
		"죽은 pid, pid 만 있는 옛 형식": func(dir string) {
			os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(deadPID(t))), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, d.binSHA)
			r.useServer(d)
			os.MkdirAll(lockDir(r.data), 0o700)
			setup(lockDir(r.data))
			r.clock = time.Now()
			if code := r.run("hook", "session-start"); code != 0 || !fileExists(binaryPath(r.data, d.binSHA)) {
				t.Fatalf("낡은 잠금을 회수해 설치해야 함: code=%d out=%s", code, r.out.String())
			}
		})
	}
}

func TestLiveLockTimesOut(t *testing.T) {
	d := newDist(t, fakeBinary)
	r := newRig(t, d.binSHA)
	r.useServer(d)
	r.a.sessionStartBudget = 200 * time.Millisecond
	os.MkdirAll(lockDir(r.data), 0o700)
	os.WriteFile(filepath.Join(lockDir(r.data), "pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	r.clock = time.Now()
	if code := r.run("hook", "session-start"); code != 0 || r.out.Len() != 0 {
		t.Fatalf("잠금 대기 시간 초과는 안내하지 않는다(DIST 9.3): code=%d out=%s", code, r.out.String())
	}
	if _, err := os.Stat(lockDir(r.data)); err != nil {
		t.Error("남의 살아 있는 잠금을 지우면 안 된다")
	}
	if fileExists(noticeFile(r.data)) {
		t.Error("잠금 대기 시간 초과는 24시간 안내 억제를 만들지 않는다")
	}
	if fileExists(errorFile(r.data)) {
		t.Error("잠금 대기 시간 초과는 .bootstrap-error 를 쓰지 않는다")
	}
	r.run("hook", "session-start")
	if r.out.Len() != 0 {
		t.Errorf("다음 session-start 에서도 조용해야 함: %q", r.out.String())
	}
	if d.binHits.Load() != 0 {
		t.Error("잠금 없이 받으면 안 된다")
	}
	// wait 쿨다운에도 걸리지 않는다: 잠금이 풀린 뒤 바로 설치를 시도한다.
	os.RemoveAll(lockDir(r.data))
	if code := r.run("hook", "wait"); code != 0 || d.binHits.Load() != 1 {
		t.Errorf("쿨다운 없이 설치해야 함: code=%d hits=%d", code, d.binHits.Load())
	}
}

func TestHookWait(t *testing.T) {
	d := newDist(t, fakeBinary)
	r := newRig(t, d.binSHA)
	r.useServer(d)
	r.vars["FAKE_EXIT"] = "2" // 본 바이너리가 WakeHint 와 함께 내는 2 는 그대로 전달
	r.vars["FAKE_ERR"] = wakeHint
	if code := r.run("hook", "wait"); code != 2 {
		t.Fatalf("code=%d err=%s", code, r.errb.String())
	}
	if got := r.batonEnv(); got["BATON_JUST_INSTALLED"] != "1" || got["BATON_LAUNCHED"] != "1" {
		t.Errorf("wait 가 직접 설치했으면 JUST_INSTALLED=1: %v", got)
	}
	// 이미 설치돼 있었으면 JUST_INSTALLED 는 없다.
	if code := r.run("hook", "wait"); code != 2 {
		t.Fatalf("code=%d err=%s", code, r.errb.String())
	}
	if got := r.batonEnv(); got["BATON_JUST_INSTALLED"] != "" {
		t.Errorf("설치돼 있던 경우 JUST_INSTALLED 없음: %v", got)
	}

	// 설치 실패 시 조용히 exit 0(런처가 스스로 2 를 만들지 않는다).
	r2 := newRig(t, d.binSHA)
	r2.useServer(d)
	d.status.Store(404)
	if code := r2.run("hook", "wait"); code != 0 || r2.out.Len() != 0 {
		t.Errorf("code=%d out=%q", code, r2.out.String())
	}
	if !fileExists(errorFile(r2.data)) {
		t.Error("실패 원인은 기록한다")
	}
	// 쿨다운: 직전 실패 5분 안에는 네트워크를 쓰지 않는다.
	hits := d.binHits.Load()
	if code := r2.run("hook", "wait"); code != 0 || d.binHits.Load() != hits {
		t.Errorf("쿨다운 중에는 요청이 없어야 함: code=%d hits=%d", code, d.binHits.Load()-hits)
	}
	// session-start 도 같은 설정이면 5분 쿨다운이다: 네트워크 없이 직전 원인으로 안내만 한다.
	r2.run("hook", "session-start")
	if d.binHits.Load() != hits {
		t.Errorf("session-start 쿨다운 중에는 요청이 없어야 함: %d", d.binHits.Load()-hits)
	}
	// 설정을 고쳤으면(ca_sha256 이 다르면) 쿨다운이 걸리지 않고 바로 다시 시도한다.
	if st := r2.a.cooldownError(r2.a.config(launcherFlags{})); st == nil {
		t.Error("같은 설정이면 cooldownError 가 있어야 함")
	}
	other := r2.a.config(launcherFlags{})
	other.caSHA = strings.Repeat("0", 64)
	if r2.a.cooldownError(other) != nil {
		t.Error("설정 키가 다르면 쿨다운이 아니어야 함")
	}
	// 5분이 지나면 wait 도 session-start 도 다시 시도한다.
	r2.clock = r2.clock.Add(6 * time.Minute)
	r2.run("hook", "wait")
	if d.binHits.Load() != hits+1 {
		t.Errorf("쿨다운 뒤에는 재시도: %d", d.binHits.Load()-hits)
	}
	r2.clock = r2.clock.Add(6 * time.Minute)
	r2.run("hook", "session-start")
	if d.binHits.Load() != hits+2 {
		t.Errorf("쿨다운 뒤 session-start 는 재시도: %d", d.binHits.Load()-hits)
	}
	// 잠금이 걸려 있으면 풀릴 때까지 기다렸다가 결과만 쓴다.
	d.status.Store(0)
	r3 := newRig(t, d.binSHA)
	r3.useServer(d)
	r3.a.waitLockBudget = 5 * time.Second
	os.MkdirAll(lockDir(r3.data), 0o700)
	os.WriteFile(filepath.Join(lockDir(r3.data), "pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	r3.clock = time.Now()
	before := d.binHits.Load()
	go func() {
		time.Sleep(100 * time.Millisecond)
		r3.placeBinary(d.binSHA, fakeBinary)
		os.RemoveAll(lockDir(r3.data))
	}()
	if code := r3.run("hook", "wait"); code != 0 || d.binHits.Load() != before {
		t.Errorf("잠금 해제 뒤 바로 실행해야 함: code=%d hits=%d", code, d.binHits.Load()-before)
	}
}

func TestLauncherCheckAndReinstall(t *testing.T) {
	d := newDist(t, fakeBinary)
	r := newRig(t, d.binSHA)
	r.useServer(d)

	if code := r.run("launcher", "check"); code != 1 || !strings.Contains(r.out.String(), "result=PROBLEM") {
		t.Fatalf("설치 전: %d %s", code, r.out.String())
	}
	r.run("hook", "session-start")
	if code := r.run("launcher", "check"); code != 0 || !strings.Contains(r.out.String(), "binary_sha=ok") || !strings.Contains(r.out.String(), "binary_exec=ok") {
		t.Fatalf("설치 후: %d %s", code, r.out.String())
	}
	for _, c := range r.out.Bytes() {
		if c >= 0x80 {
			t.Fatalf("check 출력은 ASCII: %q", r.out.String())
		}
	}
	// 인자가 env 를 덮어쓴다.
	if code := r.run("launcher", "check", "--data", t.TempDir()); code != 1 {
		t.Errorf("다른 DATA 는 문제: %d", code)
	}

	// 손상: 내용을 바꾸면 해시 불일치를 보고한다.
	p := binaryPath(r.data, d.binSHA)
	os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	if code := r.run("launcher", "check"); code != 1 || !strings.Contains(r.out.String(), "binary_sha=MISMATCH") {
		t.Fatalf("손상: %d %s", code, r.out.String())
	}

	// reinstall: 손상 파일을 bin/old 로 치우고 다시 받는다.
	hits := d.binHits.Load()
	os.Remove(justInstalledFile(r.data)) // 앞 단계 설치가 남긴 표식은 치운다
	if code := r.run("launcher", "reinstall"); code != 0 {
		t.Fatalf("reinstall: %d %s", code, r.out.String())
	}
	if d.binHits.Load() != hits+1 {
		t.Error("재설치는 다시 받아야 함")
	}
	if _, err := os.Stat(justInstalledFile(r.data)); err == nil {
		t.Error("수동 reinstall 은 '방금 설치' 표식을 남기면 안 된다")
	}
	if b, _ := os.ReadFile(p); string(b) != fakeBinary {
		t.Error("재설치 뒤 내용이 정상이어야 함")
	}
	if ms, _ := filepath.Glob(filepath.Join(r.data, "bin", "old", "baton-*.exe")); len(ms) != 1 {
		t.Errorf("rename-away 파일: %v", ms)
	}
	if code := r.run("launcher", "check"); code != 0 {
		t.Errorf("재설치 뒤 check: %d %s", code, r.out.String())
	}

	// 새 바이너리를 못 받으면(변조·불통) 옛것은 제자리에 남는다.
	d.body.Store([]byte("tampered"))
	if code := r.run("launcher", "reinstall"); code != 1 {
		t.Errorf("변조 reinstall: %d %s", code, r.out.String())
	}
	if b, _ := os.ReadFile(p); string(b) != fakeBinary {
		t.Error("재설치 실패 시 옛 바이너리가 제자리에 있어야 함")
	}
	d.body.Store([]byte(fakeBinary))
	// 옛것을 치울 곳(bin/old)을 만들 수 없을 때도 마찬가지.
	os.RemoveAll(filepath.Join(r.data, "bin", "old"))
	os.WriteFile(filepath.Join(r.data, "bin", "old"), []byte("x"), 0o600)
	if code := r.run("launcher", "reinstall"); code != 1 {
		t.Errorf("bin/old 불가 reinstall: %d %s", code, r.out.String())
	}
	if b, _ := os.ReadFile(p); string(b) != fakeBinary {
		t.Error("치우기 실패 시 옛 바이너리가 제자리에 있어야 함")
	}
	os.Remove(filepath.Join(r.data, "bin", "old"))

	// 서버가 없으면 reinstall 은 1.
	r.vars["BATON_SERVER"] = "https://127.0.0.1:1"
	if code := r.run("launcher", "reinstall"); code != 1 || !strings.Contains(r.out.String(), "result=FAILED") {
		t.Errorf("서버 불통 reinstall: %d %s", code, r.out.String())
	}
	if b, _ := os.ReadFile(p); string(b) != fakeBinary {
		t.Error("서버 불통 시 옛 바이너리가 제자리에 있어야 함")
	}
}

func TestTLS13Only(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	srv.TLS = &tls.Config{MaxVersion: tls.VersionTLS12}
	srv.StartTLS()
	defer srv.Close()
	c, _ := pinnedClientFromPEM(srv)
	if _, err := c.Get(srv.URL); err == nil {
		t.Fatal("TLS 1.2 서버에는 연결하지 않아야 함")
	}
}

func pinnedClientFromPEM(srv *httptest.Server) (*http.Client, error) {
	dir, _ := os.MkdirTemp("", "ca")
	p := filepath.Join(dir, "ca.pem")
	os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o644)
	defer os.RemoveAll(dir)
	return pinnedClient(p)
}

// otherCA 는 서버와 무관한 자체 서명 CA PEM 이다(httptest 서버들은 같은 인증서를 쓰므로 직접 만든다).
func otherCA(t *testing.T) []byte {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "other"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// hookJSON 은 훅 stdin 흉내다.
func hookJSON(sid string) string {
	return `{"session_id":"` + sid + `","hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"ls"}}`
}

const wantDeny = "baton: 본 바이너리가 없어 메시지 턴 가드를 확인할 수 없다. 사람이 메시지를 입력하면 풀린다. 사용자에게 알려라."

// assertPretool 은 hook pretool 의 결과가 deny 인지 조용한 통과인지 확인한다. 어느 쪽이든 exit 0 이다.
func (r *rig) assertPretool(label, stdin string, wantBlock bool) {
	r.t.Helper()
	r.a.stdin = strings.NewReader(stdin)
	code := r.run("hook", "pretool")
	if code != 0 {
		r.t.Fatalf("%s: exit 0 이어야 함: %d", label, code)
	}
	if !wantBlock {
		if r.out.Len() != 0 {
			r.t.Errorf("%s: 조용히 통과해야 함: %q", label, r.out.String())
		}
		return
	}
	for _, c := range r.out.Bytes() {
		if c >= 0x80 {
			r.t.Fatalf("%s: ASCII 가 아님: %q", label, r.out.String())
		}
	}
	var got struct {
		Raw map[string]string `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(r.out.Bytes()), &got); err != nil {
		r.t.Fatalf("%s: %v %q", label, err, r.out.String())
	}
	if got.Raw["hookEventName"] != "PreToolUse" || got.Raw["permissionDecision"] != "deny" || got.Raw["permissionDecisionReason"] != wantDeny {
		r.t.Errorf("%s: %v", label, got.Raw)
	}
}

func TestPretoolNoBinary(t *testing.T) {
	r := newRig(t, hexA)
	mt := filepath.Join(r.data, "mailturn")
	r.assertPretool("mailturn 없음", hookJSON("s1"), false)
	os.MkdirAll(mt, 0o700)
	r.assertPretool("mailturn 비어 있음", hookJSON("s1"), false)

	// 다른 세션의 mailturn 은 이 세션을 막지 않는다. 이 세션 것만 막는다.
	os.WriteFile(filepath.Join(mt, "other"), nil, 0o600)
	r.assertPretool("남의 mailturn", hookJSON("s1"), false)
	os.WriteFile(filepath.Join(mt, "s1"), nil, 0o600)
	r.assertPretool("이 세션 mailturn", hookJSON("s1"), true)
	r.assertPretool("남의 세션은 여전히 통과(other 는 있음)", hookJSON("s2"), false)

	// session_id 를 얻지 못하면 디렉터리에 항목이 있는지로 판단한다.
	for name, in := range map[string]string{
		"빈 stdin":       "",
		"JSON 아님":       "not json",
		"session_id 없음": `{"tool_name":"Bash"}`,
		"형식 오류 sid":     hookJSON("../x"),
		"sid 타입 오류":     `{"session_id":5}`,
		"다른 필드 타입 오류":   `{"session_id":"s2","cwd":5}`,
	} {
		r.assertPretool(name+"+항목 있음", in, true)
	}
	os.Remove(filepath.Join(mt, "s1"))
	os.Remove(filepath.Join(mt, "other"))
	r.assertPretool("빈 stdin+항목 없음", "", false)

	// 읽기 오류(NotExist 제외)는 deny: 디렉터리 자리에 파일이 있으면 ENOTDIR.
	os.RemoveAll(mt)
	os.WriteFile(mt, []byte("x"), 0o600)
	r.assertPretool("읽기 오류(sid 있음)", hookJSON("s1"), true)
	r.assertPretool("읽기 오류(sid 없음)", "", true)
}

func TestPromptNoBinaryClearsOwnMailturn(t *testing.T) {
	r := newRig(t, hexA)
	r.clock = time.Now()
	mt := filepath.Join(r.data, "mailturn")
	os.MkdirAll(mt, 0o700)
	os.MkdirAll(filepath.Join(r.data, "idle"), 0o700)
	prompt := func(sid, text string) {
		b, _ := json.Marshal(map[string]string{"session_id": sid, "prompt": text})
		r.a.stdin = bytes.NewReader(b)
		if code := r.run("hook", "prompt"); code != 0 || r.out.Len() != 0 {
			t.Fatalf("code=%d out=%q", code, r.out.String())
		}
	}
	put := func(sid string, age time.Duration) {
		p := filepath.Join(mt, sid)
		os.WriteFile(p, nil, 0o600)
		old := time.Now().Add(-age)
		os.Chtimes(p, old, old)
	}
	put("s1", time.Minute)
	put("s2", time.Minute)
	os.WriteFile(filepath.Join(r.data, "idle", "s1"), nil, 0o600)

	prompt("s1", "<task-notification>x")
	prompt("s1", "baton: 새 메시지가 도착했다. ...")
	prompt("s1", "baton: 새 메일이 도착했다. ...") // 하위 호환: 0.3.7 이하 문구
	if !fileExists(filepath.Join(mt, "s1")) {
		t.Fatal("사람 입력이 아니면 지우지 않는다")
	}
	prompt("s1", "안녕")
	if fileExists(filepath.Join(mt, "s1")) || fileExists(filepath.Join(r.data, "idle", "s1")) {
		t.Error("사람 입력은 이 세션의 mailturn·idle 을 지운다")
	}
	if !fileExists(filepath.Join(mt, "s2")) {
		t.Error("다른 세션의 mailturn 은 건드리지 않는다")
	}
	// 방금 만든 mailturn 은 유예(3초) 동안 유지한다.
	put("s3", 0)
	prompt("s3", "안녕")
	if !fileExists(filepath.Join(mt, "s3")) {
		t.Error("유예 안의 mailturn 은 유지")
	}
	// 해석 불가·잘못된 sid 는 아무것도 지우지 않는다.
	r.a.stdin = strings.NewReader("garbage")
	r.run("hook", "prompt")
	prompt("../s2", "안녕")
	if !fileExists(filepath.Join(mt, "s2")) {
		t.Error("잘못된 입력은 지우지 않는다")
	}
	// 풀린 뒤 pretool 은 통과한다.
	r.assertPretool("prompt 뒤", hookJSON("s1"), false)
}

// 본 바이너리가 있으나 시작하지 못하면 pretool 은 무바이너리 가드를 적용하고, stdin 은 소비되지 않은 채 자식에게 간다.
func TestPretoolStartFailureGuard(t *testing.T) {
	r := newRig(t, hexA)
	p := binaryPath(r.data, hexA)
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o644) // 실행 비트 없음 → 시작 불가
	mt := filepath.Join(r.data, "mailturn")
	os.MkdirAll(mt, 0o700)
	r.assertPretool("시작 실패, mailturn 없음", hookJSON("s1"), false)
	if r.errb.Len() == 0 {
		t.Error("시작 실패는 stderr 에 남긴다")
	}
	os.WriteFile(filepath.Join(mt, "s1"), nil, 0o600)
	r.assertPretool("시작 실패, 이 세션 mailturn", hookJSON("s1"), true)
	r.assertPretool("시작 실패, 남의 세션", hookJSON("s2"), false)
	r.assertPretool("시작 실패, 입력 해석 불가+항목", "bad", true)
	// wait 같은 다른 훅은 기존대로 조용히 0.
	if code := r.run("hook", "session-end"); code != 0 || r.out.Len() != 0 {
		t.Errorf("session-end: %d %q", code, r.out.String())
	}

	// 정상 실행이면 미리 읽어 둔 stdin 이 자식에게 그대로 간다.
	r2 := newRig(t, sum("#!/bin/sh\ncat\n"))
	r2.placeBinary(sum("#!/bin/sh\ncat\n"), "#!/bin/sh\ncat\n")
	in := hookJSON("s9")
	r2.a.stdin = strings.NewReader(in)
	if code := r2.run("hook", "pretool"); code != 0 || r2.out.String() != in {
		t.Errorf("자식이 stdin 을 받아야 함: %d %q", code, r2.out.String())
	}
}

// 설치에 실패하거나 잠금 대기 시간이 지나도 그 사이 바이너리가 생겼으면 실행한다(sh 와 같다).
func TestRetryResolveAfterInstallFailure(t *testing.T) {
	d := newDist(t, fakeBinary)
	for _, sub := range []string{"session-start", "wait"} {
		t.Run(sub, func(t *testing.T) {
			r := newRig(t, d.binSHA)
			r.useServer(d)
			r.a.sessionStartBudget = 200 * time.Millisecond
			r.a.waitInstallBudget = 200 * time.Millisecond
			r.a.waitLockBudget = 1 * time.Millisecond
			os.MkdirAll(lockDir(r.data), 0o700)
			os.WriteFile(filepath.Join(lockDir(r.data), "pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
			r.clock = time.Now()
			go func() {
				time.Sleep(80 * time.Millisecond)
				r.placeBinary(d.binSHA, fakeBinary) // 다른 세션이 설치를 마쳤다(잠금은 아직 남아 있다)
			}()
			if code := r.run("hook", sub); code != 0 {
				t.Fatalf("code=%d err=%s", code, r.errb.String())
			}
			if !strings.Contains(r.out.String(), "args=hook "+sub) {
				t.Fatalf("잠금 시간 초과 뒤 다시 확인해 본 바이너리를 실행해야 함: out=%q err=%q", r.out.String(), r.errb.String())
			}
			if strings.Contains(r.out.String(), "systemMessage") {
				t.Error("안내하지 않는다")
			}
			if sub == "session-start" && r.batonEnv()["BATON_JUST_INSTALLED"] != "1" {
				t.Error("session-start 는 설치 직후 첫 실행으로 본다(sh 와 같다)")
			}
			if sub == "wait" && r.batonEnv()["BATON_JUST_INSTALLED"] != "" {
				t.Error("wait 는 직접 설치하지 않았으면 JUST_INSTALLED 없음")
			}
		})
	}

}

// reclaim 이 낡은 잠금을 가져왔다가 관찰과 다른 주인임을 알고 되돌리지 못하면, 남의 잠금을 지우지 않고 남긴다.
func TestReclaimKeepsForeignLockWhenRestoreFails(t *testing.T) {
	r := newRig(t, hexA)
	dir := lockDir(r.data)
	os.MkdirAll(dir, 0o700)
	// 첫 확인과 rename 사이에 주인이 바뀐 틈(ABA)을 afterReclaimRename 으로 만든다:
	// rename 직후 tmp 안 pid 를 다른 주인으로 바꾸고, 되돌릴 자리(dir)를 파일로 막는다.
	tmpOwner := "111"
	os.WriteFile(filepath.Join(dir, "pid"), []byte(tmpOwner+"\n"), 0o600)
	r.a.afterReclaimRename = func(tmp string) {
		// rename 직후 hook: tmp 안 pid 를 다른 주인으로 바꾸고 dir 자리를 파일로 막는다.
		os.WriteFile(filepath.Join(tmp, "pid"), []byte("222\n"), 0o600)
		os.WriteFile(dir, []byte("block"), 0o600)
	}
	r.a.reclaim(dir, tmpOwner)
	ms, _ := filepath.Glob(dir + ".stale-*")
	if len(ms) != 1 {
		t.Fatalf("되돌리지 못한 남의 잠금은 지우지 않고 남겨야 함: %v", ms)
	}
	if b, _ := os.ReadFile(filepath.Join(ms[0], "pid")); strings.TrimSpace(string(b)) != "222" {
		t.Errorf("남은 잠금 내용: %q", b)
	}
}

func TestBridgeStartFailureFallsBackToStub(t *testing.T) {
	r := newRig(t, hexA)
	p := binaryPath(r.data, hexA)
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o644) // 실행 비트 없음 → 시작 불가
	r.a.stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}` + "\n")
	if code := r.run("bridge"); code != 0 || !strings.Contains(r.out.String(), `"baton-setup"`) {
		t.Fatalf("스텁 폴백: %d out=%s err=%s", code, r.out.String(), r.errb.String())
	}
	if b, _ := os.ReadFile(errorFile(r.data)); !strings.Contains(string(b), "실행할 수 없음") {
		t.Errorf(".bootstrap-error: %q", b)
	}
	// 훅 경로는 폴백 없이 기존대로 exit 0 + 출력 없음.
	if code := r.run("hook", "wait"); code != 0 || r.out.Len() != 0 {
		t.Errorf("hook wait: %d %q", code, r.out.String())
	}
}

func TestCASHAUppercaseAccepted(t *testing.T) {
	d := newDist(t, fakeBinary)
	r := newRig(t, d.binSHA)
	r.useServer(d)
	r.vars["BATON_CA_SHA256"] = " " + strings.ToUpper(sha256Hex(d.ca)) + "\n"
	if code := r.run("hook", "session-start"); code != 0 || !fileExists(binaryPath(r.data, d.binSHA)) {
		t.Fatalf("대문자·공백 지문도 정규화돼야 함: %d %s", code, r.out.String())
	}
	r.vars["BATON_CA_SHA256"] = strings.Repeat("g", 64)
	if _, e := r.a.prepare(r.a.config(launcherFlags{})); e == nil || e.code != "not_configured" {
		t.Errorf("64 hex 가 아니면 미설정 처리: %v", e)
	}
}

func TestLockABA(t *testing.T) {
	r := newRig(t, hexA)
	dir := lockDir(r.data)
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "pid"), []byte("999999\n"), 0o600)
	// 관찰한 주인(999999)과 지금 주인이 다르면 회수하지 않는다.
	r.a.reclaim(dir, "123")
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("주인이 바뀐 잠금은 회수하면 안 된다")
	}
	r.a.reclaim(dir, "999999")
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("관찰과 같으면 회수해야 함")
	}
	// 자기 해제도 pid 확인: 남의 새 잠금은 지우지 않는다.
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "pid"), []byte("42\n"), 0o600)
	releaseLock(dir, "7")
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("남의 잠금을 해제하면 안 된다")
	}
	releaseLock(dir, "42")
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("내 잠금은 해제해야 함")
	}
	// Stat 실패(잠금 없음)는 낡은 것이 아니다.
	if _, stale := r.a.lockStale(dir); stale {
		t.Error("없는 잠금은 stale 이 아니다")
	}
}

func TestFetchBinaryRenameFailureWithValidTarget(t *testing.T) {
	// target 이 이미 기대 SHA 의 파일이면 다른 설치가 먼저 끝낸 것이다(POSIX 에서는 rename 이 덮어써 성공한다).
	// Windows 의 rename 실패 경로는 미실측이므로 판정 헬퍼만 확인한다.
	p := filepath.Join(t.TempDir(), "baton.exe")
	os.WriteFile(p, []byte("body"), 0o755)
	if !fileHasSHA(p, sum("body")) || fileHasSHA(p, sum("other")) || fileHasSHA(p+"x", sum("body")) {
		t.Error("fileHasSHA 판정 오류")
	}
}

func TestDefaultBudgets(t *testing.T) {
	if got := newApp().sessionStartBudget; got != 18*time.Second {
		t.Errorf("session-start 설치 예산 %v", got)
	}
	// bridge 는 session-start 의 잠금 대기(18초)보다 짧아야 잠금을 쥔 채 실패해도 session-start 가 안내할 시간이 남는다.
	// 15초 + version 확인 5초 = 20초로 MCP 30초 제한 안이다.
	if a := newApp(); a.bridgeBudget != 15*time.Second || a.bridgeBudget >= a.sessionStartBudget || a.probeTimeout != 5*time.Second {
		t.Errorf("bridge 예산 %v, probe %v", a.bridgeBudget, a.probeTimeout)
	}
}

// 잠금 파일은 "pid epoch\n" 이다(sh 와 같다). 살아 있는 pid 는 epoch 가 최근이거나 없으면(옛 형식) 낡지 않다.
func TestLockFileFormatAndStaleness(t *testing.T) {
	r := newRig(t, hexA)
	rel, err := r.a.acquireLock(context.Background(), r.data)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(lockDir(r.data), "pid"))
	want := strconv.Itoa(os.Getpid()) + " " + strconv.FormatInt(r.clock.Unix(), 10) + "\n"
	if string(b) != want {
		t.Errorf("잠금 내용 %q, 기대 %q", b, want)
	}
	if _, stale := r.a.lockStale(lockDir(r.data)); stale {
		t.Error("방금 얻은 내 잠금은 낡지 않다")
	}
	rel()
	if fileExists(filepath.Join(lockDir(r.data), "pid")) {
		t.Error("해제하면 지워진다")
	}

	me := strconv.Itoa(os.Getpid())
	now := r.clock.Unix()
	dir := lockDir(r.data)
	os.MkdirAll(dir, 0o700)
	for name, c := range map[string]struct {
		content string
		stale   bool
	}{
		"pid 만, 살아 있음":       {me + "\n", false},
		"살아 있고 epoch 최근":     {me + " " + strconv.FormatInt(now-10, 10) + "\n", false},
		"살아 있고 epoch 179초 전": {me + " " + strconv.FormatInt(now-179, 10) + "\n", false},
		"살아 있고 epoch 181초 전": {me + " " + strconv.FormatInt(now-181, 10) + "\n", true},
		"죽은 pid, epoch 최근":   {strconv.Itoa(deadPID(t)) + " " + strconv.FormatInt(now, 10) + "\n", true},
		"깨진 내용, 막 만든 디렉터리":   {"junk\n", false},
		"pid 0":              {"0 " + strconv.FormatInt(now, 10) + "\n", false},
	} {
		os.WriteFile(filepath.Join(dir, "pid"), []byte(c.content), 0o600)
		if _, stale := r.a.lockStale(dir); stale != c.stale {
			t.Errorf("%s: stale=%v, 기대 %v", name, stale, c.stale)
		}
	}
	// 깨진 내용은 5초가 지나면 낡았다.
	r.clock = r.clock.Add(10 * time.Second)
	os.WriteFile(filepath.Join(dir, "pid"), []byte("junk\n"), 0o600)
	os.Chtimes(dir, r.clock.Add(-6*time.Second), r.clock.Add(-6*time.Second))
	if _, stale := r.a.lockStale(dir); !stale {
		t.Error("깨진 pid 파일이 5초 넘게 남으면 낡았다")
	}
}

// 본 바이너리를 시작하지 못하면 hook prompt 도 무바이너리 판단을 해 이 세션의 mailturn·idle 을 지운다.
// 런처 자신의 원인으로 hook 이 exit 2 를 내는 일은 없다.
func TestPromptStartFailure(t *testing.T) {
	r := newRig(t, hexA)
	p := binaryPath(r.data, hexA)
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o644) // 실행 비트 없음 → 시작 불가
	mt, idle := filepath.Join(r.data, "mailturn"), filepath.Join(r.data, "idle")
	os.MkdirAll(mt, 0o700)
	os.MkdirAll(idle, 0o700)
	put := func(sid string, age time.Duration) {
		for _, d := range []string{mt, idle} {
			f := filepath.Join(d, sid)
			os.WriteFile(f, nil, 0o600)
			os.Chtimes(f, r.clock.Add(-age), r.clock.Add(-age))
		}
	}
	prompt := func(sid, text string) int {
		b, _ := json.Marshal(map[string]string{"session_id": sid, "prompt": text})
		r.a.stdin = bytes.NewReader(b)
		return r.run("hook", "prompt")
	}
	put("s1", time.Minute)
	put("s2", time.Minute)
	if code := prompt("s1", "안녕"); code != 0 {
		t.Fatalf("code=%d", code)
	}
	if fileExists(filepath.Join(mt, "s1")) || fileExists(filepath.Join(idle, "s1")) {
		t.Error("시작 실패여도 사람 입력이면 이 세션의 mailturn·idle 을 지워야 함")
	}
	if !fileExists(filepath.Join(mt, "s2")) || !fileExists(filepath.Join(idle, "s2")) {
		t.Error("다른 세션 표식은 건드리지 않는다")
	}
	if r.errb.Len() == 0 {
		t.Error("시작 실패는 stderr 에 남긴다")
	}
	put("s3", time.Minute)
	if code := prompt("s3", "<task-notification>x"); code != 0 || !fileExists(filepath.Join(mt, "s3")) {
		t.Errorf("사람 입력이 아니면 지우지 않는다: %d", code)
	}
	put("s4", 0)
	prompt("s4", "안녕")
	if !fileExists(filepath.Join(mt, "s4")) {
		t.Error("방금 만든 mailturn 은 유예")
	}
	// 4MiB 를 넘는 입력도 런처 쪽 읽기는 4MiB 까지다. 해석 불가이면 아무것도 지우지 않고 0.
	r.a.stdin = strings.NewReader(strings.Repeat("x", maxHookInput+10))
	if code := r.run("hook", "prompt"); code != 0 {
		t.Errorf("해석 불가: %d", code)
	}

	// 정상 실행이면 미리 읽어 둔 stdin 이 자식에게 그대로 가고, 자식이 rc≠0 이면(2 포함) 무바이너리 prompt 로 대신 처리해 exit 0 이다.
	body := "#!/bin/sh\n[ \"$1\" = version ] && exit 0\ncat\nexit ${FAKE_EXIT:-0}\n"
	r2 := newRig(t, sum(body))
	r2.placeBinary(sum(body), body)
	in := hookJSON("s9")
	r2.a.stdin = strings.NewReader(in)
	if code := r2.run("hook", "prompt"); code != 0 || r2.out.String() != in {
		t.Errorf("자식이 stdin 을 받아야 함: %d %q", code, r2.out.String())
	}
	r2.vars["FAKE_EXIT"] = "2"
	r2.a.stdin = strings.NewReader(in)
	if code := r2.run("hook", "prompt"); code != 0 {
		t.Errorf("자식 rc 2 는 exit 0 으로 바뀌어야 함: %d", code)
	}
}

// reinstall 로 바꾼 새 바이너리가 version 으로 뜨지 않으면 옛 바이너리로 되돌리고, 다른 버전은 건드리지 않는다.
func TestReinstallRollbackOnVersionFailure(t *testing.T) {
	broken := "#!/bin/sh\nexit 1\n"
	d := newDist(t, broken)
	r := newRig(t, d.binSHA)
	r.useServer(d)
	const good = "#!/bin/sh\necho old\nexit 0\n"
	r.placeBinary(d.binSHA, good)
	other := r.placeBinary(hexB, "other-version")
	if code := r.run("launcher", "reinstall"); code != 1 || !strings.Contains(r.out.String(), "code=exec_failed") {
		t.Fatalf("reinstall: %d %s", code, r.out.String())
	}
	if b, _ := os.ReadFile(binaryPath(r.data, d.binSHA)); string(b) != good {
		t.Errorf("옛 바이너리로 원복해야 함: %q", b)
	}
	if b, _ := os.ReadFile(other); string(b) != "other-version" {
		t.Error("다른 버전 바이너리는 보존")
	}
	if fileExists(lockDir(r.data)) {
		t.Error("설치 잠금은 풀려 있어야 함")
	}

	// 처음 설치(옛것 없음)가 version 에 실패하면 깨진 파일을 남기지 않는다.
	r3 := newRig(t, d.binSHA)
	r3.useServer(d)
	if code := r3.run("launcher", "reinstall"); code != 1 {
		t.Fatalf("reinstall(처음): %d %s", code, r3.out.String())
	}
	if fileExists(binaryPath(r3.data, d.binSHA)) {
		t.Error("실행되지 않는 새 바이너리를 남기면 안 됨")
	}

	// 정상이면 교체되고 version 을 확인한다.
	d2 := newDist(t, fakeBinary)
	r2 := newRig(t, d2.binSHA)
	r2.useServer(d2)
	r2.placeBinary(d2.binSHA, good)
	if code := r2.run("launcher", "reinstall"); code != 0 {
		t.Fatalf("정상 reinstall: %d %s", code, r2.out.String())
	}
	if b, _ := os.ReadFile(binaryPath(r2.data, d2.binSHA)); string(b) != fakeBinary {
		t.Error("정상 reinstall 은 교체")
	}
}

// ca_sha256 은 ASCII 공백(" \t\r\n\v\f")만 자르고 소문자로 맞춘다. 유니코드 공백은 자르지 않는다.
func TestCASHANormalize(t *testing.T) {
	r := newRig(t, hexA)
	upper := strings.ToUpper(hexA)
	for name, in := range map[string]string{"공백": " " + upper + " ", "개행": upper + "\r\n", "탭·VT·FF": "\t\v" + upper + "\f"} {
		r.vars["BATON_CA_SHA256"] = in
		if c := r.a.config(launcherFlags{}); c.caSHA != hexA {
			t.Errorf("%s: %q", name, c.caSHA)
		}
	}
	r.vars["BATON_CA_SHA256"] = "\u00a0" + hexA
	if c := r.a.config(launcherFlags{}); isHex64(c.caSHA) {
		t.Errorf("NBSP 는 자르지 않아야 함: %q", c.caSHA)
	}
}

// 훅에서 exit 2 는 wait 의 WakeHint 깨움에만 허용한다(Go panic 의 exit 2 가 모델을 깨우거나 deny 로 읽히면 안 된다).
func TestHookChildExitCodes(t *testing.T) {
	// 출력 없이 FAKE_ERR 만 stderr 로 내고 FAKE_EXIT 로 끝나는 본 바이너리(stdout 이 섞이지 않게).
	const quiet = "#!/bin/sh\n[ \"$1\" = version ] && exit 0\n[ -n \"$FAKE_ERR\" ] && echo \"$FAKE_ERR\" >&2\nexit ${FAKE_EXIT:-0}\n"
	sha := sum(quiet)
	r := newRig(t, sha)
	r.placeBinary(sha, quiet)
	mt := filepath.Join(r.data, "mailturn")
	os.MkdirAll(mt, 0o700)

	// wait: rc 2 + WakeHint 만 그대로(stderr 재출력), 나머지는 stderr 한 줄 + exit 0.
	r.vars["FAKE_EXIT"] = "2"
	r.vars["FAKE_ERR"] = wakeHint
	if code := r.run("hook", "wait"); code != 2 || !strings.Contains(r.errb.String(), wakeHint) {
		t.Errorf("깨움은 2 + stderr: %d %q", code, r.errb.String())
	}
	r.vars["FAKE_ERR"] = "panic: boom"
	if code := r.run("hook", "wait"); code != 0 || strings.Contains(r.errb.String(), wakeHint) || r.errb.Len() == 0 {
		t.Errorf("panic 의 2 는 0: %d %q", code, r.errb.String())
	}
	r.vars["FAKE_EXIT"] = "2"
	delete(r.vars, "FAKE_ERR")
	if code := r.run("hook", "wait"); code != 0 {
		t.Errorf("힌트 없는 2 는 0: %d", code)
	}
	r.vars["FAKE_EXIT"] = "1"
	r.vars["FAKE_ERR"] = wakeHint
	if code := r.run("hook", "wait"); code != 0 {
		t.Errorf("힌트가 있어도 rc 1 은 0: %d", code)
	}

	// pretool: rc≠0(2 포함)이면 가드가 대신 판단한다. 이 세션 mailturn 이 있으면 deny, 없으면 통과. 항상 exit 0.
	delete(r.vars, "FAKE_ERR")
	for _, rc := range []string{"1", "2"} {
		r.vars["FAKE_EXIT"] = rc
		os.Remove(filepath.Join(mt, "s1"))
		r.assertPretool("pretool rc="+rc+" mailturn 없음", hookJSON("s1"), false)
		os.WriteFile(filepath.Join(mt, "s1"), nil, 0o600)
		r.assertPretool("pretool rc="+rc+" mailturn 있음", hookJSON("s1"), true)
	}

	// prompt: rc≠0 이면 무바이너리 prompt 가 사람 입력의 mailturn 을 지운다.
	for _, rc := range []string{"1", "2"} {
		r.vars["FAKE_EXIT"] = rc
		os.WriteFile(filepath.Join(mt, "s1"), nil, 0o600)
		old := time.Now().Add(-time.Minute)
		os.Chtimes(filepath.Join(mt, "s1"), old, old)
		r.clock = time.Now()
		r.a.stdin = strings.NewReader(`{"session_id":"s1","prompt":"hi"}`)
		if code := r.run("hook", "prompt"); code != 0 {
			t.Errorf("prompt rc=%s: exit %d", rc, code)
		}
		if fileExists(filepath.Join(mt, "s1")) {
			t.Errorf("prompt rc=%s: mailturn 이 지워져야 함", rc)
		}
	}

	// 그 밖의 훅: rc≠0 이면 stderr 한 줄 + exit 0.
	for _, sub := range []string{"session-end", "frob"} {
		r.vars["FAKE_EXIT"] = "2"
		if code := r.run("hook", sub); code != 0 || r.errb.Len() == 0 {
			t.Errorf("hook %s rc=2: %d %q", sub, code, r.errb.String())
		}
	}
}

// 대상 파일이 있어도 SHA 가 다르면(손상·변조) 다시 받는다.
func TestInstallRefetchesWhenTargetSHAMismatch(t *testing.T) {
	d := newDist(t, fakeBinary)
	r := newRig(t, d.binSHA)
	r.useServer(d)
	r.placeBinary(d.binSHA, "손상된 내용")
	sha, e := r.a.prepare(r.a.config(launcherFlags{}))
	if e != nil {
		t.Fatal(e)
	}
	installed, e := r.a.install(context.Background(), r.a.config(launcherFlags{}), sha, false, false)
	if e != nil || !installed || d.binHits.Load() != 1 {
		t.Fatalf("다시 받아야 함: installed=%v err=%v hits=%d", installed, e, d.binHits.Load())
	}
	if !fileHasSHA(binaryPath(r.data, sha), sha) {
		t.Error("올바른 내용으로 교체돼야 함")
	}
	// 같으면 받지 않는다.
	installed, e = r.a.install(context.Background(), r.a.config(launcherFlags{}), sha, false, false)
	if e != nil || installed || d.binHits.Load() != 1 {
		t.Errorf("SHA 가 같으면 그대로: installed=%v err=%v hits=%d", installed, e, d.binHits.Load())
	}
}

// 본 바이너리가 있어도 version 이 실패하면 bridge 는 스텁 MCP 로 응답한다(실행 전 확인).
func TestBridgeProbeFailureFallsBackToStub(t *testing.T) {
	const init = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}` + "\n"
	cases := map[string]string{
		"rc≠0":  "#!/bin/sh\n[ \"$1\" = version ] && exit 3\necho SHOULD-NOT-RUN\nexit 0\n",
		"시간 초과": "#!/bin/sh\n[ \"$1\" = version ] && exec sleep 5\necho SHOULD-NOT-RUN\nexit 0\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			sha := sum(body)
			r := newRig(t, sha)
			r.a.probeTimeout = 300 * time.Millisecond
			r.placeBinary(sha, body)
			r.a.stdin = strings.NewReader(init)
			start := time.Now()
			code := r.run("bridge")
			out := r.out.String()
			if code != 0 || !strings.Contains(out, `"baton-setup"`) || !strings.Contains(out, "launcher reinstall") || strings.Contains(out, "SHOULD-NOT-RUN") {
				t.Fatalf("스텁 폴백: %d out=%s err=%s", code, out, r.errb.String())
			}
			if time.Since(start) > 3*time.Second {
				t.Errorf("타임아웃이 지켜지지 않음: %v", time.Since(start))
			}
			if b, _ := os.ReadFile(errorFile(r.data)); !strings.Contains(string(b), "실행할 수 없음") {
				t.Errorf(".bootstrap-error: %q", b)
			}
		})
	}
	// 시작 실패 뒤 스텁도 같은 안내 문구를 쓴다(기존 TestBridgeStartFailureFallsBackToStub 확장).
	sha := sum("x")
	r := newRig(t, sha)
	p := r.placeBinary(sha, "#!/bin/sh\nexit 0\n")
	os.Chmod(p, 0o644)
	r.a.stdin = strings.NewReader(init)
	if code := r.run("bridge"); code != 0 || !strings.Contains(r.out.String(), "launcher reinstall") {
		t.Errorf("시작 실패 스텁 문구: %d %s", code, r.out.String())
	}
}

// session-start 는 본 바이너리가 있어도 version 이 실패하면 깨짐으로 보고 replace 설치한다.
func TestSessionStartRepairsBrokenBinary(t *testing.T) {
	d := newDist(t, fakeBinary)
	r := newRig(t, d.binSHA)
	r.useServer(d)
	r.a.probeTimeout = 500 * time.Millisecond
	target := r.placeBinary(d.binSHA, "#!/bin/sh\nexit 1\n") // 내용이 기대 SHA 와 달라 깨진 상태
	if code := r.run("hook", "session-start"); code != 0 {
		t.Fatalf("session-start: %d err=%s", code, r.errb.String())
	}
	if b, _ := os.ReadFile(target); string(b) != fakeBinary {
		t.Errorf("깨진 바이너리를 교체해야 함: %q", b)
	}
	if !strings.Contains(r.out.String(), "BATON_JUST_INSTALLED=1") {
		t.Errorf("복구 뒤 JUST_INSTALLED 로 실행해야 함: %s", r.out.String())
	}
	if d.binHits.Load() != 1 {
		t.Errorf("다운로드 %d회", d.binHits.Load())
	}

	// 정상 바이너리는 다시 받지 않는다.
	if code := r.run("hook", "session-start"); code != 0 || d.binHits.Load() != 1 {
		t.Errorf("정상이면 재설치 없음: %d hits=%d", code, d.binHits.Load())
	}

	// 복구에 실패하면(서버가 404) 깨진 바이너리를 실행하지 않고 기존 실패 안내 규칙을 따른다.
	broken := "#!/bin/sh\n[ \"$1\" = version ] && exit 1\necho SHOULD-NOT-RUN\n"
	d2 := newDist(t, fakeBinary)
	d2.status.Store(404)
	r2 := newRig(t, d2.binSHA)
	r2.useServer(d2)
	r2.a.probeTimeout = 500 * time.Millisecond
	t2 := r2.placeBinary(d2.binSHA, broken)
	if code := r2.run("hook", "session-start"); code != 0 {
		t.Fatalf("실패해도 exit 0: %d", code)
	}
	out := r2.out.String()
	if strings.Contains(out, "SHOULD-NOT-RUN") || !strings.Contains(out, "systemMessage") {
		t.Errorf("실패 안내만 내야 함: %s", out)
	}
	if b, _ := os.ReadFile(t2); string(b) != broken {
		t.Error("실패 시 기존 파일은 제자리")
	}
}

const bridgeInit = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}` + "\n"

// 본 바이너리 없이 뜬 bridge 는 스텁으로 굳지 않고 설치를 마친 뒤 본 바이너리 bridge 를 실행한다.
// stdout 에는 본 바이너리의 출력만 나간다(첫 줄부터).
func TestBridgeInstallsThenExecs(t *testing.T) {
	// stdin 첫 줄을 되돌리는 가짜 본 바이너리: 런처가 설치 중에 initialize 를 먹지 않았음을 대조한다.
	d := newDist(t, strings.Replace(fakeBinary, "exit ${FAKE_EXIT", "IFS= read -r l\necho \"stdin=$l\"\nexit ${FAKE_EXIT", 1))
	r := newRig(t, d.binSHA)
	r.useServer(d)
	r.a.probeTimeout = 5 * time.Second
	r.a.stdin = strings.NewReader(bridgeInit)
	if code := r.run("bridge"); code != 0 {
		t.Fatalf("code=%d out=%s err=%s", code, r.out.String(), r.errb.String())
	}
	out := r.out.String()
	if !strings.HasPrefix(out, "args=bridge\n") || strings.Contains(out, "baton-setup") {
		t.Errorf("본 바이너리 bridge 가 아님(첫 줄부터 본 바이너리 출력이어야 함): %q", out)
	}
	if want := "stdin=" + strings.TrimSuffix(bridgeInit, "\n") + "\n"; !strings.HasSuffix(out, want) {
		t.Errorf("본 바이너리가 initialize 첫 줄을 그대로 받지 못함(런처가 먹었다): %q", out)
	}
	if _, err := os.Stat(binaryPath(r.data, d.binSHA)); err != nil {
		t.Errorf("바이너리 미설치: %v", err)
	}
	if _, err := os.Stat(errorFile(r.data)); err == nil {
		t.Error("성공했는데 .bootstrap-error 가 있다")
	}
	if _, err := os.Stat(noticeFile(r.data)); err == nil {
		t.Error("bridge 는 안내 표식을 남기지 않는다")
	}
	if _, err := os.Stat(justInstalledFile(r.data)); err != nil {
		t.Errorf("설치했는데 '방금 설치' 표식이 없다: %v", err)
	}
}

// 다운로드 실패면 시간 안에 새 안내문의 스텁으로 응답하고 실패를 기록한다. 재시도(쿨다운 안)는 네트워크를 쓰지 않는다.
func TestBridgeDownloadFailureStubs(t *testing.T) {
	d := newDist(t, fakeBinary)
	d.status.Store(404)
	r := newRig(t, d.binSHA)
	r.useServer(d)
	r.a.probeTimeout = 5 * time.Second
	r.a.stdin = strings.NewReader(bridgeInit)
	start := time.Now()
	code := r.run("bridge")
	if code != 0 || !strings.HasPrefix(r.out.String(), `{"jsonrpc":"2.0"`) || !strings.Contains(r.out.String(), `"baton-setup"`) || !strings.Contains(stubInstructionsOf(t, r.out.String()), "아직 설치하지 못했다") {
		t.Fatalf("스텁 폴백: %d out=%s err=%s", code, r.out.String(), r.errb.String())
	}
	if time.Since(start) > 3*time.Second {
		t.Errorf("너무 오래 걸림: %v", time.Since(start))
	}
	if b, _ := os.ReadFile(errorFile(r.data)); len(b) == 0 {
		t.Error(".bootstrap-error 가 없다")
	}
	hits := d.binHits.Load()
	r.a.stdin = strings.NewReader(bridgeInit)
	r.run("bridge")
	if d.binHits.Load() != hits {
		t.Error("쿨다운 안인데 네트워크를 썼다")
	}
}

// 시간 제한: 멈추는 설치(잠금을 쥐고 안 놓는 보유자)에도 bridgeBudget 안에 스텁으로 응답한다.
func TestBridgeBudgetBoundsLockWait(t *testing.T) {
	d := newDist(t, fakeBinary)
	r := newRig(t, d.binSHA)
	r.useServer(d)
	r.a.bridgeBudget = 400 * time.Millisecond
	dir := lockDir(r.data)
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(os.Getpid())+" "+strconv.FormatInt(r.clock.Unix(), 10)+"\n"), 0o600)
	r.a.stdin = strings.NewReader(bridgeInit)
	start := time.Now()
	code := r.run("bridge")
	if code != 0 || !strings.Contains(r.out.String(), `"baton-setup"`) {
		t.Fatalf("스텁 폴백: %d out=%s", code, r.out.String())
	}
	if time.Since(start) > 3*time.Second {
		t.Errorf("예산을 넘김: %v", time.Since(start))
	}
	if d.binHits.Load() != 0 {
		t.Error("잠금이 있는데 받았다")
	}
}

// 동시 session-start 와 bridge 는 같은 잠금으로 한 번만 받고 둘 다 본 바이너리까지 간다.
func TestBridgeAndSessionStartShareLock(t *testing.T) {
	d := newDist(t, fakeBinary)
	r := newRig(t, d.binSHA)
	r.useServer(d)
	var wg sync.WaitGroup
	var bout, sout bytes.Buffer
	var bcode, scode int
	wg.Add(2)
	go func() {
		defer wg.Done()
		a := r.newApp()
		a.probeTimeout = 5 * time.Second
		a.stdin = strings.NewReader(bridgeInit)
		a.stdout, a.stderr = &bout, new(bytes.Buffer)
		bcode = a.run([]string{"bridge"})
	}()
	go func() {
		defer wg.Done()
		a := r.newApp()
		a.stdout, a.stderr = &sout, new(bytes.Buffer)
		scode = a.run([]string{"hook", "session-start"})
	}()
	wg.Wait()
	if bcode != 0 || !strings.HasPrefix(bout.String(), "args=bridge\n") {
		t.Errorf("bridge: %d %q", bcode, bout.String())
	}
	if scode != 0 || !strings.Contains(sout.String(), "BATON_JUST_INSTALLED=1") {
		t.Errorf("session-start: %d %q", scode, sout.String())
	}
	if n := d.binHits.Load(); n != 1 {
		t.Errorf("바이너리 요청은 1회여야 함: %d", n)
	}
}

// stubInstructionsOf 는 스텁의 initialize 응답 첫 줄에서 instructions 를 꺼낸다.
func stubInstructionsOf(t *testing.T, out string) string {
	t.Helper()
	var resp struct {
		Result struct {
			Instructions string `json:"instructions"`
		} `json:"result"`
	}
	line, _, _ := strings.Cut(out, "\n")
	if err := json.Unmarshal([]byte(line), &resp); err != nil {
		t.Fatalf("JSON-RPC 첫 줄이 아님: %q", out)
	}
	return resp.Result.Instructions
}

// M1: session-start 가 잠금 대기 시간 초과로 끝나도, 대기 중에 다른 설치(bridge 등)가 기록한 실패 원인이 있으면 그 원인으로 안내한다.
func TestSessionStartLockTimeoutAnnouncesNewError(t *testing.T) {
	d := newDist(t, fakeBinary)
	r := newRig(t, d.binSHA)
	r.useServer(d)
	r.a.sessionStartBudget = 400 * time.Millisecond
	os.MkdirAll(lockDir(r.data), 0o700)
	os.WriteFile(filepath.Join(lockDir(r.data), "pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	go func() {
		time.Sleep(100 * time.Millisecond)
		os.WriteFile(errorFile(r.data), []byte("서버가 바쁨(429)\n"), 0o600)
	}()
	if code := r.run("hook", "session-start"); code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(r.out.String(), `"systemMessage"`) || !strings.Contains(r.out.String(), `\ubc14\uc068`) {
		t.Errorf("새 실패 원인(.bootstrap-error)으로 안내해야 함: %q", r.out.String())
	}
	if !fileExists(noticeFile(r.data)) {
		t.Error("안내했으면 24시간 표식을 남긴다")
	}
	if _, err := os.Stat(lockDir(r.data)); err != nil {
		t.Error("남의 살아 있는 잠금을 지우면 안 된다")
	}
}

// 대기를 시작하기 전부터 있던 실패 기록은 새 원인이 아니다(다른 설치가 진행 중일 뿐이므로 조용하다).
func TestSessionStartLockTimeoutIgnoresOldError(t *testing.T) {
	d := newDist(t, fakeBinary)
	r := newRig(t, d.binSHA)
	r.useServer(d)
	r.a.sessionStartBudget = 200 * time.Millisecond
	os.MkdirAll(lockDir(r.data), 0o700)
	os.WriteFile(filepath.Join(lockDir(r.data), "pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	os.MkdirAll(filepath.Dir(errorFile(r.data)), 0o700)
	os.WriteFile(errorFile(r.data), []byte("옛 실패\n"), 0o600)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(errorFile(r.data), old, old)
	r.clock = time.Now()
	if code := r.run("hook", "session-start"); code != 0 || r.out.Len() != 0 {
		t.Fatalf("옛 실패 기록으로 안내하면 안 된다: code=%d out=%q", code, r.out.String())
	}
}

// M2: bridge 의 쿨다운은 30초다. 그보다 오래된 실패면(/mcp 재연결·재시도) 다시 시도한다.
func TestBridgeCooldownIs30Seconds(t *testing.T) {
	d := newDist(t, fakeBinary)
	d.status.Store(404)
	r := newRig(t, d.binSHA)
	r.useServer(d)
	os.MkdirAll(filepath.Dir(errorFile(r.data)), 0o700)
	os.WriteFile(errorFile(r.data), []byte("옛 실패\n"), 0o600)
	r.clock = time.Now()
	set := func(age time.Duration) {
		m := r.clock.Add(-age)
		os.Chtimes(errorFile(r.data), m, m)
	}
	bridge := func() {
		r.a.stdin = strings.NewReader(bridgeInit)
		r.run("bridge")
	}
	set(10 * time.Second)
	bridge()
	if d.binHits.Load() != 0 {
		t.Fatal("10초 전 실패는 쿨다운 안이다")
	}
	set(60 * time.Second)
	bridge()
	if d.binHits.Load() == 0 {
		t.Fatal("60초 전 실패는 쿨다운이 아니다(5분이 아니라 30초)")
	}
	// hook wait 의 쿨다운은 그대로 5분이다.
	hits := d.binHits.Load()
	set(60 * time.Second)
	r.run("hook", "wait")
	if d.binHits.Load() != hits {
		t.Error("hook wait 의 쿨다운은 5분이다")
	}
}

// M3: 시작 실패가 재시도 대상 오류인 동안은 2초까지 다시 시도하고, 그 밖의 오류는 곧장 돌려준다.
func TestRetrySharing(t *testing.T) {
	errShare := errors.New("sharing")
	errOther := errors.New("other")
	isRetry := func(err error) bool { return errors.Is(err, errShare) }
	var clock time.Time = time.Unix(1000, 0)
	now := func() time.Time { return clock }
	sleep := func(d time.Duration) { clock = clock.Add(d) }
	run := func(errs ...error) (int, error) {
		n := 0
		err := retrySharing(isRetry, now, sleep, 2*time.Second, func() error {
			n++
			if n <= len(errs) {
				return errs[n-1]
			}
			return nil
		})
		return n, err
	}
	if n, err := run(errShare, errShare, errShare); n != 4 || err != nil {
		t.Errorf("검사가 끝나면 성공해야 함: n=%d err=%v", n, err)
	}
	if n, err := run(errOther); n != 1 || err != errOther {
		t.Errorf("다른 오류는 재시도하지 않음: n=%d err=%v", n, err)
	}
	always := make([]error, 100)
	for i := range always {
		always[i] = errShare
	}
	n, err := run(always...)
	if !errors.Is(err, errShare) || n < 15 || n > 25 {
		t.Errorf("2초 동안 100ms 간격(약 21회) 재시도 뒤 포기: n=%d err=%v", n, err)
	}
}
