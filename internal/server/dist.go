package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"sort"
	"sync"
	"time"

	"baton/internal/pki"
	"baton/internal/store"
)

// /dist 는 인증 없이 바이너리(SHA-256 로 지정)와 CA 인증서를 낸다. 계약은 docs/DIST.md 3.1.

const (
	distMaxFile     = 64 << 20          // 인덱스에 올리는 파일 크기 상한
	distRescanEvery = 30 * time.Second  // 미스로 인한 재스캔 최소 간격
	distWriteBase   = 30 * time.Second  // 쓰기 기한 기본값
	distWritePerMiB = 2 * time.Second   // 크기에 따라 MiB 당 더하는 기한
	distWriteMax    = 180 * time.Second // 쓰기 기한 상한
	distPerIP       = 2                 // 동시 다운로드 IP당 상한
	distTotal       = 8                 // 동시 다운로드 전체 상한
)

var (
	distSHARe = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// 버전 디렉터리 이름. 점으로 시작하는 이름은 받지 않는다.
	distVerRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	// 배포 파일 이름(docs/DIST.md 11.1 매니페스트의 허용 이름 5개).
	distFileRe = regexp.MustCompile(`^baton-((linux|darwin)-(amd64|arm64)|windows-amd64\.exe)$`)
)

// distFile 은 한 경로의 마지막 스캔 결과다.
type distFile struct {
	sum string
	e   distEntry
}

type distEntry struct {
	rel   string // distDir 기준 상대 경로(깊이 1~2)
	size  int64
	mtime time.Time
}

// distState 는 /dist 의 인덱스와 동시 다운로드 제한이다.
type distState struct {
	s   *Server
	dir string
	now func() time.Time // 테스트에서 시각을 주입한다

	caCanon []byte // 정규화한 CA PEM(없으면 nil)
	caHex   string

	mu    sync.Mutex
	idx   map[string]distEntry // hex -> 파일
	files map[string]distFile  // rel -> 해시 캐시(재스캔 때 크기·mtime 이 같으면 다시 읽지 않는다)

	scanMu   sync.Mutex // 스캔을 직렬화한다. lastScan 도 이 잠금이 지킨다
	lastScan time.Time

	lmu   sync.Mutex
	perIP map[string]int
	total int
}

func newDistState(s *Server) *distState {
	d := &distState{s: s, dir: s.cfg.DistDir, now: time.Now, idx: map[string]distEntry{}, files: map[string]distFile{}, perIP: map[string]int{}}
	if len(s.cfg.CAPEM) > 0 {
		canon, sum, err := pki.Fingerprint(s.cfg.CAPEM)
		if err != nil {
			s.cfg.Logger.Printf("dist: CA PEM 을 쓸 수 없어 /dist/ca.pem 을 끈다: %v", err)
		} else {
			d.caCanon, d.caHex = canon, sum
		}
	}
	if d.dir != "" {
		d.rescan(true)
	}
	return d
}

// DistFiles 는 /dist 인덱스에 올라 있는 파일 수다(시작 로그용).
func (s *Server) DistFiles() int {
	s.dist.mu.Lock()
	defer s.dist.mu.Unlock()
	return len(s.dist.idx)
}

// CAFingerprint 는 /dist/ca.pem 으로 내는 정규 PEM 의 SHA-256(ca_sha256)이다. CA 를 내지 않으면 빈 문자열.
func (s *Server) CAFingerprint() string { return s.dist.caHex }

// ---- 인덱스 ----

// rescan 은 distDir 를 다시 훑어 인덱스를 교체한다. force 가 아니면 마지막 스캔 후 30초가 안 지났을 때 건너뛴다.
func (d *distState) rescan(force bool) {
	d.scanMu.Lock()
	defer d.scanMu.Unlock()
	now := d.now()
	if !force && now.Sub(d.lastScan) < distRescanEvery {
		return
	}
	d.lastScan = now
	d.mu.Lock()
	prev := d.files
	d.mu.Unlock()
	idx, files := d.scan(prev)
	d.mu.Lock()
	d.idx, d.files = idx, files
	d.mu.Unlock()
}

// scan 은 os.Root 아래 깊이 2까지 정규 파일만 색인한다. 심볼릭 링크와 허용 이름 밖은 건너뛴다.
// prev 에 같은 경로가 있고 크기·mtime 이 그대로면 해시를 다시 계산하지 않고 재사용한다.
func (d *distState) scan(prev map[string]distFile) (map[string]distEntry, map[string]distFile) {
	idx := map[string]distEntry{}
	files := map[string]distFile{}
	root, err := os.OpenRoot(d.dir)
	if err != nil {
		d.s.cfg.Logger.Printf("dist: %s 를 열 수 없다: %v", d.dir, err)
		return idx, files
	}
	defer root.Close()
	add := func(rel string) {
		sum, e, ok := reuseFile(root, rel, prev)
		if !ok {
			sum, e, ok = indexFile(root, rel)
		}
		if !ok {
			return
		}
		files[rel] = distFile{sum: sum, e: e}
		if _, dup := idx[sum]; !dup { // 같은 내용이 여러 버전에 있으면 먼저 본 것을 쓴다
			idx[sum] = e
		}
	}
	for _, top := range listDir(root, ".") {
		if top.Type()&os.ModeSymlink != 0 {
			continue
		}
		switch {
		case top.IsDir() && distVerRe.MatchString(top.Name()):
			for _, sub := range listDir(root, top.Name()) {
				if sub.Type().IsRegular() && distFileRe.MatchString(sub.Name()) {
					add(top.Name() + "/" + sub.Name())
				}
			}
		case top.Type().IsRegular() && distFileRe.MatchString(top.Name()):
			add(top.Name())
		}
	}
	return idx, files
}

// reuseFile 은 prev 의 같은 경로 항목이 크기·mtime 까지 그대로일 때 그 해시를 돌려준다.
func reuseFile(root *os.Root, rel string, prev map[string]distFile) (string, distEntry, bool) {
	p, ok := prev[rel]
	if !ok {
		return "", distEntry{}, false
	}
	fi, err := root.Lstat(rel)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != p.e.size || !fi.ModTime().Equal(p.e.mtime) {
		return "", distEntry{}, false
	}
	return p.sum, p.e, true
}

func listDir(root *os.Root, rel string) []os.DirEntry {
	f, err := root.Open(rel)
	if err != nil {
		return nil
	}
	defer f.Close()
	ents, _ := f.ReadDir(-1)
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
	return ents
}

// indexFile 은 정규 파일 하나의 SHA-256 과 크기·mtime 을 구한다. 읽는 동안 크기가 바뀌었으면 건너뛴다.
func indexFile(root *os.Root, rel string) (sum string, e distEntry, ok bool) {
	if fi, err := root.Lstat(rel); err != nil || !fi.Mode().IsRegular() || fi.Size() > distMaxFile {
		return "", e, false
	}
	f, err := root.Open(rel)
	if err != nil {
		return "", e, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > distMaxFile {
		return "", e, false
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, distMaxFile+1))
	if err != nil || n != st.Size() {
		return "", e, false
	}
	return hex.EncodeToString(h.Sum(nil)), distEntry{rel: rel, size: st.Size(), mtime: st.ModTime()}, true
}

func (d *distState) lookup(sha string) (distEntry, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	e, ok := d.idx[sha]
	return e, ok
}

// open 은 인덱스 항목의 파일을 열어 크기·mtime 이 인덱스와 같은지 확인한다.
// 다르면 재스캔 후 1회만 다시 시도한다.
func (d *distState) open(sha string, e distEntry) (*os.File, distEntry, bool) {
	for try := 0; ; try++ {
		if f, ok := d.openMatch(e); ok {
			return f, e, true
		}
		if try == 1 {
			return nil, e, false
		}
		d.rescan(true)
		var ok bool
		if e, ok = d.lookup(sha); !ok {
			return nil, e, false
		}
	}
}

func (d *distState) openMatch(e distEntry) (*os.File, bool) {
	root, err := os.OpenRoot(d.dir)
	if err != nil {
		return nil, false
	}
	defer root.Close()
	if fi, err := root.Lstat(e.rel); err != nil || !fi.Mode().IsRegular() {
		return nil, false
	}
	f, err := root.Open(e.rel)
	if err != nil {
		return nil, false
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() != e.size || !st.ModTime().Equal(e.mtime) {
		f.Close()
		return nil, false
	}
	return f, true
}

// ---- 동시 다운로드 제한 ----

func (d *distState) acquire(ip string) bool {
	d.lmu.Lock()
	defer d.lmu.Unlock()
	if d.total >= distTotal || d.perIP[ip] >= distPerIP {
		return false
	}
	d.total++
	d.perIP[ip]++
	return true
}

func (d *distState) release(ip string) {
	d.lmu.Lock()
	defer d.lmu.Unlock()
	d.total--
	if d.perIP[ip]--; d.perIP[ip] <= 0 {
		delete(d.perIP, ip)
	}
}

// distWriteWindow 는 size 바이트 응답을 쓰는 데 주는 기한이다. 30초 + MiB 당 2초(올림), 상한 180초.
func distWriteWindow(size int64) time.Duration {
	mib := (size + 1<<20 - 1) >> 20
	w := distWriteBase + time.Duration(mib)*distWritePerMiB
	if w > distWriteMax || w < distWriteBase {
		return distWriteMax
	}
	return w
}

// setWriteDeadline 은 쓰기 기한을 size 기준으로 건다. 기한을 지원하지 않는 ResponseWriter(테스트 등)는 무시한다.
func (d *distState) setWriteDeadline(w http.ResponseWriter, size int64) {
	_ = http.NewResponseController(w).SetWriteDeadline(d.now().Add(distWriteWindow(size)))
}

// gate 는 동시 제한을 걸고 기본 쓰기 기한을 둔다. 못 얻으면 429 를 쓰고 nil 을 돌려준다.
// 바이너리 핸들러는 크기를 안 뒤 setWriteDeadline 으로 기한을 늘린다.
func (d *distState) gate(w http.ResponseWriter, r *http.Request) (release func()) {
	ip := distIPKey(clientIP(r))
	if !d.acquire(ip) {
		w.Header().Set("Retry-After", "5")
		writeErr(w, errf(http.StatusTooManyRequests, "busy", "동시 다운로드가 많다. 잠시 뒤 다시 시도하라"))
		return nil
	}
	// http.Server 에 WriteTimeout 이 없어 느린 클라이언트가 슬롯을 오래 잡는 것을 막는다.
	d.setWriteDeadline(w, 0)
	return func() { d.release(ip) }
}

// distIPKey 는 동시 제한 키다. IPv6 는 /64 로 묶어(주소 하나를 바꿔 가며 제한을 피하는 것을 막는다) 앞 64비트만 쓴다.
func distIPKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || a.Is4() || a.Is4In6() {
		return ip
	}
	p, err := a.Prefix(64)
	if err != nil {
		return ip
	}
	return p.String()
}

// ---- 핸들러 ----

func distHeaders(w http.ResponseWriter, sha, cache string) {
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("ETag", `"sha256:`+sha+`"`)
	h.Set("Cache-Control", cache)
}

// handleDistBinary 는 GET·HEAD /dist/sha256/{sha}. 인증하지 않으므로 Authorization 을 읽지 않는다.
func (s *Server) handleDistBinary(w http.ResponseWriter, r *http.Request) {
	d := s.dist
	if d.dir == "" {
		writeErr(w, errf(http.StatusNotFound, "dist_disabled", "이 서버는 바이너리 배포를 켜지 않았다"))
		return
	}
	sha := r.PathValue("sha")
	if !distSHARe.MatchString(sha) {
		writeErr(w, errf(http.StatusNotFound, "not_found", "없는 파일이다"))
		return
	}
	// 인덱스 미스로 재스캔(디스크 읽기)이 일어날 수 있으니 동시 제한 안에서 한다.
	release := d.gate(w, r)
	if release == nil {
		return
	}
	defer release()
	e, ok := d.lookup(sha)
	if !ok {
		d.rescan(false) // 새로 올린 파일일 수 있다. 30초에 한 번만 다시 훑는다
		e, ok = d.lookup(sha)
	}
	if !ok {
		writeErr(w, errf(http.StatusNotFound, "not_found", "없는 파일이다"))
		return
	}
	f, e, ok := d.open(sha, e)
	if !ok {
		writeErr(w, errf(http.StatusNotFound, "not_found", "없는 파일이다"))
		return
	}
	defer f.Close()
	d.setWriteDeadline(w, e.size)
	if r.Method == http.MethodGet {
		s.auditDist(sha, clientIP(r))
	}
	distHeaders(w, sha, "public, max-age=31536000, immutable")
	http.ServeContent(w, r, "", e.mtime, f)
}

// handleDistCA 는 GET·HEAD /dist/ca.pem. 정규화한 PEM 을 낸다.
// 작은 고정 바이트라 다운로드 게이트(동시 제한)를 거치지 않는다. 바이너리 다운로드가 슬롯을 다 써도 CA 는 받을 수 있어야 한다.
func (s *Server) handleDistCA(w http.ResponseWriter, r *http.Request) {
	d := s.dist
	if d.caCanon == nil {
		writeErr(w, errf(http.StatusNotFound, "ca_unavailable", "이 서버는 CA 인증서를 내지 않는다"))
		return
	}
	d.setWriteDeadline(w, int64(len(d.caCanon)))
	distHeaders(w, d.caHex, "no-cache")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(d.caCanon))
}

// auditDist 는 다운로드를 1분에 한 건만 로그·감사 로그에 남긴다(rejectNoTx 와 같은 방식).
func (s *Server) auditDist(sha, ip string) {
	if s.db == nil {
		s.cfg.Logger.Printf("dist.download sha=%s ip=%s", sha[:12], ip)
		return
	}
	// 억제 판정은 트랜잭션을 열기 전에 한다. 억제되면 로그·DB 모두 생략한다(익명 요청이 쓰기 잠금을 잡지 못하게).
	write, prev := s.rejects.note("anonymous\x00dist.download", s.db.Now())
	if !write {
		return
	}
	s.cfg.Logger.Printf("dist.download sha=%s ip=%s", sha[:12], ip)
	var detail any
	if prev > 0 {
		detail = map[string]any{"suppressed_prev": prev}
	}
	err := s.db.Update(func(tx *store.Tx) error {
		return tx.Audit("anonymous", "dist.download", sha[:12], ip, detail)
	})
	if err != nil {
		s.cfg.Logger.Printf("dist 감사 기록 실패: %v", err)
	}
}
