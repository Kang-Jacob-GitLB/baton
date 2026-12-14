package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // image.DecodeConfig 가 쓰는 디코더
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"baton/internal/store"
)

// 첨부 파일(docs/FILES-PLAN.md). 내용은 디스크 files/<id>, 메타는 attachments 표.

const (
	maxAttachSize      = 10 << 20  // 파일당
	maxAttachTotalMsg  = 20 << 20  // 메시지당 합계
	maxAttachPerPerson = 200 << 20 // 사람당 살아 있는 총량(미연결 포함)
	attachRateLimit    = 30        // 사람당 10분 업로드 시도
	maxUploadSession   = 1         // 세션당 동시 업로드
	maxUploadPerson    = 1         // 사람당 동시 업로드
	maxUploadTotal     = 6         // 서버 전체 동시 업로드
	maxImagePixels     = 25_000_000
	maxGIFFrames       = 300
	minUploadRate      = 64 << 10 // 초당 최소 전송량(느린 업로드가 슬롯을 오래 쥐지 못하게 한다)

	maxAttachNameRunes = 100

	uploadReadBase   = 30 * time.Second
	uploadReadPerMiB = 2 * time.Second
	uploadReadMax    = 180 * time.Second

	attachOrphanGrace = time.Hour // 행이 없는 파일을 지우기 전에 기다리는 시간(업로드 도중 파일을 지우지 않는다)
)

var attachIDRe = regexp.MustCompile(`^[0-9A-Z]{26}$`)

// attachCategory 는 확장자별 내용 판정 종류다.
const (
	catText = "text"
	catPNG  = "png"
	catJPEG = "jpeg"
	catGIF  = "gif"
	catPDF  = "pdf"
	catZIP  = "zip"
	catGZIP = "gzip"
	catTAR  = "tar"
)

var extCategory = func() map[string]string {
	m := map[string]string{
		"png": catPNG, "jpg": catJPEG, "jpeg": catJPEG, "gif": catGIF, "pdf": catPDF,
		"zip": catZIP, "gz": catGZIP, "tgz": catGZIP, "tar": catTAR,
	}
	for _, e := range strings.Fields(`txt md log csv json yaml yml toml diff patch xml ini conf
		go py js mjs ts tsx jsx java kt c h cc cpp hpp cs rs rb php pl lua swift sql sh bash zsh css scss`) {
		m[e] = catText
	}
	return m
}()

// classifyAttachment 는 확장자와 내용이 맞는 허용 형식인지 판정한다. 맞으면 MIME 과 큰 분류(kind)를 돌려준다.
func classifyAttachment(name string, data []byte) (mimeType, kind string, aerr *apiError) {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
	cat, ok := extCategory[ext]
	if !ok {
		return "", "", errf(http.StatusUnsupportedMediaType, "unsupported_type", "허용하지 않는 파일 형식이다(텍스트·코드, png·jpg·gif, pdf, zip·tar·gz 만 받는다)")
	}
	mismatch := func() *apiError {
		return errf(http.StatusUnsupportedMediaType, "unsupported_type", "파일 내용이 확장자와 맞지 않는다")
	}
	detected := ""
	if len(data) > 0 {
		detected = http.DetectContentType(data[:min(len(data), 512)])
	}
	switch cat {
	case catText:
		if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
			return "", "", errf(http.StatusUnsupportedMediaType, "unsupported_type", "텍스트 파일이 아니다(NUL 이 있거나 UTF-8 이 아니다)")
		}
		return "text/plain", "text", nil
	case catPNG, catJPEG, catGIF:
		want := map[string]string{catPNG: "image/png", catJPEG: "image/jpeg", catGIF: "image/gif"}[cat]
		if detected != want {
			return "", "", mismatch()
		}
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
			return "", "", errf(http.StatusUnsupportedMediaType, "unsupported_type", "이미지를 해석하지 못했다")
		}
		if int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
			return "", "", errf(http.StatusRequestEntityTooLarge, "too_large", "이미지 픽셀 수가 상한(2천5백만)을 넘는다")
		}
		if cat == catGIF {
			if n, ok := gifFrames(data); !ok || n > maxGIFFrames {
				return "", "", errf(http.StatusUnsupportedMediaType, "unsupported_type", "GIF 를 해석하지 못했거나 프레임이 너무 많다(300 이하)")
			}
		}
		return want, "image", nil
	case catPDF:
		if !bytes.HasPrefix(data, []byte("%PDF-")) {
			return "", "", mismatch()
		}
		return "application/pdf", "pdf", nil
	case catZIP:
		if detected != "application/zip" {
			return "", "", mismatch()
		}
		return "application/zip", "archive", nil
	case catGZIP:
		if detected != "application/x-gzip" {
			return "", "", mismatch()
		}
		return "application/gzip", "archive", nil
	case catTAR:
		if len(data) < 262 || string(data[257:262]) != "ustar" {
			return "", "", mismatch()
		}
		return "application/x-tar", "archive", nil
	}
	return "", "", mismatch()
}

// sanitizeAttachName 은 업로드 이름을 저장 형태로 바꾼다: 경로 성분·제어 문자를 지우고 무해화한다. 비면 ok=false.
func sanitizeAttachName(raw string) (string, bool) {
	name := strings.ReplaceAll(raw, "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = neutralize(stripControl(name))
	name = strings.Trim(name, " .")
	if name == "" {
		return "", false
	}
	if utf8.RuneCountInString(name) > maxAttachNameRunes {
		r := []rune(name)
		ext := filepath.Ext(name)
		keep := maxAttachNameRunes - utf8.RuneCountInString(ext)
		if keep < 1 || keep >= len(r) {
			return "", false
		}
		name = string(r[:keep]) + ext
	}
	return name, true
}

func (s *Server) attachPath(id string) string { return filepath.Join(s.cfg.FilesDir, id) }

// uploadReadWindow 는 size 바이트 본문을 읽는 데 주는 기한이다. 30초 + MiB 당 2초(올림), 상한 180초.
func uploadReadWindow(size int64) time.Duration {
	mib := (size + 1<<20 - 1) >> 20
	d := uploadReadBase + time.Duration(mib)*uploadReadPerMiB
	if d > uploadReadMax || d < uploadReadBase {
		return uploadReadMax
	}
	return d
}

func (s *Server) acquireUpload(sid int64, person string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.uploading[sid] >= maxUploadSession || s.uploadingPerson[person] >= maxUploadPerson || s.uploadingTotal >= maxUploadTotal {
		return false
	}
	s.uploading[sid]++
	s.uploadingPerson[person]++
	s.uploadingTotal++
	return true
}

func (s *Server) releaseUpload(sid int64, person string) {
	s.mu.Lock()
	if s.uploading[sid]--; s.uploading[sid] <= 0 {
		delete(s.uploading, sid)
	}
	if s.uploadingPerson[person]--; s.uploadingPerson[person] <= 0 {
		delete(s.uploadingPerson, person)
	}
	s.uploadingTotal--
	s.mu.Unlock()
}

type uploadResp struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	Type      string `json:"type"`
	ExpiresAt string `json:"expires_at"`
	Class     string `json:"class"`
}

// attachJSON 은 메시지에 달린 첨부의 읽기 모양이다.
type attachJSON struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Type    string `json:"type"`
	SHA256  string `json:"sha256"`
	Expired bool   `json:"expired"`
	Class   string `json:"class"` // normal|large
}

func attachJSONs(as []store.Attachment, now time.Time) []attachJSON {
	if len(as) == 0 {
		return nil
	}
	out := make([]attachJSON, 0, len(as))
	for _, a := range as {
		class := a.Class
		if class == "" {
			class = store.ClassNormal
		}
		out = append(out, attachJSON{ID: a.ID, Name: a.Name, Size: a.Size, Type: a.Type, SHA256: a.SHA256, Expired: a.Expired(now), Class: class})
	}
	return out
}

// legacyFilesNote 는 기능을 알리지 않은 세션에게 첨부가 있다는 사실을 본문 끝 한 줄로 알린다(옛 플러그인은 첨부를 받지 못한다).
// files 가 없으면 첨부 전체 개수를, files 는 있고 files-large 가 없으면 대용량 개수만 알리고 대용량을 첨부 목록에서 뺀다
// (남는 첨부가 없으면 목록 자체가 빠진다). 이미 배포된 플러그인이 대용량을 메모리로 받는 길을 막으려는 것이다.
func legacyFilesNote(sess store.Session, m *store.Message) {
	if len(m.Attachments) == 0 {
		return
	}
	if !sess.HasFeature("files") {
		m.Text += fmt.Sprintf("\n\n[baton] 이 메시지에 첨부 %d개가 있다. 플러그인을 업데이트해야 받을 수 있다", len(m.Attachments))
		return
	}
	if sess.HasFeature("files-large") {
		return
	}
	keep := make([]store.Attachment, 0, len(m.Attachments))
	for _, a := range m.Attachments {
		if a.Class != store.ClassLarge {
			keep = append(keep, a)
		}
	}
	if n := len(m.Attachments) - len(keep); n > 0 {
		m.Text += fmt.Sprintf("\n\n[baton] 이 메시지에 대용량 첨부 %d개가 있다. 플러그인을 업데이트해야 받을 수 있다", n)
		m.Attachments = keep
	}
}

func (s *Server) filesDisabled(w http.ResponseWriter) bool {
	if s.cfg.FilesDir != "" {
		return false
	}
	writeErr(w, errf(http.StatusNotFound, "files_disabled", "서버에 파일 전송이 켜져 있지 않다"))
	return true
}

// handleUpload 는 POST /v1/attachments?name=… 다. 본문은 raw 바이트이고 Content-Length 가 필수다.
func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	if s.filesDisabled(w) {
		return
	}
	sid := c.sess.ID
	if !s.acquireUpload(sid, c.person) {
		s.rejectNoTx(c, "attachment.rate_limited", map[string]any{"via": "inflight"})
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "동시 업로드가 한도(세션 1, 사람 1, 서버 6)를 넘었다"))
		return
	}
	defer s.releaseUpload(sid, c.person)

	if r.Header.Get("Content-Encoding") != "" {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "Content-Encoding 은 받지 않는다"))
		return
	}
	if r.ContentLength < 0 {
		writeErr(w, errf(http.StatusLengthRequired, "length_required", "Content-Length 가 필요하다"))
		return
	}
	if r.ContentLength == 0 {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "빈 파일은 올릴 수 없다"))
		return
	}
	if r.ContentLength > maxAttachSize {
		writeErr(w, errf(http.StatusRequestEntityTooLarge, "too_large", "파일은 10MiB 이하여야 한다"))
		return
	}
	name, ok := sanitizeAttachName(r.URL.Query().Get("name"))
	if !ok {
		writeErr(w, errf(http.StatusBadRequest, "invalid_request", "name 이 비었거나 확장자가 너무 길다(이름은 100자 이하)"))
		return
	}
	// 사람당 10분 30건. 시도를 센다(본문을 읽기 전에).
	now := s.db.Now()
	if !s.upRate.allow(c.person, now, attachRateLimit) {
		s.rejectNoTx(c, "attachment.rate_limited", map[string]any{"via": "gate"})
		writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "업로드가 한도(사람 10분 30건)를 넘었다"))
		return
	}
	// 용량은 본문을 읽기 전에 한 번 보고(싸게 거절), 저장 때 같은 트랜잭션에서 다시 확인한다.
	var pb, tb int64
	if err := s.db.View(func(tx *store.Tx) (err error) { pb, tb, err = tx.AttachmentUsage(c.person); return }); err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if pb+r.ContentLength > maxAttachPerPerson || tb+r.ContentLength > s.cfg.FilesMax {
		writeErr(w, errf(http.StatusRequestEntityTooLarge, "quota_exceeded", "첨부 보관 용량을 넘는다"))
		return
	}

	rc := http.NewResponseController(w)
	r.Body = http.MaxBytesReader(w, r.Body, r.ContentLength)
	data, err := readUploadBody(rc, r.Body, r.ContentLength)
	if err != nil {
		var mbe *http.MaxBytesError
		switch {
		case errors.As(err, &mbe):
			writeErr(w, errf(http.StatusRequestEntityTooLarge, "too_large", "본문이 Content-Length 보다 크다"))
		case errors.Is(err, errUploadSlow):
			writeErr(w, errf(http.StatusRequestTimeout, "upload_too_slow", "업로드가 너무 느려 끊었다(초당 64KiB 이상 필요)"))
		default:
			writeErr(w, errf(http.StatusBadRequest, "invalid_request", "본문을 끝까지 읽지 못했다"))
		}
		return
	}

	// 형식 판정(허용 목록 + 내용 일치)은 DLP 보다 앞이다: 허용하지 않는 파일은 내용을 보지 않고 거절한다.
	mimeType, kind, aerr := classifyAttachment(name, data)
	if aerr != nil {
		writeErr(w, aerr)
		return
	}
	// DLP: 모든 바이트와 이름에 기존 토큰 검사를 건다(압축 파일 안은 풀지 않으므로 보지 못한다).
	if toks := findTokens(name, string(data)); len(toks) > 0 {
		real, err := s.realTokens(toks[:min(len(toks), maxDLPLookups)])
		if err != nil {
			internalErr(w, s.cfg.Logger, err)
			return
		}
		if len(real) == 0 { // 가짜 패턴뿐이면 트랜잭션에 들어가지 않는다
			s.rejectNoTx(c, "attachment.dlp_blocked", map[string]any{"matches": len(toks)})
			writeErr(w, errf(http.StatusUnprocessableEntity, "dlp_blocked", "첨부 파일에 baton 토큰 패턴이 있어 거부했다"))
			return
		}
		var wake bool
		var derr *apiError
		err = s.db.Update(func(tx *store.Tx) (err error) {
			wake, derr, err = s.dlpHit(tx, c, c.sess, toks, false, "attachment", "첨부 파일")
			return
		})
		if err != nil {
			internalErr(w, s.cfg.Logger, err)
			return
		}
		if wake {
			s.notify.Broadcast()
		}
		writeErr(w, derr)
		return
	}

	// 저장: 임시 파일에 쓰고 fsync 한 뒤 rename, 그다음 DB 행. 행 삽입이 실패하면 파일을 지운다.
	sum := sha256Hex(data)
	id := store.NewULID(now)
	if err := os.MkdirAll(s.cfg.FilesDir, 0o700); err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	final := s.attachPath(id)
	if err := writeFileSync(final, data); err != nil {
		_ = os.Remove(final)
		internalErr(w, s.cfg.Logger, err)
		return
	}
	a := store.Attachment{ID: id, Person: c.person, SessionID: sid, SessionName: c.sess.Name, Name: name, Size: int64(len(data)),
		SHA256: sum, Type: mimeType, Kind: kind, Created: now, ExpiresAt: now.Add(store.AttachmentUnlinkedTTL)}
	if s.beforeAttachInsert != nil {
		s.beforeAttachInsert()
	}
	err = s.db.Update(func(tx *store.Tx) error {
		if err := tx.InsertAttachment(a, maxAttachPerPerson, s.cfg.FilesMax); err != nil {
			return err
		}
		// 감사에는 크기와 종류만 남긴다(이름·sha 는 남기지 않는다).
		return tx.Audit(c.person, "attachment.upload", id, c.ip, map[string]any{"size": a.Size, "kind": kind})
	})
	if err != nil {
		_ = os.Remove(final)
		if errors.Is(err, store.ErrAttachmentQuota) {
			writeErr(w, errf(http.StatusRequestEntityTooLarge, "quota_exceeded", "첨부 보관 용량을 넘는다"))
			return
		}
		internalErr(w, s.cfg.Logger, err)
		return
	}
	writeJSON(w, http.StatusCreated, uploadResp{ID: id, Name: name, Size: a.Size, SHA256: sum, Type: mimeType, ExpiresAt: fmtTime(a.ExpiresAt), Class: store.ClassNormal})
}

// uploadRateCheck 는 진척을 확인하는 주기다(시험이 줄인다).
var uploadRateCheck = 10 * time.Second

var errUploadSlow = errors.New("upload too slow")

// errDst 는 readUploadStream 이 본문이 아니라 목적지(dst)에 쓰다 난 오류를 감싼다(디스크 가득 참 등).
type errDst struct{ err error }

func (e *errDst) Error() string { return e.err.Error() }
func (e *errDst) Unwrap() error { return e.err }

// readUploadStream 은 body 에서 size 바이트를 읽어 dst 에 흘려 쓴다(32KiB 버퍼 하나만 쓴다). 전체 기한(window)과 별개로
// 10초마다 진척을 보고 초당 64KiB 에 못 미치면 끊는다. 본문이 size 보다 길면 *http.MaxBytesError, dst 오류는 *errDst 다.
func readUploadStream(rc *http.ResponseController, body io.Reader, size int64, window time.Duration, dst io.Writer) error {
	start := time.Now()
	overall := start.Add(window)
	chunk := make([]byte, 32<<10)
	var got int64
	for got < size {
		next := time.Now().Add(uploadRateCheck)
		if next.After(overall) {
			next = overall
		}
		_ = rc.SetReadDeadline(next)
		n, err := body.Read(chunk)
		if n > 0 {
			if _, werr := dst.Write(chunk[:n]); werr != nil {
				return &errDst{werr}
			}
			got += int64(n)
		}
		if got >= size {
			break
		}
		if el := time.Since(start); el >= uploadRateCheck && float64(got) < minUploadRate*el.Seconds() {
			return errUploadSlow
		}
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) && time.Now().Before(overall) {
				return errUploadSlow
			}
			return err
		}
	}
	_ = rc.SetReadDeadline(overall)
	var one [1]byte
	if n, _ := body.Read(one[:]); n > 0 { // Content-Length 보다 길다
		return &http.MaxBytesError{Limit: size}
	}
	return nil
}

// readUploadBody 는 size 바이트를 메모리로 읽는다(일반 첨부).
func readUploadBody(rc *http.ResponseController, body io.Reader, size int64) ([]byte, error) {
	buf := bytes.NewBuffer(make([]byte, 0, size))
	if err := readUploadStream(rc, body, size, uploadReadWindow(size), buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// gifFrames 는 GIF 블록을 훑어 프레임(이미지 설명자) 수를 센다. 형식이 깨졌으면 ok=false.
func gifFrames(b []byte) (n int, ok bool) {
	if len(b) < 13 {
		return 0, false
	}
	p := 13
	if b[10]&0x80 != 0 {
		p += 3 << (b[10]&7 + 1)
	}
	skipSub := func() bool {
		for p < len(b) {
			l := int(b[p])
			p++
			if l == 0 {
				return true
			}
			p += l
		}
		return false
	}
	for p < len(b) {
		switch b[p] {
		case 0x3B:
			return n, true
		case 0x21:
			p += 2
			if !skipSub() {
				return n, false
			}
		case 0x2C:
			n++
			if n > maxGIFFrames {
				return n, true // 호출자가 상한 초과로 거절한다
			}
			if p+10 > len(b) {
				return n, false
			}
			f := b[p+9]
			p += 10
			if f&0x80 != 0 {
				p += 3 << (f&7 + 1)
			}
			p++ // LZW 최소 코드 크기
			if !skipSub() {
				return n, false
			}
		default:
			return n, false
		}
	}
	return n, false
}

// writeFileSync 는 같은 디렉터리의 임시 파일에 쓰고 fsync 한 뒤 final 로 rename 한다(0600).
func writeFileSync(final string, data []byte) error {
	tmp := final + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return werr
	}
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if d, err := os.Open(filepath.Dir(final)); err == nil { // 디렉터리 항목도 내려 쓴다(실패해도 파일 자체는 안전하다)
		_ = d.Sync()
		d.Close()
	}
	return nil
}

// handleDownload 는 GET /v1/attachments/{id} 다. 미연결이면 올린 세션만, 연결됐으면 메시지를 볼 수 있는 세션(본문 전원 공개 규칙, CanView)이 받는다.
// 그 밖은 404(존재를 숨긴다).
func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	if s.filesDisabled(w) {
		return
	}
	var a store.Attachment
	allowed := false
	err := s.db.View(func(tx *store.Tx) error {
		var ok bool
		var err error
		a, ok, err = tx.AttachmentByID(r.PathValue("id"))
		if err != nil || !ok {
			return err
		}
		if a.MessageID == "" {
			allowed = a.Person == c.person && a.SessionID == c.sess.ID
			return nil
		}
		m, ok, err := tx.MessageByID(a.MessageID)
		if err != nil || !ok {
			return err
		}
		allowed = tx.CanView(m, c.sess.Name)
		return nil
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if !allowed {
		writeErr(w, errf(http.StatusNotFound, "not_found", "없는 첨부"))
		return
	}
	if a.Class == store.ClassLarge && !c.sess.HasFeature("files-large") { // 옛 플러그인이 대용량을 메모리로 받지 못하게 한다
		writeErr(w, errf(http.StatusConflict, "upgrade_required", "대용량 첨부는 플러그인을 업데이트해야 받을 수 있다"))
		return
	}
	s.serveAttachment(w, r, a, c.person, true)
}

// handleConsoleAttachment 는 GET /console/api/attachments/{id} 다. `<a download>` 로 쓰므로 CSRF 헤더는 면제하고
// 대신 Sec-Fetch-Site 가 있으면 same-origin·none 만 받는다. 메시지를 볼 수 있는 사람(PersonCanView)이 받고 관리자 계정은 거부한다.
func (s *Server) handleConsoleAttachment(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	if s.filesDisabled(w) {
		return
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		writeErr(w, errf(http.StatusForbidden, "cross_site", "다른 사이트에서 내려받을 수 없다"))
		return
	}
	var a store.Attachment
	var aerr *apiError
	allowed := false
	err := s.db.View(func(tx *store.Tx) error {
		if aerr = adminNoMail(tx, c.person); aerr != nil {
			return nil
		}
		var ok bool
		var err error
		a, ok, err = tx.AttachmentByID(r.PathValue("id"))
		if err != nil || !ok || a.MessageID == "" { // 미연결 업로드는 올린 세션 것이라 콘솔에는 없다
			return err
		}
		allowed, err = tx.PersonCanView(a.MessageID, c.person)
		return err
	})
	if err != nil {
		internalErr(w, s.cfg.Logger, err)
		return
	}
	if aerr != nil {
		writeErr(w, aerr)
		return
	}
	if !allowed {
		writeErr(w, errf(http.StatusNotFound, "not_found", "없는 첨부"))
		return
	}
	s.serveAttachment(w, r, a, c.person, false)
}

// serveAttachment 는 권한을 통과한 첨부를 내려준다. 내용은 항상 내려받기용(octet-stream, attachment)이고 브라우저가 해석하지 못하게 막는다.
func (s *Server) serveAttachment(w http.ResponseWriter, r *http.Request, a store.Attachment, person string, capped bool) {
	if a.Expired(s.db.Now()) || !attachIDRe.MatchString(a.ID) {
		writeErr(w, errf(http.StatusGone, "attachment_expired", "보존 기간이 지나 내용이 지워졌다"))
		return
	}
	large := a.Class == store.ClassLarge
	if large {
		if !s.large.acquireDownload(person) {
			w.Header().Set("Retry-After", "5")
			writeErr(w, errf(http.StatusTooManyRequests, "rate_limited", "대용량 내려받기 동시 처리 한도를 넘었다"))
			return
		}
		defer s.large.releaseDownload(person)
	}
	f, err := os.Open(s.attachPath(a.ID))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeErr(w, errf(http.StatusGone, "attachment_expired", "첨부 내용이 없다"))
		} else {
			internalErr(w, s.cfg.Logger, err)
		}
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	disp := mime.FormatMediaType("attachment", map[string]string{"filename": a.Name})
	if disp == "" {
		disp = "attachment"
	}
	h.Set("Content-Disposition", disp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "private, no-store")
	h.Set("ETag", `"`+a.SHA256+`"`)
	h.Set("X-Attachment-SHA256", a.SHA256)
	if large { // 크기에 비례한 고정 기한은 1GiB 에 맞지 않는다: 쓸 때마다 기한을 늘리고 평균 속도가 모자라면 끊는다
		pw := &progressWriter{ResponseWriter: w, rc: http.NewResponseController(w), start: time.Now()}
		if capped { // /v1 세션은 Range 로 이어 받으니 요청당 상한을 둔다. 브라우저(콘솔)는 이어받기가 보장되지 않아 진척 기한만 쓴다
			pw.max = largeDownloadMax
		}
		http.ServeContent(pw, r, "", a.Created, f)
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(distWriteWindow(a.Size)))
	http.ServeContent(w, r, "", a.Created, f)
}

// sweepFiles 는 기한이 지난 첨부를 정리한다: 행을 지우거나 내용 삭제로 표시하고, 디스크 파일을 지우고, 행이 없는 오래된 파일(고아)도 지운다.
func (s *Server) sweepFiles() {
	if s.cfg.FilesDir == "" {
		return
	}
	var files, parts []string
	err := s.db.Update(func(tx *store.Tx) (err error) {
		if files, err = tx.SweepAttachments(); err != nil { // 한 번에 store.SweepAttachmentBatch 건까지(나머지는 다음 스윕)
			return err
		}
		parts, err = tx.SweepUploads() // 만료한 대용량 업로드(예약 쿼터가 풀린다)
		return err
	})
	if err != nil {
		s.cfg.Logger.Printf("첨부 정리 실패: %v", err)
		return
	}
	for _, id := range files {
		if attachIDRe.MatchString(id) {
			_ = os.Remove(s.attachPath(id))
		}
	}
	for _, id := range parts {
		if attachIDRe.MatchString(id) && !s.large.isBusy(id) { // 처리 중이면 두고, 1시간 고아 정리가 맡는다
			_ = os.Remove(s.partPath(id))
		}
	}
	// 고아 파일 정리는 디렉터리 전체를 읽으므로 쓰기 트랜잭션 밖에서, 1시간에 한 번만 한다.
	now := s.db.Now()
	s.mu.Lock()
	due := now.Sub(s.lastOrphanSweep) >= attachOrphanGrace
	if due {
		s.lastOrphanSweep = now
	}
	s.mu.Unlock()
	if !due {
		return
	}
	var live, liveUp map[string]bool
	if err := s.db.View(func(tx *store.Tx) (err error) {
		if live, err = tx.LiveAttachmentIDs(); err != nil {
			return err
		}
		liveUp, err = tx.LiveUploadIDs()
		return err
	}); err != nil {
		s.cfg.Logger.Printf("첨부 정리 실패: %v", err)
		return
	}
	ents, err := os.ReadDir(s.cfg.FilesDir)
	if err != nil {
		return // 디렉터리가 아직 없으면 올린 파일이 없다
	}
	cutoff := s.db.Now().Add(-attachOrphanGrace)
	for _, e := range ents {
		name := e.Name()
		id := strings.TrimSuffix(name, ".tmp")
		if e.IsDir() || !attachIDRe.MatchString(id) || live[id] && name == id || s.large.isBusy(id) { // 완료 중인 대용량(rename 뒤 행 삽입 전)은 건드리지 않는다
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(s.cfg.FilesDir, name))
		}
	}
	// 대용량 조각 파일: 업로드 행이 없고 1시간 넘게 묵은 .part 를 지운다.
	ents, err = os.ReadDir(s.uploadsDir())
	if err != nil {
		return
	}
	for _, e := range ents {
		id, ok := strings.CutSuffix(e.Name(), ".part")
		if e.IsDir() || !ok || !attachIDRe.MatchString(id) || liveUp[id] || s.large.isBusy(id) {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(s.uploadsDir(), e.Name()))
		}
	}
}

// discardAttachments 는 dedup 이 일치해 쓰이지 않게 된 새 미연결 첨부(같은 사람·세션이 올린 것)를 지운다. 실패해도 1시간 만료가 정리한다.
func (s *Server) discardAttachments(tx *store.Tx, c *reqCtx, sess store.Session, ids []string) {
	if len(ids) == 0 || len(ids) > store.MaxMessageAttachments {
		return
	}
	files, err := tx.DiscardUnlinked(ids, c.person, sess.ID)
	if err != nil {
		return
	}
	c.discard = append(c.discard, files...) // 파일은 커밋 뒤에 지운다(runSend). 실패하면 고아 정리가 맡는다
}

// removeAttachFiles 는 커밋이 끝난 뒤 첨부 파일을 지운다.
func (s *Server) removeAttachFiles(ids []string) {
	for _, id := range ids {
		if attachIDRe.MatchString(id) {
			_ = os.Remove(s.attachPath(id))
		}
	}
}

// validateLinks 는 발송 요청의 attachments 를 확인한다: 같은 사람·같은 세션이 올린 미연결 첨부이고 기한 전이며 개수·합계가 한도 안이어야 한다.
// 이유를 구분하지 않고 모두 같은 400 invalid_attachment 로 답한다(남의 첨부 id 존재를 드러내지 않는다).
func (s *Server) validateLinks(tx *store.Tx, c *reqCtx, sess store.Session, ids []string) ([]store.Attachment, *apiError) {
	if len(ids) == 0 {
		return nil, nil
	}
	bad := errf(http.StatusBadRequest, "invalid_attachment", "첨부를 쓸 수 없다(없거나 남의 것이거나 이미 달았거나 만료됐다)")
	if c.console || len(ids) > store.MaxMessageAttachments {
		return nil, bad
	}
	for _, id := range ids {
		if !attachIDRe.MatchString(id) {
			return nil, bad
		}
	}
	as, ok, err := tx.LinkableAttachments(ids, c.person, sess.ID, tx.Now())
	if err != nil {
		s.cfg.Logger.Printf("내부 오류: %v", err)
		return nil, errf(http.StatusInternalServerError, "internal", "서버 내부 오류")
	}
	if !ok {
		return nil, bad
	}
	var total int64
	for _, a := range as {
		if a.Class != store.ClassLarge { // 합계 20MiB 는 일반 첨부끼리만 센다(대용량은 개수 상한과 사람·서버 쿼터가 막는다)
			total += a.Size
		}
	}
	if total > maxAttachTotalMsg {
		return nil, errf(http.StatusRequestEntityTooLarge, "too_large", "첨부 합계는 20MiB 이하여야 한다")
	}
	return as, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// linkJSON 은 방금 단 첨부의 응답 모양이다.
func linkJSON(as []store.Attachment, now time.Time) []attachJSON { return attachJSONs(as, now) }

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
