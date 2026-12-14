package server_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"baton/internal/server"
	"baton/internal/store"
)

func shaHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// 시험용 조각 크기. 파일 상한 1MiB, 사람당 상한 8MiB 로 줄여 쓴다.
const tChunk = 1024

func tLimits(t *testing.T) {
	t.Helper()
	t.Cleanup(server.SetLargeLimits(tChunk, 1<<20, 8<<20))
	t.Cleanup(server.SetDiskFree(func(string) (uint64, bool) { return 0, false }))
}

func (w *roomWorld) large(s sess) sess { // files·files-large 를 알린 세션
	w.t.Helper()
	if r := w.do("POST", "/v1/sessions/heartbeat", s.tok, s.key, map[string]any{"features": []string{"rooms", "files", "files-large"}}); r.status != 200 {
		w.t.Fatalf("heartbeat: %d %v", r.status, r.body)
	}
	return s
}

func (w *roomWorld) upStart(s sess, name string, data []byte) resp {
	w.t.Helper()
	body, _ := json.Marshal(map[string]any{"name": name, "size": len(data), "sha256": shaHex(data)})
	st, _, out := w.rawReq("POST", "/v1/uploads", s, body, map[string]string{"Content-Type": "application/json"})
	return resp{st, jsonBody(out)}
}

func (w *roomWorld) mustStart(s sess, name string, data []byte) string {
	w.t.Helper()
	r := w.upStart(s, name, data)
	if r.status != 201 {
		w.t.Fatalf("업로드 시작 %s = %d %v", name, r.status, r.body)
	}
	return r.body["id"].(string)
}

// chunk 는 data 의 index 번째 조각을 올린다. sha 가 비어 있지 않으면 헤더에 그 값을 쓴다.
func (w *roomWorld) chunk(s sess, id string, data []byte, index int, sha string) resp {
	w.t.Helper()
	lo := index * tChunk
	hi := min(lo+tChunk, len(data))
	var part []byte
	if lo < len(data) {
		part = data[lo:hi]
	}
	if sha == "" {
		sha = shaHex(part)
	}
	st, _, out := w.rawReq("PUT", "/v1/uploads/"+id+"/chunks/"+strconv.Itoa(index), s, part, map[string]string{"X-Chunk-SHA256": sha, "Content-Type": "application/octet-stream"})
	return resp{st, jsonBody(out)}
}

func (w *roomWorld) putAll(s sess, id string, data []byte) {
	w.t.Helper()
	n := (len(data) + tChunk - 1) / tChunk
	for i := n - 1; i >= 0; i-- { // 순서와 상관없이 받는다
		if r := w.chunk(s, id, data, i, ""); r.status != 200 {
			w.t.Fatalf("조각 %d = %d %v", i, r.status, r.body)
		}
	}
}

func (w *roomWorld) complete(s sess, id string) resp {
	w.t.Helper()
	st, _, out := w.rawReq("POST", "/v1/uploads/"+id+"/complete", s, []byte("{}"), map[string]string{"Content-Type": "application/json"})
	return resp{st, jsonBody(out)}
}

func (w *roomWorld) upDelete(s sess, id string) int {
	st, _, _ := w.rawReq("DELETE", "/v1/uploads/"+id, s, nil, nil)
	return st
}

func (w *roomWorld) mustLarge(s sess, name string, data []byte) string {
	w.t.Helper()
	id := w.mustStart(s, name, data)
	w.putAll(s, id, data)
	if r := w.complete(s, id); r.status != 200 {
		w.t.Fatalf("완료 = %d %v", r.status, r.body)
	}
	return id
}

func (w *roomWorld) partFile(id string) string {
	return filepath.Join(w.filesDir(), "uploads", id+".part")
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func pattern(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('a' + i%23)
	}
	return b
}

// R5: 대용량 업로드 시작 경로가 있어야 한다(수정 전 코드에서는 404).
func TestLargeUploadStartExists(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	r := w.upStart(fs, "fw.lu5", []byte("hello large"))
	if r.status != 201 || r.body["state"] != "uploading" || r.body["chunk_size"] != float64(tChunk) || r.body["chunks"] != float64(1) {
		t.Fatalf("POST /v1/uploads = %d %v", r.status, r.body)
	}
	if rc, ok := r.body["received"].([]any); !ok || len(rc) != 0 {
		t.Errorf("received = %v (빈 배열이어야 한다)", r.body["received"])
	}
	id := r.body["id"].(string)
	fi, err := os.Stat(w.partFile(id))
	if err != nil || fi.Size() != int64(len("hello large")) || fi.Mode().Perm() != 0o600 {
		t.Errorf("조각 파일 = %v %v", fi, err)
	}
}

// R5: 일반 합계 20MiB 를 넘는 크기의 대용량도 메시지에 달 수 있다(수정 전 합계 검사는 413 이었다).
func TestLargeLinkBeyondNormalTotal(t *testing.T) {
	defer server.SetLargeLimits(8<<20, 64<<20, 128<<20)()
	defer server.SetDiskFree(func(string) (uint64, bool) { return 0, false })()
	w := newRoomWorld(t)
	fs, gs := w.large(w.sess["frank"]), w.large(w.sess["grace"])
	data := make([]byte, 21<<20)
	id := w.mustStart(fs, "big.lu5", data)
	for i := 0; i < 3; i++ {
		lo, hi := i*(8<<20), min((i+1)*(8<<20), len(data))
		st, _, out := w.rawReq("PUT", "/v1/uploads/"+id+"/chunks/"+strconv.Itoa(i), fs, data[lo:hi], map[string]string{"X-Chunk-SHA256": shaHex(data[lo:hi])})
		if st != 200 {
			t.Fatalf("조각 %d = %d %s", i, st, out)
		}
	}
	if r := w.complete(fs, id); r.status != 200 {
		t.Fatalf("완료 = %d %v", r.status, r.body)
	}
	m := w.send(fs, map[string]any{"to": []string{gs.name}, "text": "큰 파일", "attachments": []string{id}})
	if m.status != 201 {
		t.Fatalf("대용량 연결 = %d %v", m.status, m.body)
	}
	// 일반 20MiB 합계는 그대로다: 일반 11MiB 는 10MiB 상한(413)이다.
	if r := w.up(fs, "n.txt", make([]byte, 11<<20)); r.status != 413 {
		t.Errorf("일반 상한 = %d", r.status)
	}
}

func TestLargeStartValidation(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	post := func(body string) resp {
		st, _, out := w.rawReq("POST", "/v1/uploads", fs, []byte(body), map[string]string{"Content-Type": "application/json"})
		return resp{st, jsonBody(out)}
	}
	sha := shaHex([]byte("x"))
	cases := []struct {
		name string
		body string
		st   int
		code string
	}{
		{"깨진 JSON", `{`, 400, "invalid_request"},
		{"이름 없음", `{"name":"","size":1,"sha256":"` + sha + `"}`, 400, "invalid_request"},
		{"크기 0", `{"name":"a.bin","size":0,"sha256":"` + sha + `"}`, 400, "invalid_request"},
		{"크기 음수", `{"name":"a.bin","size":-5,"sha256":"` + sha + `"}`, 400, "invalid_request"},
		{"파일 상한", `{"name":"a.bin","size":` + strconv.Itoa(1<<20+1) + `,"sha256":"` + sha + `"}`, 413, "too_large"},
		{"sha 짧음", `{"name":"a.bin","size":1,"sha256":"abc"}`, 400, "invalid_request"},
		{"sha 대문자", `{"name":"a.bin","size":1,"sha256":"` + strings.ToUpper(sha) + `"}`, 400, "invalid_request"},
		{"exe", `{"name":"a.exe","size":1,"sha256":"` + sha + `"}`, 415, "executable_rejected"},
		{"대문자 EXE", `{"name":"A.EXE","size":1,"sha256":"` + sha + `"}`, 415, "executable_rejected"},
		{"끝 점", `{"name":"a.exe.","size":1,"sha256":"` + sha + `"}`, 415, "executable_rejected"},
		{"스트림 이름", `{"name":"a.exe:x","size":1,"sha256":"` + sha + `"}`, 415, "executable_rejected"},
		{"sh", `{"name":"run.sh","size":1,"sha256":"` + sha + `"}`, 415, "executable_rejected"},
		{"so", `{"name":"lib.so","size":1,"sha256":"` + sha + `"}`, 415, "executable_rejected"},
	}
	for _, c := range cases {
		r := post(c.body)
		if r.status != c.st || r.body["error"] != c.code {
			t.Errorf("%s = %d %v", c.name, r.status, r.body)
		}
	}
	for _, ok := range []string{"fw.lu5", "firmware.bin", "noext", "a.exe.txt"} { // 열린 업로드 상한(4)에 딱 맞는다
		body, _ := json.Marshal(map[string]any{"name": ok, "size": 1, "sha256": sha})
		if r := post(string(body)); r.status != 201 {
			t.Errorf("%s = %d %v", ok, r.status, r.body)
		}
	}
}

func TestLargeQuotaAndOpenLimit(t *testing.T) {
	envFilesLargeMax = 6000
	defer func() { envFilesLargeMax = 0 }()
	defer server.SetLargeLimits(tChunk, 1<<20, 3000)()
	defer server.SetDiskFree(func(string) (uint64, bool) { return 0, false })()
	w := newRoomWorld(t)
	fs, gs := w.sess["frank"], w.sess["grace"]
	a := w.mustStart(fs, "a.bin", pattern(2000))
	// 예약도 사람 한도에 센다.
	if r := w.upStart(fs, "b.bin", pattern(1500)); r.status != 413 || r.body["error"] != "quota_exceeded" {
		t.Fatalf("사람 한도 = %d %v", r.status, r.body)
	}
	// DELETE 로 예약이 풀린다.
	if st := w.upDelete(fs, a); st != 204 {
		t.Fatalf("DELETE = %d", st)
	}
	if exists(w.partFile(a)) {
		t.Error("삭제 뒤 조각 파일이 남았다")
	}
	b := w.mustStart(fs, "b.bin", pattern(2900))
	// 서버 전체 한도: frank 2900 + grace 3000 = 5900, 한 건 더는 6000 을 넘는다.
	w.mustStart(gs, "g.bin", pattern(3000))
	carol := w.register(w.tok["carol"], "c1", "pc", "x")
	if r := w.upStart(carol, "c.bin", pattern(200)); r.status != 413 || r.body["error"] != "quota_exceeded" {
		t.Errorf("서버 한도 = %d %v", r.status, r.body)
	}
	w.upDelete(fs, b)
	// sha 불일치로 거부한 업로드도 예약을 푼다(사람 한도 3000 에서 2000 을 연달아 올릴 수 있다).
	good := pattern(2000)
	bad := append([]byte(nil), good...)
	bad[10] ^= 1
	d := w.mustStart(fs, "d.bin", good)
	w.putAll(fs, d, bad)
	if r := w.complete(fs, d); r.status != 422 {
		t.Fatalf("sha 불일치 = %d %v", r.status, r.body)
	}
	w.mustStart(fs, "e.bin", good)
}

func TestLargeOpenUploadLimitAndRate(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	var ids []string
	for i := 0; i < 4; i++ {
		ids = append(ids, w.mustStart(fs, fmt.Sprintf("f%d.bin", i), pattern(10+i)))
	}
	if r := w.upStart(fs, "f5.bin", pattern(10)); r.status != 429 || r.body["error"] != "too_many_uploads" {
		t.Fatalf("열린 업로드 5번째 = %d %v", r.status, r.body)
	}
	// 다른 사람은 따로 센다.
	if r := w.upStart(w.sess["grace"], "g.bin", pattern(10)); r.status != 201 {
		t.Errorf("다른 사람 = %d %v", r.status, r.body)
	}
	// 업로드 생성은 일반 업로드와 함께 10분 30건이다(4 + 일반 몇 건 + ...). 조각 요청은 세지 않는다.
	for i := 0; i < 20; i++ {
		if r := w.chunk(fs, ids[0], pattern(10), 0, ""); r.status != 200 {
			t.Fatalf("조각 %d = %d", i, r.status)
		}
	}
	for _, id := range ids {
		w.upDelete(fs, id)
	}
	n := 5 // frank 의 시도는 지금까지 5건(열린 4건 + 거부된 1건, 거부도 센다). 31번째 시도에서 막힌다
	var last resp
	for ; n <= 31; n++ {
		last = w.upStart(fs, "r.bin", pattern(10))
		if last.status == 201 {
			w.upDelete(fs, last.body["id"].(string))
			continue
		}
		break
	}
	if last.status != 429 || last.body["error"] != "rate_limited" || n != 30 {
		t.Errorf("생성 속도 제한 = n=%d %d %v", n, last.status, last.body)
	}
}

func TestLargeChunkRules(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	data := pattern(tChunk*2 + 100) // 조각 3개, 마지막은 100바이트
	id := w.mustStart(fs, "c.bin", data)

	// 번호 범위·형식
	for _, bad := range []string{"3", "-1", "x", "01234567890"} {
		st, _, _ := w.rawReq("PUT", "/v1/uploads/"+id+"/chunks/"+bad, fs, data[:tChunk], map[string]string{"X-Chunk-SHA256": shaHex(data[:tChunk])})
		if st != 400 {
			t.Errorf("번호 %q = %d", bad, st)
		}
	}
	// 길이 불일치(마지막 조각은 짧다)
	if r := w.chunk(fs, id, data, 0, ""); r.status != 200 || r.body["received_count"] != float64(1) || r.body["chunks"] != float64(3) {
		t.Fatalf("조각 0 = %d %v", r.status, r.body)
	}
	st, _, out := w.rawReq("PUT", "/v1/uploads/"+id+"/chunks/2", fs, data[:tChunk], map[string]string{"X-Chunk-SHA256": shaHex(data[:tChunk])})
	if st != 400 || jsonBody(out)["error"] != "chunk_size_mismatch" {
		t.Errorf("마지막 조각 길이 = %d %s", st, out)
	}
	st, _, out = w.rawReq("PUT", "/v1/uploads/"+id+"/chunks/1", fs, data[tChunk:tChunk+10], map[string]string{"X-Chunk-SHA256": shaHex(data[tChunk : tChunk+10])})
	if st != 400 || jsonBody(out)["error"] != "chunk_size_mismatch" {
		t.Errorf("짧은 조각 = %d %s", st, out)
	}
	// 헤더
	st, _, out = w.rawReq("PUT", "/v1/uploads/"+id+"/chunks/1", fs, data[tChunk:2*tChunk], nil)
	if st != 400 {
		t.Errorf("sha 헤더 없음 = %d %s", st, out)
	}
	st, _, out = w.rawReq("PUT", "/v1/uploads/"+id+"/chunks/1", fs, data[tChunk:2*tChunk], map[string]string{"X-Chunk-SHA256": "zz"})
	if st != 400 {
		t.Errorf("sha 헤더 형식 = %d %s", st, out)
	}
	// sha 불일치: 기록하지 않는다.
	if r := w.chunk(fs, id, data, 1, shaHex([]byte("다른"))); r.status != 400 || r.body["error"] != "chunk_sha_mismatch" {
		t.Errorf("조각 sha 불일치 = %d %v", r.status, r.body)
	}
	if g := w.do("GET", "/v1/uploads/"+id, fs.tok, fs.key, nil); fmt.Sprint(g.body["received"]) != "[0]" {
		t.Errorf("불일치 조각이 기록됐다: %v", g.body["received"])
	}
	// 같은 번호 재전송: 같은 sha 면 200(본문을 읽지 않는다), 다른 sha 면 409. 올바른 재전송이 틀린 바이트를 덮는다.
	if r := w.chunk(fs, id, data, 1, ""); r.status != 200 {
		t.Fatalf("조각 1 = %d %v", r.status, r.body)
	}
	if r := w.chunk(fs, id, data, 1, ""); r.status != 200 || r.body["received_count"] != float64(2) {
		t.Errorf("같은 번호 재전송 = %d %v", r.status, r.body)
	}
	other := append([]byte(nil), data[tChunk:2*tChunk]...)
	other[0] ^= 1
	st, _, out = w.rawReq("PUT", "/v1/uploads/"+id+"/chunks/1", fs, other, map[string]string{"X-Chunk-SHA256": shaHex(other)})
	if st != 409 || jsonBody(out)["error"] != "chunk_conflict" {
		t.Errorf("다른 내용 재전송 = %d %s", st, out)
	}
	// 마지막 조각 뒤 상태, 완료
	if r := w.chunk(fs, id, data, 2, ""); r.status != 200 || r.body["received_count"] != float64(3) {
		t.Fatalf("조각 2 = %d %v", r.status, r.body)
	}
	r := w.complete(fs, id)
	if r.status != 200 || r.body["class"] != "large" || r.body["sha256"] != shaHex(data) || r.body["id"] != id {
		t.Fatalf("완료 = %d %v", r.status, r.body)
	}
	got, err := os.ReadFile(filepath.Join(w.filesDir(), id))
	if err != nil || !bytes.Equal(got, data) {
		t.Errorf("완성본 = %d바이트 %v", len(got), err)
	}
	if exists(w.partFile(id)) {
		t.Error("완료 뒤 조각 파일이 남았다")
	}
	// 완료한 업로드에 조각을 또 보내면 404 다.
	if r := w.chunk(fs, id, data, 0, ""); r.status != 404 {
		t.Errorf("완료 뒤 조각 = %d", r.status)
	}
}

// 느린 조각은 408 로 끊고, 끊긴 뒤 같은 번호를 다시 보낼 수 있다.
func TestLargeSlowChunkCut(t *testing.T) {
	defer server.SetUploadRateCheck(200 * time.Millisecond)()
	tLimits(t)
	defer server.SetLargeLimits(1<<20, 1<<20, 8<<20)()
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	data := pattern(1 << 20)
	id := w.mustStart(fs, "s.bin", data)
	pr, pw := io.Pipe()
	req, _ := http.NewRequest("PUT", w.ts.URL+"/v1/uploads/"+id+"/chunks/0", pr)
	req.ContentLength = 1 << 20
	req.Header.Set("Authorization", "Bearer "+fs.tok)
	req.Header.Set("X-Baton-Session", fs.key)
	req.Header.Set("X-Chunk-SHA256", shaHex(data))
	status := make(chan int, 1)
	go func() {
		res, err := w.cl.Do(req)
		if err != nil {
			status <- -1
			return
		}
		res.Body.Close()
		status <- res.StatusCode
	}()
	go func() {
		for i := 0; i < 40; i++ {
			if _, err := pw.Write([]byte("x")); err != nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		pw.Close()
	}()
	select {
	case st := <-status:
		if st != 408 {
			t.Errorf("느린 조각 = %d (408 기대)", st)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("느린 조각이 끊기지 않았다")
	}
	st, _, out := w.rawReq("PUT", "/v1/uploads/"+id+"/chunks/0", fs, data, map[string]string{"X-Chunk-SHA256": shaHex(data)})
	if st != 200 {
		t.Errorf("끊긴 뒤 재전송 = %d %s", st, out)
	}
}

// 같은 업로드를 처리 중이면 429 upload_busy, 사람당 2·서버 8 은 429 rate_limited(Retry-After).
func TestLargeChunkBusy(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	data := pattern(tChunk * 3)
	id := w.mustStart(fs, "b.bin", data)
	id2 := w.mustStart(fs, "b2.bin", data)
	id3 := w.mustStart(fs, "b3.bin", data)

	entered := make(chan string, 4)
	release := make(chan struct{})
	w.srv.SetChunkHook(func(id string) {
		entered <- id
		<-release
	})
	done := make(chan resp, 4)
	go func() { done <- w.chunk(fs, id, data, 0, "") }()
	go func() { done <- w.chunk(fs, id2, data, 0, "") }()
	<-entered
	<-entered
	if r := w.chunk(fs, id, data, 1, ""); r.status != 429 || r.body["error"] != "upload_busy" {
		t.Errorf("같은 업로드 = %d %v", r.status, r.body)
	}
	if st := w.upDelete(fs, id); st != 429 {
		t.Errorf("처리 중 DELETE = %d", st)
	}
	st, h, out := w.rawReq("PUT", "/v1/uploads/"+id3+"/chunks/0", fs, data[:tChunk], map[string]string{"X-Chunk-SHA256": shaHex(data[:tChunk])})
	if st != 429 || jsonBody(out)["error"] != "rate_limited" || h.Get("Retry-After") != "2" {
		t.Errorf("사람당 한도 = %d %v %s", st, h, out)
	}
	// 다른 사람은 막히지 않는다.
	gs := w.sess["grace"]
	gid := w.mustStart(gs, "g.bin", data)
	go func() { done <- w.chunk(gs, gid, data, 0, "") }()
	<-entered
	close(release)
	for i := 0; i < 3; i++ {
		if r := <-done; r.status != 200 {
			t.Errorf("풀린 뒤 조각 = %d %v", r.status, r.body)
		}
	}
	w.srv.SetChunkHook(nil)
}

func TestLargeExecutableMagic(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	for name, head := range map[string]string{"mz": "MZ\x90\x00", "elf": "\x7fELF\x02", "sh": "#!/bin/sh\n", "macho": "\xcf\xfa\xed\xfe", "lnk": "\x4c\x00\x00\x00\x01\x14\x02\x00"} {
		data := append([]byte(head), pattern(2000)...)
		id := w.mustStart(fs, name+".lu5", data)
		r := w.chunk(fs, id, data, 0, "")
		if r.status != 415 || r.body["error"] != "executable_rejected" {
			t.Errorf("%s = %d %v", name, r.status, r.body)
		}
		if exists(w.partFile(id)) {
			t.Errorf("%s: 조각 파일이 남았다", name)
		}
		if g := w.do("GET", "/v1/uploads/"+id, fs.tok, fs.key, nil); g.status != 404 {
			t.Errorf("%s: 거부한 업로드가 남았다 %d", name, g.status)
		}
	}
	// 예약이 풀려 한도(열린 4개)에 걸리지 않는다. CAFEBABE(Java class)는 받는다.
	cafe := append([]byte("\xca\xfe\xba\xbe"), pattern(100)...)
	w.mustLarge(fs, "Foo.lu5", cafe)
	// 0번이 아닌 조각의 앞부분은 보지 않는다(완료 때 파일 앞 4KiB 로 본다).
	big := append(pattern(tChunk), []byte("MZ")...)
	id := w.mustStart(fs, "m.lu5", big)
	w.putAll(fs, id, big)
	if r := w.complete(fs, id); r.status != 200 {
		t.Errorf("중간 MZ = %d %v", r.status, r.body)
	}
}

func TestLargeCompleteChecks(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	data := pattern(tChunk*2 + 5)
	id := w.mustStart(fs, "c.bin", data)
	// 미완 → 409
	w.chunk(fs, id, data, 0, "")
	if r := w.complete(fs, id); r.status != 409 || r.body["error"] != "upload_incomplete" {
		t.Errorf("미완 = %d %v", r.status, r.body)
	}
	w.chunk(fs, id, data, 1, "")
	w.chunk(fs, id, data, 2, "")
	r1 := w.complete(fs, id)
	if r1.status != 200 {
		t.Fatalf("완료 = %d %v", r1.status, r1.body)
	}
	// 멱등: 같은 응답
	r2 := w.complete(fs, id)
	if r2.status != 200 || fmt.Sprint(r1.body) != fmt.Sprint(r2.body) {
		t.Errorf("멱등 = %d %v vs %v", r2.status, r2.body, r1.body)
	}
	// GET 은 complete 상태, received 는 모든 번호
	g := w.do("GET", "/v1/uploads/"+id, fs.tok, fs.key, nil)
	if g.status != 200 || g.body["state"] != "complete" || fmt.Sprint(g.body["received"]) != "[0 1 2]" {
		t.Errorf("완료 뒤 GET = %d %v", g.status, g.body)
	}
	// 없는 id·모양이 틀린 id
	if r := w.complete(fs, "01ARZ3NDEKTSV4RRFFQ69G5FAV"); r.status != 404 {
		t.Errorf("없는 id = %d", r.status)
	}
	if r := w.complete(fs, "..%2f..%2fetc"); r.status != 404 {
		t.Errorf("모양이 틀린 id = %d", r.status)
	}

	// 선언 sha 와 다른 내용 → 422 + 업로드 삭제 + 예약 해제
	good := pattern(2000)
	bad := append([]byte(nil), good...)
	bad[1500] ^= 0xff
	body, _ := json.Marshal(map[string]any{"name": "x.bin", "size": len(good), "sha256": shaHex(good)})
	_, _, out := w.rawReq("POST", "/v1/uploads", fs, body, map[string]string{"Content-Type": "application/json"})
	xid := jsonBody(out)["id"].(string)
	w.putAll(fs, xid, bad)
	if r := w.complete(fs, xid); r.status != 422 || r.body["error"] != "sha256_mismatch" {
		t.Errorf("sha 불일치 = %d %v", r.status, r.body)
	}
	if exists(w.partFile(xid)) || w.do("GET", "/v1/uploads/"+xid, fs.tok, fs.key, nil).status != 404 {
		t.Error("sha 불일치 업로드가 남았다")
	}
	_ = w.hasAudit("attachment.upload_start")
}

// 감사에는 크기와 종류만 남는다.
func TestLargeAuditNoNameOrSHA(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	data := pattern(300)
	w.mustLarge(fs, "secret-name.lu5", data)
	for _, act := range []string{"attachment.upload_start", "attachment.upload"} {
		if !w.hasAudit(act) {
			t.Errorf("%s 감사 없음", act)
		}
	}
	var dump string
	w.db.View(func(tx *store.Tx) error {
		rows, _ := tx.ListAudit(500)
		for _, r := range rows {
			dump += r.Action + " " + r.Target + " " + r.Detail + "\n"
		}
		return nil
	})
	if !strings.Contains(dump, `"class":"large"`) || strings.Contains(dump, "secret-name") || strings.Contains(dump, shaHex(data)) {
		t.Errorf("감사 내용이 맞지 않는다:\n%s", dump)
	}
}

func TestLargeOwnerOnly(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	fs, gs := w.sess["frank"], w.sess["grace"]
	data := pattern(tChunk + 3)
	id := w.mustStart(fs, "o.bin", data)
	w.chunk(fs, id, data, 0, "")
	if g := w.do("GET", "/v1/uploads/"+id, gs.tok, gs.key, nil); g.status != 404 {
		t.Errorf("남의 GET = %d", g.status)
	}
	if r := w.chunk(gs, id, data, 1, ""); r.status != 404 {
		t.Errorf("남의 PUT = %d", r.status)
	}
	if r := w.complete(gs, id); r.status != 404 {
		t.Errorf("남의 complete = %d", r.status)
	}
	if st := w.upDelete(gs, id); st != 404 {
		t.Errorf("남의 DELETE = %d", st)
	}
	// 완료 뒤에도 남은 404 다.
	w.chunk(fs, id, data, 1, "")
	w.complete(fs, id)
	if g := w.do("GET", "/v1/uploads/"+id, gs.tok, gs.key, nil); g.status != 404 {
		t.Errorf("완료 뒤 남의 GET = %d", g.status)
	}
	if r := w.complete(gs, id); r.status != 404 {
		t.Errorf("완료 뒤 남의 complete = %d", r.status)
	}
	if st := w.upDelete(gs, id); st != 404 {
		t.Errorf("완료 뒤 남의 DELETE = %d", st)
	}
	// 인증이 없으면 거부한다.
	if st, _, _ := w.rawReq("GET", "/v1/uploads/"+id, sess{}, nil, nil); st != 401 {
		t.Errorf("무인증 = %d", st)
	}
}

// 같은 사람의 다른 세션이 이어 올리고 완료할 수 있다. 첨부는 완료한 세션 것이라 그 세션만 메시지에 단다.
func TestLargeResumeFromOtherSession(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	f1, gs := w.large(w.sess["frank"]), w.large(w.sess["grace"])
	f2 := w.large(w.register(w.tok["frank"], "f2", "mbp", "web"))
	data := pattern(tChunk*2 + 7)
	id := w.mustStart(f1, "r.bin", data)
	w.chunk(f1, id, data, 0, "")
	g := w.do("GET", "/v1/uploads/"+id, f2.tok, f2.key, nil)
	if g.status != 200 || fmt.Sprint(g.body["received"]) != "[0]" {
		t.Fatalf("다른 세션 GET = %d %v", g.status, g.body)
	}
	w.chunk(f2, id, data, 1, "")
	w.chunk(f2, id, data, 2, "")
	if r := w.complete(f2, id); r.status != 200 {
		t.Fatalf("다른 세션 완료 = %d %v", r.status, r.body)
	}
	if m := w.send(f1, map[string]any{"to": []string{gs.name}, "text": "t", "attachments": []string{id}}); m.status != 400 || m.body["error"] != "invalid_attachment" {
		t.Errorf("올린 게 아닌 세션이 연결 = %d %v", m.status, m.body)
	}
	// 완료 뒤 다른 세션이 GET·complete 를 부르면 미연결 첨부가 그 세션 것이 되어 연결할 수 있다.
	if g := w.do("GET", "/v1/uploads/"+id, f1.tok, f1.key, nil); g.status != 200 || g.body["state"] != "complete" {
		t.Errorf("완료 뒤 GET = %d %v", g.status, g.body)
	}
	if m := w.send(f2, map[string]any{"to": []string{gs.name}, "text": "t", "attachments": []string{id}}); m.status != 400 {
		t.Errorf("넘겨준 뒤 이전 세션이 연결 = %d %v", m.status, m.body)
	}
	if r := w.complete(f2, id); r.status != 200 {
		t.Fatalf("complete 재호출 = %d %v", r.status, r.body)
	}
	if m := w.send(f2, map[string]any{"to": []string{gs.name}, "text": "t", "attachments": []string{id}}); m.status != 201 {
		t.Errorf("complete 로 넘겨받은 세션이 연결 = %d %v", m.status, m.body)
	}
	// 메시지에 달린 뒤에는 GET·complete 모두 404 다.
	if g := w.do("GET", "/v1/uploads/"+id, f2.tok, f2.key, nil); g.status != 404 {
		t.Errorf("연결된 첨부 GET = %d", g.status)
	}
	if r := w.complete(f2, id); r.status != 404 {
		t.Errorf("연결된 첨부 complete = %d", r.status)
	}
}

// 창 경계에 걸친 토큰도 잡고, 실재 토큰이면 회수한다.
func TestLargeDLPAcrossWindow(t *testing.T) {
	tLimits(t)
	defer server.SetDLPWindow(256, 128)()
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	graceTok := w.tok["grace"]
	// 읽기 경계는 256 의 배수다. 토큰이 경계 256 에 걸치게 둔다.
	data := pattern(1500)
	copy(data[236:], "key="+graceTok)
	id := w.mustStart(fs, "leak.bin", data)
	w.putAll(fs, id, data)
	if r := w.complete(fs, id); r.status != 422 || r.body["error"] != "dlp_blocked" {
		t.Fatalf("실재 토큰 = %d %v", r.status, r.body)
	}
	if exists(w.partFile(id)) {
		t.Error("DLP 거부가 조각 파일을 남겼다")
	}
	if st, _, _ := w.rawReq("GET", "/v1/inbox", w.sess["grace"], nil, nil); st == 200 {
		t.Error("파일에서 발견된 토큰이 회수되지 않았다")
	}
	fake := "btk_abc_" + strings.Repeat("A", 43)
	for _, off := range []int{0, 200, 240, 500, 1400} { // 읽기 경계 256·512 에 걸친 위치 포함
		data := pattern(1500)
		copy(data[off:], fake)
		id := w.mustStart(fs, "fake.bin", data)
		w.putAll(fs, id, data)
		if r := w.complete(fs, id); r.status != 422 || r.body["error"] != "dlp_blocked" {
			t.Errorf("off=%d 가짜 패턴 = %d %v", off, r.status, r.body)
		}
	}
	// 겹침이 없으면 경계에 걸친 토큰을 놓친다(위 시험이 겹침을 실제로 보고 있다는 확인).
	func() {
		defer server.SetDLPWindow(256, 0)()
		data := pattern(1500)
		copy(data[490:], fake) // 겹침 0 이면 읽기 경계는 256 의 배수다: 512 에 걸친다
		id := w.mustStart(fs, "edge.bin", data)
		w.putAll(fs, id, data)
		if r := w.complete(fs, id); r.status != 200 {
			t.Errorf("겹침 없음 = %d %v (경계 토큰을 놓쳐야 이 확인이 의미가 있다)", r.status, r.body)
		}
	}()
	// 이름에 든 패턴도 거부한다.
	nid := w.mustStart(fs, fake+".bin", pattern(100))
	w.putAll(fs, nid, pattern(100))
	if r := w.complete(fs, nid); r.status != 422 {
		t.Errorf("이름의 패턴 = %d %v", r.status, r.body)
	}
	if !w.hasAudit("attachment.dlp_blocked") {
		t.Error("attachment.dlp_blocked 감사 없음")
	}
}

func TestLargeRetentionAndUnlinkedTTL(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	fs, gs := w.large(w.sess["frank"]), w.large(w.sess["grace"])
	un := w.mustLarge(fs, "un.bin", pattern(500))
	linked := w.mustLarge(fs, "l.bin", pattern(500))
	small := w.mustUp(fs, "n.txt", []byte("N"))
	m := w.send(fs, map[string]any{"to": []string{gs.name}, "text": "t", "attachments": []string{linked, small}})
	if m.status != 201 {
		t.Fatalf("send = %d %v", m.status, m.body)
	}
	exp := func(id string) time.Duration {
		var d time.Duration
		w.db.View(func(tx *store.Tx) error {
			a, _, _ := tx.AttachmentByID(id)
			d = a.ExpiresAt.Sub(tx.Now())
			return nil
		})
		return d
	}
	near := func(got, want time.Duration) bool { return got > want-time.Minute && got <= want+time.Minute }
	if d := exp(un); !near(d, 24*time.Hour) {
		t.Errorf("미연결 대용량 = %v", d)
	}
	if d := exp(linked); !near(d, 168*time.Hour) {
		t.Errorf("연결 대용량 = %v (7일)", d)
	}
	if d := exp(small); !near(d, 30*24*time.Hour) {
		t.Errorf("연결 일반 = %v (30일)", d)
	}
	// 읽기 모양
	got := w.do("GET", "/v1/messages/"+m.body["id"].(string), gs.tok, gs.key, nil)
	classes := map[string]string{}
	for _, a := range got.body["attachments"].([]any) {
		am := a.(map[string]any)
		classes[am["id"].(string)] = am["class"].(string)
	}
	if classes[linked] != "large" || classes[small] != "normal" {
		t.Errorf("class = %v", classes)
	}
	if r := w.up(fs, "n2.txt", []byte("N")); r.body["class"] != "normal" {
		t.Errorf("일반 업로드 응답 class = %v", r.body)
	}
	// 25시간 뒤: 미연결 대용량은 행째 지워지고 연결된 것은 남는다.
	w.clock.Advance(25 * time.Hour)
	if err := w.srv.Sweep(); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(w.filesDir(), un)) {
		t.Error("미연결 대용량 파일이 남았다")
	}
	if g := w.do("GET", "/v1/uploads/"+un, fs.tok, fs.key, nil); g.status != 404 {
		t.Errorf("만료한 미연결 GET = %d", g.status)
	}
	if !exists(filepath.Join(w.filesDir(), linked)) {
		t.Error("연결한 대용량을 일찍 지웠다")
	}
	// 7일(+) 뒤: 내용만 지운다.
	w.clock.Advance(7 * 24 * time.Hour)
	w.srv.Sweep()
	if exists(filepath.Join(w.filesDir(), linked)) {
		t.Error("보존 기간이 지난 대용량이 남았다")
	}
	if st, _, _ := w.download(gs, linked); st != 410 {
		t.Errorf("만료 내려받기 = %d", st)
	}
}

// 완료했지만 아직 달지 않은 대용량은 DELETE 로 지울 수 있고, 달린 것은 404 다.
func TestLargeDeleteCompleted(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	fs, gs := w.large(w.sess["frank"]), w.large(w.sess["grace"])
	a := w.mustLarge(fs, "a.bin", pattern(300))
	b := w.mustLarge(fs, "b.bin", pattern(300))
	if m := w.send(fs, map[string]any{"to": []string{gs.name}, "text": "t", "attachments": []string{b}}); m.status != 201 {
		t.Fatal(m)
	}
	if st := w.upDelete(fs, a); st != 204 || exists(filepath.Join(w.filesDir(), a)) {
		t.Errorf("미연결 DELETE = %d", st)
	}
	if st := w.upDelete(fs, a); st != 404 {
		t.Errorf("두 번째 DELETE = %d", st)
	}
	if st := w.upDelete(fs, b); st != 404 || !exists(filepath.Join(w.filesDir(), b)) {
		t.Errorf("연결된 대용량 DELETE = %d", st)
	}
}

func TestLargeSweepUploads(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	data := pattern(tChunk * 2)
	gone := w.mustStart(fs, "g.bin", data)
	keep := w.mustStart(fs, "k.bin", data)
	if err := w.srv.Sweep(); err != nil {
		t.Fatal(err)
	}
	w.clock.Advance(20 * time.Hour)
	w.chunk(fs, keep, data, 0, "") // 마지막 조각을 받은 시각부터 24시간을 다시 센다
	w.clock.Advance(5 * time.Hour)
	w.srv.Sweep()
	if exists(w.partFile(gone)) {
		t.Error("만료한 업로드의 조각 파일이 남았다")
	}
	if g := w.do("GET", "/v1/uploads/"+gone, fs.tok, fs.key, nil); g.status != 404 {
		t.Errorf("만료한 업로드 GET = %d", g.status)
	}
	if !exists(w.partFile(keep)) {
		t.Error("조각을 받아 만료가 늘어난 업로드를 지웠다")
	}
	if r := w.chunk(fs, keep, data, 1, ""); r.status != 200 {
		t.Errorf("살아 있는 업로드 조각 = %d %v", r.status, r.body)
	}
	// 행 없는 .part 고아는 1시간 뒤 정리한다. 처리 중인 id 는 건너뛴다.
	orphan := filepath.Join(w.filesDir(), "uploads", "01ARZ3NDEKTSV4RRFFQ69G5FAV.part")
	os.WriteFile(orphan, []byte("o"), 0o600)
	w.clock.Advance(2 * time.Hour)
	w.srv.Sweep()
	if exists(orphan) {
		t.Error("고아 .part 가 남았다")
	}
}

// 완료 중(rename 뒤 행 삽입 전)인 파일을 고아 정리가 지우지 않는다.
func TestLargeOrphanSweepSkipsBusy(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	data := pattern(tChunk + 1)
	id := w.mustStart(fs, "b.bin", data)
	w.putAll(fs, id, data)
	// 조각 목록이 갱신된 시각이 오래됐어도(24시간 TTL 안) 살아 있는 업로드의 .part 는 지우지 않는다.
	w.clock.Advance(3 * time.Hour)
	w.srv.Sweep()
	if !exists(w.partFile(id)) {
		t.Fatal("살아 있는 업로드의 조각 파일을 지웠다")
	}
	// 완료 직전 상태에서 오래된 mtime 의 파일이 rename 으로 넘어가도 complete 는 mtime 을 갱신해 둔다.
	os.Chtimes(w.partFile(id), time.Now().Add(-5*time.Hour), time.Now().Add(-5*time.Hour))
	if r := w.complete(fs, id); r.status != 200 {
		t.Fatalf("완료 = %d %v", r.status, r.body)
	}
	fi, err := os.Stat(filepath.Join(w.filesDir(), id))
	if err != nil || time.Since(fi.ModTime()) > time.Hour {
		t.Errorf("완성본 mtime = %v %v (rename 직전에 갱신돼야 한다)", fi, err)
	}
	w.clock.Advance(2 * time.Hour)
	w.srv.Sweep()
	if !exists(filepath.Join(w.filesDir(), id)) {
		t.Error("미연결이지만 행이 있는 완성본을 고아로 지웠다")
	}
}

func TestLargeFilesDisabled(t *testing.T) {
	envFilesOff = true
	defer func() { envFilesOff = false }()
	tLimits(t)
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	if r := w.upStart(fs, "a.bin", pattern(10)); r.status != 404 || r.body["error"] != "files_disabled" {
		t.Errorf("시작 = %d %v", r.status, r.body)
	}
	if r := w.complete(fs, "01ARZ3NDEKTSV4RRFFQ69G5FAV"); r.status != 404 || r.body["error"] != "files_disabled" {
		t.Errorf("완료 = %d %v", r.status, r.body)
	}
}

func TestLargeDiskFreeCheck(t *testing.T) {
	tLimits(t)
	defer server.SetDiskFree(func(string) (uint64, bool) { return 1<<30 + 99, true })()
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	if r := w.upStart(fs, "a.bin", pattern(100)); r.status != 507 || r.body["error"] != "insufficient_storage" {
		t.Errorf("여유 부족 = %d %v", r.status, r.body)
	}
	if r := w.upStart(fs, "a.bin", pattern(99)); r.status != 201 {
		t.Errorf("여유 충분 = %d %v", r.status, r.body)
	}
}

// ---- 기능 표시·내려받기 ----

func TestLargeFeatureGate(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	fs := w.large(w.sess["frank"])
	gs := w.sess["grace"] // 기능 없음
	big := w.mustLarge(fs, "big.lu5", pattern(500))
	small := w.mustUp(fs, "n.txt", []byte("N"))
	note := "[baton] 이 메시지에 대용량 첨부 1개가 있다. 플러그인을 업데이트해야 받을 수 있다"
	only := w.send(fs, map[string]any{"to": []string{gs.name}, "text": "대용량만", "attachments": []string{big}})
	both := w.send(fs, map[string]any{"to": []string{gs.name}, "text": "둘 다", "attachments": []string{w.mustLarge(fs, "b2.lu5", pattern(500)), small}})
	if only.status != 201 || both.status != 201 {
		t.Fatalf("send = %v %v", only.body, both.body)
	}
	hasAtt := func(m map[string]any) int { a, _ := m["attachments"].([]any); return len(a) }

	// files 만 아는 세션: 대용량은 빠지고 안내 한 줄, 일반은 남는다.
	gf := w.do("POST", "/v1/sessions/heartbeat", gs.tok, gs.key, map[string]any{"features": []string{"rooms", "files"}})
	if gf.status != 200 {
		t.Fatal(gf)
	}
	for _, path := range []string{"/v1/messages/" + only.body["id"].(string), "/v1/messages/" + both.body["id"].(string)} {
		g := w.do("GET", path, gs.tok, gs.key, nil)
		txt := g.body["text"].(string)
		wantAtt := 0
		if strings.Contains(path, both.body["id"].(string)) {
			wantAtt = 1
		}
		if !strings.HasSuffix(txt, note) || hasAtt(g.body) != wantAtt {
			t.Errorf("%s: text=%q 첨부=%d", path, txt, hasAtt(g.body))
		}
		if _, has := g.body["attachments"]; wantAtt == 0 && has {
			t.Errorf("남은 첨부가 없는데 attachments 키가 있다")
		}
	}
	in := w.inbox(gs)
	if len(in) != 2 {
		t.Fatalf("inbox = %v", in)
	}
	for _, m := range in {
		mm := m.(map[string]any)
		if !strings.Contains(mm["text"].(string), note) {
			t.Errorf("inbox 안내 없음: %v", mm)
		}
	}
	th := w.do("GET", "/v1/threads/"+only.body["thread_id"].(string), gs.tok, gs.key, nil)
	if !strings.Contains(fmt.Sprint(th.body), note) {
		t.Errorf("스레드 안내 없음: %v", th.body)
	}
	// 방 기록
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	rid := w.mustLarge(fs, "r.lu5", pattern(100))
	if r := w.send(fs, map[string]any{"to": []string{"#web"}, "text": "방", "attachments": []string{rid}}); r.status != 201 {
		t.Fatalf("방 글 = %d %v", r.status, r.body)
	}
	hist := w.do("GET", "/v1/rooms/web/messages", gs.tok, gs.key, nil)
	if hist.status != 200 || !strings.Contains(fmt.Sprint(hist.body), note) || strings.Contains(fmt.Sprint(hist.body), rid) {
		t.Errorf("방 기록 = %d %v", hist.status, hist.body)
	}
	// 콘솔은 대용량 메타를 그대로 받는다(안내 없음).
	if h := w.get(w.cs["grace"], "/console/api/rooms/web/messages"); bytes.Contains(h.raw, []byte("[baton]")) || !bytes.Contains(h.raw, []byte(rid)) {
		t.Errorf("콘솔 기록 = %s", h.raw)
	}
	// 내려받기: files-large 가 없으면 409, 있으면 200.
	if st, _, b := w.download(gs, big); st != 409 || jsonBody(b)["error"] != "upgrade_required" {
		t.Errorf("기능 없는 내려받기 = %d %s", st, b)
	}
	w.large(gs)
	if st, _, b := w.download(gs, big); st != 200 || len(b) != 500 {
		t.Errorf("기능 있는 내려받기 = %d %d바이트", st, len(b))
	}
	got := w.do("GET", "/v1/messages/"+both.body["id"].(string), gs.tok, gs.key, nil)
	if strings.Contains(got.body["text"].(string), "[baton]") || hasAtt(got.body) != 2 {
		t.Errorf("files-large 세션 = %v", got.body)
	}
	// 콘솔 내려받기는 기능 표시를 보지 않는다.
	if r := w.c(creq{method: "GET", path: "/console/api/attachments/" + big, cookie: w.cs["grace"].cookie}); r.status != 200 {
		t.Errorf("콘솔 내려받기 = %d", r.status)
	}
}

func TestLargeDownloadRange(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	fs, gs := w.large(w.sess["frank"]), w.large(w.sess["grace"])
	data := pattern(5000)
	id := w.mustLarge(fs, "d.bin", data)
	if m := w.send(fs, map[string]any{"to": []string{gs.name}, "attachments": []string{id}}); m.status != 201 {
		t.Fatal(m)
	}
	sha := shaHex(data)
	st, h, b := w.rawReq("GET", "/v1/attachments/"+id, gs, nil, map[string]string{"Range": "bytes=4000-"})
	if st != 206 || !bytes.Equal(b, data[4000:]) || h.Get("Content-Range") != "bytes 4000-4999/5000" || h.Get("ETag") != `"`+sha+`"` || h.Get("X-Attachment-SHA256") != sha {
		t.Errorf("Range = %d %v %d", st, h, len(b))
	}
	st, h, b = w.rawReq("GET", "/v1/attachments/"+id, gs, nil, map[string]string{"Range": "bytes=4000-", "If-Range": `"` + shaHex([]byte("x")) + `"`})
	if st != 200 || !bytes.Equal(b, data) {
		t.Errorf("If-Range 불일치 = %d %d바이트", st, len(b))
	}
	st, _, b = w.rawReq("GET", "/v1/attachments/"+id, gs, nil, map[string]string{"Range": "bytes=4000-", "If-Range": `"` + sha + `"`})
	if st != 206 || !bytes.Equal(b, data[4000:]) {
		t.Errorf("If-Range 일치 = %d", st)
	}
	if st, _, _ := w.rawReq("GET", "/v1/attachments/"+id, gs, nil, map[string]string{"Range": "bytes=9000-"}); st != 416 {
		t.Errorf("범위 밖 = %d", st)
	}
	// 연결 전 미연결 대용량은 올린 세션만 받는다.
	un := w.mustLarge(fs, "u.bin", data)
	if st, _, _ := w.download(gs, un); st != 404 {
		t.Errorf("남의 미연결 = %d", st)
	}
	if st, _, _ := w.download(fs, un); st != 200 {
		t.Errorf("올린 세션 = %d", st)
	}
}

// 대용량 내려받기는 사람당 동시 처리 한도를 넘으면 429(Retry-After 5)이고, 끝나면 슬롯이 돌아온다.
func TestLargeDownloadConcurrency(t *testing.T) {
	tLimits(t)
	defer server.SetLargeDownloadLimits(1, 12)()
	w := newRoomWorld(t)
	fs, gs := w.large(w.sess["frank"]), w.large(w.sess["grace"])
	data := make([]byte, 16<<20)
	defer server.SetLargeLimits(8<<20, 32<<20, 64<<20)()
	id := w.mustStart(fs, "d.bin", data)
	for i := 0; i < 2; i++ {
		lo, hi := i*(8<<20), (i+1)*(8<<20)
		st, _, out := w.rawReq("PUT", "/v1/uploads/"+id+"/chunks/"+strconv.Itoa(i), fs, data[lo:hi], map[string]string{"X-Chunk-SHA256": shaHex(data[lo:hi])})
		if st != 200 {
			t.Fatalf("조각 %d = %d %s", i, st, out)
		}
	}
	if r := w.complete(fs, id); r.status != 200 {
		t.Fatal(r)
	}
	if m := w.send(fs, map[string]any{"to": []string{gs.name}, "attachments": []string{id}}); m.status != 201 {
		t.Fatal(m)
	}
	req, _ := http.NewRequest("GET", w.ts.URL+"/v1/attachments/"+id, nil)
	req.Header.Set("Authorization", "Bearer "+gs.tok)
	req.Header.Set("X-Baton-Session", gs.key)
	res, err := w.cl.Do(req) // 본문을 읽지 않고 쥐고 있는다(16MiB 라 소켓 버퍼에 다 들어가지 않는다)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("첫 내려받기 = %v %v", res, err)
	}
	st, h, out := w.rawReq("GET", "/v1/attachments/"+id, gs, nil, nil)
	if st != 429 || h.Get("Retry-After") != "5" || jsonBody(out)["error"] != "rate_limited" {
		t.Errorf("동시 한도 = %d %v %s", st, h, out)
	}
	n, _ := io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if n != int64(len(data)) {
		t.Errorf("첫 내려받기 = %d바이트", n)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, _, _ = w.rawReq("GET", "/v1/attachments/"+id, gs, nil, map[string]string{"Range": "bytes=0-9"})
		if st == 206 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st != 206 {
		t.Errorf("끝난 뒤 슬롯 = %d", st)
	}
}

// 멈춘 읽기(받는 쪽이 읽지 않음)는 진척 기한이 끊는다.
func TestLargeDownloadStallCut(t *testing.T) {
	tLimits(t)
	defer server.SetDownloadExtend(300 * time.Millisecond)()
	defer server.SetLargeLimits(8<<20, 64<<20, 128<<20)()
	w := newRoomWorld(t)
	fs, gs := w.large(w.sess["frank"]), w.large(w.sess["grace"])
	data := make([]byte, 16<<20)
	id := w.mustStart(fs, "d.bin", data)
	for i := 0; i < 2; i++ {
		lo, hi := i*(8<<20), (i+1)*(8<<20)
		st, _, out := w.rawReq("PUT", "/v1/uploads/"+id+"/chunks/"+strconv.Itoa(i), fs, data[lo:hi], map[string]string{"X-Chunk-SHA256": shaHex(data[lo:hi])})
		if st != 200 {
			t.Fatalf("조각 %d = %d %s", i, st, out)
		}
	}
	if r := w.complete(fs, id); r.status != 200 {
		t.Fatal(r)
	}
	if m := w.send(fs, map[string]any{"to": []string{gs.name}, "attachments": []string{id}}); m.status != 201 {
		t.Fatal(m)
	}
	req, _ := http.NewRequest("GET", w.ts.URL+"/v1/attachments/"+id, nil)
	req.Header.Set("Authorization", "Bearer "+gs.tok)
	req.Header.Set("X-Baton-Session", gs.key)
	res, err := w.cl.Do(req)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("내려받기 = %v %v", res, err)
	}
	defer res.Body.Close()
	time.Sleep(1500 * time.Millisecond) // 읽지 않고 멈춘다
	n, err := io.Copy(io.Discard, res.Body)
	if err == nil && n == int64(len(data)) {
		t.Error("멈춘 내려받기가 끊기지 않았다")
	}
}

// 추가 거부 확장자(스크립트·바로가기·디스크 이미지·HTML 계열 등). img 는 펌웨어라 받는다.
func TestLargeMoreExecutableExts(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	for _, e := range strings.Fields(`msc chm url website rdp appref-ms application wsc sct library-ms search-ms settingcontent-ms iso vhd vhdx one html htm xhtml svg mht mhtml py pyw scf inf cab msu diagcab`) {
		if r := w.upStart(fs, "a."+strings.ToUpper(e), pattern(10)); r.status != 415 || r.body["error"] != "executable_rejected" {
			t.Errorf(".%s = %d %v", e, r.status, r.body)
		}
	}
	if r := w.upStart(fs, "fw.img", pattern(10)); r.status != 201 {
		t.Errorf(".img = %d %v", r.status, r.body)
	}
}

// 0폭 문자로 퍼뜨린 토큰이 창 경계에 걸쳐도 잡는다(겹침을 정규화한 사본으로 잇는다).
func TestLargeDLPZeroWidthAcrossWindow(t *testing.T) {
	tLimits(t)
	defer server.SetDLPWindow(256, 128)()
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	fake := "btk_abc_" + strings.Repeat("A", 43)
	var spread strings.Builder
	for _, r := range fake {
		spread.WriteRune(r)
		spread.WriteString("​")
	}
	data := pattern(1500)
	copy(data[100:], spread.String()) // 원본 바이트로는 약 200바이트라 겹침(128)에 시작이 들지 않는다
	id := w.mustStart(fs, "zw.bin", data)
	w.putAll(fs, id, data)
	if r := w.complete(fs, id); r.status != 422 || r.body["error"] != "dlp_blocked" {
		t.Errorf("0폭 토큰 = %d %v", r.status, r.body)
	}
}

// 사람이 아닌 남의 DELETE 는 처리 중 표시를 보지 않고 404 다(처리 중 여부를 드러내지 않는다).
func TestLargeDeleteOwnerBeforeBusy(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	fs, gs := w.sess["frank"], w.sess["grace"]
	data := pattern(tChunk * 2)
	id := w.mustStart(fs, "b.bin", data)
	entered := make(chan string, 1)
	release := make(chan struct{})
	w.srv.SetChunkHook(func(id string) { entered <- id; <-release })
	done := make(chan resp, 1)
	go func() { done <- w.chunk(fs, id, data, 0, "") }()
	<-entered
	if st := w.upDelete(gs, id); st != 404 {
		t.Errorf("처리 중인 남의 업로드 DELETE = %d (404 기대)", st)
	}
	close(release)
	<-done
	w.srv.SetChunkHook(nil)
}

// /v1 세션의 대용량 내려받기에는 요청당 상한 시간이 있다. 진척이 있어도 넘으면 끊는다.
func TestLargeDownloadRequestCap(t *testing.T) {
	tLimits(t)
	defer server.SetLargeDownloadMax(400 * time.Millisecond)()
	defer server.SetLargeLimits(8<<20, 64<<20, 128<<20)()
	w := newRoomWorld(t)
	fs, gs := w.large(w.sess["frank"]), w.large(w.sess["grace"])
	data := make([]byte, 16<<20)
	id := w.mustStart(fs, "d.bin", data)
	for i := 0; i < 2; i++ {
		lo, hi := i*(8<<20), (i+1)*(8<<20)
		if st, _, out := w.rawReq("PUT", "/v1/uploads/"+id+"/chunks/"+strconv.Itoa(i), fs, data[lo:hi], map[string]string{"X-Chunk-SHA256": shaHex(data[lo:hi])}); st != 200 {
			t.Fatalf("조각 %d = %d %s", i, st, out)
		}
	}
	if r := w.complete(fs, id); r.status != 200 {
		t.Fatal(r)
	}
	if m := w.send(fs, map[string]any{"to": []string{gs.name}, "attachments": []string{id}}); m.status != 201 {
		t.Fatal(m)
	}
	req, _ := http.NewRequest("GET", w.ts.URL+"/v1/attachments/"+id, nil)
	req.Header.Set("Authorization", "Bearer "+gs.tok)
	req.Header.Set("X-Baton-Session", gs.key)
	res, err := w.cl.Do(req)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("내려받기 = %v %v", res, err)
	}
	defer res.Body.Close()
	var got int64
	buf := make([]byte, 64<<10)
	start := time.Now()
	for time.Since(start) < 8*time.Second { // 천천히지만 계속 읽는다
		n, err := res.Body.Read(buf)
		got += int64(n)
		if err != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got >= int64(len(data)) {
		t.Error("요청당 상한을 넘겼는데 끊기지 않았다")
	}
}

// 디스크 확보: 할당이 ENOSPC 면 507 이고 업로드를 지운다. 희소 파일로 폴백했을 때는 아직 안 쓴 예약을 더해 판정한다.
func TestLargeAllocAndPending(t *testing.T) {
	tLimits(t)
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	func() {
		defer server.SetAllocPart(func(f *os.File, size int64) (bool, error) { return false, syscall.ENOSPC })()
		if r := w.upStart(fs, "a.bin", pattern(100)); r.status != 507 || r.body["error"] != "insufficient_storage" {
			t.Errorf("ENOSPC = %d %v", r.status, r.body)
		}
	}()
	if n := len(w.do("GET", "/v1/uploads/none", fs.tok, fs.key, nil).body); n == 0 { // 라우트가 살아 있다
		t.Error("응답 본문 없음")
	}
	// ENOSPC 로 지운 업로드는 열린 업로드·예약에 남지 않는다.
	defer server.SetAllocPart(func(f *os.File, size int64) (bool, error) { return false, f.Truncate(size) })() // 희소 폴백
	defer server.SetDiskFree(func(string) (uint64, bool) { return 1<<30 + 150, true })()
	for i := 0; i < 4; i++ { // 열린 업로드 4개가 남아 있었다면 여기서 429 가 된다
		if i == 1 {
			if r := w.upStart(fs, "b.bin", pattern(100)); r.status != 507 {
				t.Fatalf("예약 합산 = %d %v (여유 150, 예약 200 이면 507)", r.status, r.body)
			}
			break
		}
		if r := w.upStart(fs, "b.bin", pattern(100)); r.status != 201 {
			t.Fatalf("첫 업로드 = %d %v", r.status, r.body)
		}
	}
}
