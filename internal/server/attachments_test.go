package server_test

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"baton/internal/server"
	"baton/internal/store"
)

// ---- 도우미 ----

func (e *env) rawReq(method, path string, s sess, body []byte, hdr map[string]string) (int, http.Header, []byte) {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, _ := http.NewRequest(method, e.ts.URL+path, rd)
	if s.tok != "" {
		req.Header.Set("Authorization", "Bearer "+s.tok)
	}
	if s.key != "" {
		req.Header.Set("X-Baton-Session", s.key)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	r, err := e.cl.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, r.Header, b
}

func jsonBody(b []byte) map[string]any {
	var m map[string]any
	json.Unmarshal(b, &m)
	return m
}

// up 은 첨부를 올린다.
func (e *env) up(s sess, name string, data []byte) resp {
	e.t.Helper()
	st, _, b := e.rawReq("POST", "/v1/attachments?name="+url.QueryEscape(name), s, data, map[string]string{"Content-Type": "application/octet-stream"})
	return resp{st, jsonBody(b)}
}

// mustUp 은 올리기가 201 이어야 하는 경우의 id 를 돌려준다.
func (e *env) mustUp(s sess, name string, data []byte) string {
	e.t.Helper()
	r := e.up(s, name, data)
	if r.status != 201 {
		e.t.Fatalf("업로드 %s = %d %v", name, r.status, r.body)
	}
	return r.body["id"].(string)
}

func (e *env) download(s sess, id string) (int, http.Header, []byte) {
	e.t.Helper()
	return e.rawReq("GET", "/v1/attachments/"+id, s, nil, nil)
}

func (e *env) filesDir() string { return filepath.Join(filepath.Dir(e.path), "files") }

func pngBytes() []byte {
	var b bytes.Buffer
	png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 4, 4)))
	return b.Bytes()
}

func gzBytes(s string) []byte {
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	zw.Write([]byte(s))
	zw.Close()
	return b.Bytes()
}

func zipBytes() []byte { return append([]byte("PK\x03\x04"), make([]byte, 40)...) }

func tarBytes() []byte {
	b := make([]byte, 512)
	copy(b[257:], "ustar")
	return b
}

// hugePNG 는 헤더만 맞는 거대한 이미지(픽셀 수 상한 시험용)다.
func hugePNG(w, h uint32) []byte {
	var b bytes.Buffer
	b.WriteString("\x89PNG\r\n\x1a\n")
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8], ihdr[9] = 8, 2
	binary.Write(&b, binary.BigEndian, uint32(13))
	chunk := append([]byte("IHDR"), ihdr...)
	b.Write(chunk)
	binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(chunk))
	return b.Bytes()
}

func fileCount(t *testing.T, dir string) int {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	return len(ents)
}

// ---- 업로드 ----

func TestAttachUploadBasicsAndLimits(t *testing.T) {
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	r := w.up(fs, "notes.txt", []byte("안녕\n"))
	if r.status != 201 || r.body["name"] != "notes.txt" || r.body["size"] != float64(7) || r.body["type"] != "text/plain" ||
		len(r.body["sha256"].(string)) != 64 || r.body["expires_at"] == nil {
		t.Fatalf("업로드 = %d %v", r.status, r.body)
	}
	data, _ := os.ReadFile(filepath.Join(w.filesDir(), r.body["id"].(string)))
	if string(data) != "안녕\n" {
		t.Errorf("저장된 내용 = %q", data)
	}
	if fileCount(t, w.filesDir()) != 1 {
		t.Errorf("임시 파일이 남았다: %d", fileCount(t, w.filesDir()))
	}
	// 이름: 경로 성분은 버린다.
	if r := w.up(fs, "../../etc/pass wd.txt", []byte("x")); r.status != 201 || r.body["name"] != "pass wd.txt" {
		t.Errorf("경로 성분 = %d %v", r.status, r.body)
	}
	// 411: Content-Length 없음(청크 전송).
	req, _ := http.NewRequest("POST", w.ts.URL+"/v1/attachments?name=a.txt", io.NopCloser(strings.NewReader("hello")))
	req.ContentLength = -1
	req.Header.Set("Authorization", "Bearer "+fs.tok)
	req.Header.Set("X-Baton-Session", fs.key)
	if res, err := w.cl.Do(req); err != nil || res.StatusCode != 411 {
		t.Errorf("청크 업로드 = %v %v", res, err)
	}
	// Content-Encoding, 빈 파일, name 없음.
	if st, _, _ := w.rawReq("POST", "/v1/attachments?name=a.txt", fs, []byte("x"), map[string]string{"Content-Encoding": "gzip"}); st != 400 {
		t.Errorf("Content-Encoding = %d", st)
	}
	if st, _, _ := w.rawReq("POST", "/v1/attachments?name=a.txt", fs, []byte{}, nil); st != 400 {
		t.Errorf("빈 파일 = %d", st)
	}
	if st, _, _ := w.rawReq("POST", "/v1/attachments", fs, []byte("x"), nil); st != 400 {
		t.Errorf("name 없음 = %d", st)
	}
	// 413: 파일당 10MiB.
	if st, _, _ := w.rawReq("POST", "/v1/attachments?name=big.gz", fs, append(gzBytes("x")[:10], make([]byte, 10<<20)...), nil); st != 413 {
		t.Errorf("10MiB 초과 = %d", st)
	}
	// 인증 없음.
	if st, _, _ := w.rawReq("POST", "/v1/attachments?name=a.txt", sess{}, []byte("x"), nil); st != 401 {
		t.Errorf("무인증 = %d", st)
	}
}

func TestAttachRateAndInflight(t *testing.T) {
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	for i := 0; i < 30; i++ {
		if r := w.up(fs, fmt.Sprintf("f%d.txt", i), []byte("x")); r.status != 201 {
			t.Fatalf("%d번째 = %d %v", i, r.status, r.body)
		}
	}
	if r := w.up(fs, "f31.txt", []byte("x")); r.status != 429 || r.body["error"] != "rate_limited" {
		t.Errorf("31번째 = %d %v", r.status, r.body)
	}
	// 다른 사람은 영향이 없다.
	if r := w.up(w.sess["grace"], "g.txt", []byte("x")); r.status != 201 {
		t.Errorf("grace = %d %v", r.status, r.body)
	}
	w.clock.Advance(11 * time.Minute)
	if r := w.up(fs, "after.txt", []byte("x")); r.status != 201 {
		t.Errorf("창이 지난 뒤 = %d %v", r.status, r.body)
	}
}

// 세션당 동시 업로드는 1개다: 한 업로드가 본문을 읽는 중이면 같은 세션의 다른 업로드는 429.
func TestAttachConcurrentUploadLimit(t *testing.T) {
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	pr, pw := io.Pipe()
	req, _ := http.NewRequest("POST", w.ts.URL+"/v1/attachments?name=slow.txt", pr)
	req.ContentLength = 100
	req.Header.Set("Authorization", "Bearer "+fs.tok)
	req.Header.Set("X-Baton-Session", fs.key)
	done := make(chan int, 1)
	go func() {
		res, err := w.cl.Do(req)
		if err != nil {
			done <- -1
			return
		}
		res.Body.Close()
		done <- res.StatusCode
	}()
	pw.Write([]byte("0123456789"))
	got429 := false
	for i := 0; i < 50 && !got429; i++ {
		if r := w.up(fs, fmt.Sprintf("o%d.txt", i), []byte("x")); r.status == 429 {
			got429 = true
		} else {
			time.Sleep(20 * time.Millisecond)
		}
	}
	pw.Write(bytes.Repeat([]byte("x"), 90))
	pw.Close()
	<-done
	if !got429 {
		t.Error("진행 중인 업로드가 있어도 같은 세션의 두 번째 업로드가 429 가 아니었다")
	}
}

func TestAttachQuotas(t *testing.T) {
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	// 사람당 200MiB: 이미 199MiB 를 쓴 것으로 행을 넣는다.
	insert := func(person string, size int64) {
		err := w.db.Update(func(tx *store.Tx) error {
			now := tx.Now()
			return tx.InsertAttachment(store.Attachment{ID: fmt.Sprintf("%026d", now.UnixNano()%1e12+size), Person: person, SessionID: 1, SessionName: "x",
				Name: "q.gz", Size: size, SHA256: "x", Type: "application/gzip", Kind: "archive", Created: now, ExpiresAt: now.Add(time.Hour)}, 0, 0)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	insert("frank", 199<<20)
	if r := w.up(fs, "a.txt", bytes.Repeat([]byte("x"), 2<<20)); r.status != 413 || r.body["error"] != "quota_exceeded" {
		t.Errorf("사람 한도 = %d %v", r.status, r.body)
	}
	if r := w.up(fs, "a.txt", bytes.Repeat([]byte("x"), 1<<20)); r.status != 201 {
		t.Errorf("한도 안 = %d %v", r.status, r.body)
	}
	// 서버 전체 4GiB.
	insert("carol", 4<<30-(202<<20))
	if r := w.up(w.sess["grace"], "b.txt", bytes.Repeat([]byte("x"), 5<<20)); r.status != 413 || r.body["error"] != "quota_exceeded" {
		t.Errorf("서버 한도 = %d %v", r.status, r.body)
	}
}

// ---- 형식 ----

func TestAttachTypes(t *testing.T) {
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	ok := map[string][]byte{
		"a.txt": []byte("hi"), "a.md": []byte("# t"), "a.json": []byte("{}"), "main.go": []byte("package x"), "run.sh": []byte("echo"), "a.patch": []byte("--- a"),
		"a.png": pngBytes(), "a.pdf": []byte("%PDF-1.4\n"), "a.zip": zipBytes(), "a.gz": gzBytes("x"), "a.tgz": gzBytes("x"), "a.tar.gz": gzBytes("x"), "a.tar": tarBytes(),
	}
	for name, data := range ok {
		if r := w.up(fs, name, data); r.status != 201 {
			t.Errorf("%s = %d %v", name, r.status, r.body)
		}
		w.clock.Advance(0)
	}
	w.clock.Advance(11 * time.Minute) // 10분 30건 한도를 지나간다
	bad := map[string][]byte{
		"a.svg": []byte("<svg/>"), "a.html": []byte("<html>"), "a.exe": []byte("MZ"), "a.dll": []byte("MZ"), "a.msi": []byte("x"), "a.docx": zipBytes(), "a.xlsx": zipBytes(),
		"noext": []byte("x"), "a.bat": []byte("echo"), "a.ps1": []byte("x"),
		"nul.txt": []byte("a\x00b"), "latin.txt": []byte("\xff\xfe\xfd"),
		"fake.png": []byte("hello"), "fake.pdf": []byte("hello"), "fake.zip": []byte("hello"), "fake.gz": []byte("hello"), "fake.tar": []byte("hello"),
		"pdf-as.zip": []byte("%PDF-1.4"), "zip-as.png": zipBytes(), "png-as.gif": pngBytes(),
	}
	for name, data := range bad {
		if r := w.up(fs, name, data); r.status != 415 {
			t.Errorf("%s = %d %v (415 기대)", name, r.status, r.body)
		}
	}
	if r := w.up(fs, "huge.png", hugePNG(10000, 10000)); r.status != 413 {
		t.Errorf("거대 이미지 = %d %v", r.status, r.body)
	}
	// 거절된 업로드는 디스크에 남지 않는다.
	if n := fileCount(t, w.filesDir()); n != len(ok) {
		t.Errorf("디스크 파일 = %d (허용 %d)", n, len(ok))
	}
}

// ---- DLP ----

func TestAttachDLP(t *testing.T) {
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	graceTok := w.tok["grace"]
	before := fileCount(t, w.filesDir())
	// 실재 토큰: 거부하고 회수한다.
	if r := w.up(fs, "leak.txt", []byte("key="+graceTok+"\n")); r.status != 422 || r.body["error"] != "dlp_blocked" {
		t.Fatalf("실재 토큰 = %d %v", r.status, r.body)
	}
	if st, _, _ := w.rawReq("GET", "/v1/inbox", w.sess["grace"], nil, nil); st == 200 {
		t.Error("파일에서 발견된 토큰이 회수되지 않았다")
	}
	// 가짜 패턴: 거부만 한다(회수 없음).
	fake := "btk_abc_" + strings.Repeat("A", 43)
	if r := w.up(fs, "fake.txt", []byte(fake)); r.status != 422 || r.body["error"] != "dlp_blocked" {
		t.Errorf("가짜 패턴 = %d %v", r.status, r.body)
	}
	// 이름에 든 패턴도 거부한다.
	if r := w.up(fs, fake+".txt", []byte("x")); r.status != 422 {
		t.Errorf("이름의 패턴 = %d %v", r.status, r.body)
	}
	// 압축 파일 안은 풀지 않으므로 보지 못한다(남는 위험): 올라간다.
	if r := w.up(fs, "z.gz", gzBytes(strings.Repeat(fake+"\n", 200))); r.status != 201 {
		t.Errorf("압축 안의 패턴 = %d %v", r.status, r.body)
	}
	if fileCount(t, w.filesDir()) != before+1 {
		t.Errorf("DLP 거부가 파일을 남겼다")
	}
	if !w.hasAudit("attachment.dlp_blocked") {
		t.Error("attachment.dlp_blocked 감사 없음")
	}
}

// ---- 연결 ----

func TestAttachLinkRules(t *testing.T) {
	w := newRoomWorld(t)
	fs, gs := w.sess["frank"], w.sess["grace"]
	fs2 := w.register(w.tok["frank"], "f9", "mbp9", "api")
	id := w.mustUp(fs, "a.txt", []byte("A"))
	bad := func(label string, s sess, ids []string) {
		t.Helper()
		r := w.send(s, map[string]any{"to": []string{gs.name}, "attachments": ids})
		if r.status != 400 || r.body["error"] != "invalid_attachment" {
			t.Errorf("%s = %d %v", label, r.status, r.body)
		}
	}
	bad("없는 id", fs, []string{"01ARZ3NDEKTSV4RRFFQ69G5FAV"})
	bad("형식이 아닌 id", fs, []string{"../x"})
	bad("같은 사람 다른 세션", fs2, []string{id})
	bad("다른 사람", gs, []string{id})
	bad("중복", fs, []string{id, id})
	bad("5개", fs, []string{id, id, id, id, id})
	// 정상 연결.
	r := w.send(fs, map[string]any{"to": []string{gs.name}, "attachments": []string{id}})
	if r.status != 201 {
		t.Fatalf("연결 = %d %v", r.status, r.body)
	}
	if at, _ := r.body["attachments"].([]any); len(at) != 1 || at[0].(map[string]any)["id"] != id {
		t.Errorf("응답 attachments = %v", r.body["attachments"])
	}
	// 이미 단 첨부는 다시 달 수 없다.
	bad("이미 연결", fs, []string{id})
	// 실패한 발송은 첨부를 소비하지 않는다(수신자 해석 실패 등).
	id2 := w.mustUp(fs, "b.txt", []byte("B"))
	if r := w.send(fs, map[string]any{"to": []string{"nobody-here.h.p#1"}, "attachments": []string{id2}}); r.status == 201 {
		t.Fatalf("없는 수신자가 성공했다")
	}
	if r := w.send(fs, map[string]any{"to": []string{gs.name}, "attachments": []string{id2}}); r.status != 201 {
		t.Errorf("재시도 = %d %v", r.status, r.body)
	}
	// 미연결 기한(1시간)이 지나면 못 쓴다.
	id3 := w.mustUp(fs, "c.txt", []byte("C"))
	w.clock.Advance(61 * time.Minute)
	bad("만료", fs, []string{id3})
	// 메시지당 합계 20MiB: 8MiB 3개.
	w.clock.Advance(0)
	var ids []string
	big := append(gzBytes("x")[:10], make([]byte, 8<<20)...)
	for i := range 3 {
		ids = append(ids, w.mustUp(fs, fmt.Sprintf("big%d.gz", i), big))
	}
	if r := w.send(fs, map[string]any{"to": []string{gs.name}, "attachments": ids}); r.status != 413 {
		t.Errorf("합계 초과 = %d %v", r.status, r.body)
	}
	// 첨부 4개는 된다.
	var four []string
	for i := range 4 {
		four = append(four, w.mustUp(fs, fmt.Sprintf("s%d.txt", i), []byte("s")))
	}
	if r := w.send(fs, map[string]any{"to": []string{gs.name}, "attachments": four}); r.status != 201 {
		t.Errorf("4개 = %d %v", r.status, r.body)
	}
}

// ---- 읽기와 권한 ----

func TestAttachVisibilityAndDownloadMatrix(t *testing.T) {
	w := newRoomWorld(t)
	fs, gs := w.sess["frank"], w.sess["grace"]
	fs2 := w.register(w.tok["frank"], "f9", "mbp9", "api")
	cs := w.register(w.tok["carol"], "c1", "pc", "x")
	content := []byte("비밀 노트 SECRETBODY")
	// 미연결 업로드: 올린 세션만 받는다.
	un := w.mustUp(fs, "un.txt", content)
	for label, c := range map[string]struct {
		s  sess
		st int
	}{"올린 세션": {fs, 200}, "같은 사람 다른 세션": {fs2, 404}, "수신자": {gs, 404}, "다른 사람": {cs, 404}} {
		if st, _, _ := w.download(c.s, un); st != c.st {
			t.Errorf("미연결 %s = %d (기대 %d)", label, st, c.st)
		}
	}
	// 연결한 뒤.
	id := w.mustUp(fs, "secret plan.txt", content)
	m := w.send(fs, map[string]any{"to": []string{gs.name}, "text": "첨부 있음", "attachments": []string{id}})
	if m.status != 201 {
		t.Fatalf("send = %d %v", m.status, m.body)
	}
	mid := m.body["id"].(string)
	for label, c := range map[string]struct {
		s  sess
		st int
	}{"발신 세션": {fs, 200}, "수신 세션": {gs, 200}, "발신자의 다른 세션": {fs2, 200}, "비당사자": {cs, 200}} {
		st, h, body := w.download(c.s, id)
		if st != c.st {
			t.Errorf("연결됨 %s = %d (기대 %d)", label, st, c.st)
			continue
		}
		if st == 200 && !bytes.Equal(body, content) {
			t.Errorf("%s 내용 = %q", label, body)
		}
		if st == 404 && strings.Contains(string(body), "secret") {
			t.Errorf("%s 404 본문에 이름이 있다", label)
		}
		if st == 200 && label == "수신 세션" {
			for k, want := range map[string]string{
				"Content-Type": "application/octet-stream", "X-Content-Type-Options": "nosniff",
				"Content-Security-Policy": "sandbox; default-src 'none'", "Cross-Origin-Resource-Policy": "same-origin", "Cache-Control": "private, no-store",
			} {
				if h.Get(k) != want {
					t.Errorf("헤더 %s = %q", k, h.Get(k))
				}
			}
			if cd := h.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, "secret") {
				t.Errorf("Content-Disposition = %q", cd)
			}
			if h.Get("ETag") == "" {
				t.Error("ETag 없음")
			}
		}
	}
	// Range 요청.
	if st, _, body := w.rawReq("GET", "/v1/attachments/"+id, gs, nil, map[string]string{"Range": "bytes=0-2"}); st != 206 || len(body) != 3 {
		t.Errorf("Range = %d %q", st, body)
	}
	// 읽기 응답: 본문 전원 공개라 비당사자도 attachments 를 받는다.
	for label, s := range map[string]sess{"수신": gs, "발신": fs, "비당사자": cs} {
		st, _, b := w.rawReq("GET", "/v1/messages/"+mid, s, nil, nil)
		got := jsonBody(b)
		at, _ := got["attachments"].([]any)
		if st != 200 || len(at) != 1 || at[0].(map[string]any)["name"] != "secret plan.txt" || at[0].(map[string]any)["expired"] != false {
			t.Errorf("%s get = %d %s", label, st, b)
		}
	}
	if in := w.inbox(gs); len(in) != 1 || in[0].(map[string]any)["attachments"] == nil {
		t.Errorf("inbox = %v", in)
	}
	if st, _, b := w.rawReq("GET", "/v1/threads/"+m.body["thread_id"].(string), cs, nil, nil); st != 200 || !strings.Contains(string(b), "secret plan.txt") {
		t.Errorf("비당사자 thread = %d %s", st, b)
	}
	th := w.do("GET", "/v1/threads/"+m.body["thread_id"].(string), gs.tok, gs.key, nil)
	if th.status != 200 || !strings.Contains(fmt.Sprint(th.body), "secret plan.txt") {
		t.Errorf("당사자 thread = %d %v", th.status, th.body)
	}

	// 콘솔: 비당사자도 단건·스레드에서 메타를 받고, 봉투(envelopes)·목록(team 등)에는 이름·개수가 없다.
	gcs, ccs, fcs := w.cs["grace"], w.cs["carol"], w.cs["frank"]
	for label, cs := range map[string]csess{"수신자": gcs, "발신자": fcs, "비당사자": ccs} {
		r := w.get(cs, "/console/api/messages/"+mid)
		at, _ := r.body["attachments"].([]any)
		if r.status != 200 || len(at) != 1 || at[0].(map[string]any)["id"] != id {
			t.Errorf("콘솔 %s 상세 = %d %s", label, r.status, r.raw)
		}
		if th := w.get(cs, "/console/api/threads/"+m.body["thread_id"].(string)); !bytes.Contains(th.raw, []byte("secret plan.txt")) {
			t.Errorf("콘솔 %s 스레드에 첨부가 없다: %s", label, th.raw)
		}
	}
	for _, path := range []string{"/console/api/team", "/console/api/envelopes/" + mid, "/console/api/mine?box=in", "/console/api/team/summary"} {
		if r := w.get(ccs, path); bytes.Contains(r.raw, []byte("secret plan")) || bytes.Contains(r.raw, []byte(`"attachments"`)) {
			t.Errorf("비당사자 %s 에 첨부 메타가 있다: %s", path, r.raw)
		}
	}
}

func TestAttachConsoleDownload(t *testing.T) {
	w := newRoomWorld(t)
	fs, gs := w.sess["frank"], w.sess["grace"]
	id := w.mustUp(fs, "doc.txt", []byte("hello"))
	m := w.send(fs, map[string]any{"to": []string{gs.name}, "attachments": []string{id}})
	if m.status != 201 {
		t.Fatalf("send = %d", m.status)
	}
	path := "/console/api/attachments/" + id
	get := func(cs csess, hdr map[string]string) cresp {
		return w.c(creq{method: "GET", path: path, cookie: cs.cookie, hdr: hdr}) // CSRF 헤더 없이
	}
	if r := get(w.cs["grace"], nil); r.status != 200 || string(r.raw) != "hello" || r.hdr.Get("Content-Disposition") == "" || r.hdr.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("수신자 = %d %q %v", r.status, r.raw, r.hdr)
	}
	if r := get(w.cs["frank"], nil); r.status != 200 {
		t.Errorf("발신자 = %d", r.status)
	}
	if r := get(w.cs["carol"], nil); r.status != 200 || string(r.raw) != "hello" { // 본문 전원 공개
		t.Errorf("비당사자 = %d %s", r.status, r.raw)
	}
	if r := w.c(creq{method: "GET", path: path}); r.status != 401 {
		t.Errorf("무세션 = %d", r.status)
	}
	for site, want := range map[string]int{"same-origin": 200, "none": 200, "cross-site": 403, "same-site": 403} {
		if r := get(w.cs["grace"], map[string]string{"Sec-Fetch-Site": site}); r.status != want {
			t.Errorf("Sec-Fetch-Site=%s → %d (기대 %d)", site, r.status, want)
		}
	}
	// 미연결 업로드는 콘솔에 없다.
	un := w.mustUp(fs, "u.txt", []byte("x"))
	if r := w.c(creq{method: "GET", path: "/console/api/attachments/" + un, cookie: w.cs["frank"].cookie}); r.status != 404 {
		t.Errorf("미연결 = %d", r.status)
	}
	// 관리자 표시가 붙은 계정은 거부한다.
	w.setAdmin("grace", true)
	if r := get(w.cs["grace"], nil); r.status == 200 || bytes.Contains(r.raw, []byte("hello")) {
		t.Errorf("관리자 = %d", r.status)
	}
	// POST 는 라우트가 없다.
	if r := w.c(creq{method: "POST", path: path, cookie: w.cs["frank"].cookie, csrf: w.cs["frank"].csrf, body: map[string]any{}}); r.status == 200 || r.status == 201 {
		t.Errorf("POST = %d", r.status)
	}
}

// 방 글의 첨부: 공개 방은 비참여자·나간 사람도 받고, 비공개 방은 현재 참여자만 받는다(나가면 못 받는다).
func TestAttachRoomAccess(t *testing.T) {
	t.Run("public", func(t *testing.T) { attachRoomAccess(t, "public") })
	t.Run("private", func(t *testing.T) { attachRoomAccess(t, "private") })
}

func attachRoomAccess(t *testing.T, vis string) {
	w := newRoomWorld(t)
	other := 200 // 비참여자·나간 사람의 기대 상태
	if vis == "private" {
		other = 404
	}
	w.mk("frank", "web", vis)
	if vis == "public" {
		w.join("grace", "web")
	} else if err := w.db.Update(func(tx *store.Tx) error {
		room, ok, err := tx.RoomBySlug("web")
		if err != nil || !ok {
			return fmt.Errorf("방 없음 %v", err)
		}
		return tx.AddRoomMember(room.ID, "grace", store.RoleMember)
	}); err != nil {
		t.Fatal(err)
	}
	fs, gs := w.feat("frank"), w.feat("grace")
	cs := w.register(w.tok["carol"], "c1", "pc", "x")
	id := w.mustUp(fs, "room.txt", []byte("room-content"))
	r := w.send(fs, map[string]any{"to": []string{"#web"}, "text": "파일", "attachments": []string{id}})
	if r.status != 201 {
		t.Fatalf("방 글 = %d %v", r.status, r.body)
	}
	if st, _, b := w.download(gs, id); st != 200 || string(b) != "room-content" {
		t.Errorf("참여자 세션 = %d", st)
	}
	if st, _, _ := w.download(cs, id); st != other {
		t.Errorf("비참여자 세션 = %d (기대 %d)", st, other)
	}
	hist := w.get(w.cs["grace"], "/console/api/rooms/web/messages")
	if !bytes.Contains(hist.raw, []byte(`"name":"room.txt"`)) {
		t.Errorf("참여자 기록에 첨부가 없다: %s", hist.raw)
	}
	v1 := w.do("GET", "/v1/rooms/web/messages", gs.tok, gs.key, nil)
	if !strings.Contains(fmt.Sprint(v1.body), "room.txt") {
		t.Errorf("/v1 기록에 첨부가 없다: %v", v1.body)
	}
	if st, _, _ := w.rawReq("GET", "/console/api/attachments/"+id, sess{}, nil, nil); st != 401 {
		t.Errorf("무세션 콘솔 = %d", st)
	}
	if r := w.c(creq{method: "GET", path: "/console/api/attachments/" + id, cookie: w.cs["grace"].cookie}); r.status != 200 {
		t.Errorf("참여자 콘솔 = %d", r.status)
	}
	if r := w.c(creq{method: "GET", path: "/console/api/attachments/" + id, cookie: w.cs["carol"].cookie}); r.status != other {
		t.Errorf("비참여자 콘솔 = %d (기대 %d)", r.status, other)
	}
	// 기록: 공개 방은 비참여자에게 200(첨부 메타 포함), 비공개 방은 존재를 숨겨 404.
	r2 := w.get(w.cs["carol"], "/console/api/rooms/web/messages")
	if vis == "public" && (r2.status != 200 || !bytes.Contains(r2.raw, []byte("room.txt"))) {
		t.Errorf("공개 방 비참여자 기록 = %d %s", r2.status, r2.raw)
	}
	if vis == "private" && (r2.status != 404 || bytes.Contains(r2.raw, []byte("room.txt"))) {
		t.Errorf("비공개 방 비참여자 기록 = %d %s", r2.status, r2.raw)
	}
	// 나가면 비공개 방 첨부는 받을 수 없다(공개 방은 계속 읽을 수 있다).
	w.post(w.cs["grace"], "/console/api/rooms/web/leave", map[string]any{})
	if st, _, _ := w.download(gs, id); st != other {
		t.Errorf("나간 사람 세션 = %d (기대 %d)", st, other)
	}
	if r := w.c(creq{method: "GET", path: "/console/api/attachments/" + id, cookie: w.cs["grace"].cookie}); r.status != other {
		t.Errorf("나간 사람 콘솔 = %d (기대 %d)", r.status, other)
	}
	// 퇴사자: 토큰이 회수돼 세션 API 가 막힌다.
	w.apost(w.ac, "/console/api/admin/persons/frank/disable", map[string]any{"confirm": "frank"})
	if st, _, _ := w.download(fs, id); st == 200 {
		t.Errorf("퇴사자 = %d", st)
	}
}

// 보존: 미연결 1시간, 연결 보존 기간 뒤 내용만 지운다(410), 행이 없는 오래된 파일도 지운다.
func TestAttachSweepAndRetention(t *testing.T) {
	envFilesRetention = 24 * time.Hour
	defer func() { envFilesRetention = 0 }()
	w := newRoomWorld(t)
	fs, gs := w.sess["frank"], w.sess["grace"]
	un := w.mustUp(fs, "un.txt", []byte("U"))
	id := w.mustUp(fs, "keep.txt", []byte("K"))
	m := w.send(fs, map[string]any{"to": []string{gs.name}, "attachments": []string{id}})
	if m.status != 201 {
		t.Fatalf("send = %d %v", m.status, m.body)
	}
	stray := filepath.Join(w.filesDir(), "01ARZ3NDEKTSV4RRFFQ69G5FAV")
	os.WriteFile(stray, []byte("orphan"), 0o600)
	if err := w.srv.Sweep(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{un, id} {
		if _, err := os.Stat(filepath.Join(w.filesDir(), p)); err != nil {
			t.Errorf("스윕이 일찍 지웠다 %s: %v", p, err)
		}
	}
	if _, err := os.Stat(stray); err != nil {
		t.Error("업로드 도중일 수 있는 최근 고아 파일을 바로 지웠다")
	}
	// 1시간 뒤: 미연결과 고아가 사라진다.
	w.clock.Advance(2 * time.Hour)
	w.srv.Sweep()
	if _, err := os.Stat(filepath.Join(w.filesDir(), un)); err == nil {
		t.Error("미연결 파일이 남았다")
	}
	if _, err := os.Stat(stray); err == nil {
		t.Error("고아 파일이 남았다")
	}
	if st, _, _ := w.download(fs, un); st != 404 {
		t.Errorf("지워진 미연결 = %d", st)
	}
	if st, _, _ := w.download(gs, id); st != 200 {
		t.Errorf("보존 중 = %d", st)
	}
	// 보존 기간 뒤: 행은 남고 내용만 지운다.
	w.clock.Advance(25 * time.Hour)
	w.srv.Sweep()
	if _, err := os.Stat(filepath.Join(w.filesDir(), id)); err == nil {
		t.Error("보존 기간이 지난 파일이 남았다")
	}
	st, _, b := w.download(gs, id)
	if st != 410 || jsonBody(b)["error"] != "attachment_expired" {
		t.Errorf("만료 내려받기 = %d %s", st, b)
	}
	// 본문 전원 공개라 비당사자도 만료 여부를 안다.
	if st, _, _ := w.download(w.register(w.tok["carol"], "c1", "pc", "x"), id); st != 410 {
		t.Errorf("비당사자 만료 = %d", st)
	}
	got := w.do("GET", "/v1/messages/"+m.body["id"].(string), gs.tok, gs.key, nil)
	if at, _ := got.body["attachments"].([]any); len(at) != 1 || at[0].(map[string]any)["expired"] != true {
		t.Errorf("만료 표시 = %v", got.body)
	}
	relog := w.consoleLogin(w.tok["grace"], "grace") // 시간이 많이 흘러 옛 콘솔 세션은 만료됐다
	if r := w.c(creq{method: "GET", path: "/console/api/attachments/" + id, cookie: relog.cookie}); r.status != 410 {
		t.Errorf("콘솔 만료 = %d", r.status)
	}
}

// files 기능을 모르는 세션은 본문 끝에 고정 안내 한 줄을 받는다.
func TestAttachLegacyNote(t *testing.T) {
	w := newRoomWorld(t)
	fs, gs := w.sess["frank"], w.sess["grace"]
	id := w.mustUp(fs, "a.txt", []byte("A"))
	m := w.send(fs, map[string]any{"to": []string{gs.name}, "text": "본문", "attachments": []string{id}})
	if m.status != 201 {
		t.Fatalf("send = %d %v", m.status, m.body)
	}
	note := "[baton] 이 메시지에 첨부 1개가 있다. 플러그인을 업데이트해야 받을 수 있다"
	in := w.inbox(gs)
	if len(in) != 1 || !strings.HasSuffix(in[0].(map[string]any)["text"].(string), note) {
		t.Fatalf("옛 세션 inbox = %v", in)
	}
	// features:["files"] 를 알리면 안내가 없다.
	if r := w.do("POST", "/v1/sessions/heartbeat", gs.tok, gs.key, map[string]any{"features": []string{"files"}}); r.status != 200 {
		t.Fatalf("heartbeat = %d", r.status)
	}
	got := w.do("GET", "/v1/messages/"+m.body["id"].(string), gs.tok, gs.key, nil)
	if txt := got.body["text"].(string); strings.Contains(txt, "[baton]") || txt != "본문" {
		t.Errorf("files 세션 text = %q", txt)
	}
	// 첨부 없는 메시지에는 안내가 없다.
	plain := w.send(fs, map[string]any{"to": []string{gs.name}, "text": "평범"})
	if got := w.do("GET", "/v1/messages/"+plain.body["id"].(string), fs.tok, fs.key, nil); strings.Contains(got.body["text"].(string), "[baton]") {
		t.Errorf("발신자 text = %q", got.body["text"])
	}
}

// 감사에는 크기와 종류만 남고 이름·sha 는 남지 않는다.
func TestAttachAuditHasNoNameOrSHA(t *testing.T) {
	w := newRoomWorld(t)
	fs, gs := w.sess["frank"], w.sess["grace"]
	up := w.up(fs, "very-private-name.txt", []byte("audit me"))
	id := up.body["id"].(string)
	w.send(fs, map[string]any{"to": []string{gs.name}, "attachments": []string{id}})
	var dump string
	w.db.View(func(tx *store.Tx) error {
		rows, _ := tx.ListAudit(500)
		for _, r := range rows {
			dump += r.Action + " " + r.Target + " " + r.Detail + "\n"
		}
		return nil
	})
	if !strings.Contains(dump, "attachment.upload") || !strings.Contains(dump, `"kind":"text"`) {
		t.Errorf("업로드 감사 없음:\n%s", dump)
	}
	if strings.Contains(dump, "very-private-name") || strings.Contains(dump, up.body["sha256"].(string)) {
		t.Errorf("감사에 이름 또는 sha 가 있다:\n%s", dump)
	}
}

// 파일 전송을 끈 서버(FilesDir 없음, --files-dir=off)는 JSON 404 files_disabled 를 낸다(브리지는 JSON 이 아닌 404 를 옛 서버로 본다).
func TestAttachFilesDisabled(t *testing.T) {
	envFilesOff = true
	defer func() { envFilesOff = false }()
	e := newEnv(t, 300*time.Millisecond, time.Millisecond)
	tok := e.person("frank")
	s := e.register(tok, "f1", "h", "p")
	if r := e.up(s, "a.txt", []byte("x")); r.status != 404 || r.body["error"] != "files_disabled" {
		t.Errorf("업로드 = %d %v", r.status, r.body)
	}
	if st, _, b := e.download(s, "01ARZ3NDEKTSV4RRFFQ69G5FAV"); st != 404 || jsonBody(b)["error"] != "files_disabled" {
		t.Errorf("내려받기 = %d %s", st, b)
	}
	cs := e.consoleLogin(tok, "frank")
	if r := e.c(creq{method: "GET", path: "/console/api/attachments/01ARZ3NDEKTSV4RRFFQ69G5FAV", cookie: cs.cookie}); r.status != 404 || r.body["error"] != "files_disabled" {
		t.Errorf("콘솔 = %d %s", r.status, r.raw)
	}
}

// ---- 보안 리뷰 반영 ----

// 메시지 턴(mail_turn)에서는 첨부를 보낼 수 없다. 거절돼도 첨부는 소비되지 않는다.
func TestAttachMailTurnBlocked(t *testing.T) {
	w := newRoomWorld(t)
	fs, gs := w.sess["frank"], w.sess["grace"]
	id := w.mustUp(fs, "a.txt", []byte("A"))
	r := w.send(fs, map[string]any{"to": []string{gs.name}, "attachments": []string{id}, "mail_turn": true})
	if r.status != 403 || r.body["error"] != "mail_turn_attach" {
		t.Fatalf("메시지 턴 첨부 = %d %v", r.status, r.body)
	}
	if r := w.send(fs, map[string]any{"to": []string{gs.name}, "attachments": []string{id}}); r.status != 201 {
		t.Errorf("사람 턴 = %d %v", r.status, r.body)
	}
}

// dedup 일치 재요청은 첨부 id 와 무관하게 기존 메시지로 200 이고(응답에 원래 첨부 메타), 새로 올린 미연결 첨부는 버려진다.
func TestAttachDedupRetry(t *testing.T) {
	w := newRoomWorld(t)
	fs, gs := w.sess["frank"], w.sess["grace"]
	a := w.mustUp(fs, "a.txt", []byte("A"))
	first := w.send(fs, map[string]any{"to": []string{gs.name}, "text": "x", "dedup_key": "k1", "attachments": []string{a}})
	if first.status != 201 {
		t.Fatalf("첫 발송 = %d %v", first.status, first.body)
	}
	// 브리지는 재시도 때 파일을 다시 올려 id 가 다르다.
	b := w.mustUp(fs, "a.txt", []byte("A"))
	r := w.send(fs, map[string]any{"to": []string{gs.name}, "text": "x", "dedup_key": "k1", "attachments": []string{b}})
	if r.status != 200 || r.body["id"] != first.body["id"] || r.body["deduped"] != true {
		t.Fatalf("재시도 = %d %v", r.status, r.body)
	}
	if first.body["deduped"] != nil {
		t.Errorf("첫 발송에 deduped 가 있다: %v", first.body)
	}
	at, _ := r.body["attachments"].([]any)
	if len(at) != 1 || at[0].(map[string]any)["id"] != a {
		t.Errorf("재시도 응답 attachments = %v", r.body["attachments"])
	}
	if st, _, _ := w.download(fs, b); st != 404 {
		t.Errorf("버려진 새 업로드가 남았다 = %d", st)
	}
	if _, err := os.Stat(filepath.Join(w.filesDir(), b)); err == nil {
		t.Error("버려진 새 업로드의 파일이 남았다")
	}
	if st, _, _ := w.download(gs, a); st != 200 {
		t.Errorf("원래 첨부 = %d", st)
	}
	if r := w.send(fs, map[string]any{"to": []string{gs.name}, "text": "x", "dedup_key": "k1"}); r.status != 200 || len(r.body["attachments"].([]any)) != 1 {
		t.Errorf("첨부 없는 재요청 = %d %v", r.status, r.body)
	}
}

func gifBytes(frames int) []byte {
	b := []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00")
	for i := 0; i < frames; i++ {
		b = append(b, 0x2C, 0, 0, 0, 0, 1, 0, 1, 0, 0, 2, 2, 0x44, 0x01, 0)
	}
	return append(b, 0x3B)
}

func TestAttachGIFFrameCap(t *testing.T) {
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	if r := w.up(fs, "ok.gif", gifBytes(300)); r.status != 201 {
		t.Errorf("300프레임 = %d %v", r.status, r.body)
	}
	if r := w.up(fs, "many.gif", gifBytes(301)); r.status != 415 {
		t.Errorf("301프레임 = %d %v", r.status, r.body)
	}
	if r := w.up(fs, "cut.gif", gifBytes(3)[:30]); r.status != 415 {
		t.Errorf("잘린 GIF = %d %v", r.status, r.body)
	}
	if r := w.up(fs, "big.png", hugePNG(6000, 5000)); r.status != 413 { // 3천만 픽셀
		t.Errorf("픽셀 상한 = %d %v", r.status, r.body)
	}
}

// 사람당 동시 업로드는 1개다: 다른 세션이어도 같은 사람이면 429.
func TestAttachPersonConcurrency(t *testing.T) {
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	fs2 := w.register(w.tok["frank"], "f9", "mbp9", "api")
	pr, pw := io.Pipe()
	req, _ := http.NewRequest("POST", w.ts.URL+"/v1/attachments?name=slow.txt", pr)
	req.ContentLength = 100
	req.Header.Set("Authorization", "Bearer "+fs.tok)
	req.Header.Set("X-Baton-Session", fs.key)
	done := make(chan struct{})
	go func() {
		if res, err := w.cl.Do(req); err == nil {
			res.Body.Close()
		}
		close(done)
	}()
	pw.Write([]byte("0123456789"))
	got := false
	for i := 0; i < 50 && !got; i++ {
		if r := w.up(fs2, fmt.Sprintf("o%d.txt", i), []byte("x")); r.status == 429 {
			got = true
		} else {
			time.Sleep(20 * time.Millisecond)
		}
	}
	pw.Close()
	<-done
	if !got {
		t.Error("같은 사람의 다른 세션 업로드가 429 가 아니었다")
	}
}

// 최소 전송 속도: 진척이 초당 64KiB 에 못 미치면 408 로 끊어 슬롯을 돌려준다.
func TestAttachSlowUploadCut(t *testing.T) {
	defer server.SetUploadRateCheck(200 * time.Millisecond)()
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	pr, pw := io.Pipe()
	req, _ := http.NewRequest("POST", w.ts.URL+"/v1/attachments?name=slow.txt", pr)
	req.ContentLength = 1 << 20
	req.Header.Set("Authorization", "Bearer "+fs.tok)
	req.Header.Set("X-Baton-Session", fs.key)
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
			t.Errorf("느린 업로드 = %d (408 기대)", st)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("느린 업로드가 끊기지 않았다")
	}
	if r := w.up(fs, "after.txt", []byte("x")); r.status != 201 {
		t.Errorf("끊긴 뒤 슬롯이 돌아오지 않았다 = %d %v", r.status, r.body)
	}
}

// files 를 모르는 세션은 스레드·방 기록에서도 첨부 안내를 받는다. 콘솔에는 붙지 않는다.
func TestAttachLegacyNoteThreadAndRoom(t *testing.T) {
	w := newRoomWorld(t)
	note := "[baton] 이 메시지에 첨부 1개가 있다. 플러그인을 업데이트해야 받을 수 있다"
	fs, gs := w.sess["frank"], w.sess["grace"]
	id := w.mustUp(fs, "a.txt", []byte("A"))
	m := w.send(fs, map[string]any{"to": []string{gs.name}, "text": "본문", "attachments": []string{id}})
	th := w.do("GET", "/v1/threads/"+m.body["thread_id"].(string), gs.tok, gs.key, nil)
	if !strings.Contains(fmt.Sprint(th.body), note) {
		t.Errorf("스레드에 안내가 없다: %v", th.body)
	}
	w.mk("frank", "web", "public")
	w.join("grace", "web")
	ff, gf := w.feat("frank"), w.feat("grace") // rooms 는 알고 files 는 모르는 세션
	rid := w.mustUp(ff, "r.txt", []byte("R"))
	if r := w.send(ff, map[string]any{"to": []string{"#web"}, "text": "방", "attachments": []string{rid}}); r.status != 201 {
		t.Fatalf("방 글 = %d %v", r.status, r.body)
	}
	hist := w.do("GET", "/v1/rooms/web/messages", gf.tok, gf.key, nil)
	if hist.status != 200 || !strings.Contains(fmt.Sprint(hist.body), note) {
		t.Errorf("방 기록에 안내가 없다: %d %v", hist.status, hist.body)
	}
	if h := w.get(w.cs["grace"], "/console/api/rooms/web/messages"); bytes.Contains(h.raw, []byte("[baton]")) {
		t.Errorf("콘솔 기록에 안내가 붙었다: %s", h.raw)
	}
}

// 한글 이름은 filename*(RFC 5987)로 내려가고 ASCII 는 filename= 이다.
func TestAttachContentDispositionNames(t *testing.T) {
	w := newRoomWorld(t)
	fs, gs := w.sess["frank"], w.sess["grace"]
	ko := w.mustUp(fs, "보고서 최종.txt", []byte("K"))
	en := w.mustUp(fs, "report.txt", []byte("E"))
	if r := w.send(fs, map[string]any{"to": []string{gs.name}, "attachments": []string{ko, en}}); r.status != 201 {
		t.Fatalf("send = %d %v", r.status, r.body)
	}
	_, h, _ := w.download(gs, ko)
	if cd := h.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, "filename*=") || strings.Contains(cd, "보고서") {
		t.Errorf("한글 Content-Disposition = %q", cd)
	}
	_, h, _ = w.download(gs, en)
	if cd := h.Get("Content-Disposition"); cd != "attachment; filename=report.txt" {
		t.Errorf("ASCII Content-Disposition = %q", cd)
	}
}

// 본문이 Content-Length 보다 먼저 끊기면 성공하지 않고 파일·슬롯이 남지 않는다.
func TestAttachTruncatedBody(t *testing.T) {
	w := newRoomWorld(t)
	fs := w.sess["frank"]
	pr, pw := io.Pipe()
	req, _ := http.NewRequest("POST", w.ts.URL+"/v1/attachments?name=cut.txt", pr)
	req.ContentLength = 100
	req.Header.Set("Authorization", "Bearer "+fs.tok)
	req.Header.Set("X-Baton-Session", fs.key)
	go func() {
		pw.Write([]byte("only ten b"))
		pw.CloseWithError(io.ErrUnexpectedEOF)
	}()
	if res, err := w.cl.Do(req); err == nil {
		res.Body.Close()
		if res.StatusCode == 201 {
			t.Errorf("끊긴 본문이 201")
		}
	}
	if n := fileCount(t, w.filesDir()); n != 0 {
		t.Errorf("끊긴 업로드의 파일이 남았다: %d", n)
	}
	if r := w.up(fs, "after.txt", []byte("x")); r.status != 201 {
		t.Errorf("끊긴 뒤 슬롯 = %d", r.status)
	}
}

// 스윕은 행이 없는 오래된 .tmp 파일도 지우고 최근 것은 남긴다.
func TestAttachSweepTmpFiles(t *testing.T) {
	w := newRoomWorld(t)
	w.mustUp(w.sess["frank"], "a.txt", []byte("A")) // 디렉터리를 만든다
	old := filepath.Join(w.filesDir(), "01ARZ3NDEKTSV4RRFFQ69G5FAV.tmp")
	fresh := filepath.Join(w.filesDir(), "01ARZ3NDEKTSV4RRFFQ69G5FAW.tmp")
	os.WriteFile(old, []byte("x"), 0o600)
	os.WriteFile(fresh, []byte("x"), 0o600)
	os.Chtimes(old, time.Now().Add(-3*time.Hour), time.Now().Add(-3*time.Hour))
	if err := w.srv.Sweep(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("오래된 .tmp 가 남았다")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("최근 .tmp 를 지웠다")
	}
}
