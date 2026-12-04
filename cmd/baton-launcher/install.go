package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 설치 절차(DIST.md 8.5)와 실패 기록·안내(9.3).

const (
	noticeEvery = 24 * time.Hour
	// waitCooldown: 직전 설치 실패 뒤 이 시간 안에는 hook wait 가 네트워크를 쓰지 않는다.
	// 대기자가 훅 실행마다 서버를 두드리지 않게 한다. session-start·launcher 명령은 무시한다.
	waitCooldown = 5 * time.Minute
	// bridgeCooldown: bridge 의 쿨다운은 짧다. 스텁이 권하는 /mcp 재연결·재시도가 막히지 않게 이 시간보다 오래된 실패면 다시 시도한다.
	bridgeCooldown = 30 * time.Second
)

func notConfigured(msg string) *installError {
	return &installError{"not_configured", msg}
}

// prepare 는 설치에 필요한 입력을 검증하고 기대 SHA 를 돌려준다(8.5-1).
func (a *app) prepare(cfg config) (string, *installError) {
	if cfg.data == "" {
		return "", notConfigured("DATA 경로를 알 수 없음(CLAUDE_PLUGIN_DATA) → 플러그인 재설치")
	}
	if cfg.caSHA == "" || !isHex64(cfg.caSHA) {
		return "", notConfigured("ca_sha256 미설정 또는 형식 오류 → /plugin 설정 후 재시작")
	}
	if !validServer(cfg.server) {
		return "", notConfigured("server_url 이 https:// 로 시작하지 않음 → /plugin 설정 후 재시작")
	}
	sha, err := manifestSHA(cfg.root)
	if err != nil {
		return "", &installError{"manifest", "dist.sha256 를 읽을 수 없음 → 플러그인 재설치"}
	}
	return sha, nil
}

// install 은 잠금 아래에서 ca.pem 과 본 바이너리를 갖춘다. 이미 갖춰져 있으면 아무것도 받지 않는다.
// cleanup 이 true 면 지난 재설치가 남긴 파일을 최선 노력으로 지운다(8.4).
// replace 가 true 면 있는 바이너리도 새로 받아 검증한 뒤에만 옛것을 bin/old/ 로 치우고 바꾼다.
// 이 호출이 실제로 바이너리를 놓았으면 installed 가 true 다.
func (a *app) install(ctx context.Context, cfg config, sha string, cleanup, replace bool) (installed bool, _ *installError) {
	return a.installMark(ctx, cfg, sha, cleanup, replace, true)
}

// installMark 는 install 이고, mark 가 true 일 때만 '방금 설치' 표식을 남긴다.
// 수동 reinstall 은 사용자가 직접 한 일이라 다음 session-start 가 안내를 내지 않도록 표식을 쓰지 않는다(sh 부트스트랩의 STAGE 와 같다).
func (a *app) installMark(ctx context.Context, cfg config, sha string, cleanup, replace, mark bool) (installed bool, _ *installError) {
	release, err := a.acquireLock(ctx, cfg.data)
	if err != nil {
		if errors.Is(err, errLockTimeout) {
			return false, &installError{"lock_timeout", "다른 세션이 설치 중이라 기다리다 시간 초과 → 잠시 뒤 재시도"}
		}
		return false, &installError{"fs", "설치 잠금을 만들 수 없음: " + err.Error()}
	}
	defer release()
	if cleanup {
		cleanupOld(cfg.data)
	}
	target := binaryPath(cfg.data, sha)
	if !replace && fileExists(target) && fileHasSHA(target, sha) {
		return false, nil // 보유자가 끝난 뒤 결과만 확인(8.5-3). 내용이 기대 SHA 와 다르면 다시 받는다.
	}
	if e := a.ensureCA(ctx, cfg); e != nil {
		return false, e
	}
	if e := a.fetchBinary(ctx, cfg, sha, target, replace); e != nil {
		return false, e
	}
	if mark {
		_ = os.WriteFile(justInstalledFile(cfg.data), nil, 0o600) // 다음 session-start 가 설치 완료 안내를 한 번 낸다.
	}
	return true, nil
}

// ensureCA 는 DATA/ca.pem 이 없거나 지문이 다르면 인증서 검증 없이 받아 지문을 대조한 뒤 rename 한다(8.5-4).
func (a *app) ensureCA(ctx context.Context, cfg config) *installError {
	caPath := filepath.Join(cfg.data, "ca.pem")
	if b, err := os.ReadFile(caPath); err == nil && sha256Hex(b) == cfg.caSHA {
		return nil
	}
	var buf bytes.Buffer
	if e := get(ctx, insecureClient(), cfg.server+"/dist/ca.pem", maxCA, &buf); e != nil {
		return e
	}
	got := sha256Hex(buf.Bytes())
	if got != cfg.caSHA {
		return &installError{"ca_mismatch", fmt.Sprintf("서버가 준 ca.pem 지문이 설정값과 다름(받은 값 앞 12자 %s) → 중간자 가능, 진행 안 함, 관리자에게 확인", got[:12])}
	}
	tmp, err := os.CreateTemp(cfg.data, ".tmp-ca-")
	if err != nil {
		return &installError{"fs", "ca.pem 을 쓸 수 없음: " + err.Error()}
	}
	_, werr := tmp.Write(buf.Bytes())
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(tmp.Name())
		return &installError{"fs", "ca.pem 을 쓸 수 없음: " + err.Error()}
	}
	_ = os.Chmod(tmp.Name(), 0o644)
	if err := os.Rename(tmp.Name(), caPath); err != nil {
		os.Remove(tmp.Name())
		return &installError{"fs", "ca.pem 을 둘 수 없음: " + err.Error()}
	}
	return nil
}

// fetchBinary 는 핀 TLS 로 받아 SHA 를 검증한 뒤에만 내용 주소 경로로 rename 한다(8.5-5).
// replace 이면 검증을 마친 다음에야 옛 바이너리를 bin/old/ 로 치우고, 새것을 못 놓으면 옛것을 되돌린다.
func (a *app) fetchBinary(ctx context.Context, cfg config, sha, target string, replace bool) *installError {
	client, err := pinnedClient(filepath.Join(cfg.data, "ca.pem"))
	if err != nil {
		return &installError{"fs", "ca.pem 을 읽을 수 없음: " + err.Error()}
	}
	tmp, err := os.CreateTemp(filepath.Join(cfg.data, "bin"), ".tmp-")
	if err != nil {
		return &installError{"fs", "임시 파일을 만들 수 없음: " + err.Error()}
	}
	h := sha256.New()
	e := get(ctx, client, cfg.server+"/dist/sha256/"+sha, maxBinary, io.MultiWriter(tmp, h))
	cerr := tmp.Close()
	if e == nil && cerr != nil {
		e = &installError{"fs", "임시 파일을 닫을 수 없음: " + cerr.Error()}
	}
	if e == nil && hex.EncodeToString(h.Sum(nil)) != sha {
		e = &installError{"sha_mismatch", "받은 바이너리 SHA 불일치 → 설치 안 함"}
	}
	if e != nil {
		os.Remove(tmp.Name())
		return e
	}
	_ = os.Chmod(tmp.Name(), 0o755)
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		os.Remove(tmp.Name())
		return &installError{"fs", "설치 디렉터리를 만들 수 없음: " + err.Error()}
	}
	var away string // 치워 둔 옛 바이너리
	if replace && fileExists(target) {
		oldDir := filepath.Join(cfg.data, "bin", "old")
		away = filepath.Join(oldDir, "baton-"+a.now().Format("20060102T150405.000000000")+".exe")
		if err := os.MkdirAll(oldDir, 0o700); err != nil {
			os.Remove(tmp.Name())
			return &installError{"fs", "bin/old 를 만들 수 없음: " + err.Error()}
		}
		if err := os.Rename(target, away); err != nil {
			os.Remove(tmp.Name())
			return &installError{"rename", "옛 바이너리를 치울 수 없음(실행 중일 수 있음): " + err.Error()}
		}
	}
	if err := os.Rename(tmp.Name(), target); err != nil {
		os.Remove(tmp.Name())
		// 다른 설치가 같은 내용을 먼저 놓았다면 성공이다(내용 주소 경로라 같은 SHA 면 같은 파일).
		if away == "" && fileHasSHA(target, sha) {
			return nil
		}
		if away != "" {
			_ = os.Rename(away, target)
		}
		return &installError{"fs", "바이너리를 둘 수 없음: " + err.Error()}
	}
	// 교체한 새 바이너리가 실제로 뜨는지 확인한다. 안 뜨면 옛것으로 되돌린다(설치 잠금 안이다).
	if replace {
		if _, err := a.probeVersion(target); err != nil {
			_ = os.Remove(target)
			if away != "" {
				_ = os.Rename(away, target)
			}
			return &installError{"exec_failed", "재설치한 본 바이너리가 실행되지 않아 옛 바이너리로 되돌림: " + err.Error()}
		}
	}
	return nil
}

// fileHasSHA 는 파일을 읽어 SHA-256 이 기대값과 같은지 본다.
func fileHasSHA(path, sha string) bool {
	b, err := os.ReadFile(path)
	return err == nil && sha256Hex(b) == sha
}

// cleanupOld 는 재설치 때 rename-away 된 파일(bin/old/*, bin.old-*)과 오래된 임시 파일을 최선 노력으로 지운다.
func cleanupOld(data string) {
	if ents, err := os.ReadDir(filepath.Join(data, "bin", "old")); err == nil {
		for _, e := range ents {
			os.RemoveAll(filepath.Join(data, "bin", "old", e.Name()))
		}
	}
	if ms, _ := filepath.Glob(filepath.Join(data, "bin.old-*")); len(ms) > 0 {
		for _, m := range ms {
			os.RemoveAll(m)
		}
	}
	if ms, _ := filepath.Glob(filepath.Join(data, "bin", ".tmp-*")); len(ms) > 0 {
		for _, m := range ms {
			if st, err := os.Stat(m); err == nil && time.Since(st.ModTime()) > time.Hour {
				os.Remove(m)
			}
		}
	}
}

// sessionStartCooldown: 같은 설정으로 직전 설치가 이 시간 안에 실패했으면 session-start 가 네트워크를 쓰지 않는다(wait 와 같은 5분).
// 설정(server_url·ca_sha256)을 고쳤으면 키가 달라 바로 다시 시도한다.
const sessionStartCooldown = 5 * time.Minute

// configKey 는 쿨다운이 같은 설정에 대한 것인지 가리는 키다. sh 의 cfg_key 와 같다.
func configKey(cfg config) string { return cfg.server + "|" + cfg.caSHA }

// cooldownError 는 같은 설정의 직전 실패가 쿨다운 안이면 그 원인을 돌려준다.
func (a *app) cooldownError(cfg config) *installError {
	if cfg.data == "" {
		return nil
	}
	st, err := os.Stat(errorFile(cfg.data))
	if err != nil || a.now().Sub(st.ModTime()) >= sessionStartCooldown {
		return nil
	}
	b, err := os.ReadFile(errorFile(cfg.data))
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) == "" || lines[1] != configKey(cfg) {
		return nil
	}
	return &installError{"cooldown", strings.TrimSpace(lines[0])}
}

func errorFile(data string) string { return filepath.Join(data, "bin", ".bootstrap-error") }
func justInstalledFile(data string) string {
	return filepath.Join(data, "bin", ".just-installed")
}
func noticeFile(data string) string { return filepath.Join(data, "bin", ".bootstrap-notice") }

// recordFailure 는 원인 한 줄을 .bootstrap-error 에 쓴다(doctor 용).
func (a *app) recordFailure(cfg config, e *installError) {
	if cfg.data == "" || e.code == "lock_timeout" {
		return // 다른 세션이 설치 중일 뿐 실패가 아니다(wait 쿨다운에도 걸리지 않게 기록하지 않는다)
	}
	if os.MkdirAll(filepath.Join(cfg.data, "bin"), 0o700) == nil {
		_ = os.WriteFile(errorFile(cfg.data), []byte(e.msg+"\n"+configKey(cfg)+"\n"), 0o600)
	}
}

func (a *app) clearFailure(cfg config) {
	if cfg.data == "" {
		return
	}
	os.Remove(errorFile(cfg.data))
	os.Remove(noticeFile(cfg.data))
}

// announce 는 session-start 의 실패 안내다. 24시간에 한 번만 systemMessage 1줄을 낸다(9.3).
func (a *app) announce(cfg config, e *installError) {
	if cfg.data != "" {
		if st, err := os.Stat(noticeFile(cfg.data)); err == nil && a.now().Sub(st.ModTime()) < noticeEvery {
			return
		}
	}
	if e.code == "lock_timeout" {
		return // 다른 세션이 설치 중일 뿐 실패가 아니다. 안내하지 않는다(DIST 9.3)
	}
	msg := strings.TrimSpace(e.msg)
	a.stdout.Write(append(asciiJSON(map[string]string{"systemMessage": "baton: " + msg + ". /baton:doctor"}), '\n'))
	if cfg.data != "" {
		_ = os.WriteFile(noticeFile(cfg.data), nil, 0o600)
		_ = os.Chtimes(noticeFile(cfg.data), a.now(), a.now())
	}
}

// hookSessionStart 는 설치(예산 18초) 뒤 BATON_JUST_INSTALLED=1 로 본 바이너리를 실행한다.
// broken 이면 바이너리가 있어도 실행되지 않는 것이므로 replace 로 다시 설치한다.
// 실패하면 종료 코드 0, 안내는 24시간 1회다.
func (a *app) hookSessionStart(cfg config, args []string, broken bool) int {
	const sub = "hook session-start"
	began := a.now()
	if e := a.cooldownError(cfg); e != nil {
		a.announce(cfg, e)
		return 0
	}
	sha, e := a.prepare(cfg)
	if e == nil {
		ctx, cancel := context.WithTimeout(context.Background(), a.sessionStartBudget)
		defer cancel()
		_, e = a.install(ctx, cfg, sha, true, broken)
	}
	if e != nil {
		a.recordFailure(cfg, e)
		// 잠금 대기 시간 초과 등으로 실패했어도 그 사이 다른 세션이 설치했을 수 있다. 다시 확인해 있으면 실행한다.
		// 깨짐 상태에서는 실제로 뜨는 경우에만 그렇게 본다.
		if path, _ := a.expectedBinary(cfg); path != "" && fileExists(path) && (!broken || a.probeOK(path)) {
			return a.execBinary(cfg, sub, path, args, true)
		}
		// 잠금 대기가 시간 초과로 끝났어도 기다리는 동안 잠금을 쥔 설치(bridge 등)가 실패해 새 원인을 남겼으면 그것으로 안내한다.
		if e.code == "lock_timeout" {
			if prior := a.errorSince(cfg, began); prior != nil {
				e = prior
			}
		}
		a.announce(cfg, e)
		return 0
	}
	a.clearFailure(cfg)
	return a.execBinary(cfg, sub, binaryPath(cfg.data, sha), args, true)
}

// errorSince 는 since 이후에 기록된 .bootstrap-error 의 원인을 돌려준다. 없으면 nil 이다.
func (a *app) errorSince(cfg config, since time.Time) *installError {
	if cfg.data == "" {
		return nil
	}
	st, err := os.Stat(errorFile(cfg.data))
	if err != nil || st.ModTime().Before(since.Add(-time.Second)) { // 파일 시각 해상도 여유 1초
		return nil
	}
	b, err := os.ReadFile(errorFile(cfg.data))
	msg, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n") // 둘째 줄은 쿨다운용 설정 키다
	if err != nil || msg == "" {
		return nil
	}
	return &installError{"prior_failure", msg}
}

// hookWait 는 설치 잠금이 풀리기를 기다리고(최대 60초), 그래도 없으면 스스로 설치한 뒤(예산 120초) 실행한다.
// 종료 코드 2 는 본 바이너리가 낼 때만 전달하고 런처는 스스로 만들지 않는다(8.3-6).
func (a *app) hookWait(cfg config, args []string) int {
	const sub = "hook wait"
	if cfg.data == "" {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), a.waitLockBudget)
	a.waitUnlocked(ctx, cfg.data)
	cancel()
	if path, _ := a.expectedBinary(cfg); path != "" && fileExists(path) {
		return a.execBinary(cfg, sub, path, args, false)
	}
	if st, err := os.Stat(errorFile(cfg.data)); err == nil && a.now().Sub(st.ModTime()) < waitCooldown {
		return 0
	}
	var installed bool
	sha, e := a.prepare(cfg)
	if e == nil {
		ctx, cancel := context.WithTimeout(context.Background(), a.waitInstallBudget)
		defer cancel()
		installed, e = a.install(ctx, cfg, sha, false, false)
	}
	if e != nil {
		a.recordFailure(cfg, e)
		// 실패(잠금 시간 초과 포함)여도 그 사이 다른 세션이 설치했을 수 있다. 다시 확인해 있으면 실행한다.
		if path, _ := a.expectedBinary(cfg); path != "" && fileExists(path) {
			return a.execBinary(cfg, sub, path, args, false)
		}
		return 0
	}
	a.clearFailure(cfg)
	return a.execBinary(cfg, sub, binaryPath(cfg.data, sha), args, installed)
}

// probeOK 는 본 바이너리의 `version` 확인이 통과하는지 본다.
func (a *app) probeOK(path string) bool {
	_, err := a.probe(path, a.probeTimeout)
	return err == nil
}

// bridgeBootstrap 은 본 바이너리가 없을 때의 bridge 다. 곧장 스텁으로 뜨면 설치가 끝나도 도구가 붙지 않으므로,
// MCP 시작 시간 안(bridgeBudget)에서 설치를 마치게 한다: SessionStart 훅이 받는 중이면 같은 잠금으로 기다리고, 아니면 직접 받는다.
// 설치 중 출력은 하지 않는다 — stdout 은 MCP 채널이고 실패 원인은 .bootstrap-error 에 남는다.
// 설치 후 본 바이너리가 실제로 뜨면 그것을 실행하고, 아니면(실패·시간 초과·실행 불가) 스텁으로 응답한다.
func (a *app) bridgeBootstrap(cfg config, args []string) int {
	if cfg.data != "" {
		ctx, cancel := context.WithTimeout(context.Background(), a.bridgeBudget)
		defer cancel()
		a.waitUnlocked(ctx, cfg.data)
		// 잠금 대기 뒤에 쿨다운을 본다: 기다리는 동안 훅이 성공했으면 아래 재확인에서 잡히고, 실패했으면 직후라 쿨다운이 걸린다.
		cooling := false
		if path, _ := a.expectedBinary(cfg); path == "" || !fileExists(path) {
			if st, err := os.Stat(errorFile(cfg.data)); err == nil && a.now().Sub(st.ModTime()) < bridgeCooldown {
				cooling = true
			}
		}
		if !cooling && ctx.Err() == nil {
			if sha, e := a.prepare(cfg); e == nil {
				if _, e = a.install(ctx, cfg, sha, false, false); e == nil {
					a.clearFailure(cfg)
				} else {
					a.recordFailure(cfg, e)
				}
			} else {
				a.recordFailure(cfg, e)
			}
		}
	}
	if path, _ := a.expectedBinary(cfg); path != "" && fileExists(path) {
		if _, err := a.probe(path, a.probeTimeout); err != nil {
			return a.bridgeBroken(cfg, err)
		}
		return a.execBinary(cfg, "bridge", path, args, false)
	}
	return runStub(a.stdin, a.stdout)
}
