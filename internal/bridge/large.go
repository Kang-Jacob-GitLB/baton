package bridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"

	"baton/internal/client"
)

// 대용량 첨부(10MiB 초과 1GiB 이하)의 한도와 시간. 시험에서 줄일 수 있도록 변수로 둔다.
var (
	largeThreshold int64 = maxAttachFile // 이보다 크면 대용량 경로로 올린다
	maxLargeFile   int64 = 1 << 30       // 파일 하나의 상한
	maxLargeTotal  int64 = 2 << 30       // 한 호출의 대용량 합계 상한(서버의 사람당 상한과 같다)

	// largeCallBudget 은 send·reply·attachment_save 한 호출이 전송에 쓰는 시간이다. 넘으면 진행률을 돌려주고 멈춘다.
	// BATON_LARGE_BUDGET(Go duration)으로 바꿀 수 있다.
	largeCallBudget = budgetFromEnv(os.Getenv("BATON_LARGE_BUDGET"))

	// retryBackoff 는 조각 올리기·이어 받기의 재시도 간격이다. 길이가 곧 최대 재시도 횟수다.
	retryBackoff = []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second}

	chunkTimeout = 180 * time.Second // 조각 하나를 올리는 시간 한도

	dlpWindow  = 1 << 20 // 로컬 DLP 가 한 번에 훑는 크기
	dlpOverlap = 4 << 10 // 창 사이에 겹치는 크기(경계에 걸친 토큰을 잡는다)
)

const (
	defaultLargeBudget = 10 * time.Minute
	minLargeBudget     = 30 * time.Second
	maxLargeBudget     = 60 * time.Minute
	maxChunkSize       = 64 << 20 // 서버가 정한 조각 크기의 상한(버퍼 하나를 이만큼 잡는다)
	minChunkSize       = 64 << 10 // 하한(너무 작으면 요청 수만 폭증한다)
	stateMaxAge        = 8 * 24 * time.Hour
)

// budgetFromEnv 는 BATON_LARGE_BUDGET 값을 읽는다. 비었거나 해석하지 못하거나 30초~60분 밖이면 기본값(10분)이다.
func budgetFromEnv(v string) time.Duration {
	d, err := time.ParseDuration(v)
	if err != nil || d < minLargeBudget || d > maxLargeBudget {
		return defaultLargeBudget
	}
	return d
}

// callBudget 은 한 호출의 시간 예산이다. 이 호출에서 조각을 하나라도 올렸을 때만 초과로 본다(호출마다 적어도 한 걸음은 나아간다).
type callBudget struct {
	start  time.Time
	worked bool
}

func (b *callBudget) over() bool { return b.worked && time.Since(b.start) > largeCallBudget }

// progressErr 는 한 호출의 시간 예산을 다 써서 멈췄다는 진행 보고다(실패가 아니다. isError 로 돌려주되 "baton 호출 실패" 를 붙이지 않는다).
type progressErr struct{ msg string }

func (e *progressErr) Error() string { return e.msg }

var (
	errNoLarge = errors.New("서버가 대용량 첨부를 모른다(서버 업데이트 필요)")
	// errUploadGone 은 서버가 그 업로드를 모른다(만료·정리)는 신호다. 상태를 버리고 처음부터 다시 올린다.
	errUploadGone = errors.New("baton: 서버에 업로드가 없다")
)

func errChanged(rel string) error {
	return fmt.Errorf("파일이 올리는 도중 바뀌어 올리기를 취소했다: %s. 파일을 고정한 뒤 다시 호출하면 처음부터 올린다", rel)
}

// uploadState 는 이어 올리기를 위해 PC 에 남기는 기록이다($BATON_DATA/uploads/<키>.json). 세션이 아니라 PC 단위다.
type uploadState struct {
	UploadID string `json:"upload_id"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
	MtimeNS  int64  `json:"mtime_ns"`
	Path     string `json:"path"`
	Name     string `json:"name"`
	Created  string `json:"created"`
}

// uploadResp 는 서버의 UploadState 응답(POST·GET /v1/uploads)이다.
type uploadResp struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	ChunkSize int64  `json:"chunk_size"`
	Chunks    int    `json:"chunks"`
	Received  []int  `json:"received"`
}

// valid 는 서버 응답이 이 파일에 대한 올바른 업로드 상태인지 본다.
// 완료된 업로드는 조각 정보가 없을 수 있어(서버가 업로드 행을 지운 뒤다) id·크기만 본다.
func (u uploadResp) valid(size int64) bool {
	if !attachIDRe.MatchString(u.ID) { // 서버가 준 id 는 경로·URL 에 쓰이므로 ULID 형식이어야 한다
		return false
	}
	if u.State == "complete" {
		return u.Size == 0 || u.Size == size
	}
	return u.Size == size && u.ChunkSize >= minChunkSize && u.ChunkSize <= maxChunkSize &&
		int64(u.Chunks) == (size+u.ChunkSize-1)/u.ChunkSize
}

func (s *Server) stateDir() string { return filepath.Join(s.cfg.DataDir, "uploads") }

// statePath 는 파일의 실경로에 대응하는 상태 파일 경로다. 크기·수정 시각은 상태 JSON 안에 있고,
// 달라졌으면 옛 업로드를 서버에서 지우고 새로 시작한다(경로마다 상태 파일은 하나라 쌓이지 않는다).
func (s *Server) statePath(a attachInfo) string {
	sum := sha256.Sum256([]byte(a.abs))
	return filepath.Join(s.stateDir(), hex.EncodeToString(sum[:])[:32]+".json")
}

func loadState(sp string) (uploadState, bool) {
	b, err := os.ReadFile(sp)
	if err != nil {
		return uploadState{}, false
	}
	var st uploadState
	if json.Unmarshal(b, &st) != nil || !attachIDRe.MatchString(st.UploadID) || st.SHA256 == "" {
		return uploadState{}, false
	}
	return st, true
}

// pruneStates 는 오래된 상태 파일을 지운다(서버의 업로드 보관은 24시간이라 8일이면 모두 죽은 기록이다).
func (s *Server) pruneStates() {
	ents, err := os.ReadDir(s.stateDir())
	if err != nil {
		return
	}
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > stateMaxAge {
			_ = os.Remove(filepath.Join(s.stateDir(), e.Name()))
		}
	}
}

// scanLarge 는 파일을 한 번 훑어 sha256 을 구하고 로컬 DLP 를 건다. 서버와 같게, 원문 창과 정규화한 창 둘 다에서
// dlpOverlap 만큼 꼬리를 겹쳐 경계에 걸친 토큰(0폭 문자로 퍼뜨린 것 포함)을 잡는다.
// 읽은 양이 size 와 다르면(훑는 도중 파일이 바뀜) errChanged 다.
func scanLarge(a attachInfo) (string, error) {
	h := sha256.New()
	r := io.NewSectionReader(a.f, 0, a.size+1)
	buf := make([]byte, dlpWindow)
	var rawTail, normTail, carry []byte
	total := int64(0)
	tailOf := func(b []byte) []byte { return append([]byte(nil), b[max(0, len(b)-dlpOverlap):]...) }
	for last := false; !last; {
		n, err := io.ReadFull(r, buf)
		if err != nil {
			if err != io.EOF && err != io.ErrUnexpectedEOF {
				return "", err
			}
			last = true
		}
		chunk := buf[:n]
		h.Write(chunk)
		total += int64(n)
		raw := append(append([]byte(nil), rawTail...), chunk...)
		if tokenRe.Match(raw) {
			return "", errDLPToken(a.rel)
		}
		rawTail = tailOf(raw)
		// 정규화는 룬 단위라, 창 끝에 걸친 불완전한 룬은 다음 창으로 넘긴다.
		pend := append(carry, chunk...)
		cut := len(pend)
		if !last {
			cut = completeRunes(pend)
		}
		norm := append(append([]byte(nil), normTail...), dlpNormalize(string(pend[:cut]))...)
		carry = append([]byte(nil), pend[cut:]...)
		if tokenRe.Match(norm) {
			return "", errDLPToken(a.rel)
		}
		normTail = tailOf(norm)
	}
	if total != a.size {
		return "", errChanged(a.rel)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// completeRunes 는 b 에서 끝의 불완전한 UTF-8 룬을 뺀 길이다.
func completeRunes(b []byte) int {
	for i := len(b) - 1; i >= max(0, len(b)-utf8.UTFMax+1); i-- {
		if utf8.RuneStart(b[i]) {
			if !utf8.FullRune(b[i:]) {
				return i
			}
			break
		}
	}
	return len(b)
}

// uploadLarge 는 대용량 파일 하나를 올리고 첨부 id 와 상태 파일 경로를 돌려준다.
// bud 는 이 호출의 시간 예산이다. 예산을 넘으면 *progressErr 로 멈추고, 다시 호출하면 빠진 조각만 올린다.
func (s *Server) uploadLarge(ctx context.Context, cl *client.Client, c callCtx, a attachInfo, bud *callBudget) (string, string, error) {
	sp := s.statePath(a)
	s.pruneStates()
	for range 2 {
		id, err := s.uploadLargeOnce(ctx, cl, c, a, sp, bud)
		if errors.Is(err, errUploadGone) {
			_ = os.Remove(sp)
			continue
		}
		return id, sp, err
	}
	return "", sp, errors.New("서버가 올리던 업로드를 계속 잃어버린다. 잠시 뒤 다시 시도하라")
}

func isAPIStatus(err error, status int) bool {
	var ae *client.APIError
	return errors.As(err, &ae) && ae.Status == status
}

func apiCode(err error) string {
	var ae *client.APIError
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

func (s *Server) uploadLargeOnce(ctx context.Context, cl *client.Client, c callCtx, a attachInfo, sp string, bud *callBudget) (string, error) {
	key := c.st.SessionKey
	if bud.over() { // 앞 파일이 예산을 썼다: 이 파일은 다음 호출에서 시작한다
		return "", &progressErr{fmt.Sprintf("메시지는 아직 보내지 않았다: %s 는 이번 호출에서 시작하지 못했다(시간 예산). 같은 호출을 같은 인자로 다시 하면 이어서 올린다.", field(a.name))}
	}
	var (
		st  uploadState
		us  uploadResp
		has bool
	)
	if st, has = loadState(sp); has {
		stale := false // 파일이 바뀌었거나 서버 상태가 이 파일과 맞지 않아 옛 업로드를 버린다
		if st.Size != a.size || st.MtimeNS != a.mtime {
			stale = true
		} else {
			err := cl.Do(ctx, "GET", "/v1/uploads/"+url.PathEscape(st.UploadID), key, nil, &us)
			switch {
			case isRouteMissing(err):
				return "", errNoLarge
			case isAPIStatus(err, http.StatusNotFound):
				has = false // 서버가 이미 모른다: 지울 것이 없다
			case err != nil:
				return "", err
			case !us.valid(a.size) || us.ID != st.UploadID || (us.SHA256 != "" && us.SHA256 != st.SHA256):
				stale = true
			}
		}
		if stale {
			s.dropUpload(ctx, cl, key, "/v1/uploads/"+url.PathEscape(st.UploadID), sp)
			has = false
		} else if !has {
			_ = os.Remove(sp)
		}
	}
	if !has {
		sum, err := scanLarge(a)
		if err != nil {
			return "", err
		}
		req := map[string]any{"name": a.name, "size": a.size, "sha256": sum}
		us = uploadResp{}
		if err := cl.Do(ctx, "POST", "/v1/uploads", key, req, &us); err != nil {
			if isRouteMissing(err) {
				return "", errNoLarge
			}
			return "", err
		}
		if !us.valid(a.size) {
			return "", errors.New("서버의 업로드 응답이 올바르지 않다")
		}
		st = uploadState{UploadID: us.ID, SHA256: sum, Size: a.size, MtimeNS: a.mtime, Path: a.abs, Name: a.name, Created: time.Now().UTC().Format(time.RFC3339)}
		b, _ := json.Marshal(st)
		if err := client.WriteFile0600(sp, b); err != nil {
			s.dropUpload(ctx, cl, key, "/v1/uploads/"+url.PathEscape(us.ID), sp) // 기록 없이는 이어 올릴 수 없다
			return "", fmt.Errorf("이어 올리기 기록을 쓸 수 없다: %w", err)
		}
	}

	base := "/v1/uploads/" + url.PathEscape(st.UploadID)
	// 서버가 조각을 다 받았다고 믿지 않으면(409 upload_incomplete) 상태를 다시 읽어 한 번 더 돈다.
	for round := 0; round < 2; round++ {
		if round > 0 {
			us = uploadResp{}
			if err := cl.Do(ctx, "GET", base, key, nil, &us); err != nil {
				if isAPIStatus(err, http.StatusNotFound) {
					return "", errUploadGone
				}
				return "", err
			}
			if !us.valid(a.size) {
				return "", errors.New("서버의 업로드 응답이 올바르지 않다")
			}
		}
		if us.State != "complete" {
			if err := s.putMissing(ctx, cl, key, a, us, base, sp, bud); err != nil {
				return "", err
			}
			if fi, err := a.f.Stat(); err != nil || fi.Size() != a.size || fi.ModTime().UnixNano() != a.mtime {
				s.dropUpload(ctx, cl, key, base, sp)
				return "", errChanged(a.rel)
			}
		}
		var resp struct {
			ID string `json:"id"`
		}
		var err error
		for attempt := 0; ; attempt++ { // 같은 업로드를 다른 호출이 만지는 중(429 upload_busy)이거나 서버가 바쁘면 기다린다
			err = cl.Do(ctx, "POST", base+"/complete", key, map[string]any{}, &resp)
			if err == nil || ctx.Err() != nil || attempt >= len(retryBackoff) || !retryableErr(err) {
				break
			}
			if werr := sleepCtx(ctx, backoffWait(attempt, err)); werr != nil {
				return "", werr
			}
		}
		switch {
		case err == nil:
			if !attachIDRe.MatchString(resp.ID) {
				return "", errors.New("서버 응답의 첨부 id 가 올바르지 않다")
			}
			return resp.ID, nil
		case isRouteMissing(err):
			return "", errNoLarge
		case apiCode(err) == "upload_incomplete":
			continue
		case apiCode(err) == "sha256_mismatch":
			_ = os.Remove(sp) // 서버가 업로드를 지웠다
			return "", errChanged(a.rel)
		case apiCode(err) == "executable_rejected", apiCode(err) == "dlp_blocked":
			_ = os.Remove(sp) // 서버가 업로드를 지웠다
			return "", err
		case isAPIStatus(err, http.StatusNotFound):
			return "", errUploadGone
		}
		return "", err
	}
	return "", errors.New("서버가 조각을 다 받았다고 확인해 주지 않는다. 잠시 뒤 다시 시도하라")
}

// dropUpload 는 서버의 업로드와 PC 의 상태를 정리한다(서버 오류는 무시한다. 이미 없을 수 있다).
func (s *Server) dropUpload(ctx context.Context, cl *client.Client, key, base, sp string) {
	_ = cl.Do(ctx, "DELETE", base, key, nil, nil)
	_ = os.Remove(sp)
}

// putMissing 은 서버에 없는 조각만 올린다. 조각 하나를 올릴 때마다 시간 예산을 보고, 넘으면 진행률로 멈춘다(한 호출에 적어도 한 조각은 올린다).
func (s *Server) putMissing(ctx context.Context, cl *client.Client, key string, a attachInfo, us uploadResp, base, sp string, bud *callBudget) error {
	have := make(map[int]bool, len(us.Received))
	for _, i := range us.Received {
		if i >= 0 && i < us.Chunks {
			have[i] = true
		}
	}
	progress := func() error {
		var done int64
		for i := range have {
			done += min(us.ChunkSize, a.size-int64(i)*us.ChunkSize)
		}
		return &progressErr{fmt.Sprintf("메시지는 아직 보내지 않았다: %s %d/%dMiB(조각 %d/%d). 같은 호출을 같은 인자로 다시 하면 이어 올린 뒤 보낸다(서버 보관 24시간).",
			field(a.name), done>>20, (a.size+(1<<20)-1)>>20, len(have), us.Chunks)}
	}
	var buf []byte
	for idx := 0; idx < us.Chunks; idx++ {
		if have[idx] {
			continue
		}
		off := int64(idx) * us.ChunkSize
		n := min(us.ChunkSize, a.size-off)
		if buf == nil {
			buf = make([]byte, us.ChunkSize)
		}
		if _, err := a.f.ReadAt(buf[:n], off); err != nil {
			return fmt.Errorf("파일을 읽을 수 없다: %s: %w", a.rel, err)
		}
		err := s.putChunk(ctx, cl, key, base, idx, buf[:n])
		if err != nil {
			if ctx.Err() != nil && !errors.Is(err, context.Canceled) { // 호출 한도가 먼저 끝났다: 올린 만큼은 서버에 남아 있다
				return progress()
			}
			switch {
			case isRouteMissing(err):
				return errNoLarge
			case isAPIStatus(err, http.StatusNotFound):
				return errUploadGone
			case apiCode(err) == "chunk_conflict", apiCode(err) == "sha256_mismatch":
				s.dropUpload(ctx, cl, key, base, sp)
				return errChanged(a.rel)
			case apiCode(err) == "executable_rejected":
				s.dropUpload(ctx, cl, key, base, sp)
			}
			return err
		}
		have[idx] = true
		bud.worked = true
		if len(have) < us.Chunks && bud.over() {
			return progress()
		}
	}
	return nil
}

// putChunk 는 조각 하나를 올린다. 네트워크 오류·5xx·408·429 와 조각 sha 불일치(전송 중 깨짐)는 백오프로 다시 시도한다.
func (s *Server) putChunk(ctx context.Context, cl *client.Client, key, base string, idx int, data []byte) error {
	sum := sha256.Sum256(data)
	hdr := http.Header{}
	hdr.Set("X-Chunk-SHA256", hex.EncodeToString(sum[:]))
	for attempt := 0; ; attempt++ {
		cctx, cancel := context.WithTimeout(ctx, chunkTimeout)
		err := cl.UploadWith(cctx, "PUT", fmt.Sprintf("%s/chunks/%d", base, idx), key, bytes.NewReader(data), int64(len(data)), hdr, nil)
		cancel()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil || attempt >= len(retryBackoff) || !(retryableErr(err) || apiCode(err) == "chunk_sha_mismatch") || isRouteMissing(err) {
			return err
		}
		if werr := sleepCtx(ctx, backoffWait(attempt, err)); werr != nil {
			return werr
		}
	}
}
