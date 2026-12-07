// 마크다운 파서 구간(md:begin~md:end)을 최소 DOM 대역 위에서 돌려 동작을 확인한다. 사용: node mdharness.js <app.js 경로>
// 실패한 항목을 한 줄씩 출력하고, 하나라도 있으면 종료 코드 1 로 끝난다.
'use strict';
const fs = require('fs');
const vm = require('vm');

class N {
  constructor(t, tag) { this.nodeType = t; this.tagName = tag ? tag.toUpperCase() : undefined; this.childNodes = []; this.parentNode = null; this.attrs = {}; this.className = ''; this._t = ''; }
  get firstChild() { return this.childNodes[0] || null; }
  appendChild(c) { if (c.parentNode) c.parentNode.removeChild(c); c.parentNode = this; this.childNodes.push(c); return c; }
  insertBefore(c, ref) {
    if (ref === null || ref === undefined) return this.appendChild(c);
    if (c.parentNode) c.parentNode.removeChild(c);
    const i = this.childNodes.indexOf(ref); c.parentNode = this; this.childNodes.splice(i, 0, c); return c;
  }
  removeChild(c) { this.childNodes.splice(this.childNodes.indexOf(c), 1); c.parentNode = null; return c; }
  contains(o) { while (o) { if (o === this) return true; o = o.parentNode; } return false; }
  setAttribute(k, v) { this.attrs[k] = String(v); }
}
Object.defineProperty(N.prototype, 'textContent', {
  set(v) { if (this.nodeType === 3) { this._t = v; return; } this.childNodes = []; if (v) { const t = new N(3); t._t = v; t.parentNode = this; this.childNodes.push(t); } },
  get() { return this.nodeType === 3 ? this._t : this.childNodes.map((c) => c.textContent).join(''); },
});
global.document = { createElement: (t) => new N(1, t), createTextNode: (t) => { const n = new N(3); n._t = t; return n; } };

const src = fs.readFileSync(process.argv[2], 'utf8');
const i = src.indexOf('// ==== md:begin ===='), j = src.indexOf('// ==== md:end ====');
if (i < 0 || j < i) { console.log('FAIL 표식 없음'); process.exit(1); }
vm.runInThisContext(src.slice(i, j) + ';globalThis.mdRender=mdRender;globalThis.mdPlain=mdPlain;');

function count(n, tag) { let c = n.tagName === tag ? 1 : 0; n.childNodes.forEach((k) => { c += count(k, tag); }); return c; }
function find(n, tag, out) { out = out || []; if (n.tagName === tag) out.push(n); n.childNodes.forEach((k) => find(k, tag, out)); return out; }
const R = (t) => globalThis.mdRender(t);
let bad = 0;
function check(name, ok, extra) { if (!ok) { bad++; console.log('FAIL ' + name + ' ' + (extra === undefined ? '' : extra)); } }

// 표: 열·칸 수 상한
let t0 = Date.now();
let wide = '|' + new Array(2000).fill('a').join('|') + '|\n|' + new Array(2000).fill('-').join('|') + '|\n';
for (let k = 0; k < 40; k++) wide += '|' + new Array(2000).fill('b').join('|') + '|\n';
let r = R(wide);
check('열 수가 많은 표는 표가 되지 않음', count(r, 'TABLE') === 0 && count(r, 'TD') === 0, count(r, 'TD'));
let many = '| a | b |\n|---|---|\n';
for (let k = 0; k < 6000; k++) many += '| 1 | 2 |\n';
r = R(many);
check('칸 수 상한을 넘는 행은 표에 넣지 않음', count(r, 'TD') <= 4000 && count(r, 'TABLE') === 1, count(r, 'TD'));
check('상한 계산이 느리지 않음', Date.now() - t0 < 3000, Date.now() - t0);

// 항목 안 코드 블록
r = R('1. 먼저 실행\n   ```sh\n   make all\n     indented\n   ```\n2. 다음');
const pres = find(r, 'PRE');
check('항목 안 코드 블록', pres.length === 1 && pres[0].textContent === 'make all\n  indented' && count(r, 'LI') === 2, pres.length && pres[0].textContent);
r = R('- a\n  ```\n  x\n\n  y\n  ```\n- b');
check('코드 블록 안 빈 줄 유지·다음 항목 이어짐', find(r, 'PRE').length === 1 && find(r, 'PRE')[0].textContent === 'x\n\ny' && count(r, 'LI') === 2);

// 들여쓰기로 시작한 목록은 첫 항목을 기준으로 한다
r = R('  - a\n  - b');
check('들여쓴 목록의 형제 항목', count(r, 'UL') === 1 && count(r, 'LI') === 2, count(r, 'UL') + '/' + count(r, 'LI'));
r = R('- a\n  - b');
check('중첩 목록', count(r, 'UL') === 2);

// 번호 목록은 1. 만 문단을 끊는다
r = R('버전\n2026. 12. 7 출시');
check('아무 숫자 목록이 문단을 끊지 않음', count(r, 'OL') === 0 && count(r, 'P') === 1);
r = R('설명\n1. 하나\n2. 둘');
check('1. 은 문단을 끊음', count(r, 'OL') === 1);

// 서버가 <url> 을 ‹url› 로 바꿔 저장한다
r = R('보기 ‹https://example.com/a› 끝');
const as = find(r, 'A');
check('‹ › 는 주소 경계', as.length === 1 && as[0].attrs.href === 'https://example.com/a', as.length && as[0].attrs.href);

// 안전: 스크립트 스킴·HTML
r = R('[x](javascript:alert(1)) <script>x</script>');
check('javascript: 링크 없음·script 요소 없음', count(r, 'A') === 0 && count(r, 'SCRIPT') === 0);

// 미리보기
check('mdPlain', globalThis.mdPlain('## **제목** [링크](https://a.b/c) `코드`', 0) === '제목 링크 코드');

if (bad) process.exit(1);
console.log('ok');
