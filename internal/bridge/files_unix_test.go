//go:build unix

package bridge

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// FIFO 를 첨부하면 open 이 막혀 브리지가 멈추지 않고 열기 전에 거부돼야 한다.
func TestSendAttachFIFORejectedImmediately(t *testing.T) {
	s, cwd := liveSetup(t, nil)
	if err := syscall.Mkfifo(filepath.Join(cwd, "pipe.txt"), 0o600); err != nil {
		t.Skip("mkfifo 불가:", err)
	}
	done := make(chan string, 1)
	go func() {
		out, isErr := callText(t, s, "send", `{"session_ref":"`+sid+`","to":["grace"],"kind":"info","subject":"s","text":"t","attach":["pipe.txt"]}`)
		if !isErr {
			out = "오류가 아님: " + out
		}
		done <- out
	}()
	select {
	case out := <-done:
		if !strings.Contains(out, "일반 파일만") {
			t.Fatalf("%s", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("FIFO open 에서 멈췄다")
	}
}
