package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"baton/internal/pki"
	"baton/internal/store"
)

func sha(b string) string {
	s := sha256.Sum256([]byte(b))
	return hex.EncodeToString(s[:])
}

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

type distEnv struct {
	s   *Server
	db  *store.DB
	ts  *httptest.Server
	dir string
}

// newDist 는 distDir 에 files(상대 경로 → 내용)를 두고 서버를 띄운다.
func newDist(t *testing.T, files map[string]string, caPEM []byte) *distEnv {
	t.Helper()
	dir := t.TempDir()
	for rel, body := range files {
		writeFile(t, filepath.Join(dir, rel), body)
	}
	return startDist(t, dir, caPEM)
}

func startDist(t *testing.T, dir string, caPEM []byte) *distEnv {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := New(Config{DB: db, DistDir: dir, CAPEM: caPEM})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return &distEnv{s: s, db: db, ts: ts, dir: dir}
}

func (e *distEnv) get(t *testing.T, method, path string, hdr map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func errCode(t *testing.T, b []byte) string {
	t.Helper()
	var m struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("오류 JSON 아님: %q", b)
	}
	return m.Error
}

func audits(t *testing.T, db *store.DB) []store.AuditRow {
	t.Helper()
	var rows []store.AuditRow
	if err := db.Update(func(tx *store.Tx) (err error) {
		rows, err = tx.ListAudit(200)
		return
	}); err != nil {
		t.Fatal(err)
	}
	return rows
}

const bin = "linux amd64 binary bytes 0123456789"

func TestDistBadHashes404(t *testing.T) {
	e := newDist(t, map[string]string{"1.0/baton-linux-amd64": bin}, nil)
	good := sha(bin)
	for _, p := range []string{
		strings.ToUpper(good), good[:63], good + "0", "..", "%2e%2e", "a%2fb", "%2e%2e%2f" + good, good + "%00", "",
	} {
		resp, b := e.get(t, "GET", "/dist/sha256/"+p, nil)
		if resp.StatusCode != 404 {
			t.Errorf("%q: 상태 %d, 404 여야 한다", p, resp.StatusCode)
		}
		if strings.Contains(string(b), bin) {
			t.Errorf("%q: 본문이 새어 나왔다", p)
		}
	}
	// 형식 불량·없는 해시는 not_found.
	resp, b := e.get(t, "GET", "/dist/sha256/"+sha("nope"), nil)
	if resp.StatusCode != 404 || errCode(t, b) != "not_found" {
		t.Fatalf("없는 해시: %d %s", resp.StatusCode, b)
	}
	resp, b = e.get(t, "GET", "/dist/sha256/"+strings.ToUpper(good), nil)
	if resp.StatusCode != 404 || errCode(t, b) != "not_found" {
		t.Fatalf("대문자: %d %s", resp.StatusCode, b)
	}
}

func TestDistServeBodyHeadRange(t *testing.T) {
	e := newDist(t, map[string]string{"1.0/baton-linux-amd64": bin, "baton-windows-amd64.exe": "MZ-exe"}, nil)
	if n := e.s.DistFiles(); n != 2 {
		t.Fatalf("인덱스 %d개", n)
	}
	h := sha(bin)
	resp, b := e.get(t, "GET", "/dist/sha256/"+h, nil)
	if resp.StatusCode != 200 || string(b) != bin || sha(string(b)) != h {
		t.Fatalf("GET: %d %q", resp.StatusCode, b)
	}
	if resp.Header.Get("Content-Type") != "application/octet-stream" ||
		resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
		resp.Header.Get("ETag") != `"sha256:`+h+`"` ||
		resp.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("헤더: %v", resp.Header)
	}
	resp, b = e.get(t, "HEAD", "/dist/sha256/"+h, nil)
	if resp.StatusCode != 200 || len(b) != 0 || resp.Header.Get("Content-Length") != strconv.Itoa(len(bin)) {
		t.Fatalf("HEAD: %d len=%d cl=%s", resp.StatusCode, len(b), resp.Header.Get("Content-Length"))
	}
	resp, b = e.get(t, "GET", "/dist/sha256/"+h, map[string]string{"Range": "bytes=6-10"})
	if resp.StatusCode != 206 || string(b) != bin[6:11] {
		t.Fatalf("Range: %d %q", resp.StatusCode, b)
	}
	resp, _ = e.get(t, "GET", "/dist/sha256/"+h, map[string]string{"If-None-Match": `"sha256:` + h + `"`})
	if resp.StatusCode != 304 {
		t.Fatalf("조건부: %d", resp.StatusCode)
	}
	// 루트 직하의 파일도 색인된다.
	if resp, _ = e.get(t, "GET", "/dist/sha256/"+sha("MZ-exe"), nil); resp.StatusCode != 200 {
		t.Fatalf("깊이 1: %d", resp.StatusCode)
	}
	if resp, _ = e.get(t, "POST", "/dist/sha256/"+h, nil); resp.StatusCode != 405 {
		t.Fatalf("POST: %d", resp.StatusCode)
	}
}

func TestDistIndexFilters(t *testing.T) {
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "secret"), "outside-secret")
	writeFile(t, filepath.Join(outside, "baton-linux-arm64"), "outside-dir-file")
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "1.0", "baton-linux-amd64"), bin)
	writeFile(t, filepath.Join(dir, "1.0", "other.txt"), "이름 불허")
	writeFile(t, filepath.Join(dir, "1.0", "deep", "baton-linux-amd64"), "깊이 3")
	writeFile(t, filepath.Join(dir, ".hidden", "baton-linux-amd64"), "점 디렉터리")
	// 밖을 가리키는 파일 링크·디렉터리 링크, 안을 가리키는 링크도 색인하지 않는다.
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(dir, "baton-darwin-amd64")); err != nil {
		t.Skip("심볼릭 링크 불가:", err)
	}
	os.Symlink(filepath.Join(outside, "baton-linux-arm64"), filepath.Join(dir, "1.0", "baton-darwin-arm64"))
	os.Symlink(outside, filepath.Join(dir, "2.0"))
	os.Symlink(filepath.Join(dir, "1.0", "baton-linux-amd64"), filepath.Join(dir, "1.0", "baton-windows-amd64.exe"))
	// 상한 초과 파일
	big, err := os.Create(filepath.Join(dir, "1.0", "baton-linux-arm64"))
	if err != nil {
		t.Fatal(err)
	}
	big.Truncate(distMaxFile + 1)
	big.Close()

	e := startDist(t, dir, nil)
	if n := e.s.DistFiles(); n != 1 {
		t.Fatalf("인덱스 %d개, 1개여야 한다", n)
	}
	for _, c := range []string{"outside-secret", "outside-dir-file", "이름 불허", "깊이 3", "점 디렉터리"} {
		if resp, _ := e.get(t, "GET", "/dist/sha256/"+sha(c), nil); resp.StatusCode != 404 {
			t.Errorf("%q 가 서빙된다: %d", c, resp.StatusCode)
		}
	}
	if resp, _ := e.get(t, "GET", "/dist/sha256/"+sha(bin), nil); resp.StatusCode != 200 {
		t.Fatalf("정상 파일: %d", resp.StatusCode)
	}
}

func TestDistRescan(t *testing.T) {
	e := newDist(t, map[string]string{"1.0/baton-linux-amd64": bin}, nil)
	clock := time.Now()
	e.s.dist.now = func() time.Time { return clock }
	e.s.dist.rescan(true) // 시험 시계 기준으로 마지막 스캔 시각을 맞춘다

	// 새 파일을 올려도 30초 안에는 미스가 재스캔을 일으키지 않는다.
	writeFile(t, filepath.Join(e.dir, "2.0", "baton-linux-amd64"), "v2 bytes")
	h2 := sha("v2 bytes")
	if resp, _ := e.get(t, "GET", "/dist/sha256/"+h2, nil); resp.StatusCode != 404 {
		t.Fatalf("간격 안 미스: %d", resp.StatusCode)
	}
	clock = clock.Add(31 * time.Second)
	if resp, b := e.get(t, "GET", "/dist/sha256/"+h2, nil); resp.StatusCode != 200 || string(b) != "v2 bytes" {
		t.Fatalf("간격 뒤 재스캔: %d", resp.StatusCode)
	}

	// 색인된 파일의 내용이 바뀌면 옛 해시는 재스캔 후 404, 새 해시는 200.
	p := filepath.Join(e.dir, "1.0", "baton-linux-amd64")
	writeFile(t, p, "replaced content that is longer")
	if resp, _ := e.get(t, "GET", "/dist/sha256/"+sha(bin), nil); resp.StatusCode != 404 {
		t.Fatalf("교체된 옛 해시: %d", resp.StatusCode)
	}
	if resp, b := e.get(t, "GET", "/dist/sha256/"+sha("replaced content that is longer"), nil); resp.StatusCode != 200 || string(b) != "replaced content that is longer" {
		t.Fatalf("교체된 새 해시: %d", resp.StatusCode)
	}

	// 내용은 같고 mtime 만 바뀌어도 재스캔 후 정상 서빙한다.
	future := time.Now().Add(time.Hour)
	os.Chtimes(p, future, future)
	if resp, b := e.get(t, "GET", "/dist/sha256/"+sha("replaced content that is longer"), nil); resp.StatusCode != 200 || string(b) != "replaced content that is longer" {
		t.Fatalf("mtime 변경: %d", resp.StatusCode)
	}
}

// blockWriter 는 첫 Write 에서 풀어 줄 때까지 멈추는 ResponseWriter 다. 기한 설정을 기록한다.
type blockWriter struct {
	h        http.Header
	code     int
	started  chan struct{}
	release  chan struct{}
	once     sync.Once
	deadline time.Time
}

func newBlockWriter() *blockWriter {
	return &blockWriter{h: http.Header{}, started: make(chan struct{}), release: make(chan struct{})}
}
func (b *blockWriter) Header() http.Header { return b.h }
func (b *blockWriter) WriteHeader(c int)   { b.code = c }
func (b *blockWriter) Write(p []byte) (int, error) {
	b.once.Do(func() { close(b.started) })
	<-b.release
	return len(p), nil
}
func (b *blockWriter) SetWriteDeadline(t time.Time) error { b.deadline = t; return nil }

func TestDistConcurrencyLimit(t *testing.T) {
	e := newDist(t, map[string]string{"1.0/baton-linux-amd64": bin}, nil)
	h := e.s.Handler()
	url := "/dist/sha256/" + sha(bin)
	now := time.Now()
	e.s.dist.now = func() time.Time { return now }

	var wg sync.WaitGroup
	var held []*blockWriter
	hold := func(ip string) *blockWriter {
		bw := newBlockWriter()
		req := httptest.NewRequest("GET", url, nil)
		req.RemoteAddr = ip + ":5555"
		wg.Add(1)
		go func() { defer wg.Done(); h.ServeHTTP(bw, req) }()
		<-bw.started
		held = append(held, bw)
		return bw
	}
	try := func(ip string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", url, nil)
		req.RemoteAddr = ip + ":6666"
		h.ServeHTTP(rec, req)
		return rec
	}

	bw := hold("192.0.2.1")
	if want := now.Add(distWriteWindow(int64(len(bin)))); !bw.deadline.Equal(want) || want.Sub(now) != 32*time.Second {
		t.Fatalf("쓰기 기한 %v, want %v", bw.deadline, want)
	}
	hold("192.0.2.1")
	rec := try("192.0.2.1")
	if rec.Code != 429 || rec.Header().Get("Retry-After") != "5" || errCode(t, rec.Body.Bytes()) != "busy" {
		t.Fatalf("IP당 3번째: %d %s %v", rec.Code, rec.Body.String(), rec.Header())
	}
	// 다른 IP 는 영향이 없고, 전체 8개가 차면 새 IP 도 429.
	hold("192.0.2.2")
	hold("192.0.2.2")
	hold("192.0.2.3")
	hold("192.0.2.3")
	hold("192.0.2.4")
	hold("192.0.2.4")
	if rec := try("192.0.2.5"); rec.Code != 429 {
		t.Fatalf("전체 9번째: %d", rec.Code)
	}
	// 풀어 주면 다시 받는다.
	for _, b := range held {
		close(b.release)
	}
	wg.Wait()
	if rec := try("192.0.2.1"); rec.Code != 200 {
		t.Fatalf("해제 뒤: %d", rec.Code)
	}
	if e.s.dist.total != 0 || len(e.s.dist.perIP) != 0 {
		t.Fatalf("슬롯 누수: total=%d perIP=%v", e.s.dist.total, e.s.dist.perIP)
	}
}

func TestDistCA(t *testing.T) {
	caDir := t.TempDir()
	if err := pki.InitCA(caDir, time.Now()); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(caDir, pki.CACert))
	canon, fp, err := pki.Fingerprint(raw)
	if err != nil {
		t.Fatal(err)
	}
	// 입력이 CRLF 여도 정규 바이트를 낸다.
	messy := []byte(strings.ReplaceAll(string(raw), "\n", "\r\n"))
	e := newDist(t, nil, messy)
	if e.s.CAFingerprint() != fp {
		t.Fatalf("CAFingerprint %s != %s", e.s.CAFingerprint(), fp)
	}
	resp, b := e.get(t, "GET", "/dist/ca.pem", nil)
	if resp.StatusCode != 200 || string(b) != string(canon) || sha(string(b)) != fp {
		t.Fatalf("ca.pem: %d", resp.StatusCode)
	}
	if resp.Header.Get("Cache-Control") != "no-cache" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("헤더: %v", resp.Header)
	}
	resp, b = e.get(t, "HEAD", "/dist/ca.pem", nil)
	if resp.StatusCode != 200 || len(b) != 0 {
		t.Fatalf("HEAD: %d", resp.StatusCode)
	}

	// CA 가 없거나 못 쓰는 PEM 이면 404 ca_unavailable.
	for name, pemb := range map[string][]byte{"없음": nil, "깨짐": []byte("not pem")} {
		e := newDist(t, nil, pemb)
		resp, b := e.get(t, "GET", "/dist/ca.pem", nil)
		if resp.StatusCode != 404 || errCode(t, b) != "ca_unavailable" {
			t.Errorf("%s: %d %s", name, resp.StatusCode, b)
		}
	}
}

func TestDistDisabled(t *testing.T) {
	e := newDist(t, nil, nil)
	e.s.dist.dir = ""
	for _, p := range []string{sha("x"), "BAD"} {
		resp, b := e.get(t, "GET", "/dist/sha256/"+p, nil)
		if resp.StatusCode != 404 || errCode(t, b) != "dist_disabled" {
			t.Fatalf("%s: %d %s", p, resp.StatusCode, b)
		}
	}
	// DistDir 를 비워 만든 서버도 같다.
	db, _ := store.Open(filepath.Join(t.TempDir(), "d.db"))
	defer db.Close()
	ts := httptest.NewServer(New(Config{DB: db}).Handler())
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/dist/sha256/" + sha("x"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 404 || errCode(t, b) != "dist_disabled" {
		t.Fatalf("DistDir 빈 값: %d %s", resp.StatusCode, b)
	}
}

func TestDistNoAuthNoAuthFailAudit(t *testing.T) {
	caDir := t.TempDir()
	pki.InitCA(caDir, time.Now())
	raw, _ := os.ReadFile(filepath.Join(caDir, pki.CACert))
	e := newDist(t, map[string]string{"1.0/baton-linux-amd64": bin}, raw)
	hdr := map[string]string{"Authorization": "Bearer btk_nobody_garbage"}
	for _, p := range []string{"/dist/sha256/" + sha(bin), "/dist/ca.pem", "/dist/sha256/" + sha("none")} {
		resp, _ := e.get(t, "GET", p, hdr)
		if p != "/dist/sha256/"+sha("none") && resp.StatusCode != 200 {
			t.Fatalf("%s 잘못된 토큰: %d", p, resp.StatusCode)
		}
	}
	for _, r := range audits(t, e.db) {
		if strings.HasPrefix(r.Action, "auth.fail") {
			t.Fatalf("auth.fail 감사가 남았다: %+v", r)
		}
	}
}

func TestDistDownloadAuditBundled(t *testing.T) {
	e := newDist(t, map[string]string{"1.0/baton-linux-amd64": bin}, nil)
	for i := 0; i < 3; i++ {
		e.get(t, "GET", "/dist/sha256/"+sha(bin), nil)
	}
	e.get(t, "HEAD", "/dist/sha256/"+sha(bin), nil) // HEAD 는 다운로드가 아니다
	var rows []store.AuditRow
	for _, r := range audits(t, e.db) {
		if r.Action == "dist.download" {
			rows = append(rows, r)
		}
	}
	if len(rows) != 1 {
		t.Fatalf("dist.download %d행, 1행이어야 한다", len(rows))
	}
	if r := rows[0]; r.Actor != "anonymous" || r.Target != sha(bin)[:12] || r.IP != "127.0.0.1" {
		t.Fatalf("감사 행: %+v", r)
	}
}

func TestDistIPKeyGroupsIPv6(t *testing.T) {
	cases := map[string]string{
		"192.0.2.1":               "192.0.2.1",
		"2001:db8:1:2:aaaa::1":    "2001:db8:1:2::/64",
		"2001:db8:1:2:bbbb::ffff": "2001:db8:1:2::/64",
		"::ffff:192.0.2.1":        "::ffff:192.0.2.1",
		"not-an-ip":               "not-an-ip",
	}
	for in, want := range cases {
		if got := distIPKey(in); got != want {
			t.Errorf("distIPKey(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestDistRescanReusesUnchangedHash(t *testing.T) {
	e := newDist(t, map[string]string{"1.0/baton-linux-amd64": bin}, nil)
	p := filepath.Join(e.dir, "1.0", "baton-linux-amd64")
	fi, _ := os.Stat(p)
	// 같은 크기·mtime 으로 내용만 바꾸면 해시를 다시 읽지 않으므로 옛 해시가 그대로 남는다(재사용 증거).
	other := strings.Repeat("x", len(bin))
	writeFile(t, p, other)
	os.Chtimes(p, fi.ModTime(), fi.ModTime())
	e.s.dist.rescan(true)
	if _, ok := e.s.dist.lookup(sha(bin)); !ok {
		t.Fatal("크기·mtime 이 같은데 해시를 다시 계산했다")
	}
	// mtime 이 바뀌면 다시 계산한다.
	future := fi.ModTime().Add(time.Hour)
	os.Chtimes(p, future, future)
	e.s.dist.rescan(true)
	if _, ok := e.s.dist.lookup(sha(bin)); ok {
		t.Fatal("mtime 이 바뀌었는데 옛 해시가 남았다")
	}
	if _, ok := e.s.dist.lookup(sha(other)); !ok {
		t.Fatal("새 해시가 색인되지 않았다")
	}
}

func TestDistMissRescanBehindGate(t *testing.T) {
	e := newDist(t, map[string]string{"1.0/baton-linux-amd64": bin}, nil)
	clock := time.Now()
	e.s.dist.now = func() time.Time { return clock }
	e.s.dist.rescan(true)
	writeFile(t, filepath.Join(e.dir, "2.0", "baton-linux-amd64"), "v2 bytes")
	clock = clock.Add(time.Minute) // 재스캔 간격은 지났다
	// 이 IP 의 슬롯을 모두 잡아 둔다. 미스 요청은 재스캔 전에 429 여야 한다.
	for i := 0; i < distPerIP; i++ {
		if !e.s.dist.acquire("127.0.0.1") {
			t.Fatal("슬롯을 못 얻었다")
		}
	}
	if resp, _ := e.get(t, "GET", "/dist/sha256/"+sha("v2 bytes"), nil); resp.StatusCode != 429 {
		t.Fatalf("제한 초과 미스: %d", resp.StatusCode)
	}
	if _, ok := e.s.dist.lookup(sha("v2 bytes")); ok {
		t.Fatal("제한에 걸린 요청이 재스캔을 일으켰다")
	}
}

func TestDistWriteWindowBySize(t *testing.T) {
	const mib = 1 << 20
	for _, c := range []struct {
		size int64
		want time.Duration
	}{
		{0, 30 * time.Second},
		{1, 32 * time.Second},
		{mib, 32 * time.Second},
		{mib + 1, 34 * time.Second},
		{10 * mib, 50 * time.Second},
		{64 * mib, 158 * time.Second},
		{1000 * mib, 180 * time.Second},
		{1 << 62, 180 * time.Second},
	} {
		if got := distWriteWindow(c.size); got != c.want {
			t.Errorf("size %d: %v, want %v", c.size, got, c.want)
		}
	}
}

// /dist/ca.pem 은 바이너리 다운로드가 슬롯을 다 써도 받을 수 있고, 슬롯을 쓰지 않는다.
func TestDistCABypassesGate(t *testing.T) {
	caDir := t.TempDir()
	if err := pki.InitCA(caDir, time.Now()); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(caDir, pki.CACert))
	e := newDist(t, map[string]string{"1.0/baton-linux-amd64": bin}, raw)
	h := e.s.Handler()
	url := "/dist/sha256/" + sha(bin)
	var wg sync.WaitGroup
	var held []*blockWriter
	for i := 0; i < distTotal; i++ {
		bw := newBlockWriter()
		req := httptest.NewRequest("GET", url, nil)
		req.RemoteAddr = "198.51.100." + strconv.Itoa(i/2+1) + ":5555"
		wg.Add(1)
		go func() { defer wg.Done(); h.ServeHTTP(bw, req) }()
		<-bw.started
		held = append(held, bw)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/dist/ca.pem", nil)
	req.RemoteAddr = "192.0.2.1:6666"
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("슬롯이 가득 찼을 때 ca.pem: %d", rec.Code)
	}
	if e.s.dist.total != distTotal {
		t.Fatalf("ca.pem 이 슬롯을 썼다: total=%d", e.s.dist.total)
	}
	for _, b := range held {
		close(b.release)
	}
	wg.Wait()
}
