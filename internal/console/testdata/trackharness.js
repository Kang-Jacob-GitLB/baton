// 트랙 순수 계산 구간(<track-layout>~</track-layout>)을 떼어 돌려 확인한다. 사용: node trackharness.js <app.js 경로>
'use strict';
const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const i = src.indexOf('// <track-layout>'), j = src.indexOf('// </track-layout>');
if (i < 0 || j < i) { console.log('FAIL 표식 없음'); process.exit(1); }
// fnv32 는 구간 밖에 있어 app.js 와 같은 구현을 앞에 붙인다.
vm.runInThisContext('function fnv32(s){var n=2166136261,i;for(i=0;i<s.length;i++)n=Math.imul(n^s.charCodeAt(i),16777619);return n>>>0}' + src.slice(i, j));
const g = globalThis;
let bad = 0;
function check(name, ok, info) { if (!ok) { bad++; console.log('FAIL ' + name + (info === undefined ? '' : ' ' + JSON.stringify(info))); } }
// 항목 하나가 던져도(함수가 없는 옛 코드 등) 나머지는 계속 본다.
function group(name, fn) { try { fn(); } catch (x) { check(name, false, String(x.message || x)); } }

// 가운데 선분에서의 거리(대조 항목에서 띠를 벗어남을 본다)
const rad = (p) => { const x = Math.max(g.TK.cx - g.TK.hl, Math.min(g.TK.cx + g.TK.hl, p.x)); return Math.hypot(p.x - x, p.y - g.TK.cy); };

group('구간 좌표 왕복', () => {
  let m = 0;
  for (let l = 0; l < 6; l++) for (let k = 0; k < 1000; k++) m = Math.max(m, Math.abs(g.tkU(l, g.tkQ(l, k / 1000)) - k / 1000));
  check('구간 좌표 왕복', m < 1e-9, m);
});

group('기준점', () => {
  const now = 1e12 + 777777, mo = { lane: 2, u: 0.3, at: 1e12, v: 46 };
  const slow = g.tkMoNext(mo, null, 2, 0.1, 20, now);
  check('속도 전환 전후 같은 자리', Math.abs(g.tkMoAt(slow, now) - g.tkMoAt(mo, now)) < 1e-9 && slow.v === 20 && slow.lane === 2, slow);
  const st = g.tkMoNext(mo, { lane: 4, t: 0.7 }, 2, 0.1, 46, now);
  check('선 자리에서 출발', st.lane === 4 && st.u === 0.7 && st.at === now, st);
  const first = g.tkMoNext(undefined, null, 3, 0.25, 46, now);
  check('처음은 벽시계', first.lane === 3 && Math.abs(first.u - g.tkMod(now / 1000 / g.tkDur(3, 46) + 0.25, 1)) < 1e-9, first);
  check('그대로면 같은 객체', g.tkMoNext(mo, null, 2, 0.1, 46, now) === mo);
});

// 추격: 받는 쪽 14px 뒤를 10초 안에 따라잡는다. 트랙을 벗어나지 않는다는 것은 상태로 본다:
// 레인 값이 출발 레인과 목표 레인 사이이고(트랙 점은 레인 값에서 나온다), 구간 좌표 q 가 뒤로 가지 않는다(가로지르지 않고 따라 돈다).
const fwd = (from, to) => g.tkMod(to - from + 1e-9, 4) < 2; // 한 걸음에 반 바퀴 넘게 가지 않으므로 2 이상이면 뒤로 간 것(1e-9 는 왕복 오차)
const between = (x, a, b) => x >= Math.min(a, b) - 1e-9 && x <= Math.max(a, b) + 1e-9;
group('추격', () => {
  for (const fps of [60, 20]) {
    let neg = 0, out = 0, back = 0, late = 0, n = 0;
    for (const tv of [46, 20, 0]) for (let a = 0; a < 6; a++) for (let b = 0; b < 6; b++) for (let k = 0; k < 20; k++) {
      const dt = 1 / fps, st = { q: g.tkQ(a, 0.13), lane: a, v: 46, home: a };
      let u = k / 20, t = 0, ok = false;
      for (; t < 10 && !ok; t += dt) {
        u += tv * dt / g.tkGeom(b).per;
        const tg = { lane: b, v: tv, q: g.tkQ(b, u - 14 / g.tkGeom(b).per) }, was = st.q;
        g.tkChase(st, tg, dt);
        if (st.v < 0) neg++;
        if (!between(st.lane, a, b)) out++;
        if (!fwd(was, st.q)) back++;
        ok = g.tkArrived(st, tg);
      }
      if (!ok) late++;
      n++;
    }
    check('추격 ' + fps + 'fps', n === 2160 && late === 0 && neg === 0 && out === 0 && back === 0, { n, late, neg, out, back });
  }
});

// 대조: 옛 방식은 원래 자리와 목표 자리의 x,y 를 가중치로 섞었다. 그 식은 인필드를 가로지른다.
group('대조', () => {
  const blend = (p, q, w) => ({ x: p.x + (q.x - p.x) * w, y: p.y + (q.y - p.y) * w });
  let lo = 1e9;
  for (let a = 0; a < 6; a++) for (let b = 0; b < 6; b++) for (let k = 0; k < 20; k++) lo = Math.min(lo, rad(blend(g.tkPt(a, 0.13), g.tkPt(b, k / 20), 0.5)));
  check('직선 보간은 띠를 벗어난다', lo < g.TK.r0, lo);
});

group('긴 간격', () => {
  const st = { q: 0.5, lane: 4, v: 46, home: 4 }, tg = { lane: 1, v: 20, q: 2.5 };
  g.tkChase(st, tg, 3);
  check('dt > 0.5 는 목표 자리', st.q === 2.5 && st.lane === 1 && st.v === 20 && g.tkArrived(st, tg), st);
});

// 귀환: 남의 레인에서 빠르게 달리던 배우가 뒤로 가지 않고 자기 레인·원래 속도로 돌아온다.
group('복귀', () => {
  let bad = [];
  for (let home = 0; home < 6; home++) for (let lane = 0; lane < 6; lane++) for (const v of [0, 46, 380]) for (const vn of [46, 20]) {
    const st = { q: 0.5, lane, v, home };
    let out = 0, back = 0, gap = Math.abs(v - vn), grew = 0;
    for (let t = 0; t < 5; t += 1 / 60) {
      const was = st.q;
      g.tkFree(st, vn, 0, 1 / 60);
      if (!between(st.lane, lane, home)) out++;
      if (!fwd(was, st.q)) back++;
      if (Math.abs(st.v - vn) > gap + 1e-9) grew++;
      gap = Math.abs(st.v - vn);
    }
    if (out || back || grew || st.lane !== home || Math.abs(st.v - vn) >= 1) bad.push({ home, lane, v, vn, out, back, grew, end: st });
  }
  check('5초 안에 자기 레인·자기 속도', bad.length === 0, [bad.length, bad[0]]);
});
group('치고 나가기', () => {
  check('치고 나가기 합계', Math.abs(g.tkSurge(4.4) - 160) <= 2 && g.tkSurge(0) === 0, g.tkSurge(4.4));
});

group('목록 차이', () => {
  const P = (...a) => { const o = Object.create(null); a.forEach((n) => { o[n] = {}; }); return o; };
  const rows = (...a) => a.map((n) => ({ name: n }));
  const eq = (name, prev, now, join, leave) => {
    const d = g.lifeDiff(prev, now);
    check(name, JSON.stringify(d) === JSON.stringify({ join, leave }), d);
  };
  eq('추가', P('a'), rows('a', 'b'), ['b'], []);
  eq('삭제', P('a', 'b'), rows('a'), [], ['b']);
  eq('1→0', P('a'), rows(), [], ['a']);
  eq('0→1', P(), rows('a'), ['a'], []);
  eq('#1→#2 교체는 양쪽 없음', P('u.w.r#1'), rows('u.w.r#2'), [], []);
  eq('교체에 새 #3 이 더해지면 #3 만', P('u.w.r#1'), rows('u.w.r#2', 'u.w.r#3'), ['u.w.r#3'], []);
  eq('constructor·__proto__ 추가', P(), rows('constructor', '__proto__'), ['constructor', '__proto__'], []);
  eq('constructor 삭제', P('constructor'), rows(), [], ['constructor']);
  eq('constructor 유지', P('constructor'), rows('constructor'), [], []);
});

group('효과 차례', () => {
  check('차례 전의 나감은 서 있는 모습(0)', g.lifeT('leave', 1000, 800) === 0);
  check('차례 전의 들어옴은 그리지 않는다', g.lifeT('join', 1000, 800) < 0);
  check('차례 뒤는 지난 시간', g.lifeT('leave', 1000, 1300) === 300 && g.lifeT('join', 1000, 1000) === 0);
});

group('걷기 판정', () => {
  const H = 3600000;
  check('1시간 직전', !g.tkWalks('waiting', 1, 0, H));
  check('1시간 정각', g.tkWalks('waiting', 1, 0, H + 1));
  check('출발 시각 우선', !g.tkWalks('waiting', 1, 5e6, 6e6));
  check('created 0', !g.tkWalks('waiting', 0, 0, 1e12));
  check('달리는 중이 아니면 걷지 않는다', !g.tkWalks('working', 1, 0, 1e12));
});

// 출발 시각: 달리는 중이 아닌 상태가 60초 넘게 이어진 뒤 다시 달리거나, 신호 없음에서 벗어나면 새 출발이다.
group('출발 시각', () => {
  const H = 3600000, T = 1e12, created = T - 4 * H;
  // 관찰한 [상태, 시각] 을 차례로 넣어 마지막 출발 시각을 구한다. 첫 항목은 처음 받은 목록이다.
  const feed = (seq, run) => {
    let prev, off = 0;
    for (const [status, at] of seq) { const r = g.tkStart(prev, off, status, at); off = r.off; if (r.start) run = at; prev = status; }
    return run || 0;
  };
  const long = feed([['waiting', T], ['working', T + 1000], ['waiting', T + 301000]]);
  check('5분 working 뒤는 새 출발', long === T + 301000 && !g.tkWalks('waiting', created, long, T + 302000), long);
  const short = feed([['waiting', T], ['working', T + 1000], ['waiting', T + 31000]], T - 2 * H);
  check('30초 working 은 기존 기록 유지', short === T - 2 * H && g.tkWalks('waiting', created, short, T + 32000), short);
  check('출발 60분 뒤 걷기', !g.tkWalks('waiting', created, long, long + H - 1) && g.tkWalks('waiting', created, long, long + H));
  check('60초 정각은 새 출발', feed([['waiting', T], ['working', T], ['waiting', T + 60000]]) === T + 60000);
  check('여러 번 관찰해도 처음 본 시각부터 잰다', feed([['waiting', T], ['working', T], ['working', T + 40000], ['waiting', T + 70000]]) === T + 70000);
  check('신호 없음에서 벗어나면 새 출발', feed([['quiet', T], ['working', T + 1000]]) === T + 1000 && feed([['quiet', T], ['waiting', T + 1000]]) === T + 1000);
  check('처음 받은 목록의 waiting 은 기록 없음', feed([['waiting', T], ['waiting', T + H]]) === 0);
  check('처음부터 working 이던 세션도 잰다', feed([['working', T], ['waiting', T + 90000]]) === T + 90000);
});

// 바통을 보냈거나 전달받은 시각도 출발이다. 전달 안 된 것과 만료·거부는 받은 쪽에 치지 않는다.
group('바통 출발', () => {
  const H = 3600000, M = 60000, now = 1e12, created = now - 2 * H;
  const row = (ago, ph, dl) => ({ from: 'a', to: 'b', created: now - ago, ph, dl: dl === undefined ? 0 : now - dl });
  const walks = (name, rows) => g.tkWalks('waiting', created, g.tkBatons(Object.create(null), rows)[name] || 0, now);
  check('바통 없음은 걷는다', walks('a', []) && walks('b', []));
  check('30분 전에 보냄은 달린다', !walks('a', [row(30 * M, 'pend')]));
  check('30분 전에 전달받음은 달린다', !walks('b', [row(100 * M, 'done', 30 * M)]));
  check('해제된 것도 전달받았으면 달린다', !walks('b', [row(100 * M, 'rel', 30 * M)]));
  check('90분 전 바통은 걷는다', walks('a', [row(90 * M, 'done', 90 * M)]) && walks('b', [row(90 * M, 'done', 90 * M)]));
  check('전달 안 된 받은 쪽은 걷는다', walks('b', [row(30 * M, 'pend')]));
  check('만료·거부는 받은 쪽에 치지 않고 보낸 쪽은 친다', walks('b', [row(30 * M, 'dead', 30 * M)]) && !walks('a', [row(30 * M, 'dead', 30 * M)]));
  // 피드에서 빠진 행도 기억해 둔 시각은 남고, 옛 바통이 새 시각을 덮지 않는다.
  const last = g.tkBatons(Object.create(null), [row(10 * M, 'pend')]);
  g.tkBatons(last, []);
  g.tkBatons(last, [row(90 * M, 'pend')]);
  check('마지막 바통 시각은 남는다', last.a === now - 10 * M, last.a);
});

// 받는 쪽이 콘솔 수신함이라 행이 없는 메시지도 보낸 것은 출발이다. system 과 콘솔(사람)이 보낸 것은 치지 않는다.
group('보낸 메시지 출발', () => {
  const M = 60000, now = 1e12, created = now - 120 * M;
  const msg = (from, ago, kind) => ({ kind: kind || 'note', from: { session: from }, created_at: now - ago, recipients: [{ session: 'bob.console' }] });
  const last = (msgs) => g.tkSent(Object.create(null), msgs, (v) => v);
  const walks = (msgs) => g.tkWalks('waiting', created, last(msgs).a || 0, now);
  check('30분 전에 콘솔 수신함으로 보냄은 달린다', !walks([msg('a', 30 * M)]));
  check('90분 전에 보냄은 걷는다', walks([msg('a', 90 * M)]));
  check('system 메시지는 걷는다', walks([msg('a', 30 * M, 'system')]));
  check('콘솔에서 보낸 것은 넣지 않는다', Object.keys(last([msg('bob.console', 30 * M)])).length === 0);
  check('옛 메시지가 새 시각을 덮지 않는다', last([msg('a', 10 * M), msg('a', 90 * M)]).a === now - 10 * M);
});

group('로그인 구도', () => {
  const near = (x, y) => Math.abs(x - y) < 1e-9;
  const fx = 1040, fy = 268, r = { left: 123, top: 329.5, width: 1194 };
  // 화면에서의 초점 위치
  const at = (m) => [m.x + fx * m.s, m.y + fy * m.s];
  for (const [W, H] of [[1440, 900], [800, 1200]]) {
    const s0 = Math.max(W / 620, H / 400), s1 = r.width / g.TK.vw, wide = g.tkStageMat(W, H, null, 0);
    check('r 없음은 확대 구도', near(wide.s, s0) && near(at(wide)[0], W / 2) && near(at(wide)[1], H / 2), wide);
    check('r 없음은 k 무관', [0.3, 1].every((k) => JSON.stringify(g.tkStageMat(W, H, null, k)) === JSON.stringify(wide)));
    const k0 = g.tkStageMat(W, H, r, 0);
    check('k=0 은 확대 구도', near(k0.s, wide.s) && near(k0.x, wide.x) && near(k0.y, wide.y), k0);
    const k1 = g.tkStageMat(W, H, r, 1);
    check('k=1 은 목표 사각형', near(k1.s, s1) && near(k1.x, r.left) && near(k1.y, r.top), k1);
    const mid = g.tkStageMat(W, H, r, 0.5);
    check('k=0.5 배율은 기하평균', near(mid.s, Math.sqrt(s0 * s1)), mid);
    check('k=0.5 초점은 중점', near(at(mid)[0], (W / 2 + r.left + fx * s1) / 2) && near(at(mid)[1], (H / 2 + r.top + fy * s1) / 2), at(mid));
    let prev = s0, mono = true;
    for (let i = 1; i <= 100; i++) { const s = g.tkStageMat(W, H, r, i / 100).s; if (!(s < prev)) mono = false; prev = s; } // 여기 사각형은 확대 구도보다 작아 줄기만 한다
    check('k 가 늘면 배율 단조', mono);
  }
});

// 자리 배치: hints 가 없으면 위치 기억을 넣기 전(커밋 db7f510)과 완전히 같다.
const ROWS = ['alice.ws.app#1', 'alice.ws.app#2', 'bob.ws.app#1', 'bob.ws.api#1', 'carol.ws.x#1', 'carol.ws.y#1', 'dave.ws.app#1', 'dave.ws.web#1', 'erin.ws.app#1', 'erin.ws.app#2', 'frank.ws.z#1', 'grace.ws.z#1']
  .map((n, k) => ({ name: n, person: n.split('.')[0], status: ['waiting', 'working', 'quiet'][k % 3] }));
const WANT = {
  stills: [['alice.ws.app#2', 1, 0.867, 209.066, 87.063, 135], ['bob.ws.app#1', 2, 0.564, 871.965, 67, 120], ['carol.ws.x#1', 3, 0.951, 115.521, 363.906, 120], ['carol.ws.y#1', 1, 0.787, 390.911, 87, 120],
    ['dave.ws.web#1', 2, 0.195, 666.777, 394, 128], ['erin.ws.app#1', 5, 0.06, 376.48, 454, 128], ['frank.ws.z#1', 2, 0.598, 745.016, 67, 120], ['grace.ws.z#1', 1, 0.145, 537.045, 374, 120]],
  movers: [['alice.ws.app#1', 0, 0.566], ['bob.ws.api#1', 3, 0.026], ['dave.ws.app#1', 3, 0.177], ['erin.ws.app#2', 1, 0.194]]
};
const r3 = (x) => Math.round(x * 1000) / 1000;
const shape = (l) => ({
  stills: l.stills.map((q) => [q.row.name, q.p.lane, r3(q.p.t), r3(q.b.x), r3(q.b.y), q.b.w]),
  movers: l.movers.map((q) => [q.row.name, q.lane, r3(q.t)])
});
group('자리 배치', () => {
  const a = shape(g.tkLayout(ROWS)), b = shape(g.tkLayout(ROWS, {}));
  check('기대값과 같음', JSON.stringify(a) === JSON.stringify(WANT), a);
  check('빈 hints 와 같음', JSON.stringify(a) === JSON.stringify(b), b);
});
group('위치 기억', () => {
  const l = g.tkLayout(ROWS, { 'alice.ws.app#2': { lane: 4, t: 0.3 }, 'alice.ws.app#1': { lane: 5, t: 0.9 } });
  const still = l.stills.find((q) => q.row.name === 'alice.ws.app#2'), mover = l.movers.find((q) => q.row.name === 'alice.ws.app#1');
  check('제자리 주자의 첫 후보', still.p.lane === 4 && still.p.t === 0.3, still.p);
  check('달리는 주자는 레인만', mover.lane === 5 && r3(mover.t) === 0.566, [mover.lane, mover.t]);
  check('달리는 주자의 점은 그 레인', mover.p.x === g.tkPt(5, mover.t).x && mover.p.y === g.tkPt(5, mover.t).y);
});

// 기억한 자리는 무작위 자리로 버리지 않는다. 이미 서 있던 주자(stood)는 그대로 두고, 새로 멈춘 주자만 겹칠 때 레인을 따라 조금 비킨다.
group('멈춘 자리', () => {
  const rows = (...n) => n.map((x) => ({ name: x, person: x.split('.')[0], status: 'working' }));
  const dist = (p, h) => { const w = g.tkPt(h.lane, h.t); return Math.hypot(p.x - w.x, p.y - w.y); };
  const two = rows('alice.ws.app#1', 'bob.ws.app#1');
  const at = (l, n) => l.stills.find((q) => q.row.name === n).p;
  let stoodMoved = 0, far = 0, piled = 0, n = 0;
  // 서 있는 주자 바로 곁(14·42px 앞, 같은 자리, 14·30px 뒤, 같은 레인·옆 레인)에 다른 주자가 멈춘다. 이름 순서를 바꿔도 같다.
  for (let lane = 0; lane < 6; lane++) for (let k = 0; k < 40; k++) for (const gap of [-42, -14, 0, 14, 30]) for (const dl of [0, 1]) {
    if (lane + dl > 5) continue;
    for (const [s, m] of [['alice.ws.app#1', 'bob.ws.app#1'], ['bob.ws.app#1', 'alice.ws.app#1']]) {
      const stood = { lane, t: k / 40, stood: true };
      const stop = { lane: lane + dl, t: g.tkU(lane + dl, g.tkAdv(lane, g.tkQ(lane, k / 40), -gap)) };
      const l = g.tkLayout(two, { [s]: stood, [m]: stop });
      if (dist(at(l, s), stood) > 1e-6) stoodMoved++;
      if (dist(at(l, m), stop) > 24) far++;
      if (Math.hypot(at(l, s).x - at(l, m).x, at(l, s).y - at(l, m).y) < 17.9) piled++;
      n++;
    }
  }
  check('서 있던 주자는 안 움직인다', stoodMoved === 0, [stoodMoved, n]);
  check('새로 멈춘 주자는 24px 안에 선다', far === 0, [far, n]);
  check('포개지지 않는다', piled === 0, [piled, n]);
  const seed = g.tkLayout([two[0]]).stills[0].p;
  const taken = g.tkLayout(two, { 'bob.ws.app#1': { lane: seed.lane, t: seed.t } });
  check('처음 보는 주자가 기억한 자리를 뺏지 않는다', dist(at(taken, 'bob.ws.app#1'), seed) < 1e-6, at(taken, 'bob.ws.app#1'));
});

process.exit(bad ? 1 : 0);
