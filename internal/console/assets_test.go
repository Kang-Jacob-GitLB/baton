package console

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

func readAsset(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(FS(), name)
	if err != nil {
		t.Fatalf("%s 읽기 실패: %v", name, err)
	}
	return string(b)
}

// app.js 는 DOM 을 textContent 로만 만들고 어떤 저장소에도 쓰지 않는다.
func TestAppJSForbiddenPatterns(t *testing.T) {
	js := readAsset(t, "app.js")
	re := regexp.MustCompile(`innerHTML|outerHTML|insertAdjacentHTML|document\.write|\beval\s*\(|\bFunction\s*\(|localStorage|sessionStorage`)
	if found := re.FindAllString(js, -1); len(found) > 0 {
		t.Errorf("app.js 에 금지 패턴: %v", found)
	}
}

// index.html 은 인라인 스크립트·스타일·이벤트 핸들러가 없고 script 는 app.js 하나뿐이다(CSP 대응).
func TestIndexHTMLNoInline(t *testing.T) {
	html := readAsset(t, "index.html")
	ms := regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script>`).FindAllStringSubmatch(html, -1)
	if len(ms) != 1 {
		t.Fatalf("script 태그 %d개, 1개여야 함", len(ms))
	}
	if regexp.MustCompile(`\S`).MatchString(ms[0][2]) {
		t.Errorf("인라인 script 본문이 있다: %q", ms[0][2])
	}
	src := regexp.MustCompile(`src\s*=\s*"([^"]*)"`).FindStringSubmatch(ms[0][1])
	if src == nil || src[1] != "/console/static/app.js" {
		t.Errorf("script src 가 /console/static/app.js 가 아님: %q", ms[0][1])
	}
	for name, pat := range map[string]string{
		"style 속성": `(?i)\sstyle\s*=`,
		"<style":   `(?i)<style\b`,
		"on* 핸들러":  `(?i)\son\w+\s*=`,
	} {
		if regexp.MustCompile(pat).MatchString(html) {
			t.Errorf("index.html 에 %s 가 있다", name)
		}
	}
}

// 아이콘 SVG 는 스크립트·이벤트 핸들러·외부 참조·데이터 URI 가 없다(CSP default-src 'self' 유지).
func TestIconSVGSafe(t *testing.T) {
	for _, n := range []string{"icon.svg", "icon-16.svg"} {
		svg := strings.ReplaceAll(readAsset(t, n), `xmlns="http://www.w3.org/2000/svg"`, "")
		for name, pat := range map[string]string{
			"스크립트·삽입 요소": `(?i)<script|<foreignObject|<style|<image|<use\b|<a\b`,
			"on* 핸들러":    `(?i)\son\w+\s*=`,
			"외부 참조":      `(?i)https?:|data:|javascript:|href\s*=|url\(\s*[^#\s)]`,
			"style 속성":   `(?i)\sstyle\s*=`,
		} {
			if m := regexp.MustCompile(pat).FindString(svg); m != "" {
				t.Errorf("%s 에 %s: %q", n, name, m)
			}
		}
	}
}

// 수동 세션 등록(플러그인 0.3.0~): 설치 단계와 사용 안내가 /baton:join 을 안내하고, 로그인 화면에는 토큰 처음 설정 섹션이 없다.
func TestJoinGuidanceAndNoLoginSetup(t *testing.T) {
	js := readAsset(t, "app.js")
	for _, want := range []string{"/baton:join", "/baton:leave", "메일 받을 세션 등록"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js 에 %q 안내가 없다", want)
		}
	}
	for _, bad := range []string{"처음이세요", "/login/setup", "세션이 자동으로 등록", "한 번 더 한 뒤에 붙습니다"} {
		if strings.Contains(js, bad) {
			t.Errorf("app.js 에 더 이상 쓰지 않는 문구 %q 가 있다", bad)
		}
	}
}

// 첫 /restart 한 번에 메일 도구가 켜진다. "한 번 더 /restart" 라는 옛 안내가 남지 않는다.
func TestNoSecondRestartGuidance(t *testing.T) {
	js := readAsset(t, "app.js")
	if strings.Contains(js, "한 번 더") {
		t.Error("app.js 에 '한 번 더' 재시작 안내가 남아 있다")
	}
	for _, want := range []string{"바로 메일 도구가 켜집니다", "plugin:baton:mail"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js 에 %q 안내가 없다", want)
		}
	}
}
