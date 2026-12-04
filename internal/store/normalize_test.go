package store

import "testing"

func TestNormalizeLabel(t *testing.T) {
	cases := []struct{ in, want string }{
		{"mbp", "mbp"},
		{"My_Proj", "my-proj"},
		{"api-v2", "api-v2"},
		{"a--b", "a--b"}, // 허용 문자만이면 예전 그대로
		{"-abc-", "-abc-"},
		{"가나다-PC", "pc"},
		{"가나다-pc-1", "pc-1"},
		{"한글a한글b", "a-b"},
		{"__proj__", "proj"},
		{"a b  c", "a-b-c"},
		{"", "unknown"},
		{"   ", "unknown"},
	}
	for _, c := range cases {
		if got := NormalizeLabel(c.in); got != c.want {
			t.Errorf("NormalizeLabel(%q)=%q want %q", c.in, got, c.want)
		}
	}
}

func TestNormalizeLabelHashFallback(t *testing.T) {
	a, b := NormalizeLabel("가나다"), NormalizeLabel("라마바")
	if a == b || len(a) != 8 || a[:2] != "h-" {
		t.Fatalf("a=%q b=%q", a, b)
	}
	if NormalizeLabel("가나다") != a || NormalizeLabel("_가나다_") == "" {
		t.Fatal("같은 입력은 같은 값이어야 한다")
	}
	if got := NormalizeLabel("--"); got == "" || got[:2] != "h-" && got != "--" {
		t.Fatalf("%q", got)
	}
}

func TestNormalizeHostKorean(t *testing.T) {
	if got := NormalizeHost("가나다-PC.corp"); got != "pc" {
		t.Fatal(got)
	}
}
