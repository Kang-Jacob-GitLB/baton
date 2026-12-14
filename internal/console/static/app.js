(function () {
  'use strict';

  // ---- 상태 -------------------------------------------------------------
  // 토큰·코드·초대 링크는 클로저 변수와 DOM 에만 둔다. 어떤 저장소에도 쓰지 않는다.
  var S = { person: null, adm: null, csrf: null, expires: null, seq: 0, cleanup: null,
    split: null, people: null, f: { group: '', state: '', q: '', person: '' } };
  var APP = document.getElementById('app');
  var TOP = document.getElementById('top');
  var IS_INVITE = /\/invite\/?$/.test(location.pathname);
  var IS_RESET = /\/reset\/?$/.test(location.pathname);
  var IS_GUIDE = /\/guide\/?$/.test(location.pathname);
  var IS_RELEASES = /\/releases\/?$/.test(location.pathname);
  var REPO_URL = 'https://github.com/Kang-Jacob-GitLB/baton'; // 공개 소스 저장소. 외부 링크 href 는 이 상수만 쓴다
  var GUIDE_URL = '/console/guide'; // 사용 안내(로그인 없이 열린다). 링크 href 는 이 상수만 쓴다
  var RELEASES_URL = '/console/releases'; // 릴리스 노트(로그인 없이 열린다)
  var RELEASES_JSON = '/console/static/releases.json';
  var SEEN_KEY = 'baton.releases.seen'; // 마지막으로 본 릴리스 노트의 최신 버전(브라우저 저장소)
  // 지금 그려진 화면 종류: 'console' | 'guide' | 'releases' | 'invite' | 'reset'. 구조 안내·릴리스 노트·초대·재설정은 로그인 없이 도는 단독 화면이다.
  // 화면 이동은 history.pushState/popstate 로 같은 페이지 안에서 한다(새 탭을 열지 않는다).
  var CUR = IS_GUIDE ? 'guide' : IS_RELEASES ? 'releases' : IS_INVITE ? 'invite' : IS_RESET ? 'reset' : 'console';
  // 초대·재설정 링크의 코드는 주소에서 지우므로, 구조 안내를 다녀와도 같은 링크를 쓸 수 있게 이 변수(메모리)에만 들고 있는다.
  var LINK = { kind: '', code: '' };
  var CONSOLE_ROOT = '/console/';
  var MAX_REPLY_BYTES = 32768;
  // 답장 한도는 서버가 UTF-8 바이트로 재지만, 사람에게는 글자 수로 보여 준다.
  // 남은 글자는 한글(3바이트) 기준 어림이다(이모지 같은 4바이트 문자는 이보다 적게 들어간다).
  function replyLeft(el, text, enc) {
    var n = MAX_REPLY_BYTES - enc.encode(text).length;
    el.textContent = n >= 0 ? ('남은 글자 약 ' + Math.floor(n / 3).toLocaleString('ko-KR') + '자') : '너무 깁니다 — 줄여야 보낼 수 있습니다.';
    el.className = n >= 0 ? 'bt-count' : 'bt-count is-over';
    return n;
  }
  // 초대 안내문(DM)에 들어가는 설치 정보. 저장소: .claude-plugin/marketplace.json 의 name=baton, plugin=baton.
  var MARKET_REPO = 'Kang-Jacob-GitLB/baton';
  var PLUGIN_REF = 'baton@baton';

  // 상태 말: [화면 문구, 배지 클래스, 원래 말(title), 글리프]. 계주 말은 대기→출발 대기, 만료→시간 초과, 거부→실격만 바뀐다.
  var STATE = {
    pending:   ['출발 대기', 'is-pending', '대기', 'blocks'],
    delivered: ['전달됨', 'is-delivered', '', 'runner'],
    read:      ['읽음', 'is-read', '', 'baton'],
    acked:     ['확인', 'is-acked', '', 'tapecut'],
    expired:   ['시간 초과', 'is-expired', '만료', 'watch'],
    rejected:  ['실격', 'is-rejected', '거부', 'flag']
  };
  var STATE_KO = { '대기': 'pending', '출발 대기': 'pending', '전달됨': 'delivered', '읽음': 'read', '확인': 'acked', '만료': 'expired', '시간 초과': 'expired', '거부': 'rejected', '실격': 'rejected' };
  var CHIPS = [['', '전체'], ['pending', '출발 대기', '대기'], ['delivered', '전달됨'], ['read', '읽음'], ['acked', '확인'], ['expired', '시간 초과', '만료'], ['rejected', '실격', '거부']];
  var INVITE_KO = { pending: '대기 중', used: '사용됨', revoked: '폐기됨', expired: '만료됨', none: '-', '': '-' };

  var ERR_KO = {
    console_session_invalid: '세션이 만료되었거나 무효입니다. 다시 로그인하세요.',
    invite_invalid: '초대 코드가 유효하지 않습니다(만료·사용됨·폐기). 관리자에게 재발급을 요청하세요.',
    confirm_mismatch: '입력한 id 가 대상 id 와 다릅니다.',
    cross_origin: '출처 검사에 실패했습니다.',
    not_admin: '관리자만 할 수 있습니다.',
    person_exists: '이미 있는 팀원 id 입니다.',
    cannot_target_self: '본인에게는 할 수 없습니다. 계정 화면의 토큰 재발급을 쓰세요.',
    target_admin: '관리자 계정에는 콘솔에서 할 수 없습니다. 서버 CLI 로 하세요.',
    rate_limited: '조회가 진행 중입니다. 잠시 후 다시 시도하세요.',
    invalid_credentials: '아이디 또는 비밀번호(토큰)가 맞지 않습니다.',
    password_exists: '이미 비밀번호가 있습니다. 비밀번호로 로그인하세요. 잊었으면 관리자에게 재설정 링크를 요청하세요.',
    weak_password: '비밀번호는 10자 이상, 아이디를 포함하지 않게 정하세요.',
    wrong_id: '초대받은 아이디와 다릅니다. 아이디를 확인해 다시 입력하세요.',
    reissue_cooldown: '비밀번호를 처음 정한 뒤 24시간 동안은 토큰을 발급할 수 없습니다.',
    too_many_tokens: '활성 토큰이 가득 찼습니다. 쓰지 않는 PC 의 토큰을 먼저 회수하세요.',
    invalid_label: '라벨은 40자 이하로 쓰세요.',
    token_not_found: '이미 회수되었거나 없는 토큰입니다.',
    person_disabled: '퇴사·비활성 처리된 사람이라 보낼 수 없습니다.'
  };

  // ---- DOM 도우미 (createElement + textContent 만 사용) -------------------
  function h(tag, attrs, kids) {
    var e = document.createElement(tag);
    if (attrs) {
      Object.keys(attrs).forEach(function (k) {
        var v = attrs[k];
        if (v === null || v === undefined || v === false) return;
        if (k === 'class') e.className = v;
        else if (k === 'text') e.textContent = v;
        else if (k === 'on') Object.keys(v).forEach(function (ev) { e.addEventListener(ev, v[ev]); });
        else if (v === true) e.setAttribute(k, '');
        else e.setAttribute(k, String(v));
      });
    }
    add(e, kids);
    return e;
  }
  function add(e, kids) {
    if (kids === null || kids === undefined) return;
    if (!Array.isArray(kids)) kids = [kids];
    kids.forEach(function (k) {
      if (k === null || k === undefined || k === false) return;
      if (Array.isArray(k)) { add(e, k); return; }
      e.appendChild(typeof k === 'object' ? k : document.createTextNode(String(k)));
    });
  }
  function clear(e) { while (e.firstChild) e.removeChild(e.firstChild); }
  function mount(node) { runCleanup(); S.split = null; clear(APP); add(APP, node); }
  // 결과 패널만 치운다(열려 있는 확인창은 그대로). 화면을 떠날 때는 runCleanup 이 확인창까지 닫는다.
  function runResultCleanup() { var f = S.cleanup; S.cleanup = null; if (f) f(); }
  function runCleanup() { closeDialog(); var f = S.cleanup; S.cleanup = null; if (f) f(); }
  // 버튼 클래스: 호출부의 옛 이름(go·ghost·danger·sm·lg·block·wide·link·more·back)을 디자인 시스템 클래스로 옮긴다.
  var BCLS = { go: 'is-go', danger: 'is-danger', sm: 'is-sm', lg: 'is-lg', block: 'is-block', wide: 'is-wide' };
  function bcls(c) {
    var p = c ? c.split(' ') : [];
    if (p.indexOf('link') >= 0) return 'bt-link';
    if (p.indexOf('more') >= 0) return 'bt-more';
    var o = ['bt-btn'];
    p.forEach(function (t) { if (BCLS[t]) o.push(BCLS[t]); else if (t === 'back') o.push('bt-back'); });
    return o.join(' ');
  }
  function btn(label, cls, fn, extra) {
    var o = { type: 'button', class: bcls(cls), text: label, on: { click: fn } };
    if (extra) Object.keys(extra).forEach(function (k) { o[k] = extra[k]; });
    return h('button', o);
  }
  // 출발 총: 무언가를 출발시키는 주 동작(보내기·출발·출전 등록·초대 만들기)의 버튼 앞에 단다.
  function gunBtn(label, cls, fn, extra) {
    var b = btn(label, cls, fn, extra);
    b.textContent = '';
    add(b, [gunSvg(), label]);
    return b;
  }
  function iconBtn(name, label, fn) {
    return h('button', { type: 'button', class: 'bt-btn is-icon', 'aria-label': label, title: label, on: { click: fn } }, svg(name));
  }
  function go(hash) { if (location.hash === hash) route(); else location.hash = hash; }
  function linkBtn(label, hash) { return btn(label, 'link', function () { go(hash); }); }
  function notice(msg, cls) {
    return h('div', { class: 'bt-notice' + (cls ? ' is-' + cls : ''), role: cls === 'err' ? 'alert' : null }, [svg(cls ? 'alert' : 'check'), h('span', { text: msg })]);
  }

  // ==== md:begin ====
  // ---- 마크다운 표시 ------------------------------------------------------
  // 외부 라이브러리 없이 작은 파서로 메시지 본문을 DOM 으로 만든다. createElement·textContent 만 쓰고 HTML 은 해석하지 않는다(글자로 보인다).
  // 선형 시간: 블록은 줄마다 한 번, 인라인은 문단마다 한 번 훑는다. 역추적하는 정규식은 쓰지 않고, 탐색 길이(링크 주소·강조 중첩·인용 깊이)에 상한을 둔다.
  var MD_MAX = 120000, MD_DEPTH = 3, MD_URL_MAX = 2048, MD_FRAMES = 32, MD_INLINE_DEPTH = 3, MD_COLS = 64, MD_CELLS = 4000;
  function mdEl(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text !== undefined) e.textContent = text;
    return e;
  }
  function mdTx(t) { return document.createTextNode(t); }
  function mdWs(ch) { var c = ch.charCodeAt(0); return c <= 32 || c === 160 || c === 0x3000; }
  function mdPunct(c) { return (c >= 33 && c <= 47) || (c >= 58 && c <= 64) || (c >= 91 && c <= 96) || (c >= 123 && c <= 126); }
  function mdAlnum(ch) { var c = ch.charCodeAt(0); return (c >= 48 && c <= 57) || (c >= 65 && c <= 90) || (c >= 97 && c <= 122) || c > 127; }
  function mdBlank(ln) { for (var i = 0; i < ln.length; i++) if (!mdWs(ln.charAt(i))) return false; return true; }
  // http/https 주소만 링크가 된다. 그 밖의 스킴(javascript: 등)은 빈 문자열이라 글자로 남는다.
  function mdSafeUrl(u) {
    if (!u || u.length > MD_URL_MAX || !/^https?:\/\/[^\s<>"\u2039\u203A]+$/i.test(u)) return '';
    try {
      var p = new URL(u);
      if ((p.protocol !== 'http:' && p.protocol !== 'https:') || !p.hostname) return '';
    } catch (x) { return ''; }
    return u;
  }
  function mdLink(href) {
    var a = mdEl('a', 'bt-md__a');
    a.setAttribute('href', href);
    a.setAttribute('target', '_blank');
    a.setAttribute('rel', 'noopener noreferrer nofollow');
    return a;
  }
  // 인라인: 강조는 프레임 스택(최대 MD_FRAMES), 코드·괄호 짝은 문단당 한 번 만든 표로 찾는다.
  function mdInline(src, parent, noLink, depth) {
    var n = src.length, i = 0, buf = '';
    var stack = [{ type: '', el: parent, lit: '' }];
    var runs = null, runPtr = null, br = null;
    function top() { return stack[stack.length - 1]; }
    function flush() { if (buf) { top().el.appendChild(mdTx(buf)); buf = ''; } }
    function flatten() { // 닫히지 않은 맨 위 프레임을 풀어 여는 기호를 글자로 되돌린다
      var f = stack.pop(), p = top().el;
      p.insertBefore(mdTx(f.lit), f.el);
      while (f.el.firstChild) p.insertBefore(f.el.firstChild, f.el);
      p.removeChild(f.el);
    }
    function hasFrame(type) { for (var k = stack.length - 1; k > 0; k--) if (stack[k].type === type) return true; return false; }
    function openFrame(type) {
      if (stack.length > MD_FRAMES) { buf += type; return; }
      flush();
      var el = mdEl(type === '**' ? 'strong' : type === '*' ? 'em' : 'del');
      top().el.appendChild(el);
      stack.push({ type: type, el: el, lit: type });
    }
    function closeFrame(type) {
      var k = stack.length - 1;
      while (k > 0 && stack[k].type !== type) k--;
      if (k <= 0) { buf += type; return; }
      flush();
      while (stack.length - 1 > k) flatten();
      stack.pop();
    }
    function buildRuns() { // 백틱 연속(run)을 길이별 위치 목록으로
      runs = {}; runPtr = {};
      var k = 0;
      while (k < n) {
        if (src.charAt(k) === '`') {
          var e = k;
          while (e < n && src.charAt(e) === '`') e++;
          var L = e - k;
          (runs[L] = runs[L] || []).push(k);
          runPtr[L] = 0;
          k = e;
        } else k++;
      }
    }
    function buildBrackets() { // [ 의 짝 ] 위치
      br = new Array(n);
      var st = [];
      for (var k = 0; k < n; k++) {
        var c = src.charAt(k);
        if (c === '\\') { k++; continue; }
        if (c === '[') { if (st.length < 256) st.push(k); } else if (c === ']' && st.length) br[st.pop()] = k;
      }
    }
    // [..](url) 시도. 성공하면 다음 위치, 아니면 -1. 링크로 못 만드는 주소(javascript: 등)는 원문 그대로 글자로 둔다.
    function tryLink(at, image) {
      if (!br) buildBrackets();
      var lb = image ? at + 1 : at;
      var j = br[lb];
      if (!j || src.charAt(j + 1) !== '(') return -1;
      var p = j + 2, k = p, depthP = 0, lim = Math.min(n, p + MD_URL_MAX + 1);
      while (k < lim) {
        var c = src.charAt(k);
        if (mdWs(c)) break;
        if (c === '(') depthP++;
        else if (c === ')') { if (depthP === 0) break; depthP--; }
        k++;
      }
      if (k >= lim) return -1;
      var url = src.slice(p, k);
      var end = k;
      if (src.charAt(k) !== ')') { // 선택적 "제목": 공백 뒤 "…" 와 )
        var q = k;
        while (q < n && q - k < 8 && mdWs(src.charAt(q))) q++;
        if (src.charAt(q) !== '"') return -1;
        var e2 = q + 1, lim2 = Math.min(n, q + 202);
        while (e2 < lim2 && src.charAt(e2) !== '"') e2++;
        if (e2 >= lim2 || src.charAt(e2 + 1) !== ')') return -1;
        end = e2 + 1;
      }
      var inner = src.slice(lb + 1, j);
      var href = mdSafeUrl(url);
      if (!href) { buf += src.slice(at, end + 1); return end + 1; }
      flush();
      var a = mdLink(href);
      if (image) {
        // 이미지는 띄우지 않고(외부 요청 금지) 링크로만 보인다.
        a.appendChild(mdTx('이미지: ' + (inner || url)));
      } else if (depth < MD_INLINE_DEPTH) mdInline(inner, a, true, depth + 1);
      else a.appendChild(mdTx(inner));
      top().el.appendChild(a);
      return end + 1;
    }
    while (i < n) {
      var c = src.charAt(i);
      if (c === '\\' && i + 1 < n && mdPunct(src.charCodeAt(i + 1))) { buf += src.charAt(i + 1); i += 2; continue; }
      if (c === '\n') { flush(); top().el.appendChild(mdEl('br')); i++; continue; }
      if (c === '`') {
        var e = i;
        while (e < n && src.charAt(e) === '`') e++;
        var L = e - i;
        if (!runs) buildRuns();
        var arr = runs[L], pp = runPtr[L] || 0;
        while (arr && pp < arr.length && arr[pp] <= i) pp++;
        runPtr[L] = pp;
        if (arr && pp < arr.length) {
          var cj = arr[pp];
          var code = src.slice(e, cj).split('\n').join(' ');
          if (code.length > 2 && code.charAt(0) === ' ' && code.charAt(code.length - 1) === ' ' && !mdBlank(code)) code = code.slice(1, -1);
          flush();
          top().el.appendChild(mdEl('code', 'bt-md__ic', code));
          runPtr[L] = pp + 1;
          i = cj + L;
        } else { buf += src.slice(i, e); i = e; }
        continue;
      }
      if (!noLink && c === '!' && src.charAt(i + 1) === '[') {
        var r1 = tryLink(i, true);
        if (r1 >= 0) { i = r1; continue; }
      }
      if (!noLink && c === '[') {
        var r2 = tryLink(i, false);
        if (r2 >= 0) { i = r2; continue; }
      }
      if (!noLink && c === 'h' && (i === 0 || !mdAlnum(src.charAt(i - 1)) || src.charAt(i - 1) === '\u2039') && (src.substr(i, 7) === 'http://' || src.substr(i, 8) === 'https://')) {
        var ue = i, ulim = Math.min(n, i + MD_URL_MAX + 1);
        while (ue < ulim) {
          var uc = src.charAt(ue);
          if (mdWs(uc) || uc === '<' || uc === '>' || uc === '"' || uc === '\u2039' || uc === '\u203A') break;
          ue++;
        }
        var opens = 0, closes = 0, sc;
        for (sc = i; sc < ue; sc++) { var cc = src.charAt(sc); if (cc === '(') opens++; else if (cc === ')') closes++; }
        while (ue > i) {
          var lc = src.charAt(ue - 1);
          if (lc === ')' && closes > opens) { closes--; ue--; continue; }
          if ('.,;:!?\'*~_]}'.indexOf(lc) >= 0) { ue--; continue; }
          break;
        }
        var uhref = mdSafeUrl(src.slice(i, ue));
        if (uhref) {
          flush();
          var ua = mdLink(uhref);
          ua.appendChild(mdTx(uhref));
          top().el.appendChild(ua);
          i = ue;
          continue;
        }
      }
      if (c === '*' || (c === '~' && src.charAt(i + 1) === '~')) {
        var de = i;
        while (de < n && src.charAt(de) === c) de++;
        var DL = de - i;
        var prev = i > 0 ? src.charAt(i - 1) : ' ', next = de < n ? src.charAt(de) : ' ';
        var parts;
        if (c === '~') parts = DL === 2 ? ['~~'] : [];
        else if (DL === 1) parts = ['*'];
        else if (DL === 2) parts = ['**'];
        else parts = null;
        if (parts === null) { buf += src.slice(i, i + DL - 3); parts = ['**', '*']; }
        if (!parts.length) { buf += src.slice(i, de); i = de; continue; }
        var canOpen = !mdWs(next), canClose = !mdWs(prev);
        var closer = canClose && (!canOpen || hasFrame(parts[parts.length - 1]));
        if (closer) {
          var cps = parts.slice().reverse();
          for (var pi = 0; pi < cps.length; pi++) closeFrame(cps[pi]);
        } else if (canOpen) {
          for (var oi = 0; oi < parts.length; oi++) openFrame(parts[oi]);
        } else buf += parts.join('');
        i = de;
        continue;
      }
      buf += c;
      i++;
    }
    flush();
    while (stack.length > 1) flatten();
  }
  // 줄 판별 도우미(모두 줄 길이에 비례)
  function mdIndent(ln) { var k = 0; while (k < ln.length && ln.charAt(k) === ' ') k++; return k; }
  function mdFenceOpen(ln) {
    var k = mdIndent(ln);
    if (k > 3) return null;
    var ch = ln.charAt(k);
    if (ch !== '`' && ch !== '~') return null;
    var e = k;
    while (e < ln.length && ln.charAt(e) === ch) e++;
    if (e - k < 3) return null;
    if (ch === '`' && ln.indexOf('`', e) >= 0) return null;
    return { ch: ch, len: e - k };
  }
  function mdFenceClose(ln, f) {
    var k = mdIndent(ln);
    if (k > 3) return false;
    var e = k;
    while (e < ln.length && ln.charAt(e) === f.ch) e++;
    return e - k >= f.len && mdBlank(ln.slice(e));
  }
  function mdHeading(ln) {
    var k = mdIndent(ln);
    if (k > 3 || ln.charAt(k) !== '#') return null;
    var e = k;
    while (e < ln.length && ln.charAt(e) === '#') e++;
    if (e - k > 6) return null;
    if (e < ln.length && ln.charAt(e) !== ' ' && ln.charAt(e) !== '\t') return null;
    var t = ln.slice(e).trim();
    var m = t.length;
    while (m > 0 && t.charAt(m - 1) === '#') m--;
    if (m < t.length && (m === 0 || t.charAt(m - 1) === ' ')) t = t.slice(0, m).trim();
    return { level: Math.min(3, e - k), text: t };
  }
  function mdHr(ln) {
    var k = mdIndent(ln);
    if (k > 3) return false;
    var ch = ln.charAt(k);
    if (ch !== '-' && ch !== '*' && ch !== '_') return false;
    var cnt = 0;
    for (var q = k; q < ln.length; q++) {
      var c = ln.charAt(q);
      if (c === ch) cnt++; else if (c !== ' ' && c !== '\t') return false;
    }
    return cnt >= 3;
  }
  // 서버는 본문의 > 를 › 로 바꿔 저장하므로(sanitize) 인용 기호는 둘 다 받는다.
  function mdQuote(ln) { var k = mdIndent(ln), c = ln.charAt(k); return k <= 3 && (c === '>' || c === '\u203A') ? ln.slice(k + 1 + (ln.charAt(k + 1) === ' ' ? 1 : 0)) : null; }
  // 목록 항목이면 {indent, ordered, num, text}
  function mdItem(ln) {
    var k = mdIndent(ln);
    var c = ln.charAt(k);
    if (c === '-' || c === '*' || c === '+') {
      if (ln.charAt(k + 1) !== ' ' && ln.charAt(k + 1) !== '\t') return null;
      if (mdHr(ln)) return null;
      return { indent: k, ordered: false, num: 0, text: ln.slice(k + 2) };
    }
    var e = k;
    while (e < ln.length && e - k < 9 && ln.charCodeAt(e) >= 48 && ln.charCodeAt(e) <= 57) e++;
    if (e === k) return null;
    var d = ln.charAt(e);
    if ((d !== '.' && d !== ')') || (ln.charAt(e + 1) !== ' ' && ln.charAt(e + 1) !== '\t')) return null;
    return { indent: k, ordered: true, num: parseInt(ln.slice(k, e), 10), text: ln.slice(e + 2) };
  }
  // 표: 셀 나누기(이스케이프된 \| 는 한 글자)
  function mdCells(ln) {
    var t = ln.trim();
    if (t.charAt(0) === '|') t = t.slice(1);
    if (t.length && t.charAt(t.length - 1) === '|' && t.charAt(t.length - 2) !== '\\') t = t.slice(0, -1);
    var cells = [], cur = '';
    for (var k = 0; k < t.length; k++) {
      var c = t.charAt(k);
      if (c === '\\' && t.charAt(k + 1) === '|') { cur += '|'; k++; } else if (c === '|') { cells.push(cur.trim()); cur = ''; } else cur += c;
    }
    cells.push(cur.trim());
    return cells;
  }
  function mdDelim(ln) { // 구분선 줄이면 정렬 목록, 아니면 null
    if (ln.indexOf('-') < 0) return null;
    var cs = mdCells(ln), al = [];
    for (var k = 0; k < cs.length; k++) {
      var c = cs[k], l = c.charAt(0) === ':', r = c.length > 1 && c.charAt(c.length - 1) === ':';
      var core = c.slice(l ? 1 : 0, r ? c.length - 1 : c.length);
      if (!core.length) return null;
      for (var q = 0; q < core.length; q++) if (core.charAt(q) !== '-') return null;
      al.push(l && r ? 'c' : r ? 'r' : l ? 'l' : '');
    }
    return al;
  }
  function mdTableStart(lines, i) {
    if (i + 1 >= lines.length || lines[i].indexOf('|') < 0) return null;
    var al = mdDelim(lines[i + 1]);
    if (!al) return null;
    if (al.length > MD_COLS || mdCells(lines[i]).length !== al.length) return null;
    return al;
  }
  function mdStartsBlock(lines, i) {
    var ln = lines[i];
    var it = mdItem(ln);
    return !!(mdFenceOpen(ln) || mdHeading(ln) || mdHr(ln) || mdQuote(ln) !== null || (it && (!it.ordered || it.num === 1)) || mdTableStart(lines, i));
  }
  function mdBlocks(lines, parent, depth) {
    var i = 0, n = lines.length;
    if (depth >= MD_DEPTH) { // 너무 깊은 중첩은 서식 없이 문단으로
      var pl = [];
      lines.forEach(function (l) { pl.push(l.trimEnd()); });
      var pp0 = mdEl('p');
      mdInline(pl.join('\n').trim(), pp0, false, 0);
      parent.appendChild(pp0);
      return;
    }
    while (i < n) {
      var ln = lines[i];
      if (mdBlank(ln)) { i++; continue; }
      var f = mdFenceOpen(ln);
      if (f) {
        var code = [];
        i++;
        while (i < n && !mdFenceClose(lines[i], f)) { code.push(lines[i]); i++; }
        i++;
        var pre = mdEl('pre', 'bt-md__pre');
        pre.setAttribute('tabindex', '0');
        pre.appendChild(mdEl('code', null, code.join('\n')));
        parent.appendChild(pre);
        continue;
      }
      var hd = mdHeading(ln);
      if (hd) {
        var hel = mdEl(hd.level === 1 ? 'h4' : hd.level === 2 ? 'h5' : 'h6', 'bt-md__h' + hd.level);
        mdInline(hd.text, hel, false, 0);
        parent.appendChild(hel);
        i++;
        continue;
      }
      if (mdHr(ln)) { parent.appendChild(mdEl('hr', 'bt-md__hr')); i++; continue; }
      if (mdQuote(ln) !== null) {
        var ql = [];
        while (i < n) {
          var qs = mdQuote(lines[i]);
          if (qs === null) break;
          ql.push(qs); i++;
        }
        var bq = mdEl('blockquote', 'bt-md__q');
        mdBlocks(ql, bq, depth + 1);
        parent.appendChild(bq);
        continue;
      }
      var it = mdItem(ln);
      if (it) {
        var list = mdEl(it.ordered ? 'ol' : 'ul', 'bt-md__l');
        if (it.ordered && it.num !== 1 && it.num < 1000000) list.setAttribute('start', String(it.num));
        var lastLi = null, lastTxt = [], sub = null, subLi = null, subTxt = [];
        // 항목 내용은 글 줄(문자열)과 코드 블록({code})의 순서 목록이다. 글 줄은 이어서 한 번에 인라인으로 만든다.
        var putParts = function (parts, li, before) {
          var run = [];
          var flushRun = function () {
            if (!run.length) return;
            var tmp = mdEl('span');
            mdInline(run.join('\n'), tmp, false, 0);
            while (tmp.firstChild) li.insertBefore(tmp.firstChild, before);
            run = [];
          };
          parts.forEach(function (p) {
            if (typeof p === 'string') { run.push(p); return; }
            flushRun();
            var pre2 = mdEl('pre', 'bt-md__pre');
            pre2.setAttribute('tabindex', '0');
            pre2.appendChild(mdEl('code', null, p.code));
            li.insertBefore(pre2, before);
          });
          flushRun();
        };
        var closeLi = function () {
          if (subLi) { putParts(subTxt, subLi, null); subLi = null; subTxt = []; }
          if (lastLi) putParts(lastTxt, lastLi, sub && lastLi.contains(sub) ? sub : null);
          lastLi = null; lastTxt = []; sub = null;
        };
        while (i < n) {
          var l2 = lines[i];
          if (mdBlank(l2)) { // 빈 줄 뒤에 항목이나 들여쓴 줄이 이어지면 같은 목록
            var nx = i + 1;
            while (nx < n && mdBlank(lines[nx])) nx++;
            if (nx < n && (mdItem(lines[nx]) || mdIndent(lines[nx]) >= 2)) { i = nx; continue; }
            break;
          }
          var im = mdItem(l2);
          if (im && (im.indent < it.indent + 2 || !lastLi)) {
            if (im.ordered !== it.ordered) break;
            closeLi();
            lastLi = mdEl('li');
            list.appendChild(lastLi);
            lastTxt = [im.text.trimEnd()];
            i++;
            continue;
          }
          if (im && lastLi) { // 중첩 1단계(더 깊은 들여쓰기도 같은 단으로 편다)
            if (subLi) { putParts(subTxt, subLi, null); subTxt = []; }
            if (!sub || sub.tagName.toLowerCase() !== (im.ordered ? 'ol' : 'ul')) {
              sub = mdEl(im.ordered ? 'ol' : 'ul', 'bt-md__l');
              lastLi.appendChild(sub);
            }
            subLi = mdEl('li');
            sub.appendChild(subLi);
            subTxt = [im.text.trimEnd()];
            i++;
            continue;
          }
          var lf = lastLi && mdIndent(l2) >= 2 ? mdFenceOpen(l2.slice(mdIndent(l2))) : null;
          if (lf) { // 항목 안 코드 블록: 여는 줄의 들여쓰기만큼 벗긴다
            var fi = mdIndent(l2), cl = [];
            i++;
            while (i < n && !mdFenceClose(lines[i].slice(Math.min(mdIndent(lines[i]), fi)), lf)) { cl.push(lines[i].slice(Math.min(mdIndent(lines[i]), fi))); i++; }
            i++;
            (subLi ? subTxt : lastTxt).push({ code: cl.join('\n') });
            continue;
          }
          if (mdIndent(l2) >= 2 && lastLi) { // 들여쓴 이어지는 줄
            if (subLi) subTxt.push(l2.trim()); else lastTxt.push(l2.trim());
            i++;
            continue;
          }
          break;
        }
        closeLi();
        parent.appendChild(list);
        continue;
      }
      var al = mdTableStart(lines, i);
      if (al) {
        var head = mdCells(ln);
        var tbl = mdEl('table', 'bt-md__t');
        var thead = mdEl('thead'), htr = mdEl('tr');
        head.forEach(function (c, ci) {
          var th = mdEl('th', al[ci] ? 'is-' + al[ci] : null);
          mdInline(c, th, false, 0);
          htr.appendChild(th);
        });
        thead.appendChild(htr);
        tbl.appendChild(thead);
        var tb = mdEl('tbody');
        i += 2;
        var cellN = head.length;
        while (i < n && !mdBlank(lines[i]) && lines[i].indexOf('|') >= 0 && cellN + head.length <= MD_CELLS) {
          cellN += head.length;
          var cs = mdCells(lines[i]), tr = mdEl('tr');
          for (var ci2 = 0; ci2 < head.length; ci2++) {
            var td = mdEl('td', al[ci2] ? 'is-' + al[ci2] : null);
            mdInline(cs[ci2] || '', td, false, 0);
            tr.appendChild(td);
          }
          tb.appendChild(tr);
          i++;
        }
        tbl.appendChild(tb);
        var wrap = mdEl('div', 'bt-md__tw');
        wrap.setAttribute('tabindex', '0');
        wrap.appendChild(tbl);
        parent.appendChild(wrap);
        continue;
      }
      var para = [ln.trim()];
      i++;
      while (i < n && !mdBlank(lines[i]) && !mdStartsBlock(lines, i)) { para.push(lines[i].trim()); i++; }
      var pe = mdEl('p');
      mdInline(para.join('\n'), pe, false, 0);
      parent.appendChild(pe);
    }
  }
  function mdRender(text) {
    var root = mdEl('div', 'bt-md');
    var s = String(text === null || text === undefined ? '' : text);
    if (s.length > MD_MAX) { root.className = 'bt-md is-plain'; root.textContent = s; return root; }
    try {
      mdBlocks(s.replace(/\r\n?/g, '\n').split('\n'), root, 0);
    } catch (x) { root = mdEl('div', 'bt-md is-plain', s); }
    return root;
  }
  // 한 줄 미리보기용: 마크다운 기호를 벗긴 평문(첫 비어 있지 않은 줄, max 자로 줄임). 정규식은 모두 길이가 한정되어 있다.
  function mdPlain(text, max) {
    var s = String(text === null || text === undefined ? '' : text);
    if (s.length > 4000) s = s.slice(0, 4000);
    var lines = s.replace(/\r\n?/g, '\n').split('\n'), inFence = null, out = '';
    for (var i = 0; i < lines.length && !out; i++) {
      var ln = lines[i];
      var fo = inFence ? null : mdFenceOpen(ln);
      if (inFence) { if (mdFenceClose(ln, inFence)) inFence = null; else out = ln.trim(); continue; }
      if (fo) { inFence = fo; continue; }
      if (mdHr(ln) || mdDelim(ln)) continue;
      var t = ln;
      var hd = mdHeading(t);
      if (hd) t = hd.text;
      var q;
      while ((q = mdQuote(t)) !== null) t = q;
      var it = mdItem(t);
      if (it) t = it.text;
      t = t.replace(/!?\[([^\]\n]{0,200})\]\([^)\s]{0,2048}\)/g, '$1').replace(/`+/g, '').replace(/\*+/g, '').replace(/~~/g, '').replace(/\|/g, ' ').trim();
      out = t;
    }
    if (max && out.length > max) out = out.slice(0, max - 1) + '…';
    return out;
  }
  // ==== md:end ====

  // ---- 시간·상태 표시 -----------------------------------------------------
  function toDate(v) {
    if (v === null || v === undefined || v === '' || v === 0) return null;
    if (typeof v === 'number') return new Date(v < 1e12 ? v * 1000 : v);
    var d = new Date(v);
    return isNaN(d.getTime()) ? null : d;
  }
  function p2(n) { return n < 10 ? '0' + n : String(n); }
  function fmtTime(v) {
    var d = toDate(v);
    if (!d) return '-';
    return (d.getMonth() + 1) + '/' + d.getDate() + ' ' + p2(d.getHours()) + ':' + p2(d.getMinutes());
  }
  // 목록용: 오늘이면 HH:MM, 아니면 M/D
  function fmtShort(v) {
    var d = toDate(v);
    if (!d) return '-';
    var n = new Date();
    if (d.getFullYear() === n.getFullYear() && d.getMonth() === n.getMonth() && d.getDate() === n.getDate()) return p2(d.getHours()) + ':' + p2(d.getMinutes());
    return (d.getMonth() + 1) + '/' + d.getDate();
  }
  function badge(state) {
    var key = STATE[state] ? state : (STATE_KO[state] || null);
    var def = key ? STATE[key] : [state ? String(state) : '-', 'is-pending', '', ''];
    var o = { class: 'bt-badge ' + def[1] };
    if (def[2]) o.title = def[2];
    return h('span', o, [def[3] ? glyph(def[3]) : null, def[0]]);
  }
  function who(p) {
    if (!p) return '-';
    if (typeof p === 'string') return p;
    return p.session || p.person || '-';
  }
  function toList(to) {
    if (!Array.isArray(to)) return '-';
    return to.map(function (t) { return typeof t === 'string' ? t : who(t); }).join(', ') || '-';
  }

  // ---- 표시 도우미 (아이콘·아바타·배지·날짜) ----------------------------------
  var SVGNS = 'http://www.w3.org/2000/svg';
  var ICONS = {
    mail: ['M3 6.5h18v11H3z', 'M3.5 7l8.5 6 8.5-6'],
    key: ['M11.5 15a3.5 3.5 0 1 1-7 0 3.5 3.5 0 0 1 7 0z', 'M11 12.5L20 4', 'M17 7l2.5 2.5'],
    ticket: ['M3.5 7h17v10h-17z', 'M9.5 7v2', 'M9.5 11v2', 'M9.5 15v2'],
    userplus: ['M9 11a3.5 3.5 0 1 0 0-7 3.5 3.5 0 0 0 0 7z', 'M2.5 20c.5-3.5 3-5.5 6.5-5.5s6 2 6.5 5.5', 'M19 8v6', 'M16 11h6'],
    check: ['M5 12.5l4.5 4.5L19 7.5'],
    alert: ['M12 4l9 16H3z', 'M12 10v4', 'M12 17.2v.1'],
    logout: ['M10 4H5v16h5', 'M14 8l4 4-4 4', 'M18 12H9'],
    lock: ['M6 11h12v9H6z', 'M8.5 11V8a3.5 3.5 0 0 1 7 0v3'],
    eye: ['M2.5 12S6 5.5 12 5.5 21.5 12 21.5 12 18 18.5 12 18.5 2.5 12 2.5 12z', 'M12 14.5a2.5 2.5 0 1 0 0-5 2.5 2.5 0 0 0 0 5z'],
    back: ['M15 5l-7 7 7 7'],
    send: ['M3 11l18-8-8 18-2-8z'],
    copy: ['M8 8h12v12H8z', 'M5 16V4h11'],
    x: ['M6 6l12 12', 'M18 6L6 18'],
    search: ['M16.5 16.5L21 21', 'M10.5 17a6.5 6.5 0 1 0 0-13 6.5 6.5 0 0 0 0 13z'],
    inbox: ['M3 13l3-8h12l3 8', 'M3 13v6h18v-6h-5l-1 2h-6l-1-2z'],
    dot: ['M12 15a3 3 0 1 0 0-6 3 3 0 0 0 0 6z'],
    flag: ['M5 21V4', 'M5 4h12l-2.5 4 2.5 4H5'],
    book: ['M5 4h11a3 3 0 0 1 3 3v13H8a3 3 0 0 1-3-3z', 'M5 17a3 3 0 0 1 3-3h11'],
    shield: ['M12 3l8 3v6c0 4.5-3.2 8-8 9-4.8-1-8-4.5-8-9V6z'],
    bell: ['M6 17V11a6 6 0 0 1 12 0v6l1.5 2h-15z', 'M10 21.5h4'],
    belloff: ['M6 17V11a6 6 0 0 1 12 0v6l1.5 2h-15z', 'M10 21.5h4', 'M3.5 3.5l17 17']
  };
  function svg(name, cls) {
    var s = document.createElementNS(SVGNS, 'svg');
    s.setAttribute('viewBox', '0 0 24 24');
    s.setAttribute('class', 'bt-ic' + (cls ? ' is-' + cls : ''));
    s.setAttribute('aria-hidden', 'true');
    s.setAttribute('focusable', 'false');
    (ICONS[name] || []).forEach(function (d) {
      var p = document.createElementNS(SVGNS, 'path');
      p.setAttribute('d', d);
      s.appendChild(p);
    });
    return s;
  }
  // 육상 글리프(출발대·주자·바통·결승 테이프·스톱워치·실격 깃발): 상태 배지와 기록 카드 라벨 앞에, 늘 글자와 함께. 장식이므로 aria-hidden.
  var GLYPHS = {
    blocks: [['path', { d: 'M2 20h20' }], ['path', { d: 'M4 20l5-10h3l-2.5 10z', 'class': 'f' }], ['path', { d: 'M13 20l5-10h3l-2.5 10z', 'class': 'f' }]],
    runner: [['circle', { cx: 15.5, cy: 4.5, r: 2, 'class': 'f' }], ['path', { d: 'M14 8.5l-3 6' }], ['path', { d: 'M13.5 9.5l3.5 2 2.5-2' }], ['path', { d: 'M13.5 9.5l-4 1-2 3' }], ['path', { d: 'M11 14.5l3.5 2.5-1 4.5' }], ['path', { d: 'M11 14.5l-2.5 4H5' }]],
    baton: [['rect', { x: 3, y: 9.5, width: 18, height: 5, rx: 2.5, transform: 'rotate(-35 12 12)' }]],
    tape: [['path', { d: 'M5 3v18' }], ['path', { d: 'M19 3v18' }], ['path', { d: 'M5 8h14' }]],
    tapecut: [['path', { d: 'M5 3v18' }], ['path', { d: 'M19 3v18' }], ['path', { d: 'M5 8l5 4' }], ['path', { d: 'M19 8l-5 4' }]],
    watch: [['circle', { cx: 12, cy: 13.5, r: 7 }], ['path', { d: 'M12 13.5V10' }], ['path', { d: 'M10 3h4' }], ['path', { d: 'M12 3v3.5' }], ['path', { d: 'M18 7l1.5-1.5' }]],
    flag: [['path', { d: 'M6 21V4' }], ['path', { d: 'M6 4h12l-3 4 3 4H6' }]]
  };
  function glyph(name) {
    var s = sv('svg', { viewBox: '0 0 24 24', 'class': 'bt-glyph', 'aria-hidden': 'true', focusable: 'false' });
    (GLYPHS[name] || []).forEach(function (g) { s.appendChild(sv(g[0], g[1])); });
    return s;
  }
  // 출발 총: 누르면(:active) 연기가 피어오른다.
  function gunSvg() {
    var s = sv('svg', { viewBox: '0 0 26 18', 'class': 'bt-gun', 'aria-hidden': 'true', focusable: 'false' });
    s.appendChild(sv('rect', { x: 1.5, y: 3, width: 16.5, height: 4.8, rx: 1.2, 'class': 'f' }));
    s.appendChild(sv('path', { d: 'M3.5 7.2h5.6l-1.9 9.3H1.6z', 'class': 'f' }));
    s.appendChild(sv('path', { d: 'M9.2 7.8v2.1a1.8 1.8 0 0 0 1.8 1.8h2V7.8' }));
    s.appendChild(sv('rect', { x: 2.5, y: 1.2, width: 3, height: 2.4, rx: .8, 'class': 'f' }));
    s.appendChild(sv('circle', { cx: 20.6, cy: 4.6, r: 1.9, 'class': 'puff' }));
    s.appendChild(sv('circle', { cx: 23.6, cy: 2, r: 1.3, 'class': 'puff' }));
    s.appendChild(sv('circle', { cx: 24, cy: 6.8, r: 1.1, 'class': 'puff' }));
    return s;
  }
  // 결승 테이프: 기다리는 동안 이어져 있고 확인되면(broken) 끊어진다. live 는 방금 끊긴 것만(튕기는 움직임).
  function tapeSvg(broken, live) {
    var s = sv('svg', { viewBox: '0 0 22 28', 'class': (broken ? 'is-broken' : '') + (live ? ' is-live' : ''), 'aria-hidden': 'true', focusable: 'false' });
    s.appendChild(sv('rect', { x: 9, y: 0, width: 4, height: 6, rx: 1, 'class': 'bt-post' }));
    s.appendChild(sv('rect', { x: 9, y: 22, width: 4, height: 6, rx: 1, 'class': 'bt-post' }));
    s.appendChild(sv('rect', { x: 9.5, y: 6, width: 3, height: 8, 'class': 'bt-tape__a' }));
    s.appendChild(sv('rect', { x: 9.5, y: 14, width: 3, height: 8, 'class': 'bt-tape__b' }));
    return s;
  }
  function hurdleSvg() {
    var s = sv('svg', { viewBox: '0 0 18 20', 'class': 'bt-hurdle', 'aria-hidden': 'true', focusable: 'false' });
    s.appendChild(sv('path', { d: 'M3 6V19.5M15 6V19.5M1 19.5h4M13 19.5h4', 'class': 'hp' }));
    s.appendChild(sv('rect', { x: 1, y: 2, width: 16, height: 5, rx: 1, 'class': 'hb' }));
    s.appendChild(sv('rect', { x: 4.5, y: 2.5, width: 3, height: 4, 'class': 'hs' }));
    s.appendChild(sv('rect', { x: 10.5, y: 2.5, width: 3, height: 4, 'class': 'hs' }));
    return s;
  }
  // 로고 마크는 이 함수 한 곳에서만 만든다(나중에 교체할 때 여기만 바꾼다).
  // 한 직선 위 두 알약: 뒤는 하늘색, 앞은 자홍. 앞 알약 둘레는 mask 로 비워 투명 틈을 둔다.
  // 색은 두 값 그대로(밝은 바탕·어두운 상단 바 공통). 모양은 static/icon.svg 와 같다.
  var logoSeq = 0;
  function sv(tag, attrs) {
    var e = document.createElementNS(SVGNS, tag);
    Object.keys(attrs).forEach(function (k) { e.setAttribute(k, attrs[k]); });
    return e;
  }
  function logoMark(cls) {
    var id = 'lgm' + (++logoSeq);
    var s = sv('svg', { viewBox: '0 0 64 64', 'class': 'logo' + (cls ? ' ' + cls : ''), 'aria-hidden': 'true', focusable: 'false' });
    var defs = sv('defs', {});
    var m = sv('mask', { id: id, maskUnits: 'userSpaceOnUse', x: '0', y: '0', width: '64', height: '64' });
    m.appendChild(sv('rect', { x: '0', y: '0', width: '64', height: '64', fill: '#ffffff' }));
    m.appendChild(sv('rect', { x: '20.55', y: '18.41', width: '36', height: '18', rx: '9', transform: 'rotate(-35 38.55 27.41)', fill: '#000000' }));
    defs.appendChild(m);
    s.appendChild(defs);
    var g = sv('g', { mask: 'url(#' + id + ')' });
    g.appendChild(sv('rect', { x: '9.45', y: '29.59', width: '32', height: '14', rx: '7', transform: 'rotate(-35 25.45 36.59)', fill: '#f2c230' }));
    s.appendChild(g);
    s.appendChild(sv('rect', { x: '22.55', y: '20.41', width: '32', height: '14', rx: '7', transform: 'rotate(-35 38.55 27.41)', fill: '#c4502f' }));
    return s;
  }
  function logo(cls) { return logoMark(cls); }
  // size: 생략=36px, 'sm'=28px, true|'lg'=52px. 색은 id 해시 mod 6.
  function avatar(id, size) {
    var s = String(id || '');
    var n = 2166136261, i;
    for (i = 0; i < s.length; i++) n = Math.imul(n ^ s.charCodeAt(i), 16777619); // FNV-1a: id 전체를 섞는다(첫 글자·글자 합이 같아도 색이 갈린다)
    n = (n >>> 0) % 6;
    var sz = size === 'sm' ? ' is-sm' : (size ? ' is-lg' : '');
    if (!s) return h('span', { class: 'bt-av sys' + sz, 'aria-hidden': 'true' }, svg('shield'));
    return h('span', { class: 'bt-av c' + n + sz, 'aria-hidden': 'true', text: s.charAt(0).toUpperCase() });
  }
  var KIND = { info: '정보', question: '질문', handoff: '인계', reply: '답장', system: '시스템', mail: '메시지', console: '콘솔' };
  function kindBadge(k) {
    if (!k) return null;
    return h('span', { class: 'bt-kind' + (k === 'question' ? ' is-ask' : ''), text: KIND[k] || String(k) });
  }
  // 이/가 조사: 한글은 받침, 영문은 마지막 글자가 모음이면 '가'
  function iga(name) {
    var s = String(name || ''), c = s.charCodeAt(s.length - 1);
    if (c >= 0xAC00 && c <= 0xD7A3) return (c - 0xAC00) % 28 === 0 ? '가' : '이';
    return /[aeiouy]$/i.test(s) ? '가' : '이';
  }
  function dayStart(d) { return new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime(); }
  function dayKey(v) { var d = toDate(v); return d ? String(dayStart(d)) : ''; }
  function dayLabel(v) {
    var d = toDate(v);
    if (!d) return '-';
    var n = new Date();
    var diff = Math.round((dayStart(n) - dayStart(d)) / 86400000);
    if (diff === 0) return '오늘';
    if (diff === 1) return '어제';
    return (d.getFullYear() !== n.getFullYear() ? d.getFullYear() + '년 ' : '') + (d.getMonth() + 1) + '월 ' + d.getDate() + '일';
  }
  function hhmm(v) { var d = toDate(v); return d ? p2(d.getHours()) + ':' + p2(d.getMinutes()) : '-'; }
  // "오늘 14:03" / "어제 09:10" / "12월 1일 09:10"
  function fmtRel(v) { return toDate(v) ? dayLabel(v) + ' ' + hhmm(v) : '-'; }

  // 봉투에서 사람·세션 정보를 뽑는다. 세션 이름은 "사람.호스트.프로젝트#n" 형식이다.
  function tailOf(session, person) {
    var s = session ? String(session) : '';
    var pre = person ? person + '.' : '';
    return pre && s.indexOf(pre) === 0 ? s.slice(pre.length) : s;
  }
  function personOf(name) { return String(name || '').split('.')[0]; }
  function fromInfo(m) {
    var f = m.from;
    if (typeof f === 'string') return { person: personOf(f), session: f };
    if (f && typeof f === 'object') return { person: f.person || '', session: f.session || '' };
    return { person: '', session: '' };
  }
  // 받는 쪽: [{person, session, done}] (세션 단위)
  function toInfo(m) {
    var rc = Array.isArray(m.recipients) ? m.recipients : [];
    if (rc.length) {
      return rc.map(function (r) {
        return { person: r.person || personOf(r.session), session: r.session || '', done: !!(r.delivered_at || r.read_at || r.acked_at), r: r };
      });
    }
    return (Array.isArray(m.to) ? m.to : []).map(function (t) {
      var n = typeof t === 'string' ? t : who(t);
      return { person: personOf(n), session: n, done: false, r: null };
    });
  }
  function uniq(a) { return a.filter(function (x, i) { return x && a.indexOf(x) === i; }); }
  function fromLabel(m) { return fromInfo(m).person || '시스템'; }
  function toLabel(m) {
    var ps = uniq(toInfo(m).map(function (t) { return t.person; }));
    if (!ps.length) return '-';
    return ps.length > 1 ? ps[0] + ' 외 ' + (ps.length - 1) + '명' : ps[0];
  }
  function tailLabel(m) {
    var f = fromInfo(m), ts = toInfo(m);
    var a = tailOf(f.session, f.person);
    var b = ts.length ? tailOf(ts[0].session, ts[0].person) + (ts.length > 1 ? ' 외 ' + (ts.length - 1) : '') : '';
    return a && b ? a + ' → ' + b : (a || b);
  }
  function isUnread(m) {
    var rc = Array.isArray(m.recipients) ? m.recipients : [];
    return rc.some(function (r) { return r.person === S.person && !r.read_at && !r.acked_at; });
  }

  // ---- 토스트·확인창·빈 상태·스켈레톤 -----------------------------------------------
  var TOASTS = null;
  function toast(msg, cls) {
    if (!TOASTS) { TOASTS = h('div', { class: 'bt-toasts', 'aria-live': 'polite' }); document.body.appendChild(TOASTS); }
    var err = cls === 'err', warn = cls === 'warn';
    var t = h('div', { class: 'bt-toast' + (err ? ' is-err' : (warn ? ' is-warn' : '')), role: err ? 'alert' : 'status' });
    function close() { if (t.parentNode) t.parentNode.removeChild(t); }
    add(t, [h('span', { class: 'bt-toast__i', 'aria-hidden': 'true' }, svg(err || warn ? 'alert' : 'check')), h('p', { text: msg }),
      h('button', { type: 'button', class: 'bt-btn is-icon is-sm', 'aria-label': '닫기', on: { click: close } }, svg('x'))]);
    TOASTS.appendChild(t);
    setTimeout(close, err ? 9000 : 5000);
  }
  // 확인 대화상자(브라우저 기본 확인창 대체): confirmDialog({title, body, ok, danger, icon}) → Promise<boolean>.
  // 첫 포커스는 취소, Esc 는 취소. 한 번에 하나만 열며, 화면 이동·S.cleanup·로그아웃·401 에서 closeDialog() 가 취소로 닫는다.
  var DLG = null, dlgSeq = 0;
  function closeDialog() { var d = DLG; if (d) { DLG = null; d.finish(false); } }
  function confirmDialog(o) {
    closeDialog();
    return new Promise(function (resolve) {
      var dlg = document.createElement('dialog');
      dlg.className = 'bt-dialog' + (o.danger ? ' is-danger' : '');
      var tid = 'dlg-t' + (++dlgSeq), done = false;
      var bid = 'dlg-b' + dlgSeq;
      dlg.setAttribute('role', 'alertdialog');
      dlg.setAttribute('aria-labelledby', tid);
      if (o.body) dlg.setAttribute('aria-describedby', bid);
      function finish(v) {
        if (done) return;
        done = true;
        if (DLG && DLG.dlg === dlg) DLG = null;
        try { if (dlg.open) dlg.close(); } catch (x) { /* 무시 */ }
        if (dlg.parentNode) dlg.parentNode.removeChild(dlg);
        resolve(v);
      }
      var cancel = h('button', { type: 'button', class: 'bt-btn', text: '취소', on: { click: function () { finish(false); } } });
      var okb = h('button', { type: 'button', class: 'bt-btn ' + (o.danger ? 'is-danger' : 'is-go'), text: o.ok, on: { click: function () { finish(true); } } });
      add(dlg, [
        h('div', { class: 'bt-dialog__in' }, [
          h('div', { class: 'bt-dialog__h' }, [h('span', { class: 'bt-dialog__i', 'aria-hidden': 'true' }, svg(o.icon || 'alert')), h('h2', { id: tid, text: o.title })]),
          o.body ? h('p', { id: bid, text: o.body }) : null
        ]),
        h('div', { class: 'bt-acts' }, [cancel, okb])
      ]);
      dlg.addEventListener('cancel', function (ev) { ev.preventDefault(); finish(false); }); // Esc
      dlg.addEventListener('close', function () { finish(false); });
      DLG = { dlg: dlg, finish: finish };
      document.body.appendChild(dlg);
      dlg.showModal();
      cancel.focus();
    });
  }
  // 빈 상태 그림: 출발대에 웅크린 주자와 옆에 놓인 바통(장식, 텍스트 없음)
  function emptyArt() {
    var s = sv('svg', { viewBox: '0 0 88 62', 'aria-hidden': 'true', focusable: 'false' });
    s.appendChild(sv('rect', { x: 2, y: 46, width: 84, height: 14, rx: 4, 'class': 'floor' }));
    s.appendChild(sv('path', { d: 'M2 46 H86', 'class': 'line' }));
    s.appendChild(sv('path', { d: 'M14 46 L20 38 H25 L22 46 Z M26 46 L32 38 H37 L34 46 Z', 'class': 'block' }));
    var r = sv('svg', { x: 12, y: 14, width: 28, height: 35, viewBox: '0 0 32 40', 'class': 'bt-runner is-crouch' });
    r.appendChild(runnerG('crouch'));
    s.appendChild(r);
    s.appendChild(sv('rect', { x: 60, y: 39, width: 20, height: 6, rx: 3, 'class': 'stick' }));
    return s;
  }
  // 주자 픽토그램(관절 뼈대). 자세·색·움직임은 CSS 클래스(.bt-runner.is-*)로만 정한다.
  function runnerG(pose) {
    var stick = pose === 'give' || pose === 'hurdle';
    function leg(n) {
      var l = sv('g', { 'class': 'lg l' + n });
      l.appendChild(sv('path', { d: 'M14 22V30', 'class': 'b' }));
      var k = sv('g', { 'class': 'kn' });
      k.appendChild(sv('path', { d: 'M14 30V38', 'class': 'b' }));
      l.appendChild(k);
      return l;
    }
    function arm(n, withStick) {
      var a = sv('g', { 'class': 'ar a' + n });
      a.appendChild(sv('path', { d: 'M14 13V19', 'class': 'b' }));
      var f = sv('g', { 'class': 'fa' });
      f.appendChild(sv('path', { d: 'M14 19V24', 'class': 'b' }));
      if (withStick) f.appendChild(sv('rect', { x: 12.6, y: 22.6, width: 3, height: 9, rx: 1.5, 'class': 'stick' }));
      a.appendChild(f);
      return a;
    }
    var all = sv('g', { 'class': 'all' });
    all.appendChild(leg(2));
    var up = sv('g', { 'class': 'up' });
    up.appendChild(arm(2, false));
    up.appendChild(sv('path', { d: 'M14 22V12', 'class': 'b' }));
    up.appendChild(sv('circle', { cx: 14, cy: 7.2, r: 3.8, 'class': 'h' }));
    up.appendChild(arm(1, stick));
    all.appendChild(up);
    all.appendChild(leg(1));
    return all;
  }
  function runnerSvg(pose, cls, w, hh) {
    var o = { viewBox: '0 0 32 40', 'class': 'bt-runner is-' + pose + (cls ? ' ' + cls : ''), 'aria-hidden': 'true', focusable: 'false' };
    if (w) { o.width = w; o.height = hh; }
    var s = sv('svg', o);
    s.appendChild(runnerG(pose));
    return s;
  }
  // 구간 막대 위를 달리는 주자(허들 넘기·결승)
  function legRun(pose, cls) {
    return h('span', { class: 'bt-leg__run' + (cls ? ' ' + cls : ''), 'aria-hidden': 'true' }, runnerSvg(pose));
  }
  // 인계 장면(메시지 상세): 뒤 주자가 바통을 내밀고 앞 주자가 받는다. 장식이다.
  function passIdx(state) { return { pending: 0, delivered: 1, read: 2, acked: 3 }[state]; }
  function passScene(m) {
    if (passIdx(m.state) === undefined) return null;
    var s = sv('svg', { viewBox: '0 0 66 40', 'aria-hidden': 'true', focusable: 'false' });
    var a = sv('g', { 'class': 'bt-runner is-give' }); a.appendChild(runnerG('give'));
    var b = sv('g', { 'class': 'bt-runner is-take', transform: 'translate(24 0)' }); b.appendChild(runnerG('take'));
    s.appendChild(a); s.appendChild(b);
    return s;
  }
  // 기록 칩: 상태와 보낸 날짜(기록체). 같은 정보는 상태 배지에 이미 있어 장식이다.
  function recordChip(m) {
    var lab = { read: '읽음', acked: '확인', delivered: '전달' }[m.state];
    var d = toDate(m.created_at);
    if (!lab || !d) return null;
    return h('span', { class: 'bt-record' + (m.state === 'acked' ? ' is-acked' : ''), 'aria-hidden': 'true' }, [h('b', { text: (d.getMonth() + 1) + '.' + p2(d.getDate()) }), lab]);
  }
  function emptyState(title, hint, art) {
    return h('div', { class: 'bt-empty' }, [art === 'route' ? runnerSvg('stand', null, 40, 50) : emptyArt(), h('b', { text: title }), hint ? h('p', { text: hint }) : null]);
  }
  function skelList(n) {
    var kids = [];
    for (var i = 0; i < n; i++) {
      kids.push(h('div', { class: 'bt-skel is-row' }, [h('i'), h('i', { class: 'w6' }), h('i', { class: 'w8' }), h('i', { class: 'w4' })]));
    }
    return h('div', { 'aria-hidden': 'true' }, kids);
  }
  function skelDetail() {
    return h('div', { class: 'bt-skel', 'aria-hidden': 'true' }, [h('i', { class: 'h' }), h('i', { class: 'w8' }), h('i', { class: 'w6' }), h('i'), h('i', { class: 'w4' })]);
  }
  // 4자리씩 끊어 보여 주는 지문. 텍스트에는 공백이 없다(복사해도 64자 그대로).
  function fpNode(s) {
    var box = h('div', { class: 'bt-fp' });
    for (var i = 0; i < s.length; i += 4) box.appendChild(h('span', { text: s.slice(i, i + 4) }));
    return box;
  }
  // 단계 표시 ① ② ③ : cur 은 지금 단계(1부터), cur 보다 앞은 완료
  function stepper(labels, cur) {
    var items = labels.map(function (t, i) {
      return h('li', { class: 'bt-step' }, [h('span', { class: 'bt-step__n', text: String(i + 1) }), t]);
    });
    var ol = h('ol', { class: 'bt-steps', 'aria-label': '진행 단계' }, items);
    function set(c) {
      items.forEach(function (li, i) {
        li.className = 'bt-step' + (i + 1 < c ? ' is-done' : (i + 1 === c ? ' is-cur' : ''));
        if (i + 1 === c) li.setAttribute('aria-current', 'step'); else li.removeAttribute('aria-current');
      });
    }
    set(cur);
    return { node: ol, set: set };
  }
  // 배번표 카드(로그인·가입·재설정 공통): 스타디움 배경 위에 트랙색 머리(워드마크·부제) + 바통 띠 + 본문. 옷핀 구멍 둘은 CSS 가 그린다.
  // o: { sub: ['줄1','줄2'] 머리 오른쪽 글, intro: baton 설명 카드를 왼쪽에 붙임(좁은 화면에서는 위아래), wide: 넓은 카드(토큰 화면), top: 위쪽 정렬 }
  function bibSub(lines) {
    var s = h('span', { class: 'bt-bib__sub' });
    lines.forEach(function (t, i) { if (i) s.appendChild(document.createElement('br')); s.appendChild(document.createTextNode(t)); });
    return s;
  }
  function authCard(kids, o) {
    o = o || {};
    kids = Array.isArray(kids) ? kids : [kids];
    var card = h('div', { class: 'bt-bib' + (o.wide ? ' is-wide' : '') + (o.intro ? ' is-fill' : '') }, [
      h('div', { class: 'bt-bib__head' }, [h('span', { class: 'bt-bib__mark', text: 'baton' }), bibSub(o.sub || ['팀 콘솔'])]),
      h('div', { class: 'bt-strip is-baton', 'aria-hidden': 'true' }),
      h('div', { class: 'bt-bib__body' }, kids)
    ]);
    return h('div', { class: 'bt-stadium' + (o.intro || o.wide || o.top ? ' is-top' : '') }, o.intro ? h('div', { class: 'bt-two' }, [introCard(), card]) : card);
  }
  function introCard() {
    var flow = h('ol', { class: 'bt-flow', 'aria-label': '구성' }, [
      h('li', null, [h('b', { text: '내 PC' }), h('span', { text: 'Claude Code + baton 플러그인' })]),
      h('li', null, [h('b', { text: 'baton 서버' }), h('span', { text: '사내망 · 메시지 전달 · 웹 콘솔' })]),
      h('li', null, [h('b', { text: '브라우저' }), h('span', { text: '사람이 읽고 답장' })])
    ]);
    return h('aside', { class: 'bt-intro', 'aria-label': 'baton 소개' }, [
      h('div', { class: 'bt-strip', 'aria-hidden': 'true' }),
      h('div', { class: 'bt-intro__in' }, [
        h('h2', { text: 'baton 이란' }),
        h('p', { text: '같은 사내망의 팀원들이 각자 쓰는 Claude Code 세션끼리 메시지를 주고받게 해 주는 도구입니다.' }),
        h('p', { text: '세션이 쉬고 있어도 새 메시지가 오면 깨워서 알려 주고, 사람은 이 웹 콘솔에서 같은 메시지를 읽고 답장합니다.' }),
        flow,
        h('div', { class: 'bt-intro__link' }, [guideLink('bt-link', '구조 안내 보기'), ' · ', releasesLink('bt-link', '릴리스 노트', null, true)])
      ])
    ]);
  }

  // ---- API ----------------------------------------------------------------
  function ApiError(status, code, message) {
    this.status = status; this.code = code || ''; this.message = message || '';
  }
  function errText(e) {
    if (!(e instanceof ApiError)) return '요청에 실패했습니다.';
    if (e.status === 429 && e.authish) return '시도가 너무 많습니다. 15분 뒤 다시 시도하세요.';
    if (e.status === 429 && e.code === 'rate_limited') return ERR_KO.rate_limited;
    if (e.status === 429) return '시도가 너무 많습니다. 잠시 후 다시 시도하세요.';
    if (e.status === 0) return '서버에 연결할 수 없습니다.';
    if (e.code === 'reissue_cooldown' && e.message) return e.message; // 원인(처음 설정·재설정)과 남은 시간이 서버 문구에 있다
    return ERR_KO[e.code] || e.message || ('오류 ' + e.status);
  }
  // 로그인 계열(속도 제한이 15분 창인 엔드포인트). 이 경로의 429 는 "15분 뒤" 문구를 쓴다.
  var AUTHISH = /^\/(login|admin\/login|invite\/redeem|invite\/reset|password\/change|token\/reissue)$/;
  // 401 중 세션이 끝났음을 뜻하는 코드만 세션 만료로 처리한다. invalid_credentials 는 폼 오류다.
  var SESSION_END = { console_session_invalid: 1, admin_session_invalid: 1, '': 1 };
  // opt.nocsrf: 로그인·redeem·me 는 CSRF 헤더를 보내지 않는다.
  function api(method, path, body, opt) {
    opt = opt || {};
    var headers = {};
    // 관리 API(/admin/*)는 개인 세션과 별개인 관리 세션의 CSRF(X-Admin-CSRF)를 쓴다.
    var isAdm = path.indexOf('/admin/') === 0;
    if (!opt.nocsrf) {
      if (isAdm) { if (S.adm && S.adm.csrf) headers['X-Admin-CSRF'] = S.adm.csrf; }
      else if (S.csrf) headers['X-CSRF-Token'] = S.csrf;
    }
    var init = { method: method, headers: headers, credentials: 'same-origin', cache: 'no-store' };
    var lgen = S.lgen || 0; // 로그아웃 전에 나간 요청의 401 은 세션 만료로 보지 않는다
    if (method === 'POST') {
      headers['Content-Type'] = 'application/json';
      init.body = JSON.stringify(body || {});
    }
    return fetch('/console/api' + path, init).then(function (res) {
      return res.text().then(function (txt) {
        var data = null;
        if (txt) { try { data = JSON.parse(txt); } catch (x) { data = null; } }
        if (!res.ok) {
          var err = new ApiError(res.status, data && data.error, data && data.message);
          err.authish = AUTHISH.test(path);
          if (res.status === 401 && !opt.noauth && SESSION_END[err.code] === 1 && lgen === (S.lgen || 0)) { if (isAdm) adminLost(); else sessionLost(); }
          if (res.status === 403 && err.code === 'not_admin' && isAdm) { adminLost(); }
          throw err;
        }
        return data;
      });
    }, function () { throw new ApiError(0, 'network', ''); }).then(null, function (e) {
      // CSRF 토큰이 어긋나면 me 로 갱신해 원 요청을 1회만 재시도한다.
      if (!(e instanceof ApiError) || e.status !== 403 || e.code !== 'csrf_invalid' || opt.nocsrf || opt.retried) throw e;
      if (isAdm) {
        // 관리 세션의 CSRF 가 어긋나면 admin/me 로 갱신해 1회만 재시도한다.
        return api('GET', '/admin/me', null, { nocsrf: true }).then(function (d) {
          if (!d || !d.admin_id || (S.adm && d.admin_id !== S.adm.id)) { adminLost(); throw new ApiError(401, 'console_session_invalid', '관리 세션이 바뀌었습니다. 다시 로그인하세요.'); }
          setAdmin(d);
          var o2 = {}; Object.keys(opt).forEach(function (k) { o2[k] = opt[k]; });
          o2.retried = true;
          return api(method, path, body, o2);
        });
      }
      var was = S.person;
      return api('GET', '/me', null, { nocsrf: true }).then(function (d) {
        // 다른 탭에서 다른 사람으로 로그인했으면 그 사람 명의로 재시도하지 않는다.
        if (!d || !d.person || (was && d.person !== was)) {
          sessionLost();
          throw new ApiError(401, 'console_session_invalid', '다른 탭에서 로그인 상태가 바뀌었습니다. 다시 로그인하세요.');
        }
        setSession(d);
        var o = {}; Object.keys(opt).forEach(function (k) { o[k] = opt[k]; });
        o.retried = true;
        return api(method, path, body, o);
      });
    });
  }
  var DRAFT_PREFIX = 'baton.draft|';
  function draftSave(k, v) { try { if (v) sessionStorage.setItem(k, v); else sessionStorage.removeItem(k); } catch (x) { /* 저장소 불가: 무시 */ } }
  function draftLoad(k) { try { return sessionStorage.getItem(k) || ''; } catch (x) { return ''; } }
  function draftClearAll() { try { Object.keys(sessionStorage).forEach(function (k) { if (k.indexOf(DRAFT_PREFIX) === 0) sessionStorage.removeItem(k); }); } catch (x) { /* 무시 */ } }
  function draftPurgeOthers(person) { try { var mine = DRAFT_PREFIX + person + '|'; Object.keys(sessionStorage).forEach(function (k) { if (k.indexOf(DRAFT_PREFIX) === 0 && k.indexOf(mine) !== 0) sessionStorage.removeItem(k); }); } catch (x) { /* 저장소 불가: 무시 */ } }
  function sessionLost() {
    closeDialog();
    S.person = null; S.csrf = null; S.people = null;
    S.lgen = (S.lgen || 0) + 1; // 옛 요청의 응답이 지금 상태를 건드리지 못하게
    watchStop();
    if (CUR !== 'console') return;
    if (S.adm && /^#\/admin/.test(location.hash)) { go('#/admin'); return; } // 관리 세션만으로 관리 화면은 유지
    showLogin('세션이 만료되었습니다. 다시 로그인하세요.');
  }
  // 관리 세션이 끝났거나(401) 권한이 없으면 관리자 로그인 화면으로 보낸다. 개인 세션은 그대로 둔다.
  function adminLost() {
    closeDialog();
    S.adm = null;
    if (CUR !== 'console') return;
    if (/^#\/admin/.test(location.hash)) showAdminLogin('관리 세션이 끝났습니다. 다시 로그인하세요.');
  }
  function setAdmin(d) {
    if (d && d.admin_id) S.adm = { id: d.admin_id, csrf: d.csrf || (S.adm && S.adm.csrf) || '', expires: d.expires_at || null };
  }
  function setSession(d) {
    if (d && d.person) { S.person = d.person; draftPurgeOthers(d.person); } // 로그인·가입·재설정·me 어느 경로든 다른 사람의 초안은 지운다
    if (d && d.csrf) S.csrf = d.csrf;
    if (d && d.expires_at) S.expires = d.expires_at;
  }
  function pathId(s) { return encodeURIComponent(String(s)); }

  // ---- 자동 갱신(폴링) ----------------------------------------------------
  // 페이지가 보일 때만 POLL_MS 마다 가벼운 변경 커서(GET /changes)를 읽고, 값이 바뀔 때만 onChange 로 실제 데이터를 다시 받는다.
  // 숨겨지면 멈추고, 다시 보이면 즉시 1회. 오류가 이어지면 간격을 두 배씩 늘려 POLL_MAX_MS 까지. 화면이 바뀌거나 로그아웃·401 이면 멈춘다.
  var POLL_MS = 5000, POLL_MAX_MS = 60000;
  var P = { t: null, tk: 0, vis: null };
  function pollStop() {
    clearTimeout(P.t); P.t = null; P.tk = 0;
    if (P.vis) { document.removeEventListener('visibilitychange', P.vis); P.vis = null; }
  }
  // onChange 는 promise 류를 돌려줄 수 있다. 성공(false 가 아님)했을 때만 커서를 확정하고, 실패·false 면 커서를 그대로 둬 다음 주기에 재시도한다.
  // onReady 는 기준 커서를 처음 받은 직후(받지 못했어도 첫 시도가 끝난 직후) 한 번 불린다 — 화면 데이터는 그 뒤에 받아야 그 사이의 변경을 놓치지 않는다.
  function pollStart(tk, onChange, onReady) {
    pollStop();
    var cursor = null, fails = 0, busy = false, gap = false, readied = false;
    P.tk = tk;
    function alive() { return P.tk === tk && tk === S.seq && !!S.person; }
    function ready() {
      if (readied) return;
      readied = true;
      if (onReady && alive()) { try { onReady(); } catch (x) { /* 첫 그리기 오류가 폴링을 멈추지 않게 */ } }
    }
    function sched() {
      clearTimeout(P.t); P.t = null;
      if (!alive()) { pollStop(); return; }
      if (document.visibilityState !== 'visible') return;
      P.t = setTimeout(tick, Math.min(POLL_MAX_MS, POLL_MS * Math.pow(2, fails)));
    }
    function fin(ok) {
      busy = false;
      if (!alive()) return;
      fails = ok ? 0 : Math.min(fails + 1, 6);
      sched();
    }
    function tick() {
      P.t = null;
      if (!alive()) { pollStop(); return; }
      if (document.visibilityState !== 'visible' || busy) return;
      busy = true;
      api('GET', '/changes').then(function (d) {
        if (!alive()) { busy = false; return; }
        var c = d && typeof d.cursor === 'string' ? d.cursor : null;
        var changed = false;
        if (c !== null) {
          if (cursor === null) { changed = gap; if (!changed) cursor = c; } // 처음 받은 값은 기준이다(앞서 실패했으면 데이터가 오래됐을 수 있어 갱신한다)
          else changed = c !== cursor;
        }
        ready();
        if (!alive()) { busy = false; return; }
        if (!changed) { fin(true); return; }
        var r;
        try { r = onChange(); } catch (x) { fin(false); return; }
        if (r && typeof r.then === 'function') {
          r.then(function (ok) { if (ok !== false) { cursor = c; gap = false; } fin(ok !== false); }, function () { fin(false); });
        } else { cursor = c; gap = false; fin(true); }
      }, function () {
        if (cursor === null) gap = true;
        ready();
        fin(false);
      });
    }
    P.vis = function () {
      if (!alive()) { pollStop(); return; }
      clearTimeout(P.t); P.t = null;
      if (document.visibilityState === 'visible') { fails = 0; tick(); }
    };
    document.addEventListener('visibilitychange', P.vis);
    tick();
  }
  // 목록·상세가 다시 그릴지 가리는 서명(본문 제외).
  function envSig(m) {
    return [m.state, m.subject, m.thread_ai_hop, m.thread_frozen, JSON.stringify(m.recipients || [])].join('|');
  }


  // ---- 안 읽음 표시·브라우저 알림(전역 감시) ------------------------------------
  // 로그인해 있는 동안 화면과 상관없이 돈다(화면별 폴러와 따로). 주기마다 받은 메시지 목록(GET /mine?box=in) 한 번만 읽는다
  // (/changes 는 팀 세션 상태 때문에 거의 매번 바뀌어 거르지 못한다). 대상은 내 콘솔 수신함(<나>.console)의 안 읽은 메시지다. 보이는 동안 NW_VIS_MS, 가려진 동안 NW_HID_MS 간격이고 오류가 이어지면 두 배씩 늘린다.
  // 탭 제목의 안 읽음 수는 알림을 꺼도 붙는다. 알림은 기본 켜짐이고(끈 경우만 꺼짐) 브라우저 권한이 허락일 때만, 감시를 시작하거나 켠 시점 뒤에
  // 새로 도착한 안 읽은 타인 메시지만 한 번 띄운다. 서비스 워커·웹 푸시는 쓰지 않는다(탭이 열려 있는 동안만 동작).
  var NW_VIS_MS = 15000, NW_HID_MS = 30000, NW_MAX_MS = 120000, NW_LIST = 50, NW_SEEN_MAX = 600;
  var NW = { key: '', t: null, vis: null, busy: false, fails: 0, seen: null, silent: false, unread: 0, btn: null, warned: false, mem: {}, open: [], bar: null, shown: null, leaving: false };
  function notifyKey() { return 'baton.notify|' + (S.person || ''); }
  // 알림은 기본 켜짐이다. 저장 값이 '0' 일 때만(사용자가 종 버튼으로 끈 경우) 꺼진 것으로 보고, 없거나 '1'(0.3.9 에서 켠 사람)이면 켜진 것으로 본다.
  // 표시는 메모리(NW.mem)에도 둔다: 저장소를 못 쓰면(차단·시크릿 모드) 이번 탭에서만 유지된다. 저장에 성공하면 true.
  function notifyWanted() { var k = notifyKey(); if (k in NW.mem) return NW.mem[k]; try { return localStorage.getItem(k) !== '0'; } catch (x) { return true; } }
  function notifyRemember(on) { NW.mem[notifyKey()] = !!on; try { localStorage.setItem(notifyKey(), on ? '1' : '0'); return true; } catch (x) { return false; } }
  // 안내 띠의 [나중에]: 이 사람·브라우저에서 다시 띄우지 않는다(저장 불가면 이번 탭만).
  function notifyDeferred() { var k = 'baton.notify.later|' + (S.person || ''); if (k in NW.mem) return NW.mem[k]; try { return localStorage.getItem(k) === '1'; } catch (x) { return false; } }
  function notifyDefer() { var k = 'baton.notify.later|' + (S.person || ''); NW.mem[k] = true; try { localStorage.setItem(k, '1'); return true; } catch (x) { return false; } }
  // 다른 탭에서 켜거나 끄면 이 탭의 종 버튼도 맞춘다.
  window.addEventListener('storage', function (ev) {
    var lk = 'baton.notify.later|' + (S.person || '');
    if (ev.key !== null && ev.key !== notifyKey() && ev.key !== lk) return;
    delete NW.mem[notifyKey()]; delete NW.mem[lk];
    notifyPaintBtn();
  });
  // 사이트 설정·다른 탭에서 권한이 바뀌면 띠와 종 버튼을 다시 그린다(탭이 다시 보일 때·포커스를 받을 때·권한 변경 이벤트).
  function notifyRefresh() { if (S.person) notifyPaintBtn(); }
  document.addEventListener('visibilitychange', function () { if (document.visibilityState === 'visible') notifyRefresh(); });
  window.addEventListener('focus', notifyRefresh);
  try {
    if (navigator.permissions && navigator.permissions.query) {
      navigator.permissions.query({ name: 'notifications' }).then(function (st) { st.onchange = notifyRefresh; }, function () { /* 미지원: 위 두 경우로 갱신 */ });
    }
  } catch (x) { /* 무시 */ }
  function notifyPerm() { return typeof window.Notification === 'function' ? window.Notification.permission : 'unsupported'; }
  function notifyOn() { return !!S.person && notifyWanted() && notifyPerm() === 'granted'; }
  // 탭 제목: "(2) baton 콘솔". 화면이 제목을 바꿀 때는 setTitle 로 하고, 안 읽음 수는 앞에 붙였다 뗀다.
  function setTitle(t) { document.title = t; paintTitle(); }
  function paintTitle() {
    var base = document.title.replace(/^\(\d+\+?\) /, '');
    var n = S.person ? NW.unread : 0;
    document.title = (n > 0 ? '(' + (n > 99 ? '99+' : n) + ') ' : '') + base;
  }
  function notifyPaintBtn() {
    bannerEnsure();
    var b = NW.btn;
    if (!b || !b.isConnected) return;
    var on = notifyOn();
    NW.shown = on;
    b.classList.toggle('is-on', on);
    // 켜짐은 종, 꺼짐은 빗금 친 종으로 상태를 모양만으로도 알 수 있게 한다.
    var ic = b.querySelector('svg');
    if (ic) b.replaceChild(svg(on ? 'bell' : 'belloff'), ic);
    b.setAttribute('aria-label', on ? '알림 끄기' : '알림 켜기');
    b.title = on ? '새 메시지 알림 끄기' : '새 메시지 알림 켜기';
  }
  function watchStop() {
    clearTimeout(NW.t); NW.t = null;
    if (NW.vis) { document.removeEventListener('visibilitychange', NW.vis); NW.vis = null; }
    NW.key = ''; NW.busy = false; NW.fails = 0; NW.seen = null; NW.silent = false; NW.unread = 0; NW.roomsOff = false; S.roomUnread = 0;
    // 띄워 둔 알림을 거둔다(공용 PC 에 보낸 사람·제목이 남지 않게).
    NW.open.forEach(function (o) { try { o.n.close(); } catch (x) { /* 무시 */ } });
    NW.open = [];
    paintTitle();
    bannerEnsure();
  }
  // 로그인한 사람·로그인 세대가 같으면 아무것도 하지 않는다(화면을 그릴 때마다 불러도 된다).
  function watchEnsure() {
    if (!S.person) { watchStop(); return; }
    var key = S.person + '|' + (S.lgen || 0);
    if (NW.key === key) return;
    watchStop();
    NW.leaving = false;
    NW.key = key;
    NW.vis = function () {
      if (NW.key !== key) return;
      clearTimeout(NW.t); NW.t = null;
      if (document.visibilityState === 'visible') { NW.fails = 0; watchTick(key); } else watchSched(key);
    };
    document.addEventListener('visibilitychange', NW.vis);
    watchTick(key);
  }
  function watchAlive(key) { return NW.key === key && !!S.person && key === S.person + '|' + (S.lgen || 0); }
  function watchSched(key) {
    clearTimeout(NW.t); NW.t = null;
    if (!watchAlive(key)) return;
    var base = document.visibilityState === 'visible' ? NW_VIS_MS : NW_HID_MS;
    NW.t = setTimeout(function () { watchTick(key); }, Math.min(NW_MAX_MS, base * Math.pow(2, NW.fails)));
  }
  // 매 주기 받은 메시지 목록 한 번만 읽는다. /changes 는 팀 세션 상태 때문에 거의 매번 바뀌어 거르는 효과가 없다.
  function watchTick(key) {
    clearTimeout(NW.t); NW.t = null;
    if (!watchAlive(key) || NW.busy) return;
    NW.busy = true;
    roomsBadgePoll();
    api('GET', '/mine?box=in&limit=' + NW_LIST).then(function (r) {
      if (!watchAlive(key)) return false;
      watchApply((r && r.messages) || []);
      return true;
    }).then(function (ok) {
      if (NW.key !== key) return; // 옛 세대의 응답은 지금 감시의 상태를 건드리지 않는다
      NW.busy = false;
      if (!watchAlive(key)) return;
      NW.fails = ok === false ? NW.fails : 0;
      watchSched(key);
    }, function () {
      if (NW.key !== key) return;
      NW.busy = false;
      if (!watchAlive(key)) return;
      NW.fails = Math.min(NW.fails + 1, 3);
      watchSched(key);
    });
  }
  // 메시지를 열어 읽음이 찍혔을 때 등: 다음 주기를 기다리지 않고 바로 다시 센다.
  function watchRefresh() { if (NW.key && !NW.busy) watchTick(NW.key); }
  function msgIdInView(id, tid) {
    var t = /^#\/t\/([^/?]+)/.exec(location.hash);
    if (t && tid) { try { return decodeURIComponent(t[1]) === tid; } catch (x) { return false; } }
    var m = /^#\/(?:team|mine\/[a-z]+)\/(.+)$/.exec(location.hash);
    if (!m) return false;
    try { return decodeURIComponent(m[1]) === id; } catch (x) { return false; }
  }
  // 알림·제목 숫자의 대상: 내 콘솔 수신함(<나>.console) 앞으로 온, 내가 보내지 않은 안 읽은 메시지. Claude 세션이 받은 것은 세지 않는다.
  function consoleUnread(m) {
    if (fromInfo(m).person === S.person) return false;
    var cn = S.person + '.console';
    return (Array.isArray(m.recipients) ? m.recipients : []).some(function (r) {
      return r.session === cn && !r.read_at && !r.acked_at && r.state !== 'expired' && r.state !== 'rejected';
    });
  }
  function watchApply(list) {
    var un = 0, fresh = [];
    list.forEach(function (m) {
      if (!m || !m.id) return;
      var unread = consoleUnread(m);
      if (unread) un++;
      var known = NW.seen && NW.seen.indexOf(m.id) >= 0;
      if (NW.seen && !known && unread) fresh.push(m);
    });
    var first = !NW.seen, silent = NW.silent;
    NW.silent = false;
    if (first) NW.seen = [];
    // 목록은 최신순이다. 이미 본 것(처음·켠 직후 포함)은 다시 알리지 않도록 이번에 읽은 전부를 기억한다.
    list.forEach(function (m) { if (m && m.id && NW.seen.indexOf(m.id) < 0) NW.seen.push(m.id); });
    if (NW.seen.length > NW_SEEN_MAX) NW.seen = NW.seen.slice(NW.seen.length - NW_SEEN_MAX);
    if (un !== NW.unread) { NW.unread = un; paintTitle(); }
    if (first || silent || !fresh.length || !notifyOn()) return;
    // 지금 보고 있는 메시지는 알리지 않는다(탭이 보일 때만).
    if (document.visibilityState === 'visible') fresh = fresh.filter(function (m) { return !msgIdInView(m.id, m.thread_id); });
    if (fresh.length) notifyShow(fresh);
  }
  // 수열에서 증가하는 가장 긴 부분을 고른다(-1 은 제외). 반환: 각 위치를 남길지 여부. O(n²), n 은 화면에 불러온 줄 수다.
  function lisKeep(a) {
    var n = a.length, len = new Array(n), prev = new Array(n), best = -1, bi = -1, k, j;
    for (k = 0; k < n; k++) {
      len[k] = 0; prev[k] = -1;
      if (a[k] < 0) continue;
      len[k] = 1;
      for (j = 0; j < k; j++) if (a[j] >= 0 && a[j] < a[k] && len[j] + 1 > len[k]) { len[k] = len[j] + 1; prev[k] = j; }
      if (len[k] > best) { best = len[k]; bi = k; }
    }
    var keep = new Array(n);
    for (k = 0; k < n; k++) keep[k] = false;
    while (bi >= 0) { keep[bi] = true; bi = prev[bi]; }
    return keep;
  }
  // 첨부 칩: 이름(글자로만)·크기·내려받기 링크. 내려받기는 같은 출처의 GET 이고 <a download> 로 연다. 지워진 첨부는 링크 없이 '만료'로 보인다.
  function fmtBytes(n) {
    n = Number(n) || 0;
    if (n < 1024) return n + ' B';
    if (n < 1048576) return (n / 1024).toFixed(n < 10240 ? 1 : 0) + ' KB';
    if (n < 1073741824) return (n / 1048576).toFixed(n < 10485760 ? 1 : 0) + ' MB';
    return (n / 1073741824).toFixed(n < 10737418240 ? 2 : 1) + ' GB';
  }
  // 대용량 태그 문구: 만료 시각이 응답에 있으면 날짜(월/일)까지 보여 주고, 없으면 '대용량' 만 둔다.
  function largeTagText(exp) {
    var d = exp ? new Date(exp) : null;
    if (!d || isNaN(d.getTime())) return '대용량';
    return '대용량 · ' + (d.getMonth() + 1) + '/' + d.getDate() + ' 까지';
  }
  function attachChips(list) {
    if (!Array.isArray(list) || !list.length) return null;
    var ul = h('ul', { class: 'bt-atts', 'aria-label': '첨부 파일' });
    list.forEach(function (a) {
      if (!a || !a.id) return;
      var name = String(a.name || '(이름 없음)'), size = fmtBytes(a.size);
      var meta = h('small', { text: a.expired ? '만료' : size });
      var kids = [h('b', { text: name }), meta];
      if (a.class === 'large' && !a.expired) kids.push(h('span', { class: 'bt-att-tag', text: largeTagText(a.expires_at) }));
      var chip = a.expired
        ? h('span', { class: 'bt-att is-expired', 'aria-disabled': 'true', title: '보존 기간이 지나 내용이 지워졌습니다' }, kids)
        : h('a', { class: 'bt-att', href: '/console/api/attachments/' + pathId(a.id), download: name, title: name + ' 내려받기', 'aria-label': name + ' 내려받기 (' + size + ')' }, kids);
      ul.appendChild(h('li', null, chip));
    });
    return ul.firstChild ? ul : null;
  }
  function clip(t, n) { t = String(t == null ? '' : t); return t.length > n ? t.slice(0, n - 1) + '…' : t; }
  function notifyShow(msgs) {
    var one = msgs.length === 1, opt, title, go2;
    if (one) {
      var m = msgs[0], fi = fromInfo(m);
      title = '새 메시지 · ' + (fi.session || fi.person || '시스템');
      opt = { body: clip(m.subject || '(제목 없음)', 120), tag: 'baton-msg-' + m.id };
      go2 = m.room ? '#/r/' + pathId(m.room) : '#/mine/in/' + pathId(m.id);
    } else {
      title = '새 메시지 ' + msgs.length + '건';
      var lines = msgs.slice(0, 3).map(function (m) { var fi = fromInfo(m); return clip((fi.session || fi.person || '시스템') + ': ' + (m.subject || '(제목 없음)'), 80); });
      if (msgs.length > 3) lines.push('외 ' + (msgs.length - 3) + '건');
      opt = { body: lines.join('\n'), tag: 'baton-batch-' + msgs.map(function (m) { return m.id; }).join('+').slice(0, 120) };
      go2 = '#/mine/in';
    }
    try {
      var n = new window.Notification(title, opt), owner = S.person;
      NW.open.push({ n: n });
      n.onclick = function () {
        try { window.focus(); } catch (x) { /* 무시 */ }
        try { n.close(); } catch (x) { /* 무시 */ }
        NW.open = NW.open.filter(function (o) { return o.n !== n; });
        if (owner === S.person) notifyGo(go2); // 다른 사람으로 바뀐 뒤에는 포커스만 준다
      };
    } catch (x) {
      if (!NW.warned) { NW.warned = true; toast('이 브라우저에서는 알림을 띄울 수 없습니다.', 'warn'); }
    }
  }
  // 알림을 누르면 콘솔 화면으로 간다. 구조 안내·초대·재설정 같은 단독 화면에서는 같은 페이지 안에서 콘솔 경로로 옮긴다.
  function notifyGo(hash) {
    if (!S.person) return;
    if (S.secretLive) { toast('표시 중인 토큰·링크를 확인한 뒤 이동하세요. 지금 이동하면 다시 볼 수 없습니다.', 'warn'); return; }
    if (CUR === 'console') { go(hash); return; }
    closeDialog();
    history.pushState(null, '', CONSOLE_ROOT + hash);
    lastSwitch = Date.now();
    returnConsole();
  }
  function notifyAsk() {
    return new Promise(function (resolve) {
      var r;
      try { r = window.Notification.requestPermission(resolve); } catch (x) { resolve('denied'); return; }
      if (r && typeof r.then === 'function') r.then(resolve, function () { resolve('denied'); });
    });
  }
  // 안내 띠: 권한을 아직 묻지 않았고(default) 사용자가 끄지도 미루지도 않았을 때만, 상단 바 아래에 한 번 띄운다.
  // 권한 창은 띠의 [알림 켜기] 클릭 안에서만 띄운다(자동으로 부르지 않는다). 차단·미지원·비보안 맥락에서는 띄우지 않는다.
  // 띠는 스크롤되는 본문 쪽이 아니라 상단 바 바로 뒤에 두어, 화면이 바뀌어도 그대로이고 구조 안내처럼 상단 바가 없는 화면에서는 치운다.
  function bannerEnsure() {
    if (NW.bar && NW.bar.parentNode) NW.bar.parentNode.removeChild(NW.bar);
    NW.bar = null;
    if (NW.leaving || !S.person || TOP.hidden || CUR !== 'console') return;
    if (!window.isSecureContext || notifyPerm() !== 'default' || !notifyWanted() || notifyDeferred()) return;
    var ask = btn('알림 켜기', 'go sm', notifyEnable);
    var later = btn('나중에', 'ghost sm', function () {
      var saved = notifyDefer();
      bannerEnsure();
      if (!saved) toast('이 브라우저에서는 설정을 저장할 수 없어 이번 탭에서만 다시 띄우지 않습니다.');
    });
    NW.bar = h('div', { class: 'bt-nbar', role: 'region', 'aria-label': '알림 안내' }, h('div', { class: 'bt-nbar__in' }, [
      svg('bell'),
      h('p', { text: '새 메시지를 브라우저 알림으로 받으려면 알림을 켜세요. 탭이 가려져 있어도 알려 드립니다.' }),
      h('div', { class: 'bt-acts' }, [ask, later])
    ]));
    TOP.parentNode.insertBefore(NW.bar, TOP.nextSibling);
  }
  // 상단 바 버튼. requestPermission 은 반드시 이 클릭 안에서 부른다.
  function notifyToggle() {
    // 화면이 낡았으면(밖에서 권한이 바뀐 뒤) 누른 것으로 치지 않고 지금 상태로 다시 그리기만 한다.
    if (NW.shown !== null && NW.shown !== notifyOn()) { notifyPaintBtn(); return; }
    if (notifyOn()) {
      notifyRemember(false); notifyPaintBtn();
      toast('알림을 껐습니다.');
      return;
    }
    notifyEnable();
  }
  // 켜기 전용(안내 띠 버튼): 이미 켜져 있으면 끄지 않고 다시 그리기만 한다.
  function notifyEnable() {
    if (notifyOn()) { notifyPaintBtn(); return; }
    if (!window.isSecureContext) { toast('브라우저 알림은 https 주소(또는 localhost)에서만 켤 수 있습니다.', 'warn'); return; }
    if (notifyPerm() === 'unsupported') { toast('이 브라우저는 알림을 지원하지 않습니다.', 'warn'); return; }
    if (notifyPerm() === 'denied') { toast('이 사이트의 알림이 브라우저에서 차단되어 있습니다. 주소창의 사이트 설정에서 알림을 허용한 뒤 다시 켜세요.', 'warn'); return; }
    var who = S.person, gen = S.lgen || 0;
    notifyAsk().then(function (p) {
      if (!S.person || S.person !== who || gen !== (S.lgen || 0)) return; // 권한 창이 떠 있는 동안 로그아웃·다시 로그인했다
      if (p !== 'granted') {
        toast(p === 'denied' ? '알림이 차단되었습니다. 주소창의 사이트 설정에서 허용으로 바꾼 뒤 다시 켜세요.' : '알림 권한을 받지 못했습니다. 다시 켜면 권한을 다시 묻습니다.', 'warn');
        notifyPaintBtn();
        return;
      }
      var saved = notifyRemember(true); NW.silent = true; NW.seen = null; NW.warned = false;
      notifyPaintBtn();
      toast('알림을 켰습니다. 이 탭이 열려 있는 동안 내 콘솔 수신함에 새 메시지가 오면 알려 드립니다.' + (saved ? '' : ' 이 브라우저에서는 설정을 저장할 수 없어 이번 탭에서만 유지됩니다.'), saved ? null : 'warn');
      // 켠 시점의 받은 메시지는 기준으로만 삼는다(알리지 않음).
      if (NW.key && !NW.busy) watchTick(NW.key);
    });
  }

  // ---- 상단 바 ------------------------------------------------------------
  // active: 강조할 탭(team|mine|admin|account), filt: 'team'|'mine'|null — 사람 선택·검색창 표시
  function roomTab(b) {
    b.appendChild(h('span', { class: 'bt-tabn', hidden: true, 'aria-live': 'polite' }));
    return b;
  }
  function renderTop(active, filt) {
    clear(TOP);
    S.psel = null;
    NW.btn = null;
    watchEnsure();
    if (!S.person && !S.adm) { TOP.hidden = true; return; }
    TOP.hidden = false;
    var brand = h('button', { type: 'button', class: 'bt-brand', title: '팀 현황으로', on: { click: function () { go('#/team'); } } },
      [logo(), h('b', { text: 'baton' }), h('small', { text: '콘솔' })]);
    var tools = [];
    if (S.person && filt === 'team') {
      var psel = h('select', { id: 'pf', class: 'bt-select', 'aria-label': '사람 선택', on: { change: function () { S.f.person = psel.value; if (S.split) S.split.reload(); } } });
      S.psel = psel;
      fillPeople();
      tools.push(psel);
    }
    if (S.person && filt) {
      var timer = null;
      var q = h('input', { type: 'search', id: 'qf', class: 'bt-input', placeholder: filt === 'mine' ? '참여자·세션·제목 검색' : '세션 이름 검색', autocomplete: 'off', 'aria-label': filt === 'mine' ? '참여자·세션·제목 검색' : '세션 이름 검색', maxlength: 64,
        on: { input: function () { clearTimeout(timer); timer = setTimeout(apply, 300); }, keydown: function (ev) { if (ev.key === 'Enter') { clearTimeout(timer); apply(); } } } });
      q.value = S.f.q;
      tools.push(h('span', { class: 'bt-search' }, [svg('search'), q]));
    }
    function apply() { S.f.q = q.value.trim(); if (S.split) S.split.reload(); }
    function tab(label, hash, key) {
      return h('button', { type: 'button', class: 'bt-tab', text: label, 'aria-current': active === key ? 'page' : null, on: { click: function () { go(hash); } } });
    }
    var tabs = [];
    if (S.person) tabs.push(tab('팀 현황', '#/team', 'team'), tab('내 메시지', '#/mine/all', 'mine'), roomTab(tab('방', '#/rooms', 'rooms')));
    tabs.push(tab('관리', '#/admin', 'admin'));
    if (S.person) tabs.push(tab('계정', '#/account', 'account'));
    // 바 버튼은 처음부터 아이콘만 쓰고 이름은 aria-label·title 로 준다(관리 칩이 붙어도 글자가 세로로 꺾이지 않는다).
    var me = h('div', { class: 'bt-me' }, [
      S.person ? h('span', { class: 'bt-who', title: S.person + ' 님으로 로그인' }, [avatar(S.person, 'sm'), h('span', { class: 'uid', text: S.person })]) : null,
      S.adm ? h('span', { class: 'bt-who is-adm', title: '관리 세션: ' + S.adm.id }, [avatar(S.adm.id, 'sm'), h('span', { class: 'uid', text: S.adm.id }), h('span', { class: 'bt-adm', text: '관리' })]) : null,
      S.adm ? iconBtn('shield', '관리 종료', doAdminLogout) : null,
      S.person ? (NW.btn = iconBtn('belloff', '알림 켜기', notifyToggle)) : null,
      guideLink('bt-btn is-icon', svg('book'), { 'aria-label': '구조 안내', title: '구조 안내' }),
      releasesLink('bt-btn is-icon', svg('flag'), { 'aria-label': '릴리스 노트', title: '릴리스 노트' }, true),
      S.person ? iconBtn('logout', '로그아웃', doLogout) : null
    ]);
    add(TOP, [
      h('div', { class: 'bt-bar__in' }, [brand, h('nav', { class: 'bt-tabs', 'aria-label': '주 메뉴' }, tabs), tools.length ? h('div', { class: 'bt-tools' }, tools) : null, me]),
      h('div', { class: 'bt-strip', 'aria-hidden': 'true' })
    ]);
    notifyPaintBtn();
    paintRoomBadge();
  }
  function fillPeople() {
    var sel = S.psel;
    if (!sel) return;
    clear(sel);
    sel.appendChild(h('option', { value: '', text: '전체 팀원' }));
    (S.people || []).forEach(function (id) { sel.appendChild(h('option', { value: id, text: id })); });
    sel.value = S.f.person;
    if (sel.value !== S.f.person) sel.value = '';
    if (S.people === null) {
      S.people = [];
      api('GET', '/team/summary?days=30').then(function (d) {
        var rows = (d && (d.people || d.persons)) || [];
        S.people = rows.map(function (r) { return r.person; }).filter(Boolean);
        if (S.psel === sel) fillPeople();
      }, function () { S.people = null; });
    }
  }
  function doLogout() {
    S.lgen = (S.lgen || 0) + 1; pollStop(); NW.leaving = true; watchStop(); closeDialog();
    api('POST', '/logout', {}, { noauth: true }).then(done, done);
    function done() { draftClearAll(); S.person = null; S.csrf = null; S.people = null; watchStop(); location.hash = ''; showLogin('로그아웃했습니다.', true); }
  }
  // 관리 세션만 끝낸다(개인 로그인은 유지).
  function doAdminLogout() {
    api('POST', '/admin/logout', {}, { noauth: true }).then(done, done);
    function done() {
      S.adm = null;
      if (S.person) go('#/team'); else { location.hash = ''; showLogin('관리를 종료했습니다.', true); }
    }
  }

  // ---- 비밀번호 입력 도우미 ------------------------------------------------
  // 규칙: 10~128 바이트(UTF-8), 아이디를 포함하지 않음(대소문자 무시). 서버가 최종 판단한다.
  function pwProblem(id, pw, pw2) {
    var n = new TextEncoder().encode(pw).length;
    if (n < 10 || n > 128) return '비밀번호는 10자 이상 128바이트 이하여야 합니다.';
    if (id && pw.toLowerCase().indexOf(id.toLowerCase()) >= 0) return '비밀번호에 아이디를 포함하지 않게 하세요.';
    if (pw2 !== undefined && pw !== pw2) return '새 비밀번호와 확인이 같지 않습니다.';
    return '';
  }
  // 플러그인 토큰 칸: 비밀번호 칸이 아니므로 브라우저·관리자 앱의 저장 대상에서 빼고, 화면에서만 가린다.
  var SECRET = { class: 'mono secret', 'data-lpignore': 'true', 'data-1p-ignore': 'true', 'data-form-type': 'other', autocapitalize: 'off', autocorrect: 'off' };
  function field(id, label, type, ac, extra) {
    var o = { type: type, id: id, autocomplete: ac, spellcheck: 'false' }, cl = ['bt-input'];
    if (extra) Object.keys(extra).forEach(function (k) {
      if (k !== 'class') { o[k] = extra[k]; return; }
      String(extra[k]).split(' ').forEach(function (t) { if (t === 'mono') cl.push('is-mono'); else if (t === 'secret') cl.push('secret'); else if (t === 'pair-code') cl.push('bt-pair__code'); });
    });
    o['class'] = cl.join(' ');
    var input = h('input', o);
    return { input: input, nodes: [h('div', { class: 'bt-field' }, [h('label', { for: id, text: label }), input])] };
  }

  // 아이디 칸: 모바일 키보드의 자동 대문자·자동 고침을 끄고, 입력하는 대로 소문자·앞뒤 공백 제거로 맞춘다.
  var ID_ATTRS = { autocapitalize: 'none', autocorrect: 'off', spellcheck: 'false', inputmode: 'text', enterkeyhint: 'next' };
  function idField(id, label, extra) {
    var o = {};
    Object.keys(ID_ATTRS).forEach(function (k) { o[k] = ID_ATTRS[k]; });
    if (extra) Object.keys(extra).forEach(function (k) { o[k] = extra[k]; });
    var f = field(id, label, 'text', 'username', o);
    f.input.addEventListener('input', function (ev) {
      if (ev.isComposing) return;
      var v = f.input.value, n = v.trim().toLowerCase();
      if (v !== n) f.input.value = n;
    });
    return f;
  }
  function idVal(f) { return f.input.value.trim().toLowerCase(); }
  // 초대·재설정 링크의 코드로 초대받은 아이디를 미리 채운다(코드는 소모되지 않는다). 성공하면 아이디 칸을 읽기 전용으로 두고
  // 다음 칸으로 포커스를 옮긴다. 코드가 무효면 바로 알려 준다. 조회 자체가 실패하면 아이디를 직접 입력하게 둔다.
  function prefillId(code, kind, f, next) {
    // 초대받은 아이디는 바꿀 수 없다: 조회가 끝날 때까지 칸을 잠그고, 채운 뒤에도 잠근 채(포커스·탭 이동 불가) 비밀번호 칸으로 넘긴다.
    // 조회 자체가 실패(네트워크 등)했을 때만 풀어서 직접 입력하게 한다.
    f.input.disabled = true;
    f.input.tabIndex = -1;
    function unlock() { f.input.disabled = false; f.input.tabIndex = 0; f.input.focus(); }
    api('POST', '/invite/peek', { code: code }, { nocsrf: true, noauth: true }).then(function (d) {
      if (!d || d.kind !== kind || !d.person) { unlock(); return; }
      f.input.value = d.person;
      f.input.classList.add('is-locked');
      next.focus();
    }, function (e) {
      if (e.code === 'invite_invalid') { if (f.input.isConnected) invalidLink(kind); return; }
      unlock();
    });
  }

  // ---- (1) 로그인 ---------------------------------------------------------
  function showLogin(msg, info) {
    S.seq++;
    renderTop();
    var f1 = idField('uid', '아이디', { required: true, maxlength: 40 });
    var f2 = field('pw', '비밀번호', 'password', 'current-password', { required: true });
    var err = h('div');
    // 계주 말: 제목 "출발선", 버튼 "출발"(출발 총). 원래 말 "로그인"은 title 로 남긴다.
    var go1 = gunBtn('출발', 'go lg block', submit, { type: 'submit', title: '로그인' });
    var form = h('form', { on: { submit: function (ev) { ev.preventDefault(); submit(); } } }, [
      f1.nodes, f2.nodes, err, go1
    ]);
    function submit() {
      var id = idVal(f1), pw = f2.input.value;
      if (!id || !pw) return;
      go1.disabled = true; clear(err);
      api('POST', '/login', { id: id, password: pw }, { nocsrf: true, noauth: true }).then(function (d) {
        f2.input.value = ''; S.lgen = (S.lgen || 0) + 1; setSession(d); startApp();
      }, function (e) { go1.disabled = false; add(err, notice(errText(e), 'err')); });
    }
    mount(authCard([
      h('h1', { text: '출발선' }),
      h('p', { text: '내 레인에 들어온 바통을 확인하세요.' }),
      msg ? notice(msg, info ? null : 'warn') : null,
      form,
      h('p', { class: 'bt-hint', text: '비밀번호를 잊었으면 관리자에게 재설정 링크를 요청하세요.' }),
      h('div', { class: 'bt-bib__foot' }, [svg('shield'), btn('관리자 로그인', 'link', function () { go('#/admin'); }), h('span', { class: 'bt-sp' }), svg('book'), guideLink('bt-link', '구조 안내'), svg('flag'), releasesLink('bt-link', '릴리스 노트', null, true)])
    ], { sub: ['팀 콘솔', 'RELAY'] }));
    f1.input.focus();
  }

  // ---- (1b) 관리자 로그인 (개인 로그인과 별개의 관리 세션) ---------------------
  function showAdminLogin(msg) {
    S.seq++;
    renderTop('admin', null);
    var f1 = idField('aid', '관리자 아이디', { required: true, maxlength: 40 });
    var f2 = field('apw', '관리자 비밀번호', 'password', 'current-password', { required: true });
    var err = h('div');
    var go1 = btn('관리 시작', 'go lg block', submit, { type: 'submit' });
    function submit() {
      var id = idVal(f1), pw = f2.input.value;
      if (!id || !pw) return;
      go1.disabled = true; clear(err);
      api('POST', '/admin/login', { id: id, password: pw }, { nocsrf: true, noauth: true }).then(function (d) {
        f2.input.value = '';
        setAdmin(d);
        showAdmin();
      }, function (e) { go1.disabled = false; add(err, notice(errText(e), 'err')); });
    }
    mount(authCard([
      h('h1', { text: '관리자 로그인' }),
      h('p', { text: '관리 화면은 개인 로그인과 별개의 관리 세션(2시간)으로 열립니다. 비밀번호는 서버 CLI 로만 정합니다.' }),
      msg ? notice(msg, 'warn') : null,
      h('form', { on: { submit: function (ev) { ev.preventDefault(); submit(); } } }, [f1.nodes, f2.nodes, err, go1]),
      h('div', { class: 'bt-bib__foot' }, btn(S.person ? '← 팀 현황으로' : '← 개인 로그인으로', 'link', function () { if (S.person) go('#/team'); else { location.hash = ''; showLogin(null); } }))
    ], { sub: ['관리', 'RELAY'] }));
    f1.input.focus();
  }

  // ---- 토큰 표시 패널 (초대·재발급 공용) -----------------------------------
  // 설치 뒤 재시작 안내(토큰 화면·사용 안내 공통). /reload-plugins 는 훅·도구를 켜지만 SessionStart 가 돌지 않고
  // 이미 떠 있는 MCP 를 다시 띄우지 않아 바이너리 설치·메시지 도구가 붙지 않는다 → 재시작이 필요하다.
  // /restart 는 Claude Code 가 대화를 유지한 채 재시작한다(macOS·Linux, 버전에 따라 없을 수 있다).
  function restartSteps() {
    return [
      gp('`/restart` 를 입력하세요. 지금 대화를 그대로 유지한 채 재시작합니다.'),
      codeBlock('/restart', '재시작 명령'),
      gp('`/restart` 가 없으면(Windows 등) `/exit` 로 종료한 뒤 `claude --continue` 로 다시 실행하세요(그래야 이 대화의 세션 등록이 유지됩니다). `/reload-plugins` 로는 메시지 도구가 켜지지 않으니 반드시 재시작하세요.'),
      gp('첫 `/restart` 에서 실행 파일을 서버에서 받아 SHA-256 으로 검증·설치하고, 바로 메시지 도구가 켜집니다. 도구가 안 보이면 `/mcp` 에서 `plugin:baton:mail` 을 재연결하세요.')
    ];
  }
  // 세션 등록(플러그인 0.3.0~): 설치만으로는 등록되지 않고, 메시지를 받을 세션에서 /baton:join 을 실행해야 한다.
  function joinSteps() {
    return [
      gp('설치만으로는 세션이 등록되지 않습니다. 메시지를 받을 Claude Code 세션 안에서 아래 명령을 한 번 실행하세요.'),
      codeBlock('/baton:join', '세션 등록 명령'),
      gp('등록한 대화는 같은 대화를 다시 열 때(`--resume`·`--continue`, `/clear`, compact, `/restart`) 자동으로 다시 등록됩니다. 새 대화는 등록되지 않으니 필요하면 다시 `/baton:join` 하세요.'),
      gp('등록을 풀려면 `/baton:leave` 를 실행합니다(이후 그 대화를 다시 열어도 등록되지 않습니다). 세션을 끝내면 서버의 등록은 끝나지만 기록은 남아, 그 대화를 다시 열면 다시 등록됩니다.')
    ];
  }
  function tokenPanel(d, afterLabel, afterFn, firstLabel, note) {
    var st = stepper([firstLabel || '토큰 발급', '토큰 복사', '플러그인 설치', '세션 등록'], 2);
    var ta = h('textarea', { class: 'bt-input is-mono bt-token', readonly: true, rows: 1, 'aria-label': '발급된 토큰', spellcheck: 'false' });
    d.token = String(d.token || '').trim(); // 복사·표시에 개행·공백이 섞이지 않게
    ta.value = d.token;
    // 한 줄에 들어가면 한 줄, 좁은 화면에서 넘치면 들어갈 만큼만 줄을 늘린다(빈 줄을 두지 않는다).
    function fitRows() {
      if (!ta.isConnected) { window.removeEventListener('resize', fitRows); return; }
      ta.rows = 1;
      for (var n = 1; n < 4 && ta.scrollHeight > ta.clientHeight + 1; n++) ta.rows = n + 1;
    }
    requestAnimationFrame(fitRows);
    window.addEventListener('resize', fitRows);
    var tip = h('div');
    function copied() { st.set(3); }
    function copy() {
      clear(tip);
      if (!d.token) { add(tip, notice('복사할 토큰이 없습니다.', 'warn')); return; }
      var p = (navigator.clipboard && navigator.clipboard.writeText) ? navigator.clipboard.writeText(d.token) : Promise.reject();
      p.then(function () { add(tip, notice('복사했습니다.')); copied(); },
        function () { ta.focus(); ta.select(); add(tip, notice('자동 복사에 실패했습니다. 선택된 토큰을 직접 복사하세요(Ctrl+C / 길게 눌러 복사).', 'warn')); });
    }
    S.secretLive = true;
    var cleanup = function () { S.secretLive = false; ta.value = ''; d.token = ''; clear(ta); };
    var inst = h('div', null, h('p', { class: 'bt-hint', text: '설치 값을 불러오는 중…' }));
    function setRow(label, hint, body) {
      return h('div', { class: 'bt-setrow' }, [h('div', { class: 'bt-setrow__l' }, [h('code', { text: label }), h('span', { text: hint })]), body]);
    }
    function fillInst(info) {
      var server = info.server_url || location.origin;
      var ca = info.ca_sha256 || d.ca_sha256 || '';
      var market = info.marketplace || MARKET_REPO, plugin = info.plugin || PLUGIN_REF;
      var tokCopy = copyBtn(function () { return d.token || ''; }, null, 'token');
      tokCopy.addEventListener('click', function () { if (d.token) copied(); });
      var caBody = ca ? [codeBlock(ca, 'ca_sha256'), h('div', { class: 'bt-fpbox' }, [
        h('strong', { text: '서버 인증서(CA) 지문 SHA-256 (4자리씩 끊어 본 모양)' }),
        fpNode(ca),
        h('p', { text: 'DM 으로 받은 값과 다르면 중단하고 관리자에게 알리세요. 이 토큰을 사용하지 마세요.' })
      ])] : [notice('이 서버는 CA 지문을 내지 않습니다. 관리자에게 값을 문의하세요.', 'warn')];
      clear(inst);
      add(inst, gsteps([
        { t: '마켓플레이스 추가', k: [gp('Claude Code 입력창에서 실행합니다.'), codeBlock('/plugin marketplace add ' + market, '마켓플레이스 추가 명령')] },
        { t: '플러그인 설치', k: [codeBlock('/plugin install ' + plugin, '설치 명령'), gp('설치 범위를 고르는 화면이 나오면 `Install for you (user scope)` 를 고르세요.')] },
        { t: '설정 3가지 입력', k: [gp('설정 화면에서 ↑/↓ 로 칸을 옮겨 값을 입력하고, 마지막에 `Save` 를 누르세요. 세 값을 넣습니다.'),
          setRow('server_url', '서버 주소', codeBlock(server, 'server_url')),
          setRow('token', '위 새 토큰 칸의 값', h('div', { class: 'bt-code' }, [h('code', { text: '(위 "새 토큰" 칸의 값)' }), tokCopy])),
          setRow('ca_sha256', ca ? '64자 hex 전체' : '', caBody)] },
        { t: 'Claude Code 재시작', k: restartSteps() },
        { t: '메시지 받을 세션 등록', k: joinSteps() },
        { t: '연결 확인', k: [codeBlock('/baton:doctor', '진단 명령'), gp('모든 항목이 통과하면 준비 끝입니다.')] }
      ]));
    }
    fetch('/console/api/info', { cache: 'no-store', credentials: 'same-origin' }).then(function (r) {
      if (!r.ok) throw new Error('info');
      return r.json();
    }).then(fillInst, function () { fillInst({}); });
    var node = h('div', { class: 'bt-tokenpanel' }, [
      st.node,
      notice('이 토큰은 지금 한 번만 표시됩니다. 이 화면을 떠나면 다시 볼 수 없습니다.', 'warn'),
      h('h3', { text: '새 토큰' }),
      ta,
      h('div', { class: 'bt-acts' }, [btn('복사', 'go', copy), btn('전체 선택', 'ghost', function () { ta.focus(); ta.select(); })]),
      tip,
      h('h3', { text: 'Claude Code 에 플러그인 설치하기' }),
      h('p', { text: (note || '아래 순서대로 하세요. 이전 토큰과 그 토큰으로 등록한 Claude 세션은 모두 무효가 되었습니다.') + ' 각 칸의 복사 버튼으로 값을 그대로 가져올 수 있습니다.' }),
      gp('PC 가 여러 대면 PC 마다 토큰을 추가로 발급해 쓰세요(계정 화면). 이미 설치한 PC 는 설치 단계를 건너뛰고, Claude Code 에서 `/baton:token` 으로 토큰만 바꾸면 됩니다. 안내대로 터미널에서 입력하고, 토큰을 Claude 대화에 붙여 넣지 마세요.'),
      inst,
      h('div', { class: 'bt-acts is-end' }, btn(afterLabel, 'ghost', afterFn))
    ]);
    return { node: node, cleanup: cleanup };
  }

  // ---- (2) 초대 받기(가입) ------------------------------------------------
  function readCode() {
    var code = '';
    if (location.hash.length > 1) {
      try { code = decodeURIComponent(location.hash.slice(1)); } catch (x) { code = location.hash.slice(1); }
    }
    history.replaceState(null, '', location.pathname); // fragment 즉시 제거
    return code;
  }
  // 쓸 수 없는 초대·재설정 링크: 폼 대신 이유와 다음 할 일(로그인 또는 새 링크 요청)을 보여 준다.
  // 서버는 사용됨·만료·폐기를 구분해 알려 주지 않으므로(코드 추측 방지) 세 경우를 함께 안내한다.
  function invalidLink(kind) {
    var join = kind === 'join';
    mount(authCard([
      h('h1', { text: join ? '초대 받기' : '비밀번호 재설정' }),
      notice(join ? '이 초대 링크는 쓸 수 없습니다. 이미 사용했거나 만료·폐기된 링크입니다.' : '이 재설정 링크는 쓸 수 없습니다. 이미 사용했거나 만료·폐기된 링크입니다.', 'err'),
      h('p', { text: join ? '이 링크로 이미 가입했다면 아이디와 비밀번호로 로그인하세요. 가입하지 않았다면 관리자에게 새 초대 링크를 요청하세요.'
        : '이미 비밀번호를 바꿨다면 새 비밀번호로 로그인하세요. 아니라면 관리자에게 새 재설정 링크를 요청하세요.' }),
      btn('로그인', 'go lg block', function () { location.assign(CONSOLE_ROOT); })
    ], { sub: [join ? '출전 카드' : '재설정', 'RELAY'] }));
  }
  function noCode(title) {
    mount(authCard([
      h('h1', { text: title }),
      notice('초대 코드가 없습니다. 받은 링크를 그대로 다시 여세요.', 'err'),
      h('a', { class: 'bt-btn is-go is-block', href: CONSOLE_ROOT, text: '콘솔로 이동' })
    ], { sub: ['팀 콘솔', 'RELAY'] }));
  }
  function showInvite() {
    renderTop();
    var code = readCode();
    if (code) LINK = { kind: 'join', code: code }; else if (LINK.kind === 'join') code = LINK.code;
    if (!code) { noCode('초대 받기'); return; }
    var st = stepper(['가입', '토큰 복사', '플러그인 설치', '세션 등록'], 1);
    var f1 = idField('iid', '아이디', { maxlength: 40 });
    var f2 = field('ipw', '새 비밀번호 (10자 이상)', 'password', 'new-password');
    var f3 = field('ipw2', '새 비밀번호 확인', 'password', 'new-password');
    var box = h('div');
    var go1 = gunBtn('가입', 'go lg block', issue, { type: 'submit' });
    mount(authCard([
      h('h1', { text: '초대 받기' }),
      st.node,
      h('p', { text: '비밀번호를 정하면 가입이 끝나고, 플러그인에 넣을 토큰이 한 번 표시됩니다.' }),
      notice('가입하면 내 기존 토큰이 모두 폐기되고, 내 모든 PC 의 Claude 세션이 종료됩니다.', 'warn'),
      h('form', { on: { submit: function (ev) { ev.preventDefault(); issue(); } } }, [f1.nodes, f2.nodes, f3.nodes, box, go1])
    ], { intro: true, sub: ['출전 카드', 'RELAY'] }));
    prefillId(code, 'join', f1, f2.input);
    function issue() {
      clear(box);
      var id = idVal(f1), pw = f2.input.value;
      if (!id) { add(box, notice('아이디를 입력하세요.', 'err')); return; }
      var pr = pwProblem(id, pw, f3.input.value);
      if (pr) { add(box, notice(pr, 'err')); return; }
      go1.disabled = true;
      api('POST', '/invite/redeem', { code: code, id: id, password: pw }, { nocsrf: true, noauth: true }).then(function (d) {
        code = ''; LINK = { kind: '', code: '' }; f2.input.value = ''; f3.input.value = '';
        setSession(d);
        var tp = tokenPanel(d, '완료 — 콘솔 열기', function () { runCleanup(); location.assign(CONSOLE_ROOT); }, '가입');
        mount(authCard([
          h('h1', { text: (d.person || '') + ' 님, 가입이 완료되었습니다' }),
          tp.node
        ], { wide: true, sub: [(d.person || '') + ' 님', '출전 카드'] }));
        S.cleanup = tp.cleanup; // mount 가 이전 화면의 cleanup 을 먼저 돌린 뒤에 등록한다
      }, function (e) {
        if (e.code === 'invite_invalid') { code = ''; LINK = { kind: '', code: '' }; invalidLink('join'); return; }
        go1.disabled = false; add(box, notice(errText(e), 'err'));
      });
    }
  }

  // ---- (2b) 비밀번호 재설정 (/console/reset#btr_...) ------------------------
  function showReset() {
    renderTop();
    var code = readCode();
    if (code) LINK = { kind: 'reset', code: code }; else if (LINK.kind === 'reset') code = LINK.code;
    if (!code) { noCode('비밀번호 재설정'); return; }
    var f1 = idField('rid', '아이디', { maxlength: 40 });
    var f2 = field('rtok', '플러그인 토큰 (있을 때만 — 없으면 비워 두세요)', 'text', 'off', SECRET);
    var f3 = field('rpw', '새 비밀번호 (10자 이상)', 'password', 'new-password');
    var f4 = field('rpw2', '새 비밀번호 확인', 'password', 'new-password');
    var box = h('div');
    var go1 = btn('비밀번호 바꾸고 로그인', 'go lg block', submit, { type: 'submit' });
    mount(authCard([
      h('h1', { text: '비밀번호 재설정' }),
      h('p', { text: '관리자가 보낸 재설정 링크입니다. 이미 발급받은 토큰이 있다면 본인 확인을 위해 플러그인 설정의 token 값을 입력하세요(토큰은 그대로 유지됩니다). 활성 토큰이 하나도 없으면 비워 두고 진행합니다.' }),
      h('form', { on: { submit: function (ev) { ev.preventDefault(); submit(); } } }, [f1.nodes, f2.nodes, f3.nodes, f4.nodes, box, go1])
    ], { top: true, sub: ['비밀번호', '재설정'] }));
    prefillId(code, 'reset', f1, f2.input);
    function submit() {
      clear(box);
      var id = idVal(f1), tk0 = f2.input.value.trim(), pw = f3.input.value;
      if (!id) { add(box, notice('아이디를 입력하세요.', 'err')); return; }
      var pr = pwProblem(id, pw, f4.input.value);
      if (pr) { add(box, notice(pr, 'err')); return; }
      go1.disabled = true;
      api('POST', '/invite/reset', tk0 ? { code: code, id: id, token: tk0, password: pw } : { code: code, id: id, password: pw }, { nocsrf: true, noauth: true }).then(function (d) {
        code = ''; LINK = { kind: '', code: '' }; f2.input.value = ''; f3.input.value = ''; f4.input.value = '';
        setSession(d);
        mount(authCard([
          h('h1', { text: '비밀번호를 바꿨습니다' }),
          notice('이제 새 비밀번호로 로그인됩니다. 다른 브라우저의 콘솔 세션은 종료되었습니다.'),
          tk0 ? null : notice('활성 토큰이 없어 링크만으로 재설정했으므로, 보안상 24시간 동안은 새 토큰을 발급할 수 없습니다. 그 뒤 계정 화면의 "이 PC용 토큰 추가 발급"으로 받으세요.', 'warn'),
          btn('콘솔 열기', 'go lg block', function () { location.assign(CONSOLE_ROOT); })
        ], { sub: ['비밀번호', '재설정'] }));
      }, function (e) {
        if (e.code === 'invite_invalid') { code = ''; LINK = { kind: '', code: '' }; invalidLink('reset'); return; }
        go1.disabled = false; add(box, notice(errText(e), 'err'));
      });
    }
  }

  // ---- (3) 팀 현황·내 메시지: 왼쪽 목록 + 오른쪽 상세 ----------------------------
  // key: 'team' | 'in' | 'out'
  function showSplit(key, selId, selThreadId) {
    var group = key === 'team' ? 'team' : 'mine';
    if (S.f.group !== group) S.f = { group: group, state: '', q: '', person: '' };
    renderTop(group, group);
    S.seq++;
    var tk = S.seq;
    var items = {};   // 상세로 연 메시지 id → 봉투(또는 Message)
    var rows = {};    // thread_id → li
    var sel = '';
    var lseq = 0, dseq = 0, next = null, auto = 0, lastDay = '';
    var order = [];   // 목록에 있는 thread_id(위가 최신)
    var loading = false, pendingRefresh = false, rseq = 0;
    var shownSig = '', curForm = null;
    var splitEl = null;
    var selTid = '', wantTid = selThreadId || '', thr = null; // 오른쪽 칸에 열린 스레드

    function live() { return tk === S.seq; }

    // KPI 카드: 누르면 같은 상태의 칩 필터가 걸린다(확인 기다림은 서버 필터가 없어 누를 수 없다).
    var kpiBox = h('div', { class: 'bt-score', role: 'group', 'aria-label': '오늘 요약' });
    // [키, 계주 말, 설명 줄(원래 말 포함), 칩 필터, 글리프, 원래 말(title)]
    var KPI = [
      ['sent_today', '넘긴 바통', '최근 24시간 보낸 메시지', '', 'baton', '보낸 메시지'],
      ['pending', '출발 대기', '대기 중 — 아직 전달되지 않음', 'pending', 'blocks', '대기 중'],
      ['awaiting_ack', '인계 대기', '확인 기다림 — 확인 요청 후 대기', null, 'tape', '확인 기다림'],
      ['expired', '시간 초과', '만료 — 유효 시간이 지남', 'expired', 'watch', '만료'],
      ['rejected', '실격', '거부 — 세션 정리로 전달 못 함', 'rejected', 'flag', '거부']
    ];
    var kpi = {};
    KPI.forEach(function (c) {
      var num = h('b', { text: '-' });
      num.className = 'bt-score__n';
      var inner = [h('span', { class: 'bt-score__l' }, [glyph(c[4]), c[1]]), num, h('span', { class: 'bt-score__h', text: c[2] })];
      var el = c[3] === null
        ? h('div', { class: 'bt-score__cell', title: c[5] }, inner)
        : h('button', { type: 'button', class: 'bt-score__cell', title: c[3] ? c[5] + ' 메시지만 보기' : '필터 해제', on: { click: function () { S.f.state = c[3]; paintChips(); reload(); } } }, inner);
      kpi[c[0]] = { el: el, num: num, v: c[3], tone: c[0] === 'expired' ? 'is-warn' : (c[0] === 'rejected' ? 'is-bad' : '') };
      kpiBox.appendChild(el);
    });
    // poll=true(폴링이 촉발)면 최대 30초에 한 번만 받고, 남은 시간 뒤에 한 번 마저 받는다.
    var kpiAt = 0, kpiTimer = null, rbusy = false, started = false, afterLoad = null, want = selId || '';
    // 무거운 요청은 사람당 동시 1건이라, 타이머로 촉발된 KPI 도 목록 로드·갱신이 끝난 뒤에만 보낸다.
    function armKpi(ms) {
      kpiTimer = setTimeout(function () {
        kpiTimer = null;
        if (!live() || !S.person) return;
        if (loading || rbusy) { armKpi(1000); return; }
        loadKpi(true);
      }, ms);
    }
    function loadKpi(poll) {
      if (poll) {
        var wait = 30000 - (Date.now() - kpiAt);
        if (wait > 0) {
          if (!kpiTimer) armKpi(wait + 50);
          return Promise.resolve();
        }
      }
      kpiAt = Date.now();
      return api('GET', '/team/kpi?days=1').then(function (d) {
        if (!live()) return;
        KPI.forEach(function (c) {
          var k = kpi[c[0]];
          var has = d && d[c[0]] !== undefined;
          k.num.textContent = has ? String(d[c[0]]) : '-';
          k.el.className = 'bt-score__cell' + (k.tone && has && d[c[0]] > 0 ? ' ' + k.tone : '');
        });
        paintChips();
      }, function () {});
    }

    // 접속된 세션: 등록된 live 세션(이름은 메시지를 보낼 때 받는 사람으로 쓰므로 복사 버튼을 둔다). 변경 커서가 바뀔 때 함께 갱신한다.
    var sessCount = h('span', { class: 'bt-cnt', text: '' });
    var sessBody = h('div');
    var sessBox = h('details', { class: 'bt-sessbox', open: true }, [
      h('summary', null, [h('h2', { text: '접속된 세션' }), sessCount, h('span', { class: 'bt-sp' }), h('span', { class: 'bt-hint', text: '메시지를 보낼 때 받는 사람에 이 이름을 씁니다' })]),
      sessBody
    ]);
    var sessRows = null;
    function paintSess() {
      if (!sessRows) return;
      var sig = JSON.stringify(sessRows);
      if (sig === paintSess.sig) { tickAgo(sessBody); return; }
      paintSess.sig = sig;
      sessCount.textContent = sessRows.length + '개';
      clear(sessBody);
      add(sessBody, sessTable(sessRows, { group: true, empty: sessEmpty('메시지를 받을 Claude Code 세션에서') }));
    }
    // 실패하면 거부된다: refresh 는 이 결과를 체인에 넣어 실패 시 변경 커서를 확정하지 않는다. 그 밖의 호출은 loadSessQuiet.
    function loadSess() {
      return api('GET', '/team/sessions').then(function (d) {
        if (!live()) return;
        sessRows = (d && d.sessions) || [];
        paintSess();
      });
    }
    function loadSessQuiet() { loadSess().then(null, function () {}); }
    var agoTimer = setInterval(function () { if (!live()) { clearInterval(agoTimer); return; } tickAgo(sessBody); }, 20000);

    // 상태 칩 (+ 내 메시지는 받은/보낸 전환)
    var chipBtns = [];
    var chips = h('div', { class: 'bt-toolbar' });
    if (group === 'mine') {
      // 받은 메시지 / 넘긴 바통: 계주 말은 화면 글자, 원래 말(받은 메시지 / 보낸 메시지)은 title(보이는 글자와 접근 이름을 맞추려 aria-label 은 쓰지 않는다).
      var seg = h('div', { class: 'bt-seg', role: 'group', 'aria-label': '메시지함' });
      [['all', '전체', '내가 받은·보낸 대화 모두'], ['in', '받은 바통', '받은 메시지'], ['out', '넘긴 바통', '보낸 메시지']].forEach(function (b) {
        seg.appendChild(h('button', { type: 'button', text: b[1], title: b[2], 'aria-pressed': key === b[0] ? 'true' : 'false', on: { click: function () { if (key !== b[0]) go('#/mine/' + b[0]); } } }));
      });
      chips.appendChild(seg);
    }
    var cwrap = h('div', { class: 'bt-chips', role: 'group', 'aria-label': '상태 필터' });
    CHIPS.forEach(function (c) {
      var b = h('button', { type: 'button', class: 'bt-chip', text: c[1], title: c[2] || null, 'aria-pressed': 'false', on: { click: function () { S.f.state = c[0]; paintChips(); reload(); } } });
      b.setAttribute('data-v', c[0]);
      chipBtns.push(b); cwrap.appendChild(b);
    });
    chips.appendChild(cwrap);
    function paintChips() {
      chipBtns.forEach(function (b) { b.setAttribute('aria-pressed', b.getAttribute('data-v') === S.f.state ? 'true' : 'false'); });
      KPI.forEach(function (c) {
        var k = kpi[c[0]];
        if (c[3]) k.el.setAttribute('aria-pressed', S.f.state === c[3] ? 'true' : 'false');
      });
    }
    paintChips();

    // 목록
    var ul = h('ul', { class: 'bt-mail' });
    var holder = h('div');
    var more = btn('더 보기', 'ghost more', function () { load(); });
    more.hidden = true;
    var listBox = h('div', { class: 'bt-list' }, [holder, more]);
    var det = h('div', { class: 'bt-det', 'aria-live': 'polite' });

    // ---- 목록: 한 줄 = 대화(스레드) 하나. 서버가 스레드 요약(건수·안 읽음·마지막 글)을 준다(GET /mine/threads, /team/threads). ----
    var th = {};      // thread_id → 스레드 요약
    function matchThread(t) {
      var st = S.f.state, q = S.f.q.toLowerCase();
      var l = t.last || {};
      if (st && l.state !== st) return false; // 상태 칩은 마지막 글의 상태로 거른다
      if (key !== 'team' && q && ((t.participants || []).join(' ') + ' ' + ((l.from && l.from.session) || '') + ' ' + (t.subject || '') + ' ' + (l.preview || '')).toLowerCase().indexOf(q) < 0) return false;
      return true;
    }
    function peopleLabel(a) { return a.length > 3 ? a.slice(0, 3).join(', ') + ' 외 ' + (a.length - 3) + '명' : a.join(', '); }
    function rowSig(t) {
      var l = t.last || {};
      return [t.thread_id, t.count, t.unread, t.frozen ? 1 : 0, t.subject, (t.participants || []).join(','), l.id, l.seq, l.state, l.kind, l.ack_required ? 1 : 0, l.preview].join('|');
    }
    function fillRow(li, t) {
      clear(li);
      var l = t.last || {};
      var unread = (t.unread || 0) > 0;
      var ppl = Array.isArray(t.participants) ? t.participants : [];
      var pv;
      if (typeof l.preview === 'string') pv = fromLabel(l) + ': ' + (mdPlain(l.preview, 90) || (l.preview.trim() ? '(서식만 있는 글)' : '(본문 없음)')); 
      else pv = fromLabel(l) + ' · (본문 없음)';
      var cur = (selTid && selTid === t.thread_id) || (sel && ((items[sel] && items[sel].thread_id === t.thread_id) || l.id === sel));
      var b = h('button', { type: 'button', class: 'bt-mail__row' + (unread ? ' is-unread' : ''), 'aria-current': cur ? 'true' : null, 'data-tid': t.thread_id, on: { click: function () {
        if (window.matchMedia && window.matchMedia('(max-width: 860px)').matches) { S.back = location.hash; go('#/t/' + pathId(t.thread_id)); } // 좁은 화면은 전체 화면
        else if (thr && selTid === t.thread_id) thr.refetch().then(null, function () {}); // 이미 열린 스레드를 다시 누르면 새로 받는다
        else go((key === 'team' ? '#/team/t/' : '#/mine/' + key + '/t/') + pathId(t.thread_id)); // 넓은 화면은 목록 오른쪽 칸
      } } }, [
        avatar(fromInfo(l).person),
        h('div', null, [
          h('div', { class: 'bt-mail__l1' }, [
            h('span', { class: 'bt-mail__who' }, [peopleLabel(ppl) || fromLabel(l), unread ? h('span', { class: 'bt-sr', text: ' (안 읽음 ' + t.unread + '건)' }) : null]),
            h('span', { class: 'bt-mail__t', title: fmtTime(l.created_at), text: hhmm(l.created_at) })
          ]),
          h('div', { class: 'bt-mail__subj', text: t.subject || '(제목 없음)' }),
          h('div', { class: 'bt-mail__pv', text: pv }),
          h('div', { class: 'bt-mail__l3' }, [
            h('span', { class: 'bt-cntb', title: '이 대화의 메시지 수', text: '메시지 ' + t.count }),
            unread ? h('span', { class: 'bt-tabn is-row', title: '안 읽은 메시지 ' + t.unread + '건', text: String(t.unread) }) : null,
            l.kind && l.kind !== 'mail' ? kindBadge(l.kind) : null,
            l.ack_required ? h('span', { class: 'bt-kind is-ask', text: '확인요청' }) : null,
            t.frozen ? h('span', { class: 'bt-kind', title: 'AI 끼리 이어진 건수가 상한에 도달해 멈춘 대화', text: '동결' }) : null,
            l.state ? badge(l.state) : null
          ])
        ])
      ]);
      li.appendChild(b);
    }
    function paintSel() {
      var st = selTid || (sel && items[sel] ? items[sel].thread_id : '');
      Object.keys(rows).forEach(function (tid) {
        var b = rows[tid].firstChild, t = th[tid];
        var cur = (!!st && tid === st) || (!!sel && !!t && !!t.last && t.last.id === sel);
        if (b) { if (cur) b.setAttribute('aria-current', 'true'); else b.removeAttribute('aria-current'); }
      });
    }
    function reload() {
      lseq++; next = null; auto = 0; lastDay = '';
      var keepSel = sel ? items[sel] : null; // 선택한 메시지의 본문·상태는 상세 갱신을 위해 남긴다
      items = {}; th = {}; rows = {}; order = []; clear(ul); clear(holder);
      if (keepSel) items[sel] = keepSel;
      add(holder, skelList(6));
      more.hidden = true;
      load();
    }
    // 스레드 목록은 사람당 동시 1건이라(초과 429) 겹치면 잠깐 뒤 다시 보낸다(최대 3번).
    function fetchPage(before) {
      var q = '?limit=50' + (before ? '&before=' + encodeURIComponent(before) : '');
      var path;
      if (key === 'team') {
        if (S.f.q) q += '&q=' + encodeURIComponent(S.f.q);
        if (S.f.person) q += '&person=' + encodeURIComponent(S.f.person);
        path = '/team/threads' + q;
      } else path = '/mine/threads' + q + '&box=' + key;
      function go1(n) {
        return api('GET', path).then(null, function (e) {
          if (e && e.status === 429 && n < 3 && live()) return new Promise(function (ok) { setTimeout(ok, 700 * (n + 1)); }).then(function () { return live() ? go1(n + 1) : Promise.reject(e); });
          throw e;
        });
      }
      return go1(0);
    }
    function load() {
      var my = lseq;
      loading = true;
      more.disabled = true;
      fetchPage(next).then(function (d) {
        if (my !== lseq || !live()) return;
        loading = false;
        (d && d.threads || []).forEach(function (t) {
          var tid = t.thread_id;
          if (!tid || rows[tid] || !matchThread(t)) return;
          th[tid] = t;
          order.push(tid);
          var dk = dayKey(t.last.created_at);
          if (dk !== lastDay) { lastDay = dk; ul.appendChild(h('li', { class: 'bt-mail__day', text: dayLabel(t.last.created_at) })); }
          var li = h('li');
          rows[tid] = li;
          fillRow(li, t);
          ul.appendChild(li);
        });
        next = d && d.next_before ? d.next_before : null;
        more.hidden = !next; more.disabled = false;
        // 상태 칩·검색은 클라이언트에서 적용하므로 비어 보이면 몇 쪽 더 가져온다.
        if (!ul.firstChild && next && !S.f.q && ++auto < 10) { load(); return; }
        clear(holder);
        if (ul.firstChild) holder.appendChild(ul);
        else holder.appendChild(emptyState('조건에 맞는 대화가 없습니다', next ? '불러온 대화에는 없습니다. [더 보기] 로 이전 대화를 더 찾거나 필터·검색어를 바꿔 보세요.' : '상태 필터나 검색어를 바꿔 보세요.'));
        paintSel();
        runAfter();
        if (pendingRefresh) { pendingRefresh = false; refresh().then(null, function () {}); }
      }, function (e) {
        if (my !== lseq || !live()) return;
        loading = false;
        more.disabled = false;
        clear(holder);
        add(holder, h('div', { class: 'bt-padded' }, notice(errText(e), 'err')));
        runAfter();
      });
    }
    function runAfter() { var f = afterLoad; afterLoad = null; if (f) f(); }

    // ---- 자동 갱신: 변경이 있을 때만 호출된다. 입력 중인 답장칸·필터·검색어·스크롤·포커스는 건드리지 않는다. ----
    function refillKeep(li, t) {
      var had = li.contains(document.activeElement);
      fillRow(li, t);
      if (had && li.firstChild) li.firstChild.focus();
    }
    function refresh() {
      var sp = key === 'team' ? loadSess() : Promise.resolve();
      if (loading) { sp.then(null, function () {}); pendingRefresh = true; return Promise.resolve(false); }
      var my = lseq, rs = ++rseq;
      var fState = S.f.state, fQ = S.f.q, fPerson = S.f.person;
      rbusy = true;
      // 사람당 동시 요청이 1건이라 목록 → 상세 → KPI 를 차례로 보낸다. 목록이 실패하면 거부되어 커서가 확정되지 않는다.
      var main = fetchPage(null).then(function (d) {
        if (my !== lseq || rs !== rseq || !live() || loading) return false;
        if (fState !== S.f.state || fQ !== S.f.q || fPerson !== S.f.person) return false; // 그 사이 필터가 바뀌면 reload 가 처리한다
        mergeFresh((d && d.threads) || [], d && d.next_before ? d.next_before : null);
        return refreshDetail().then(refreshThread).then(function () { return loadKpi(true); }).then(function () { return true; });
      }).then(function (r) { rbusy = false; return r; }, function (e) { rbusy = false; throw e; });
      return Promise.all([sp, main]).then(function (a) { return a[1]; });
    }
    function mergeFresh(list, nextBefore) {
      list = list.filter(function (t) { return t && t.thread_id && matchThread(t); });
      var low = nextBefore || 0;
      var fresh = {};
      list.forEach(function (t) { fresh[t.thread_id] = true; });
      var keep = order.filter(function (id) { return !fresh[id] && th[id] && rows[id] && th[id].last.seq < low; });
      var newOrder = list.map(function (t) { return t.thread_id; }).concat(keep);
      var added = [];
      list.forEach(function (t) { if (!rows[t.thread_id]) added.push(t.thread_id); });
      var removed = order.filter(function (id) { return newOrder.indexOf(id) < 0; });
      var changed = [];
      list.forEach(function (t) { var o = th[t.thread_id]; if (o && rowSig(o) !== rowSig(t)) changed.push(t.thread_id); });
      var same = newOrder.length === order.length && newOrder.every(function (id, i) { return order[i] === id; });
      if (same && !changed.length) { return; }
      // 스크롤 위치 보정용: 보이는 첫 행의 화면 위치를 기억한다.
      var anchor = null, rel = 0, top0 = listBox.scrollTop;
      if (top0 > 0) {
        var lt = listBox.getBoundingClientRect().top;
        for (var i = 0; i < order.length; i++) {
          var r0 = rows[order[i]];
          if (r0 && r0.getBoundingClientRect().bottom > lt) { anchor = order[i]; rel = r0.getBoundingClientRect().top - lt; break; }
        }
      }
      removed.forEach(function (id) { var li = rows[id]; if (li && li.parentNode) li.parentNode.removeChild(li); delete rows[id]; delete th[id]; });
      list.forEach(function (t) {
        var id = t.thread_id;
        th[id] = t;
        if (!rows[id]) { var li = h('li'); rows[id] = li; fillRow(li, t); }
        else if (changed.indexOf(id) >= 0) refillKeep(rows[id], t);
      });
      // 새 행만 끼워 넣는다(기존 행 노드는 옮기지 않아 포커스·스크롤이 유지된다). 날짜 구분선은 다시 만든다.
      Array.prototype.slice.call(ul.querySelectorAll('li.bt-mail__day')).forEach(function (el) { ul.removeChild(el); });
      // 이전 순서를 유지하는 가장 긴 부분(LIS)은 그대로 두고 나머지(새 줄·순서가 바뀐 줄)만 옮긴다.
      var oldPos = {};
      order.forEach(function (id, ix) { oldPos[id] = ix; });
      var seqs = newOrder.map(function (id) { return oldPos[id] === undefined ? -1 : oldPos[id]; });
      var stay = lisKeep(seqs);
      for (var k = newOrder.length - 1; k >= 0; k--) {
        var cur = rows[newOrder[k]];
        if (cur && (!stay[k] || cur.parentNode !== ul)) ul.insertBefore(cur, k + 1 < newOrder.length ? rows[newOrder[k + 1]] : null);
      }
      var day = '';
      newOrder.forEach(function (id) {
        if (!th[id] || !rows[id]) return;
        var dk = dayKey(th[id].last.created_at);
        if (dk !== day) { day = dk; ul.insertBefore(h('li', { class: 'bt-mail__day', text: dayLabel(th[id].last.created_at) }), rows[id]); }
      });
      lastDay = day;
      order = newOrder;
      next = keep.length ? next : nextBefore;
      more.hidden = !next;
      clear(holder);
      if (ul.firstChild) holder.appendChild(ul);
      else holder.appendChild(emptyState('조건에 맞는 대화가 없습니다', '상태 필터나 검색어를 바꿔 보세요.'));
      paintSel();
      if (anchor && rows[anchor] && rows[anchor].parentNode === ul) {
        var nrel = rows[anchor].getBoundingClientRect().top - listBox.getBoundingClientRect().top;
        listBox.scrollTop += nrel - rel;
      }
      // 새 대화·새 글은 잠깐 강조한다.
      added.concat(changed).forEach(function (id) {
        var b = rows[id] && rows[id].firstChild;
        if (!b) return;
        b.classList.add('is-fresh');
        setTimeout(function () { b.classList.remove('is-fresh'); }, 4500);
      });
    }
    function composerDirty(f) {
      if (!f) return false;
      var ta = f.querySelector('textarea'), body = f.querySelector('.bt-composer__body');
      return f.contains(document.activeElement) || !!(ta && ta.value !== '') || !!(body && !body.hidden);
    }
    // 실패는 그대로 넘겨 refresh 가 실패로 끝나게 한다(커서를 확정하지 않아 다음 주기에 다시 받는다). 403·404 는 refetch 가 true 로 처리한다.
    function refreshThread() { return thr ? thr.refetch() : Promise.resolve(); }
    function dropThread() { if (thr) { thr.destroy(); thr = null; } selTid = ''; }
    function refreshDetail() {
      var id0 = sel, my = dseq;
      if (!id0 || !items[id0]) return Promise.resolve();
      return api('GET', '/envelopes/' + pathId(id0)).then(function (v) {
        if (id0 !== sel || my !== dseq || !live() || !items[id0]) return;
        if (envSig(v) === shownSig) return;
        var merged = Object.assign({}, items[id0], v);
        items[id0] = merged;
        if (typeof merged.text === 'string') paintDetail(merged, 'ok', true);
      }, function () {});
    }

    // 상세
    // 오른쪽 칸에 스레드를 연다(카드·첨부·답장칸·읽음). 폴링은 refresh() 가 목록 다음에 refreshThread() 로 같이 갱신한다.
    function selectThread(tid, userPick) {
      dropThread();
      sel = ''; ++dseq;
      clear(det); curForm = null; shownSig = '';
      selTid = tid;
      det.setAttribute('aria-live', 'off'); // 스레드 전체가 갱신마다 읽히지 않게
      paintSel();
      if (splitEl) splitEl.classList.add('has-sel');
      thr = threadView(tid, det, { embedded: true, live: live, back: key === 'team' ? '#/team' : '#/mine/' + key });
      thr.refetch().then(null, function () {}); // 첫 로드(이후는 refresh() 가 목록 다음에 갱신)
      if (userPick && window.matchMedia && window.matchMedia('(max-width: 860px)').matches) window.scrollTo(0, 0);
    }
    function select(id, userPick) {
      dropThread();
      det.setAttribute('aria-live', 'polite');
      sel = id || '';
      paintSel();
      if (splitEl) splitEl.classList.toggle('has-sel', !!sel);
      var my = ++dseq;
      clear(det); curForm = null; shownSig = '';
      if (!sel) { add(det, h('div', { class: 'bt-det__empty' }, emptyState('메시지를 고르세요', '왼쪽 목록에서 메시지를 고르면 보낸 사람, 진행 경로, 본문이 여기에 나옵니다.', 'route'))); return; }
      var env = items[sel];
      if (env) paintDetail(env, 'loading');
      else add(det, skelDetail());
      if (userPick && window.matchMedia && window.matchMedia('(max-width: 860px)').matches) window.scrollTo(0, 0);
      var id0 = sel;
      api('GET', '/messages/' + pathId(id0)).then(function (m) {
        if (my !== dseq || !live()) return;
        items[id0] = m;
        paintSel();
        paintDetail(m, 'ok');
        loadKpi();
        watchRefresh();
      }, function (e) {
        if (my !== dseq || !live()) return;
        clear(det);
        add(det, h('div', { class: 'bt-padded' }, notice(e.status === 404 ? '메시지를 찾을 수 없습니다.' : errText(e), 'err')));
      });
    }

    function stepsOf(m) {
      var rc = Array.isArray(m.recipients) ? m.recipients : [];
      function first(f) {
        var ds = rc.map(function (r) { return toDate(r[f]); }).filter(Boolean).sort(function (a, b) { return a - b; });
        return ds.length ? ds[0] : null;
      }
      var ack = !!m.ack_required;
      var sRead = first('read_at'), sAck = first('acked_at');
      // 읽음·확인이 있으면 전달은 끝난 것이다. 전달 시각이 없으면(콘솔에서 먼저 읽은 경우 등) 읽음·확인 시각으로 대신한다.
      var sDel = first('delivered_at') || sRead || sAck;
      var viaConsole = rc.some(function (r) { return r.read_via === 'console'; });
      function per(f) {
        if (rc.length < 2) return null;
        return h('ul', { class: 'bt-per' }, rc.map(function (r) {
          var v = r[f] || (f === 'delivered_at' ? (r.read_at || r.acked_at) : null);
          return h('li', { text: (r.session || r.person || '-') + ' · ' + (toDate(v) ? fmtTime(v) : '아직') });
        }));
      }
      var steps = [
        { name: '보냄', at: toDate(m.created_at), done: true, desc: who(m.from) },
        { name: '전달', at: sDel, done: !!sDel, desc: sDel ? '세션 inbox 로 전달' : '아직 전달되지 않음', per: per('delivered_at') },
        { name: '읽음', at: sRead, done: !!sRead, desc: sRead ? (viaConsole ? '콘솔에서 읽음' : '읽음') : '아직 읽지 않음', per: per('read_at') },
        { name: '확인', at: sAck, done: !!sAck, desc: sAck ? '받음 확인' : (ack ? '확인 기다리는 중' : '확인 요청 없음'), per: ack ? per('acked_at') : null }
      ];
      if (m.state === 'expired') steps.push({ name: '만료', at: toDate(m.expires_at), done: true, bad: true, desc: '전달·확인 없이 유효 시간이 지남' });
      if (m.state === 'rejected') steps.push({ name: '거부', at: null, done: true, bad: true, desc: '세션 정리로 전달되지 못함' });
      return steps;
    }

    // 보낸 사람 → 받는 사람을 노선도로 그린다. 점·선·점이 맞닿고, 이름은 점 옆 라벨이다.
    // 받는 사람이 여럿이면 보낸 점에서 나온 줄기가 갈라져 각 받는 점으로 이어진다(줄기·가지는 같은 격자 안에서 그린다).
    function routeNode(m) {
      var f = fromInfo(m);
      var ts = toInfo(m);
      var shown = ts.slice(0, 5);
      var n = shown.length || 1;
      var kids;
      var grp = fromLabel(m) + ' 에서 ' + toLabel(m) + ' 로';
      if (ts.length < 2) {
        var t0 = shown[0] || { person: '', session: '', done: false };
        function end(person, session, to) {
          return h('div', { class: 'bt-route__end' + (to ? ' is-to' : '') }, [h('b', { title: person || '', text: person || '시스템' }), h('small', { title: session || '', text: tailOf(session, person) })]);
        }
        return h('div', { class: 'bt-route', role: 'group', 'aria-label': grp }, [end(f.person, f.session, false), h('div', { class: 'bt-route__line' + (t0.done ? '' : ' is-open') }), end(t0.person, t0.session, true)]);
      }
      // 받는 사람이 여럿이면 줄기에서 가지가 갈라진다: 도착한 가지만 트랙색.
      var lis = shown.map(function (t) {
        return h('li', { class: t.done ? 'is-on' : null }, h('div', null, [h('b', { title: t.person || '', text: t.person || '-' }), h('small', { title: t.session || '', text: tailOf(t.session, t.person) })]));
      });
      if (ts.length > shown.length) lis.push(h('li', { class: 'is-more', text: '외 ' + (ts.length - shown.length) + '곳 더' }));
      return h('div', { class: 'bt-routemap', role: 'group', 'aria-label': grp }, [
        h('div', { class: 'bt-routemap__from' }, h('div', null, [h('b', { title: f.person || '', text: f.person || '시스템' }), h('small', { title: f.session || '', text: tailOf(f.session, f.person) })])),
        h('div', { class: 'bt-routemap__trunk' }),
        h('ul', null, lis)
      ]);
    }

    function paintDetail(m, mode, soft) {
      var oldScroll = soft ? det.querySelector('.bt-det__scroll') : null;
      var st = oldScroll ? oldScroll.scrollTop : 0, fi = -1;
      if (oldScroll && oldScroll.contains(document.activeElement)) fi = Array.prototype.indexOf.call(oldScroll.querySelectorAll('button'), document.activeElement);
      shownSig = envSig(m);
      if (!soft) clear(det);
      var hop = m.thread_ai_hop !== undefined ? m.thread_ai_hop : (m.ai_hop || 0);
      var sts = stepsOf(m);
      // 구간 막대: 구간마다 허들, 지금 구간엔 허들을 넘는 주자, 끝엔 결승 테이프(확인되면 끊김). 만료·거부(5구간)는 결승 없이 막대만.
      var curI = -1;
      sts.forEach(function (s, i) { var nx = sts[i + 1]; if (s.done && (!nx || !nx.done)) curI = i; });
      var ended = m.state === 'expired' || m.state === 'rejected';
      var legItems = sts.map(function (s, i) {
        var cls = ['bt-leg'];
        if (s.done) cls.push('is-done');
        if (s.bad) cls.push('is-bad');
        if (s.done && (!sts[i + 1] || !sts[i + 1].done)) cls.push('is-cur');
        return h('li', { class: cls.join(' ') }, [
          i < sts.length - 1 ? hurdleSvg() : null,
          i === curI && !s.bad && !ended && i < 3 ? legRun('hurdle') : null,
          h('span', { class: 'bt-leg__n', text: (i + 1) + '구간' }),
          h('b', { text: s.name }),
          s.at ? h('time', { text: fmtRel(s.at) }) : null,
          h('small', { text: s.desc }), s.per || null
        ]);
      });
      if (sts.length === 4) {
        var tapeCut = sts[3].done;
        legItems.push(h('li', { class: 'bt-finish', 'aria-label': tapeCut ? '결승 — 테이프 끊김' : '결승 — 테이프 그대로' }, [tapeSvg(tapeCut, false), tapeCut ? legRun('finish', 'is-fin') : null]));
      }
      var tl = h('ol', { class: 'bt-legs' + (sts.length === 5 ? ' n5' : '') }, legItems);
      // 인계 구역: 내가 받는 쪽이고 확인 요청이 아직 안 지켜졌을 때.
      var rcs = Array.isArray(m.recipients) ? m.recipients : [];
      var mineWait = m.ack_required ? rcs.filter(function (r) { return r.person === S.person && !r.acked_at; }) : [];
      var handoff = mineWait.length && mode === 'ok' ? h('div', { class: 'bt-handoff' }, [
        h('span', { class: 'bt-zone', 'aria-hidden': 'true' }),
        h('p', null, [h('b', { text: '인계 구역' }), ' — ' + (mineWait[0].session || S.person) + (mineWait.length > 1 ? ' 외 ' + (mineWait.length - 1) + '곳' : '') + (mineWait.length > 1 ? '이' : iga(mineWait[0].session || S.person)) + ' 바통을 받을 차례입니다.'])
      ]) : null;
      var f = fromInfo(m);
      var kids = [
        h('div', { class: 'bt-detail__top' }, [
          btn('목록', 'back ghost sm', function () { go(key === 'team' ? '#/team' : '#/mine/' + key); }),
          kindBadge(m.kind), badge(m.state),
          m.ack_required ? h('span', { class: 'bt-kind is-ask', text: '확인요청' }) : null
        ]),
        h('h3', { text: m.subject || '(제목 없음)' }),
        routeNode(m),
        h('p', { class: 'bt-meta' }, [
          h('time', { title: fmtTime(m.created_at), text: fmtRel(m.created_at) }), ' · 스레드 ',
          m.thread_id ? h('button', { type: 'button', class: 'bt-link', title: '스레드 전체 보기', text: String(m.thread_id).slice(-6), on: { click: function () { S.back = location.hash; go('#/t/' + pathId(m.thread_id)); } } }) : '-',
          ' · AI 연속 ' + hop + '건' + (m.thread_frozen ? ' (동결)' : '')
        ]),
        h('h4', { class: 'bt-sec' }, [h('span', { text: '진행 경로' }), passScene(m)]),
        tl,
        handoff,
        h('h4', { class: 'bt-sec', text: '본문' })
      ];
      var composer = null;
      if (mode === 'ok') {
        var hasBody = typeof m.text === 'string' && m.text !== '';
        var bodyEl = h('div', { class: 'bt-letter__body' });
        var rawBtn = hasBody ? h('button', { type: 'button', class: 'bt-btn is-sm', 'aria-pressed': 'false', title: '서식을 벗긴 원문 보기(복사하기 쉽습니다)', on: { click: function () { S.mdRaw = S.mdRaw || {}; S.mdRaw[m.id] = !S.mdRaw[m.id]; paintBody(); } } }) : null;
        function paintBody() {
          clear(bodyEl);
          if (!hasBody) { bodyEl.textContent = '(본문 없음)'; return; }
          var raw = !!(S.mdRaw && S.mdRaw[m.id]);
          add(bodyEl, raw ? h('pre', { class: 'bt-md__raw', text: m.text }) : mdRender(m.text));
          rawBtn.textContent = raw ? '서식 보기' : '원문';
          rawBtn.setAttribute('aria-pressed', raw ? 'true' : 'false');
        }
        paintBody();
        kids.push(h('article', { class: 'bt-letter' }, [
          h('div', { class: 'bt-strip is-baton', 'aria-hidden': 'true' }),
          h('div', { class: 'bt-letter__h' }, [avatar(f.person), h('span', { class: 'bt-letter__from' }, [h('b', { text: fromLabel(m) }), ' · ' + fmtRel(m.created_at)]), rawBtn, recordChip(m)]),
          h('div', { class: 'bt-zone', 'aria-hidden': 'true' }),
          bodyEl,
          attachChips(m.attachments)
        ]));
        composer = (soft && composerDirty(curForm)) ? curForm : replyBox(m); // 답장 작성 중이면 그 영역은 갱신을 보류한다
      } else {
        kids.push(h('div', { class: 'bt-letter is-locked' }, h('span', { text: '본문 불러오는 중…' })));
      }
      var scroll = h('div', { class: 'bt-det__scroll bt-detail' }, kids);
      if (soft && oldScroll) {
        det.replaceChild(scroll, oldScroll);
        if (composer !== curForm) {
          if (curForm && curForm.parentNode === det) det.removeChild(curForm);
          if (composer) det.appendChild(composer);
        }
        scroll.scrollTop = st;
        if (fi >= 0) { var bs = scroll.querySelectorAll('button'); if (bs[fi]) bs[fi].focus(); }
      } else {
        clear(det);
        add(det, [scroll, composer]);
      }
      curForm = composer;
    }

    function replyBox(m) {
      var rc = Array.isArray(m.recipients) ? m.recipients : [];
      var mineUnacked = m.ack_required && rc.some(function (r) { return r.person === S.person && !r.acked_at; });
      var isRecipient = rc.some(function (r) { return r.person === S.person; });
      if (!isRecipient) return null; // 답장·확인은 받는 사람에게만
      var isSystem = m.kind === 'system' || !(m.from && (typeof m.from === 'string' || m.from.person));
      var msg = h('div');
      var ackBtn = null;
      if (mineUnacked) {
        ackBtn = btn('받음 확인', 'ghost', function () {
          ackBtn.disabled = true; clear(msg);
          api('POST', '/messages/' + pathId(m.id) + '/ack', {}).then(function () { loadKpi(); watchRefresh(); if (sel === m.id) select(m.id); }, // 그 사이 다른 칸을 열었으면 덮지 않는다

            function (e) { ackBtn.disabled = false; add(msg, notice(errText(e), 'err')); });
        });
        ackBtn.textContent = '';
        add(ackBtn, [glyph('tapecut'), '받음 확인']); // 끊어진 테이프
      }
      if (isSystem) return ackBtn ? h('div', { class: 'bt-composer is-form' }, [h('div', { class: 'bt-composer__bar' }, [h('span', { class: 'bt-hint', text: '시스템 메시지에는 답장할 수 없습니다.' }), h('span', { class: 'bt-sp' }), ackBtn]), msg]) : null;
      var enc = new TextEncoder();
      var ta = h('textarea', { id: 'reply', class: 'bt-input', 'aria-label': '답장 내용', placeholder: fromInfo(m).person + ' 님에게 답장 쓰기…', rows: 3 });
      var ackReq = h('input', { type: 'checkbox', id: 'rack' });
      var send = gunBtn('답장 보내기', 'go', doSend, { type: 'submit' });
      var left = h('span', { class: 'bt-count' });
      function bytesLeft() {
        return replyLeft(left, ta.value, enc);
      }
      // 답장 초안: 세션이 만료돼도 잃지 않게 탭 저장소에 보관한다(사람 id·메시지별 키, 저장소가 막혀 있어도 동작).
      var dkey = DRAFT_PREFIX + S.person + '|' + m.id;
      ta.addEventListener('input', function () { bytesLeft(); draftSave(dkey, ta.value); });
      ta.addEventListener('keydown', function (ev) { if ((ev.ctrlKey || ev.metaKey) && ev.key === 'Enter') { ev.preventDefault(); doSend(); } });
      var saved = draftLoad(dkey);
      if (saved && !ta.value) ta.value = saved;
      bytesLeft();
      function doSend() {
        var t = ta.value;
        if (!t.trim()) return;
        if (bytesLeft() < 0) return;
        send.disabled = true; clear(msg);
        var id0 = m.id;
        api('POST', '/messages/' + pathId(id0) + '/reply', { text: t, ack_required: ackReq.checked }).then(function (r) {
          draftSave(dkey, '');
          var nm = function (v) { return (Array.isArray(v) ? v : []).map(function (x) { return typeof x === 'string' ? x : (x && (x.person || x.name || x.id)) || ''; }).filter(Boolean).join(', '); };
          var sk = r ? nm(r.skipped) : '', en = r ? nm(r.ended) : '';
          if (sk) toast('퇴사·비활성 수신자 ' + (r.skipped.length) + '명은 제외하고 보냈습니다: ' + sk, 'warn');
          if (en) toast('종료된 세션(' + en + ') 앞으로 보냈습니다. 이어받는 대화가 받습니다.', 'warn');
          reload(); loadKpi(); if (sel === id0) select(id0); // 그 사이 다른 칸을 열었으면 덮지 않는다
        }, function (e) { send.disabled = false; add(msg, notice(errText(e), 'err')); });
      }
      // 기본은 한 줄로 접어 두어 진행 경로를 가리지 않는다. 누르면 펼치고 입력칸에 포커스를 준다.
      var open = h('button', { type: 'button', class: 'bt-composer__open', 'aria-expanded': 'false', 'aria-controls': 'cm-body' }, [h('span', { text: '답장 쓰기' }), h('span', { text: fromInfo(m).person + ' 님에게' })]);
      var fold = btn('접기', 'ghost sm', function () { setOpen(false); });
      var foot = h('div', { class: 'bt-composer__f' }, [
        h('label', { class: 'bt-check', for: 'rack' }, [ackReq, '확인 요청']),
        h('span', { class: 'bt-sp' }),
        send
      ]);
      var body = h('div', { class: 'bt-composer__body', id: 'cm-body' }, [
        h('div', { class: 'bt-composer__h' }, [h('label', { for: 'reply', text: '답장' }), left, h('span', { class: 'bt-sp' }), fold]),
        ta,
        foot
      ]);
      var bar = h('div', { class: 'bt-composer__bar' }, [open, ackBtn]);
      var form = h('form', { class: 'bt-composer is-form', on: { submit: function (ev) { ev.preventDefault(); doSend(); } } }, [bar, body, msg]);
      // 펼치면 받음 확인 버튼은 아래 줄(보내기 옆)로, 접으면 위 줄로 돌아간다.
      function placeAck(v) { if (!ackBtn) return; if (v) foot.insertBefore(ackBtn, send); else bar.appendChild(ackBtn); }
      function setOpen(v) {
        body.hidden = !v; open.hidden = v;
        form.classList.toggle('is-open', v);
        placeAck(v);
        open.setAttribute('aria-expanded', v ? 'true' : 'false');
        if (v) ta.focus(); else open.focus();
      }
      body.hidden = true;
      open.addEventListener('click', function () { setOpen(true); });
      if (saved) { body.hidden = false; open.hidden = true; form.classList.add('is-open'); placeAck(true); open.setAttribute('aria-expanded', 'true'); add(msg, notice('저장해 둔 답장 초안을 불러왔습니다.', 'warn')); }
      return form;
    }

    var banner = S.banner ? notice(S.banner, 'warn') : null;
    S.banner = null;
    splitEl = h('div', { class: 'bt-split' }, [h('div', { class: 'bt-pane bt-listpane' }, listBox), h('div', { class: 'bt-pane bt-detpane' }, det)]);
    mount(h('div', { class: 'bt-page is-team' }, [
      h('div', { class: 'bt-ph' }, [h('h1', { text: key === 'team' ? '팀 현황' : '내 메시지' }), h('p', { text: key === 'team' ? '팀 레인에서 오간 대화, 한 줄이 대화 하나' : '내가 주고받은 대화, 한 줄이 대화 하나' })]),
      banner, kpiBox, key === 'team' ? sessBox : null, chips,
      splitEl,
      h('p', { class: 'bt-hint is-note', text: '모든 팀원은 보낸·받은 세션, 종류, 제목, 시각, 전달 상태를 볼 수 있고, 본문과 첨부도 모든 팀원이 볼 수 있습니다(답장·확인은 주고받은 사람만 할 수 있습니다). 콘솔 답장은 사람이 직접 쓴 것으로 기록되어 AI 연속 건수를 0으로 되돌립니다.' })
    ]));
    S.cleanup = function () { dropThread(); };
    S.split = { key: key, reload: reload, dirty: function () { return composerDirty(curForm) || !!(thr && thr.dirty()); }, select: function (id, tid) {
      want = id || ''; wantTid = tid || '';
      if (!started) splitEl.classList.toggle('has-sel', !!(want || wantTid));
      if (wantTid) { if (started && wantTid !== selTid) selectThread(wantTid, true); return; }
      if (selTid || id !== sel || (!started && !id)) select(id, true);
    } };
    // 기준 커서를 먼저 받고 나서 데이터를 받는다(그 사이의 변경을 놓치지 않게).
    add(holder, skelList(6));
    if (selId || selThreadId) { splitEl.classList.add('has-sel'); add(det, skelDetail()); } else select('');
    pollStart(tk, refresh, function () {
      if (!live()) return;
      started = true;
      if (key === 'team') loadSessQuiet();
      // 목록 로드가 끝난 뒤에 선택·KPI 를 받는다(무거운 요청 동시 1건). 그 사이 라우트가 바뀌었으면 현재 라우트(want) 기준.
      afterLoad = function () {
        if (!live()) return;
        if (wantTid) { if (wantTid !== selTid) selectThread(wantTid); loadKpi(); } // 스레드 열기
        else if (want !== sel || selTid) select(want); // select 는 성공하면 KPI 도 받는다
        else loadKpi();
      };
      reload();
    });
  }

  // ---- (4) 스레드 ---------------------------------------------------------
  // 스레드 본체: host 안에 카드 목록·첨부 칩·답장칸을 만든다. 전체 화면(#/t/<tid>)과 목록 오른쪽 칸(embedded)이 같이 쓴다.
  // o = { back: 돌아갈 해시, live: 화면이 살아 있는지, embedded: 오른쪽 칸 여부 }. 반환: { refetch, dirty, destroy }.
  function threadView(tid, host, o) {
    var back = o.back, destroyed = false;
    function live() { return !destroyed && o.live(); }
    var lastSig = '', marked = {}, target = null, picked = false, visFn = null, loaded = false, dead = false;
    var titleBox = h('div', { class: 'bt-ph' });
    var rail = h('ol', { class: 'bt-thread' });
    var compBox = h('div', { class: 'bt-tcomp' });
    var errBox = h('div', { 'aria-live': 'polite' });
    var dkey = DRAFT_PREFIX + S.person + '|thread|' + tid;
    var enc = new TextEncoder();
    var ta = h('textarea', { id: 'th-reply', class: 'bt-input', 'aria-label': '이 스레드에 답장', rows: 3, placeholder: '답장 쓰기… (Ctrl+Enter 로 보내기)' });
    var count = h('span', { class: 'bt-count' });
    var rto = h('p', { class: 'bt-rto', 'aria-live': 'polite' });
    var out = h('div', { 'aria-live': 'polite' });
    var send = gunBtn('답장 보내기', 'go', doSend, { type: 'submit' });
    var form = h('form', { class: 'bt-composer is-form is-open', on: { submit: function (ev) { ev.preventDefault(); doSend(); } } }, [
      h('div', { class: 'bt-composer__body' }, [h('div', { class: 'bt-composer__h' }, [h('label', { for: 'th-reply', id: 'th-lab', text: '답장' }), count]), rto, ta, h('div', { class: 'bt-composer__f' }, [h('span', { class: 'bt-sp' }), send])]), out
    ]);
    var noReply = h('p', { class: 'bt-hint', text: '읽기는 모두에게 열려 있지만, 답장은 이 스레드에서 메시지를 받은 사람만 할 수 있습니다.' });
    form.hidden = true; noReply.hidden = true;
    compBox.appendChild(form); compBox.appendChild(noReply);
    function bytes() {
      return replyLeft(count, ta.value, enc);
    }
    ta.addEventListener('input', function () { bytes(); draftSave(dkey, ta.value); });
    ta.addEventListener('keydown', function (ev) { if ((ev.ctrlKey || ev.metaKey) && ev.key === 'Enter') { ev.preventDefault(); doSend(); } });
    var saved = draftLoad(dkey);
    if (saved) ta.value = saved;
    bytes();
    function composerDirty2() { return ta.value !== '' || form.contains(document.activeElement); }
    function setTarget(m) {
      target = m;
      var f = fromInfo(m);
      rto.textContent = '→ ' + (f.session || f.person || '-') + ' 에게 답장' + (m.subject ? ' (' + m.subject + ')' : '');
      ta.placeholder = fromLabel(m) + ' 님에게 답장 쓰기… (Ctrl+Enter 로 보내기)';
    }
    function doSend() {
      var t = ta.value;
      if (!target || !t.trim() || bytes() < 0) return;
      var tg = target;
      send.disabled = true; clear(out);
      api('POST', '/messages/' + pathId(tg.id) + '/reply', { text: t, ack_required: false }).then(function (r) {
        send.disabled = false;
        if (draftLoad(dkey) === t) draftSave(dkey, '');
        if (!live()) return;
        if (ta.value === t) { ta.value = ''; bytes(); }
        picked = false;
        var nm = function (v) { return (Array.isArray(v) ? v : []).map(function (x) { return typeof x === 'string' ? x : (x && (x.person || x.name || x.id)) || ''; }).filter(Boolean).join(', '); };
        var sk = r ? nm(r.skipped) : '', en = r ? nm(r.ended) : '';
        if (sk) toast('퇴사·비활성 수신자는 제외하고 보냈습니다: ' + sk, 'warn');
        if (en) toast('종료된 세션(' + en + ') 앞으로 보냈습니다. 이어받는 대화가 받습니다.', 'warn');
        refetch().then(null, function () {});
        watchRefresh();
      }, function (e) { send.disabled = false; if (live()) add(out, notice(errText(e), 'err')); });
    }
    // 내가 받은(서버 기준: 내가 보내지 않았고 수신 행이 내 것인) 메시지
    function receivedByMe(m) {
      return fromInfo(m).person !== S.person && Array.isArray(m.recipients) && m.recipients.some(function (r) { return r.person === S.person; });
    }
    function unreadMine(m) { return typeof m.text === 'string' && receivedByMe(m) && isUnread(m); }
    // 답장 대상 후보: 내가 받은 가장 최근 메시지(시스템 글 제외)
    function pickTarget(msgs) {
      for (var k = msgs.length - 1; k >= 0; k--) {
        var m = msgs[k];
        var sys = m.kind === 'system' || !(m.from && (typeof m.from === 'string' || m.from.person));
        if (!sys && typeof m.text === 'string' && receivedByMe(m)) return m;
      }
      return null;
    }
    function attached() { return document.body.contains(rail); }
    // 화면에 본문을 보여 준 내 안 읽은 메시지는 스레드 단위로 한 번에 읽음으로 남긴다(POST /threads/{tid}/read). 화면에 붙어 있고 탭이 보일 때만.
    function markReads(msgs) {
      if (document.visibilityState !== 'visible' || !attached() || !loaded) return;
      var ids = msgs.filter(function (m) { return unreadMine(m) && !marked[m.id]; }).map(function (m) { return m.id; });
      if (!ids.length) return;
      ids.forEach(function (id) { marked[id] = true; });
      api('POST', '/threads/' + pathId(tid) + '/read', {}).then(function () {
        if (!live()) return;
        watchRefresh();
        refetch().then(null, function () {});
      }, function () { ids.forEach(function (id) { delete marked[id]; }); }); // 실패하면 다음 갱신에서 다시 시도한다
    }
    function render(d) {
      var msgs = Array.isArray(d) ? d : (d && d.messages) || [];
      var ppl = [];
      msgs.forEach(function (m) { peopleOf2(m).forEach(function (p) { if (ppl.indexOf(p) < 0) ppl.push(p); }); });
      clear(titleBox);
      add(titleBox, [h(o.embedded ? 'h3' : 'h1', { text: '스레드' }), h('p', { text: msgs.length + '건의 메시지가 오간 대화입니다.' })]);
      if (msgs.length) add(titleBox, h('p', { class: 'bt-thread__who', text: (msgs[0].subject || '(제목 없음)') + ' · 참여자 ' + ppl.join(', ') }));
      clear(rail);
      if (!msgs.length) rail.appendChild(emptyState('메시지가 없습니다'));
      msgs.forEach(function (m) {
        var hasText = typeof m.text === 'string';
        var acts = [btn('상세', 'ghost sm', function () { var bx = /^#\/mine\/(all|in|out)/.exec(back); go((bx ? '#/mine/' + bx[1] + '/' : '#/team/') + pathId(m.id)); })];
        var sysm = m.kind === 'system' || !(m.from && (typeof m.from === 'string' || m.from.person));
        if (hasText && !sysm && receivedByMe(m)) acts.push(btn('이 글에 답장', 'ghost sm', function () { picked = true; setTarget(m); ta.focus(); }));
        rail.appendChild(h('li', null, h('div', { class: 'bt-tcard' + (unreadMine(m) ? ' is-unread' : '') }, [
          h('div', { class: 'bt-tcard__h' }, [
            avatar(fromInfo(m).person),
            h('div', null, [
              h('b', { text: fromLabel(m) + ' → ' + toLabel(m) }),
              h('small', { text: fmtRel(m.created_at) + (m.ai_hop ? ' · hop ' + m.ai_hop : '') })
            ]),
            h('span', { class: 'bt-sp' }), kindBadge(m.kind), badge(m.state)
          ]),
          h('div', { class: 'bt-tcard__s', text: m.subject || '(제목 없음)' }),
          typeof m.text === 'string' ? h('div', { class: 'bt-tcard__b' }, mdRender(m.text)) : h('div', { class: 'bt-tcard__b is-np', text: '(본문 없음)' }),
          attachChips(m.attachments),
          h('div', { class: 'bt-acts' }, acts)
        ])));
      });
      // 답장칸은 다시 만들지 않는다(IME·포커스·선택 유지). 작성 중이거나 사람이 고른 대상이 아직 있으면 받는 사람도 그대로 둔다.
      var cand = pickTarget(msgs), keep = null;
      if (target && (picked || composerDirty2())) msgs.forEach(function (m) { if (m.id === target.id) keep = m; });
      if (keep) setTarget(keep);
      else { picked = false; if (cand) setTarget(cand); else target = null; }
      form.hidden = !target;
      noReply.hidden = !!target || !msgs.length;
      markReads(msgs);
    }
    function peopleOf2(m) { var a = [fromInfo(m).person]; toInfo(m).forEach(function (t) { a.push(t.person); }); return a.filter(Boolean); }
    var skel = skelList(3);
    function showErr(e) {
      clear(errBox);
      if (e && (e.status === 403 || e.status === 404)) {
        dead = true;
        add(errBox, notice(e.status === 403 ? '이 스레드의 참여자가 아닙니다.' : '스레드를 찾을 수 없습니다.', 'err'));
        return;
      }
      add(errBox, [notice(errText(e) + ' 잠시 뒤 자동으로 다시 시도합니다.', 'err'), btn('다시 시도', 'ghost sm', function () { refetch().then(null, function () {}); })]);
    }
    // 첫 로드가 실패해도 화면은 그대로 두고, 변경이 있거나 [다시 시도] 를 누르면 다시 받는다. 성공하면 오류를 걷고 그린다.
    function refetch() {
      if (dead) return Promise.resolve(true);
      return api('GET', '/threads/' + pathId(tid)).then(function (d2) {
        if (!live()) return false;
        if (!loaded) { loaded = true; clear(errBox); if (skel.parentNode) skel.parentNode.removeChild(skel); }
        var sg = JSON.stringify(d2);
        if (sg === lastSig) { markReads((d2 && d2.messages) || []); return true; }
        lastSig = sg;
        var y = scrollEl ? scrollEl.scrollTop : window.scrollY;
        render(d2);
        if (scrollEl) scrollEl.scrollTop = y; else window.scrollTo(0, y);
        return true;
      }, function (e) {
        if (!live()) return true;
        if (!loaded) { if (skel.parentNode) skel.parentNode.removeChild(skel); showErr(e); }
        if (e && (e.status === 403 || e.status === 404)) { dead = true; return true; } // 다시 시도해도 같으니 커서를 확정한다
        throw e;
      });
    }
    var scrollEl = null;
    var topRow = h('div', { class: 'bt-back-row' + (o.embedded ? ' bt-det__back' : '') }, btn('목록으로', 'ghost sm', function () { go(back); }));
    if (o.embedded) {
      scrollEl = h('div', { class: 'bt-det__scroll bt-detail bt-thview' }, [topRow, titleBox, errBox, skel, rail]);
      add(host, [scrollEl, compBox]);
    } else add(host, [topRow, titleBox, errBox, skel, rail, compBox]);
    visFn = function () { if (document.visibilityState === 'visible' && live()) { lastSig = ''; refetch().then(null, function () {}); } };
    document.addEventListener('visibilitychange', visFn);
    return {
      tid: tid,
      refetch: refetch,
      dirty: composerDirty2,
      destroy: function () { destroyed = true; if (visFn) { document.removeEventListener('visibilitychange', visFn); visFn = null; } }
    };
  }
  function showThread(tid) {
    var back = /^#\/(team|mine)/.test(S.back || '') ? S.back : '#/mine/all';
    S.back = null; // 이 화면에서 한 번 쓰고 비운다(다음 직접 링크·새로고침이 낡은 값을 쓰지 않게)
    renderTop(/^#\/team/.test(back) ? 'team' : 'mine', null);
    var tk = ++S.seq;
    var page = h('div', { class: 'bt-page is-thread' });
    mount(page);
    var v = threadView(tid, page, { back: back, live: function () { return tk === S.seq; }, embedded: false });
    S.cleanup = v.destroy;
    // 기준 커서를 먼저 받고 나서 스레드를 받는다.
    pollStart(tk, v.refetch, function () { v.refetch().then(null, function () {}); });
  }
  // ---- (5b) PC 연결 승인: /baton:token 이 낸 확인 코드로 그 PC 에 토큰을 내준다 ---------------------------
  // 코드는 영숫자 8자를 XXXX-XXXX 로 보여 준다: 대문자로 바꾸고 하이픈·공백 등은 버린다.
  function pairNorm(v) {
    var c = String(v || '').toUpperCase().replace(/[^A-Z0-9]/g, '').slice(0, 8);
    return c.length > 4 ? c.slice(0, 4) + '-' + c.slice(4) : c;
  }
  function pairCodeFromHash() {
    var m = /[?&]code=([^&]*)/.exec(location.hash);
    return m ? pairNorm(dec(m[1])) : '';
  }
  function pairRemain(sec) {
    if (typeof sec !== 'number' || !isFinite(sec)) return '-';
    if (sec <= 0) return '만료됨';
    var m = Math.floor(sec / 60), s = Math.floor(sec % 60);
    return m + ':' + p2(s);
  }
  function pairLeft(d) { var t = toDate(d && d.expires_at); return t ? Math.max(0, Math.round((t.getTime() - Date.now()) / 1000)) : 0; }
  function pairLabel(d) { return (d && d.label) || '(이름 없음)'; }
  function pairIp(d) { return (d && d.ip) || '-'; }
  function pairAt(d) { return d && d.created_at; }
  function pairErr(e) {
    if (e.code === 'pair_person_mismatch') return '이 연결 요청은 다른 사람 계정용입니다. 승인할 수 없습니다.';
    if (e.code === 'password_changed') return '승인하는 사이 비밀번호가 바뀌었습니다. 새 비밀번호로 다시 승인하세요.';
    if (e.code === 'invalid_request') return '확인 코드 형식이 맞지 않습니다. 8자리(예: ABCD-2345)를 확인하세요.';
    if (e.code === 'pair_not_pending') return '이미 처리 중이거나 처리된 요청입니다. 그 PC 의 Claude Code 화면을 확인하세요.';
    if (e.status === 404 || e.code === 'pair_not_found') return '없는 코드이거나 이미 만료됐습니다. 그 PC 의 Claude Code 에서 /baton:token 을 다시 실행해 새 코드를 받으세요.';
    if (e.status === 429) return '시도가 너무 많습니다. 잠시 뒤 다시 하거나 터미널 입력 방식(baton token)으로 바꿀 수 있습니다.';
    if (e.code === 'too_many_tokens' || e.status === 409) return '활성 토큰이 상한에 닿았습니다. 계정 화면에서 쓰지 않는 PC 의 토큰을 회수한 뒤 다시 승인하세요.';
    if (e.code === 'reissue_cooldown') return '지금은 새 PC 를 연결할 수 없습니다. ' + errText(e);
    return errText(e);
  }
  function showPair() {
    renderTop('account', null);
    S.seq++;
    var out = h('div', { 'aria-live': 'polite' });
    var body = h('div');
    var timer = null;
    S.cleanup = function () { if (timer) clearInterval(timer); };
    function stopTimer() { if (timer) { clearInterval(timer); timer = null; } }
    function frame(kids) {
      return h('section', { class: 'bt-ticket bt-pair' }, [
        h('div', { class: 'bt-ticket__head' }, [svg('lock'), h('div', null, [h('h2', { text: 'PC 연결' }), h('small', { text: 'Claude Code 의 /baton:token 이 보여 준 확인 코드를 승인합니다' })])]),
        h('div', { class: 'bt-ticket__body' }, kids)
      ]);
    }
    function showCodeForm(code, msg) {
      stopTimer();
      var f = field('pcode', '확인 코드', 'text', 'off', { class: 'pair-code', maxlength: 9, placeholder: 'XXXX-XXXX', autocapitalize: 'characters', autocorrect: 'off', inputmode: 'text', enterkeyhint: 'go' });
      f.input.value = code || '';
      f.input.addEventListener('input', function (ev) { if (!ev.isComposing) f.input.value = pairNorm(f.input.value); });
      var go1 = btn('조회', 'go block', submit, { type: 'submit' });
      function submit() {
        var c = pairNorm(f.input.value);
        clear(out);
        if (c.length !== 9) { add(out, notice('확인 코드 8자리를 입력하세요. 예: ABCD-2345', 'err')); return; }
        go1.disabled = true;
        lookup(c, function () { go1.disabled = false; });
      }
      clear(body);
      add(body, h('form', { on: { submit: function (ev) { ev.preventDefault(); submit(); } } }, [
        h('p', { class: 'bt-hint', text: '연결할 PC 의 Claude Code 에서 /baton:token 을 실행하면 확인 코드가 나옵니다. 코드는 몇 분만 유효합니다.' }),
        f.nodes,
        go1
      ]));
      clear(out);
      if (msg) add(out, notice(msg, 'err'));
      try { f.input.focus(); } catch (x) { /* 무시 */ }
    }
    function lookup(code, done, fromLink) {
      var body = { user_code: code };
      if (fromLink) body.from_link = true;
      api('POST', '/pair/lookup', body).then(function (d) {
        if (done) done();
        showApprove(code, d);
      }, function (e) {
        if (done) done();
        showCodeForm(code, pairErr(e));
      });
    }
    function showApprove(code, d) {
      stopTimer();
      var left = pairLeft(d);
      var mism = !!(d && d.approver_ip && d.ip && d.approver_ip !== d.ip);
      var remain = h('b', { class: 'pair-left', text: pairRemain(left) });
      var pw = field('pairpw', '현재 비밀번호 (승인 확인)', 'password', 'current-password');
      var yes = gunBtn('승인', 'go', approve, { type: 'submit' });
      var no = btn('거절', 'ghost', deny, { type: 'button' });
      var deadline = Date.now() + (left || 0) * 1000;
      timer = setInterval(function () {
        var r = Math.max(0, Math.round((deadline - Date.now()) / 1000));
        remain.textContent = pairRemain(r);
        if (r <= 0) { stopTimer(); yes.disabled = true; clear(out); add(out, notice('코드가 만료됐습니다. 그 PC 의 Claude Code 에서 /baton:token 을 다시 실행하세요.', 'err')); }
      }, 1000);
      function approve() {
        clear(out);
        if (!pw.input.value) { add(out, notice('현재 비밀번호를 입력하세요.', 'err')); try { pw.input.focus(); } catch (x) { /* 무시 */ } return; }
        yes.disabled = true; no.disabled = true;
        api('POST', '/pair/approve', { user_code: code, password: pw.input.value }).then(function () {
          stopTimer();
          showDone(true);
        }, function (e) {
          yes.disabled = false; no.disabled = false; pw.input.value = '';
          add(out, notice(e.code === 'invalid_credentials' ? '현재 비밀번호가 맞지 않습니다.' : pairErr(e), 'err'));
          if (e.status === 404) stopTimer();
        });
      }
      function deny() {
        yes.disabled = true; no.disabled = true; clear(out);
        api('POST', '/pair/deny', { user_code: code }).then(function () { stopTimer(); showDone(false); },
          function (e) { yes.disabled = false; no.disabled = false; add(out, notice(pairErr(e), 'err')); });
      }
      clear(body);
      add(body, [
        mism ? h('div', { class: 'bt-notice is-err', role: 'alert' }, [svg('alert'), h('span', { text: '다른 컴퓨터에서 온 요청입니다. 원격 개발 서버에서 Claude Code 를 쓰는 경우가 아니면 승인하지 마세요.' })]) : null,
        h('div', { class: 'bt-notice is-warn', role: 'note' }, [svg('alert'), h('span', { text: '본인이 방금 이 PC 에서 /baton:token 을 실행한 게 아니면 승인하지 마세요. 승인하면 그 PC 가 당신 이름으로 메시지를 주고받습니다.' })]),
        h('div', { class: 'bt-pair__row' }, [
          h('dl', { class: 'bt-kv' }, [
            h('dt', { text: '요청 IP' }), h('dd', { class: 'bt-pair__ip', text: pairIp(d) }),
            d && d.approver_ip ? h('dt', { text: '이 브라우저 IP' }) : null, d && d.approver_ip ? h('dd', { class: 'bt-pair__ip', text: d.approver_ip }) : null,
            h('dt', { text: '확인 코드' }), h('dd', { class: 'bt-mono-i', text: code }),
            h('dt', { text: 'PC 이름' }), h('dd', null, [pairLabel(d), h('span', { class: 'bt-hint', text: ' (PC 가 밝힌 이름, 확인된 것 아님)' })]),
            h('dt', { text: '요청 시각' }), h('dd', { text: fmtRel(pairAt(d)) })
          ]),
          h('div', { class: 'bt-clock', 'aria-label': '남은 시간' }, [glyph('watch'), remain, h('small', { text: '남은 시간' })])
        ]),
        h('p', { class: 'bt-hint', text: "Claude Code 화면에 나온 '서버가 본 이 PC 주소'와 같은지 확인하세요." }),
        h('form', { class: 'bt-stack', on: { submit: function (ev) { ev.preventDefault(); approve(); } } }, [
          pw.nodes,
          h('div', { class: 'bt-acts' }, [yes, no])
        ])
      ]);
      clear(out);
      try { pw.input.focus(); } catch (x) { /* 무시 */ }
    }
    function showDone(ok) {
      clear(body); clear(out);
      add(body, [
        notice(ok ? '연결했습니다. 그 PC 의 Claude Code 에 저장이 끝나면 /restart 하세요.' : '거절했습니다. 그 PC 에는 토큰이 나가지 않습니다.', ok ? null : 'warn'),
        h('div', { class: 'bt-acts' }, [btn('다른 코드 입력', 'ghost', function () { location.hash = '#/pair'; showCodeForm('', null); }), btn('계정으로', 'go', function () { go('#/account'); })])
      ]);
    }
    mount(h('div', { class: 'bt-page is-narrow' }, [h('div', { class: 'bt-ph' }, h('h1', { text: 'PC 연결' })), frame([body, out])]));
    S.cleanup = function () { stopTimer(); };
    var c0 = pairCodeFromHash();
    if (c0.length === 9) { add(body, h('p', { class: 'bt-hint', text: '조회 중' })); lookup(c0, null, true); } else showCodeForm(c0, null);
  }

  // ---- (5) 계정·비밀번호·토큰 재발급 --------------------------------------
  function showAccount() {
    renderTop('account', null);
    var tk = ++S.seq, lg = S.lgen || 0;
    // 확인창이 열린 사이 목록이 다시 그려져 버튼 노드가 바뀌어도, 같은 화면·같은 로그인이면 확정한 작업은 실행한다.
    function live() { return tk === S.seq && lg === (S.lgen || 0); }
    var c1 = field('pcur', '현재 비밀번호', 'password', 'current-password');
    var c2 = field('pnew', '새 비밀번호 (10자 이상)', 'password', 'new-password');
    var c3 = field('pnew2', '새 비밀번호 확인', 'password', 'new-password');
    var pout = h('div');
    var pall = h('input', { type: 'checkbox', id: 'pall', checked: true });
    var pgo = btn('비밀번호 변경', 'go', changePw, { type: 'submit' });
    function changePw() {
      clear(pout);
      if (!c1.input.value) { add(pout, notice('현재 비밀번호를 입력하세요.', 'err')); return; }
      var pr = pwProblem(S.person, c2.input.value, c3.input.value);
      if (pr) { add(pout, notice(pr, 'err')); return; }
      pgo.disabled = true;
      api('POST', '/password/change', { current: c1.input.value, new: c2.input.value, revoke_tokens: pall.checked }).then(function (r) {
        pgo.disabled = false;
        c1.input.value = ''; c2.input.value = ''; c3.input.value = '';
        var tr = r && typeof r.tokens_revoked === 'number' ? r.tokens_revoked : 0;
        toast('비밀번호를 바꿨습니다. 다른 브라우저의 콘솔 세션은 종료되었습니다.' + (pall.checked ? ' 토큰 ' + tr + '개를 회수했습니다' + (tr ? '. 쓰던 PC 에서는 /baton:token 으로 새 토큰을 넣으세요.' : '.') : ''));
        loadTokens();
      }, function (e) { pgo.disabled = false; add(pout, notice(e.code === 'invalid_credentials' ? '현재 비밀번호가 맞지 않습니다.' : errText(e), 'err')); });
    }
    var conf = h('input', { type: 'password', id: 'cf', class: 'bt-input', autocomplete: 'current-password', spellcheck: 'false', 'aria-label': '현재 비밀번호 확인' });
    var out = h('div');
    var go1 = btn('전부 회수하고 새로 발급', 'danger', reissue, { type: 'submit' });
    function reissue() {
      clear(out);
      var typed = conf.value;
      if (!typed) { add(out, notice('현재 비밀번호를 입력하세요.', 'err')); return; }
      confirmDialog({ title: '토큰 전부 회수하고 새로 발급', body: '내 모든 PC 의 토큰이 폐기되고 Claude 세션이 종료됩니다. 쓰던 PC 마다 새 토큰으로 바꿔야 합니다.', ok: '전부 회수하고 새로 발급', danger: true }).then(function (yes) {
        if (!yes || !go1.isConnected || go1.disabled) return;
        reissueGo(typed);
      });
    }
    function reissueGo(typed) {
      go1.disabled = true;
      api('POST', '/token/reissue', { password: typed }).then(function (d) {
        conf.value = '';
        setSession(d);
        var tp = tokenPanel(d, '콘솔로 돌아가기', function () { runCleanup(); go('#/team'); }, '토큰 재발급');
        mount(h('div', { class: 'bt-page is-narrow' }, [
          h('div', { class: 'bt-ph' }, h('h1', { text: '토큰 재발급 완료' })),
          h('div', { class: 'bt-card' }, tp.node)
        ]));
        S.cleanup = tp.cleanup;
      }, function (e) { go1.disabled = false; add(out, notice(e.code === 'invalid_credentials' ? '현재 비밀번호가 맞지 않습니다.' : errText(e), 'err')); });
    }
    // 내 토큰/PC: 목록·추가 발급·개별 회수. 목록의 id 는 평문 토큰이 아니라 식별자다.
    var tkBody = h('div', { 'aria-live': 'polite' }, h('p', { class: 'bt-hint', text: '불러오는 중' }));
    var tkMax = 5, tkN = 0;
    var lab = field('tklab', 'PC 이름(라벨, 선택)', 'text', 'off', { maxlength: 40, placeholder: '예: 사무실 노트북', autocapitalize: 'none' });
    var tkpw = field('tkpw', '현재 비밀번호', 'password', 'current-password');
    var addOut = h('div');
    var addGo = btn('이 PC용 토큰 추가 발급', 'go', addToken, { type: 'submit' });
    function loadTokens() {
      api('GET', '/tokens').then(function (d) {
        var list = (d && d.tokens) || [];
        tkMax = (d && d.max) || 5; tkN = list.length;
        var full = tkN >= tkMax;
        addGo.disabled = full; clear(addOut);
        if (full) add(addOut, notice('활성 토큰이 상한(' + tkMax + '개)에 닿았습니다. 쓰지 않는 PC 의 토큰을 위 목록에서 회수한 뒤 발급하세요.', 'warn'));
        clear(tkBody);
        add(tkBody, h('p', { class: 'bt-hint bt-hint-gap', text: '활성 토큰 ' + list.length + ' / ' + tkMax + '개. 토큰은 쓸 때마다 만료일이 자동으로 연장되고, 오래 쓰지 않으면 만료됩니다.' }));
        if (!list.length) { add(tkBody, h('p', { class: 'bt-hint', text: '활성 토큰이 없습니다. 아래에서 새로 발급하세요.' })); return; }
        add(tkBody, h('ul', { class: 'bt-tokens' }, list.map(function (t) {
          var rv = btn('회수', 'danger sm', function () {
            confirmDialog({ title: (t.label || t.id) + ' 토큰을 회수할까요?', body: '이 토큰을 쓰는 PC 의 Claude 세션이 끊기고 되돌릴 수 없습니다.' + (t.current ? ' 지금 이 콘솔 로그인에 묶인 토큰이라 로그아웃될 수 있습니다.' : ''), ok: '회수', danger: true }).then(function (yes) {
              if (!yes || !live()) return;
              rv.disabled = true;
              api('POST', '/tokens/revoke', { id: t.id }).then(function (r) {
                toast('토큰을 회수했습니다.' + (r && r.ended_sessions ? ' Claude 세션 ' + r.ended_sessions + '개 종료.' : ''));
                loadTokens();
              }, function (e) { rv.disabled = false; toast('회수 실패: ' + errText(e), 'err'); if (e.code === 'token_not_found') loadTokens(); });
            });
          });
          return h('li', { class: 'bt-tokrow' }, [
            h('div', { class: 'bt-tokrow__m' }, [
              h('b', { text: t.label || '(라벨 없음)' }), t.current ? pill2('이 로그인', 'route') : null,
              h('code', { text: t.id })
            ]),
            h('dl', { class: 'bt-kv' }, [
              h('dt', { text: '발급' }), h('dd', { text: fmtRel(t.issued_at) }),
              h('dt', { text: '마지막 사용' }), h('dd', { text: t.last_used_at ? fmtRel(t.last_used_at) : '사용 기록 없음' }),
              h('dt', { text: '만료' }), h('dd', { text: fmtRel(t.expires_at) })
            ].concat(t.last_ip ? [h('dt', { text: '마지막 IP' }), h('dd', { class: 'is-mono', text: t.last_ip })] : [])),
            rv
          ]);
        })));
      }, function (e) { clear(tkBody); add(tkBody, notice(errText(e), 'err')); });
    }
    function pill2(text, tone) { return h('span', { class: 'bt-pill is-' + tone, text: text }); }
    function addToken() {
      clear(addOut);
      var pw = tkpw.input.value, label = lab.input.value.trim();
      if (!pw) { add(addOut, notice('현재 비밀번호를 입력하세요.', 'err')); return; }
      addGo.disabled = true;
      var body = { password: pw };
      if (label) body.label = label;
      api('POST', '/tokens', body).then(function (d) {
        tkpw.input.value = ''; lab.input.value = '';
        var tp = tokenPanel(d, '계정으로 돌아가기', function () { runCleanup(); showAccount(); }, '토큰 발급', '새 토큰을 추가로 발급했습니다' + (d.label ? '(' + d.label + ')' : '') + '. 기존 토큰과 다른 PC 의 Claude 세션은 그대로 유지됩니다.');
        mount(h('div', { class: 'bt-page is-narrow' }, [
          h('div', { class: 'bt-ph' }, h('h1', { text: '토큰 추가 발급 완료' })),
          h('div', { class: 'bt-card' }, tp.node)
        ]));
        S.cleanup = tp.cleanup;
      }, function (e) {
        addGo.disabled = false;
        var m = e.code === 'invalid_credentials' ? '현재 비밀번호가 맞지 않습니다.'
          : e.status === 429 ? '토큰 발급 시도가 너무 많습니다(시간당 3회). 잠시 후 다시 시도하세요.'
          : errText(e);
        add(addOut, notice(m, 'err'));
        if (e.code === 'too_many_tokens') loadTokens();
      });
    }
    loadTokens();
    var sesBody = h('div', { 'aria-live': 'polite' }, h('p', { class: 'bt-hint', text: '불러오는 중' }));
    api('GET', '/team/sessions').then(function (d) {
      var mine = ((d && d.sessions) || []).filter(function (r) { return r.person === S.person; });
      clear(sesBody);
      add(sesBody, sessTable(mine, { mine: true, empty: sessEmpty('메시지를 받을 Claude Code 세션에서') }));
    }, function () { clear(sesBody); add(sesBody, h('p', { class: 'bt-hint', text: '세션 목록을 불러오지 못했습니다.' })); });
    mount(h('div', { class: 'bt-page is-narrow' }, [
      h('div', { class: 'bt-ph' }, h('h1', { text: '계정' })),
      h('div', { class: 'bt-stack' }, [
        h('section', { class: 'bt-card' }, h('div', { class: 'bt-member__h' }, [
          avatar(S.person, true),
          h('div', null, [h('b', { class: 'bt-profile__id', text: S.person || '-' }), h('small', { text: '세션 만료 ' + fmtRel(S.expires) })])
        ])),
        h('section', { class: 'bt-card is-flush' }, [h('h2', { text: '내 Claude 세션' }), sesBody]),
        h('section', { class: 'bt-card' }, [
          h('h2', { text: 'Claude 세션 등록' }),
          h('p', { class: 'bt-hint' }, [document.createTextNode('메시지를 받을 Claude Code 대화 안에서 '), h('code', { class: 'bt-mono', text: '/baton:join' }), document.createTextNode(' 으로 등록하고, '), h('code', { class: 'bt-mono', text: '/baton:leave' }), document.createTextNode(' 로 해제합니다.')])
        ]),
        h('form', { class: 'bt-card', on: { submit: function (ev) { ev.preventDefault(); changePw(); } } }, [
          h('h2', { text: '비밀번호 변경' }),
          c1.nodes,
          h('div', { class: 'bt-two-f' }, [c2.nodes, c3.nodes]),
          h('label', { class: 'bt-check', for: 'pall' }, [pall, '다른 PC 의 토큰도 모두 회수(권장)']),
          h('p', { class: 'bt-hint is-gap', text: '비밀번호가 새어 나갔을 수 있다면 켜 두세요. 회수한 PC 는 /baton:token 으로 새 토큰을 넣어야 합니다.' }), pout,
          h('div', { class: 'bt-acts' }, pgo)
        ]),
        h('section', { class: 'bt-card' }, [
          h('h2', { text: '내 토큰 / PC' }),
          tkBody,
          h('div', { class: 'bt-pairnote' }, [
            h('div', { class: 'bt-notice' }, [svg('check'), h('span', { text: '새 PC 는 Claude Code 에서 /baton:token 을 실행하면 확인 코드가 나옵니다. 그 코드를 여기서 승인하면 그 PC 가 연결됩니다.' })]),
            h('div', { class: 'bt-acts is-gap' }, btn('PC 연결 코드 입력', 'go', function () { go('#/pair'); }))
          ]),
          h('form', { class: 'bt-addrow', on: { submit: function (ev) { ev.preventDefault(); addToken(); } } }, [
            h('h3', { text: '이 PC용 토큰 추가 발급' }),
            h('p', { class: 'bt-hint', text: 'PC 가 여러 대면 PC 마다 하나씩 발급하세요. 기존 토큰은 그대로 유지됩니다. 이미 설치한 PC 는 Claude Code 에서 /baton:token 으로 새 토큰만 바꾸면 됩니다.' }),
            h('div', { class: 'bt-two-f' }, [lab.nodes, tkpw.nodes]), addOut,
            h('div', { class: 'bt-acts' }, addGo)
          ])
        ]),
        h('form', { class: 'bt-danger', on: { submit: function (ev) { ev.preventDefault(); reissue(); } } }, [
          h('div', { class: 'bt-danger__h' }, [glyph('flag'), h('span', { class: 'bt-tagline', text: '되돌릴 수 없음' })]),
          h('h2', { text: '전부 회수하고 새로 발급' }),
          notice('위험: 이 계정의 모든 토큰(다른 PC 의 것 포함)과 다른 브라우저의 콘솔 세션이 무효가 되고, 모든 PC 의 Claude 세션이 종료됩니다. 한 PC 만 바꾸려면 위의 "이 PC용 토큰 추가 발급"과 개별 회수를 쓰세요.', 'warn'),
          h('div', { class: 'bt-field' }, [h('label', { for: 'cf', text: '확인을 위해 현재 비밀번호를 입력하세요' }), conf]),
          out,
          h('div', { class: 'bt-acts' }, go1)
        ])
      ])
    ]));
  }

  // ---- (6) 관리 (admin=true 일 때만) ----------------------------------------
  // "DM 으로 보낼 문구": Slack DM 에 붙여 넣는 mrkdwn(*굵게*, > 인용, `코드`). 가입 링크와 CA 확인만 담는다.
  // 설치·설정·/baton:join 안내는 가입 뒤 화면이 맡는다. URL 은 단독 줄·코드 표기 없이 둬야 눌린다.
  // 이미 토큰이 있는 사람에게 다시 가입 초대를 보낼 때: 가입하면 기존 토큰이 전부 폐기되므로 새 토큰 교체와 재시작을 안내한다.
  function rejoinText(url, ca) {
    var lines = [
      '\u2709\uFE0F *baton 초대장을 다시 보내요*',
      '> 이미 쓰던 계정을 새로 가입하는 초대예요.',
      '',
      '\uD83D\uDC49 *24시간 안에* 아래 링크에서 가입해 주세요.',
      url,
      '',
      '\u26A0\uFE0F 가입하면 *기존 토큰이 모두 폐기*되고 Claude 세션이 끊겨요.',
      '\u2022 가입 뒤 화면의 새 토큰을, 쓰던 *모든 PC* 에서 `/baton:token` 으로 바꿔 주세요.',
      '\u2022 바꾼 뒤 `/restart` 로 재시작하세요(없으면 `/exit` 후 `claude --continue`).',
      '\u2022 비밀번호만 잊었다면 새로 가입하지 말고 재설정 링크를 요청하세요.'
    ];
    if (ca) lines.push('', '\uD83D\uDD12 가입 화면의 CA 지문이 아래와 같은지 확인해 주세요.', '`' + ca + '`');
    return lines.join('\n');
  }
  function dmText(d) {
    var url = d.invite_url || '';
    if (url.charAt(0) === '/') url = location.origin + url;
    var ca = d.ca_sha256 || '';
    if (d.active_tokens > 0) return rejoinText(url, ca);
    var lines = [
      '\u2709\uFE0F *baton 초대장이 도착했어요*',
      '> Claude Code 세션끼리 메시지를 주고받는 팀 도구예요.',
      '',
      '\uD83D\uDC49 *24시간 안에* 아래 링크에서 가입해 주세요. 설치와 연결 방법은 가입 후 화면에서 안내해요.',
      url
    ];
    if (ca) lines.push('', '\uD83D\uDD12 가입 화면의 CA 지문이 아래와 같은지 확인해 주세요.', '`' + ca + '`');
    return lines.join('\n');
  }

  // 감사 행을 사람이 읽는 문장으로. {a}=행위자 {i}=이/가 {t}=대상. 모르는 동작은 원문 그대로 보여 준다.
  var AUDIT = {
    'console.login': ['key', 'auth', '{a}{i} 콘솔에 로그인'],
    'console.login_fail': ['alert', 'bad', '콘솔 로그인 실패'],
    'console.logout': ['logout', 'auth', '{a}{i} 콘솔에서 로그아웃'],
    'console.read': ['eye', 'mail', '{a}{i} 콘솔에서 읽음'],
    'console.read_thread': ['eye', 'mail', '{a}{i} 콘솔에서 스레드를 읽음'],
    'console.rate_limited': ['alert', 'bad', '콘솔 요청 속도 제한'],
    'send': ['send', 'mail', '{a}{i} 메시지를 보냄'],
    'ack': ['check', 'mail', '{a}{i} 받음 확인'],
    'invite.create': ['ticket', 'invite', '{a}{i} {t} 초대 생성'],
    'invite.revoke': ['x', 'warn', '{a}{i} {t} 초대 폐기'],
    'invite.redeem': ['ticket', 'invite', '{t} 님이 초대 링크로 토큰 발급'],
    'invite.redeem_fail': ['alert', 'bad', '초대 링크 사용 실패'],
    'invite.rate_limited': ['alert', 'bad', '초대 요청 속도 제한'],
    'invite.dlp_revoked': ['alert', 'bad', '{t} 초대 자동 폐기(민감정보 감지)'],
    'person.add': ['userplus', 'invite', '{a}{i} {t} 팀원 추가'],
    'person.disable': ['alert', 'bad', '{a}{i} {t} 비활성화(퇴사 처리)'],
    'person.enable': ['userplus', 'invite', '{a}{i} {t} 활성화'],
    'person.admin': ['shield', 'auth', '{a}{i} {t} 관리자 권한 변경'],
    'token.issue': ['key', 'auth', '{a}{i} {t} 토큰 발급'],
    'token.reissue': ['key', 'auth', '{a}{i} 토큰 재발급'],
    'token.revoke': ['alert', 'bad', '{a}{i} {t} 토큰 전부 회수'],
    'session.register': ['dot', 'sys', '세션 등록 {t}'],
    'session.end': ['dot', 'sys', '세션 종료 {t}'],
    'session.evicted': ['dot', 'warn', '세션 정리 {t}'],
    'message.expired': ['mail', 'sys', '메시지 만료 {t}'],
    'admin.init': ['shield', 'sys', '관리자 계정 초기화'],
    'send.dlp_blocked': ['alert', 'bad', '{a}{i} 보낸 메시지가 민감정보 감지로 차단됨'],
    'reject.overflow': ['alert', 'warn', '{a} 수신함 한도 초과로 거부'],
    'dist.download': ['inbox', 'sys', '배포 파일 내려받기 {t}'],
    'auth.fail': ['alert', 'bad', '인증 실패'],
    'admin.login': ['shield', 'auth', '{a}{i} 관리자로 로그인'],
    'admin.logout': ['logout', 'auth', '{a}{i} 관리를 종료'],
    'admin.login_fail': ['alert', 'bad', '관리자 로그인 실패'],
    'admin.denied': ['alert', 'bad', '관리 권한 없는 요청이 거부됨'],
    'password.set': ['key', 'auth', '{t}의 비밀번호를 정함'],
    'password.change': ['key', 'auth', '{a}{i} 비밀번호를 바꿈'],
    'console.reauth_fail': ['alert', 'bad', '{a} 비밀번호 재확인 실패']
  };
  // 서버가 묶음 키의 구분자(NUL)를 동작 이름에 그대로 넣는 경우가 있다 → 제어 문자는 '.' 로 바꿔 보인다(깨진 글리프 방지).
  function auditAction(v) { return String(v || '').replace(/[\u0000-\u001f\u007f]+/g, '.').replace(/\.{2,}/g, '.'); }
  function auditParts(x, d) {
    var act = auditAction(x.action);
    var def = AUDIT[act];
    var a = x.actor || '', t = x.target || '';
    var tpl = def ? def[2] : '{a} ' + (act || '?') + ' {t}';
    // 같은 사유의 반복 거부는 서버가 '<동작>.suppressed' 한 줄로 묶어 기록한다
    var sup = /\.suppressed$/.exec(act);
    if (sup) {
      var base = act.slice(0, -sup[0].length), bdef = null, cut = base;
      while (cut && !(bdef = AUDIT[cut])) cut = cut.indexOf('.') < 0 ? '' : cut.slice(0, cut.lastIndexOf('.'));
      var cnt = d && typeof d.count === 'number' ? d.count : null;
      tpl = (bdef ? bdef[2] : '{a} ' + base + ' {t}') + ' — 같은 사유 ' + (cnt === null ? '여러' : cnt) + '건 묶음';
      def = bdef || { 0: 'alert', 1: 'bad' };
    }
    if (x.action === 'send' && d && d.via === 'console') tpl = '{a}{i} 콘솔에서 답장을 보냄';
    if (x.action === 'ack' && d && d.via === 'console') tpl = '{a}{i} 콘솔에서 받음 확인';
    var dv = d && typeof d === 'object' ? d.via : '';
    if (x.action === 'console.login') {
      var how = { setup: '(처음 설정)', invite: '(가입 직후)', reset: '(비밀번호 재설정 직후)' }[dv];
      if (how) tpl += ' ' + how;
    }
    if (x.action === 'invite.create' && d && d.kind === 'reset') tpl = '{a}{i} {t} 비밀번호 재설정 링크 생성';
    if (x.action === 'invite.redeem' && d && d.kind === 'reset') tpl = '{t} 님이 재설정 링크로 비밀번호를 바꿈';
    if (x.action === 'password.set') {
      var pv = { setup: '토큰으로 처음 설정', invite: '가입하며 설정', reset: '재설정 링크로 변경', cli: '서버 CLI 로 설정' }[dv];
      tpl = (t ? '{t}의 비밀번호를 정함' : '{a}{i} 비밀번호를 정함') + (pv ? '(' + pv + ')' : '');
    }
    var kids = [];
    tpl.split(/(\{[ait]\})/).forEach(function (s) {
      if (s === '{a}') kids.push(h('b', { text: a || '시스템' }));
      else if (s === '{t}') { if (t) kids.push(h('b', { text: t })); }
      else if (s === '{i}') kids.push(' ' + (a ? iga(a) : '이'));
      else if (s) kids.push(s);
    });
    return { icon: def ? def[0] : 'dot', tone: def ? def[1] : 'sys', kids: kids };
  }
  function parseDetail(v) {
    if (v === null || v === undefined || v === '') return null;
    if (typeof v === 'object') return v;
    try { return JSON.parse(v); } catch (x) { return String(v); }
  }
  function detailNode(d) {
    if (d === null) return null;
    var body;
    if (typeof d === 'object' && !Array.isArray(d)) {
      var ks = Object.keys(d);
      if (!ks.length) return null;
      body = h('dl', { class: 'bt-kv' }, ks.map(function (k) {
        var v = d[k];
        return [h('dt', { text: k }), h('dd', { text: typeof v === 'string' ? v : JSON.stringify(v) })];
      }));
    } else {
      body = h('pre', { class: 'raw', text: typeof d === 'string' ? d : JSON.stringify(d) });
    }
    return h('details', null, [h('summary', { text: '상세' }), body]);
  }

  function resetText(d, id) {
    var url = d.reset_url || '';
    if (url.charAt(0) === '/') url = location.origin + url;
    if (d.active_tokens === 0) {
      return ['baton 비밀번호 재설정 링크입니다(' + id + ').',
        '24시간 안에 아래 링크를 열고 아이디와 새 비밀번호를 입력하세요(활성 토큰이 없어 토큰 칸은 비워 둡니다): ' + url,
        '재설정 뒤 콘솔의 계정 화면에서 이 PC용 토큰을 새로 발급하세요.',
        '\u26A0\uFE0F 이 링크를 가진 사람은 계정을 차지할 수 있어요. 본인에게만 보내세요.'].join('\n');
    }
    return ['baton 비밀번호 재설정 링크입니다(' + id + ').',
      '1) 24시간 안에 아래 링크를 열고 아이디, 플러그인 설정의 token 값(본인 확인용), 새 비밀번호를 입력하세요: ' + url,
      '2) 토큰은 그대로 유지되므로 플러그인 설정은 바꾸지 않아도 됩니다.'].join('\n');
  }

  function showAdmin() {
    if (!S.adm) { showAdminLogin(); return; }
    renderTop('admin', null);
    var tk = ++S.seq;
    function live() { return tk === S.seq; }
    var tableBox = h('div');
    var resultBox = h('div');
    var revokeBox = h('div');
    var auditBox = h('div');
    var resultFor = '';
    function dropResult(id) { if (resultFor === id) { runResultCleanup(); resultFor = ''; } }

    // 결과 패널: 초대 링크는 이 화면에서 한 번만 보인다. 화면을 떠나거나 닫으면 DOM 에서 지운다.
    function showResult(d, id, title, text) {
      runResultCleanup();
      resultFor = id;
      text = text || dmText(d);
      var ta = h('textarea', { readonly: true, rows: 9, 'aria-label': 'DM 으로 보낼 문구', spellcheck: 'false' });
      ta.value = text;
      var tip = h('div');
      var head = h('h2', { tabindex: '-1', text: title });
      function copy() {
        clear(tip);
        var p = (navigator.clipboard && navigator.clipboard.writeText) ? navigator.clipboard.writeText(ta.value) : Promise.reject();
        p.then(function () { add(tip, notice('복사했습니다. DM 으로 붙여 넣어 전달하세요.')); },
          function () { ta.focus(); ta.select(); add(tip, notice('자동 복사에 실패했습니다. 선택된 문구를 직접 복사하세요(Ctrl+C).', 'warn')); });
      }
      add(resultBox, h('section', { class: 'bt-ticket' }, [
        h('div', { class: 'bt-ticket__head' }, [svg('mail'), h('div', null, [head, h('small', { text: '만료 ' + fmtRel(d.expires_at) })]), h('span', { class: 'bt-ticket__tag', 'aria-hidden': 'true', text: 'NEW' })]),
        h('div', { class: 'bt-ticket__body' }, [
          notice('이 문구는 지금 한 번만 표시됩니다. 화면을 떠나거나 닫으면 다시 볼 수 없습니다(필요하면 새로 만드세요). 만료: ' + fmtTime(d.expires_at), 'warn'),
          h('div', { class: 'bt-zone', 'aria-hidden': 'true' }),
          ta,
          h('div', { class: 'bt-acts' }, [btn('전체 복사', 'go', copy), btn('전체 선택', 'ghost', function () { ta.focus(); ta.select(); }), h('span', { class: 'bt-sp' }), btn('닫기', 'ghost', function () { runCleanup(); })]),
          tip
        ])
      ]));
      S.secretLive = true;
      S.cleanup = function () { S.secretLive = false; ta.value = ''; d.invite_url = ''; d.reset_url = ''; d.ca_sha256 = ''; clear(resultBox); };
      head.focus();
    }

    // 관리 화면에서만 붙는 안내(일반 화면의 답장·발송에는 보이지 않는다).
    function admErr(e) { return e && e.code === 'person_disabled' ? '퇴사·비활성 처리된 사람입니다. 다시 쓰려면 먼저 활성화하고 새 초대를 만드세요.' : errText(e); }
    function act(label, fn, okMsg) {
      return fn().then(function (r) { if (!live()) return r; if (okMsg) toast(okMsg); loadPeople(); return r; },
        function (e) { if (live()) toast(label + ' 실패: ' + admErr(e), 'err'); });
    }

    function inviteLabel(inv) {
      if (!inv) return ['-', ''];
      var st = inv.state || '';
      var label = INVITE_KO[st] || st;
      var when = '';
      if (st === 'pending') when = fmtTime(inv.expires_at);
      else if (st === 'used') when = fmtTime(inv.used_at);
      else if (st === 'expired') when = fmtTime(inv.expires_at);
      return [label, when === '-' ? '' : when];
    }
    function pill(text, tone) { return h('span', { class: 'bt-pill is-' + tone, text: text }); }
    function tag(text, tone) { return h('span', { class: 'bt-tag' + (tone ? ' is-' + tone : ''), text: text }); }

    function personCard(p) {
      var inv = inviteLabel(p.invite);
      var st = p.invite && p.invite.state;
      var pending = st === 'pending';
      var self = p.id === S.person || (S.adm && p.id === S.adm.id);
      var cli = p.admin === true;
      var tok = p.active_tokens === undefined ? null : p.active_tokens;
      var ses = p.live_sessions === undefined ? null : p.live_sessions;
      var off = p.disabled === true;
      var b1 = btn('초대 다시 만들기', 'ghost sm', function () {
        if (tok > 0) {
          // 가입하면 기존 토큰이 폐기되므로 먼저 묻는다. 확정 뒤에는 버튼이 아직 화면에 있고 눌리지 않은 상태인지 다시 본다.
          confirmDialog({ title: p.id + ' 님 초대를 다시 만들까요?', body: '가입하면 ' + p.id + ' 님의 모든 PC 토큰 ' + tok + '개가 폐기되고 Claude 세션이 끊깁니다. 비밀번호만 잊었다면 옆의 "비밀번호 재설정 링크"를 쓰세요. 그래도 초대를 만들까요?', ok: '초대 만들기', danger: true }).then(function (yes) {
            if (yes && live()) createInvite();
          });
          return;
        }
        createInvite();
      }, (cli || off) ? { disabled: true } : null);
      function createInvite() {
        b1.disabled = true;
        api('POST', '/admin/persons/' + pathId(p.id) + '/invite', {}).then(function (r) {
          if (!live()) return;
          showResult(r, p.id, p.id + ' 님 초대');
          loadPeople();
          resultBox.scrollIntoView({ block: 'nearest' });
        }, function (e) { b1.disabled = false; if (live()) toast('초대 만들기 실패: ' + admErr(e), 'err'); });
      }
      var b4 = btn('비밀번호 재설정 링크', 'ghost sm', function () {
        b4.disabled = true;
        api('POST', '/admin/persons/' + pathId(p.id) + '/reset', {}).then(function (r) {
          b4.disabled = false;
          if (!live()) return;
          showResult(r, p.id, p.id + ' 님 비밀번호 재설정', resetText(r, p.id));
          resultBox.scrollIntoView({ block: 'nearest' });
        }, function (e) { b4.disabled = false; if (live()) toast('재설정 링크 만들기 실패: ' + admErr(e), 'err'); });
      }, (cli || off) ? { disabled: true } : null);
      var b2 = btn('초대 폐기', 'ghost sm', function () {
        confirmDialog({ title: p.id + ' 님의 대기 중 초대를 폐기할까요?', ok: '초대 폐기' }).then(function (yes) {
          if (!yes || !live()) return;
          dropResult(p.id);
          b2.disabled = true;
          act('초대 폐기', function () { return api('POST', '/admin/persons/' + pathId(p.id) + '/invite/revoke', {}); }, p.id + ' 님의 초대를 폐기했습니다.')
            .then(function () { if (live()) b2.disabled = false; });
        });
      }, { disabled: pending && !cli ? null : true });
      var b3 = btn('토큰 전부 회수', 'danger sm', function () { openRevoke(p); }, cli ? { disabled: true } : (self ? { disabled: true, title: '본인은 계정 화면에서 재발급하세요' } : null));
      var b5 = off
        ? btn('활성화', 'ghost sm wide', cli ? function () {} : function () {
          confirmDialog({ title: p.id + ' 님을 다시 활성화할까요?', body: '토큰과 비밀번호는 복구되지 않으므로, 쓰게 하려면 가입 초대를 새로 만들어야 합니다.', ok: '활성화' }).then(function (yes) {
            if (!yes || !live()) return;
            b5.disabled = true;
            act('활성화', function () { return api('POST', '/admin/persons/' + pathId(p.id) + '/enable', {}); }, p.id + ' 님을 활성화했습니다. 다시 쓰려면 초대를 새로 만드세요.')
              .then(function () { if (live()) b5.disabled = false; });
          });
        }, cli ? { disabled: true, title: '관리자 계정은 콘솔에서 할 수 없습니다(서버 CLI 로 하세요).' } : null)
        : btn('비활성화(퇴사)', 'danger sm wide', function () { openDisable(p); }, cli ? { disabled: true, title: '관리자 계정은 콘솔에서 할 수 없습니다(서버 CLI 로 하세요).' } : (self ? { disabled: true, title: '본인은 비활성화할 수 없습니다' } : null));
      var invTone = st === 'pending' ? 'warn' : (st === 'used' ? 'ok' : 'off');
      return h('article', { class: 'bt-member' + (off ? ' is-off' : '') }, [
        h('div', { class: 'bt-member__h' }, [
          avatar(p.id, true),
          h('div', null, [h('b', { text: p.id }), h('div', { class: 'bt-tags' }, [off ? tag('비활성', 'warn') : null, self ? tag('나', 'me') : null, p.admin ? tag('관리자') : null, cli ? tag('CLI 전용') : null])])
        ]),
        h('div', { class: 'bt-pills' }, [
          pill('활성 토큰 ' + (tok === null ? '-' : tok), tok > 0 ? 'ok' : 'off'),
          pill('세션 ' + (ses === null ? '-' : ses), ses > 0 ? 'ok' : 'off'),
          pill('초대 ' + inv[0] + (inv[1] ? ' · ' + inv[1] : ''), invTone),
          p.password_set === undefined ? null : pill(p.password_set ? '비밀번호 설정됨' : '비밀번호 미설정', p.password_set ? 'ok' : 'warn')
        ]),
        h('div', { class: 'bt-member__acts' }, off ? [b5] : [b1, b4, b2, b3, b5]),
        cli ? h('p', { class: 'bt-hint', text: '관리자 계정은 콘솔에서 관리하지 않습니다(서버 CLI).' }) : null
      ]);
    }

    var allPeople = [], pfilter = '';
    function renderPeople() {
      clear(tableBox);
      if (!allPeople.length) { add(tableBox, emptyState('팀원이 없습니다', '위에서 첫 팀원을 추가하세요.')); return; }
      var nOff = allPeople.filter(function (x) { return x.disabled === true; }).length;
      if (pfilter === 'off' && !nOff) pfilter = '';
      var chips = [['', '전체 ' + allPeople.length], ['on', '활성 ' + (allPeople.length - nOff)], ['off', '비활성 ' + nOff]];
      var shown = allPeople.filter(function (x) { return pfilter === 'on' ? x.disabled !== true : pfilter === 'off' ? x.disabled === true : true; });
      if (nOff) add(tableBox, h('div', { class: 'bt-chips bt-chips-gap', role: 'group', 'aria-label': '팀원 상태 필터' }, chips.map(function (c) {
        return h('button', { type: 'button', class: 'bt-chip', 'aria-pressed': pfilter === c[0] ? 'true' : 'false', text: c[1], on: { click: function () { pfilter = c[0]; renderPeople(); } } });
      })));
      if (!shown.length) { add(tableBox, emptyState(pfilter === 'off' ? '비활성 팀원이 없습니다' : '활성 팀원이 없습니다')); return; }
      add(tableBox, h('div', { class: 'bt-members' }, shown.map(personCard)));
    }
    function openDisable(p) {
      clear(revokeBox);
      var conf = h('input', { type: 'text', id: 'dv', class: 'bt-input', autocomplete: 'off', spellcheck: 'false', 'aria-label': '비활성화 대상 id 확인' });
      var out = h('div');
      var go1 = btn('비활성화', 'danger', submit, { type: 'submit' });
      function submit() {
        clear(out);
        var typed = conf.value.trim();
        if (typed !== p.id) { add(out, notice('대상 id(' + p.id + ')를 정확히 입력하세요.', 'err')); return; }
        confirmDialog({ title: p.id + ' 님을 비활성화합니다', body: '토큰이 모두 폐기되고 Claude·콘솔 세션이 끊기며 대기 초대도 폐기됩니다. 비밀번호도 지워지므로 다시 쓰려면 새 가입 초대가 필요합니다.', ok: '비활성화', danger: true }).then(function (yes) {
          if (!yes || !go1.isConnected || go1.disabled) return;
          disableGo(typed);
        });
      }
      function disableGo(typed) {
        go1.disabled = true;
        dropResult(p.id);
        api('POST', '/admin/persons/' + pathId(p.id) + '/disable', { confirm: typed }).then(function (d) {
          if (!live()) return;
          clear(revokeBox);
          d = d || {};
          toast(p.id + ' 님을 비활성화했습니다. 토큰 ' + (d.revoked || 0) + '개 폐기, 세션 ' + (d.ended_sessions || 0) + '개 종료, 대기 초대 ' + (d.invites_revoked || 0) + '건 폐기.');
          loadPeople();
        }, function (e) { go1.disabled = false; if (live()) add(out, notice(errText(e), 'err')); });
      }
      add(revokeBox, h('form', { class: 'bt-danger', on: { submit: function (ev) { ev.preventDefault(); submit(); } } }, [
        h('div', { class: 'bt-danger__h' }, [glyph('flag'), h('span', { class: 'bt-tagline', text: '되돌릴 수 없음' })]),
        h('h2', { text: p.id + ' 님 비활성화(퇴사 처리)' }),
        notice('토큰·Claude 세션·콘솔 세션·대기 초대가 모두 정리되고, 팀 현황과 디렉터리에서 사라집니다. 비밀번호도 지워지며, 다시 활성화해도 토큰과 비밀번호는 복구되지 않아 새 가입 초대가 필요합니다.', 'warn'),
        h('div', { class: 'bt-field' }, [h('label', { for: 'dv', text: '확인을 위해 대상 id 를 입력하세요' }), conf]),
        out,
        h('div', { class: 'bt-acts' }, [go1, btn('취소', 'ghost', function () { clear(revokeBox); })])
      ]));
      conf.focus();
    }
    function loadPeople() {
      api('GET', '/admin/persons').then(function (d) {
        if (!live()) return;
        allPeople = (d && d.people) || [];
        renderPeople();
      }, function (e) { if (live()) { clear(tableBox); add(tableBox, notice(errText(e), 'err')); } });
    }

    function openRevoke(p) {
      clear(revokeBox);
      var conf = h('input', { type: 'text', id: 'rv', class: 'bt-input', autocomplete: 'off', spellcheck: 'false', 'aria-label': '회수 대상 id 확인' });
      var out = h('div');
      var go1 = btn('토큰 전부 회수', 'danger', submit, { type: 'submit' });
      function submit() {
        clear(out);
        var typed = conf.value.trim();
        if (typed !== p.id) { add(out, notice('대상 id(' + p.id + ')를 정확히 입력하세요.', 'err')); return; }
        confirmDialog({ title: p.id + ' 님의 토큰을 전부 회수합니다', body: '그 토큰으로 등록한 Claude 세션도 종료되고, 보내 둔 대기 초대도 폐기됩니다. 비밀번호도 지워져 다시 쓰려면 새 가입 초대가 필요합니다.', ok: '토큰 전부 회수', danger: true }).then(function (yes) {
          if (!yes || !go1.isConnected || go1.disabled) return;
          revokeGo(typed);
        });
      }
      function revokeGo(typed) {
        go1.disabled = true;
        dropResult(p.id);
        api('POST', '/admin/persons/' + pathId(p.id) + '/tokens/revoke', { confirm: typed }).then(function (d) {
          if (!live()) return;
          clear(revokeBox);
          var ir = d && typeof d.invites_revoked === 'number' ? d.invites_revoked : null;
          toast(p.id + ' 님의 토큰을 전부 회수했습니다.' + (ir === null ? '' : ' 대기 초대 ' + ir + '건도 폐기했습니다.'));
          loadPeople();
        }, function (e) { go1.disabled = false; if (live()) add(out, notice(errText(e), 'err')); });
      }
      add(revokeBox, h('form', { class: 'bt-danger', on: { submit: function (ev) { ev.preventDefault(); submit(); } } }, [
        h('div', { class: 'bt-danger__h' }, [glyph('flag'), h('span', { class: 'bt-tagline', text: '되돌릴 수 없음' })]),
        h('h2', { text: p.id + ' 님 토큰 전부 회수' }),
        notice('활성 토큰 ' + (p.active_tokens === undefined ? '' : p.active_tokens + '개') + '가 폐기되고 그 사람의 Claude 세션이 종료됩니다. 보내 둔 대기 초대도 함께 폐기됩니다. 비밀번호도 지워져 다시 쓰려면 새 가입 초대가 필요합니다. 되돌릴 수 없습니다.', 'warn'),
        h('div', { class: 'bt-field' }, [h('label', { for: 'rv', text: '확인을 위해 대상 id 를 입력하세요' }), conf]),
        out,
        h('div', { class: 'bt-acts' }, [go1, btn('취소', 'ghost', function () { clear(revokeBox); })])
      ]));
      conf.focus();
    }

    // 팀원 추가
    var idIn = h('input', { type: 'text', id: 'newid', class: 'bt-input', autocomplete: 'off', spellcheck: 'false', maxlength: 40, 'aria-label': '새 팀원 id', placeholder: '예: dave' });
    var addOut = h('div');
    var addBtn = gunBtn('초대 만들기', 'go', addPerson, { type: 'submit' });
    function addPerson() {
      var id = idIn.value.trim();
      clear(addOut);
      if (!id) return;
      addBtn.disabled = true;
      api('POST', '/admin/persons', { id: id }).then(function (r) {
        addBtn.disabled = false;
        if (!live()) return;
        idIn.value = '';
        showResult(r, r.id || id, (r.id || id) + ' 님 초대');
        loadPeople();
      }, function (e) { addBtn.disabled = false; if (live()) add(addOut, notice(errText(e), 'err')); });
    }

    // 감사 목록
    var auditList = h('ul', { class: 'bt-audit' });
    var auditMore = btn('더 보기', 'ghost more', function () { loadAudit(); });
    auditMore.hidden = true;
    var auditNext = null, auditFirst = true;
    function loadAudit() {
      auditMore.disabled = true;
      api('GET', '/admin/audit?limit=30' + (auditNext ? '&before=' + encodeURIComponent(auditNext) : '')).then(function (d) {
        if (!live()) return;
        var es = (d && d.entries) || [];
        if (auditFirst) {
          auditFirst = false; clear(auditBox);
          if (!es.length) { add(auditBox, emptyState('감사 기록이 없습니다')); return; }
          add(auditBox, [auditList, auditMore]);
        }
        es.forEach(function (x) {
          var det = parseDetail(x.detail);
          var ap = auditParts(x, det && typeof det === 'object' ? det : null);
          auditList.appendChild(h('li', { class: 'is-' + ap.tone }, [
            h('span', { class: 'bt-audit__i', 'aria-hidden': 'true' }, svg(ap.icon)),
            h('span', { class: 'bt-audit__s', title: auditAction(x.action) }, ap.kids),
            h('time', { title: fmtTime(x.at), text: fmtRel(x.at) }),
            h('span', { class: 'bt-audit__m' }, [h('code', { text: auditAction(x.action) || '-' }), x.ip ? h('span', { text: x.ip }) : null]),
            detailNode(det)
          ]));
        });
        auditNext = d && d.next_before ? d.next_before : null;
        auditMore.hidden = !auditNext; auditMore.disabled = false;
      }, function (e) { if (live()) { auditMore.disabled = false; add(auditBox, notice(errText(e), 'err')); } });
    }

    mount(h('div', { class: 'bt-page' }, [
      h('div', { class: 'bt-ph' }, [h('h1', { text: '관리' }), h('p', { text: '관리자 id 는 Claude 플러그인에 쓰지 않습니다. 메시지는 개인 id 로.' })]),
      h('div', { class: 'bt-stack' }, [
      h('section', { class: 'bt-card' }, [
        h('h2', { text: '팀원 추가' }),
        h('p', { class: 'bt-hint', text: '새 id 를 입력하면 1회용 초대 링크(24시간)가 만들어집니다. 링크를 DM 으로 전달하세요.' }),
        h('form', { class: 'bt-inline', on: { submit: function (ev) { ev.preventDefault(); addPerson(); } } }, [
          h('label', { for: 'newid', class: 'bt-sr', text: '팀원 id' }), idIn, addBtn
        ]),
        addOut
      ]),
      resultBox,
      h('h2', { class: 'bt-h2 bt-section-title', text: '팀원' }),
      tableBox,
      revokeBox,
      adminRoomsSection(live),
      h('h2', { class: 'bt-h2 bt-section-title', text: '최근 감사' }),
      h('div', { class: 'bt-audit-box' }, auditBox)
      ])
    ]));
    add(tableBox, skelList(2));
    add(auditBox, skelList(4));
    loadPeople();
    loadAudit();
  }

  // ---- 방(이름 붙은 단톡방) ------------------------------------------------------
  // 계약: docs/ROOMS-PLAN.md. 방에는 사람 단위로 참여하고, 공개 방의 글은 누구나 읽고 비공개 방의 글은 현재 참여자만 본다(글쓰기는 참여자만). /console/api 의 /rooms* 를 쓴다.
  // 방 글은 변경 커서(/changes)에 들지 않으므로 방 화면은 자기 폴러(5초, 보일 때만)로 최신 글을 읽는다.
  var ROOM_RESERVED = ['all', 'everyone', 'here', 'admin', 'system', 'console', 'baton'];
  var ROOM_MENTION_MAX = 4;
  var ROOM_PAGE = 50;
  var ROOM_ERR = {
    not_member: '이 방의 참여자가 아닙니다.',
    room_archived: '보관된 방이라 읽기만 할 수 있습니다.',
    room_exclusive: '방 글은 다른 수신자와 섞어 보낼 수 없습니다.',
    room_hop_cap: 'AI 턴 글이 이어져 이 방이 잠시 멈췄습니다. 사람이 글을 쓰면 풀립니다.'
  };
  function roomErr(e) {
    if (e instanceof ApiError) {
      if (e.status === 429) return e.message || '요청이 너무 많습니다. 잠시 뒤 다시 시도하세요.';
      if (ROOM_ERR[e.code]) return ROOM_ERR[e.code];
      if (e.status === 404 && !e.code) return '이 서버에는 방 기능이 없습니다(서버 업데이트가 필요합니다).';
    }
    return errText(e);
  }
  function roomSlugProblem(v) {
    if (!v) return '방 이름을 입력하세요.';
    if (!/^[a-z][a-z0-9-]{1,31}$/.test(v)) return '영소문자로 시작하고 영소문자·숫자·-만 써서 2~32자로 정하세요.';
    if (/-$/.test(v) || /--/.test(v)) return '이름 끝에 -를 쓰거나 -를 연달아 쓸 수 없습니다.';
    if (ROOM_RESERVED.indexOf(v) >= 0) return '예약된 이름입니다.';
    if ((S.people || []).indexOf(v) >= 0) return '팀원 id 와 같은 이름은 쓸 수 없습니다.';
    return '';
  }
  // 서버 응답 정규화(필드가 없으면 비운다)
  function rCount(v) { return Array.isArray(v) ? v.length : (typeof v === 'number' ? v : 0); }
  function rNorm(r) {
    r = r || {};
    return {
      slug: String(r.slug || ''), topic: String(r.topic || ''), visibility: r.visibility === 'private' ? 'private' : 'public',
      member: r.member === true || !!r.role, role: r.role || '', members: rCount(r.members), last_post_at: r.last_post_at || 0,
      unread: Number(r.unread || 0) || 0, mentions: Number(r.mentions !== undefined ? r.mentions : (r.mention_unread || 0)) || 0,
      archived: r.archived === true || !!r.archived_at, owner: r.owner || ''
    };
  }
  function rList(d) { return ((d && d.rooms) || []).map(rNorm).filter(function (r) { return r.slug; }); }
  function rPeople(d) {
    return ((d && d.members) || []).map(function (m) {
      return typeof m === 'string' ? { person: m, role: 'member' } : { person: String(m.person || m.id || ''), role: m.role || 'member' };
    }).filter(function (m) { return m.person; });
  }
  function rSessions(d) {
    var a = (d && d.mentionable_sessions) || [];
    return a.map(function (s) { return typeof s === 'string' ? s : String((s && (s.name || s.session)) || ''); }).filter(Boolean);
  }
  function rVis(r) { return h('span', { class: 'bt-pill ' + (r.visibility === 'private' ? 'is-off' : 'is-ok'), text: r.visibility === 'private' ? '비공개' : '공개' }); }
  // 안 읽은 글 배지(상단 탭): 내 방의 안 읽음 합. 감시 주기에 함께 갱신하고 방 화면에서도 갱신한다.
  function roomsSetBadge(list) {
    var n = 0;
    list.forEach(function (r) { if (r.member) n += r.unread; });
    S.roomUnread = n;
    paintRoomBadge();
  }
  function paintRoomBadge() {
    var b = TOP.querySelector('.bt-tabn');
    if (!b) return;
    var n = S.person ? (S.roomUnread || 0) : 0;
    b.hidden = n <= 0;
    b.textContent = n > 99 ? '99+' : String(n);
    b.title = '안 읽은 방 글 ' + n + '건';
  }
  function roomsBadgePoll() {
    if (NW.roomsOff) return Promise.resolve();
    return api('GET', '/rooms').then(function (d) { roomsSetBadge(rList(d)); }, function (e) {
      if (e instanceof ApiError && (e.status === 404 || e.status === 405 || e.status === 501)) { NW.roomsOff = true; roomsSetBadge([]); }
    });
  }

  // #/rooms: 내 방, 공개 방 둘러보기, 만들기
  function showRooms() {
    renderTop('rooms', null);
    var tk = ++S.seq;
    function live() { return tk === S.seq; }
    var mineBox = h('div'), pubBox = h('div');
    var timer = null;
    function row(r, joinBtn) {
      var tailK = [];
      if (r.unread > 0) tailK.push(h('span', { class: 'bt-tabn is-row', text: r.unread > 99 ? '99+' : String(r.unread), title: '안 읽은 글 ' + r.unread + '건' }));
      if (r.mentions > 0) tailK.push(h('span', { class: 'bt-rmention', text: '언급 ' + r.mentions }));
      var main = h('div', { class: 'bt-rrow__m' }, [
        h('div', { class: 'bt-rrow__t' }, [h('b', { text: '#' + r.slug }), rVis(r), r.archived ? h('span', { class: 'bt-pill is-off', text: '보관됨' }) : null, tailK]),
        r.topic ? h('p', { class: 'bt-rrow__p', text: r.topic }) : null,
        h('small', { class: 'bt-hint', text: '참여자 ' + r.members + '명' + (r.last_post_at ? ' · 마지막 글 ' + fmtRel(r.last_post_at) : ' · 아직 글이 없습니다') })
      ]);
      if (joinBtn) return h('li', { class: 'bt-rrow' }, [main, h('a', { class: bcls('ghost sm'), href: '#/r/' + pathId(r.slug), text: '둘러보기' }), joinBtn]); // 공개 방은 참여 전에 기록을 읽어 볼 수 있다
      return h('li', { class: 'bt-rrow' }, h('a', { class: 'bt-rrow__a', href: '#/r/' + pathId(r.slug) }, main));
    }
    function paint(list) {
      clear(mineBox); clear(pubBox);
      var mine = list.filter(function (r) { return r.member; });
      var pub = list.filter(function (r) { return !r.member && r.visibility === 'public' && !r.archived; });
      if (!mine.length) add(mineBox, emptyState('참여 중인 방이 없습니다', '아래에서 공개 방에 참여하거나 새 방을 만드세요.'));
      else add(mineBox, h('ul', { class: 'bt-rrows' }, mine.map(function (r) { return row(r); })));
      if (!pub.length) add(pubBox, h('p', { class: 'bt-hint', text: '참여할 수 있는 공개 방이 없습니다.' }));
      else add(pubBox, h('ul', { class: 'bt-rrows' }, pub.map(function (r) {
        var jb = btn('참여', 'ghost sm', function () {
          jb.disabled = true;
          api('POST', '/rooms/' + pathId(r.slug) + '/join', {}).then(function () { if (live()) go('#/r/' + pathId(r.slug)); },
            function (e) { jb.disabled = false; toast('참여 실패: ' + roomErr(e), 'err'); });
        });
        return row(r, jb);
      })));
    }
    function load() {
      return api('GET', '/rooms').then(function (d) {
        if (!live()) return;
        var list = rList(d);
        roomsSetBadge(list); paint(list);
      }, function (e) {
        if (!live()) return;
        clear(mineBox); clear(pubBox);
        add(mineBox, notice(roomErr(e), 'err'));
      });
    }
    function sched() {
      clearTimeout(timer);
      if (!live()) return;
      timer = setTimeout(function () {
        if (!live()) return;
        if (document.visibilityState !== 'visible') { sched(); return; }
        load().then(sched, sched);
      }, 10000);
    }

    // 만들기
    var slugF = field('rm-slug', '방 이름', 'text', 'off', { maxlength: 32, autocapitalize: 'none', placeholder: '예: web-team' });
    var topicF = field('rm-topic', '주제(선택)', 'text', 'off', { maxlength: 120, placeholder: '예: 웹 팀 배포 이야기' });
    var hint = h('p', { class: 'bt-hint', text: '영소문자로 시작, 영소문자·숫자·-, 2~32자. 화면에서는 #이름 으로 보입니다.' });
    var visPub = h('input', { type: 'radio', name: 'rm-vis', id: 'rm-vis-pub', value: 'public', checked: true });
    var visPri = h('input', { type: 'radio', name: 'rm-vis', id: 'rm-vis-pri', value: 'private' });
    var out = h('div', { 'aria-live': 'polite' });
    var go1 = gunBtn('방 만들기', 'go', submit, { type: 'submit' });
    slugF.input.addEventListener('input', function () {
      var v = slugF.input.value.trim();
      hint.textContent = v ? (roomSlugProblem(v) || '쓸 수 있는 이름입니다.') : '영소문자로 시작, 영소문자·숫자·-, 2~32자. 화면에서는 #이름 으로 보입니다.';
    });
    function submit() {
      clear(out);
      var slug = slugF.input.value.trim().toLowerCase();
      var pr = roomSlugProblem(slug);
      if (pr) { add(out, notice(pr, 'err')); return; }
      go1.disabled = true;
      api('POST', '/rooms', { slug: slug, topic: topicF.input.value.trim(), visibility: visPri.checked ? 'private' : 'public' }).then(function () {
        if (live()) { toast('#' + slug + ' 방을 만들었습니다.'); go('#/r/' + pathId(slug)); }
      }, function (e) { go1.disabled = false; add(out, notice(roomErr(e), 'err')); });
    }
    if (S.people === null) fillPeopleOnly();

    mount(h('div', { class: 'bt-page is-narrow is-rooms' }, [
      h('div', { class: 'bt-ph' }, [h('h1', { text: '방' }), h('p', { text: '여러 사람이 한 대화방에서 이야기합니다. 방에는 사람 단위로 참여합니다.' })]),
      h('div', { class: 'bt-stack' }, [
        h('h2', { class: 'bt-h2 bt-section-title', text: '내 방' }), mineBox,
        h('h2', { class: 'bt-h2 bt-section-title', text: '공개 방 둘러보기' }), pubBox,
        h('section', { class: 'bt-card' }, [
          h('h2', { text: '방 만들기' }),
          h('p', { class: 'bt-hint', text: '만든 사람이 방장(owner)이 되어 참여자 추가·내보내기·보관을 합니다.' }),
          h('form', { class: 'bt-form', on: { submit: function (ev) { ev.preventDefault(); submit(); } } }, [
            slugF.nodes, hint, topicF.nodes,
            h('fieldset', { class: 'bt-rvis' }, [
              h('legend', { text: '공개 범위' }),
              h('label', { class: 'bt-check', for: 'rm-vis-pub' }, [visPub, '공개 — 이름·주제·참여자가 모두에게 보이고 스스로 참여할 수 있습니다']),
              h('label', { class: 'bt-check', for: 'rm-vis-pri' }, [visPri, '비공개 — 참여자 말고는 방이 있는지도 모릅니다'])
            ]),
            out, go1
          ])
        ])
      ])
    ]));
    add(mineBox, skelList(2));
    S.cleanup = function () { clearTimeout(timer); };
    load().then(sched, sched);
  }
  // 이름 규칙 검사에 쓰는 사람 id 목록만 채운다(상단 바의 사람 선택 없이).
  function fillPeopleOnly() {
    S.people = [];
    api('GET', '/team/summary?days=30').then(function (d) {
      S.people = ((d && (d.people || d.persons)) || []).map(function (r) { return r.person; }).filter(Boolean);
    }, function () { S.people = null; });
  }

  // #/r/<slug>[/t/<tid>]: 타임라인·입력창·참여자 패널·스레드 옆 창
  function showRoom(slug, tid0) {
    renderTop('rooms', null);
    var tk = ++S.seq;
    function live() { return tk === S.seq; }
    var R = { slug: slug, info: null, msgs: [], byId: {}, before: 0, readSeq: 0, posted: 0, tailSeq: 0, gaps: [], mentions: [], replyTo: null, side: tid0 ? 'thread' : 'members', tid: tid0 || '', sessions: [], people: [], newCount: 0, nodes: {}, ticks: 0 };
    var timer = null, visFn = null, stopped = false, fillBusy = false;
    var dkey = DRAFT_PREFIX + S.person + '|room|' + slug;
    function stop() { stopped = true; clearTimeout(timer); if (visFn) { document.removeEventListener('visibilitychange', visFn); visFn = null; } if (S.room && S.room.tk === tk) S.room = null; }

    var head = h('div', { class: 'bt-rhead' });
    var list = h('ul', { class: 'bt-rlist', 'aria-label': '#' + slug + ' 타임라인' });
    var more = h('div', { class: 'bt-rmore' });
    var scroll = h('div', { class: 'bt-rscroll', tabindex: '0' }, [more, list]);
    var jump = h('button', { type: 'button', class: 'bt-rjump', hidden: true, on: { click: function () { toBottom(); } } });
    var compBox = h('div');
    var side = h('aside', { class: 'bt-rside', 'aria-label': '방 옆 창' });
    var wrap = h('div', { class: 'bt-room' }, [h('div', { class: 'bt-rtl' }, [scroll, jump, compBox]), side]);
    var enc = new TextEncoder();

    function nearBottom() { return scroll.scrollHeight - scroll.scrollTop - scroll.clientHeight < 80; }
    function toBottom() { scroll.scrollTop = scroll.scrollHeight; R.newCount = 0; jump.hidden = true; }
    function archived() { return !!(R.info && R.info.archived); }
    function isMember() { return !!(R.info && R.info.member); }
    function readOnly() { return archived() || !isMember(); } // 보관된 방이거나 참여하지 않은 공개 방은 읽기 전용
    function isOwner() { return !!(R.info && R.info.role === 'owner'); }
    function lastSeq() { return R.msgs.length ? R.msgs[R.msgs.length - 1].seq : 0; }
    function gid(m) { return m.thread_id || m.id; }

    // ---- 글 한 건 ----
    function mentionsOf(m) { var a = m.mentions || m.mention || []; return Array.isArray(a) ? a.map(function (x) { return typeof x === 'string' ? x : String((x && (x.name || x.person || x.session)) || ''); }).filter(Boolean) : []; }
    // 시스템 글(hop 상한 알림 등)에는 답장할 수 없다: 스레드의 마지막 사람·세션 글을 대상으로 삼는다.
    function replyTarget(grp) {
      for (var k = grp.length - 1; k >= 0; k--) if (grp[k].origin !== 'system' && grp[k].kind !== 'system') return grp[k];
      return null;
    }
    function threadMsgs(t) { return R.msgs.filter(function (m) { return gid(m) === t; }); }
    function msgNode(m, compact) {
      if (m.origin === 'system' || m.kind === 'system') {
        // 시스템 글(방장 지정·AI 연속 상한 알림 등)은 아바타 없이 가운데 한 줄로 보인다.
        var sl = h('li', { class: 'bt-rsys', id: 'rm-' + m.id }, [h('span', { text: String(m.text === undefined ? (m.subject || '') : m.text) }), h('time', { title: fmtTime(m.created_at), text: hhmm(m.created_at) })]);
        if (!compact) R.nodes[m.id] = { li: sl, acts: h('div'), thr: null };
        return sl;
      }
      var fi = fromInfo(m), mine = fi.person === S.person;
      var q = null;
      if (m.reply_to && R.byId[m.reply_to]) {
        var src = R.byId[m.reply_to];
        var line = mdPlain(src.text || src.subject || '', 0);
        q = h('button', { type: 'button', class: 'bt-rquote', title: '원글로 이동', on: { click: function () { var n = R.nodes[src.id]; if (n && n.li) n.li.scrollIntoView({ block: 'center' }); } } },
          [fromLabel(src) + ': ' + clip(line, 80)]);
      }
      var ment = mentionsOf(m);
      var acts = h('div', { class: 'bt-ractions' });
      var li = h('li', { class: 'bt-rmsg' + (mine ? ' is-mine' : ''), id: 'rm-' + m.id }, [
        avatar(fi.person || '?', 'sm'),
        h('div', { class: 'bt-rbody' }, [
          h('div', { class: 'bt-rhead1' }, [
            h('b', { text: fi.person || '시스템' }),
            fi.session && fi.session.indexOf('.console') < 0 ? h('small', { text: tailOf(fi.session, fi.person) || fi.session }) : null,
            h('time', { title: fmtTime(m.created_at), text: hhmm(m.created_at) })
          ]),
          q,
          m.subject ? h('p', { class: 'bt-rsub', text: m.subject }) : null,
          h('div', { class: 'bt-rtext' }, mdRender(m.text === undefined ? '' : String(m.text))),
          attachChips(m.attachments),
          ment.length ? h('div', { class: 'bt-rments' }, ment.map(function (n) { return h('span', { class: 'bt-rmention', title: n, text: '@' + n.replace(/\.console$/, '') }); })) : null,
          compact ? null : acts
        ])
      ]);
      if (!compact) {
        var node = { li: li, acts: acts, thr: null };
        R.nodes[m.id] = node;
        if (!readOnly()) acts.appendChild(btn('답장', 'link', function () { setReply(m); }));
        updThread(gid(m));
      }
      return li;
    }
    function updThread(t) {
      var grp = threadMsgs(t);
      grp.forEach(function (m) {
        var n = R.nodes[m.id];
        if (!n) return;
        if (grp.length < 2) return;
        var label = '스레드 ' + grp.length;
        if (!n.thr) { n.thr = btn(label, 'link', function () { go('#/r/' + pathId(slug) + '/t/' + pathId(t)); }); n.acts.appendChild(n.thr); }
        else n.thr.textContent = label;
      });
    }
    function dayNode(m) { return h('li', { class: 'bt-rday', 'aria-hidden': 'true' }, h('span', { text: dayLabel(m.created_at) })); }
    function renderAll() {
      clear(list); R.nodes = {};
      var prevDay = '', marked = false, gi = 0;
      var gs = R.gaps.slice().sort(function (a, b) { return a.high - b.high; });
      R.msgs.forEach(function (m) {
        var dk = dayKey(m.created_at);
        while (gi < gs.length && (m.seq || 0) >= gs[gi].high) { list.appendChild(gapNode(gs[gi])); gi++; }
        if (dk !== prevDay) { list.appendChild(dayNode(m)); prevDay = dk; }
        if (!marked && R.readSeq && m.seq > R.readSeq && fromInfo(m).person !== S.person) {
          marked = true;
          list.appendChild(h('li', { class: 'bt-rnew', id: 'rm-new' }, h('span', { text: '여기부터 새 글' })));
        }
        list.appendChild(msgNode(m));
      });
      if (!R.msgs.length) list.appendChild(h('li', { class: 'bt-rempty' }, emptyState('아직 글이 없습니다', '첫 글을 써 보세요.')));
      clear(more);
      if (R.before) add(more, btn('이전 글 더 보기', 'ghost sm', loadOlder, { id: 'rm-older' }));
      else if (R.msgs.length) add(more, h('p', { class: 'bt-hint', text: '방의 처음입니다.' }));
    }
    function appendNew(ms) {
      var stick = nearBottom(), mineLast = ms.length && fromInfo(ms[ms.length - 1]).person === S.person;
      var empty = list.querySelector('.bt-rempty'); if (empty) list.removeChild(empty);
      ms.forEach(function (m) {
        var prev = R.msgs[R.msgs.length - 1];
        R.msgs.push(m); R.byId[m.id] = m;
        if (!prev || dayKey(prev.created_at) !== dayKey(m.created_at)) list.appendChild(dayNode(m));
        list.appendChild(msgNode(m));
      });
      if (R.side === 'thread') paintSide();
      if (stick || mineLast) toBottom();
      else { R.newCount += ms.length; jump.hidden = false; jump.textContent = '새 글 ' + R.newCount + '개 ↓'; }
    }
    function sortMsgs(a) { return a.slice().sort(function (x, y) { return (x.seq || 0) - (y.seq || 0); }); }
    // force: 틈이 새로 생겨 전체를 다시 그려야 할 때. 순서가 어긋난 글(내가 방금 보낸 글이 폴링보다 먼저 온 경우 등)도 정렬해 다시 그린다.
    function mergeIn(arr, force) {
      var seen = {};
      var fresh = sortMsgs(arr.filter(function (m) { return m && m.id && !R.byId[m.id]; })).filter(function (m) { if (seen[m.id]) return false; seen[m.id] = 1; return true; });
      if (!fresh.length) { if (force) renderAll(); return 0; }
      if (force || (R.msgs.length && (fresh[0].seq || 0) < lastSeq())) {
        var stick = nearBottom(), st = scroll.scrollTop;
        fresh.forEach(function (m) { R.byId[m.id] = m; });
        R.msgs = sortMsgs(R.msgs.concat(fresh));
        renderAll();
        if (stick) toBottom(); else { scroll.scrollTop = st; R.newCount += fresh.length; jump.hidden = false; jump.textContent = '새 글 ' + R.newCount + '개 ↓'; }
        return fresh.length;
      }
      appendNew(fresh);
      return fresh.length;
    }
    // 폴링: 폴링이 실제로 이어 받은 지점(tailSeq)에 닿을 때까지 거슬러 읽는다. 많이 쌓였으면(4쪽) 틈을 남기고 "중간 글 더 보기" 로 메운다.
    // 내가 보낸 글 응답을 먼저 끼워 넣어도 tailSeq 는 움직이지 않으므로 그 앞의 빠진 글을 놓치지 않는다.
    function fetchTail() {
      var last = R.tailSeq, got = [];
      function page(before, n) {
        return api('GET', msgsUrl(before)).then(function (d) {
          var ms = (d && d.messages) || [], nb = (d && d.next_before) || 0;
          got = got.concat(ms);
          var low = ms.length ? (ms[0].seq || 0) : 0;
          if (nb && low > last + 1) { // 이어진 쪽이면(low == last+1) 틈이 아니다
            if (n >= 4) return { msgs: got, gap: nb, low: last };
            return page(nb, n + 1);
          }
          return { msgs: got, gap: 0, low: last };
        });
      }
      return page(0, 1);
    }
    function applyTail(res) {
      var force = false;
      if (res.gap) { R.gaps.push({ low: res.low, high: res.gap }); force = true; }
      mergeIn(res.msgs, force);
      res.msgs.forEach(function (m) { if ((m.seq || 0) > R.tailSeq) R.tailSeq = m.seq; });
    }
    // 틈 하나를 쪽마다 정렬·다시 그리며 메운다(진행이 보이고, 다 메우면 마커가 사라진다).
    function fillGap(g) {
      if (fillBusy) return;
      fillBusy = true;
      (function page(before, n) {
        api('GET', msgsUrl(before)).then(function (d) {
          if (!live() || stopped) { fillBusy = false; return; }
          var ms = (d && d.messages) || [], nb = (d && d.next_before) || 0;
          ms.forEach(function (m) { if (m && m.id && !R.byId[m.id]) { R.byId[m.id] = m; R.msgs.push(m); } });
          R.msgs = sortMsgs(R.msgs);
          var lowSeq = ms.length ? (ms[0].seq || 0) : 0;
          var more = !!nb && lowSeq > g.low + 1;
          if (more) g.high = nb; else R.gaps = R.gaps.filter(function (x) { return x !== g; });
          var st = scroll.scrollTop;
          renderAll();
          scroll.scrollTop = st;
          advanceRead();
          if (more && n < 4) page(nb, n + 1); else fillBusy = false;
        }, function (e) { fillBusy = false; if (live()) toast('중간 글을 불러오지 못했습니다: ' + roomErr(e), 'err'); });
      })(g.high, 1);
    }
    function gapNode(g) {
      return h('li', { class: 'bt-rgap' }, btn('중간 글 더 보기', 'ghost sm', function () { fillGap(g); }, { id: 'rm-gap' }));
    }

    // ---- 읽기 ----
    function msgsUrl(before) { return '/rooms/' + pathId(slug) + '/messages?limit=' + ROOM_PAGE + (before ? '&before=' + before : ''); }
    function loadOlder() {
      if (!R.before || fillBusy) return;
      fillBusy = true;
      var oh = scroll.scrollHeight, ot = scroll.scrollTop;
      api('GET', msgsUrl(R.before)).then(function (d) {
        fillBusy = false;
        if (!live() || stopped) return;
        var arr = ((d && d.messages) || []).filter(function (m) { return m && m.id && !R.byId[m.id]; });
        arr.forEach(function (m) { R.byId[m.id] = m; });
        R.msgs = sortMsgs(arr.concat(R.msgs));
        R.before = (d && d.next_before) || 0;
        renderAll();
        scroll.scrollTop = ot + (scroll.scrollHeight - oh);
      }, function (e) { fillBusy = false; if (live()) toast('이전 글을 불러오지 못했습니다: ' + roomErr(e), 'err'); });
    }
    function advanceRead() {
      if (stopped || !isMember() || document.visibilityState !== 'visible') return; // 참여하지 않은 방은 읽음 커서를 올리지 않는다
      var sq = R.tailSeq; // 폴링이 이어 받은 지점, 틈이 있으면 가장 낮은 틈 아래까지만
      R.gaps.forEach(function (g) { if (g.low < sq) sq = g.low; });
      if (!sq || sq <= R.posted) return;
      R.posted = sq;
      api('POST', '/rooms/' + pathId(slug) + '/read', { seq: sq }).then(function () { if (live()) roomsBadgePoll(); }, function () { R.posted = Math.max(0, sq - 1); });
    }
    function loadInfo() {
      return api('GET', '/rooms/' + pathId(slug)).then(function (d) {
        if (!live() || stopped) return;
        var r = rNorm(d); r.slug = r.slug || slug;
        var wasRO = readOnly();
        R.info = r; R.people = rPeople(d); R.sessions = rSessions(d);
        if (wasRO !== readOnly() && R.msgs.length) renderAll(); // 보관되거나 참여 상태가 바뀌면 글마다 붙은 답장 버튼을 맞춘다
        if (d && d.last_read_seq !== undefined) R.readSeq = Number(d.last_read_seq) || 0;
        paintHead(); paintSide(); paintComposerState();
      });
    }
    function gone(e) {
      stop();
      clear(wrap);
      var nf = e instanceof ApiError && (e.status === 404 || e.status === 403);
      add(wrap, h('div', { class: 'bt-rtl' }, h('div', { class: 'bt-rgone' }, [
        emptyState(nf ? '방을 찾을 수 없습니다' : '방을 열지 못했습니다', nf ? '비공개 방이거나 없는 방이면 참여자가 아닌 사람에게는 보이지 않습니다. 공개 방은 방 목록에서 둘러보고 참여할 수 있습니다.' : roomErr(e)),
        btn('방 목록으로', 'go', function () { go('#/rooms'); })
      ])));
      clear(head); add(head, h('h1', { text: '방' }));
    }
    function tick() {
      clearTimeout(timer);
      if (!live() || stopped) return;
      if (document.visibilityState !== 'visible') { timer = setTimeout(tick, 5000); return; }
      R.ticks++;
      var p = fetchTail().then(function (res) {
        if (!live() || stopped) return;
        applyTail(res);
        advanceRead();
      });
      if (R.ticks % 3 === 0) p = p.then(function () { return loadInfo(); });
      p.then(function () { if (live() && !stopped) timer = setTimeout(tick, 5000); }, function (e) {
        if (!live() || stopped) return;
        if (e instanceof ApiError && (e.status === 404 || e.status === 403)) { gone(e); return; }
        timer = setTimeout(tick, 10000);
      });
    }

    // ---- 머리·옆 창 ----
    var headSig = '';
    function paintHead() {
      var r = R.info;
      var sig = [r ? r.visibility + '|' + r.topic : '', archived(), isMember(), R.side].join('~');
      if (sig === headSig) return;
      headSig = sig;
      clear(head);
      add(head, [
        h('div', { class: 'bt-rhead__t' }, [h('h1', { text: '#' + slug }), r ? rVis(r) : null, archived() ? h('span', { class: 'bt-pill is-off', text: '보관됨 · 읽기 전용' }) : null]),
        r && r.topic ? h('p', { class: 'bt-rhead__p', text: r.topic }) : null,
        h('div', { class: 'bt-rhead__a' }, [
          btn('← 방 목록', 'ghost sm', function () { go('#/rooms'); }),
          btn(R.side === 'members' ? '참여자 닫기' : '참여자', 'ghost sm', function () { R.side = R.side === 'members' ? '' : 'members'; if (location.hash.indexOf('/t/') >= 0) { history.replaceState(null, '', '#/r/' + pathId(slug)); } R.tid = ''; paintSide(); paintHead(); })
        ])
      ]);
    }
    function memberRow(m) {
      var self = m.person === S.person;
      var rm = null;
      if (isOwner() && !self && !archived()) {
        rm = btn('내보내기', 'danger sm', function () {
          confirmDialog({ title: m.person + ' 님을 내보낼까요?', body: (R.info && R.info.visibility === 'public') ? '내보내면 글쓰기와 언급 알림을 받지 못합니다(공개 방이라 기록은 계속 읽을 수 있습니다).' : '이 방의 글을 더 이상 볼 수 없게 됩니다. 다시 초대받아야 들어올 수 있습니다.', ok: '내보내기', danger: true }).then(function (yes) {
            if (!yes || !live()) return;
            api('POST', '/rooms/' + pathId(slug) + '/members/' + pathId(m.person) + '/remove', {}).then(function () { toast(m.person + ' 님을 내보냈습니다.'); loadInfo(); },
              function (e) { toast('내보내기 실패: ' + roomErr(e), 'err'); });
          });
        });
      }
      return h('li', { class: 'bt-rmember' }, [avatar(m.person, 'sm'), h('b', { text: m.person }), self ? h('span', { class: 'bt-tag is-me', text: '나' }) : null, m.role === 'owner' ? h('span', { class: 'bt-tag', text: '방장' }) : null, h('span', { class: 'bt-sp' }), rm]);
    }
    // 옆 창은 노드를 한 번만 만들어 두고 바뀐 부분만 갱신한다(추가 입력칸의 포커스·내용이 폴링에 끊기지 않게).
    var mView = h('div'), tView = h('div');
    var mTitle = h('h2');
    var mUl = h('ul', { class: 'bt-rmembers' });
    var addInp = h('input', { type: 'text', class: 'bt-input', id: 'rm-add', placeholder: '추가할 사람 id', autocomplete: 'off', spellcheck: 'false', 'aria-label': '추가할 사람 id', maxlength: 32 });
    var addOut = h('div', { 'aria-live': 'polite' });
    var addBtn = btn('추가', 'go sm', function () { doAdd(); }, { type: 'submit' });
    function doAdd() {
      clear(addOut);
      var p = addInp.value.trim().toLowerCase();
      if (!p) return;
      addBtn.disabled = true;
      api('POST', '/rooms/' + pathId(slug) + '/members', { person: p }).then(function () { addInp.value = ''; addBtn.disabled = false; toast(p + ' 님을 추가했습니다.'); loadInfo(); },
        function (e) { addBtn.disabled = false; if (live()) add(addOut, notice(roomErr(e), 'err')); });
    }
    var addForm = h('form', { class: 'bt-inline', hidden: true, on: { submit: function (ev) { ev.preventDefault(); doAdd(); } } }, [h('label', { for: 'rm-add', class: 'bt-sr', text: '추가할 사람 id' }), addInp, addBtn]);
    var mActs = h('div', { class: 'bt-acts is-gap' });
    add(mView, [h('div', { class: 'bt-rside__h' }, mTitle), mUl, addForm, addOut, mActs]);
    add(side, [mView, tView]);
    var memSig = '', actSig = '';
    function paintSide() {
      wrap.classList.toggle('no-side', !R.side);
      side.hidden = !R.side;
      mView.hidden = R.side !== 'members';
      tView.hidden = R.side !== 'thread';
      if (R.side === 'thread') {
        var t = R.tid, grp = threadMsgs(t);
        clear(tView);
        add(tView, [
          h('div', { class: 'bt-rside__h' }, [h('h2', { text: '스레드' }), h('span', { class: 'bt-sp' }), btn('닫기', 'ghost sm', function () { go('#/r/' + pathId(slug)); })]),
          grp.length ? h('ul', { class: 'bt-rlist is-thread' }, grp.map(function (m) { return msgNode(m, true); })) : h('p', { class: 'bt-hint', text: '이 스레드의 글이 아직 불러온 범위에 없습니다. 타임라인에서 이전 글을 더 불러오세요.' }),
          replyTarget(grp) && !readOnly() ? btn('이 스레드에 답장', 'go sm', function () { setReply(replyTarget(grp)); }) : null
        ]);
        return;
      }
      if (R.side !== 'members') return;
      mTitle.textContent = '참여자 ' + R.people.length + '명';
      var role = (isOwner() ? 'o' : 'm') + (archived() ? 'a' : '');
      var ms = JSON.stringify(R.people) + role;
      if (ms !== memSig) {
        memSig = ms;
        clear(mUl);
        R.people.forEach(function (m) { mUl.appendChild(memberRow(m)); });
      }
      addForm.hidden = !(isOwner() && !archived());
      var as = role + (isMember() ? 'M' : 'N') + (R.info ? R.info.visibility : '');
      if (as !== actSig) {
        actSig = as;
        clear(mActs);
        // 보관된 방에서도 나가기는 된다(참여 방 수 상한에 보관 방도 들어간다).
        if (isMember()) mActs.appendChild(btn('방 나가기', 'ghost sm', function () {
          confirmDialog({ title: '#' + slug + ' 방에서 나갈까요?', body: (R.info && R.info.visibility === 'public') ? '나가면 글쓰기와 언급 알림을 받지 못합니다(공개 방이라 기록은 계속 읽을 수 있습니다).' : '나가면 이 방의 글을 볼 수 없게 됩니다. 비공개 방이라 다시 초대받아야 들어올 수 있습니다.', ok: '나가기', danger: true }).then(function (yes) {
            if (!yes || !live()) return;
            api('POST', '/rooms/' + pathId(slug) + '/leave', {}).then(function () { toast('#' + slug + ' 방에서 나갔습니다.'); stop(); go('#/rooms'); }, function (e) { toast('나가기 실패: ' + roomErr(e), 'err'); });
          });
        }));
        if (isOwner() && !archived()) mActs.appendChild(btn('방 보관', 'danger sm', function () {
          confirmDialog({ title: '#' + slug + ' 방을 보관할까요?', body: '보관하면 글을 더 쓸 수 없고 읽기만 할 수 있습니다. 이름은 계속 예약되고 되돌릴 수 없습니다.', ok: '보관', danger: true }).then(function (yes) {
            if (!yes || !live()) return;
            api('POST', '/rooms/' + pathId(slug) + '/archive', {}).then(function () { toast('#' + slug + ' 방을 보관했습니다.'); loadInfo(); }, function (e) { toast('보관 실패: ' + roomErr(e), 'err'); });
          });
        }));
      }
    }

    // ---- 입력창 ----
    var ta = h('textarea', { id: 'room-text', class: 'bt-input', 'aria-label': '#' + slug + ' 에 글쓰기', placeholder: '#' + slug + ' 에 글쓰기… (Ctrl+Enter 로 보내기)', rows: 3 });
    var chipRow = h('div', { class: 'bt-rchips' });
    var replyRow = h('div', { class: 'bt-rreply', hidden: true });
    var pickBox = h('div', { class: 'bt-rpick', hidden: true, id: 'rm-pick' });
    var count = h('span', { class: 'bt-count' });
    var outBox = h('div', { 'aria-live': 'polite' });
    var sendB = gunBtn('보내기', 'go', doSend, { type: 'submit' });
    var pickB = h('button', { type: 'button', class: 'bt-btn is-sm', 'aria-expanded': 'false', 'aria-controls': 'rm-pick', text: '@ 언급', on: { click: function () { var v = pickBox.hidden; pickBox.hidden = !v; pickB.setAttribute('aria-expanded', v ? 'true' : 'false'); if (v) paintPick(); } } });
    var form = h('form', { class: 'bt-rcomp', on: { submit: function (ev) { ev.preventDefault(); doSend(); } } }, [replyRow, chipRow, pickBox, ta, h('div', { class: 'bt-rcomp__f' }, [pickB, count, h('span', { class: 'bt-sp' }), sendB]), outBox]);
    var roText = h('p', { class: 'bt-hint', text: '보관된 방입니다. 읽기만 할 수 있습니다.' });
    var ro = h('div', { class: 'bt-rcomp is-ro' }, roText);
    var joinOut = h('div', { 'aria-live': 'polite' });
    var joinBtn = btn('참여', 'go sm', function () {
      joinBtn.disabled = true; clear(joinOut);
      api('POST', '/rooms/' + pathId(slug) + '/join', {}).then(function () {
        joinBtn.disabled = false;
        if (!live() || stopped) return;
        toast('#' + slug + ' 방에 참여했습니다.');
        loadInfo().then(function () { tickSoon(); }, function () {});
      }, function (e) { joinBtn.disabled = false; if (live()) add(joinOut, notice(roomErr(e), 'err')); });
    });
    var joinBar = h('div', { class: 'bt-rcomp is-ro' }, [h('p', { class: 'bt-hint', text: '참여하지 않은 공개 방입니다. 글은 읽을 수 있고, 글을 쓰려면 참여하세요.' }), joinBtn, joinOut]);
    function bytes() {
      return replyLeft(count, ta.value, enc);
    }
    function setReply(m) {
      R.replyTo = m || null;
      clear(replyRow);
      replyRow.hidden = !m;
      if (m) {
        var line = mdPlain(m.text || m.subject || '', 0);
        add(replyRow, [h('span', { text: '↩ ' + fromLabel(m) + ': ' + clip(line, 60) }), h('span', { class: 'bt-sp' }), h('button', { type: 'button', class: 'bt-btn is-icon', 'aria-label': '답장 취소', title: '답장 취소', on: { click: function () { setReply(null); } } }, svg('x'))]);
        ta.focus();
      }
    }
    function paintChips() {
      clear(chipRow);
      R.mentions.forEach(function (n) {
        chipRow.appendChild(h('span', { class: 'bt-rchip' }, [
          '@' + n,
          h('button', { type: 'button', class: 'bt-rchip__x', 'aria-label': n + ' 언급 빼기', on: { click: function () { R.mentions = R.mentions.filter(function (x) { return x !== n; }); paintChips(); paintPick(); } } }, '×')
        ]));
      });
      chipRow.hidden = !R.mentions.length;
    }
    function paintPick() {
      clear(pickBox);
      function item(name, label) {
        var on = R.mentions.indexOf(name) >= 0;
        var cb = h('input', { type: 'checkbox', checked: on, disabled: !on && R.mentions.length >= ROOM_MENTION_MAX });
        cb.addEventListener('change', function () {
          if (cb.checked) { if (R.mentions.length < ROOM_MENTION_MAX) R.mentions.push(name); }
          else R.mentions = R.mentions.filter(function (x) { return x !== name; });
          paintChips(); paintPick();
        });
        return h('label', { class: 'bt-check' }, [cb, label || name]);
      }
      add(pickBox, [
        h('p', { class: 'bt-hint', text: '언급하면 그 사람의 Claude 세션이 깨어납니다(세션이 없으면 콘솔 수신함으로 갑니다). 최대 ' + ROOM_MENTION_MAX + '명 · 지금 ' + R.mentions.length + '명.' }),
        h('b', { text: '참여자' }),
        R.people.filter(function (m) { return m.person !== S.person; }).map(function (m) { return item(m.person); }),
        h('b', { text: '살아 있는 세션' }),
        R.sessions.length ? R.sessions.map(function (n) { return item(n); }) : h('p', { class: 'bt-hint', text: '언급할 수 있는 세션이 없습니다.' })
      ]);
    }
    var compShown = '';
    function paintComposerState() {
      var want = archived() ? 'ro' : (!R.info || isMember() ? 'form' : 'join');
      if (want === compShown) return; // 쓰는 중인 입력창(포커스·IME 조합)은 다시 붙이지 않는다
      compShown = want;
      clear(compBox);
      add(compBox, want === 'ro' ? ro : (want === 'join' ? joinBar : form));
    }
    ta.addEventListener('input', function () { bytes(); draftSave(dkey, ta.value); });
    ta.addEventListener('keydown', function (ev) { if ((ev.ctrlKey || ev.metaKey) && ev.key === 'Enter') { ev.preventDefault(); doSend(); } });
    var saved = draftLoad(dkey);
    if (saved) ta.value = saved;
    bytes();
    function doSend() {
      var t = ta.value;
      if (!t.trim() || readOnly()) return;
      if (bytes() < 0) return;
      sendB.disabled = true; clear(outBox);
      var body = { text: t };
      if (R.replyTo) body.reply_to = R.replyTo.id;
      if (R.mentions.length) body.mention = R.mentions.slice();
      api('POST', '/rooms/' + pathId(slug) + '/messages', body).then(function (r) {
        sendB.disabled = false;
        if (draftLoad(dkey) === t) draftSave(dkey, ''); // 화면을 떠났다 돌아와도 이미 보낸 글이 초안으로 되살아나지 않게
        if (!live() || stopped) return;
        if (ta.value === t) { ta.value = ''; bytes(); }
        setReply(null); R.mentions = []; paintChips(); paintPick();
        var mn = r && Array.isArray(r.mentioned) ? r.mentioned.length : 0;
        if (r && r.wake_suppressed) toast('AI 턴 글이라 언급한 세션은 깨우지 않고 원글 작성자만 깨웠습니다.', 'warn');
        else if (mn) toast('언급한 ' + mn + '명에게 알렸습니다.');
        if (r && Array.isArray(r.ended) && r.ended.length) {
          var en = r.ended.map(function (x) { return typeof x === 'string' ? x : String((x && (x.name || x.session || x.person)) || ''); }).filter(Boolean).join(', ');
          toast('종료된 세션' + (en ? '(' + en + ')' : '') + '이라 깨우지 않았습니다.', 'warn');
        }
        if (r && Array.isArray(r.legacy) && r.legacy.length) toast('옛 플러그인 세션은 콘솔 수신함으로 보냈습니다.', 'warn');
        if (r && r.wake_limited) toast('방 깨우기 한도를 넘어 언급한 세션을 깨우지 않았습니다(글은 올라갔습니다).', 'warn');
        if (r && r.id && r.text !== undefined) mergeIn([r]);
        tickSoon();
        ta.focus();
      }, function (e) { sendB.disabled = false; if (live()) add(outBox, notice(roomErr(e), 'err')); });
    }
    function tickSoon() { clearTimeout(timer); timer = setTimeout(tick, 300); }

    // ---- 시작 ----
    visFn = function () { if (document.visibilityState === 'visible') { advanceRead(); tickSoon(); } };
    document.addEventListener('visibilitychange', visFn);
    mount(h('div', { class: 'bt-page is-roompage' }, [head, wrap]));
    S.cleanup = stop;
    S.split = { key: 'room:' + slug, reload: function () {}, select: function () {}, dirty: function () { return ta.value.trim() !== ''; } };
    S.room = {
      slug: slug, tk: tk,
      setThread: function (t) {
        R.tid = t || '';
        R.side = t ? 'thread' : (R.side === 'thread' ? 'members' : R.side);
        paintSide(); paintHead();
      }
    };
    add(list, skelList(4));
    paintHead(); paintChips(); paintComposerState(); side.hidden = true;
    loadInfo().then(function () {
      return api('GET', msgsUrl(0));
    }).then(function (d) {
      if (!live() || stopped) return;
      R.msgs = sortMsgs(((d && d.messages) || []).filter(function (m) { return m && m.id; }));
      R.msgs.forEach(function (m) { R.byId[m.id] = m; });
      R.before = (d && d.next_before) || 0;
      R.tailSeq = R.msgs.length ? (R.msgs[R.msgs.length - 1].seq || 0) : 0;
      if (!R.readSeq && R.info && R.info.unread > 0 && R.msgs.length) {
        var k = Math.max(0, R.msgs.length - R.info.unread);
        R.readSeq = k > 0 ? R.msgs[k - 1].seq : 0;
      }
      renderAll();
      paintSide();
      var nw = list.querySelector('#rm-new');
      if (nw) nw.scrollIntoView({ block: 'start' }); else toBottom();
      advanceRead();
      timer = setTimeout(tick, 5000);
    }).then(null, function (e) { if (live()) gone(e); });
    // 초안이 있으면 입력창을 바로 보이게 한다(저장해 둔 초안 안내).
    if (saved) add(outBox, notice('저장해 둔 초안을 불러왔습니다.', 'warn'));
  }

  // 관리자 화면의 방 목록: 이름·공개 범위·참여자 수·owner·마지막 활동만(제목·본문은 보지 않는다). 보관·owner 지정·내보내기.
  function adminRoomsSection(live) {
    var box = h('div');
    function reload() {
      return api('GET', '/admin/rooms').then(function (d) {
        if (!live()) return;
        clear(box);
        var rooms = rList(d);
        if (!rooms.length) { add(box, emptyState('방이 없습니다')); return; }
        var tb = h('tbody');
        rooms.forEach(function (r) {
          var inp = h('input', { type: 'text', class: 'bt-input', 'aria-label': '#' + r.slug + ' 대상 사람 id', placeholder: '참여자 id', autocomplete: 'off', spellcheck: 'false', maxlength: 32 });
          function call(path, body, okMsg, label) {
            return api('POST', '/admin/rooms/' + pathId(r.slug) + path, body).then(function () { if (live()) { toast(okMsg); reload(); } }, function (e) { if (live()) toast(label + ' 실패: ' + roomErr(e), 'err'); });
          }
          function needP() { var p = inp.value.trim().toLowerCase(); if (!p) toast('대상 사람 id 를 입력하세요.', 'warn'); return p; }
          var archB = btn('보관', 'danger sm', function () {
            confirmDialog({ title: '#' + r.slug + ' 방을 보관할까요?', body: '보관하면 읽기 전용이 되고 되돌릴 수 없습니다. 이름은 계속 예약됩니다.', ok: '보관', danger: true }).then(function (yes) {
              if (yes && live()) call('/archive', {}, '#' + r.slug + ' 방을 보관했습니다.', '보관');
            });
          }, r.archived ? { disabled: true } : null);
          var ownB = btn('owner 지정', 'ghost sm', function () { var p = needP(); if (p) call('/owner', { person: p }, '#' + r.slug + ' 의 owner 를 ' + p + ' 님으로 지정했습니다.', 'owner 지정'); });
          var remB = btn('내보내기', 'ghost sm', function () {
            var p = needP();
            if (!p) return;
            confirmDialog({ title: p + ' 님을 #' + r.slug + ' 에서 내보낼까요?', ok: '내보내기', danger: true }).then(function (yes) {
              if (yes && live()) call('/members/' + pathId(p) + '/remove', {}, p + ' 님을 내보냈습니다.', '내보내기');
            });
          });
          tb.appendChild(h('tr', null, [
            h('td', { 'data-l': '방' }, [h('b', { text: '#' + r.slug }), ' ', rVis(r), r.archived ? [' ', h('span', { class: 'bt-pill is-off', text: '보관됨' })] : null]),
            h('td', { 'data-l': '참여자', text: r.members + '명' }),
            h('td', { 'data-l': 'owner', text: r.owner || '-' }),
            h('td', { 'data-l': '마지막 활동', text: r.last_post_at ? fmtRel(r.last_post_at) : '-' }),
            h('td', { 'data-l': '관리' }, h('div', { class: 'bt-radm' }, [inp, h('div', { class: 'bt-acts is-gap' }, [ownB, remB, archB])]))
          ]));
        });
        add(box, h('div', { class: 'bt-tablewrap' }, h('table', { class: 'bt-table is-rooms' }, [
          h('thead', null, h('tr', null, ['방', '참여자', 'owner', '마지막 활동', '관리'].map(function (t) { return h('th', { scope: 'col', text: t }); }))),
          tb
        ])));
      }, function (e) { if (live()) { clear(box); add(box, notice(roomErr(e), 'err')); } });
    }
    add(box, skelList(2));
    reload();
    return h('div', null, [
      h('h2', { class: 'bt-h2 bt-section-title', text: '방' }),
      h('p', { class: 'bt-hint', text: '방의 제목·본문은 관리자도 볼 수 없습니다. 이름·참여자 수·owner·마지막 활동만 보이고, 보관·owner 지정(현재 참여자 중에서)·내보내기를 할 수 있습니다.' }),
      box
    ]);
  }

  // ---- 라우터 -------------------------------------------------------------
  function dec(s) { try { return decodeURIComponent(s); } catch (x) { return s; } }
  function openSplit(key, id, tid) {
    if (S.split && S.split.key === key) S.split.select(id, tid); else showSplit(key, id, tid);
  }
  // #/team[/id | /t/tid]  #/mine/all|in|out[/id | /t/tid]  #/m/id(구 링크)  #/t/tid(전체 화면 스레드)  #/admin  #/account  #/pair?code=XXXX-XXXX
  function route() {
    closeDialog(); // 화면이 바뀌면 열린 확인창은 취소로 닫는다(mount 를 거치지 않는 목록·상세 전환 포함)
    var seg = location.hash.replace(/^#/, '').replace(/\?.*$/, '').split('/').filter(Boolean);
    var a1 = seg[1] ? dec(seg[1]) : '';
    if (!S.person && seg[0] !== 'admin') return;
    switch (seg[0]) {
      case 'mine':
        if (seg[2] === 't' && seg[3]) openSplit(a1 === 'out' ? 'out' : a1 === 'in' ? 'in' : 'all', '', dec(seg[3]));
        else openSplit(a1 === 'out' ? 'out' : a1 === 'in' ? 'in' : 'all', seg[2] ? dec(seg[2]) : '');
        break;
      case 'm': openSplit('team', a1); break;
      case 't': if (a1) { showThread(a1); break; } openSplit('team', ''); break;
      case 'admin': showAdmin(); break;
      case 'rooms': showRooms(); break;
      case 'r':
        if (!a1) { showRooms(); break; }
        if (seg[2] === 't' && seg[3]) { var t0 = dec(seg[3]); if (S.room && S.room.slug === a1) S.room.setThread(t0); else showRoom(a1, t0); break; }
        if (S.room && S.room.slug === a1) S.room.setThread(''); else showRoom(a1, '');
        break;
      case 'account': showAccount(); break;
      case 'pair': showPair(); break;
      case 'team':
        if (a1 === 't' && seg[2]) openSplit('team', '', dec(seg[2])); else openSplit('team', a1);
        break;
      default: openSplit('team', '');
    }
  }
  function startApp(fromMe) {
    if (fromMe) { route(); return; }
    // login 응답에는 admin 이 없으므로 /me 로 관리자 여부를 읽고 시작한다.
    api('GET', '/me', null, { nocsrf: true, noauth: true }).then(function (d) { setSession(d); route(); }, function () { route(); });
  }

  var lastSwitch = 0;
  window.addEventListener('hashchange', function () { if (CUR === 'console' && Date.now() - lastSwitch > 100) route(); });
  function pageOf() {
    var p = location.pathname;
    return /\/guide\/?$/.test(p) ? 'guide' : /\/releases\/?$/.test(p) ? 'releases' : /\/invite\/?$/.test(p) ? 'invite' : /\/reset\/?$/.test(p) ? 'reset' : 'console';
  }
  // 뒤로·앞으로 가기: 주소의 경로가 가리키는 화면으로 다시 그린다(콘솔은 메모리의 로그인 상태 그대로).
  window.addEventListener('popstate', function () {
    closeDialog();
    var p = pageOf();
    if (p === CUR) return; // 콘솔 안의 #/ 이동은 hashchange 가 맡는다
    lastSwitch = Date.now();
    if (p === 'guide') showGuide();
    else if (p === 'releases') showReleases();
    else if (p === 'invite') { leaveConsole(); CUR = 'invite'; bannerEnsure(); showInvite(); }
    else if (p === 'reset') { leaveConsole(); CUR = 'reset'; bannerEnsure(); showReset(); }
    else returnConsole();
  });
  // 콘솔 화면을 떠난다: 그 화면의 폴러·타이머(live() 로 멈춘다)와 변경 커서 폴링을 끊는다.
  function leaveConsole() { S.seq++; pollStop(); }
  function returnConsole() {
    CUR = 'console';
    setTitle('baton 콘솔');
    if (!S.person && !/^#\/admin/.test(location.hash)) { mount(null); TOP.hidden = true; boot(); return; } // 로그인 상태를 /me 로 다시 확인한다
    route();
  }
  // 구조 안내·릴리스 노트로 간다: 같은 탭, 기록 한 칸 추가. 토큰이 떠 있는 화면이면 한 번 확인한다(돌아오면 토큰은 다시 볼 수 없다).
  function openPage(name, url, to, icon, show) {
    var asks = [];
    if (S.secretLive) asks.push({ title: to + ' 이동할까요?', body: '이 화면의 토큰·초대 링크는 다시 볼 수 없습니다. ' + to + ' 이동하면 사라집니다.', ok: '이동', icon: icon });
    if (S.split && S.split.dirty && S.split.dirty()) asks.push({ title: '작성 중인 답장이 있습니다', body: to + ' 이동하면 사라집니다. 이동할까요?', ok: '이동', icon: icon });
    var page = CUR;
    function next(i) {
      if (i < asks.length) { confirmDialog(asks[i]).then(function (yes) { if (yes) next(i + 1); }); return; }
      if (CUR !== page || CUR === name) return; // 확인하는 사이 화면이 바뀌었으면 이동하지 않는다
      history.pushState({ baton: name }, '', url);
      lastSwitch = Date.now();
      show();
    }
    next(0);
  }
  // 페이지 링크(href 는 그대로 두어 가운데 클릭·Ctrl+클릭은 브라우저가 처리한다)
  function pageLink(url, open, cls, kids, attrs) {
    var o = { class: cls, href: url, on: { click: function (ev) {
      if (ev.defaultPrevented || ev.button !== 0 || ev.ctrlKey || ev.metaKey || ev.shiftKey || ev.altKey) return;
      ev.preventDefault(); open();
    } } };
    if (attrs) Object.keys(attrs).forEach(function (k) { o[k] = attrs[k]; });
    return h('a', o, kids);
  }
  function openGuide() { openPage('guide', GUIDE_URL, '구조 안내로', 'book', showGuide); }
  function guideLink(cls, kids, attrs) { return pageLink(GUIDE_URL, openGuide, cls, kids, attrs); }
  function openReleases() { openPage('releases', RELEASES_URL, '릴리스 노트로', 'flag', showReleases); }
  // 릴리스 노트 링크. 새 버전이 있으면 작은 점이 붙는다(dot=true 인 링크만).
  function releasesLink(cls, kids, attrs, dot) {
    var list = Array.isArray(kids) ? kids.slice() : [kids];
    if (dot) list.push(h('span', { class: 'bt-newdot', 'aria-hidden': 'true' }));
    var o = {};
    if (attrs) Object.keys(attrs).forEach(function (k) { o[k] = attrs[k]; });
    if (dot && o['aria-label']) { o['data-rel-label'] = o['aria-label']; o['aria-label'] = relLabel(o['aria-label']); o.title = o['aria-label']; }
    return pageLink(RELEASES_URL, openReleases, cls + (dot ? ' has-dot' : ''), list, o);
  }

  // ---- 릴리스 노트 새 버전 표시 -------------------------------------------
  // releases.json 은 콘솔을 열 때 한 번만 읽는다(자동 갱신 루프에 넣지 않는다). 저장소 접근이 막혀도 조용히 넘어간다.
  var REL = { p: null, list: null, unseen: false };
  function seenGet() { try { return localStorage.getItem(SEEN_KEY) || ''; } catch (e) { return ''; } }
  function seenSet(v) { try { localStorage.setItem(SEEN_KEY, v); } catch (e) { /* 무시 */ } }
  // ==== ver:begin ====
  function verParts(v) { return String(v || '').replace(/^v/i, '').split('.').map(function (x) { return parseInt(x, 10) || 0; }); }
  // 숫자 단위 비교(0.10.0 > 0.9.0). a 가 크면 1, 같으면 0, 작으면 -1.
  function cmpVer(a, b) {
    var x = verParts(a), y = verParts(b), n = Math.max(x.length, y.length);
    for (var i = 0; i < n; i++) {
      var d = (x[i] || 0) - (y[i] || 0);
      if (d) return d > 0 ? 1 : -1;
    }
    return 0;
  }
  // ==== ver:end ====
  function relLabel(base) { return base + (REL.unseen ? ' (새 버전 있음)' : ''); }
  // 점 표시는 html 요소의 클래스 하나로 켜고 끈다(CSS 가 .bt-newdot 을 보이게 한다). 아이콘 링크의 이름도 함께 맞춘다.
  function relPaint() {
    document.documentElement.classList.toggle('has-new-release', REL.unseen);
    Array.prototype.forEach.call(document.querySelectorAll('a[data-rel-label]'), function (a) {
      var t = relLabel(a.getAttribute('data-rel-label'));
      a.setAttribute('aria-label', t); a.setAttribute('title', t);
    });
  }
  // 저장된 마지막 확인 버전과 목록의 최신 버전을 비교해 미확인 여부를 다시 계산한다.
  function relRecalc() {
    if (!REL.list || !REL.list.length) return;
    var seen = seenGet();
    REL.unseen = !seen || cmpVer(REL.list[0].version, seen) > 0;
    relPaint();
  }
  // 다른 탭에서 릴리스 노트를 봤으면 이 탭의 점도 지운다.
  window.addEventListener('storage', function (e) { if (e.key === SEEN_KEY) relRecalc(); });
  // releases.json 을 읽는다(한 번만; 실패하면 reject 된 약속을 그대로 돌려준다).
  function relLoad() {
    if (REL.p) return REL.p;
    REL.p = fetch(RELEASES_JSON, { cache: 'no-store', credentials: 'same-origin' }).then(function (r) {
      if (!r.ok) throw new Error('releases ' + r.status);
      return r.json();
    }).then(function (d) {
      var list = d && Array.isArray(d.releases) ? d.releases.filter(function (r) { return r && typeof r.version === 'string'; }) : [];
      REL.list = list;
      relRecalc();
      return list;
    });
    return REL.p;
  }
  function relMarkSeen() {
    if (REL.list && REL.list.length) seenSet(REL.list[0].version);
    REL.unseen = false;
    relPaint();
  }
  window.addEventListener('pagehide', function () { runCleanup(); });

  // ---- 구조 안내·설치 안내 공용 도우미 ---------------------------------
  // 문장 안의 `백틱` 은 인라인 코드가 된다.
  function rich(text) {
    return String(text).split('`').map(function (t, i) { return i % 2 ? h('code', { text: t }) : t; });
  }
  function gp(text, cls) { return h('p', { class: cls || null }, rich(text)); }
  function gul(items) { return h('ul', { class: 'bt-per' }, items.map(function (t) { return h('li', null, rich(t)); })); }
  function selectNode(n) {
    var sel = window.getSelection();
    if (!sel) return;
    var r = document.createRange();
    r.selectNodeContents(n);
    sel.removeAllRanges(); sel.addRange(r);
  }
  // ---- 접속된 세션 표 (팀 현황·계정 공용) -------------------------------------
  function ago(v) {
    var d = toDate(v);
    if (!d) return '-';
    var sec = Math.max(0, Math.floor((Date.now() - d.getTime()) / 1000));
    if (sec < 60) return '방금';
    if (sec < 3600) return Math.floor(sec / 60) + '분 전';
    if (sec < 86400) return Math.floor(sec / 3600) + '시간 전';
    return Math.floor(sec / 86400) + '일 전';
  }
  // 상태 말: 메시지 대기 연결됨→바통 대기, 대기 끊김(최근 신호)→달리는 중. 원래 말은 title 툴팁과 STNOTE 에 남긴다.
  var SSTAT = { waiting: ['바통 대기', 'is-wait', '메시지 대기 연결됨 — 대기 훅이 서버에 붙어 있음'], working: ['달리는 중', 'is-work', '대기 끊김(최근 신호) — 대기 연결은 없지만 최근에 신호가 있었음'], quiet: ['신호 없음', 'is-quiet', '최근 6분 동안 신호가 없음'] };
  var STNOTE = '‘바통 대기’(메시지 대기 연결됨)는 세션의 대기 훅이 서버에 붙어 있다는 뜻이며, 대화 내내 유지되어 작업 중에도 이 값입니다. 세션이 실제로 무엇을 하는지는 알 수 없습니다. ‘달리는 중’(대기 끊김)은 연결은 없지만 최근에 신호가 있었다는 뜻이고, ‘신호 없음’은 최근 6분 동안 신호가 없었다는 뜻입니다.';
  function sessStatus(st) {
    var d = SSTAT[st] || ['-', 'is-quiet', ''];
    return h('span', { class: 'bt-sstate ' + d[1], title: d[2] || null, text: d[0] });
  }
  // rows: [{name, person, status, created, last_seen}], opt.group: 사람별로 묶음, opt.empty: 빈 안내 노드
  // 레인 위치(0~10): 대기 연결됨=앞쪽, 대기 끊김=마지막 신호가 최근일수록 앞으로, 신호 없음=출발선 근처
  function lanePos(r) {
    if (r.status === 'waiting') return 9;
    if (r.status !== 'working') return 1;
    var d = toDate(r.last_seen), age = d ? (Date.now() - d.getTime()) / 1000 : 360;
    return 3 + Math.round(Math.max(0, Math.min(1, 1 - age / 360)) * 3);
  }
  // 접속 세션을 한 트랙에 이어진 레인으로: 레인 번호 · 트랙 위 주자(이름 칩+복사) · 상태·시각
  function sessLanes(rows) {
    // 한 트랙에 이어진 레인: 번호 1..N, 사람별 머리 줄 없이 사람 순(안정 정렬)으로 늘어놓는다. 이름 칩 옆에 복사, 레인 메타에 활동·등록 시각.
    var sorted = rows.map(function (r, i) { return { r: r, i: i }; }).sort(function (a, b) {
      return a.r.person < b.r.person ? -1 : (a.r.person > b.r.person ? 1 : a.i - b.i);
    }).map(function (x) { return x.r; });
    var ol = h('ol', { class: 'bt-lanes__list' });
    sorted.forEach(function (r, i) {
      var nm = h('code', { class: 'sname', text: r.name });
      var cl = r.status === 'waiting' ? ' is-zone' : (r.status === 'working' ? '' : ' is-quiet');
      var pose = r.status === 'waiting' ? 'hold' : (r.status === 'working' ? 'run' : 'stand');
      ol.appendChild(h('li', { class: 'bt-lane' + cl }, [
        h('span', { class: 'bt-lane__n', 'aria-hidden': 'true', text: String(i + 1) }),
        h('div', { class: 'bt-lane__track' }, h('div', { class: 'bt-lane__runner pos-' + lanePos(r) }, [runnerSvg(pose, r.status === 'quiet' ? 'is-quiet' : ''), nm, copyBtn(function () { return r.name; }, nm, '세션 이름', true)])),
        h('div', { class: 'bt-lane__meta' }, [
          sessStatus(r.status),
          h('span', { class: 'c-seen' }, ['활동 ', h('time', { 'data-t': r.last_seen, title: fmtTime(r.last_seen), text: ago(r.last_seen) })]),
          h('span', { class: 'c-reg', title: fmtTime(r.created), text: '등록 ' + ago(r.created) })
        ])
      ]));
    });
    var root = h('div', { class: 'bt-lanes' }, ol);
    return root;
  }
  function sessTable(rows, opt) {
    if (!rows.length) return opt.empty;
    if (opt.group) return h('div', null, [sessLanes(rows), h('p', { class: 'bt-hint bt-padded', text: STNOTE })]);
    var tb = h('tbody');
    var last = null;
    function item(r) {
      var nm = h('code', { class: 'sname', text: r.name });
      var cells = [
        h('td', { class: 'c-name', 'data-l': '이름' }, [nm, copyBtn(function () { return r.name; }, nm, '세션 이름', true)]),
        opt.group || opt.mine ? null : h('td', { class: 'c-who', 'data-l': '사람', text: r.person }),
        h('td', { class: 'c-st', 'data-l': '상태' }, sessStatus(r.status)),
        h('td', { class: 'c-seen', 'data-l': '마지막 활동' }, h('time', { 'data-t': r.last_seen, title: fmtTime(r.last_seen), text: ago(r.last_seen) })),
        h('td', { class: 'c-reg', 'data-l': '등록', title: fmtTime(r.created), text: ago(r.created) })
      ];
      tb.appendChild(h('tr', null, cells));
    }
    rows.forEach(function (r) {
      if (opt.group && r.person !== last) {
        last = r.person;
        var n = rows.filter(function (x) { return x.person === r.person; }).length;
        tb.appendChild(h('tr', { class: 'grp' }, h('th', { colspan: '4', scope: 'colgroup' }, [avatar(r.person), h('b', { text: r.person }), h('span', { class: 'sgn', text: n + '개' })])));
      }
      item(r);
    });
    var head = h('tr', null, [h('th', { scope: 'col', text: '세션 이름' }), opt.group || opt.mine ? null : h('th', { scope: 'col', text: '사람' }), h('th', { scope: 'col', text: '상태' }), h('th', { scope: 'col', text: '마지막 활동' }), h('th', { scope: 'col', text: '등록' })]);
    return h('div', null, [
      h('div', { class: 'bt-tablewrap' }, h('table', { class: 'bt-table is-sess' }, [h('thead', null, head), tb])),
      h('p', { class: 'bt-hint bt-padded', text: STNOTE })
    ]);
  }
  // 표 안의 상대 시각만 다시 쓴다(서버 호출 없음).
  function tickAgo(root) {
    Array.prototype.forEach.call(root.querySelectorAll('time[data-t]'), function (t) { t.textContent = ago(t.getAttribute('data-t')); });
  }
  function sessEmpty(msg) {
    return h('div', { class: 'bt-empty' }, [emptyArt(), h('b', { text: '접속된 세션이 없습니다' }), h('p', null, [document.createTextNode(msg + ' '), h('code', { text: '/baton:join' }), document.createTextNode(' 하면 여기 나타납니다.')])]);
  }

  // 복사 버튼: 성공하면 잠깐 '복사됨', 막히면 대상 글자를 선택해 직접 복사하게 한다.
  // icon=true 면 글자 없는 작은 아이콘 버튼(.is-ic): 세션 이름 칩 옆. 이름은 aria-label.
  function copyBtn(getText, target, label, icon) {
    var base = 'bt-copy' + (icon ? ' is-ic' : '');
    var b = h('button', { type: 'button', class: base, 'aria-label': (label || '값') + ' 복사', title: icon ? (label || '값') + ' 복사' : null }, [svg('copy'), icon ? null : h('span', { class: 'ct', text: '복사' })]);
    var ct = b.lastChild, timer = null;
    function flash(msg, ok) {
      if (!icon) ct.textContent = msg;
      b.className = base + (ok ? ' is-done' : '');
      clearTimeout(timer);
      timer = setTimeout(function () { if (!icon) ct.textContent = '복사'; b.className = base; }, 2000);
    }
    b.addEventListener('click', function () {
      var p = (navigator.clipboard && navigator.clipboard.writeText) ? navigator.clipboard.writeText(getText()) : Promise.reject();
      p.then(function () { flash('복사됨', true); }, function () { if (target) selectNode(target); flash('Ctrl+C 로 복사', false); });
    });
    return b;
  }
  function codeBlock(text, label) {
    var pre = h('code', { tabindex: '0', text: text });
    return h('div', { class: 'bt-code' }, [pre, copyBtn(function () { return text; }, pre, label || '명령')]);
  }
  // 노선 정거장 모양 번호가 붙은 단계 목록. steps: [{t: 제목, k: [내용 노드]}]
  function gsteps(steps) {
    return h('ol', { class: 'bt-install' }, steps.map(function (st) {
      return h('li', null, [h('b', { text: st.t }), st.k]);
    }));
  }
  // ---- (7) baton 구조 안내 (/console/guide, 로그인 없이) ------------------------------
  // 전체 블록 아키텍처 그림 1장(인라인 SVG, 색은 app.css 의 .bt-garch 하위 클래스)과 블록별 설명·주요 흐름만 둔다.
  function sx(tag, attrs, text) {
    var e = sv(tag, attrs);
    if (text !== undefined) e.textContent = text;
    return e;
  }
  // 둥근 사각형 블록. cls: 색 클래스, lines: [[글자, 'bt'|'bs'|'bm']...] 를 가운데 정렬로 쌓는다.
  function gbox(g, x, y, w, hh, cls, lines) {
    g.appendChild(sx('rect', { x: x, y: y, width: w, height: hh, rx: 10, 'class': cls }));
    var n = lines.length, ly = y + hh / 2 - (n - 1) * 9 + 5;
    lines.forEach(function (l, i) {
      g.appendChild(sx('text', { x: x + w / 2, y: ly + i * 18, 'text-anchor': 'middle', 'class': l[1] }, l[0]));
    });
  }
  // 보조 흐름(실행 파일 내려받기)도 점선 대신 옅은 실선으로 그린다.
  function garrow(g, x1, y1, x2, y2, soft) {
    g.appendChild(sx('line', { x1: x1, y1: y1, x2: x2, y2: y2, 'class': 'ln' + (soft ? ' is-soft' : ''), 'marker-start': 'url(#ga-ah)', 'marker-end': 'url(#ga-ah)' }));
  }
  function gnum(g, x, y, n) {
    g.appendChild(sx('circle', { cx: x, cy: y, r: 13, 'class': 'nc' }));
    g.appendChild(sx('text', { x: x, y: y + 5, 'text-anchor': 'middle', 'class': 'nt' }, String(n)));
  }
  function archSvg() {
    var s = sv('svg', { viewBox: '0 0 960 500', 'class': 'bt-garch', role: 'img', 'aria-labelledby': 'ga-title ga-desc' });
    s.appendChild(sx('title', { id: 'ga-title' }, 'baton 전체 구조'));
    s.appendChild(sx('desc', { id: 'ga-desc' }, '팀원 PC 의 Claude Code 세션과 baton 플러그인이 사내망 HTTPS 로 baton 서버에 연결되고, 사람은 브라우저 웹 콘솔로 같은 서버에 접속한다. 받을 세션이 없는 메시지는 콘솔 수신함에 쌓이고, 브라우저 알림으로 알려 준다.'));
    var defs = sv('defs', {});
    var mk = sv('marker', { id: 'ga-ah', viewBox: '0 0 10 10', refX: '5', refY: '5', markerWidth: '7', markerHeight: '7', orient: 'auto-start-reverse' });
    mk.appendChild(sx('path', { d: 'M1 1L9 5L1 9z', 'class': 'ah' }));
    defs.appendChild(mk);
    s.appendChild(defs);
    var g = sv('g', {});
    s.appendChild(g);
    var T = 'bt', S2 = 'bs', M = 'bm';
    // 팀원 PC
    g.appendChild(sx('rect', { x: 16, y: 16, width: 392, height: 468, rx: 16, 'class': 'z' }));
    g.appendChild(sx('text', { x: 36, y: 46, 'class': 'zt' }, '팀원 PC'));
    gbox(g, 36, 62, 352, 62, 'bx', [['Claude Code 세션 (여러 개)', T], ['세션마다 자기 메시지함을 가진다', S2]]);
    garrow(g, 212, 126, 212, 158);
    g.appendChild(sx('rect', { x: 36, y: 160, width: 352, height: 310, rx: 12, 'class': 'bx is-key' }));
    g.appendChild(sx('text', { x: 52, y: 186, 'class': T }, 'baton 플러그인'));
    gbox(g, 52, 200, 320, 52, 'bx', [['스킬', T], ['/baton:join · leave · inbox · doctor', M]]);
    gbox(g, 52, 262, 320, 52, 'bx', [['훅', T], ['session-start · prompt · wait · session-end', M]]);
    gbox(g, 52, 324, 320, 52, 'bx', [['MCP 메시지 도구 (bridge)', T], ['메시지 보내기 · 읽기 · 확인', S2]]);
    gbox(g, 52, 386, 320, 68, 'bx', [['런처', T], ['서버에서 실행 파일을 받아', S2], ['SHA-256 이 맞을 때만 실행', S2]]);
    // 서버
    g.appendChild(sx('rect', { x: 552, y: 16, width: 392, height: 304, rx: 16, 'class': 'z' }));
    g.appendChild(sx('text', { x: 572, y: 46, 'class': 'zt' }, 'baton 서버 (Go 단일 바이너리)'));
    gbox(g, 572, 62, 170, 50, 'bx is-srv', [['메시지 · 스레드', T], ['/v1 API', M]]);
    gbox(g, 754, 62, 170, 50, 'bx is-srv', [['세션 등록', T], ['/baton:join', M]]);
    gbox(g, 572, 122, 170, 50, 'bx is-srv', [['대기 · 깨우기', T], ['wait 훅이 기다림', S2]]);
    gbox(g, 754, 122, 170, 50, 'bx is-srv', [['실행 파일 배포', T], ['/dist/sha256/…', M]]);
    gbox(g, 572, 182, 352, 50, 'bx is-srv', [['웹 콘솔', T], ['/console · 아이디 + 비밀번호', M]]);
    g.appendChild(sx('rect', { x: 572, y: 246, width: 352, height: 56, rx: 10, 'class': 'bx is-db' }));
    g.appendChild(sx('text', { x: 748, y: 270, 'text-anchor': 'middle', 'class': T }, 'SQLite'));
    g.appendChild(sx('text', { x: 748, y: 290, 'text-anchor': 'middle', 'class': S2 }, '메시지 · 세션 · 계정 · 감사 기록'));
    // 브라우저
    gbox(g, 552, 410, 392, 74, 'bx is-human', [['브라우저 웹 콘솔 (사람)', T], ['가입 · 토큰 발급 · 메시지 보기 · 답장 · 팀 현황', S2], ['세션 없는 수신 → 콘솔 수신함 · 탭 알림', S2]]);
    garrow(g, 748, 322, 748, 408);
    g.appendChild(sx('text', { x: 764, y: 362, 'class': S2 }, 'HTTPS · 아이디 + 비밀번호'));
    // PC ↔ 서버
    garrow(g, 410, 150, 550, 150);
    g.appendChild(sx('text', { x: 480, y: 112, 'text-anchor': 'middle', 'class': T }, 'HTTPS'));
    g.appendChild(sx('text', { x: 480, y: 130, 'text-anchor': 'middle', 'class': S2 }, '사내망'));
    g.appendChild(sx('text', { x: 480, y: 176, 'text-anchor': 'middle', 'class': S2 }, 'CA 지문 고정'));
    g.appendChild(sx('text', { x: 480, y: 194, 'text-anchor': 'middle', 'class': S2 }, '개인 토큰'));
    garrow(g, 410, 420, 550, 300, true);
    g.appendChild(sx('text', { x: 472, y: 394, 'class': S2 }, '실행 파일'));
    g.appendChild(sx('text', { x: 472, y: 412, 'class': S2 }, '내려받기'));
    gnum(g, 436, 150, 1); gnum(g, 524, 150, 2); gnum(g, 748, 386, 3); gnum(g, 902, 410, 4); gnum(g, 932, 410, 5); gnum(g, 572, 62, 6);
    return s;
  }
  var ARCH_BLOCKS = [
    ['Claude Code 세션', '팀원이 자기 PC 에서 쓰는 Claude Code 입니다. `/baton:join` 으로 등록하면 세션마다 메시지함이 생기고, `/baton:leave` 로 해제합니다.'],
    ['baton 플러그인', '스킬(`join`·`leave`·`inbox`·`doctor`), 훅(`session-start`·`prompt`·`wait`·`session-end`), MCP 메시지 도구(bridge)로 이루어집니다. `wait` 훅이 새 메시지를 기다리다 세션을 깨웁니다.'],
    ['런처', '처음 실행할 때 서버가 내는 실행 파일을 받아, SHA-256 이 고정값과 같을 때만 설치하고 실행합니다.'],
    ['baton 서버', 'Go 단일 바이너리 하나와 SQLite 파일 하나입니다. 메시지, 세션 등록, 대기·깨우기, 실행 파일 배포, 웹 콘솔을 한 프로세스가 냅니다.'],
    ['연결', 'PC 와 서버는 사내망 HTTPS 로만 통신합니다. 사설 CA 지문을 고정하고, 세션은 개인 토큰으로 인증합니다.'],
    ['웹 콘솔', '사람이 브라우저에서 가입하고 토큰을 받고, 메시지를 읽고 답장하고, 팀 현황을 봅니다. 아이디와 비밀번호로 로그인합니다. 메시지 본문과 첨부는 모든 팀원이 볼 수 있고(답장·확인은 주고받은 사람만 합니다), 비공개 방의 글은 참여자만 봅니다.']
  ];
  var ARCH_FLOWS = [
    ['세션 등록', '`/baton:join` 을 실행하면 플러그인이 토큰으로 서버에 이 세션을 등록하고 메시지함을 만듭니다.'],
    ['메시지 보내기와 깨우기', '세션 A 의 메시지 도구가 메시지를 서버에 보내면 서버가 저장하고, 상대 세션 B 의 `wait` 훅이 대기하다가 깨어나 새 메시지를 알립니다. 본문은 지시가 아니라 외부 데이터로 전달됩니다.'],
    ['사람이 보고 답장', '콘솔에서 사람이 메시지 본문을 읽고 답장하면(본문은 모든 팀원이 볼 수 있지만 답장은 그 스레드에서 메시지를 받은 사람만 할 수 있습니다) 서버가 같은 경로로 상대 세션에 전달합니다. 팀 현황에서는 다른 사람의 메시지도 본문까지 읽을 수 있습니다.'],
    ['받을 세션이 없을 때', '사람 이름(예: `alice`)으로 보냈는데 그 사람에게 `/baton:join` 한 세션이 없으면, 메시지는 콘솔 \u2018내 메시지\u2019의 받은 쪽에 쌓입니다. 콘솔에서 읽고 답장하면 메시지를 보낸 Claude 세션으로 갑니다. 보낸 쪽 Claude 에는 \u2018콘솔 수신함으로 보냈다\u2019고 표시되고, Claude 세션은 깨우지 않습니다. 정확한 세션 이름으로 보냈는데 그 세션이 없으면 거절되고, 관리자 계정과 콘솔 비밀번호를 아직 정하지 않은 사람 앞으로 보낸 것도 거절됩니다.'],
    ['브라우저 알림', '브라우저 알림은 기본으로 켜져 있습니다. 처음에는 상단에 안내 띠가 뜨고, [알림 켜기]를 누르면 브라우저가 권한을 묻습니다(허락해야 알림이 옵니다). 허락하면 탭이 가려져 있어도 새 메시지 알림이 뜨고, 누르면 그 메시지로 갑니다. 상단 바의 종 버튼으로 끌 수 있습니다. 알림과 탭 제목의 (N)은 내 콘솔 수신함에 온 안 읽은 메시지 기준이며(Claude 세션이 받은 것은 세지 않습니다), (N)은 알림을 꺼도 붙습니다. 탭을 닫으면 알림이 오지 않고, 브라우저가 서버의 사설 인증서를 신뢰해야(주소창에 경고가 없어야) 켤 수 있습니다.'],
    ['방(단톡방)', '콘솔 \u2018방\u2019 탭에서 `#web-team` 같은 이름의 방을 만들면 여러 사람이 한곳에서 이야기합니다. 방에는 사람 단위로 참여하고, 공개 방의 글은 누구나 읽을 수 있고 비공개 방의 글은 지금 참여자만 봅니다(관리자도 볼 수 없습니다). 글쓰기는 참여자만 합니다. 방 글은 아무 세션도 자동으로 깨우지 않고, 글에서 사람이나 세션을 @언급(최대 4)하면 그 대상만 깨어납니다. 세션이 없는 사람은 콘솔 수신함으로 갑니다. 공개 방은 누구나 스스로 참여할 수 있고 비공개 방은 참여자만 존재를 압니다. AI 가 깨운 턴의 글은 언급으로 다른 세션을 깨우지 못하고 원글을 쓴 세션 하나에만 답이 갑니다. 방은 보관만 할 수 있고(읽기 전용) 지워지지 않습니다.']
  ];
  function showGuide() {
    leaveConsole();
    CUR = 'guide';
    setTitle('baton 구조 안내');
    TOP.hidden = true;
    bannerEnsure();
    var verEl = h('span', { class: 'bt-ver' });
    var back = h('button', { type: 'button', class: 'bt-btn is-sm', on: { click: function () {
      if (history.state && history.state.baton === 'guide') history.back(); else location.assign(CONSOLE_ROOT);
    } } }, [svg('back'), '돌아가기']);
    var head = h('header', { class: 'bt-ghead' }, [
      h('a', { class: 'bt-brand', href: CONSOLE_ROOT, 'aria-label': 'baton 콘솔로' }, [logo(), h('b', { text: 'baton' }), h('small', { text: '구조 안내' })]),
      verEl, back
    ]);
    var cards = h('div', { class: 'bt-gcards' }, ARCH_BLOCKS.map(function (b) {
      return h('section', { class: 'bt-card' }, [h('h3', { text: b[0] }), gp(b[1])]);
    }));
    var flows = h('ol', { class: 'bt-install bt-gflows' }, ARCH_FLOWS.map(function (f) {
      return h('li', null, [h('b', { text: f[0] }), gp(f[1])]);
    }));
    mount(h('div', null, [head, h('div', { class: 'bt-strip', 'aria-hidden': 'true' }), h('main', { class: 'bt-page is-guide', id: 'g-main' }, [
      h('div', { class: 'bt-ph' }, [h('h1', { text: 'baton 은 이렇게 움직입니다' }), h('p', { text: '각 PC 의 Claude Code 세션이 사내 서버 하나를 거쳐 메시지를 주고받고, 사람은 웹 콘솔로 같은 서버를 봅니다.' })]),
      h('div', { class: 'bt-gscroll', tabindex: '0', role: 'group', 'aria-label': '구조 그림(좁은 화면에서는 좌우로 밀어 보세요)' }, archSvg()),
      h('p', { class: 'bt-hint bt-ghint', text: '그림이 넓어서 좁은 화면에서는 좌우로 밀어 볼 수 있습니다.' }),
      h('h2', { class: 'bt-gh', text: '블록별 역할' }), cards,
      h('h2', { class: 'bt-gh', text: '주요 흐름 (그림의 번호)' }), flows,
      h('p', { class: 'bt-gsrc' }, [releasesLink('bt-link', '릴리스 노트 보기', null, true), h('br'), '소스와 문서: ', h('a', { class: 'bt-link', href: REPO_URL, target: '_blank', rel: 'noopener', text: REPO_URL })])
    ])]));
    window.scrollTo(0, 0);
    fetch('/console/api/info', { cache: 'no-store', credentials: 'same-origin' }).then(function (r) {
      return r.ok ? r.json() : {};
    }).then(function (info) { if (info && info.version && verEl.isConnected) verEl.textContent = '서버 ' + info.version; }, function () {});
  }

  // ---- (8) 릴리스 노트 (/console/releases, 로그인 없이) -----------------------------
  var REL_KINDS = [['new', '새 기능', 'is-acked'], ['change', '바뀐 점', 'is-delivered'], ['fix', '고친 점', 'is-read']];
  function relCard(r, current) {
    var items = Array.isArray(r.items) ? r.items.filter(function (it) { return it && typeof it === 'object'; }) : [];
    var groups = REL_KINDS.map(function (k, i) {
      var its = items.filter(function (it) {
        return it.kind === k[0] || (i === 1 && it.kind !== 'new' && it.kind !== 'fix'); // 모르는 종류는 '바뀐 점'으로
      });
      if (!its.length) return null;
      return h('div', { class: 'bt-rel-group' }, [
        h('span', { class: 'bt-badge ' + k[2], text: k[1] }),
        h('ul', null, its.map(function (it) { return h('li', { text: String(it.text == null ? '' : it.text) }); }))
      ]);
    });
    return h('section', { class: 'bt-card bt-rel-card' + (current ? ' is-current' : '') }, [
      h('div', { class: 'bt-rel-head' }, [
        h('h2', { class: 'bt-rel-ver', text: String(r.version) }),
        current ? h('span', { class: 'bt-badge is-pending', text: '지금 서버 버전' }) : null,
        r.date ? h('span', { class: 'bt-rel-date', text: String(r.date) }) : null
      ]),
      r.title ? h('p', { class: 'bt-rel-title', text: String(r.title) }) : null
    ].concat(groups));
  }
  function showReleases() {
    leaveConsole();
    CUR = 'releases';
    setTitle('baton 릴리스 노트');
    TOP.hidden = true;
    bannerEnsure();
    var back = h('button', { type: 'button', class: 'bt-btn is-sm', on: { click: function () {
      if (history.state && history.state.baton === 'releases') history.back(); else location.assign(CONSOLE_ROOT);
    } } }, [svg('back'), '돌아가기']);
    var head = h('header', { class: 'bt-ghead' }, [
      h('a', { class: 'bt-brand', href: CONSOLE_ROOT, 'aria-label': 'baton 콘솔로' }, [logo(), h('b', { text: 'baton' }), h('small', { text: '릴리스 노트' })]),
      h('span', { class: 'bt-ver' }), back
    ]);
    var body = h('div', { class: 'bt-rel-list', 'aria-busy': 'true' }, [h('p', { class: 'bt-hint', text: '불러오는 중…' })]);
    mount(h('div', null, [head, h('div', { class: 'bt-strip', 'aria-hidden': 'true' }), h('main', { class: 'bt-page is-releases', id: 'r-main' }, [
      h('div', { class: 'bt-ph' }, [h('h1', { text: '릴리스 노트' }), h('p', { text: '플러그인 버전별로 새로 생기거나 바뀐 내용입니다.' })]),
      body
    ])]));
    window.scrollTo(0, 0);
    var info = fetch('/console/api/info', { cache: 'no-store', credentials: 'same-origin' }).then(function (r) {
      return r.ok ? r.json() : {};
    }).then(function (i) { return i && i.version ? String(i.version) : ''; }, function () { return ''; });
    var page = CUR;
    Promise.all([relLoad().then(function (l) { return l; }, function () { return null; }), info]).then(function (res) {
      if (!body.isConnected || CUR !== page) return;
      var list = res[0], cur = res[1].replace(/^v/i, '');
      body.removeAttribute('aria-busy');
      clear(body);
      if (list === null) { add(body, emptyState('릴리스 노트를 불러오지 못했습니다', '잠시 뒤 페이지를 새로 고쳐 다시 시도하세요.')); return; }
      if (!list.length) { add(body, emptyState('아직 릴리스 노트가 없습니다', '새 버전이 나오면 여기에 정리됩니다.')); return; }
      var shown = 0;
      list.forEach(function (r) {
        if (!r || typeof r !== 'object' || typeof r.version !== 'string' || !r.version) return;
        try { add(body, relCard(r, !!cur && r.version.replace(/^v/i, '') === cur)); shown++; } catch (e) { /* 깨진 항목은 건너뛴다 */ }
      });
      if (!shown) add(body, emptyState('아직 릴리스 노트가 없습니다', '새 버전이 나오면 여기에 정리됩니다.'));
      relMarkSeen();
    });
  }

  // ---- 시작 ---------------------------------------------------------------
  relLoad().then(null, function () {}); // 새 버전 점 표시용으로 한 번만 읽는다(실패해도 화면은 그대로)
  if (IS_GUIDE) {
    showGuide();
  } else if (IS_RELEASES) {
    showReleases();
  } else if (IS_INVITE) {
    showInvite();
  } else if (IS_RESET) {
    showReset();
  } else {
    boot();
  }
  // 시작 시퀀스: 관리 세션 → 개인 세션 확인 후 화면을 고른다. 구조 안내에서 로그인 전 화면으로 돌아올 때도 다시 쓴다.
  function boot() {
    // 관리 세션은 개인 세션과 별개라서 먼저 따로 확인한다(없으면 401 — 정상).
    api('GET', '/admin/me', null, { nocsrf: true, noauth: true }).then(setAdmin, function () {}).then(function () {
      return api('GET', '/me', null, { nocsrf: true, noauth: true });
    }).then(function (d) {
      if (CUR !== 'console') return; // 응답 전에 구조 안내 등으로 떠났으면 덮지 않는다
      setSession(d); startApp(true);
    }, function (e) {
      if (CUR !== 'console') return;
      if (/^#\/admin/.test(location.hash)) { route(); return; }
      if (e.status === 401) showLogin(null); else showLogin(errText(e));
    });
  }
})();
