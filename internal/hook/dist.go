package hook

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"baton/internal/client"
	"baton/internal/fetch"
)

// 테스트에서 줄일 수 있도록 변수로 둔다.
var (
	prefetchEvery = time.Hour           // 선반입 주기(DIST 8.2)
	usedEvery     = time.Hour           // .used 갱신 주기
	usedKeep      = 14 * 24 * time.Hour // 이보다 오래 안 쓴 버전은 GC 대상
)

// justInstalledStale 보다 오래된 '방금 설치' 표식은 안내 없이 지운다.
const justInstalledStale = time.Hour

// justInstalledPath 는 런처(sh·Go)가 설치에 성공했을 때 남기는 표식이다. 첫 /restart 에서 bridge 가 먼저 설치하면
// session-start 는 BATON_JUST_INSTALLED 없이 빠른 경로로 들어오므로, 이 표식으로 설치 완료 안내를 한 번 낸다.
func justInstalledPath(dataDir string) string {
	return filepath.Join(dataDir, "bin", ".just-installed")
}

// consumeJustInstalled 는 표식을 지우고, 그것이 최근(justInstalledStale 이내)이었으면 true 를 돌려준다.
// 지우기에 성공한 하나만 true 를 받으므로 세션이 겹쳐도 안내는 한 번이다.
func consumeJustInstalled(dataDir string) bool {
	p := justInstalledPath(dataDir)
	fi, err := os.Stat(p)
	if err != nil {
		return false
	}
	if os.Remove(p) != nil {
		return false
	}
	return time.Since(fi.ModTime()) < justInstalledStale
}

// claimStale 은 prefetchDue 의 claim 디렉터리가 이보다 오래되면 남은 것으로 본다.
const claimStale = time.Minute

const (
	msgJustInstalled = "baton 설치 완료. 메시지를 받으려면 이 세션에서 /baton:join 으로 등록하라. (메시지 도구가 안 보이면 /mcp 에서 plugin:baton:mail 재연결)"
	msgCABadFormat   = "baton: ca_sha256 형식 오류 — /plugin 에서 다시 입력"
	msgCAMismatch    = "baton: CA 지문 불일치 → 서버가 준 ca.pem 이 설정한 ca_sha256 과 다르다. 중간자 가능성이 있어 등록하지 않는다. 관리자에게 확인하라."
)

// checkCA 는 DATA 의 ca.pem 이 ca_sha256 과 같은지 확인하고, 다르거나 없으면 /dist/ca.pem 을 다시 받아 교체한다(DIST 7.4-1).
// ca_sha256 이 설정되지 않았으면 대조하지 않는다(값은 LoadConfig 가 client.NormalizeSHA 로 정규화해 둔다).
// 값이 64자 hex 가 아니면 형식 오류, 지문이 끝내 맞지 않으면 불일치다. 둘 다 등록을 멈추라는 뜻으로 사용자에게 보일 메시지를 돌려준다.
// 정상이거나 서버 불통 같은 다른 실패는 빈 문자열이다(이어지는 등록이 fail-open 으로 처리한다).
func checkCA(ctx context.Context, cfg client.Config) (msg string) {
	if cfg.CASHA256 == "" || cfg.CAPath == "" || cfg.DataDir == "" {
		return ""
	}
	if !fetch.ValidSHA(cfg.CASHA256) {
		return msgCABadFormat
	}
	if _, err := client.TLSConfig(cfg.CAPath, cfg.CASHA256); err == nil {
		return ""
	}
	f := fetch.Fetcher{Server: cfg.ServerURL, DataDir: cfg.DataDir, CAPath: cfg.CAPath}
	if err := f.FetchCA(ctx, cfg.CASHA256); errors.Is(err, client.ErrCAMismatch) {
		return msgCAMismatch
	}
	return ""
}

// manifestSHAs 는 root 의 매니페스트에서 모든 플랫폼의 SHA 집합을 읽는다. 읽거나 파싱하지 못하면 ok=false.
func manifestSHAs(root string) (shas map[string]bool, ok bool) {
	f, err := os.Open(filepath.Join(root, "dist.sha256"))
	if err != nil {
		return nil, false
	}
	defer f.Close()
	m, err := fetch.ParseManifest(f)
	if err != nil || len(m) == 0 { // 유효 줄이 없는 매니페스트(잘렸거나 비었다)는 무엇을 지킬지 알 수 없다.
		return nil, false
	}
	out := map[string]bool{}
	for _, sha := range m {
		out[sha] = true
	}
	return out, true
}

// pluginVersion 은 root/.claude-plugin/plugin.json 의 version 을 숫자 조각 목록으로 읽는다("v" 접두는 허용).
// 숫자와 점으로만 이뤄지지 않았거나 읽지 못하면 ok=false(비교 불가).
func pluginVersion(root string) (v []int, ok bool) {
	b, err := os.ReadFile(filepath.Join(root, ".claude-plugin", "plugin.json"))
	if err != nil {
		return nil, false
	}
	var pj struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(b, &pj) != nil {
		return nil, false
	}
	for _, part := range strings.Split(strings.TrimPrefix(pj.Version, "v"), ".") {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return nil, false
		}
		v = append(v, n)
	}
	return v, len(v) > 0
}

// versionNewer 는 a 가 b 보다 새 버전인지 본다(모자란 조각은 0).
func versionNewer(a, b []int) bool {
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return x > y
		}
	}
	return false
}

// siblingRoots 는 root 의 부모 디렉터리 아래 매니페스트가 있는 형제 버전 디렉터리(root 자신 제외)를 돌려준다.
func siblingRoots(root string) []string {
	ms, _ := filepath.Glob(filepath.Join(filepath.Dir(filepath.Clean(root)), "*", "dist.sha256"))
	var out []string
	for _, m := range ms {
		if d := filepath.Dir(m); d != filepath.Clean(root) {
			out = append(out, d)
		}
	}
	return out
}

// touchUsedAndGC 는 자기 ROOT 매니페스트의 현재 플랫폼 SHA 에 대해 `.used` 를 갱신하고(usedEvery 단위),
// usedKeep 넘게 안 쓰였고 어떤 ROOT 매니페스트에도 없는 `bin/v/<sha>` 를 최선 노력으로 지운다(DIST 7.4-3).
func touchUsedAndGC(cfg client.Config) {
	if cfg.RootDir == "" || cfg.DataDir == "" {
		return
	}
	vdir := filepath.Join(cfg.DataDir, "bin", "v")
	if sha, err := fetch.ManifestSHA(cfg.RootDir, runtime.GOOS, runtime.GOARCH); err == nil {
		d := filepath.Join(vdir, sha)
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			used := filepath.Join(d, ".used")
			if ufi, err := os.Stat(used); err != nil || time.Since(ufi.ModTime()) >= usedEvery {
				_ = os.WriteFile(used, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600)
			}
		}
	}
	ents, err := os.ReadDir(vdir)
	if err != nil {
		return
	}
	// 매니페스트 하나라도 읽거나 파싱하지 못하면 무엇을 지켜야 하는지 모르니 지우지 않는다.
	keep, ok := manifestSHAs(cfg.RootDir)
	if !ok {
		return
	}
	for _, r := range siblingRoots(cfg.RootDir) {
		shas, ok := manifestSHAs(r)
		if !ok {
			return
		}
		for sha := range shas {
			keep[sha] = true
		}
	}
	for _, e := range ents {
		sha := e.Name()
		if !e.IsDir() || !fetch.ValidSHA(sha) || keep[sha] {
			continue
		}
		last := filepath.Join(vdir, sha, ".used")
		fi, err := os.Stat(last)
		if err != nil {
			if fi, err = os.Stat(filepath.Join(vdir, sha)); err != nil {
				continue
			}
		}
		if time.Since(fi.ModTime()) > usedKeep {
			_ = os.RemoveAll(filepath.Join(vdir, sha)) // 실행 중이면 실패하며 무시한다.
		}
	}
}

// claimTries 는 prefetchDue 가 낡은 claim 을 건너뛰며 시도하는 이름의 수다.
const claimTries = 8

// prefetchClaimName 은 타임스탬프 상태(gen)와 시도 번호로 claim 디렉터리 이름을 만든다.
func prefetchClaimName(stamp string, gen int64, try int) string {
	if try == 0 {
		return fmt.Sprintf("%s.claim.%d", stamp, gen)
	}
	return fmt.Sprintf("%s.claim.%d.r%d", stamp, gen, try)
}

// prefetchDue 는 DATA 의 타임스탬프 파일 mtime 으로 마지막 선반입 후 prefetchEvery 가 지났는지 보고, 지났으면 파일을 갱신한다.
// 세션이 여러 개여도 DATA 를 같이 쓰므로 1시간에 한 번만 돈다(DIST 8.2).
// 승자는 claim 디렉터리를 mkdir 로 얻은 하나뿐이다. claim 이름에 본 타임스탬프의 mtime(gen)을 넣어, 이름 하나는 한 번만 얻을 수 있게 한다.
// 이미 있는 claim 이 1분 넘게 낡았으면(죽은 승자) 지우지 않고 다음 번호 이름으로 넘어간다: 지우면 낡음 판정 뒤에 다른 프로세스가
// 새로 잡은 claim 을 치워 승자가 둘이 될 수 있다. 새 claim 이 fresh 하면 누군가 하는 중이니 양보한다.
// 얻은 뒤 타임스탬프를 다시 봐서, 앞선 승자가 이미 갱신하고 놓은 뒤에 온 프로세스도 거른다. 승자는 갱신 뒤 claim 들을 치운다.
func prefetchDue(dataDir string) bool {
	stamp := filepath.Join(dataDir, "bin", ".prefetch")
	var gen int64 // 타임스탬프가 없으면 0
	fresh := func() bool {
		fi, err := os.Stat(stamp)
		if err != nil {
			return false
		}
		gen = fi.ModTime().UnixNano()
		return time.Since(fi.ModTime()) < prefetchEvery
	}
	if fresh() || os.MkdirAll(filepath.Dir(stamp), 0o700) != nil {
		return false
	}
	claim := ""
	for try := 0; try < claimTries; try++ {
		c := prefetchClaimName(stamp, gen, try)
		if err := os.Mkdir(c, 0o700); err == nil {
			claim = c
			break
		}
		fi, err := os.Stat(c)
		if err != nil || time.Since(fi.ModTime()) <= claimStale {
			return false // 누군가 하는 중이거나 상태를 알 수 없다
		}
	}
	if claim == "" {
		return false
	}
	defer func() {
		old, _ := filepath.Glob(stamp + ".claim.*")
		for _, c := range old {
			_ = os.Remove(c)
		}
	}()
	if fresh() {
		return false
	}
	return os.WriteFile(stamp, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600) == nil
}

// prefetchOnce 는 현재보다 새 버전인 형제 버전 디렉터리의 매니페스트에서 현재 플랫폼 SHA 중 DATA 에 없는 것을 핀 TLS 로 받아 설치한다(DIST 8.2).
// 1시간에 한 번만 돈다. 버전은 plugin.json 으로 비교하고 비교할 수 없으면 건너뛴다. ROOT 에는 쓰지 않는다.
// 출력은 하지 않고 실패는 다음 주기에 다시 시도한다.
func prefetchOnce(ctx context.Context, cfg client.Config) {
	if cfg.RootDir == "" || cfg.DataDir == "" || cfg.CAPath == "" {
		return
	}
	own, ok := pluginVersion(cfg.RootDir)
	if !ok || !prefetchDue(cfg.DataDir) {
		return
	}
	var tc *tls.Config
	for _, r := range siblingRoots(cfg.RootDir) {
		if v, ok := pluginVersion(r); !ok || !versionNewer(v, own) {
			continue
		}
		sha, err := fetch.ManifestSHA(r, runtime.GOOS, runtime.GOARCH)
		if err != nil {
			continue
		}
		if _, err := os.Stat(fetch.BinPath(cfg.DataDir, sha, runtime.GOOS)); err == nil {
			continue
		}
		if tc == nil {
			c, err := client.TLSConfig(cfg.CAPath, cfg.CASHA256)
			if err != nil {
				return
			}
			tc = c
		}
		f := fetch.Fetcher{Server: cfg.ServerURL, TLS: tc, DataDir: cfg.DataDir, LockWait: 10 * time.Second}
		_, _ = f.Install(ctx, sha, runtime.GOOS)
		if ctx.Err() != nil {
			return
		}
	}
}

// prefetchLoop 는 시작 즉시 한 번, 이후 prefetchEvery 마다 prefetchOnce 를 돌린다.
func prefetchLoop(ctx context.Context, cfg client.Config) {
	for {
		prefetchOnce(ctx, cfg)
		select {
		case <-time.After(prefetchEvery):
		case <-ctx.Done():
			return
		}
	}
}
