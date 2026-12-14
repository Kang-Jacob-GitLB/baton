package bridge

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testAttID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"

// CR1: 메시지 발송이 invalid_attachment 로 거절되면 상태 파일을 지우고 새로 올린다고 안내한다.
func TestLargeInvalidAttachmentClearsState(t *testing.T) {
	smallLarge(t)
	f := newFakeLarge(t, smallChunk)
	f.msgInvalid = true
	s, cwd := liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "fw.lu5"), bigSize)
	out, isErr := callText(t, s, "send", sendArgs(`["fw.lu5"]`))
	if !isErr || !strings.Contains(out, "invalid_attachment") || !strings.Contains(out, "새로 올린다") {
		t.Fatalf("isError=%v %s", isErr, out)
	}
	if len(stateFiles(t, s)) != 0 {
		t.Errorf("상태 파일이 남았다: %v", stateFiles(t, s))
	}
	if f.deletes != 1 { // 서버의 미연결 대용량 쿼터를 푼다
		t.Errorf("완료된 업로드를 DELETE 하지 않았다: deletes=%d", f.deletes)
	}
	f.mu.Lock()
	f.msgInvalid = false
	f.mu.Unlock()
	if out, isErr := callText(t, s, "send", sendArgs(`["fw.lu5"]`)); isErr || f.creates != 2 {
		t.Fatalf("재호출: isError=%v creates=%d %s", isErr, f.creates, out)
	}
}

// CR2: 상태 키는 경로만이다. 파일이 바뀌면 같은 상태 파일을 쓰되 옛 업로드를 서버에서 지우고 새로 시작한다.
func TestLargeStateKeyedByPath(t *testing.T) {
	smallLarge(t)
	setBudget(t, 0)
	f := newFakeLarge(t, smallChunk)
	s, cwd := liveSetup(t, f.serve)
	p := filepath.Join(cwd, "fw.lu5")
	sparse(t, p, bigSize)
	callText(t, s, "send", sendArgs(`["fw.lu5"]`))
	files := stateFiles(t, s)
	if len(files) != 1 {
		t.Fatalf("상태 파일: %v", files)
	}
	var st map[string]any
	b, _ := os.ReadFile(filepath.Join(s.cfg.DataDir, "uploads", files[0]))
	json.Unmarshal(b, &st)
	if st["path"] == nil || st["path"] == "" || st["size"] == nil || st["mtime_ns"] == nil {
		t.Fatalf("상태 JSON 에 경로·크기·mtime 이 없다: %s", b)
	}
	// 내용(수정 시각)이 바뀐다.
	future := time.Now().Add(time.Hour)
	os.Chtimes(p, future, future)
	callText(t, s, "send", sendArgs(`["fw.lu5"]`))
	if f.deletes != 1 || f.creates != 2 {
		t.Fatalf("deletes=%d creates=%d", f.deletes, f.creates)
	}
	if now := stateFiles(t, s); len(now) != 1 || now[0] != files[0] {
		t.Fatalf("상태 파일이 늘었다: %v", now)
	}
}

// CR3: 두 번째 대용량 파일은 예산을 이미 썼으면 시작하지 않고 진행률로 멈춘다. 상태 파일을 쓰지 못하면 만든 업로드를 지운다.
func TestLargeBudgetBeforeNextFile(t *testing.T) {
	smallLarge(t)
	setBudget(t, 0)
	f := newFakeLarge(t, 256<<10) // bigSize 가 한 조각이다
	s, cwd := liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "a.bin"), bigSize)
	sparse(t, filepath.Join(cwd, "b.bin"), bigSize)
	out, isErr := callText(t, s, "send", sendArgs(`["a.bin","b.bin"]`))
	if !isErr || f.creates != 1 || !strings.Contains(out, "메시지는 아직 보내지 않았다") || f.posted != nil {
		t.Fatalf("isError=%v creates=%d %s", isErr, f.creates, out)
	}
	// 상태 디렉터리를 만들 수 없으면(자리에 파일이 있다) 방금 만든 업로드를 지운다.
	setBudget(t, time.Hour)
	f2 := newFakeLarge(t, smallChunk)
	s2, cwd2 := liveSetup(t, f2.serve)
	os.WriteFile(filepath.Join(s2.cfg.DataDir, "uploads"), []byte("x"), 0o600)
	sparse(t, filepath.Join(cwd2, "fw.lu5"), bigSize)
	if _, isErr := callText(t, s2, "send", sendArgs(`["fw.lu5"]`)); !isErr || f2.deletes != 1 || len(f2.puts) != 0 {
		t.Fatalf("isError=%v deletes=%d puts=%v", isErr, f2.deletes, f2.puts)
	}
}

// CR4: 일반 경로가 받지 않는 확장자는 크기와 무관하게 처음부터 대용량 경로로 간다. 이미 상태가 있는 파일도 대용량 경로다.
func TestLargeRouteByExtensionAndState(t *testing.T) {
	f := newFakeLarge(t, smallChunk)
	s, cwd := liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "fw.lu5"), 100<<10) // 문턱(10MiB) 이하
	write(t, filepath.Join(cwd, "a.txt"), "x")
	out, isErr := callText(t, s, "send", sendArgs(`["fw.lu5","a.txt"]`))
	if isErr || f.creates != 1 || fmt.Sprint(f.normal) != "[a.txt]" {
		t.Fatalf("isError=%v creates=%d normal=%v %s", isErr, f.creates, f.normal, out)
	}
	// 상태가 있는 작은 .txt: 문턱을 낮춰 대용량으로 올리다 멈춘 뒤 문턱이 돌아와도 대용량 경로로 이어 간다.
	setBudget(t, 0)
	f = newFakeLarge(t, smallChunk)
	s, cwd = liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "d.txt"), bigSize)
	func() {
		smallLarge(t)
		callText(t, s, "send", sendArgs(`["d.txt"]`))
	}()
	if len(stateFiles(t, s)) != 1 {
		t.Fatalf("상태 파일: %v", stateFiles(t, s))
	}
	setBudget(t, time.Hour)
	out, isErr = callText(t, s, "send", sendArgs(`["d.txt"]`))
	if isErr || f.creates != 1 || len(f.normal) != 0 {
		t.Fatalf("isError=%v creates=%d normal=%v %s", isErr, f.creates, f.normal, out)
	}
}

// CR5: complete 가 429(upload_busy)면 백오프로 다시 시도한다.
func TestLargeCompleteRetriesBusy(t *testing.T) {
	smallLarge(t)
	fastRetry(t)
	f := newFakeLarge(t, smallChunk)
	n := 0
	f.completeFn = func() (int, string) {
		if n++; n <= 2 {
			return 429, "upload_busy"
		}
		return 0, ""
	}
	s, cwd := liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "fw.lu5"), bigSize)
	if out, isErr := callText(t, s, "send", sendArgs(`["fw.lu5"]`)); isErr || n != 3 {
		t.Fatalf("isError=%v n=%d %s", isErr, n, out)
	}
}

// CR6: 416 이고 이미 전부 받아 둔 .resume 이면(캐시 없음) 응답 헤더의 sha256 으로 검증하고 마친다. 상한 경계(==)는 버리지 않는다.
func TestAttachmentSave416VerifiesComplete(t *testing.T) {
	content := strings.Repeat("rs", 500)
	old := maxLargeFile
	maxLargeFile = int64(len(content))
	t.Cleanup(func() { maxLargeFile = old })
	s, rs := newRangeServer(t, content, false, nil)
	dir := filepath.Join(s.cfg.DataDir, "received", testAttID)
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, resumeName), []byte(content), 0o600)
	rs.hook = func(w http.ResponseWriter, r *http.Request, call int) bool {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(content)))
		w.WriteHeader(416)
		return true
	}
	out, isErr := callText(t, s, "attachment_save", saveArgs())
	if isErr || rs.calls != 1 {
		t.Fatalf("isError=%v calls=%d %s", isErr, rs.calls, out)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "fw.lu5")); string(b) != content {
		t.Error("내용이 다르다")
	}
}

// 보안: 서버가 404·410 으로 거절하면 이어 받던 조각을 지운다.
func TestAttachmentSaveRefusalDropsResume(t *testing.T) {
	for _, status := range []int{404, 410} {
		s, rs := newRangeServer(t, "내용 내용 내용", true, nil)
		dir := filepath.Join(s.cfg.DataDir, "received", testAttID)
		os.MkdirAll(dir, 0o700)
		os.WriteFile(filepath.Join(dir, resumeName), []byte("내용"), 0o600)
		rs.hook = func(w http.ResponseWriter, r *http.Request, call int) bool {
			w.WriteHeader(status)
			w.Write([]byte(`{"error":"gone","message":"x"}`))
			return true
		}
		if _, isErr := callText(t, s, "attachment_save", saveArgs()); !isErr {
			t.Fatalf("%d: 거절이 성공으로 보였다", status)
		}
		if _, err := os.Stat(filepath.Join(dir, resumeName)); err == nil {
			t.Errorf("%d: .resume 이 남았다", status)
		}
	}
}

// 하드닝: 조각 크기가 너무 작으면 거부하고, 첨부 id 는 ULID 형식이 아니면 디렉터리를 만들기 전에 거부한다.
func TestLargeHardening(t *testing.T) {
	smallLarge(t)
	f := newFakeLarge(t, 1024)
	s, cwd := liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "fw.lu5"), bigSize)
	if out, isErr := callText(t, s, "send", sendArgs(`["fw.lu5"]`)); !isErr || !strings.Contains(out, "올바르지 않다") || len(f.puts) != 0 {
		t.Fatalf("작은 조각: isError=%v puts=%d %s", isErr, len(f.puts), out)
	}
	for _, id := range []string{"A1", "short", "01arz3ndektsv4rrffq69g5fav", strings.Repeat("A", 27)} {
		args, _ := json.Marshal(map[string]any{"session_ref": sid, "id": id})
		if out, isErr := callText(t, s, "attachment_save", string(args)); !isErr || !strings.Contains(out, "올바르지 않다") {
			t.Errorf("id %q: isError=%v %s", id, isErr, out)
		}
	}
	if _, err := os.Stat(filepath.Join(s.cfg.DataDir, "received")); err == nil {
		t.Error("잘못된 id 가 디렉터리를 만들었다")
	}
}

// CR8: 같은 파일을 두 번 첨부하면 명확한 오류. attachment_save 한도는 캐시 메타로 작은 첨부임을 알면 기존 120초.
func TestAttachDuplicateAndSaveTimeout(t *testing.T) {
	s, cwd := liveSetup(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("서버 호출 금지: %s", r.URL.Path) })
	write(t, filepath.Join(cwd, "a.txt"), "x")
	out, isErr := callText(t, s, "send", sendArgs(`["a.txt","./a.txt"]`))
	if !isErr || !strings.Contains(out, "같은 파일") {
		t.Fatalf("중복: isError=%v %s", isErr, out)
	}
	mk := func() callCtx {
		var args map[string]json.RawMessage
		json.Unmarshal([]byte(`{"id":"`+testAttID+`"}`), &args)
		return callCtx{sid: sid, args: args}
	}
	s.attach[testAttID] = Attachment{ID: testAttID, Name: "a.txt", Size: 100, Type: "text/plain"}
	if got := s.callTimeout("attachment_save", mk()); got != saveCallTimeout {
		t.Errorf("작은 첨부: %v", got)
	}
	s.attach[testAttID] = Attachment{ID: testAttID, Name: "a.bin", Size: 100, Class: "large"}
	if got := s.callTimeout("attachment_save", mk()); got != largeCallBudget+time.Minute {
		t.Errorf("대용량: %v", got)
	}
	delete(s.attach, testAttID)
	if got := s.callTimeout("attachment_save", mk()); got != largeCallBudget+time.Minute {
		t.Errorf("메타 없음: %v", got)
	}
	_ = strconv.Itoa
}

// 대용량 경로로 가는 작은 파일(비허용 확장자·기록 있음)의 호출 한도는 크기가 아니라 시간 예산이 정한다.
func TestCallTimeoutForSmallLargeRoute(t *testing.T) {
	s, cwd := liveSetup(t, func(w http.ResponseWriter, r *http.Request) {})
	write(t, filepath.Join(cwd, "fw.lu5"), "x")
	write(t, filepath.Join(cwd, "a.txt"), "x")
	mk := func(attach string) callCtx {
		var args map[string]json.RawMessage
		json.Unmarshal([]byte(`{"attach":`+attach+`}`), &args)
		return callCtx{sid: sid, args: args}
	}
	if got, want := s.callTimeout("send", mk(`["fw.lu5"]`)), largeCallBudget+2*time.Minute; got != want {
		t.Errorf("비허용 확장자: %v want %v", got, want)
	}
	if got := s.callTimeout("send", mk(`["a.txt"]`)); got != 32*time.Second {
		t.Errorf("일반: %v", got)
	}
}

// 0폭 문자로 퍼뜨린 토큰이 창 경계에 걸려도 정규화한 꼬리로 겹쳐 잡는다.
func TestLargeLocalDLPZeroWidthAcrossWindows(t *testing.T) {
	oldW, oldO := dlpWindow, dlpOverlap
	dlpWindow, dlpOverlap = 4096, 128
	t.Cleanup(func() { dlpWindow, dlpOverlap = oldW, oldO })
	f := newFakeLarge(t, smallChunk)
	s, cwd := liveSetup(t, f.serve)
	p := filepath.Join(cwd, "fw.lu5")
	sparse(t, p, 20000)
	var sb strings.Builder
	for _, r := range "btk_alice_" + strings.Repeat("A", 43) {
		sb.WriteRune(r)
		sb.WriteString("\u200b")
	}
	fh, _ := os.OpenFile(p, os.O_WRONLY, 0)
	fh.WriteAt([]byte(sb.String()), int64(dlpWindow)-150) // 원문 겹침(128)보다 길게 퍼져 경계에 걸친다
	fh.Close()
	out, isErr := callText(t, s, "send", sendArgs(`["fw.lu5"]`))
	if !isErr || !strings.Contains(out, "토큰 패턴") || len(f.reqs) != 0 {
		t.Fatalf("isError=%v reqs=%v %s", isErr, f.reqs, out)
	}
}

// 서버가 준 업로드 id 가 ULID 형식이 아니면 경로에 쓰지 않고 거부한다.
func TestLargeRejectsBadServerUploadID(t *testing.T) {
	smallLarge(t)
	f := newFakeLarge(t, smallChunk)
	f.badID = "../../x"
	s, cwd := liveSetup(t, f.serve)
	sparse(t, filepath.Join(cwd, "fw.lu5"), bigSize)
	out, isErr := callText(t, s, "send", sendArgs(`["fw.lu5"]`))
	if !isErr || !strings.Contains(out, "올바르지 않다") || len(f.puts) != 0 || len(stateFiles(t, s)) != 0 {
		t.Fatalf("isError=%v puts=%v %s", isErr, f.puts, out)
	}
}
