package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSharedStubFixtures 는 scripts/testdata/stub-mcp 공유 픽스처(sh 런처와 같은 계약)를 돌린다.
func TestSharedStubFixtures(t *testing.T) {
	ins, _ := filepath.Glob("../../scripts/testdata/stub-mcp/*.in")
	if len(ins) == 0 {
		t.Skip("공유 픽스처가 없음")
	}
	for _, in := range ins {
		t.Run(filepath.Base(in), func(t *testing.T) {
			input, err := os.ReadFile(in)
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(strings.TrimSuffix(in, ".in") + ".out")
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			if code := runStub(bytes.NewReader(input), &out); code != 0 {
				t.Fatalf("exit %d", code)
			}
			for _, c := range out.Bytes() {
				if c >= 0x80 {
					t.Fatalf("ASCII 가 아님: %q", out.String())
				}
			}
			g := strings.Split(strings.TrimSpace(out.String()), "\n")
			w := strings.Split(strings.TrimSpace(string(want)), "\n")
			if len(g) != len(w) {
				t.Fatalf("줄 수 got %d want %d\n%s", len(g), len(w), out.String())
			}
			for i := range g {
				var a, b any
				if err := json.Unmarshal([]byte(g[i]), &a); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal([]byte(w[i]), &b); err != nil {
					t.Fatal(err)
				}
				if !fixtureSame(a, b) {
					t.Errorf("%d번째 줄\n got:  %s\n want: %s", i+1, g[i], w[i])
				}
			}
			if !bytes.HasSuffix(out.Bytes(), []byte("\n")) {
				t.Error("마지막 줄에 개행이 없다")
			}
		})
	}
}

// fixtureSame 은 compare.py 와 같은 규칙이다("<any>" 는 비어 있지 않은 문자열).
func fixtureSame(a, b any) bool {
	switch bv := b.(type) {
	case string:
		as, ok := a.(string)
		if bv == "<any>" {
			return ok && as != ""
		}
		return ok && as == bv
	case map[string]any:
		am, ok := a.(map[string]any)
		if !ok || len(am) != len(bv) {
			return false
		}
		for k, v := range bv {
			if x, ok := am[k]; !ok || !fixtureSame(x, v) {
				return false
			}
		}
		return true
	case []any:
		al, ok := a.([]any)
		if !ok || len(al) != len(bv) {
			return false
		}
		for i := range bv {
			if !fixtureSame(al[i], bv[i]) {
				return false
			}
		}
		return true
	}
	return a == b
}
