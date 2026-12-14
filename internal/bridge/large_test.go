package bridge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// 시험이 빠르게 돌도록 재시도 대기를 없앤다.
func fastRetry(t *testing.T) {
	t.Helper()
	old := retryBackoff
	retryBackoff = []time.Duration{0, 0, 0, 0, 0}
	t.Cleanup(func() { retryBackoff = old })
}

// setBudget 은 한 호출의 시간 예산을 바꾼다.
func setBudget(t *testing.T, d time.Duration) {
	t.Helper()
	old := largeCallBudget
	largeCallBudget = d
	t.Cleanup(func() { largeCallBudget = old })
}

// sparse 는 앞뒤에 표지가 있는 size 바이트 희소 파일을 만든다.
func sparse(t *testing.T, p string, size int64) {
	t.Helper()
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	f.WriteAt([]byte("HEAD"), 0)
	f.WriteAt([]byte("TAIL"), size-4)
}

// 대용량 문턱을 64KiB 로 줄인다. 시험은 bigSize(문턱을 조금 넘는 크기)와 조각 크기 smallChunk 로 큰 파일 없이 같은 경로를 돈다.
const (
	bigSize    = 150 << 10
	smallChunk = 64 << 10 // bigSize 는 3조각(64K, 64K, 22K)
)

func smallLarge(t *testing.T) {
	t.Helper()
	old := largeThreshold
	largeThreshold = 64 << 10
	t.Cleanup(func() { largeThreshold = old })
}

// fakeID 는 서버가 만드는 ULID 형식(26자 대문자·숫자)의 업로드 id 다.
func fakeID(n int) string { return fmt.Sprintf("%026d", n) }

type fakeUpload struct {
	name     string
	size     int64
	sha      string
	chunks   map[int][]byte
	complete bool
}

// fakeLarge 는 설계서 2절의 대용량 업로드 계약을 흉내 내는 가짜 서버다.
type fakeLarge struct {
	t         *testing.T
	mu        sync.Mutex
	chunkSize int64
	ups       map[string]*fakeUpload
	reqs      []string // "METHOD 경로"
	creates   int
	puts      []int
	deletes   int
	completes int
	posted    map[string]any
	normal    []string // 일반 첨부 이름

	// 장애 주입
	createErr  func() (int, string) // 만들기에 줄 오류(상태, 본문). nil 이면 정상
	putErr     func(idx int) (int, string)
	completeFn func() (int, string)
	normalErr  func(name string) (int, string)
	msgErr     bool   // 메시지 POST 를 500 으로 거절한다
	badID      string // 만들기 응답에 줄 이상한 업로드 id
	msgInvalid bool   // 메시지 POST 를 400 invalid_attachment 로 거절한다
	bareDone   bool   // 완료된 업로드의 GET 에서 조각 필드를 뺀다(서버가 업로드 행을 지운 뒤의 모양)
}

func newFakeLarge(t *testing.T, chunk int64) *fakeLarge {
	return &fakeLarge{t: t, chunkSize: chunk, ups: map[string]*fakeUpload{}}
}

func (f *fakeLarge) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.reqs {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

func jsonErr(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"error":%q,"message":"x"}`, code)
}

func (f *fakeLarge) state(id string, u *fakeUpload) map[string]any {
	recv := []int{}
	for i := range u.chunks {
		recv = append(recv, i)
	}
	sort.Ints(recv)
	st := "uploading"
	if u.complete {
		st = "complete"
		if f.bareDone {
			return map[string]any{"id": id, "state": st, "name": u.name, "size": u.size, "sha256": u.sha}
		}
	}
	return map[string]any{"id": id, "state": st, "name": u.name, "size": u.size, "sha256": u.sha, "chunk_size": f.chunkSize,
		"chunks": int((u.size + f.chunkSize - 1) / f.chunkSize), "received": recv}
}

func (f *fakeLarge) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, r.Method+" "+r.URL.Path)
	p := r.URL.Path
	switch {
	case r.Method == "POST" && p == "/v1/uploads":
		if f.createErr != nil {
			st, code := f.createErr()
			if code == "" { // JSON 이 아닌 404(옛 서버)
				http.NotFound(w, r)
				return
			}
			jsonErr(w, st, code)
			return
		}
		var req struct {
			Name   string `json:"name"`
			Size   int64  `json:"size"`
			SHA256 string `json:"sha256"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		f.creates++
		id := fakeID(f.creates)
		if f.badID != "" {
			id = f.badID
		}
		u := &fakeUpload{name: req.Name, size: req.Size, sha: req.SHA256, chunks: map[int][]byte{}}
		f.ups[id] = u
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(f.state(id, u))
	case r.Method == "GET" && strings.HasPrefix(p, "/v1/uploads/"):
		u := f.ups[strings.TrimPrefix(p, "/v1/uploads/")]
		if u == nil {
			jsonErr(w, 404, "not_found")
			return
		}
		json.NewEncoder(w).Encode(f.state(strings.TrimPrefix(p, "/v1/uploads/"), u))
	case r.Method == "PUT" && strings.Contains(p, "/chunks/"):
		rest := strings.TrimPrefix(p, "/v1/uploads/")
		id, idxs, _ := strings.Cut(rest, "/chunks/")
		idx, _ := strconv.Atoi(idxs)
		u := f.ups[id]
		if u == nil {
			jsonErr(w, 404, "not_found")
			return
		}
		if f.putErr != nil {
			if st, code := f.putErr(idx); code != "" {
				io.Copy(io.Discard, r.Body)
				jsonErr(w, st, code)
				return
			}
		}
		b, _ := io.ReadAll(r.Body)
		sum := sha256.Sum256(b)
		want := min(f.chunkSize, u.size-int64(idx)*f.chunkSize)
		if r.ContentLength != int64(len(b)) || int64(len(b)) != want || hex.EncodeToString(sum[:]) != r.Header.Get("X-Chunk-SHA256") || r.Header.Get("X-Baton-Session") != "abc" {
			f.t.Errorf("조각 %d: len=%d cl=%d want=%d sha=%q", idx, len(b), r.ContentLength, want, r.Header.Get("X-Chunk-SHA256"))
			jsonErr(w, 400, "chunk_size_mismatch")
			return
		}
		u.chunks[idx] = b
		f.puts = append(f.puts, idx)
		json.NewEncoder(w).Encode(map[string]any{"index": idx, "received_count": len(u.chunks)})
	case r.Method == "POST" && strings.HasSuffix(p, "/complete"):
		f.completes++
		id := strings.TrimSuffix(strings.TrimPrefix(p, "/v1/uploads/"), "/complete")
		u := f.ups[id]
		if u == nil {
			jsonErr(w, 404, "not_found")
			return
		}
		if f.completeFn != nil {
			if st, code := f.completeFn(); code != "" {
				jsonErr(w, st, code)
				return
			}
		}
		if int64(len(u.chunks))*f.chunkSize < u.size && int64(len(u.chunks)) < (u.size+f.chunkSize-1)/f.chunkSize {
			jsonErr(w, 409, "upload_incomplete")
			return
		}
		h := sha256.New()
		for i := 0; i < len(u.chunks); i++ {
			h.Write(u.chunks[i])
		}
		if hex.EncodeToString(h.Sum(nil)) != u.sha {
			jsonErr(w, 422, "sha256_mismatch")
			return
		}
		u.complete = true
		json.NewEncoder(w).Encode(map[string]any{"id": id, "name": u.name, "size": u.size, "sha256": u.sha, "class": "large"})
	case r.Method == "DELETE" && strings.HasPrefix(p, "/v1/uploads/"):
		f.deletes++
		delete(f.ups, strings.TrimPrefix(p, "/v1/uploads/"))
		w.WriteHeader(204)
	case r.Method == "POST" && p == "/v1/attachments":
		name := r.URL.Query().Get("name")
		io.Copy(io.Discard, r.Body)
		if f.normalErr != nil {
			if st, code := f.normalErr(name); code != "" {
				jsonErr(w, st, code)
				return
			}
		}
		f.normal = append(f.normal, name)
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"id": "N" + strconv.Itoa(len(f.normal)), "name": name})
	case r.Method == "POST" && p == "/v1/messages" && f.msgInvalid:
		jsonErr(w, 400, "invalid_attachment")
	case r.Method == "POST" && p == "/v1/messages" && f.msgErr:
		jsonErr(w, 500, "internal")
	case r.Method == "POST" && p == "/v1/messages":
		json.NewDecoder(r.Body).Decode(&f.posted)
		w.WriteHeader(201)
		n := 0
		if ids, ok := f.posted["attachments"].([]any); ok {
			n = len(ids)
		}
		atts := make([]map[string]any, n)
		for i := range atts {
			atts[i] = map[string]any{"id": "x", "name": "f"}
		}
		json.NewEncoder(w).Encode(map[string]any{"id": "M1", "thread_id": "M1", "to": []string{"grace"}, "attachments": atts})
	default:
		f.t.Errorf("예상 밖 요청 %s %s", r.Method, p)
		w.WriteHeader(500)
	}
}

func sendArgs(attach string) string {
	return `{"session_ref":"` + sid + `","to":["grace"],"kind":"info","subject":"s","text":"t","attach":` + attach + `}`
}

func stateFiles(t *testing.T, s *Server) []string {
	t.Helper()
	ents, _ := os.ReadDir(filepath.Join(s.cfg.DataDir, "uploads"))
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// R1: 10MiB+1 바이트 파일도 send 로 보낼 수 있다(수정 전에는 "상한(10MiB)을 넘는다"로 실패).
func TestLargeSendUploadsChunks(t *testing.T) {
	f := newFakeLarge(t, 4<<20)
	s, cwd := liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "fw.lu5"), maxAttachFile+1)
	out, isErr := callText(t, s, "send", sendArgs(`["fw.lu5"]`))
	if isErr || !strings.Contains(out, "첨부 1개") {
		t.Fatalf("isError=%v %s", isErr, out)
	}
	if f.creates != 1 || fmt.Sprint(f.puts) != "[0 1 2]" || f.completes != 1 {
		t.Fatalf("creates=%d puts=%v completes=%d", f.creates, f.puts, f.completes)
	}
	if ids, _ := f.posted["attachments"].([]any); len(ids) != 1 || ids[0] != fakeID(1) {
		t.Fatalf("attachments: %v", f.posted)
	}
	if got := f.ups[fakeID(1)].sha; got == "" {
		t.Error("sha256 을 선언하지 않았다")
	}
	if len(stateFiles(t, s)) != 0 {
		t.Errorf("메시지를 보낸 뒤에도 이어 올리기 기록이 남았다: %v", stateFiles(t, s))
	}
}

// 예산을 넘으면 진행률을 돌려주고 메시지를 보내지 않는다. 같은 호출은 빠진 조각만 올리고(새 Server 인스턴스에서도) 생성을 다시 하지 않는다.
func TestLargeBudgetResume(t *testing.T) {
	smallLarge(t)
	setBudget(t, 0)
	f := newFakeLarge(t, smallChunk)
	s, cwd := liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "fw.lu5"), bigSize)

	out, isErr := callText(t, s, "send", sendArgs(`["fw.lu5"]`))
	if !isErr || !strings.Contains(out, "메시지는 아직 보내지 않았다") || !strings.Contains(out, "fw.lu5 0/1MiB(조각 1/3)") || strings.Contains(out, "호출 실패") {
		t.Fatalf("진행률: isError=%v %s", isErr, out)
	}
	if f.posted != nil || fmt.Sprint(f.puts) != "[0]" || len(stateFiles(t, s)) != 1 {
		t.Fatalf("posted=%v puts=%v state=%v", f.posted, f.puts, stateFiles(t, s))
	}
	// 재시작(새 인스턴스)해도 이어 올린다.
	s2 := NewServer(s.cfg)
	out, isErr = callText(t, s2, "send", sendArgs(`["fw.lu5"]`))
	if !isErr || !strings.Contains(out, "조각 2/3") || fmt.Sprint(f.puts) != "[0 1]" {
		t.Fatalf("두 번째: isError=%v puts=%v %s", isErr, f.puts, out)
	}
	out, isErr = callText(t, s2, "send", sendArgs(`["fw.lu5"]`))
	if isErr || !strings.Contains(out, "첨부 1개") {
		t.Fatalf("세 번째: isError=%v %s", isErr, out)
	}
	if f.creates != 1 || fmt.Sprint(f.puts) != "[0 1 2]" || f.completes != 1 || f.posted == nil {
		t.Fatalf("creates=%d puts=%v completes=%d posted=%v", f.creates, f.puts, f.completes, f.posted)
	}
	if len(stateFiles(t, s)) != 0 {
		t.Errorf("기록이 남았다: %v", stateFiles(t, s))
	}
}

// 서버가 업로드를 잊었으면(404 not_found) 기록을 버리고 처음부터 올린다.
func TestLargeResumeServerForgot(t *testing.T) {
	smallLarge(t)
	setBudget(t, 0)
	f := newFakeLarge(t, smallChunk)
	s, cwd := liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "fw.lu5"), bigSize)
	callText(t, s, "send", sendArgs(`["fw.lu5"]`))
	f.mu.Lock()
	f.ups = map[string]*fakeUpload{} // 서버가 만료로 지웠다
	f.mu.Unlock()
	setBudget(t, time.Hour)
	out, isErr := callText(t, s, "send", sendArgs(`["fw.lu5"]`))
	if isErr || f.creates != 2 {
		t.Fatalf("isError=%v creates=%d %s", isErr, f.creates, out)
	}
}

// 올리는 도중 파일이 바뀌면(조각 충돌·전체 sha 불일치) 상태를 지우고 알린다.
func TestLargeFileChanged(t *testing.T) {
	smallLarge(t)
	f := newFakeLarge(t, smallChunk)
	f.putErr = func(idx int) (int, string) {
		if idx == 1 {
			return 409, "chunk_conflict"
		}
		return 0, ""
	}
	s, cwd := liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "fw.lu5"), bigSize)
	out, isErr := callText(t, s, "send", sendArgs(`["fw.lu5"]`))
	if !isErr || !strings.Contains(out, "올리는 도중 바뀌어") || f.deletes != 1 || len(stateFiles(t, s)) != 0 || f.posted != nil {
		t.Fatalf("충돌: isError=%v deletes=%d state=%v %s", isErr, f.deletes, stateFiles(t, s), out)
	}

	f2 := newFakeLarge(t, smallChunk)
	f2.completeFn = func() (int, string) { return 422, "sha256_mismatch" }
	s2, cwd2 := liveSetup(t, f2.serve)
	sparse(t, filepath.Join(cwd2, "fw.lu5"), bigSize)
	out, isErr = callText(t, s2, "send", sendArgs(`["fw.lu5"]`))
	if !isErr || !strings.Contains(out, "올리는 도중 바뀌어") || len(stateFiles(t, s2)) != 0 || f2.posted != nil {
		t.Fatalf("sha 불일치: isError=%v state=%v %s", isErr, stateFiles(t, s2), out)
	}
}

// 올린 뒤 완료 전에 파일이 바뀌면 완료하지 않고 취소한다.
func TestLargeFileChangedBeforeComplete(t *testing.T) {
	smallLarge(t)
	f := newFakeLarge(t, smallChunk)
	s, cwd := liveSetup(t, f.serve)
	p := filepath.Join(cwd, "fw.lu5")
	sparse(t, p, bigSize)
	f.putErr = func(idx int) (int, string) {
		if idx == 2 { // 마지막 조각을 올리는 중에 파일이 바뀐다
			future := time.Now().Add(time.Hour)
			os.Chtimes(p, future, future)
		}
		return 0, ""
	}
	out, isErr := callText(t, s, "send", sendArgs(`["fw.lu5"]`))
	if !isErr || !strings.Contains(out, "올리는 도중 바뀌어") || f.completes != 0 || f.deletes != 1 {
		t.Fatalf("isError=%v completes=%d deletes=%d %s", isErr, f.completes, f.deletes, out)
	}
}

func TestLargeServerErrors(t *testing.T) {
	smallLarge(t)
	// 실행 파일 거부(415): 안내 문구, 일반 재시도 없음.
	f := newFakeLarge(t, smallChunk)
	f.createErr = func() (int, string) { return 415, "executable_rejected" }
	s, cwd := liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "a.exe"), bigSize)
	out, isErr := callText(t, s, "send", sendArgs(`["a.exe"]`))
	if !isErr || !strings.Contains(out, "executable_rejected") || !strings.Contains(out, "실행 파일") || f.posted != nil {
		t.Fatalf("415: isError=%v %s", isErr, out)
	}
	// 옛 서버(JSON 이 아닌 404).
	f = newFakeLarge(t, smallChunk)
	f.createErr = func() (int, string) { return 404, "" }
	s, cwd = liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "fw.lu5"), bigSize)
	out, isErr = callText(t, s, "send", sendArgs(`["fw.lu5"]`))
	if !isErr || !strings.Contains(out, "서버가 대용량 첨부를 모른다(서버 업데이트 필요)") || f.posted != nil {
		t.Fatalf("옛 서버: isError=%v %s", isErr, out)
	}
	// 쿼터 초과 등 다른 오류는 그대로 보인다.
	f = newFakeLarge(t, smallChunk)
	f.createErr = func() (int, string) { return 413, "quota_exceeded" }
	s, cwd = liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "fw.lu5"), bigSize)
	if out, isErr = callText(t, s, "send", sendArgs(`["fw.lu5"]`)); !isErr || !strings.Contains(out, "quota_exceeded") {
		t.Fatalf("쿼터: isError=%v %s", isErr, out)
	}
}

// 일시 오류(5xx·429)는 다시 시도해 이어 간다. 영구 오류(400)는 재시도하지 않는다.
func TestLargeChunkRetry(t *testing.T) {
	smallLarge(t)
	fastRetry(t)
	f := newFakeLarge(t, smallChunk)
	fails := 0
	f.putErr = func(idx int) (int, string) {
		if idx == 1 && fails < 3 {
			fails++
			if fails == 1 {
				return 503, "unavailable"
			}
			return 429, "upload_busy"
		}
		return 0, ""
	}
	s, cwd := liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "fw.lu5"), bigSize)
	out, isErr := callText(t, s, "send", sendArgs(`["fw.lu5"]`))
	if isErr || fails != 3 || fmt.Sprint(f.puts) != "[0 1 2]" {
		t.Fatalf("isError=%v fails=%d puts=%v %s", isErr, fails, f.puts, out)
	}
	// 5번을 넘기면 포기한다(6번째 시도까지).
	f = newFakeLarge(t, smallChunk)
	n := 0
	f.putErr = func(idx int) (int, string) { n++; return 503, "unavailable" }
	s, cwd = liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "fw.lu5"), bigSize)
	if out, isErr = callText(t, s, "send", sendArgs(`["fw.lu5"]`)); !isErr || n != 6 {
		t.Fatalf("포기: isError=%v n=%d %s", isErr, n, out)
	}
	if len(stateFiles(t, s)) != 1 {
		t.Error("실패한 뒤 이어 올릴 기록을 남기지 않았다")
	}
	// 400 은 재시도하지 않는다.
	f = newFakeLarge(t, smallChunk)
	n = 0
	f.putErr = func(idx int) (int, string) { n++; return 400, "chunk_size_mismatch" }
	s, cwd = liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "fw.lu5"), bigSize)
	if _, isErr = callText(t, s, "send", sendArgs(`["fw.lu5"]`)); !isErr || n != 1 {
		t.Fatalf("400: isError=%v n=%d", isErr, n)
	}
}

// 대용량을 먼저 끝내고 일반 첨부를 올린 뒤 메시지를 보낸다. 첨부 순서는 인자 순서를 지킨다.
func TestLargeMixedOrder(t *testing.T) {
	smallLarge(t)
	f := newFakeLarge(t, smallChunk)
	s, cwd := liveSetup(t, f.serve)
	write(t, filepath.Join(cwd, "a.txt"), "작은 것")
	sparse(t, filepath.Join(cwd, "fw.lu5"), bigSize)
	out, isErr := callText(t, s, "send", sendArgs(`["a.txt","fw.lu5"]`))
	if isErr {
		t.Fatal(out)
	}
	var kinds []string
	for _, r := range f.reqs {
		switch {
		case strings.HasPrefix(r, "POST /v1/uploads") && strings.HasSuffix(r, "/complete"):
			kinds = append(kinds, "complete")
		case r == "POST /v1/attachments":
			kinds = append(kinds, "normal")
		case r == "POST /v1/messages":
			kinds = append(kinds, "message")
		}
	}
	if fmt.Sprint(kinds) != "[complete normal message]" {
		t.Fatalf("순서: %v", kinds)
	}
	if ids, _ := f.posted["attachments"].([]any); len(ids) != 2 || ids[0] != "N1" || ids[1] != fakeID(1) {
		t.Fatalf("첨부 순서: %v", f.posted["attachments"])
	}
	// 대용량이 예산 때문에 멈추면 일반 첨부는 올리지 않는다.
	setBudget(t, 0)
	f = newFakeLarge(t, smallChunk)
	s, cwd = liveSetup(t, f.serve)
	write(t, filepath.Join(cwd, "a.txt"), "작은 것")
	sparse(t, filepath.Join(cwd, "fw.lu5"), bigSize)
	if _, isErr = callText(t, s, "send", sendArgs(`["a.txt","fw.lu5"]`)); !isErr || len(f.normal) != 0 {
		t.Fatalf("일반 첨부가 먼저 올라갔다: isError=%v %v", isErr, f.normal)
	}
}

// 허용 확장자인데 내용이 맞지 않아 일반 경로가 거절하면(415 unsupported_type) 대용량으로 우회하지 않고 오류로 끝낸다.
// 허용 목록 밖 확장자는 처음부터 대용량 경로로 가므로 일반 경로를 거치지 않는다.
func TestNormalRejectionIsNotRerouted(t *testing.T) {
	f := newFakeLarge(t, 1<<20)
	f.normalErr = func(string) (int, string) { return 415, "unsupported_type" }
	s, cwd := liveSetup(t, f.serve)
	write(t, filepath.Join(cwd, "notes.txt"), "x")
	out, isErr := callText(t, s, "send", sendArgs(`["notes.txt"]`))
	if !isErr || f.creates != 0 || !strings.Contains(out, "unsupported_type") || f.posted != nil {
		t.Fatalf("isError=%v creates=%d %s", isErr, f.creates, out)
	}
	sparse(t, filepath.Join(cwd, "fw.lu5"), 2<<20)
	out, isErr = callText(t, s, "send", sendArgs(`["fw.lu5"]`))
	if isErr || f.creates != 1 || f.completes != 1 || len(f.normal) != 0 {
		t.Fatalf("비허용 확장자: isError=%v creates=%d %s", isErr, f.creates, out)
	}
}

// 로컬 DLP 는 창 경계에 걸친 토큰도 잡고, 서버에는 아무것도 보내지 않는다.
func TestLargeLocalDLPAcrossWindows(t *testing.T) {
	smallLarge(t)
	oldW, oldO := dlpWindow, dlpOverlap
	dlpWindow, dlpOverlap = 4096, 128
	t.Cleanup(func() { dlpWindow, dlpOverlap = oldW, oldO })
	f := newFakeLarge(t, smallChunk)
	s, cwd := liveSetup(t, f.serve)
	p := filepath.Join(cwd, "fw.lu5")
	sparse(t, p, bigSize)
	tok := "btk_alice_" + strings.Repeat("A", 43)
	fh, _ := os.OpenFile(p, os.O_WRONLY, 0)
	fh.WriteAt([]byte(tok), int64(dlpWindow)-20) // 첫 창의 끝에 걸친다
	fh.Close()
	out, isErr := callText(t, s, "send", sendArgs(`["fw.lu5"]`))
	if !isErr || !strings.Contains(out, "토큰 패턴") || len(f.reqs) != 0 {
		t.Fatalf("isError=%v reqs=%v %s", isErr, f.reqs, out)
	}
	if len(stateFiles(t, s)) != 0 {
		t.Error("DLP 에 걸렸는데 기록이 남았다")
	}
}

func TestLargeLimits(t *testing.T) {
	smallLarge(t)
	f := newFakeLarge(t, smallChunk)
	s, cwd := liveSetup(t, f.serve)
	old := maxLargeFile
	maxLargeFile = bigSize + 50
	t.Cleanup(func() { maxLargeFile = old })
	sparse(t, filepath.Join(cwd, "big.bin"), bigSize+100)
	if out, isErr := callText(t, s, "send", sendArgs(`["big.bin"]`)); !isErr || !strings.Contains(out, "상한(1GiB)") || len(f.reqs) != 0 {
		t.Fatalf("1GiB 초과: isError=%v %s", isErr, out)
	}
	oldT := maxLargeTotal
	maxLargeTotal = 2*bigSize + 10
	t.Cleanup(func() { maxLargeTotal = oldT })
	sparse(t, filepath.Join(cwd, "a.bin"), bigSize)
	sparse(t, filepath.Join(cwd, "b.bin"), bigSize)
	sparse(t, filepath.Join(cwd, "c.bin"), bigSize)
	if out, isErr := callText(t, s, "send", sendArgs(`["a.bin","b.bin","c.bin"]`)); !isErr || !strings.Contains(out, "합계가 상한(2GiB)") || len(f.reqs) != 0 {
		t.Fatalf("합계: isError=%v %s", isErr, out)
	}
}

// 이미 완료된 업로드로 재개해도 다시 올리지 않는다: 대용량 둘 + 예산 0(호출마다 한 조각), 완료 응답에 조각 필드가 없어도 같다.
func TestLargeResumeCompletedUploads(t *testing.T) {
	smallLarge(t)
	setBudget(t, 0)
	f := newFakeLarge(t, smallChunk)
	f.bareDone = true
	s, cwd := liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "a.bin"), bigSize)
	sparse(t, filepath.Join(cwd, "b.bin"), bigSize+10)
	calls := 0
	for ; calls < 12; calls++ {
		out, isErr := callText(t, s, "send", sendArgs(`["a.bin","b.bin"]`))
		if !isErr {
			break
		}
		if !strings.Contains(out, "메시지는 아직 보내지 않았다") {
			t.Fatalf("호출 %d: %s", calls, out)
		}
	}
	if f.posted == nil || f.creates != 2 || len(f.puts) != 6 {
		t.Fatalf("calls=%d posted=%v creates=%d puts=%v", calls, f.posted != nil, f.creates, f.puts)
	}
	if ids, _ := f.posted["attachments"].([]any); len(ids) != 2 || ids[0] != fakeID(1) || ids[1] != fakeID(2) {
		t.Fatalf("첨부: %v", f.posted["attachments"])
	}
	if len(stateFiles(t, s)) != 0 {
		t.Errorf("기록이 남았다: %v", stateFiles(t, s))
	}
}

// 올리기를 마친 뒤 메시지 발송이 실패해도 다시 호출하면 올린 것을 다시 올리지 않고 완료만 확인한다.
func TestLargeResumeAfterMessageFailure(t *testing.T) {
	smallLarge(t)
	f := newFakeLarge(t, smallChunk)
	f.bareDone = true
	f.msgErr = true
	s, cwd := liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "fw.lu5"), bigSize)
	if out, isErr := callText(t, s, "send", sendArgs(`["fw.lu5"]`)); !isErr {
		t.Fatalf("발송 실패가 성공으로 보였다: %s", out)
	}
	if len(stateFiles(t, s)) != 1 {
		t.Fatalf("발송 실패 뒤 기록을 지웠다: %v", stateFiles(t, s))
	}
	f.mu.Lock()
	f.msgErr = false
	f.mu.Unlock()
	if out, isErr := callText(t, s, "send", sendArgs(`["fw.lu5"]`)); isErr {
		t.Fatalf("재호출: %s", out)
	}
	if f.creates != 1 || len(f.puts) != 3 || f.posted == nil || len(stateFiles(t, s)) != 0 {
		t.Fatalf("creates=%d puts=%v posted=%v state=%v", f.creates, f.puts, f.posted != nil, stateFiles(t, s))
	}
}

func TestBudgetFromEnv(t *testing.T) {
	for _, c := range []struct {
		in   string
		want time.Duration
	}{
		{"", defaultLargeBudget}, {"abc", defaultLargeBudget}, {"5s", defaultLargeBudget}, {"2h", defaultLargeBudget},
		{"30s", 30 * time.Second}, {"90s", 90 * time.Second}, {"45m", 45 * time.Minute}, {"60m", time.Hour},
	} {
		if got := budgetFromEnv(c.in); got != c.want {
			t.Errorf("%q: %v want %v", c.in, got, c.want)
		}
	}
}

func TestCallTimeoutLarge(t *testing.T) {
	s, cwd := liveSetup(t, func(w http.ResponseWriter, r *http.Request) {})
	sparse(t, filepath.Join(cwd, "big.bin"), maxAttachFile+1)
	write(t, filepath.Join(cwd, "s.txt"), "x")
	mk := func(attach string) callCtx {
		var args map[string]json.RawMessage
		json.Unmarshal([]byte(`{"attach":`+attach+`}`), &args)
		return callCtx{sid: sid, args: args}
	}
	if got, want := s.callTimeout("send", mk(`["big.bin"]`)), largeCallBudget+2*time.Minute; got != want {
		t.Errorf("send 대용량: %v want %v", got, want)
	}
	if got, want := s.callTimeout("reply", mk(`["s.txt","big.bin"]`)), largeCallBudget+2*time.Minute; got != want {
		t.Errorf("reply 섞임: %v want %v", got, want)
	}
	if got, want := s.callTimeout("attachment_save", mk(`[]`)), largeCallBudget+time.Minute; got != want {
		t.Errorf("attachment_save: %v want %v", got, want)
	}
	if got := s.callTimeout("attachment_view", mk(`[]`)); got != saveCallTimeout {
		t.Errorf("attachment_view: %v", got)
	}
}

func TestFrameLargeClass(t *testing.T) {
	out := renderFrame("inbox", "x", []Message{{ID: "M", Attachments: []Attachment{
		{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", Name: "a.txt", Size: 1, Type: "text/plain"},
		{ID: "A2", Name: "fw.lu5", Size: 20 << 20, Type: "application/octet-stream", Class: "large"},
	}}})
	lines := strings.Split(out, "\n")
	var a1, a2 string
	for _, l := range lines {
		if strings.Contains(l, "id=01ARZ3NDEKTSV4RRFFQ69G5FAV") {
			a1 = l
		}
		if strings.Contains(l, "id=A2") {
			a2 = l
		}
	}
	if strings.Contains(a1, "class=") || !strings.HasSuffix(a2, " class=large") {
		t.Errorf("a1=%q a2=%q", a1, a2)
	}
}

func TestErrTextLargeHints(t *testing.T) {
	for code, want := range map[string]string{
		"executable_rejected":  "실행 파일",
		"upgrade_required":     "업데이트",
		"upload_incomplete":    "이어 올린다",
		"sha256_mismatch":      "sha256",
		"too_many_uploads":     "최대 4개",
		"insufficient_storage": "디스크",
	} {
		s, cwd := liveSetup(t, func(w http.ResponseWriter, r *http.Request) { jsonErr(w, 413, code) })
		write(t, filepath.Join(cwd, "a.txt"), "x")
		out, isErr := callText(t, s, "send", sendArgs(`["a.txt"]`))
		if !isErr || !strings.Contains(out, code) || !strings.Contains(out, want) {
			t.Errorf("%s: %s", code, out)
		}
	}
}

// ---- attachment_save / attachment_view ----

// rangeServer 는 content 를 ServeContent 로 내려주는 서버다(Range·If-Range 를 처리한다). hook 이 true 를 돌려주면 직접 응답한 것이다.
type rangeServer struct {
	mu     sync.Mutex
	reqs   []string // "Range=… If-Range=…"
	calls  int
	hook   func(w http.ResponseWriter, r *http.Request, call int) bool
	sum    string
	header bool
}

func newRangeServer(t *testing.T, content string, cached bool, meta map[string]any) (*Server, *rangeServer) {
	t.Helper()
	sum := sha256.Sum256([]byte(content))
	rs := &rangeServer{sum: hex.EncodeToString(sum[:]), header: true}
	m := map[string]any{"id": "01ARZ3NDEKTSV4RRFFQ69G5FAV", "name": "fw.lu5", "size": len(content), "type": "application/octet-stream", "sha256": rs.sum, "class": "large"}
	for k, v := range meta {
		m[k] = v
	}
	mb, _ := json.Marshal(m)
	s := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/inbox" {
			w.Write([]byte(`{"messages":[{"id":"M1","thread_id":"M1","from":{"person":"bob","session":"bob.ws.web#1"},"kind":"info","subject":"s","text":"t","attachments":[` + string(mb) + `]}]}`))
			return
		}
		if r.URL.Path != "/v1/attachments/01ARZ3NDEKTSV4RRFFQ69G5FAV" {
			t.Errorf("예상 밖 경로 %s", r.URL.Path)
			return
		}
		rs.mu.Lock()
		rs.calls++
		call := rs.calls
		rs.reqs = append(rs.reqs, "Range="+r.Header.Get("Range")+" If-Range="+r.Header.Get("If-Range"))
		hook := rs.hook
		rs.mu.Unlock()
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": "fw.lu5"}))
		w.Header().Set("ETag", `"`+rs.sum+`"`)
		w.Header().Set("X-Attachment-SHA256", rs.sum)
		if hook != nil && hook(w, r, call) {
			return
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(content))
	})
	if cached {
		if _, isErr := callText(t, s, "inbox", `{"session_ref":"`+sid+`"}`); isErr {
			t.Fatal("inbox 실패")
		}
	}
	return s, rs
}

// abortAfter 는 요청한 범위의 앞 절반만 보내고 연결을 끊는다.
func abortAfter(w http.ResponseWriter, r *http.Request, content string) {
	start := 0
	if rg := strings.TrimPrefix(r.Header.Get("Range"), "bytes="); rg != r.Header.Get("Range") {
		start, _ = strconv.Atoi(strings.TrimSuffix(rg, "-"))
	}
	rest := content[start:]
	if start > 0 {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(content)-1, len(content)))
		w.Header().Set("Content-Length", strconv.Itoa(len(rest)))
		w.WriteHeader(206)
	} else {
		w.Header().Set("Content-Length", strconv.Itoa(len(rest)))
	}
	w.Write([]byte(rest[:len(rest)/2]))
	w.(http.Flusher).Flush()
	panic(http.ErrAbortHandler)
}

func saveArgs() string { return `{"session_ref":"` + sid + `","id":"01ARZ3NDEKTSV4RRFFQ69G5FAV"}` }

// R2·R4: 10MiB+1 바이트 첨부를 저장하고(수정 전: "첨부 크기가 올바르지 않다"), 다시 저장하면 멱등이다(수정 전: sha 불일치).
func TestAttachmentSaveLargeAndIdempotent(t *testing.T) {
	content := strings.Repeat("a", maxAttachFile+1)
	s, rs := newRangeServer(t, content, true, nil)
	out, isErr := callText(t, s, "attachment_save", saveArgs())
	want := filepath.Join(s.cfg.DataDir, "received", "01ARZ3NDEKTSV4RRFFQ69G5FAV", "fw.lu5")
	if isErr || !strings.Contains(out, want) {
		t.Fatalf("isError=%v %.300s", isErr, out)
	}
	if fi, err := os.Stat(want); err != nil || fi.Size() != int64(len(content)) {
		t.Fatalf("저장 크기: %v %v", fi, err)
	}
	ents, _ := os.ReadDir(filepath.Dir(want))
	if len(ents) != 1 {
		t.Errorf("임시·잠금 파일이 남았다: %v", ents)
	}
	out, isErr = callText(t, s, "attachment_save", saveArgs())
	if isErr || !strings.Contains(out, "이미 저장돼 있다") || rs.calls != 1 {
		t.Fatalf("멱등: isError=%v calls=%d %.300s", isErr, rs.calls, out)
	}
}

// 받다가 끊겨도 같은 호출 안에서 Range 로 이어 받는다(If-Range 는 따옴표 ETag).
func TestAttachmentSaveResumesWithinCall(t *testing.T) {
	fastRetry(t)
	content := strings.Repeat("0123456789", 5000)
	s, rs := newRangeServer(t, content, true, nil)
	rs.hook = func(w http.ResponseWriter, r *http.Request, call int) bool {
		if call <= 3 {
			abortAfter(w, r, content)
		}
		return false
	}
	out, isErr := callText(t, s, "attachment_save", saveArgs())
	if isErr {
		t.Fatalf("%s", out)
	}
	if b, _ := os.ReadFile(filepath.Join(s.cfg.DataDir, "received", "01ARZ3NDEKTSV4RRFFQ69G5FAV", "fw.lu5")); string(b) != content {
		t.Fatalf("내용이 다르다(%d바이트)", len(b))
	}
	if len(rs.reqs) != 4 || rs.reqs[0] != "Range= If-Range=" || !strings.HasPrefix(rs.reqs[1], "Range=bytes=25000- If-Range=\""+rs.sum+"\"") {
		t.Fatalf("요청: %q", rs.reqs)
	}
}

// 끊김이 계속되면 .resume 을 두고 오류를 내며, 다음 호출이 그 자리부터 이어 받는다. 최종 이름에는 잘린 파일이 없다.
func TestAttachmentSaveResumesAcrossCalls(t *testing.T) {
	fastRetry(t)
	content := strings.Repeat("abcdefghij", 5000)
	s, rs := newRangeServer(t, content, true, nil)
	aborting := true
	rs.hook = func(w http.ResponseWriter, r *http.Request, call int) bool {
		if aborting {
			abortAfter(w, r, content)
		}
		return false
	}
	dir := filepath.Join(s.cfg.DataDir, "received", "01ARZ3NDEKTSV4RRFFQ69G5FAV")
	if out, isErr := callText(t, s, "attachment_save", saveArgs()); !isErr {
		t.Fatalf("끊긴 내려받기가 성공했다: %s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "fw.lu5")); err == nil {
		t.Fatal("끊긴 뒤 최종 이름이 생겼다")
	}
	part, err := os.Stat(filepath.Join(dir, resumeName))
	if err != nil || part.Size() == 0 || part.Size() >= int64(len(content)) {
		t.Fatalf(".resume: %v %v", part, err)
	}
	if _, err := os.Stat(filepath.Join(dir, lockName)); err == nil {
		t.Error("실패한 호출이 잠금을 남겼다")
	}
	aborting = false
	rs.mu.Lock()
	rs.reqs = nil
	rs.mu.Unlock()
	if out, isErr := callText(t, s, "attachment_save", saveArgs()); isErr {
		t.Fatalf("이어 받기: %s", out)
	}
	if want := fmt.Sprintf("Range=bytes=%d- If-Range=\"%s\"", part.Size(), rs.sum); len(rs.reqs) != 1 || rs.reqs[0] != want {
		t.Fatalf("요청: %q want %q", rs.reqs, want)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "fw.lu5")); string(b) != content {
		t.Error("이어 받은 내용이 다르다")
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Errorf("남은 파일: %v", ents)
	}
}

// 서버가 Range 를 무시하고 200 을 주거나, 206 의 시작 위치·전체 크기가 다르면 처음부터 받는다.
func TestAttachmentSaveRestartsOnMismatchedRange(t *testing.T) {
	content := strings.Repeat("xyz", 20000)
	for name, hook := range map[string]func(w http.ResponseWriter, r *http.Request, call int) bool{
		"200": func(w http.ResponseWriter, r *http.Request, call int) bool {
			w.Header().Set("Content-Length", strconv.Itoa(len(content)))
			w.Write([]byte(content)) // Range 를 무시한다
			return true
		},
		"시작 위치 다름": func(w http.ResponseWriter, r *http.Request, call int) bool {
			if r.Header.Get("Range") == "" {
				return false
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(content)-1, len(content)))
			w.Header().Set("Content-Length", strconv.Itoa(len(content)))
			w.WriteHeader(206)
			w.Write([]byte(content))
			return true
		},
		"전체 크기 다름": func(w http.ResponseWriter, r *http.Request, call int) bool {
			if r.Header.Get("Range") == "" {
				return false
			}
			w.Header().Set("Content-Range", "bytes 100-199/12345")
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(206)
			w.Write([]byte(content[100:200]))
			return true
		},
	} {
		s, rs := newRangeServer(t, content, true, nil)
		dir := filepath.Join(s.cfg.DataDir, "received", "01ARZ3NDEKTSV4RRFFQ69G5FAV")
		os.MkdirAll(dir, 0o700)
		os.WriteFile(filepath.Join(dir, resumeName), []byte(content[:100]), 0o600)
		rs.hook = hook
		out, isErr := callText(t, s, "attachment_save", saveArgs())
		if isErr {
			t.Errorf("%s: %s", name, out)
			continue
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "fw.lu5")); string(b) != content {
			t.Errorf("%s: 내용이 다르다", name)
		}
	}
}

// 416 이면 이어 받던 조각을 버리고 처음부터 받는다.
func TestAttachmentSave416Restarts(t *testing.T) {
	content := strings.Repeat("q", 30000)
	s, rs := newRangeServer(t, content, true, nil)
	dir := filepath.Join(s.cfg.DataDir, "received", "01ARZ3NDEKTSV4RRFFQ69G5FAV")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, resumeName), []byte(content[:500]), 0o600)
	rs.hook = func(w http.ResponseWriter, r *http.Request, call int) bool {
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(content)))
			w.WriteHeader(416)
			return true
		}
		return false
	}
	if out, isErr := callText(t, s, "attachment_save", saveArgs()); isErr {
		t.Fatal(out)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "fw.lu5")); string(b) != content {
		t.Error("내용이 다르다")
	}
}

// 메타 캐시가 없으면 206 의 Content-Range 전체 크기를 기대 크기로 쓴다(Content-Length 는 조각 길이다).
func TestAttachmentSaveWithoutCacheUsesContentRange(t *testing.T) {
	content := strings.Repeat("mnop", 10000)
	s, rs := newRangeServer(t, content, false, nil)
	dir := filepath.Join(s.cfg.DataDir, "received", "01ARZ3NDEKTSV4RRFFQ69G5FAV")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, resumeName), []byte(content[:1000]), 0o600)
	out, isErr := callText(t, s, "attachment_save", saveArgs())
	if isErr || !strings.Contains(out, "응답 헤더") {
		t.Fatalf("isError=%v %s", isErr, out)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "fw.lu5")); string(b) != content {
		t.Error("내용이 다르다")
	}
	if len(rs.reqs) != 1 || rs.reqs[0] != "Range=bytes=1000- If-Range=" {
		t.Errorf("요청: %q", rs.reqs)
	}
	// 이어 받은 조각이 다른 파일의 것이면 sha 불일치로 지운다.
	s, _ = newRangeServer(t, content, false, nil)
	dir = filepath.Join(s.cfg.DataDir, "received", "01ARZ3NDEKTSV4RRFFQ69G5FAV")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, resumeName), []byte(strings.Repeat("Z", 1000)), 0o600)
	if out, isErr := callText(t, s, "attachment_save", saveArgs()); !isErr || !strings.Contains(out, "sha256") {
		t.Fatalf("낡은 조각: isError=%v %s", isErr, out)
	}
	if _, err := os.Stat(filepath.Join(dir, resumeName)); err == nil {
		t.Error("검증에 실패한 .resume 이 남았다")
	}
}

// 예산을 넘기면 받은 만큼을 두고 진행률을 돌려준다.
func TestAttachmentSaveBudgetProgress(t *testing.T) {
	fastRetry(t)
	setBudget(t, 150*time.Millisecond)
	content := strings.Repeat("0123456789", 20000)
	s, rs := newRangeServer(t, content, true, nil)
	rs.hook = func(w http.ResponseWriter, r *http.Request, call int) bool {
		if call == 1 {
			w.Header().Set("Content-Length", strconv.Itoa(len(content)))
			w.Write([]byte(content[:50000]))
			w.(http.Flusher).Flush()
			<-r.Context().Done() // 더 보내지 않고 기다린다
			return true
		}
		return false
	}
	out, isErr := callText(t, s, "attachment_save", saveArgs())
	if !isErr || !strings.Contains(out, "아직 다 받지 못했다") || !strings.Contains(out, "같은 attachment_save") || strings.Contains(out, "호출 실패") {
		t.Fatalf("진행률: isError=%v %s", isErr, out)
	}
	part, err := os.Stat(filepath.Join(s.cfg.DataDir, "received", "01ARZ3NDEKTSV4RRFFQ69G5FAV", resumeName))
	if err != nil || part.Size() != 50000 {
		t.Fatalf(".resume: %v %v", part, err)
	}
	setBudget(t, time.Hour)
	if out, isErr := callText(t, s, "attachment_save", saveArgs()); isErr {
		t.Fatalf("이어 받기: %s", out)
	}
}

// 잠금: 신선한 잠금이 있으면 기다리다 포기하고, 2분 넘게 갱신되지 않은 잠금은 가져온다.
func TestAttachmentSaveLock(t *testing.T) {
	old := lockWait
	lockWait = 300 * time.Millisecond
	t.Cleanup(func() { lockWait = old })
	content := "잠금 시험 본문"
	s, _ := newRangeServer(t, content, true, nil)
	dir := filepath.Join(s.cfg.DataDir, "received", "01ARZ3NDEKTSV4RRFFQ69G5FAV")
	os.MkdirAll(dir, 0o700)
	lock := filepath.Join(dir, lockName)
	os.WriteFile(lock, nil, 0o600)
	out, isErr := callText(t, s, "attachment_save", saveArgs())
	if !isErr || !strings.Contains(out, "다른 호출이 아직 저장하고 있다") {
		t.Fatalf("신선한 잠금: isError=%v %s", isErr, out)
	}
	if _, err := os.Stat(lock); err != nil {
		t.Error("남의 잠금을 지웠다")
	}
	dead := time.Now().Add(-10 * time.Minute)
	os.Chtimes(lock, dead, dead)
	if out, isErr := callText(t, s, "attachment_save", saveArgs()); isErr {
		t.Fatalf("죽은 잠금: %s", out)
	}
	if _, err := os.Stat(lock); err == nil {
		t.Error("저장 뒤 잠금이 남았다")
	}
}

// 8일 넘게 손대지 않은 .resume 은 저장할 때 지운다.
func TestAttachmentSaveRemovesOldResume(t *testing.T) {
	s, _ := newRangeServer(t, "x", true, nil)
	other := filepath.Join(s.cfg.DataDir, "received", "OLD")
	os.MkdirAll(other, 0o700)
	old, fresh := filepath.Join(other, resumeName), filepath.Join(s.cfg.DataDir, "received", "NEW", resumeName)
	os.WriteFile(old, []byte("a"), 0o600)
	os.MkdirAll(filepath.Dir(fresh), 0o700)
	os.WriteFile(fresh, []byte("b"), 0o600)
	t9 := time.Now().Add(-9 * 24 * time.Hour)
	os.Chtimes(old, t9, t9)
	if out, isErr := callText(t, s, "attachment_save", saveArgs()); isErr {
		t.Fatal(out)
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("9일 된 .resume 이 남았다")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("최근 .resume 을 지웠다")
	}
}

// R3: 대용량·바이너리 첨부는 내려받기 전에 attachment_view 가 거부한다(수정 전에는 GET 을 보낸다).
func TestAttachmentViewRejectsLargeBeforeDownload(t *testing.T) {
	for name, meta := range map[string]map[string]any{
		"class=large":  {"name": "fw.lu5", "class": "large", "size": 20 << 20, "type": "application/octet-stream"},
		"10MiB 초과":     {"name": "big.txt", "size": 20 << 20, "type": "text/plain"},
		"octet-stream": {"name": "blob.dat", "size": 100, "type": "application/octet-stream"},
	} {
		s, downloads := attachFixture(t, "x", meta)
		callText(t, s, "inbox", `{"session_ref":"`+sid+`"}`)
		out, isErr := callText(t, s, "attachment_view", `{"session_ref":"`+sid+`","id":"01ARZ3NDEKTSV4RRFFQ69G5FAV"}`)
		if !isErr || !strings.Contains(out, "attachment_save") || *downloads != 0 {
			t.Errorf("%s: isError=%v downloads=%d %s", name, isErr, *downloads, out)
		}
	}
	// 캐시가 없으면 응답 헤더 크기로 거른다(10MiB 초과 본문은 읽지 않는다).
	big := strings.Repeat("a", maxAttachFile+1)
	s, _ := attachFixture(t, big, nil)
	if out, isErr := callText(t, s, "attachment_view", `{"session_ref":"`+sid+`","id":"01ARZ3NDEKTSV4RRFFQ69G5FAV"}`); !isErr || !strings.Contains(out, "attachment_save") {
		t.Errorf("캐시 없음: isError=%v %.200s", isErr, out)
	}
}
