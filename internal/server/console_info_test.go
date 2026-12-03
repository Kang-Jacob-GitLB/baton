package server

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// Config.Commit 이 /console/api/info 의 commit 으로 나가고, 비면 "unknown" 이다.
func TestConsoleInfoCommit(t *testing.T) {
	for cfg, want := range map[string]string{"": "unknown", "abc1234": "abc1234"} {
		s := New(Config{Version: "1.2.3", Commit: cfg})
		rec := httptest.NewRecorder()
		s.handleConsoleInfo(rec, httptest.NewRequest("GET", "/console/api/info", nil))
		if !strings.Contains(rec.Body.String(), `"commit":"`+want+`"`) {
			t.Errorf("Commit=%q: %s", cfg, rec.Body.String())
		}
	}
}
