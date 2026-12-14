// 릴리스 노트 버전 비교(ver:begin~ver:end)를 돌려 확인한다. 사용: node verharness.js <app.js 경로>
'use strict';
const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const i = src.indexOf('// ==== ver:begin ===='), j = src.indexOf('// ==== ver:end ====');
if (i < 0 || j < i) { console.log('FAIL 표식 없음'); process.exit(1); }
vm.runInThisContext(src.slice(i, j) + ';globalThis.cmpVer=cmpVer;');
const c = globalThis.cmpVer;
let bad = 0;
function check(name, got, want) { if (got !== want) { bad++; console.log('FAIL ' + name + ' got=' + got + ' want=' + want); } }
check('0.10.0 > 0.9.0', c('0.10.0', '0.9.0'), 1);
check('0.9.0 < 0.10.0', c('0.9.0', '0.10.0'), -1);
check('같음', c('0.6.1', '0.6.1'), 0);
check('v 접두', c('v0.6.1', '0.6.1'), 0);
check('자릿수 다름', c('1.0', '1.0.0'), 0);
check('자릿수 다름 큼', c('1.0.1', '1.0'), 1);
check('1.2.3 < 1.10.0', c('1.2.3', '1.10.0'), -1);
check('빈 값 < 버전', c('', '0.0.1'), -1);
check('빈 값 = 빈 값', c('', ''), 0);
check('undefined', c(undefined, null), 0);
check('손상 값', c('abc', '0.0.0'), 0);
check('손상 값 < 정상', c('x.y.z', '0.1.0'), -1);
process.exit(bad ? 1 : 0);
