package server

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"baton/internal/store"
)

// 첨부 연결 뒤 5xx 가 나면 메시지·연결이 함께 롤백되어 첨부는 미연결로 남고, 재시도하면 다시 쓸 수 있다.
func TestAttachLinkRollsBackOnServerError(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := New(Config{DB: db, FilesDir: filepath.Join(dir, "files")})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	var tok, key [2]string
	for i, p := range []string{"frank", "grace"} {
		db.Update(func(tx *store.Tx) error {
			tx.AddPerson(p)
			tok[i], _ = tx.IssueToken(p)
			_, key[i], _ = tx.RegisterSession(store.RegisterInput{Person: p, ClaudeSessionID: "c" + p, Host: "h", Project: "p"})
			return nil
		})
	}
	do := func(method, path string, body []byte) (int, string) {
		req, _ := http.NewRequest(method, ts.URL+path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok[0])
		req.Header.Set("X-Baton-Session", key[0])
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var b bytes.Buffer
		b.ReadFrom(r.Body)
		return r.StatusCode, b.String()
	}
	st, out := do("POST", "/v1/attachments?name=a.txt", []byte("hello"))
	if st != 201 {
		t.Fatalf("업로드 = %d %s", st, out)
	}
	id := out[len(`{"id":"`) : len(`{"id":"`)+26]
	send := `{"to":["grace"],"kind":"info","subject":"s","text":"t","attachments":["` + id + `"]}`

	s.afterInsertHook = func() error { return errors.New("주입된 오류") }
	if st, _ := do("POST", "/v1/messages", []byte(send)); st != 500 {
		t.Fatalf("주입 오류 = %d", st)
	}
	s.afterInsertHook = nil
	db.View(func(tx *store.Tx) error {
		a, ok, _ := tx.AttachmentByID(id)
		if !ok || a.MessageID != "" {
			t.Errorf("롤백 뒤 첨부 = %+v (미연결이어야 한다)", a)
		}
		return nil
	})
	if st, out := do("POST", "/v1/messages", []byte(send)); st != 201 {
		t.Fatalf("재시도 = %d %s", st, out)
	}
}

// 용량은 본문을 읽기 전 검사와 저장 트랜잭션 안 재확인 두 번 본다. 사전 검사를 통과한 뒤 다른 업로드가 먼저 채우면 저장이 413 으로 실패하고 파일은 남지 않는다.
func TestAttachQuotaRecheckInTx(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := New(Config{DB: db, FilesDir: filepath.Join(dir, "files"), FilesMax: 1000})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	var tok, key string
	db.Update(func(tx *store.Tx) error {
		tx.AddPerson("frank")
		tok, _ = tx.IssueToken("frank")
		_, key, _ = tx.RegisterSession(store.RegisterInput{Person: "frank", ClaudeSessionID: "c", Host: "h", Project: "p"})
		return nil
	})
	s.beforeAttachInsert = func() {
		db.Update(func(tx *store.Tx) error {
			now := tx.Now()
			return tx.InsertAttachment(store.Attachment{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", Person: "grace", SessionID: 99, SessionName: "x", Name: "f.gz", Size: 990,
				SHA256: "x", Type: "application/gzip", Kind: "archive", Created: now, ExpiresAt: now.Add(time.Hour)}, 0, 0)
		})
	}
	body := bytes.Repeat([]byte("x"), 100)
	req, _ := http.NewRequest("POST", ts.URL+"/v1/attachments?name=a.txt", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("X-Baton-Session", key)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != 413 {
		t.Fatalf("재확인 = %d (413 기대)", r.StatusCode)
	}
	ents, _ := os.ReadDir(filepath.Join(dir, "files"))
	if len(ents) != 0 {
		t.Errorf("실패한 업로드의 파일이 남았다: %d", len(ents))
	}
}

// 동시 업로드 한도: 세션 1, 사람 1, 서버 6.
func TestAcquireUploadLimits(t *testing.T) {
	s := New(Config{})
	if !s.acquireUpload(1, "a") || s.acquireUpload(1, "a") || s.acquireUpload(2, "a") {
		t.Fatal("세션·사람 한도가 맞지 않다")
	}
	for i := int64(10); i < 15; i++ { // 서버 전체 6 중 5개 더
		if !s.acquireUpload(i, fmt.Sprintf("p%d", i)) {
			t.Fatalf("%d 번째 슬롯을 못 잡았다", i)
		}
	}
	if s.acquireUpload(99, "zz") {
		t.Error("서버 한도 6 을 넘어 잡혔다")
	}
	s.releaseUpload(1, "a")
	if !s.acquireUpload(99, "zz") {
		t.Error("해제한 슬롯을 다시 잡지 못했다")
	}
}

// dedup 로 버리는 미연결 첨부는 커밋 뒤에만 파일을 지운다: 트랜잭션이 롤백되면 행이 살아나고 파일도 그대로다.
func TestDiscardAttachmentsWaitsForCommit(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := New(Config{DB: db, FilesDir: filepath.Join(dir, "files")})
	var sess store.Session
	db.Update(func(tx *store.Tx) error {
		tx.AddPerson("frank")
		sess, _, _ = tx.RegisterSession(store.RegisterInput{Person: "frank", ClaudeSessionID: "c", Host: "h", Project: "p"})
		return nil
	})
	id := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	os.MkdirAll(s.cfg.FilesDir, 0o700)
	os.WriteFile(s.attachPath(id), []byte("x"), 0o600)
	db.Update(func(tx *store.Tx) error {
		now := tx.Now()
		return tx.InsertAttachment(store.Attachment{ID: id, Person: "frank", SessionID: sess.ID, SessionName: sess.Name, Name: "a.txt", Size: 1,
			SHA256: "x", Type: "text/plain", Kind: "text", Created: now, ExpiresAt: now.Add(time.Hour)}, 0, 0)
	})
	c := &reqCtx{person: "frank", sess: sess}
	boom := errors.New("롤백")
	err = db.Update(func(tx *store.Tx) error {
		s.discardAttachments(tx, c, sess, []string{id})
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if _, serr := os.Stat(s.attachPath(id)); serr != nil {
		t.Error("롤백된 트랜잭션인데 파일이 지워졌다")
	}
	db.View(func(tx *store.Tx) error {
		if _, ok, _ := tx.AttachmentByID(id); !ok {
			t.Error("롤백됐는데 행이 사라졌다")
		}
		return nil
	})
	// 커밋되면 호출자가 파일을 지운다.
	c.discard = nil
	if err := db.Update(func(tx *store.Tx) error { s.discardAttachments(tx, c, sess, []string{id}); return nil }); err != nil {
		t.Fatal(err)
	}
	s.removeAttachFiles(c.discard)
	if _, serr := os.Stat(s.attachPath(id)); serr == nil {
		t.Error("커밋 뒤에도 파일이 남았다")
	}
}
