package bridge

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"baton/internal/client"
)

// 실제 서버와 브리지를 묶어 대용량 첨부를 끝까지 돌린다. 서버의 시험용 한도 조절(SetLargeLimits)은 server 의 시험 파일에만 있어
// 여기서는 서버 기본 조각(8MiB)을 그대로 쓰고, 조각이 둘(8+1MiB)이 되도록 9MiB 파일을 쓰고 문턱만 256KiB 로 줄인다.
func largeLive(t *testing.T) (*liveWorld, string, []byte) {
	t.Helper()
	oldTh := largeThreshold
	largeThreshold = 256 << 10
	t.Cleanup(func() { largeThreshold = oldTh })

	data := make([]byte, 9<<20)
	rand.New(rand.NewSource(7)).Read(data)
	data[0], data[1] = 'L', 'U' // 실행 형식 매직(MZ·ELF 등)과 겹치지 않게
	w := newLiveWorld(t, "frank", "grace")
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "fw.lu5"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return w, cwd, data
}

func seenAt(t *testing.T, s *Server, ref, cwd string) {
	t.Helper()
	if err := client.SaveSeen(s.cfg.DataDir, ref, client.Seen{CWD: cwd, Source: "startup", At: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
}

var largeAttRe = regexp.MustCompile(`\[첨부 [0-9a-f]+\] id=(\S+) `)

func TestLiveLargeFlow(t *testing.T) {
	w, cwd, data := largeLive(t)
	feats := []string{"rooms", "files", "files-large"}
	fb, fref := w.actorWith("frank", "mbp", feats)
	gb, gref := w.actorWith("grace", "ws01", feats)
	seenAt(t, fb, fref, cwd)

	out, isErr := call(t, fb, fref, "send", map[string]any{"to": []string{"grace"}, "kind": "info", "subject": "펌웨어", "text": "받아", "attach": []string{"fw.lu5"}})
	if isErr || !strings.Contains(out, "첨부 1개") {
		t.Fatalf("send: isError=%v\n%s", isErr, out)
	}
	in, isErr := call(t, gb, gref, "inbox", map[string]any{})
	m := largeAttRe.FindStringSubmatch(in)
	if isErr || m == nil || !strings.Contains(in, "class=large") {
		t.Fatalf("inbox: isError=%v\n%s", isErr, in)
	}
	saved, isErr := call(t, gb, gref, "attachment_save", map[string]any{"id": m[1]})
	path := filepath.Join(gb.cfg.DataDir, "received", m[1], "fw.lu5")
	if isErr || !strings.Contains(saved, path) {
		t.Fatalf("save: isError=%v\n%s", isErr, saved)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	a, b := sha256.Sum256(got), sha256.Sum256(data)
	if a != b {
		t.Fatalf("sha 불일치: %s != %s (len %d)", hex.EncodeToString(a[:]), hex.EncodeToString(b[:]), len(got))
	}
	// 같은 id 를 다시 저장하면 멱등이다.
	if saved, isErr := call(t, gb, gref, "attachment_save", map[string]any{"id": m[1]}); isErr {
		t.Fatalf("재저장: %s", saved)
	}
	// 보낸 뒤 로컬 업로드 상태 파일은 남지 않는다.
	if ents, _ := os.ReadDir(filepath.Join(fb.cfg.DataDir, "uploads")); len(ents) != 0 {
		t.Fatalf("업로드 상태 파일이 남았다: %v", ents)
	}
}

func TestLiveLargeBudgetResume(t *testing.T) {
	w, cwd, data := largeLive(t)
	feats := []string{"rooms", "files", "files-large"}
	fb, fref := w.actorWith("frank", "mbp", feats)
	gb, gref := w.actorWith("grace", "ws01", feats)
	seenAt(t, fb, fref, cwd)
	args := func() map[string]any {
		return map[string]any{"to": []string{"grace"}, "kind": "info", "subject": "펌웨어", "text": "받아", "attach": []string{"fw.lu5"}}
	}

	old := largeCallBudget
	largeCallBudget = time.Nanosecond
	out, isErr := call(t, fb, fref, "send", args())
	largeCallBudget = old
	if !isErr || !strings.Contains(out, "메시지는 아직 보내지 않았다") {
		t.Fatalf("예산 초과: isError=%v\n%s", isErr, out)
	}
	if in, _ := call(t, gb, gref, "inbox", map[string]any{}); largeAttRe.MatchString(in) {
		t.Fatalf("예산 초과인데 메시지가 갔다:\n%s", in)
	}
	if ents, _ := os.ReadDir(filepath.Join(fb.cfg.DataDir, "uploads")); len(ents) != 1 {
		t.Fatalf("상태 파일 1개 기대: %v", ents)
	}

	out, isErr = call(t, fb, fref, "send", args())
	if isErr || !strings.Contains(out, "첨부 1개") {
		t.Fatalf("이어 올리기: isError=%v\n%s", isErr, out)
	}
	in, _ := call(t, gb, gref, "inbox", map[string]any{})
	m := largeAttRe.FindStringSubmatch(in)
	if m == nil {
		t.Fatal(in)
	}
	if saved, isErr := call(t, gb, gref, "attachment_save", map[string]any{"id": m[1]}); isErr {
		t.Fatalf("save: %s", saved)
	}
	got, _ := os.ReadFile(filepath.Join(gb.cfg.DataDir, "received", m[1], "fw.lu5"))
	if !bytes.Equal(got, data) {
		t.Fatalf("내용 불일치 len=%d", len(got))
	}
}

// files-large 표시가 없는 세션은 대용량 메타 대신 안내만 받고, 직접 받으려 하면 막힌다.
func TestLiveLargeLegacySession(t *testing.T) {
	w, cwd, _ := largeLive(t)
	fb, fref := w.actorWith("frank", "mbp", []string{"rooms", "files", "files-large"})
	gb, gref := w.actorWith("grace", "ws01", []string{"rooms", "files"})
	seenAt(t, fb, fref, cwd)
	if out, isErr := call(t, fb, fref, "send", map[string]any{"to": []string{"grace"}, "kind": "info", "subject": "펌웨어", "text": "받아", "attach": []string{"fw.lu5"}}); isErr {
		t.Fatalf("send: %s", out)
	}
	in, isErr := call(t, gb, gref, "inbox", map[string]any{})
	if isErr || largeAttRe.MatchString(in) || !strings.Contains(in, "대용량 첨부 1개") {
		t.Fatalf("옛 세션 inbox: isError=%v\n%s", isErr, in)
	}
}
