package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"baton/internal/store"
)

// 대용량 첨부(docs/FILES-PLAN.md 2단계). 올리는 중에는 files/uploads/<id>.part(선언 크기로 늘린 희소 파일)에 조각을 제자리에 쓰고,
// 완료하면 files/<id> 로 rename 해 attachments(class='large') 행을 만든다. 메모리에는 32KiB 버퍼만 쓴다.

// 서버 값은 시험이 줄일 수 있게 변수로 둔다(export_test.go).
var (
	largeChunkSize    int64 = 8 << 20 // 조각 크기
	maxLargeSize      int64 = 1 << 30 // 파일당
	maxLargePerPerson int64 = 2 << 30 // 사람당 살아 있는 대용량 + 예약 중인 업로드
	largeDiskReserve  int64 = 1 << 30 // 업로드를 받을 때 선언 크기 말고 남겨 둘 디스크 여유
	dlpWindow               = 1 << 20 // 완료 때 DLP 를 거는 창 크기
	dlpOverlap              = 4 << 10 // 창 사이 겹침(경계에 걸친 토큰을 잡는다)
	downloadExtend          = 30 * time.Second
	largeDownloadMax        = 10 * time.Minute // /v1 세션 대용량 내려받기의 요청당 상한(콘솔 경로에는 적용하지 않는다)
	allocPartFn             = allocPart        // 조각 파일 공간 확보(시험이 주입한다)
	diskFreeFn              = diskFree         // 시험이 주입한다
)

const (
	maxOpenUploads   = 4  // 사람당 열린 업로드
	maxChunkPerson   = 2  // 조각 PUT 동시 처리: 사람당
	maxChunkTotal    = 8  // 서버 전체
	maxCompleteTotal = 2  // complete 동시 처리: 서버 전체
	largeDLPerson    = 3  // 대용량 내려받기 동시 처리: 사람당
	largeDLTotal     = 12 // 서버 전체
	execHeadLen      = 4 << 10
)

var largeDLLimits = [2]int{largeDLPerson, largeDLTotal}

var chunkIndexRe = regexp.MustCompile(`^[0-9]{1,9}$`)

// largeGate 는 대용량 처리의 동시 처리 표시다(단일 프로세스라 메모리로 충분하다).
type largeGate struct {
	mu            sync.Mutex
	busy          map[string]bool // 조각·complete·delete 를 처리 중인 업로드(첨부) id
	chunkPerson   map[string]int
	chunkTotal    int
	completeTotal int
	dlPerson      map[string]int
	dlTotal       int
}

func (g *largeGate) tryBusy(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.busy[id] {
		return false
	}
	if g.busy == nil {
		g.busy = map[string]bool{}
	}
	g.busy[id] = true
	return true
}

func (g *largeGate) freeBusy(id string) {
	g.mu.Lock()
	delete(g.busy, id)
	g.mu.Unlock()
}

func (g *largeGate) isBusy(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.busy[id]
}

func (g *largeGate) acquireChunk(person string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.chunkPerson[person] >= maxChunkPerson || g.chunkTotal >= maxChunkTotal {
		return false
	}
	if g.chunkPerson == nil {
		g.chunkPerson = map[string]int{}
	}
	g.chunkPerson[person]++
	g.chunkTotal++
	return true
}

func (g *largeGate) releaseChunk(person string) {
	g.mu.Lock()
	if g.chunkPerson[person]--; g.chunkPerson[person] <= 0 {
		delete(g.chunkPerson, person)
	}
	g.chunkTotal--
	g.mu.Unlock()
}

func (g *largeGate) acquireComplete() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.completeTotal >= maxCompleteTotal {
		return false
	}
	g.completeTotal++
	return true
}

func (g *largeGate) releaseComplete() {
	g.mu.Lock()
	g.completeTotal--
	g.mu.Unlock()
}

func (g *largeGate) acquireDownload(person string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.dlPerson[person] >= largeDLLimits[0] || g.dlTotal >= largeDLLimits[1] {
		return false
	}
	if g.dlPerson == nil {
		g.dlPerson = map[string]int{}
	}
	g.dlPerson[person]++
	g.dlTotal++
	return true
}

func (g *largeGate) releaseDownload(person string) {
	g.mu.Lock()
	if g.dlPerson[person]--; g.dlPerson[person] <= 0 {
		delete(g.dlPerson, person)
	}
	g.dlTotal--
	g.mu.Unlock()
}

func (s *Server) uploadsDir() string        { return filepath.Join(s.cfg.FilesDir, "uploads") }
func (s *Server) partPath(id string) string { return filepath.Join(s.uploadsDir(), id+".part") }

// ---- 실행 형식 판정 ----

var execExts = func() map[string]bool {
	m := map[string]bool{}
	for _, e := range strings.Fields(`exe dll sys drv ocx cpl scr com pif msi msp msix appx bat cmd ps1 psm1 psd1 vbs vbe js jse wsf wsh hta lnk reg
		jar sh bash zsh ksh csh command app dmg pkg deb rpm apk appimage so dylib
		msc chm url website rdp appref-ms application wsc sct library-ms search-ms settingcontent-ms iso vhd vhdx one html htm xhtml svg mht mhtml py pyw scf inf cab msu diagcab`) {
		m[e] = true
	}
	return m
}()

// lastExt 는 끝의 공백·점을 지운 이름의 마지막 확장자(소문자)다.
func lastExt(name string) string {
	name = strings.TrimRight(name, " .")
	i := strings.LastIndexByte(name, '.')
	if i < 0 {
		return ""
	}
	return strings.ToLower(name[i+1:])
}

// isExecutable 은 대용량 첨부로 받지 않는 실행 형식인지 판정한다: 이름(`:` 앞부분과 전체)의 확장자와 head(앞부분)의 매직 바이트.
// 이름만 볼 때는 head 를 nil 로 준다. CAFEBABE 는 Java class 와 겹쳐 Mach-O fat 판정에서 뺐다(jar 확장자는 이름으로 거른다).
func isExecutable(name string, head []byte) bool {
	if execExts[lastExt(name)] {
		return true
	}
	if i := strings.IndexByte(name, ':'); i >= 0 && execExts[lastExt(name[:i])] {
		return true
	}
	h := func(p string) bool { return len(head) >= len(p) && string(head[:len(p)]) == p }
	return h("MZ") || h("\x7fELF") || h("#!") ||
		h("\xfe\xed\xfa\xce") || h("\xfe\xed\xfa\xcf") || h("\xce\xfa\xed\xfe") || h("\xcf\xfa\xed\xfe") ||
		h("\x4c\x00\x00\x00\x01\x14\x02\x00")
}

// ---- 읽기 모양 ----

type uploadState struct {
	ID        string `json:"id"`
	State     string `json:"state"` // uploading|complete
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	ChunkSize int64  `json:"chunk_size"`
	Chunks    int    `json:"chunks"`
	Received  []int  `json:"received"`
	ExpiresAt string `json:"expires_at"`
}

func uploadStateOf(u store.Upload, have map[int]string) uploadState {
	recv := make([]int, 0, len(have))
	for i := range have {
		recv = append(recv, i)
	}
	sort.Ints(recv)
	return uploadState{ID: u.ID, State: "uploading", Name: u.Name, Size: u.Size, SHA256: u.SHA256, ChunkSize: u.ChunkSize,
		Chunks: u.Chunks(), Received: recv, ExpiresAt: fmtTime(u.ExpiresAt)}
}

// completeStateOf 는 완료한 대용량 첨부를 완료 상태로 보여 준다(조각 크기는 지금 서버 값을 쓴다).
func completeStateOf(a store.Attachment) uploadState {
	u := store.Upload{Size: a.Size, ChunkSize: largeChunkSize}
	recv := make([]int, u.Chunks())
	for i := range recv {
		recv[i] = i
	}
	return uploadState{ID: a.ID, State: "complete", Name: a.Name, Size: a.Size, SHA256: a.SHA256, ChunkSize: largeChunkSize,
		Chunks: u.Chunks(), Received: recv, ExpiresAt: fmtTime(a.ExpiresAt)}
}

func largeResp(a store.Attachment) uploadResp {
	return uploadResp{ID: a.ID, Name: a.Name, Size: a.Size, SHA256: a.SHA256, Type: a.Type, ExpiresAt: fmtTime(a.ExpiresAt), Class: store.ClassLarge}
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil { // 디렉터리 항목도 내려 쓴다(실패해도 파일 자체는 안전하다)
		_ = d.Sync()
		d.Close()
	}
}

// uploadID 는 경로의 {id} 를 검사한다. 모양이 틀리면 404 를 쓰고 ok=false.
func (s *Server) uploadID(w http.ResponseWriter, r *http.Request) (string, bool) {
	if s.filesDisabled(w) {
		return "", false
	}
	id := r.PathValue("id")
	if !attachIDRe.MatchString(id) {
		writeErr(w, errf(http.StatusNotFound, "not_found", "없는 업로드"))
		return "", false
	}
	return id, true
}

func notFoundUpload(w http.ResponseWriter) {
	writeErr(w, errf(http.StatusNotFound, "not_found", "없는 업로드"))
}

// dropUpload 는 올리는 중인 업로드의 행(예약 쿼터)과 조각 파일을 지운다.
func (s *Server) dropUpload(id, person string) {
	_ = s.db.Update(func(tx *store.Tx) error {
		_, err := tx.DeleteUpload(id, person)
		return err
	})
	_ = os.Remove(s.partPath(id))
}

// ---- POST /v1/uploads ----

type uploadStartReq struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

func (s *Server) handleUploadStart(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	if s.filesDisabled(w) {
		return
	}
	var req uploadStartReq
	if !decodeMax(w, r, &req, 4<<10) {
		return
	}
	name, ok := sanitizeAttachName(req.Name)
	if !ok {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "name 이 비었거나 확장자가 너무 길다(이름은 100자 이하)"))
		return
	}
	if req.Size < 1 {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "size 는 1 이상이어야 한다"))
		return
	}
	if req.Size > maxLargeSize {
		writeErr(w, errf(http.StatusRequestEntityTooLarge, "too_large", "파일은 1GiB 이하여야 한다"))
		return
	}
	if !distSHARe.MatchString(req.SHA256) {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "sha256 은 소문자 hex 64자여야 한다"))
		return
	}
	if isExecutable(name, nil) {
		writeErr(w, errf(http.StatusUnsupportedMediaType, "executable_rejected", "실행 파일 형식은 받지 않는다"))
		return
	}
	now := s.db.Now()
	if !s.upRate.allow(c.person, now, attachRateLimit) { // 일반 업로드와 함께 센다. 조각 요청은 세지 않는다
		s.rejectNoTx(c, "attachment.rate_limited", map[string]any{"via": "gate"})
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "업로드가 한도(사람 10분 30건)를 넘었다"))
		return
	}
	if err := os.MkdirAll(s.uploadsDir(), 0o700); err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if free, ok := diskFreeFn(s.cfg.FilesDir); ok && free < uint64(req.Size)+uint64(largeDiskReserve) {
		writeErr(w, errf(http.StatusInsufficientStorage, "insufficient_storage", "서버 디스크 여유가 모자란다"))
		return
	}
	id := store.NewULID(now)
	u := store.Upload{ID: id, Person: c.person, SessionID: c.sess.ID, SessionName: c.sess.Name, Name: name, Size: req.Size,
		SHA256: req.SHA256, ChunkSize: largeChunkSize, Created: now, ExpiresAt: now.Add(store.UploadTTL)}
	err := s.db.Update(func(tx *store.Tx) error {
		if err := tx.InsertUpload(u, maxLargePerPerson, s.cfg.FilesLargeMax, maxOpenUploads); err != nil {
			return err
		}
		return tx.Audit(c.person, "attachment.upload_start", id, c.ip, map[string]any{"size": u.Size, "class": store.ClassLarge})
	})
	switch {
	case errors.Is(err, store.ErrTooManyUploads):
		writeErr(w, errf(http.StatusTooManyRequests, "too_many_uploads", "열린 업로드가 너무 많다(사람당 4개)"))
		return
	case errors.Is(err, store.ErrAttachmentQuota):
		writeErr(w, errf(http.StatusRequestEntityTooLarge, "quota_exceeded", "대용량 첨부 보관 용량을 넘는다"))
		return
	case err != nil:
		internalErr(w, s.cfg.Logger, err)
		return
	}
	allocated, err := createPart(s.partPath(id), u.Size)
	if err == nil {
		err = s.checkReserve(allocated)
	}
	if err != nil {
		s.dropUpload(id, c.person)
		if errors.Is(err, syscall.ENOSPC) {
			writeErr(w, errf(http.StatusInsufficientStorage, "insufficient_storage", "서버 디스크 여유가 모자란다"))
		} else {
			internalErr(w, s.cfg.Logger, err)
		}
		return
	}
	writeJSON(w, http.StatusCreated, uploadStateOf(u, nil))
}

// createPart 는 조각 파일을 0600 으로 새로 만들고 size 만큼 공간을 잡는다. 블록을 실제로 잡았으면 allocated=true,
// 파일 시스템이 지원하지 않아 희소 파일로 늘렸으면 false 다.
func createPart(path string, size int64) (allocated bool, err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false, err
	}
	if allocated, err = allocPartFn(f, size); err != nil {
		f.Close()
		_ = os.Remove(path)
		return false, err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return false, err
	}
	return allocated, nil
}

// checkReserve 는 조각 파일을 만든 뒤 디스크 여유를 다시 본다. 블록을 실제로 잡았다면 여유에 이미 반영돼 있으니 남겨 둘 여유분만 보고,
// 희소 파일로 늘렸다면 다른 업로드들이 아직 안 쓴 예약(이 업로드 포함)을 더해 본다. 모자라면 ENOSPC 다.
func (s *Server) checkReserve(allocated bool) error {
	free, ok := diskFreeFn(s.cfg.FilesDir)
	if !ok {
		return nil
	}
	need := uint64(largeDiskReserve)
	if !allocated {
		var pending int64
		if err := s.db.View(func(tx *store.Tx) (err error) { pending, err = tx.PendingUploadBytes(); return }); err != nil {
			return err
		}
		need += uint64(pending) // 이 업로드의 선언 크기가 이미 들어 있다
	}
	if free < need {
		return syscall.ENOSPC
	}
	return nil
}

// ---- GET /v1/uploads/{id} ----

func (s *Server) handleUploadGet(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.uploadID(w, r)
	if !ok {
		return
	}
	var st uploadState
	found := false
	err := s.db.View(func(tx *store.Tx) error {
		u, ok, err := tx.UploadByID(id)
		if err != nil || !ok || u.Person != c.person || !u.ExpiresAt.After(tx.Now()) {
			return err
		}
		have, err := tx.UploadChunks(id)
		if err != nil {
			return err
		}
		st, found = uploadStateOf(u, have), true
		return nil
	})
	if err == nil && !found { // 미연결 완료본이면 요청 세션의 것으로 넘기고 완료 상태를 준다
		err = s.db.Update(func(tx *store.Tx) error {
			a, ok, err := tx.ClaimUnlinkedLarge(id, c.person, c.sess.ID, c.sess.Name)
			if ok {
				st, found = completeStateOf(a), true
			}
			return err
		})
	}
	switch {
	case err != nil:
		internalErr(w, s.cfg.Logger, err)
	case !found:
		notFoundUpload(w)
	default:
		writeJSON(w, http.StatusOK, st)
	}
}

// ---- PUT /v1/uploads/{id}/chunks/{index} ----

// offsetWriter 는 f 의 off 부터 차례로 쓴다.
type offsetWriter struct {
	f   *os.File
	off int64
}

func (o *offsetWriter) Write(b []byte) (int, error) {
	n, err := o.f.WriteAt(b, o.off)
	o.off += int64(n)
	return n, err
}

// headCap 은 처음 쓰인 바이트 n 개를 모은다.
type headCap struct {
	b []byte
	n int
}

func (h *headCap) Write(p []byte) (int, error) {
	if room := h.n - len(h.b); room > 0 {
		h.b = append(h.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

type chunkResp struct {
	Index         int `json:"index"`
	ReceivedCount int `json:"received_count"`
	Chunks        int `json:"chunks"`
}

// streamErr 는 readUploadStream 의 오류를 응답으로 쓴다.
func (s *Server) streamErr(w http.ResponseWriter, err error) {
	var mbe *http.MaxBytesError
	var ed *errDst
	switch {
	case errors.As(err, &mbe):
		writeErr(w, errf(http.StatusRequestEntityTooLarge, "too_large", "본문이 Content-Length 보다 크다"))
	case errors.Is(err, errUploadSlow):
		writeErr(w, errf(http.StatusRequestTimeout, "upload_too_slow", "업로드가 너무 느려 끊었다(초당 64KiB 이상 필요)"))
	case errors.As(err, &ed):
		if errors.Is(ed.err, syscall.ENOSPC) {
			writeErr(w, errf(http.StatusInsufficientStorage, "insufficient_storage", "서버 디스크 여유가 모자란다"))
		} else {
			internalErr(w, s.cfg.Logger, ed.err)
		}
	default:
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "본문을 끝까지 읽지 못했다"))
	}
}

func (s *Server) handleChunkPut(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.uploadID(w, r)
	if !ok {
		return
	}
	var u store.Upload
	found := false
	if err := s.db.View(func(tx *store.Tx) error {
		var ok bool
		var err error
		u, ok, err = tx.UploadByID(id)
		found = ok && u.Person == c.person && u.ExpiresAt.After(tx.Now())
		return err
	}); err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if !found {
		notFoundUpload(w)
		return
	}
	idx := -1
	if chunkIndexRe.MatchString(r.PathValue("index")) {
		idx, _ = strconv.Atoi(r.PathValue("index"))
	}
	if idx < 0 || idx >= u.Chunks() {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "조각 번호가 범위(0.."+strconv.Itoa(u.Chunks()-1)+")를 벗어났다"))
		return
	}
	if !s.large.tryBusy(id) {
		writeErr(w, errf(http.StatusTooManyRequests, "upload_busy", "이 업로드를 처리 중이다"))
		return
	}
	defer s.large.freeBusy(id)
	if !s.large.acquireChunk(c.person) {
		w.Header().Set("Retry-After", "2")
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "조각 동시 처리 한도를 넘었다"))
		return
	}
	defer s.large.releaseChunk(c.person)

	if r.Header.Get("Content-Encoding") != "" {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "Content-Encoding 은 받지 않는다"))
		return
	}
	if r.ContentLength < 0 {
		writeErr(w, errf(http.StatusLengthRequired, "length_required", "Content-Length 가 필요하다"))
		return
	}
	want := u.ChunkSize
	if idx == u.Chunks()-1 {
		want = u.Size - int64(idx)*u.ChunkSize
	}
	if r.ContentLength != want {
		writeErr(w, errf(http.StatusBadRequest, "chunk_size_mismatch", "조각 길이가 맞지 않는다(기대 "+strconv.FormatInt(want, 10)+"바이트)"))
		return
	}
	sha := strings.ToLower(r.Header.Get("X-Chunk-SHA256"))
	if !distSHARe.MatchString(sha) {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "X-Chunk-SHA256 은 hex 64자여야 한다"))
		return
	}
	// 같은 업로드는 위 표시로 직렬화돼 있으므로 이 시점의 조각 목록이 최신이다.
	var have map[int]string
	if err := s.db.View(func(tx *store.Tx) (err error) { have, err = tx.UploadChunks(id); return }); err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if prev, dup := have[idx]; dup {
		if prev != sha {
			writeErr(w, errf(http.StatusConflict, "chunk_conflict", "같은 번호에 다른 내용이 이미 있다"))
			return
		}
		writeJSON(w, http.StatusOK, chunkResp{idx, len(have), u.Chunks()}) // 본문은 읽지 않는다
		return
	}
	if s.chunkHook != nil {
		s.chunkHook(id)
	}
	f, err := os.OpenFile(s.partPath(id), os.O_WRONLY, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.dropUpload(id, c.person)
			notFoundUpload(w)
		} else {
			internalErr(w, s.cfg.Logger, err)
		}
		return
	}
	defer f.Close()
	rc := http.NewResponseController(w)
	r.Body = http.MaxBytesReader(w, r.Body, want)
	h := sha256.New()
	head := &headCap{n: 16}
	if err := readUploadStream(rc, r.Body, want, uploadReadMax, io.MultiWriter(&offsetWriter{f, int64(idx) * u.ChunkSize}, h, head)); err != nil {
		s.streamErr(w, err)
		return
	}
	if hex.EncodeToString(h.Sum(nil)) != sha {
		writeErr(w, errf(http.StatusBadRequest, "chunk_sha_mismatch", "조각 sha256 이 맞지 않는다")) // 잘못 쓴 바이트는 다시 보내면 덮인다
		return
	}
	if idx == 0 && isExecutable("", head.b) {
		s.dropUpload(id, c.person)
		writeErr(w, errf(http.StatusUnsupportedMediaType, "executable_rejected", "실행 파일 형식은 받지 않는다"))
		return
	}
	if err := f.Sync(); err != nil {
		s.streamErr(w, &errDst{err})
		return
	}
	var recv int
	err = s.db.Update(func(tx *store.Tx) (err error) {
		recv, err = tx.PutUploadChunk(id, idx, want, sha, tx.Now().Add(store.UploadTTL))
		return
	})
	switch {
	case errors.Is(err, store.ErrUploadGone):
		notFoundUpload(w)
	case err != nil:
		internalErr(w, s.cfg.Logger, err)
	default:
		writeJSON(w, http.StatusOK, chunkResp{idx, recv, u.Chunks()})
	}
}

// ---- POST /v1/uploads/{id}/complete ----

// scanLarge 는 조각 파일을 한 번 흘려 읽으며 크기·sha256·DLP 일치(고유, 최대 maxDLPLookups 개)와 앞부분을 모은다.
// DLP 는 dlpWindow 바이트씩 읽어 findTokens 를 걸고(첫 창에는 이름도 함께 본다), 창 사이는 이전 창을 findTokens 와 같은 정규화
// (stripDLPNoise)로 줄인 꼬리 dlpOverlap 바이트를 앞에 이어 붙인다. 원본 바이트를 겹치면 0폭 문자로 퍼뜨린 토큰이 경계에서 빠진다.
func scanLarge(path, name string) (n int64, sum string, head []byte, toks []string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", nil, nil, err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, dlpWindow)
	seen := map[string]bool{}
	tail := ""
	first := true
	for {
		m, rerr := io.ReadFull(f, buf)
		if m > 0 {
			h.Write(buf[:m])
			n += int64(m)
			if first {
				head = append(head, buf[:min(m, execHeadLen)]...)
			}
			data := tail + string(buf[:m])
			if len(toks) < maxDLPLookups {
				var found []string
				if first {
					found = findTokens(name, data)
				} else {
					found = findTokens(data)
				}
				for _, t := range found {
					if !seen[t] && len(toks) < maxDLPLookups {
						seen[t] = true
						toks = append(toks, t)
					}
				}
			}
			first = false
			norm := stripDLPNoise(data)
			tail = norm[max(0, len(norm)-dlpOverlap):]
		}
		if rerr != nil {
			if rerr == io.EOF || errors.Is(rerr, io.ErrUnexpectedEOF) {
				break
			}
			return 0, "", nil, nil, rerr
		}
	}
	return n, hex.EncodeToString(h.Sum(nil)), head, toks, nil
}

func (s *Server) handleUploadComplete(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.uploadID(w, r)
	if !ok {
		return
	}
	var body struct{}
	if !decodeMax(w, r, &body, 1<<10) {
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	var u store.Upload
	var done store.Attachment
	var have map[int]string
	found, isDone := false, false
	if err := s.db.View(func(tx *store.Tx) error {
		var ok bool
		var err error
		if u, ok, err = tx.UploadByID(id); err != nil || !ok {
			return err
		}
		if u.Person == c.person && u.ExpiresAt.After(tx.Now()) {
			found = true
			have, err = tx.UploadChunks(id)
			return err
		}
		return nil
	}); err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if !found { // 이미 완료한 미연결 첨부면 요청 세션의 것으로 넘기고 같은 응답을 준다(메시지에 단 뒤에는 404)
		if err := s.db.Update(func(tx *store.Tx) (err error) {
			done, isDone, err = tx.ClaimUnlinkedLarge(id, c.person, c.sess.ID, c.sess.Name)
			return
		}); err != nil {
			internalErr(w, s.cfg.Logger, err)
			return
		}
	}
	if !found {
		if isDone { // 멱등: 이미 완료했다
			writeJSON(w, http.StatusOK, largeResp(done))
		} else {
			notFoundUpload(w)
		}
		return
	}
	if !s.large.tryBusy(id) {
		writeErr(w, errf(http.StatusTooManyRequests, "upload_busy", "이 업로드를 처리 중이다"))
		return
	}
	defer s.large.freeBusy(id)
	if !s.large.acquireComplete() {
		w.Header().Set("Retry-After", "2")
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "완료 처리 동시 한도를 넘었다"))
		return
	}
	defer s.large.releaseComplete()
	// 처리 표시를 쥐기 전에 다른 요청이 끝냈을 수 있으니 조각 목록과 행을 다시 본다.
	var still bool
	if err := s.db.View(func(tx *store.Tx) (err error) {
		u, still, err = tx.UploadByID(id)
		if err == nil && still {
			have, err = tx.UploadChunks(id)
		}
		return
	}); err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if !still {
		var a store.Attachment
		var ok bool
		if err := s.db.Update(func(tx *store.Tx) (err error) {
			a, ok, err = tx.ClaimUnlinkedLarge(id, c.person, c.sess.ID, c.sess.Name)
			return
		}); err != nil {
			internalErr(w, s.cfg.Logger, err)
			return
		}
		if ok {
			writeJSON(w, http.StatusOK, largeResp(a))
		} else {
			notFoundUpload(w)
		}
		return
	}
	if len(have) < u.Chunks() {
		writeErr(w, errf(http.StatusConflict, "upload_incomplete", "조각이 다 오지 않았다("+strconv.Itoa(len(have))+"/"+strconv.Itoa(u.Chunks())+")"))
		return
	}

	// 파일 전체 검사는 트랜잭션 밖이다(DB 연결이 하나뿐이라 안에서 돌리면 서버가 멈춘다).
	part := s.partPath(id)
	n, sum, head, toks, err := scanLarge(part, u.Name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.dropUpload(id, c.person)
			notFoundUpload(w)
		} else {
			internalErr(w, s.cfg.Logger, err)
		}
		return
	}
	if n != u.Size || sum != u.SHA256 {
		s.dropUpload(id, c.person)
		writeErr(w, errf(http.StatusUnprocessableEntity, "sha256_mismatch", "파일 sha256 이 선언한 값과 다르다"))
		return
	}
	if isExecutable(u.Name, head) {
		s.dropUpload(id, c.person)
		writeErr(w, errf(http.StatusUnsupportedMediaType, "executable_rejected", "실행 파일 형식은 받지 않는다"))
		return
	}
	if len(toks) > 0 {
		s.dlpComplete(w, c, id, toks)
		return
	}

	now := s.db.Now()
	if f, err := os.Open(part); err == nil {
		_ = f.Sync()
		f.Close()
	}
	_ = os.Chtimes(part, now, now) // 고아 정리가 rename 직후의 파일을 묵은 것으로 보지 않게 한다
	final := s.attachPath(id)
	if err := os.Rename(part, final); err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	syncDir(s.cfg.FilesDir)
	syncDir(s.uploadsDir())
	a := store.Attachment{ID: id, Person: c.person, SessionID: c.sess.ID, SessionName: c.sess.Name, Name: u.Name, Size: u.Size, SHA256: u.SHA256,
		Type: "application/octet-stream", Kind: "binary", Created: now, ExpiresAt: now.Add(store.LargeUnlinkedTTL)}
	err = s.db.Update(func(tx *store.Tx) error {
		if err := tx.FinishUpload(id, c.person, a); err != nil {
			return err
		}
		return tx.Audit(c.person, "attachment.upload", id, c.ip, map[string]any{"size": a.Size, "kind": "binary", "class": store.ClassLarge})
	})
	if err != nil {
		if errors.Is(err, store.ErrUploadGone) { // 그 사이 만료·삭제됐다
			_ = os.Remove(final)
			notFoundUpload(w)
			return
		}
		_ = os.Rename(final, part) // 다시 완료를 요청할 수 있게 되돌린다
		internalErr(w, s.cfg.Logger, err)
		return
	}
	writeJSON(w, http.StatusOK, largeResp(a))
}

// dlpComplete 는 완료 검사에서 토큰 패턴이 나왔을 때의 처리다: 실재 토큰이 있으면 회수하고, 어느 쪽이든 422 로 거부하고 업로드를 지운다.
func (s *Server) dlpComplete(w http.ResponseWriter, c *reqCtx, id string, toks []string) {
	real, err := s.realTokens(toks)
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if len(real) == 0 { // 가짜 패턴뿐이면 회수 트랜잭션에 들어가지 않는다
		s.rejectNoTx(c, "attachment.dlp_blocked", map[string]any{"matches": len(toks)})
		s.dropUpload(id, c.person)
		writeErr(w, errf(http.StatusUnprocessableEntity, "dlp_blocked", "첨부 파일에 baton 토큰 패턴이 있어 거부했다"))
		return
	}
	var wake bool
	var derr *apiError
	err = s.db.Update(func(tx *store.Tx) (err error) {
		wake, derr, err = s.dlpHit(tx, c, c.sess, toks, false, "attachment", "첨부 파일")
		return
	})
	s.dropUpload(id, c.person)
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if wake {
		s.notify.Broadcast()
	}
	writeErr(w, derr)
}

// ---- DELETE /v1/uploads/{id} ----

func (s *Server) handleUploadDelete(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.uploadID(w, r)
	if !ok {
		return
	}
	var owned bool // 소유자 확인이 먼저다(남에게 처리 중 여부를 드러내지 않는다)
	if err := s.db.View(func(tx *store.Tx) error {
		if u, ok, err := tx.UploadByID(id); err != nil || ok {
			owned = ok && u.Person == c.person
			return err
		}
		a, ok, err := tx.AttachmentByID(id)
		owned = ok && a.Class == store.ClassLarge && a.Person == c.person
		return err
	}); err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if !owned {
		notFoundUpload(w)
		return
	}
	if !s.large.tryBusy(id) {
		writeErr(w, errf(http.StatusTooManyRequests, "upload_busy", "이 업로드를 처리 중이다"))
		return
	}
	defer s.large.freeBusy(id)
	var deleted bool
	var file string
	err := s.db.Update(func(tx *store.Tx) (err error) {
		if deleted, err = tx.DeleteUpload(id, c.person); err != nil || deleted {
			file = s.partPath(id)
			return err
		}
		if deleted, err = tx.DeleteUnlinkedLarge(id, c.person); deleted {
			file = s.attachPath(id)
		}
		return err
	})
	switch {
	case err != nil:
		internalErr(w, s.cfg.Logger, err)
	case !deleted:
		notFoundUpload(w)
	default:
		_ = os.Remove(file)
		w.WriteHeader(http.StatusNoContent)
	}
}

// ---- 진척 기반 내려받기 기한 ----

var errDownloadSlow = errors.New("download too slow")

// progressWriter 는 max 가 있으면 요청당 상한 시간을 넘길 때도 끊는다. 쓸 때마다 쓰기 기한을 downloadExtend 만큼 늘리고, downloadExtend 가 지난 뒤 평균 속도가 초당 64KiB 에 못 미치면 끊는다.
// ReadFrom 을 넘기지 않는다(넘기면 sendfile 경로를 타서 쓰기마다 기한을 늘리지 못한다).
type progressWriter struct {
	http.ResponseWriter
	rc    *http.ResponseController
	start time.Time
	n     int64
	max   time.Duration // 0 이면 요청당 상한이 없다
}

func (p *progressWriter) Write(b []byte) (int, error) {
	now := time.Now()
	if p.max > 0 && now.Sub(p.start) > p.max {
		return 0, errDownloadSlow
	}
	if el := now.Sub(p.start); el > downloadExtend && float64(p.n) < minUploadRate*el.Seconds() {
		return 0, errDownloadSlow
	}
	dl := now.Add(downloadExtend)
	if p.max > 0 && p.start.Add(p.max).Before(dl) {
		dl = p.start.Add(p.max)
	}
	_ = p.rc.SetWriteDeadline(dl)
	n, err := p.ResponseWriter.Write(b)
	p.n += int64(n)
	return n, err
}

// Unwrap 은 http.ResponseController 가 아래 ResponseWriter 의 기능에 닿게 한다.
func (p *progressWriter) Unwrap() http.ResponseWriter { return p.ResponseWriter }
