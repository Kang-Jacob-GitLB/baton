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

// app.js 는 DOM 을 textContent 로만 만들고 localStorage 를 쓰지 않는다. sessionStorage 는 답장 초안(draft*) 한 곳에만 허용한다.
func TestAppJSForbiddenPatterns(t *testing.T) {
	js := readAsset(t, "app.js")
	re := regexp.MustCompile(`innerHTML|outerHTML|insertAdjacentHTML|document\.write|\beval\s*\(|\bFunction\s*\(|localStorage`)
	if found := re.FindAllString(js, -1); len(found) > 0 {
		t.Errorf("app.js 에 금지 패턴: %v", found)
	}
	// sessionStorage 는 답장 초안 헬퍼(draftSave/draftLoad/draftClearAll/draftPurgeOthers) 안에서만, 토큰·비밀번호는 절대 넣지 않는다.
	for _, line := range strings.Split(js, "\n") {
		if strings.Contains(line, "sessionStorage") && !regexp.MustCompile(`^\s*function draft(Save|Load|ClearAll|PurgeOthers)\(`).MatchString(line) {
			t.Errorf("sessionStorage 는 draft* 헬퍼에서만 쓴다: %q", strings.TrimSpace(line))
		}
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
	for _, want := range []string{"/baton:join", "/baton:leave", "메시지 받을 세션 등록"} {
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

// 토큰 발급 화면은 이미 설치한 사람에게 /baton:token 을 안내한다.
func TestTokenPanelGuidesBatonToken(t *testing.T) {
	if js := readAsset(t, "app.js"); !strings.Contains(js, "/baton:token") {
		t.Error("app.js 에 /baton:token 안내가 없다")
	}
}

// 첫 /restart 한 번에 메시지 도구가 켜진다. "한 번 더 /restart" 라는 옛 안내가 남지 않는다.
func TestNoSecondRestartGuidance(t *testing.T) {
	js := readAsset(t, "app.js")
	if strings.Contains(js, "한 번 더") {
		t.Error("app.js 에 '한 번 더' 재시작 안내가 남아 있다")
	}
	for _, want := range []string{"바로 메시지 도구가 켜집니다", "plugin:baton:mail"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js 에 %q 안내가 없다", want)
		}
	}
}

// 자동 갱신: 변경 커서 폴링(5초, 최대 60초 백오프, 숨김 탭 중단)이 있고, 새로 쓰는 코드도 금지 싱크 없이 textContent 만 쓴다.
func TestAutoRefreshPolling(t *testing.T) {
	js := readAsset(t, "app.js")
	for _, want := range []string{"POLL_MS = 5000", "POLL_MAX_MS = 60000", "'/changes'", "visibilitychange", "visibilityState", "pollStart(", "composerDirty"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js 에 %q 가 없다", want)
		}
	}
	// 자동 갱신은 읽음 표시·감사를 남기는 /messages/{id} 를 폴링하지 않는다(봉투 API 만 쓴다).
	i := strings.Index(js, "function refreshDetail()")
	if i < 0 {
		t.Fatal("refreshDetail 이 없다")
	}
	j := strings.Index(js[i:], "// 상세\n")
	if body := js[i : i+j]; strings.Contains(body, "'/messages/'") {
		t.Error("refreshDetail 이 /messages/ 를 호출한다(읽음 표시·감사가 쌓인다)")
	}
}

// 자동 갱신 견고성: 행 기준 중복 판정, 순차 요청, 커서 확정 조건, KPI 제한, 로그아웃 세대.
func TestAutoRefreshRobustness(t *testing.T) {
	js := readAsset(t, "app.js")
	for _, want := range []string{
		"if (rows[m.id]) return;",          // load: 중복은 행 기준
		"if (!rows[m.id]) added.push",      // mergeFresh: 새 행 기준
		"if (id !== sel) delete items[id]", // 선택한 메시지의 items 는 지우지 않는다
		"loadKpi(true)",                    // 폴링 촉발 KPI 는 제한된다
		"30000 - (Date.now() - kpiAt)",     // 30초에 한 번
		"ok !== false",                     // 성공일 때만 커서 확정
		"S.lgen",                           // 로그아웃 세대
		"function () { return loadKpi(true); }",
		"armKpi(",              // 타이머 KPI 도 목록 로드·갱신이 끝난 뒤
		"afterLoad = function", // 첫 로드 뒤에 선택·KPI
		"want = id",            // 라우트 변경은 want 기준
		"e.status === 403 || e.status === 404",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js 에 %q 가 없다", want)
		}
	}
	// refresh 는 목록 요청이 끝난 뒤에 KPI 를 부른다(동시 1건 제한): 함수 시작부에서 loadKpi 를 바로 부르면 안 된다.
	i := strings.Index(js, "function refresh() {")
	if i < 0 {
		t.Fatal("refresh 가 없다")
	}
	if head := js[i : i+200]; strings.Contains(head, "loadKpi(") {
		t.Error("refresh 가 목록 요청 전에 loadKpi 를 부른다")
	}
}

// 설치 안내: 설치 범위 선택·설정 화면 조작 방법을 토큰 화면에 적는다.
func TestInstallStepsScopeAndSave(t *testing.T) {
	js := readAsset(t, "app.js")
	if n := strings.Count(js, "Install for you (user scope)"); n < 1 {
		t.Errorf("설치 범위 안내가 %d곳뿐이다", n)
	}
	if n := strings.Count(js, "`Save`"); n < 1 {
		t.Errorf("Save 안내가 %d곳뿐이다", n)
	}
	if !strings.Contains(js, "/exit") {
		t.Error("Windows 재시작 안내(/exit)가 없다")
	}
}

// 접속된 세션 표: 팀 현황·계정이 /team/sessions 를 읽고, 빈 안내와 이름 복사 버튼을 갖는다. 계정은 더 이상 summary 로 세션 수만 세지 않는다.
func TestSessionListUI(t *testing.T) {
	js := readAsset(t, "app.js")
	for _, want := range []string{"'/team/sessions'", "접속된 세션", "sessTable(", "sessEmpty(", "/baton:join", "copyBtn(function () { return r.name; }"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js 에 %q 가 없다", want)
		}
	}
	if strings.Contains(js, "등록된 세션 ' + n") || strings.Contains(js, "세션별 목록은 콘솔에서 볼 수 없습니다") {
		t.Error("계정 화면에 옛 '등록된 세션 N개' 문구가 남았다")
	}
	css := readAsset(t, "app.css")
	if !strings.Contains(css, ".bt-table") {
		t.Error("app.css 에 세션 표 스타일이 없다")
	}
}

// 구조 안내는 같은 탭에서 pushState/popstate 로 오가고(새 탭 없음), 그림은 createElementNS 로 만든다.
func TestGuideSPANavigation(t *testing.T) {
	js := readAsset(t, "app.js")
	for _, want := range []string{"history.pushState", "'popstate'", "createElementNS", "function archSvg", "구조 안내", "LINK = { kind: 'join'"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js 에 %q 가 없다", want)
		}
	}
	for _, bad := range []string{`target="_blank"`, "사용 안내 (새 탭)", "guideBody", "location.assign(GUIDE_URL)"} {
		if strings.Contains(js, bad) {
			t.Errorf("app.js 에 있으면 안 되는 %q 가 있다", bad)
		}
	}
	css := readAsset(t, "app.css")
	for _, want := range []string{".bt-garch", ".bt-two", ".bt-install"} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css 에 %q 가 없다", want)
		}
	}
}

// 확인은 window.confirm 이 아니라 <dialog class="bt-dialog"> 로 받는다(첫 포커스 취소, Esc 취소). 토스트는 경고 변형이 있다.
func TestConfirmDialogUI(t *testing.T) {
	js := readAsset(t, "app.js")
	if strings.Contains(js, "window.confirm") || strings.Contains(js, " confirm(") {
		t.Error("app.js 에 window.confirm 이 남았다")
	}
	for _, want := range []string{"function confirmDialog", "showModal()", "'bt-dialog'", "function closeDialog", "is-warn"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js 에 %q 가 없다", want)
		}
	}
	css := readAsset(t, "app.css")
	for _, want := range []string{".bt-dialog", ".bt-dialog::backdrop", ".bt-toast.is-warn"} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css 에 %q 가 없다", want)
		}
	}
	if strings.Contains(css, "dashed") || strings.Contains(css, "dotted") {
		t.Error("app.css 에 점선이 있다(디자인 시스템은 점선을 쓰지 않는다)")
	}
}
