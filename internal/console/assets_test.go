//go:build console

package console

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"strconv"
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

// app.js 는 DOM 을 textContent 로만 만든다. localStorage 는 알림 켬 표시(notifyWanted/notifyRemember, 값 "1" 하나)와 릴리스 노트 마지막 확인 버전(seenGet/seenSet, 키 baton.releases.seen), 설치 안내 띠 '나중에' 시각(setupLaterOn/setupLaterSet, 키 baton.setup.later|<사람>)에만 허용한다.
// sessionStorage 는 답장 초안(draft*) 한 곳에만 허용한다.
func TestAppJSForbiddenPatterns(t *testing.T) {
	js := readAsset(t, "app.js")
	re := regexp.MustCompile(`innerHTML|outerHTML|insertAdjacentHTML|document\.write|\beval\s*\(|\bFunction\s*\(|setAttribute\('style'`)
	if found := re.FindAllString(js, -1); len(found) > 0 {
		t.Errorf("app.js 에 금지 패턴: %v", found)
	}
	okLS := regexp.MustCompile(`^\s*function (notify(Wanted|Remember|Deferred|Defer)|seen(Get|Set)|setupLater(On|Set))\(`)
	for _, line := range strings.Split(js, "\n") {
		if strings.Contains(line, "localStorage") && !okLS.MatchString(line) {
			t.Errorf("localStorage 는 알림 표시 헬퍼(notifyWanted·Remember·Deferred·Defer, 릴리스 노트 seenGet·seenSet, 설치 띠 setupLaterOn·Set)에서만 쓴다: %q", strings.TrimSpace(line))
		}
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
		"if (!tid || rows[tid] || !matchThread(t)) return;", // load: 중복은 행 기준
		"if (!rows[t.thread_id]) added.push",                // mergeFresh: 새 행 기준
		"delete rows[id]; delete th[id];",                   // 사라진 대화 행만 지운다
		"loadKpi(true)",                                     // 폴링 촉발 KPI 는 제한된다
		"30000 - (Date.now() - kpiAt)",                      // 30초에 한 번
		"ok !== false",                                      // 성공일 때만 커서 확정
		"S.lgen",                                            // 로그아웃 세대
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

// 브라우저 알림·탭 제목 안 읽음 수(전역 감시): 사용자 동작 안에서 권한을 묻고, 가려진 탭에서도 도는 별도 감시가 있으며,
// 서비스 워커·웹 푸시·본문 미리보기를 쓰지 않는다.
func TestBrowserNotification(t *testing.T) {
	js := readAsset(t, "app.js")
	for _, want := range []string{
		"requestPermission",                // 켤 때 권한을 묻는다
		"isSecureContext",                  // 보안 맥락이 아니면 안내
		"'unsupported'",                    // 미지원 안내
		"localStorage.setItem(notifyKey()", // 켠 상태 기억(사람별)
		"NW_HID_MS = 30000",                // 가려진 동안 30초
		"watchTick(",                       // 화면별 폴러와 따로 도는 감시
		"'/mine?box=in&limit='",            // 받은 메시지 목록으로 안 읽음·새 메시지를 가린다
		"tag: 'baton-msg-'",                // 같은 메시지를 두 번 알리지 않는다
		"'새 메시지 ' + msgs.length + '건'",     // 여러 개는 한 알림으로
		"watchStop()",                      // 로그아웃·401 에서 멈춤
		"function setTitle(",               // 탭 제목 안 읽음 수
		"getItem(k) !== '0'",               // 기본 켜짐: 저장 값 0 일 때만 꺼짐
		"bannerEnsure(",                    // 권한을 묻기 전 안내 띠
		"bt-nbar",
		"function notifyEnable(",     // 띠 버튼은 끄는 분기가 없는 켜기 전용
		"permissions.query",          // 밖에서 권한이 바뀌면 다시 그린다
		"NW.leaving",                 // 로그아웃 중에는 띠를 그리지 않는다
		"notifyDefer(",               // [나중에] 는 다시 띄우지 않는다
		"consoleUnread(",             // 대상은 내 콘솔 수신함(<나>.console) 앞으로 온 안 읽은 메시지
		"notifyGo(",                  // 구조 안내 등 단독 화면에서도 콘솔로 이동
		"addEventListener('storage'", // 다른 탭의 켜기·끄기를 맞춘다
		"n.onclick",                  // 클릭하면 탭에 포커스를 주고 상세로 이동
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js 에 %q 가 없다", want)
		}
	}
	for _, bad := range []string{"serviceWorker", "PushManager", "showNotification"} {
		if strings.Contains(js, bad) {
			t.Errorf("app.js 에 서비스 워커·웹 푸시 흔적 %q 가 있다", bad)
		}
	}
	// 알림 본문에는 제목만 넣는다(메시지 본문 text 를 읽지 않는다).
	i := strings.Index(js, "function notifyShow(")
	if i < 0 {
		t.Fatal("notifyShow 를 찾지 못했다")
	}
	j := strings.Index(js[i:], "function notifyAsk(")
	if j < 0 {
		t.Fatal("notifyAsk 를 찾지 못했다")
	}
	if body := js[i : i+j]; strings.Contains(body, ".text") {
		t.Error("notifyShow 가 메시지 본문(.text)을 쓴다")
	}
}

// 구조 안내(guide)는 0.3.9 기능을 설명한다: 받을 세션이 없을 때의 콘솔 수신함 폴백, 브라우저 알림.
func TestGuideExplainsConsoleInboxAndNotify(t *testing.T) {
	js := readAsset(t, "app.js")
	i := strings.Index(js, "var ARCH_FLOWS = [")
	if i < 0 {
		t.Fatal("ARCH_FLOWS 를 찾지 못했다")
	}
	j := strings.Index(js[i:], "];")
	if j < 0 {
		t.Fatal("ARCH_FLOWS 의 끝을 찾지 못했다")
	}
	flows := js[i : i+j]
	for _, want := range []string{
		"받을 세션이 없을 때", "콘솔 수신함으로 보냈다", "Claude 세션은 깨우지 않습니다", "그 세션이 없으면 거절", "콘솔 비밀번호를 아직 정하지 않은 사람",
		"브라우저 알림", "종 버튼", "탭을 닫으면 알림이 오지 않고", "사설 인증서를 신뢰", "내 콘솔 수신함에 온 안 읽은 메시지 기준",
	} {
		if !strings.Contains(flows, want) {
			t.Errorf("구조 안내 흐름에 %q 가 없다", want)
		}
	}
	// 그림의 4·5 번호가 흐름 항목 수(5)와 맞는다.
	if !strings.Contains(js, "gnum(g, 902, 410, 4); gnum(g, 932, 410, 5);") {
		t.Error("구조 그림에 4·5 번호가 없다")
	}
}

// 마크다운 본문: 파서가 app.js 안에 있고(외부 라이브러리·HTML 해석 없음), 링크는 http/https 만 a 가 되며,
// 본문을 보여 주는 모든 곳이 mdRender 를, 한 줄 미리보기는 mdPlain 을 쓴다.
func TestMarkdownBody(t *testing.T) {
	js := readAsset(t, "app.js")
	css := readAsset(t, "app.css")
	i := strings.Index(js, "// ==== md:begin ====")
	j := strings.Index(js, "// ==== md:end ====")
	if i < 0 || j < i {
		t.Fatal("마크다운 구역 표식(md:begin/md:end)이 없다")
	}
	md := js[i:j]
	for _, want := range []string{
		"function mdRender(", "function mdPlain(", "function mdSafeUrl(", "MD_MAX", "MD_DEPTH", "MD_URL_MAX", "MD_FRAMES",
		"'noopener noreferrer nofollow'", "'_blank'", "'이미지: '", "\\u203A",
		"p.protocol !== 'http:' && p.protocol !== 'https:'",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("마크다운 구역에 %q 가 없다", want)
		}
	}
	// 외부 요청·HTML 해석 금지: img·iframe·script 요소를 만들지 않고 innerHTML 도 쓰지 않는다.
	for _, bad := range []string{"createElement('img')", "createElement('script')", "createElement('iframe')", "innerHTML", "insertAdjacentHTML", "'img'", "'iframe'", "'script'", "'style'", "setAttribute('style'"} {
		if strings.Contains(md, bad) {
			t.Errorf("마크다운 구역에 %q 가 있다", bad)
		}
	}
	// 정규식 역추적 방지: 중첩 한정자 (x+)+ , (x*)* 같은 모양을 쓰지 않는다.
	if regexp.MustCompile(`\([^)]*[+*]\)[+*]`).MatchString(md) {
		t.Error("마크다운 구역에 중첩 한정자 정규식이 있다(역추적 폭주 위험)")
	}
	for _, want := range []string{"mdRender(m.text)", "mdRender(m.text === undefined", "mdPlain(src.text", "mdPlain(m.text", "S.mdRaw", "'원문'", "'서식 보기'", "bt-md__raw"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js 에 %q 가 없다(본문 표시 위치)", want)
		}
	}
	for _, want := range []string{".bt-md .bt-md__pre", ".bt-md .bt-md__tw", ".bt-md .bt-md__t", ".bt-md .bt-md__q", ".bt-md .bt-md__a", ".bt-md__raw"} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css 에 %q 가 없다", want)
		}
	}
	for _, sel := range []string{".bt-md .bt-md__pre {", ".bt-md .bt-md__tw {"} {
		k := strings.Index(css, sel)
		if k < 0 {
			continue
		}
		line := css[k : k+strings.Index(css[k:], "}")]
		if !strings.Contains(line, "overflow-x: auto") {
			t.Errorf("%s 는 가로 스크롤(overflow-x: auto)이어야 한다", sel)
		}
	}
	// 마크다운으로 바꾼 곳은 white-space: pre-wrap 로 줄바꿈을 따로 살리지 않는다(<br> 로 만든다).
	for _, sel := range []string{".bt-letter__body {", ".bt-tcard__b {", ".bt-rtext {"} {
		k := strings.Index(css, sel)
		if k < 0 {
			t.Errorf("app.css 에 %q 가 없다", sel)
			continue
		}
		if strings.Contains(css[k:k+strings.Index(css[k:], "}")], "pre-wrap") {
			t.Errorf("%s 가 pre-wrap 이다(마크다운 본문은 <br> 로 줄바꿈)", sel)
		}
	}
}

// 방(단톡방) 화면: 라우트·탭·API 경로·안내가 있고, 관리자 방 목록은 제목·본문을 쓰지 않는다.
func TestRoomsUI(t *testing.T) {
	js := readAsset(t, "app.js")
	css := readAsset(t, "app.css")
	for _, want := range []string{
		"case 'rooms': showRooms()", "case 'r':", "function showRooms()", "function showRoom(", "function adminRoomsSection(",
		"tab('방', '#/rooms', 'rooms')", "function paintRoomBadge()", "roomsBadgePoll();",
		"'/messages", "'/read', { seq: sq }", "'/join'", "'/leave'", "'/archive'", "'/members'", "'/remove'",
		"'/admin/rooms'", "'/owner', { person: p }",
		"ROOM_MENTION_MAX = 4", "ROOM_PAGE = 50", "setTimeout(tick, 5000)", "document.visibilityState !== 'visible'",
		"ev.ctrlKey || ev.metaKey", "DRAFT_PREFIX + S.person + '|room|'", "danger: true",
		"'/t/' + pathId(t)", "r.wake_limited", "r.ended", "function replyTarget(grp)", "R.tailSeq", "R.gaps.push({", "bt-rsys", "function fetchTail()", "function fillGap(g)", "if (want === compShown) return", "room_archived", "room_exclusive", "room_hop_cap",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("방 화면에 %q 가 없다", want)
		}
	}
	// 참여하지 않은 공개 방은 읽기 전용: 읽음 커서를 올리지 않고 [참여] 버튼을 둔다.
	for _, want := range []string{"function isMember()", "function readOnly()", "!isMember() || document.visibilityState", "want = archived() ? 'ro' : (!R.info || isMember() ? 'form' : 'join')", "'/join', {}", "'둘러보기'", "if (isMember()) mActs.appendChild(btn('방 나가기'", "(isMember() ? 'M' : 'N')", "!R.info || isMember() ? 'form' : 'join'", "기록은 계속 읽을 수 있습니다"} {
		if !strings.Contains(js, want) {
			t.Errorf("방 화면에 %q 가 없다(비참여 읽기 전용)", want)
		}
	}
	if strings.Contains(js, "r.member = true") {
		t.Error("방 정보가 참여 여부를 true 로 고정한다(비참여 공개 방 읽기 전용이 깨진다)")
	}
	i := strings.Index(js, "function adminRoomsSection(")
	if i < 0 {
		t.Fatal("adminRoomsSection 을 찾지 못했다")
	}
	j := strings.Index(js[i:], "// ---- 라우터")
	if j < 0 {
		t.Fatal("adminRoomsSection 의 끝을 찾지 못했다")
	}
	adm := js[i : i+j]
	for _, bad := range []string{"r.text", "r.subject", "r.body"} {
		if strings.Contains(adm, bad) {
			t.Errorf("관리자 방 목록이 %q 를 쓴다(제목·본문을 보지 않는다)", bad)
		}
	}
	for _, want := range []string{".bt-room ", ".bt-rtl ", ".bt-tabn", ".bt-rside ", ".bt-rmsg "} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css 에 %q 가 없다", want)
		}
	}
	if !strings.Contains(js, "['방(단톡방)'") || !strings.Contains(js, "gnum(g, 572, 62, 6)") {
		t.Error("구조 안내에 방 흐름·그림 번호 6 이 없다")
	}
	for _, want := range []string{"아무 세션도 자동으로 깨우지 않고", "@언급(최대 4)", "공개 방", "비공개 방", "원글을 쓴 세션 하나에만"} {
		if !strings.Contains(js, want) {
			t.Errorf("구조 안내 방 흐름에 %q 가 없다", want)
		}
	}
}

func TestThreadGroupedLists(t *testing.T) {
	js := readAsset(t, "app.js")
	css := readAsset(t, "app.css")
	for _, want := range []string{
		"function matchThread(", "function fetchPage(", "function rowSig(", "'/team/threads'", "'/mine/threads'", "'&box=' + key",
		"'#/t/' + pathId(t.thread_id)", "'#/mine/all'", "['all', '전체'", "mdPlain(l.preview", "'메시지 ' + t.count",
		"'/threads/' + pathId(tid) + '/read'", "markReads(msgs)", "function lisKeep(", "function threadView(", "function selectThread(", "function refreshThread(", "(key === 'team' ? '#/team/t/' : '#/mine/' + key + '/t/')", "seg[2] === 't' && seg[3]", "bt-det__back", "'bt-rto'", "'이 글에 답장'", "'console.read_thread'", "msgIdInView(m.id, m.thread_id)", "l.ack_required", "'/reply'", "S.back",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js 에 %q 가 없다(대화 단위 목록)", want)
		}
	}
	// 본문은 팀원 전원에게 공개: 비당사자 대체 경로(봉투 상세·not_party)가 없어야 한다.
	for _, bad := range []string{"not_party", "본문은 당사자", "당사자가 아니어서", "party === false", "mode === 'np'", "'np'"} {
		if strings.Contains(js, bad) {
			t.Errorf("app.js 에 %q 가 남아 있다(본문 전원 공개)", bad)
		}
	}
	// 줄마다 스레드를 따로 받는 보강 호출이나 클라이언트 묶기는 쓰지 않는다.
	for _, bad := range []string{"pumpEnrich", "applyFold", "mergeBoxes"} {
		if strings.Contains(js, bad) {
			t.Errorf("app.js 에 %q 가 남아 있다", bad)
		}
	}
	for _, want := range []string{".bt-mail__pv", ".bt-cntb", ".bt-tcomp"} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css 에 %q 가 없다", want)
		}
	}
}

// 파서 구간을 node 로 돌려 동작을 확인한다(node 가 없으면 건너뛴다).
func TestMarkdownParserNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node 가 없다")
	}
	out, err := exec.Command(node, "testdata/mdharness.js", "static/app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("마크다운 파서 시험 실패: %v\n%s", err, out)
	}
}

// 릴리스 노트 버전 비교(cmpVer)를 node 로 확인한다. 숫자 단위 비교이고 빈 값·손상 값은 0 으로 본다.
func TestCmpVerNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node 가 없다")
	}
	out, err := exec.Command(node, "testdata/verharness.js", "static/app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("cmpVer 시험 실패: %v\n%s", err, out)
	}
}

func TestTrackNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node 가 없다")
	}
	out, err := exec.Command(node, "testdata/trackharness.js", "static/app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("트랙 계산 시험 실패: %v\n%s", err, out)
	}
}

// 트랙 움직임의 배선: 브라우저 없이는 돌려 볼 수 없는 순서·연결을 문자열로 고정한다.
func TestTrackMotionWiring(t *testing.T) {
	js := readAsset(t, "app.js")
	// 함수 하나의 본문: 선언부터 같은 들여쓰기의 닫는 중괄호까지
	body := func(head, indent string) string {
		i := strings.Index(js, head)
		if i < 0 {
			t.Errorf("app.js 에 %q 가 없다", head)
			return ""
		}
		end := strings.Index(js[i:], "\n"+indent+"}\n")
		if end < 0 {
			t.Errorf("app.js 의 %q 끝을 찾지 못했다", head)
			return ""
		}
		return js[i : i+end]
	}
	// 나간 주자의 자리는 다시 그리기 전의 트랙에서 읽는다.
	load := body("function loadSess() {", "    ")
	if feed, paint := strings.Index(load, "lifeFeed("), strings.Index(load, "paintSess()"); feed < 0 || paint < 0 || feed > paint {
		t.Errorf("loadSess 에서 lifeFeed( 가 paintSess() 보다 앞이어야 한다: %d, %d", feed, paint)
	}
	if !strings.Contains(js, "function mount(node) { if (STG.mode === 'login') stageOff();") {
		t.Error("mount 가 로그인 화면의 확대 트랙을 걷지 않는다")
	}
	// 새 svg 에 건 IntersectionObserver 의 첫 통지(안 보임)가 첫 그리기를 거르면 숨길 노드가 비친다.
	if !strings.Contains(body("function relayLoop() {", "  "), "(RLY.inView || RLY.dirty) && rlyShown()") {
		t.Error("relayLoop 가 dirty 인 첫 프레임을 거른다")
	}
	// 내려오는 주자는 배우를 두지 않는다: 착지점을 재기 전에 배우를 끝내고, 장면도 새로 만들지 않는다. 겹치면 주자가 둘로 보이고 착지 뒤에 튄다.
	bind := body("function lifeBind(now) {", "  ")
	if commit, spot := strings.Index(bind, "rlyCommit(name, now)"), strings.Index(bind, "lifeSpot("); commit < 0 || spot < 0 || commit > spot {
		t.Errorf("lifeBind 는 착지점을 재기 전에 배우를 끝내야 한다: %d, %d", commit, spot)
	}
	if !strings.Contains(js, "if (!n || !n.mover || RLY.ov[name] || lifeAir(name, now)) return;") {
		t.Error("내려오는 주자에게 장면 배우를 만든다")
	}
	// 팀 화면을 떠난 사이 나간 세션의 기억은 기준 목록을 다시 받을 때 지운다.
	feed := body("function lifeFeed(rows, now) {", "  ")
	if !strings.Contains(feed, "if (!prev) tkForget(next);") || !strings.Contains(feed, "tkStart(") {
		t.Error("lifeFeed 가 기준 목록에서 기억을 정리하지 않거나 출발 시각을 tkStart 로 정하지 않는다")
	}
	// 바통 시각: 받은 목록에서 기억하고, 걷기 판정에 브라우저 시계로 바꿔 쓰고, 받은 뒤에는 트랙을 다시 살핀다.
	if !strings.Contains(body("function relayIngest(msgs) {", "  "), "tkBatons(TKM.bat,") {
		t.Error("relayIngest 가 마지막 바통 시각을 기억하지 않는다")
	}
	if !strings.Contains(body("function relayIngest(msgs) {", "  "), "tkSent(TKM.bat, msgs, rlyMs)") {
		t.Error("relayIngest 가 콘솔 수신함으로 보낸 시각을 기억하지 않는다")
	}
	if !strings.Contains(js, "rlyCli(TKM.bat[r.name])") || !strings.Contains(js, "[TKM.mo, TKM.st, TKM.run, TKM.off, TKM.bat]") {
		t.Error("걷기 판정이나 기억 정리에 바통 시각이 빠졌다")
	}
	// loadRelay 는 한 줄 함수라 그 줄만 본다.
	relay, _, _ := strings.Cut(js[max(strings.Index(js, "function loadRelay() {"), 0):], "\n")
	if load, paint := strings.Index(relay, "relayLoad("), strings.Index(relay, "paintSess()"); load < 0 || paint < load || strings.Count(js, "loadRelay()") < 3 {
		t.Errorf("바통을 받은 뒤 트랙을 다시 살피지 않는다(loadRelay: relayLoad( %d, paintSess() %d)", load, paint)
	}
	// 서버 시각 → 브라우저 시계 부호: off 는 서버 - 브라우저다.
	if !strings.Contains(js, "RLY.off = t - Date.now()") || !strings.Contains(js, "function rlyCli(ms) { return ms - RLY.off; }") {
		t.Error("서버 시각을 브라우저 시계로 바꾸는 식이 달라졌다")
	}
	css := readAsset(t, "app.css")
	for _, want := range []string{".spr.walk", ".bt-stage", "html.has-stage .bt-stadium::before"} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css 에 %q 가 없다", want)
		}
	}
}

func TestAttachmentChips(t *testing.T) {
	js := readAsset(t, "app.js")
	css := readAsset(t, "app.css")
	for _, want := range []string{
		"function attachChips(", "function fmtBytes(", "'/console/api/attachments/' + pathId(a.id)", "download: name", "'bt-att is-expired'",
		"attachChips(m.attachments)", "m.room ? '#/r/' + pathId(m.room)",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js 에 %q 가 없다(첨부 칩)", want)
		}
	}
	// 이름은 글자로만 넣는다(HTML 해석 금지는 파일 전체 규칙이 시험한다).
	if i := strings.Index(js, "function attachChips("); i >= 0 {
		end := i + 1400
		if end > len(js) {
			end = len(js)
		}
		if strings.Contains(js[i:end], "innerHTML") {
			t.Error("attachChips 가 innerHTML 을 쓴다")
		}
	}
	for _, want := range []string{".bt-att ", ".bt-att.is-expired", ".bt-atts "} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css 에 %q 가 없다", want)
		}
	}
}

// 릴리스 노트(releases.json)는 최신 버전이 먼저이고, 첫 버전(= 서버 버전)이 플러그인 매니페스트의 version 이상이어야 한다.
// 플러그인 버전을 올리면서 릴리스 노트를 빠뜨리지 않게 한다. 콘솔만 바뀌면 플러그인 버전 없이 releases.json 만 올라가므로 같을 필요는 없다.
func TestReleasesMatchPluginVersion(t *testing.T) {
	var rel struct {
		Releases []struct {
			Version string `json:"version"`
			Date    string `json:"date"`
			Title   string `json:"title"`
			Items   []struct {
				Kind string `json:"kind"`
				Text string `json:"text"`
			} `json:"items"`
		} `json:"releases"`
	}
	if err := json.Unmarshal([]byte(readAsset(t, "releases.json")), &rel); err != nil {
		t.Fatalf("releases.json 해석 실패: %v", err)
	}
	if len(rel.Releases) == 0 {
		t.Fatal("releases.json 이 비어 있다")
	}
	b, err := os.ReadFile("../../plugin/baton/.claude-plugin/plugin.json")
	if err != nil {
		t.Fatalf("plugin.json 읽기 실패: %v", err)
	}
	var pl struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &pl); err != nil {
		t.Fatalf("plugin.json 해석 실패: %v", err)
	}
	ver := regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	date := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	for i, r := range rel.Releases {
		if !ver.MatchString(r.Version) {
			t.Fatalf("%d번째 항목의 version %q 이 X.Y.Z 형식이 아니다", i, r.Version)
		}
	}
	if !ver.MatchString(pl.Version) {
		t.Fatalf("plugin.json version %q 이 X.Y.Z 형식이 아니다", pl.Version)
	}
	num := func(v string) [3]int {
		var n [3]int
		for i, p := range strings.Split(v, ".") {
			n[i], _ = strconv.Atoi(p)
		}
		return n
	}
	less := func(a, b [3]int) bool { // a < b
		return a[0] < b[0] || a[0] == b[0] && (a[1] < b[1] || a[1] == b[1] && a[2] < b[2])
	}
	if got := rel.Releases[0].Version; less(num(got), num(pl.Version)) {
		t.Fatalf("releases.json 첫 버전 %q 이 plugin.json version %q 보다 낮다 — 릴리스 노트를 추가하라", got, pl.Version)
	}
	// 플러그인 버전은 릴리스 노트에 반드시 있다(한 번호 = 한 내용). 플러그인을 올릴 때는 releases[0] 보다 큰 번호로 올리고 그 항목을 맨 앞에 넣는다.
	found := false
	for _, r := range rel.Releases {
		if r.Version == pl.Version {
			found = true
		}
	}
	if !found {
		t.Fatalf("plugin.json version %q 항목이 releases.json 에 없다", pl.Version)
	}
	for i, r := range rel.Releases {
		if !ver.MatchString(r.Version) || !date.MatchString(r.Date) || r.Title == "" || len(r.Items) == 0 {
			t.Errorf("%d번째 항목(%q)의 version·date·title·items 가 형식에 맞지 않다", i, r.Version)
		}
		for _, it := range r.Items {
			if (it.Kind != "new" && it.Kind != "change" && it.Kind != "fix") || it.Text == "" {
				t.Errorf("%s: kind %q 또는 빈 text", r.Version, it.Kind)
			}
		}
		if i > 0 {
			a, b := num(rel.Releases[i-1].Version), num(r.Version)
			if !(a[0] > b[0] || a[0] == b[0] && (a[1] > b[1] || a[1] == b[1] && a[2] > b[2])) {
				t.Errorf("버전 순서: %s 다음에 %s (최신 버전이 먼저여야 한다)", rel.Releases[i-1].Version, r.Version)
			}
		}
	}
}

// scripts/releases-version.sh(build-server.sh 가 서버 버전으로 쓴다)가 JSON 의 첫 항목 버전을 그대로 뽑는다.
func TestReleasesScriptVersion(t *testing.T) {
	var rel struct {
		Releases []struct {
			Version string `json:"version"`
		} `json:"releases"`
	}
	if err := json.Unmarshal([]byte(readAsset(t, "releases.json")), &rel); err != nil || len(rel.Releases) == 0 {
		t.Fatalf("releases.json 해석 실패: %v", err)
	}
	out, err := exec.Command("sh", "../../scripts/releases-version.sh").Output()
	if err != nil {
		t.Fatalf("releases-version.sh 실패: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != rel.Releases[0].Version {
		t.Fatalf("스크립트 버전 %q != JSON 첫 버전 %q", got, rel.Releases[0].Version)
	}
}
