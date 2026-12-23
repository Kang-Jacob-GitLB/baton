# baton 팀 콘솔(5.13절)과 초대 링크 기반 토큰 발급 구현 계획

## 0. 요약

권고 구조는 다음과 같다.
- **핸들러 위치**: `internal/server/console_*.go`. `doSend`, 발송 게이트, notifier 같은 비공개 상태를 그대로 써야 하기 때문이다.
- **정적 자산**: `internal/console`에는 embed한 정적 파일만 둔다.
- **스키마 v4 하나로 전부 처리한다**:
  - `recipients`에 `person`, `read_at`, `read_via` 추가
  - `sessions`에 `kind` 추가
  - `console_sessions`, `invites` 테이블 신설
- **콘솔 발신자**: 사람마다 가짜 세션 행 `<사람>.console`(kind=`console`)을 하나씩 둔다. 콘솔 답장은 기존 발송 경로(DLP, 발송 제한, hop 계산, 감사, 깨움)를 그대로 탄다.
- **wake 억제**: `wake_cursor`는 건드리지 않는다. 수신자 행의 `read_at`으로 판정하도록 4개 쿼리를 고친다.

PLAN 5.13절 500줄의 "wake_cursor 전진"은 버그다. 그대로 구현하지 말고 정정해야 한다(2.6절).

## 1. 근거: 코드에서 확인한 사실

모두 코드로 확인했다.

- **스키마**: 현재 v3(`internal/store/store.go:141-241`).
  - `read_via` 없음. `recipients`에는 `delivered_at`, `acked_at`, `dlq_reason`만 있다(:200-207).
  - `sessions`에 `wake_cursor`, `last_wake_at`, `last_human_at`, `last_notified_at`(v3)이 있다.
  - `messages`에 `origin`, `ai_hop`이 있다. `threads(ai_hop, frozen)`도 있다.
  - 마이그레이션은 `Open`에서 자동 실행된다(:88). DB가 바이너리보다 새 버전이면 기동을 거부한다(:255).
- **발송 경로**:
  - `handleSend`(`internal/server/handlers.go:307-393`) 순서: 동시 실행 게이트 → 디코드 → dedup → `prepareSend`(정규화, DLP, `neutralize`) → `realTokens` → 메모리 게이트.
  - 이어서 `doSend`(:396-657)가 한 트랜잭션에서 처리한다. 발신 세션 live 확인(:408-414) → reply 참여 확인(:448, 세션 이름 단위) → 턴 판정(:544, `LastWakeAt`이 0이면 human이고 hop=0) → 백스톱(:598-617) → 저장과 감사(:647).
  - `doSend`는 살아 있는 `sessions` 행에 묶여 있다. `ThreadParticipants`(`store/messages.go:176-195`)와 `CanRead`(:340)는 `from_sid>0`인 발신자만 참여자로 친다.
- **wake**:
  - `PendingWake`(`messages.go:375-380`)는 `seq>wake_cursor AND delivered_at=0`인 행을 센다.
  - `SetWake`(:384)는 CAS로 커서를 전진시킨다.
- **ack**: `Tx.Ack`(:353)는 세션 이름 단위다. 감사는 `handlers.go:733`에서 한다.
- **인증**:
  - `authenticate`(`server.go:332-371`)는 `HashToken`과 `LookupToken`(`store/auth.go:124`)을 쓰고, 실패를 `failTracker`로 묶어 감사한다. `failTracker`는 감사 묶음일 뿐 차단기가 아니다.
  - 차단에는 `rateCounter`(`server.go:198-246`)를 쓴다.
  - `/wait`는 대기 중 `LookupToken`으로 토큰 회수를 재검증한다(`handlers.go:882`).
- **기타 재사용 대상**: `clientIP`는 `server.go:312`, 오류 형식은 `writeErr`의 `{"error","message"}`(:269)다.
- **토큰**:
  - 사람당 활성 토큰은 5개까지다(0.3.5 에서 2→5: PC 마다 하나. 만료는 마지막 사용 후 180일).
  - `RevokeHash`, `RevokePrefix`는 `endForRevokedToken`으로 그 토큰의 세션을 종료한다(`sessions.go:428-446`).
  - admin CLI는 다른 프로세스에서 DB를 직접 연다(`cmd/baton/admin.go:36`).
- **수신자 해석**:
  - `nameRe`(`resolve.go:14`)는 `alice.console`을 받지 않는다.
  - bridge `reply`는 원 메시지의 `from.session`으로 보낸다(`internal/bridge/bridge.go:345`). 지금 그대로면 콘솔 답장에 세션이 답할 때 400이 난다.
- **무해화**: `neutralize`(`sanitize.go:76`)가 `<`를 `‹`로 바꾼다. 그래서 API로 보낸 `<script>`는 저장 단계에서 이미 바뀐다. XSS 시험은 store에 직접 넣은 값으로 해야 한다.
- **응답 구조**: `msgJSON.Text`는 omitempty가 아니다(`handlers.go:682`). 팀 현황에 재사용하면 `text` 키가 생긴다.
- **클라이언트 호환**: 클라이언트 응답 디코드는 비엄격(`internal/client/client.go:134`)이라 응답에 필드를 더해도 옛 bridge가 깨지지 않는다.
- **권장 배치(예시, 코드가 강제하지 않는다)**:
  - systemd --user 유닛은 `~/.config/systemd/user/baton.service`, `ExecStart=%h/baton/bin/baton serve --db %h/baton/data/mail.db ...` 형태를 가정한다.
  - 백업은 `~/baton/backup` 같은 별도 디렉터리에 둔다.

## 2. 항목별 결정

### 2.1 로그인과 콘솔 세션

**권고: DB 테이블 `console_sessions`.**
- 메모리 방식을 탈락시킨 이유: 토큰은 1회만 표시되므로 재시작할 때마다 전원이 토큰을 다시 찾아 붙여야 한다. 또 재발급할 때 다른 브라우저의 세션까지 지우려면 영속 저장이 필요하다.
- **재시작 시**: 세션이 살아남는다. 속도 제한 카운터(메모리)만 초기화된다.

`console_sessions` 컬럼: `id_hash`(쿠키 값의 SHA-256), `person`, `token_hash`, `csrf`, `created`, `expires`(생성 후 정확히 12시간, 연장 없음), `ip`.

**인증 래퍼 `s.consoleAuth(h, csrfExempt bool)`** (`internal/server/console_auth.go`):
1. 쿠키 값을 해시해 행을 찾고 `expires>now`인지 본다.
2. 토큰에 묶인 세션(`login/setup`·`invite/reset`)이면 매 요청마다 `LookupToken(token_hash)`로 토큰을 재검증한다(비밀번호 로그인 세션은 토큰에 묶지 않는다: 아래 "세션–토큰 묶음"). 실패하면 행을 지우고 401 `console_session_invalid`를 돌려주며 쿠키도 지운다. 이 한 단계로 admin CLI 회수(다른 프로세스), DLP 자동 회수, 토큰 만료, 재발급이 모두 처리된다.
3. CSRF 검사: `X-CSRF-Token`을 행의 `csrf`와 `subtle.ConstantTimeCompare`로 비교한다.
4. `reqCtx{person, tokenHash, ip, console:true}`를 채운다. `server.go:322`에 필드 추가가 필요하다.

**`POST /console/api/login {token}`**:
- 본문은 4KiB 상한(`decodeMax`)이다.
- IP별 실패 횟수가 10회/10분 이상이면 검증 전에 429를 돌려준다.
- `HashToken` → `LookupToken`, 기존 `TouchToken` 규칙을 재사용한다. `server.go:339-349`를 `s.lookupToken(tx, hash, ip)` 헬퍼로 추출해 `authenticate`와 공용으로 쓴다.
- 성공하면 새 세션 행을 만들고 응답 200 `{person, csrf, expires_at}`과 쿠키를 낸다.
- 실패는 IP 카운터를 올리고 401을 돌려준다.

**쿠키** (보안 리뷰 후 변경): `__Host-baton_console=<32바이트 base64url>; Path=/; Max-Age=43200; HttpOnly; Secure; SameSite=Strict`, Domain 없음. 같은 호스트의 다른 포트 페이지가 Path 가 더 긴 쿠키를 심는 세션 고정을 막으려고 `__Host-` 접두어를 쓴다. 같은 이름 쿠키가 2개 이상이면 세션 무효. 쿠키 값은 토큰과 무관한 난수다.

**CSRF**:
- 세션마다 32바이트 난수를 행에 저장하고 login, redeem, `GET /console/api/me` 응답으로 전달한다.
- 세션이 있는 모든 `/console/api/*` 요청(GET 포함)에 `X-CSRF-Token`을 요구한다. 예외는 세션이 생기기 전인 login, redeem과 CSRF 값을 되찾는 `me`뿐이다. GET도 요구하는 이유는 본문 열람 GET이 읽음 기록이라는 쓰기를 하기 때문이다. 규칙을 하나로 통일한다.
- 모든 POST에 추가 검사를 둔다. `Content-Type: application/json`이 아니면 415다. `Origin`이 있는데 `https://`+`r.Host`와 다르거나 `Sec-Fetch-Site`가 있는데 `same-origin`이 아니면 403 `cross_origin`이다. 세션 전 단계인 login과 redeem의 CSRF는 이 검사로 막는다.

**로그아웃**: `POST /console/api/logout`(CSRF 필수)은 행을 삭제하고 `Max-Age=0` 쿠키를 내며 204를 돌려준다.

**스윕**: `Sweep`(`server.go:165-169`)에 `tx.SweepConsole()`을 추가한다. 만료된 세션 행을 지우고, 만료 후 30일이 지난 invites 행을 지운다.

### 2.2 초대 링크와 토큰 재발급 (사용자 추가 결정 반영)

**스키마** (v4): `invites(hash TEXT PK, person TEXT NOT NULL REFERENCES persons(id), created, expires, used_at DEFAULT 0, used_ip DEFAULT '', revoked_at DEFAULT 0)`, 인덱스 `(person)`.
- 코드는 `bti_` + 32바이트 base64url(43자)이다. 엔트로피가 256비트라 느린 해시가 필요 없고 SHA-256만 저장한다.
- 만료는 24시간이다.
- 사람당 대기 중 초대는 1개다. 새로 발급하면 이전 미사용 초대에 `revoked_at`을 찍는다.

**admin CLI** (`cmd/baton/admin.go`):
- `person add <id> [--url URL]`: 사람을 추가하고 초대를 만들어 링크를 출력한다.
- `invite issue <id> [--url]`: 재발행.
- `invite revoke <id>`: 대기 중 초대 폐기.
- `invite list`: 코드 없이 상태만 출력.
- `--url`이 없으면 환경변수 `BATON_CONSOLE_URL`을 쓴다. 그것도 없으면 `/console/invite#<code>`만 출력하고 경고한다(admin은 `--db`만 알아서 호스트를 모르기 때문이다).
- 하위 명령을 `invite issue`로 둔 이유: `PersonIDRe`가 `list` 같은 id를 허용하므로 `invite <id>` 형태는 모호해진다.
- 감사 액션: `invite.create`, `invite.revoke`.

**`POST /console/api/invite/redeem {code}`** (한 `Update` 트랜잭션):
1. 속도 제한을 먼저 본다. IP별 실패 10회/10분과 전체 실패 50회/10분 중 하나라도 넘으면 검증 없이 429다.
2. `UPDATE invites SET used_at=now, used_ip=? WHERE hash=? AND used_at=0 AND revoked_at=0 AND expires>now`. RowsAffected가 1이 아니면 400 `invite_invalid`다. 만료, 재사용, 없음, 폐기를 클라이언트에 구분해 주지 않고 감사 detail에만 사유를 남긴다. 연결이 1개라 트랜잭션이 직렬화되므로 이 조건부 UPDATE로 원자성이 확보된다.
3. 그 사람의 활성 토큰을 전부 회수한다(신규 `RevokeAllTokens(person)`이 `RevokeHash`를 반복 호출). 이때 그 토큰들로 등록한 Claude 세션도 종료된다. 이어서 `DELETE console_sessions WHERE person=?`.
4. `IssueToken(person)`. 회수가 먼저라 활성 토큰 상한에 걸리지 않는다.
5. 새 콘솔 세션을 만들고 감사를 남긴다: `invite.redeem`(actor=person, ip), `token.issue{via:"invite", revoked:n}`.
6. 응답 200 `{person, token, csrf, expires_at, ca_sha256}`, 헤더 `Cache-Control: no-store`, 쿠키 발급. `ca_sha256`은 `srv.CAFingerprint()`다. 화면에 "DM으로 받은 값과 다르면 중단"이라고 대조용으로 보여 준다. 신뢰의 근거는 여전히 DM이다(DIST U-5).

**프런트**:
- `/console/invite`를 열면 JS가 `location.hash`를 읽는다. 곧바로 `history.replaceState(null,'','/console/invite')`로 fragment를 지우고, 사용자가 "토큰 발급" 버튼을 눌러야 POST한다. 메신저 링크 미리보기 같은 자동 실행을 막기 위해서다.
- 토큰은 읽기 전용 textarea에 `textContent`로 넣고 복사 버튼(`navigator.clipboard.writeText`)을 둔다. 실패하면 수동 선택을 안내한다.
- localStorage, sessionStorage에는 저장하지 않는다. 화면을 떠나면 DOM에서 지운다.
- fragment는 서버로 전송되지 않으므로 서버 로그와 Referer에 남지 않는다. Referrer-Policy `no-referrer`도 함께 둔다.

**`POST /console/api/token/reissue {confirm:"<person>"}`** (세션과 CSRF 필수):
- 재확인 단계: UI 확인 대화상자에 더해, 서버가 `confirm`이 정확히 그 사람의 id인지 검사한다. 다르면 400 `confirm_mismatch`다.
- 사람당 3회/시간 제한이 있다.
- 처리는 초대 사용의 3~5단계와 같다. 옛 토큰 전부와 옛 콘솔 세션 전부가 무효가 된다. 현재 브라우저는 새 토큰 해시에 묶인 새 쿠키를 받는다.
- 감사: `token.reissue{revoked, ended_sessions}`.

**포기하는 것**: 초대를 쓰거나 재발급하면 그 사람의 모든 PC에서 Claude 세션이 끊긴다. 플러그인 `userConfig.token`을 바꾸고 재시작해야 한다. 기존 토큰을 남기는 방식은 탈락시켰다. 유출된 초대가 기존 토큰 옆에 공격자 토큰을 하나 더 만드는 결과가 되기 때문이다.

### 2.3 콘솔 API (전부 JSON, 오류는 기존 형식)

| 메서드·경로 | 내용 |
|---|---|
| `GET /console/api/me` | `{person, csrf, expires_at}` (CSRF 예외) |
| `GET /console/api/team?before=<seq>&limit=50&person=` | 봉투 목록, seq 기준 keyset 내림차순, limit 최대 200, `kind<>'system'`. 응답 `{messages:[envelope], next_before}` |
| `GET /console/api/team/summary?days=7` | 사람별 `{person, sent, received, pending, delivered, read, acked, expired, rejected, live_sessions}` |
| `GET /console/api/mine?box=in\|out&before=&limit=` | 내 수신은 `recipients.person=me`(system 포함), 발신은 `from_person=me`. 봉투만 준다 |
| `GET /console/api/messages/{id}` | 200으로 봉투, `text`, 수신자별 상태(2026-12-09 결정: 당사자가 아니어도 본문을 준다. 처음 설계는 비당사자 403 `not_party`). 수신자만 보는 system·참여자가 아닌 비공개 방 글·없는 id 는 404. 내가 수신자인데 `read_at=0`인 행에 `read_at=now, read_via='console'`을 쓴다. `x.console` 행이면 `delivered_at`도 쓴다. 감사 `console.read` |
| `GET /console/api/threads/{tid}` | 2026-12-09 결정 이후: 참여하지 않았어도 200, 모든 메시지에 `text`를 넣는다(처음 설계는 참여자만 403, 당사자 글만 `text`). 수신자만 보는 system 글과 참여자가 아닌 비공개 방 글은 빠지고, 볼 수 있는 글이 없으면 404 |
| `POST /console/api/messages/{id}/reply {text, ack_required?}` | 아래 참조. 201이면 `sendResp`다 |
| `POST /console/api/messages/{id}/ack` | 내 수신 행 전부에 ack한다(신규 `AckByPerson`). 감사 `ack{via:"console"}`. 수신자가 아니면 403 |

**JSON 구조**:
- `consoleEnvelope`는 Text 필드가 아예 없는 구조체다. 필드: `id, seq, thread_id, reply_to, from{person,session}, to[], kind, subject, created_at, expires_at, ack_required, ai_hop, thread_ai_hop, thread_frozen, recipients[{session,person,state,delivered_at,read_at,read_via,acked_at}], state, party`.
- `consoleMessage`는 `consoleEnvelope`를 임베드하고 `Text string` 하나를 더한 구조체다. 상세·스레드 응답에서 만든다(2026-12-09 이후 당사자 여부와 무관).
- `msgJSON`은 재사용하지 않는다.
- 당사자 = `from_person==me` 또는 내가 어느 `recipients.person`에 있음. 신규 `tx.PersonIsParty(id, person)`. 2026-12-09 이후 읽기 권한은 이것이 아니라 `PersonCanView` 이고 `PersonIsParty` 는 `party` 표시·읽음 기록·쓰기 판정에 쓴다.

**reply**:
1. 부모 메시지 P를 찾고, 사람 단위로 스레드 참여자인지 확인한다(신규 `tx.PersonParticipates(tid, person)`). 아니면 403이다.
2. P가 system(`FromSID==0`)이면 400 `cannot_reply_system`이다.
3. 수신자: P의 발신자가 내가 아니면 `to=[P.FromSession]`. 내가 보낸 P라면 `P.To`에서 내 이름을 뺀다. 결과가 비면 400이다.
4. 제목은 "Re: " + P 제목을 120자로 자른다(bridge와 같은 규칙).
5. `kind=reply, reply_to=id, MailTurn=false`로 `sendReq`를 만든다.
6. `c.sess = EnsureConsoleSession(person)`. 없으면 생성하고, 있으면 `state='active'`로 되살린다.
7. 추출한 공용 발송 함수 `s.runSend(w, c, req)`를 호출한다. 결과적으로 DLP, 동시 실행 게이트, 메모리 게이트, 백스톱(세션 20건/10분, 사람 40건/10분), 깨움이 세션 발송과 똑같이 적용된다.
8. hop: 콘솔 세션은 `LastWakeAt`이 0이라 `:544`에서 human 턴으로 판정된다. 그래서 `origin=human, ai_hop=0`이 되고 `SetThread(tid,0,false)`로 스레드 동결도 풀린다. 그래도 `:544`에 `!c.console &&`를 명시해 둔다.

### 2.4 `<사람>.console` 발신자 처리

**권고: 가짜 세션 행.** `name='<p>.console', host='', project='console', n=0, claude_session_id=''`, `key_hash`는 아무에게도 주지 않는 난수의 해시, `token_hash='console'`, `kind='console'`.

**대안 탈락 이유**:
- `from_sid=0`: 참여자, `CanRead`, 만료 반송에서 빠지고, 결국 `doSend`를 복제해야 한다.
- `doSend` 발신자 추상화: 수정 범위가 크다.

**오염 차단** (`kind='claude'` 필터를 넣을 곳):
- `liveCount`: `sessions.go:50`
- `checkRoom` 축출 쿼리: `:67`
- `LiveSessions`: `:329-343`. 사람만 지정한 수신자 해석, directory, DLP 알림, admin session list가 여기서 영향을 받는다.
- `SweepSessions`: `:373-380`
- `endForRevokedToken`의 `token_hash=''` 분기: `:438`

**수신자 해석**:
- `resolve.go`에 `consoleRe=^([a-z][a-z0-9]{1,15})\.console$` 분기를 추가한다. 사람이 있는지만 확인하고 그 이름을 그대로 쓴다.
- `x.console`로 보내는 메시지는 `reply_to`가 있을 때만 허용한다. `doSend` 에서 `reply_to` 가 없는데 사용자가 `req.To` 에 `.console` 을 직접 적었으면 400이다(콘솔이 임의 새 스레드 수신함이 되지 않게 하려는 것). 사람 이름만 적었는데 살아 있는 세션이 없어 서버가 `<사람>.console` 로 푼 폴백(관리자·콘솔 로그인 불가자 제외)은 이 검사에 걸리지 않는다.
- `x.console` 앞으로 온 메시지는 wake 대상이 아니다. 대기자가 없기 때문이다. 콘솔 "내 메시지"에서 보이고, 열면 `delivered_at`과 `read_at`이 찍힌다. 열지 않으면 TTL 7일 뒤 기존 규칙대로 만료되고 발신자에게 반송 알림이 간다.

### 2.5 상태 정의

수신자 행 단위로 계산하며, 순서대로 첫 번째로 맞는 것을 택한다. 순수 함수 `consoleState(rec, msgExpires, now)`다.

| 상태 | 조건 |
|---|---|
| 확인 | `acked_at≠0` |
| 거부 | `dlq_reason≠''` 이면서 `≠'expired'`. 현재 값은 `evicted`뿐이다(`sessions.go:81`) |
| 만료 | `dlq_reason='expired'`, 또는 `delivered_at=0 ∧ read_at=0 ∧ expires_at≤now`(스윕 전 1분 지연 보정) |
| 읽음 | `read_at≠0` (사람이 콘솔에서 읽음) |
| 전달됨 | `delivered_at≠0` (세션 inbox로 모델에게 전달) |
| 대기 | 그 밖 |

- 메시지 요약 `state`는 진행 순위(대기 0 < 전달됨 1 < 읽음 2 < 확인 3)의 최솟값이다. 수신자 전원이 만료나 거부이면 그 값을 쓴다.
- **한계**: 발송 시점에 거부된 hop_cap, dlp, rate는 저장되지 않으므로(PLAN 5.9) 콘솔의 "거부"에 나오지 않는다(열린 질문 2).

### 2.6 읽음 기록과 wake: 정확한 변경점

**PLAN 문구 "wake_cursor 전진"을 쓰지 않는 이유**: 커서는 최대 seq 표시다. 콘솔에서 읽은 메시지의 seq S로 커서를 올리면 S보다 작은 seq의 다른 미통지 메시지까지 wake가 사라진다. `delivered_at`을 찍는 방식도 탈락이다. 그러면 세션 inbox에서 빠져서 "inbox에 콘솔에서 읽음으로 남긴다"를 지킬 수 없다.

**권고**: `delivered_at=0`은 유지하고 수신자 행의 `read_at`으로 판정한다. `wake_cursor`와 `SetWake`는 바꾸지 않는다.

| 위치 | 변경 |
|---|---|
| `store/messages.go:375-380` `PendingWake` | `AND r.read_at=0` 추가. 통지 전에 콘솔에서 읽은 메시지로는 깨우지 않는다 |
| `:276-282` `UnreadCount` | `AND r.read_at=0` 추가. 다이제스트는 사람이 아직 안 본 것만 센다 |
| `:403-405`, `:437` `ExpireSweep` | SELECT와 UPDATE 모두에 `AND r.read_at=0` 추가. 사람이 읽은 메시지가 "미배달 만료"로 반송되지 않게 한다 |
| `:494-503` `DeadLetterFor` | 문구 판정에서 `read_at≠0`도 delivered로 본다 |
| `:296-327` `InboxSized` | 변경 없음. 계속 반환하고 `delivered_at`을 찍는다. 단 SELECT에 `r.read_via`를 더해 `Message.ReadVia`를 채운다 |
| `:76-92` `InsertMessage` | recipients INSERT에 `person`(이름에서 첫 `.` 앞부분) 추가 |
| `handlers.go:674-696` `msgJSON` | `ReadVia string json:"read_via,omitempty"` 추가. 옛 bridge는 이 필드를 무시한다(비엄격 디코드) |
| `internal/bridge/frame.go` `renderBlock` | 헤더에 `read_via=console` 표시. 클라이언트 릴리스가 필요하므로 후속 갈래 F로 미룬다 |

### 2.7 보안 헤더 (미들웨어 `consoleHeaders`, `/console` 전체)

- `Content-Security-Policy: default-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'`. `frame-ancestors`, `base-uri`, `form-action`은 `default-src`를 상속하지 않으므로 따로 적어야 한다.
- `X-Content-Type-Options: nosniff`
- `Referrer-Policy: no-referrer`
- `X-Frame-Options: DENY`
- `Cross-Origin-Opener-Policy: same-origin`
- `Cache-Control: no-store`: API, HTML, 자산 전부. 파일이 작아 캐시 이득이 없다.
- HSTS는 두지 않는다. 사설 CA 단일 호스트라 인증서 사고 때 사용자를 잠가 버릴 위험이 있다.

**정적 파일**:
- 허용 목록만 직접 서빙한다: `GET /console/{$}`와 `GET /console/invite`는 `index.html`, `GET /console/static/{file}`은 `app.js`와 `app.css`만. `GET /console`은 308로 `/console/`에 보낸다. FileServer와 디렉터리 목록은 쓰지 않는다.
- HTML에는 인라인 script, style, `on*` 속성이 없다. 렌더링은 `createElement`와 `textContent`만 쓴다.
- 금지 목록: `innerHTML`, `outerHTML`, `insertAdjacentHTML`, `document.write`, `eval`, `Function(`, 데이터 기반 `href`.
- 본문 표시는 CSS `white-space: pre-wrap`이다.
- 서버 응답 JSON은 Go 인코더가 `<`를 `\u003c`로 이스케이프한다.

### 2.8 감사

- `console.login`(actor=person, detail `{via:"token"|"invite"}`)
- `console.login_fail`(anonymous, ip): IP당 10회 차단이 있어 행 수가 상한을 가진다. 429 응답은 `rejectNoTx`처럼 1분 1행으로 묶는다.
- `console.logout`
- `console.read`(target=id, detail `{marked:bool}`)
- 답장: 기존 `send` 감사에 `via:"console"`을 더한다(`handlers.go:647`).
- `ack{via:"console"}`
- `invite.create`, `invite.revoke`, `invite.redeem`, `invite.redeem_fail`(사유는 detail에)
- `token.issue{via:"invite"}`, `token.reissue`

### 2.9 스키마 v4

`store.go:240` 뒤에 추가한다. **되돌리기 어려움**: 적용 후 옛 바이너리(serve와 admin 모두)는 기동을 거부한다(`store.go:255`). 롤백은 백업 복원뿐이다.

```sql
ALTER TABLE recipients ADD COLUMN person TEXT NOT NULL DEFAULT '';
UPDATE recipients SET person = substr(session_name, 1, instr(session_name, '.') - 1) WHERE instr(session_name, '.') > 0;
CREATE INDEX recipients_person ON recipients(person, message_id);
ALTER TABLE recipients ADD COLUMN read_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE recipients ADD COLUMN read_via TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN kind TEXT NOT NULL DEFAULT 'claude';
CREATE INDEX messages_from_person ON messages(from_person, seq);
CREATE TABLE console_sessions(id_hash TEXT PRIMARY KEY, person TEXT NOT NULL, token_hash TEXT NOT NULL, csrf TEXT NOT NULL,
  created INTEGER NOT NULL, expires INTEGER NOT NULL, ip TEXT NOT NULL DEFAULT '');
CREATE INDEX console_sessions_person ON console_sessions(person);
CREATE TABLE invites(hash TEXT PRIMARY KEY, person TEXT NOT NULL REFERENCES persons(id), created INTEGER NOT NULL,
  expires INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0, used_ip TEXT NOT NULL DEFAULT '', revoked_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX invites_person ON invites(person);
```

## 3. 변경 대상 파일

**신규**
- `internal/console/assets.go`: `//go:embed static`, `func FS() fs.FS`. server를 import하지 않으므로 순환이 생기지 않는다.
- `internal/console/static/index.html`, `app.js`, `app.css`
- `internal/console/assets_test.go`
- `internal/store/console.go`: 다음 함수들.
  - 콘솔 세션 CRUD
  - `CreateInvite`, `RedeemInvite`, `RevokeInvites`, `ListInvites`
  - `RevokeAllTokens`, `EnsureConsoleSession`
  - `MarkReadByPerson`, `AckByPerson`, `PersonIsParty`, `PersonParticipates`
  - `TeamEnvelopes`, `MyEnvelopes`, `PersonSummary`, `SweepConsole`
- `internal/store/console_test.go`: package store. v3 DB를 만든 뒤 v4로 올려 backfill을 검증한다.
- `internal/server/console_auth.go`: 래퍼, login, logout, me, redeem, reissue, 속도 제한, Origin과 CSRF 검사.
- `internal/server/console_api.go`: team, summary, mine, messages, threads, reply, ack.
- `internal/server/console_state.go`: 상태 함수, envelope 구조체.
- `internal/server/console_static.go`: 정적 서빙, 헤더 미들웨어.
- `internal/server/console_test.go`: package `server_test`. `server_test.go`의 `newEnv`, `mustToken`, `register`, `send`, `mailTurn` 헬퍼를 재사용한다.

**수정**
- `internal/store/store.go:240`: v4 마이그레이션
- `internal/store/messages.go`: 2.6절 표의 줄들, `Recipients` 스캔(:112-129)에 `read_at`, `read_via` 추가
- `internal/store/sessions.go`: :50, :67, :329-343, :373-380, :438
- `internal/server/server.go`:
  - :32-55 rateCounter 필드 4개(login IP, redeem IP, redeem 전체, reissue 사람)
  - :86 초기화
  - :92-108 라우트
  - :165 Sweep
  - :322-327 `reqCtx.console`
  - :339-349 `lookupToken` 추출
- `internal/server/handlers.go`:
  - :307-393 디코드 이후를 `runSend`로 추출
  - :441-457 콘솔 참여 분기와 `.console` 수신 조건
  - :544 human 강제
  - :647 감사 via
  - :674-696 ReadVia
- `internal/server/resolve.go:14-29`: console 분기
- `cmd/baton/admin.go:12-20, :50-59`: invite 명령과 `--url` 플래그
- `docs/API.md`: 4줄 범위 문구, 콘솔 절 신설
- `PLAN.md`:
  - 458줄: console 패키지는 자산만
  - 497~502줄: 로그인, 초대, 읽음 규칙 정정
  - 5.7절 343줄: 발급 방식
  - 13절 질문 3: 초대 링크와 `ca_sha256`을 DM으로 전달
  - 현재 미커밋 수정이 있으니 그 위에 얹어야 한다.
- (후속 F) `internal/bridge/frame.go`

## 4. 실행 순서와 작업 분할

파일이 겹치지 않게 나눴다.
- **0단계 (계약, 1명)**: `docs/API.md` 콘솔 절. 엔드포인트, JSON 필드, 오류 코드, 상태 표를 확정한다. B와 C는 이 문서만 보고 진행한다.
- **A. store** (`internal/store/*`): v4, 2.6절 쿼리, `sessions.kind` 필터, `console.go`, store 시험. 가장 먼저 시작한다.
- **C. 프런트** (`internal/console/*`): 0단계 직후 A, B와 병렬로 진행한다.
- **B. 서버** (`internal/server/console_*.go`와 handlers, server, resolve 수정): A의 함수 시그니처가 머지된 뒤 진행한다. `server.go`의 `Handler()`와 v4 마이그레이션은 각각 B와 A가 단독 소유한다.
- **D. admin CLI와 문서** (`cmd/baton/admin.go`, `PLAN.md`): A 이후 B와 병렬.
- **E. 서버 HTTP 시험** (`internal/server/console_test.go`): B 이후. 구현자와 다른 갈래가 쓴다.
- **F. bridge `read_via` 표시**: 클라이언트 릴리스와 함께 별도로 진행한다.

## 5. 위험 요소와 실패 모드

1. **[되돌리기 어려움] v4 마이그레이션.** 롤백은 백업 복원뿐이다. backfill이 이름 형식에 의존하는데, 이름은 서버가 만든 값이라 형식이 보장된다.
2. **[외부 영향] 초대 사용과 재발급은 그 사람의 모든 Claude 세션을 종료한다.** 팀 안내가 필요하다.
3. **사설 CA 경고 상태에서 초대 링크를 여는 문제(U30).** MITM이 있으면 경고를 넘긴 순간 코드를 가로채 토큰을 받을 수 있다. 화면의 `ca_sha256`을 DM 값과 대조하면 사후에 탐지할 수는 있지만 코드는 이미 소모된 뒤다(열린 질문 1).
4. **`kind` 필터 누락.** `LiveSessions`를 쓰는 곳에서 하나라도 빠지면 `grace` 같은 사람만 지정이 409 ambiguous로 바뀐다. 시험으로 고정한다(6절 15번).
5. **`neutralize` 재적용.** 콘솔 답장 제목이 이미 무해화된 원 제목에 다시 `neutralize`를 거치면 `‹‹‹`가 중복된다. bridge reply에 이미 있는 동작이라 수용한다.
6. **팀 현황 쿼리.** keyset 방식과 8명 규모라 문제가 없다. 수신자 조회는 기존 `recipientNames`의 N+1 패턴을 그대로 쓰며 limit 200이 상한이다.
7. **`navigator.clipboard`.** 인증서 경고를 넘긴 페이지에서 동작하지 않을 수 있다(취약). 수동 선택 폴백을 둔다.

## 6. 검증 방법

E 갈래의 `go test ./...`로 검증한다.

1. (처음 설계) 비당사자 `GET messages/{id}`는 403이고 응답에 `text` 키가 없다. 발신자와 수신자는 200이다. 2026-12-09 결정 이후에는 비당사자도 200이고 본문이 있으며 읽음·감사를 바꾸지 않는다.
2. team, mine 목록 응답을 재귀로 훑어 `text` 키가 없음을 확인한다(처음 설계는 비당사자 thread 응답도 포함했다).
3. mail 턴으로 hop=3까지 올린 스레드에 콘솔로 답장한다.
   - 응답 `ai_hop=0`, `threads.ai_hop=0`, `origin=human`, `from_session=b.console`, 감사 `via=console`
   - 이어서 상대 세션이 `b.console` 앞으로 reply하면 201이다.
   - `reply_to` 없이 `b.console`로 보내면 400이다.
4. 참여하지 않은 스레드에 답장하면 403이다. 가짜 토큰 패턴은 422, 실제 토큰은 422에 회수까지, 21번째 답장은 429다.
5. `<script>` 시험:
   - store에 `<script>alert(1)</script>` 제목과 본문을 직접 INSERT한다.
   - 응답 원문에 `<script`가 없고 `\u003cscript`가 있어야 한다.
   - assets 정적 검사: 금지 싱크, 인라인 `<script>`, `style=`, `on\w+=`가 없어야 한다.
6. CSRF 없음, 다른 세션의 CSRF, 교차 출처 Origin은 403이다. `text/plain` POST는 415다.
7. 쿠키 속성(HttpOnly, Secure, SameSite=Strict, Path=/console, Max-Age=43200, Domain 없음)을 확인한다. 쿠키 값이 토큰과 다르다.
8. `clock.Advance(12h+1s)` 후 401이고, Sweep 뒤 세션 행이 삭제된다.
9. 같은 IP에서 로그인 실패 10회 뒤에는 올바른 토큰도 429다. 10분 진행 후 통과한다.
10. `RevokePrefix`를 직접 호출해 admin 회수를 흉내 낸 뒤 기존 콘솔 세션은 401이다. DLP 자동 회수도 같다.
11. 초대:
    - 재사용은 400이다.
    - 24시간 1초 후에는 400이다.
    - `invites` 테이블에 평문이 없고 `hash==sha256(code)`다.
    - 사용 후 옛 Bearer 토큰은 401, 옛 콘솔 세션은 401, 옛 Claude 세션은 ended다.
    - IP당 10회와 전체 50회 실패 후 429다.
    - admin이 폐기하거나 재발행한 뒤 옛 코드는 400이다.
12. 재발급:
    - confirm이 틀리면 400, CSRF가 없으면 403이다.
    - 성공하면 새 토큰이 동작하고, 옛 토큰과 다른 브라우저 세션은 401이며, 현재 쿠키는 교체돼 동작한다.
13. wake:
    - M1(seq 작음)과 M2를 B에게 보내고 콘솔에서 M2만 읽으면 `/wait`가 `count=1`로 깨어난다. M1이 사라지지 않아야 한다.
    - 전부 콘솔에서 읽으면 `wake=false`다.
    - 세션 inbox는 여전히 반환하며 `read_via=console`이 붙는다.
    - `UnreadCount`는 0이다. 만료 스윕이 DLQ로 보내지 않는다.
14. 콘솔 ack는 내 수신 행 전부에 적용되고 감사가 남는다. 수신자가 아니면 403이다.
15. 콘솔 세션 행이 있어도 사람만 지정한 해석, directory, 16개 상한에 영향이 없다.
16. 보안 헤더 문자열이 정확히 일치하는지, 정적 파일 허용 목록 밖 경로가 404인지 본다.
17. 상태 함수 표 기반 단위 시험, v3에서 v4로의 마이그레이션과 backfill 시험.

## 7. 서버 교체 절차 (v4 마이그레이션 기준 예시, systemd 재시작, 무중단 불필요)

스키마를 올리는 릴리스의 교체 순서를 예로 든다. 경로는 권장 배치(1절) 기준이다.

1. 서버에서 새 버전을 빌드하고 `go test ./...`를 통과시킨다. 클라이언트는 바꾸지 않아도 된다(`read_via`는 옛 bridge가 무시한다).
2. `systemctl --user stop baton`
3. 백업: `cp -p ~/baton/data/mail.db{,-wal,-shm} ~/baton/backup/pre-v4-$(date +%Y%m%d%H%M)/`. 정지 후 세 파일을 함께 복사한다. 세 파일을 정지 없이 복사하면 일관성이 깨질 수 있다.
4. 현재 바이너리를 `~/baton/bin/baton.prev`로 보존하고 새 바이너리를 `~/baton/bin/baton`에 놓는다.
5. `baton admin init --db ~/baton/data/mail.db`를 실행해 마이그레이션을 미리 돌리고 "스키마 v4" 출력을 확인한다.
6. `systemctl --user start baton`. 저널에서 listening과 오류 없음을 확인한다.
7. 스모크:
   - 브라우저에서 `/console/`을 열고 응답 헤더를 확인한다.
   - `admin invite issue <id> --url https://<서버>:7443`로 초대를 만들어 사용해 본다.
   - 기존 세션에서 send와 wake가 정상인지 확인한다.
8. 롤백: 정지 → 백업한 세 파일 복원 → `baton.prev` 복원 → 시작. v4 DB에서 옛 바이너리는 기동하지 않으므로 바이너리만 되돌리면 안 된다.

## 8. 가정 등급

| 가정 | 등급 |
|---|---|
| 응답 필드를 추가해도 옛 bridge가 깨지지 않는다 | 확인됨(`client.go:134`) |
| 연결 1개로 트랜잭션이 직렬화되므로 초대 조건부 UPDATE는 원자적이다 | 확인됨(`store.go:86`, `_txlock=immediate`) |
| 사람 id에 `.`이 없어 이름 접두어로 사람을 유도할 수 있다 | 확인됨(`auth.go:18`) |
| SameSite=Strict와 Origin 검사로 세션 전 POST의 CSRF를 충분히 막는다 | 합리적 |
| 인증서 경고를 넘긴 페이지에서도 `navigator.clipboard`가 동작한다 | 취약 |
| 사용자가 개인 인증서 저장소에 CA를 관리자 권한 없이 등록할 수 있다(U30) | 취약 |

## 9. 열린 질문 (설계 당시 결정이 필요했던 것)

1. **초대 링크를 열기 전에 `ca.pem` 설치를 필수로 할지.** 경고를 넘기고 열면 LAN MITM이 초대 코드를 가로챌 수 있다. 필수로 하면 안전하지만 첫 단계가 늘어나고 U30(관리자 권한 필요 여부)에 걸린다. 권고는 "DM에 `ca_sha256`과 CA 설치 안내를 함께 넣고, 설치는 권장으로 둔다"이다.
2. **콘솔 상태 "거부"의 범위.** 현재 설계는 DLQ `evicted`(세션 정리로 인한 반송)만 거부로 보인다. 발송 시점에 거부된 hop_cap, dlp, rate 건은 메시지로 저장되지 않아 콘솔에 나오지 않는다. 이것까지 팀 현황에 보이려면 거부 건을 저장하는 별도 테이블이 필요하다. 권고는 "현재 범위 유지"다.
3. **초대 사용 시 기존 토큰 전부 폐기**를 확정해도 되는지. 그 사람의 모든 PC에서 Claude 세션이 끊기고 토큰을 다시 입력해야 한다. 권고는 폐기다.

## 10. 열린 질문 결정 (권고안 채택)
1. CA 설치는 권장(필수 아님), DM 에 ca_sha256 과 설치 안내를 함께.
2. "거부" 상태는 현재 범위(DLQ evicted) 유지.
3. 초대 사용·재발급 시 기존 토큰 전부 폐기.

## 11. 관리 기능 (스키마 v5)
- **관리자 분리**: `persons.admin=1` 인 사람만 `/console/api/admin/*` 를 쓴다(요청마다 DB 재확인, 비관리자 시도는 `admin.denied` 감사). 관리자 id(예: `admin`)는 Claude 플러그인으로 쓰지 않는다: `/v1/sessions/register` 는 403 `admin_no_agent`, `person admin <id> on` 은 기존 Claude 세션을 종료한다. 관리 키를 따로 두는 대신 id 를 분리한다.
- **권한 우회 차단**: 관리자 계정 관리는 CLI 전용이다(웹은 대상이 관리자이면 403 `target_admin`). 초대에 `created_by`(`cli` 또는 웹 관리자 id)를 저장해, `person admin <id> off` 가 그 사람이 발급한 대기 초대와 본인 대기 초대를 폐기한다. CLI `token revoke` 도 그 주인의 대기 초대를 폐기한다. redeem 감사에 `invite_created_by`·`invite_created_at` 이 남는다.
- **id 규칙**: CLI 감사 actor 는 `cli`(옛 행은 `admin`). 예약 id `cli`·`system`·`anonymous` 는 사람으로 만들 수 없다.
- **스키마 v5**(미배포이므로 한 단계로 유지): `persons.admin`, `invites.created_by`(+인덱스). 적용 뒤에는 옛 바이너리가 기동을 거부한다.
- **조회**: 무거운 조회(`team` 의 `q`·`state`, `team/kpi`)는 사람당 동시 1건(초과 429). `GET /console/api/envelopes/{id}` 는 비당사자도 봉투(본문 없음, 부작용 없는 폴링용)를 본다. 상세는 `docs/API.md`.

## 12. 비밀번호 로그인과 관리 세션 (스키마 v6)

**결정**
- 사람은 **아이디+비밀번호**로 콘솔에 로그인한다. 토큰(`btk_`)은 플러그인(기계)용이다. 비밀번호는 PBKDF2-SHA256(600000회, 16바이트 salt, `pbkdf2-sha256$600000$<salt>$<hash>`, 표준 라이브러리 `crypto/pbkdf2`, 비교는 `subtle.ConstantTimeCompare`)로만 저장해 관리자도 모른다. 규칙: 10~128바이트, 아이디 미포함 → 400 `weak_password`.
- 재설정은 **관리자가 만든 1회용 링크(`btr_`) + 본인의 플러그인 토큰**이다. 링크만으로는 안 되고(링크 유출 방어), 토큰은 그대로 유지된다. 가입(`bti_`)은 id+새 비밀번호를 받아 토큰 재발급·비밀번호 설정을 한 트랜잭션에서 한다. 이미 토큰이 있는 기존 사용자는 `login/setup`(id+토큰+새 비밀번호)으로 비밀번호를 처음 정한다(비밀번호가 있으면 409).
- **관리자 = 고정 아이디·비밀번호, 토큰 없음, 개인 로그인과 별개의 관리 세션**(쿠키 `__Host-baton_admin` 2시간, 헤더 `X-Admin-CSRF`, 테이블 `admin_sessions`). 관리자 비밀번호는 CLI(`password set`, 표준입력 두 번)로만 정한다. 모든 `admin/*` 는 관리 세션으로만 인가하고(개인 세션의 admin 플래그 경로 제거) 요청마다 `persons.admin=1` 을 다시 읽는다. 관리자 id 는 개인 login·setup·redeem·reset 이 안 된다. 승격(`person admin on`)은 토큰·Claude 세션·개인 콘솔 세션·초대·개인 비밀번호를 모두 회수한다.

**스키마 v6**(미배포이므로 한 단계): `persons.pw_hash`(빈 문자열=미설정)·`pw_set_at`, `invites.kind`(`join`|`reset`, 옛 행 `join`), `admin_sessions`. `persons.pw_set_via`, 마이그레이션이 기존 관리자의 개인 콘솔 세션·활성 토큰·대기 초대를 지운다. 적용 뒤에는 옛 바이너리가 기동을 거부한다.

**구현 규칙(재검토 시 근거)**
- **해시 계산은 DB 트랜잭션 밖에서** 한다. SQLite 연결이 1개라 0.3초 남짓의 PBKDF2 동안 트랜잭션을 잡으면 서버 전체가 멈춘다. 검증 경로는 읽기 tx 로 저장 해시를 읽고 → tx 밖에서 검증하고 → 쓰기 tx 에서 저장 해시(과 세션·토큰)가 그대로인지 다시 확인한다. 설정 경로(setup·redeem·reset)는 새 해시를 먼저 계산하고 쓰기 tx 하나에서 검증과 기록을 한다. 동시 계산은 세마포어 2건(초과 429 `rate_limited`, 실패로 세지 않음). 없는 id·미설정도 같은 비용의 더미 해시를 계산한다(타이밍으로 id 존재가 드러나지 않게). 해시 계산 자체는 코드가 유효한(소모 가능한) 때만 한다(junk 요청이 CPU 를 태우지 못하게).
- **속도 제한**: 실패 기준 IP(/64)별 30회/15분 + (아이디, IP/64) 쌍별 10회/15분 + 아이디 전체 100회/15분(login·setup·reset·password/change·reissue 공유, admin/login 은 별도 카운터). IP 한도를 넘은 요청은 아이디 카운터를 올리지 않고 즉시 429(한 호스트가 남의 아이디를 잠그지 못하게). 개인 로그인 계열에 관리자 id 는 세지 않고 401. 맵은 10000 항목 상한. 초대 사용(redeem)은 기존 IP 10회/10분을 유지한다. 시도를 먼저 세고 성공·무관한 거절이면 되돌리는 기존 방식이다.
- **코드 소모 순서**: 코드·id·종류(·토큰)를 소모 없이 먼저 확인하고, 모두 맞을 때만 조건부 UPDATE 로 소모한다. 틀린 id·종류·토큰·약한 비밀번호는 코드를 소모하지 않는다. setup 은 토큰 확인 뒤에만 409 를 낸다(토큰 없이 "id 존재 + 비밀번호 있음"이 새지 않게).
- **세션–토큰 묶음(0.3.5 에서 바뀜)**: 예전에는 비밀번호 로그인 세션을 가장 최근 활성 토큰에 묶어, 활성 토큰이 없으면 로그인되지 않았다. 토큰이 만료(마지막 사용 후 180일)되거나 PC 별 토큰을 개별 회수하면 웹 콘솔에서도 잠기는 막다른 길이 생겨 바꿨다.
  - 비밀번호 로그인·가입(redeem)·재발급 세션은 토큰에 묶지 않는다(`unboundToken`). 보안 근거: 비밀번호는 서버가 PBKDF2-SHA256 600000회로 검증하고 속도 제한(IP·아이디 쌍·아이디 전체)이 걸린 독립 자격이다. 토큰은 플러그인(/v1)용 자격이라 콘솔 로그인의 전제일 이유가 없다. 로그인으로 얻는 권한은 이전에도 "토큰이 하나라도 있는 사람" 수준이었고 토큰은 콘솔에서 새로 받을 수 있었다(비밀번호로 재발급).
  - 토큰을 증명으로 만든 세션(`login/setup`·`invite/reset`)만 그 토큰에 묶는다. 토큰이 유출돼 DLP 로 회수되면 그 토큰으로 만든 세션이 끊긴다.
  - 계정 침해 대응(관리자 전부 회수·비활성화)은 콘솔 세션과 **비밀번호도 함께 지운다**. 옛 규칙의 "회수 = 웹 접근 차단"을 비밀번호 삭제로 보존한 것이다. 복구는 새 가입 초대.
  - `consoleAuth` 는 요청마다 사람이 비활성화(`persons.disabled`)됐는지 보고, 묶인 세션이면 토큰도 다시 검증한다.
- **재설정 초대의 본인 확인(0.3.5)**: 재설정 링크(`btr_`)만으로는 비밀번호를 바꿀 수 없고 그 사람의 활성 토큰이 함께 필요하다(링크가 DM 에서 새도 계정을 못 가져가게 하는 장치다. 가입 링크는 토큰을 모두 회수하는 대신 링크만으로 쓰는 것과 대비). 토큰 값은 사용자가 다시 볼 수 없어 막히는 경우가 있었다. 최소 완화: **활성 토큰이 하나도 없는 사람은 링크만으로 재설정할 수 있다**(감사 `password.set{link_only:true}`). 근거: 활성 토큰이 있으면 플러그인 설정에서 값을 꺼낼 수 있어 요구를 유지하고, 없으면 확인할 토큰 자체가 없어 요구가 영구 막다른 길이다. 이때 링크 유출의 위험은 가입 링크(링크만으로 토큰·비밀번호를 새로 만든다)보다 작다. 토큰이 있는데 분실한 사람은 관리자가 가입 초대를 다시 발급한다(기존 토큰 전부 회수).
- 비밀번호 설정·변경·재설정은 그 사람의 다른 콘솔 세션을 지운다(변경은 현재 세션 유지).
- 알려진 한계: 같은 IP(/64)에서 남의 id 로 10번 실패하면 그 IP 에서만 15분간 그 id 가 막힌다. 여러 IP 가 합쳐 100번 실패하면 모든 IP 에서 막힌다(무차별 대입 방어의 대가로 받아들인다). 관리자 id 는 관리 로그인 전용 카운터를 쓰고, 개인 로그인 계열의 관리자 id 시도는 세지 않는다.
- **관리자 토큰 잔존 차단**: v6 마이그레이션이 관리자의 활성 토큰·대기 초대를 회수하고, `/v1` 인증은 관리자 토큰이면 401, CLI `token issue` 는 관리자를 거부한다.
- **setup 직후 재발급 지연**: `persons.pw_set_via='setup'`(v6) 이고 `pw_set_at` 이 24시간 안이면 `token/reissue` 는 403 `reissue_cooldown`. 가입·재설정·CLI 경로는 표시를 지운다. 비밀번호 변경은 진행 중인 지연을 그대로 둔다.

## 13. 화면 디자인: 계주 테마

콘솔의 모양은 "계주(이어달리기)" 디자인 시스템을 따른다. 세션은 레인의 주자, 메시지는 바통, 전달·읽음·확인은 구간 기록, 확인 대기는 인계 구역이다.

- **CSS 는 한 파일**(`app.css`): 내장 글꼴 → 토큰(`:root`) → 구성 요소(`bt-` 접두사) → 콘솔 전용 배치·보강 순서다. 범위 클래스 `bt` 는 `<body>` 에 있고 토스트·확인 대화상자도 body 에 붙는다. 이전의 검은 상단 바·전광판식 KPI·천공선 우편 티켓은 없다(상단 바는 흰 판 + 아래 트랙 띠).
- **색 규칙**: 검정(`--ink`)은 글자와 아이콘 선에만 쓴다. 트랙색(`--route`)은 선택·주 버튼·진행선, 바통 노랑은 강조·대기·인계, 인필드 초록은 완료·확인, 진홍은 거부·삭제에만 쓴다. 점선은 쓰지 않는다(`assets_test.go` 가 막는다).
- **말**: 계주 말은 로그인(출발선·출발), KPI(넘긴 바통·출발 대기·인계 대기·시간 초과·실격), 상태 배지·칩(대기→출발 대기, 만료→시간 초과, 거부→실격), 세션 상태(달리는 중·잠시 멈춤·신호 없음), 트랙의 바통 건네기, 내 메시지 전환(받은 바통·넘긴 바통), 타임라인(N구간)에만 쓴다. 원래 말은 `title`·설명 줄·`aria-label` 에 남긴다. 오류·확인·DM·설치 안내 문구는 바꾸지 않는다.
- **확인 창**: 브라우저 기본 확인창 대신 `confirmDialog({title, body, ok, danger})`(`<dialog class="bt-dialog">` + `showModal()`)를 쓴다. 첫 포커스는 취소, Esc 는 취소이고, 화면 이동·`S.cleanup`·로그아웃·세션 만료(401)에서는 열린 창을 취소로 닫는다. 확정 뒤에는 대상 요소가 아직 화면에 있는지 다시 확인한 다음 동작한다.
- **레인 위치**: 세션 레인의 주자 위치는 `pos-0`~`pos-10` 클래스와 CSS 변수 `--p` 로 정한다(인라인 스타일 없음).
- **CSP 규칙은 그대로**: `innerHTML`·인라인 스타일·`style` 속성을 쓰지 않고, 모양은 클래스로만 바꾼다. 1100/860/560 px 중단점, 좁은 화면의 세션 표(`data-l`), 구조 안내 인쇄 규칙, `prefers-reduced-motion` 은 유지한다.

### 13.1 트랙 움직임

서버와 DB 는 바꾸지 않고 `app.js` 안에서만 정한다. 순수 계산은 `<track-layout>` 구간에 있고 `internal/console/testdata/trackharness.js` 가 시험한다.

- **위상 기준점**: 달리는 주자의 자리는 기준점 `{lane,u,at,v}` 에서 계산한다(`TKM`, 탭 안에서만 기억). 다시 그려도 이어 달리고, 멈추면 그 자리에 서며, 바통 장면이 끝나면 지금 자리를 새 기준점으로 삼는다. 그래서 바통을 주고받은 주자의 자리는 새로고침 전까지 다른 브라우저와 다를 수 있다.
- **제자리**: 서 있는 주자는 다른 주자가 새로 멈춰도 자리를 옮기지 않는다. 방금 멈춘 주자는 멈춘 그 자리에 서고, 누군가와 포개지면(18px 미만) 레인을 따라 24px 안에서 비킨다. 그 안에 자리가 없으면 겹친 채 선다.
- **바통 장면**: 트랙 구간 좌표 위에서 쫓아가 건넨다. 다른 주자를 피하지는 않는다.
- **걷기**: '달리는 중'이고 `max(등록 시각, 이 탭이 본 출발 시각, 마지막 바통 시각)` 에서 한 시간이 지나면 걷는다. 바통 시각은 보낸 쪽은 메시지를 보낸 시각, 받은 쪽은 전달(또는 읽음) 시각이고 대기·만료·거부된 것은 받은 쪽에 치지 않는다. 서버 시각이라 새로고침해도 유지되지만 바통 목록(`GET /team?limit=50`)에 남은 메시지까지만이고, 콘솔 수신함(`<사람>.console`)으로 보낸 메시지와 답장도 보낸 쪽에 친다. system 메시지는 치지 않는다. 방 글은 목록 응답에 없어 보낸 것도 받은 것도 치지 않는다. 이 탭이 본 출발은 세션이 새로 들어옴, '신호 없음'에서 벗어남(어느 상태로든), '달리는 중'이 아닌 상태가 60초 넘게 이어진 뒤 다시 달림이다. 60초보다 짧은 '잠시 멈춤'은 대기 재연결 틈으로 보고 이어서 잰다. 한계: 관찰 기록이 없는 세션(새로 연 탭의 목록에서 이미 달리던 것, 팀 화면을 떠났거나 가려졌던 사이에 다시 달린 것)은 바통 기록도 없으면 등록 시각으로 재므로, 재개한 오래된 세션은 그런 탭에서 바로 걷는다. 달리기에서 걷기로의 전환은 시각 갱신 주기(20초)만큼 늦을 수 있고, 바통으로 다시 달리는 전환은 바통 목록을 받은 직후다.
- **한계(새로고침 직후)**: 세션 목록이 바통 목록보다 먼저 오면, 최근 바통이 있는 오래된 주자는 걷기로 먼저 그려졌다가 달리기로 바뀐다. 그때 자리는 걷기 위상에서 이어지므로 다른 브라우저와 다를 수 있다.
- **들어옴·나감 효과**: 직전 세션 목록과 비교해 만든다. 처음 받은 목록, 탭이 가려졌거나 팀 화면을 떠났다 돌아온 직후, 움직임 줄이기에서는 만들지 않는다. `#번호` 만 바뀐 이름은 교체로 보고 뺀다. 훅 종료·정리·상한 축출은 구분하지 않고 모두 나감이다. 한 번에 각각 8개까지만 효과를 준다.
- **한계(효과 수)**: 한 번에 9개 이상 들어오거나 나가면 넘는 것은 효과 없이 바로 나타나거나 사라진다.
- **한계(움직임 줄이기)**: 화면을 보는 도중에 켜면 트랙을 다시 그리기 전까지는 이미 돌던 움직임이 남는다.
- **한계(Firefox)**: 콘솔 창에 이 변경 전부터 있던 CSP 경고가 남는다.
- **로그인 오버레이**: `<body>` 직속 SVG 트랙을 로그인 뒤 팀 현황 트랙 자리로 줄인다. 폭 1000px 이하, 팀 현황이 아닌 주소, 2.5초 안에 트랙이 없거나 접속된 세션 칸을 접은 경우에는 흐려지며 사라진다. 움직임 줄이기에서는 바로 없앤다. 쿠키로 바로 들어오면 나오지 않는다.

## 14. 브라우저 알림과 탭 제목의 안 읽음 수

새 받은 메시지를 탭이 가려져 있어도 알아챌 수 있게 한다. 서비스 워커와 웹 푸시는 쓰지 않으므로 **콘솔 탭이 열려 있는 동안에만** 동작한다(탭을 닫으면 알리지 않는다).

- **전역 감시**: 개인 로그인이 있는 동안 화면과 상관없이 도는 감시(`watchEnsure`/`watchTick`)가 따로 있다. 화면별 폴러(`pollStart`)는 그대로다. 간격은 보일 때 15초, 가려졌을 때 30초이고 오류가 이어지면 두 배씩(최대 120초) 늘린다. 매 주기에 받은 메시지 목록(`GET /mine?box=in&limit=50`)을 **한 번** 읽는다. 변경 커서(`GET /changes`)로 거르지 않는 것은 그 값이 팀 세션 상태 변화로 거의 매번 바뀌어 거르는 효과가 없기 때문이다(요청 수는 주기당 1건). 더 가볍게 하려면 서버에 내 콘솔 수신함의 안 읽음 수·최신 seq만 주는 응답이 필요하다(미구현).
- **탭 제목**: 내 콘솔 수신함의 안 읽은 메시지 수를 `(2) baton 콘솔` 처럼 앞에 붙인다. 알림을 켜지 않아도 동작한다. 대상은 받은 최신 50건 중 수신 행의 세션이 `<나>.console`(받을 세션이 없을 때 서버가 쓰는 콘솔 수신함)이고, 내가 보낸 것이 아니며, 읽음·확인이 없고 만료·거부가 아닌 것이다. Claude 세션이 받은 메시지는 세지 않는다(목록 화면의 안 읽음 강조는 그대로다). 99를 넘으면 `99+`. 화면이 제목을 바꿀 때는 `setTitle()` 을 쓴다.
- **알림 켜기/끄기(기본 켜짐)**: 켬 상태의 기본값은 "켜짐"이다. `localStorage` 의 `baton.notify|<사람>` 값이 `0` 일 때만(상단 바 종 버튼으로 끈 경우) 꺼진 것으로 보고, 없거나 `1`(0.3.9 에서 켠 사람)이면 켜진 것으로 본다. 0.3.9 에서 종 버튼으로 끈 사람은 그때 키를 지웠기 때문에 키가 없어 이제 켜짐이 된다(의도된 동작: 기본 켜짐으로 바꾸면서 옛 끔 표시는 이어받지 않는다. 다시 끄면 `0` 이 남는다). 알림은 켜짐이면서 브라우저 권한이 `granted` 일 때만 뜨므로, 이미 허락한 브라우저는 로그인 직후부터 아무것도 누르지 않아도 동작한다. 종 버튼은 "켜짐이면서 허락됨"일 때만 종 아이콘이고(그 밖에는 빗금 친 종), 그때 누르면 끈다(`0` 저장). 화면이 낡았을 때(밖에서 권한이 바뀐 뒤)는 누른 것으로 치지 않고 지금 상태로 다시 그리기만 한다. 꺼져 있거나 아직 허락되지 않았으면 누를 때 클릭 안에서 `Notification.requestPermission()` 을 부르고 허락되면 `1` 을 남긴다(브라우저·사람별). 저장소를 못 쓰면(차단·시크릿 모드) 메모리에만 두어 이번 탭에서만 유지되고 토스트로 알린다. 다른 탭에서 바꾸면 `storage` 이벤트로 종 버튼과 안내 띠를 맞춘다. 보안 맥락(https·localhost)이 아니거나, 브라우저가 지원하지 않거나, 권한이 차단됐으면 이유를 경고 토스트로 알리고 켜지 않는다. 권한 창이 떠 있는 동안 로그아웃·다시 로그인했으면 결과를 버린다.
- **안내 띠**: 권한이 `default`(아직 묻지 않음)이고 사용자가 끄지도 미루지도 않았으면, 로그인 뒤 상단 바 바로 아래에 "새 메시지를 브라우저 알림으로 받으려면 알림을 켜세요" 띠(`.bt-nbar`)를 띄운다(`bannerEnsure`). [알림 켜기] 클릭 안에서만 권한 창을 부르고, 권한 창을 자동으로 띄우지 않는다. [나중에] 는 `baton.notify.later|<사람>`=`1` 로 남겨 이 사람·브라우저에서 다시 띄우지 않는다(저장 불가면 이번 탭만). 권한이 차단(`denied`)이거나 미지원·비보안 맥락이면 띠를 띄우지 않는다. 띠는 스크롤과 함께 올라가며(고정하지 않음), 콘솔 화면이 아닐 때(`CUR !== 'console'`: 구조 안내·초대·재설정)나 상단 바가 숨겨져 있을 때는 그리지 않고 치운다. 로그아웃이 진행 중일 때(`NW.leaving`)도 다시 그리지 않는다. 띠의 [알림 켜기] 는 끄는 분기가 없는 전용 함수(`notifyEnable`)를 부른다: 이미 켜짐이면 다시 그리기만 한다. 사이트 설정·다른 탭에서 권한이 바뀌면 탭이 다시 보일 때·포커스를 받을 때·권한 변경 이벤트(`navigator.permissions.query`)에서 띠와 종 버튼을 다시 그린다. 켜기 직전부터 있던 메시지는 알리지 않는 규칙은 그대로라서, 기본 켜짐에서도 감시의 첫 주기가 기준선이 된다.
- **무엇을 알리나**: 감시를 시작한 뒤(또는 알림을 켠 뒤)에 새로 보인 **내 콘솔 수신함(`<나>.console`) 앞으로 온** 안 읽은 메시지만. 이 기능의 목적은 Claude 세션 없이 콘솔만 열어 둔 사람이어서, Claude 세션이 받은 메시지는 알리지 않는다. 처음 읽은 목록(로그인 직후·켠 직후)은 기준으로만 삼아 알리지 않는다. 이미 본 메시지 id 는 기억해 다시 알리지 않고(최대 600개), 알림 `tag` 도 메시지 id 로 붙여 브라우저 쪽에서도 겹치지 않게 한다. 탭이 보이는 상태에서 지금 열어 둔 메시지는 알리지 않는다.
- **내용**: 제목은 `새 메시지 · <보낸 세션 이름>`, 본문은 메시지 제목(120자까지). 메시지 본문은 쓰지 않는다. 한 주기에 여러 건이면 `새 메시지 N건` 하나로 묶고 본문에 앞의 3건을 `세션: 제목` 으로 적는다. 서버 문자열은 알림 API 에 텍스트로만 넘긴다.
- **클릭**: 탭에 포커스를 주고 그 메시지 상세(`#/mine/in/<id>`, 묶음이면 `#/mine/in`)로 이동한다. 구조 안내·초대·재설정 같은 단독 화면에서 눌렀으면 같은 페이지 안에서 `/console/#/mine/in/<id>` 로 옮겨 콘솔을 다시 그린다. 알림을 만든 사람과 지금 로그인한 사람이 다르면 포커스만 주고, 일회성 토큰·링크가 떠 있으면(`S.secretLive`) 이동하지 않고 토스트로 안내한다. 메시지를 열거나 확인해 읽음이 찍히면 다음 주기를 기다리지 않고 바로 다시 센다.
- **멈춤**: 로그아웃·401(세션 만료)·로그인 세대가 바뀌면 감시를 멈추고 제목의 숫자를 지우며, 띄워 둔 알림을 닫는다(공용 PC 에 보낸 사람·제목이 남지 않게). 로그인·세션 만료 때 `S.lgen` 을 올려 옛 요청의 응답이 지금 상태를 건드리지 못하게 한다.
- **시험**: `assets_test.go` 의 `TestBrowserNotification` 이 정적 규칙(권한 요청, 보안 맥락 안내, 가려진 탭 간격, 서비스 워커·본문 미리보기 없음)을 본다. 브라우저 시험은 `Notification` 과 `document.visibilityState` 를 기록용 대역으로 바꾼 Playwright 로 켜기 → 다른 세션이 보냄 → 가려진 탭에서 알림 1건 → 클릭 시 상세 이동 → 내가 보낸 것·기존 것은 알림 없음, 새 2건은 묶음, 로그아웃 뒤 중단, 차단 안내를 확인했다(`notify.py`). 기본 켜짐은 `TestBrowserNotification` 의 정적 검사(`getItem(k) !== '0'`, `bannerEnsure(`, `notifyDefer(`, `notifyEnable(`, `permissions.query`, `NW.leaving`)와 `notify2.py`(granted 면 무조작 알림·기준선, default 면 띠→켜기, [나중에] 후 재표시 없음, denied 면 띠 없음, 저장 값 `1`/`0` 호환, 1280·390 레이아웃)와 `notify3.py`(밖에서 granted 로 바뀐 뒤 띠·종 버튼을 눌러도 꺼지지 않음, 탭이 다시 보일 때 다시 그림, 로그아웃 중 띠 없음)로 확인했다. 실제 OS 알림 표시와 브라우저별 권한 창은 대역이라 확인하지 못했다.
- **한계**: 탭이 닫혀 있거나 브라우저가 가려진 탭의 타이머를 크게 늦추면(절전·메모리 절약) 알림이 늦는다. 최신 50건 밖으로 밀려난 메시지는 세지도 알리지도 못한다. 같은 사람이 탭을 여러 개 열면 탭마다 알리지만 `tag` 가 같아 대부분의 브라우저가 한 알림으로 합친다.
- **구조 안내 화면**: `/console/guide` 의 그림(4·5번 표시)과 "주요 흐름"에 두 기능을 적었다. 4. 받을 세션이 없을 때(사람 이름으로 보냈는데 `/baton:join` 한 세션이 없으면 콘솔 "내 메시지"에 쌓이고, 콘솔에서 답장하면 보낸 Claude 세션으로 가며 Claude 세션은 깨우지 않는다. 정확한 세션 이름으로 보냈는데 그 세션이 없으면 거절되고, 관리자 계정과 콘솔 비밀번호를 아직 정하지 않은 사람 앞으로 보낸 것도 거절된다) 5. 브라우저 알림(기본 켜짐·처음에는 안내 띠의 [알림 켜기]로 권한 허락, 종 버튼으로 끔, 탭을 닫으면 안 옴, 사설 인증서를 브라우저가 신뢰해야 켤 수 있음, 제목의 (N)). 6. 방(단톡방)은 15절의 화면과 같은 내용(참여자만 글을 봄, 언급한 대상만 깨움, 공개·비공개, 보관)을 적었다.

## 15. 방(단톡방) 화면

계약은 [ROOMS-PLAN.md](ROOMS-PLAN.md) §1·2·6·8. 콘솔은 `/console/api` 의 `/rooms*` 만 쓴다.

- **상단 탭 "방"**: 내 방의 안 읽음 합을 배지(`bt-tabn`, 99 초과는 `99+`)로 보인다. 전역 감시 주기(`watchTick`)와 방 화면에서 `GET /rooms` 로 갱신한다. 서버가 방 API 를 모르면(404·405·501) 배지를 끄고 더 묻지 않는다.
- **`#/rooms`**: 내 방(안 읽음·언급 수), 공개 방 둘러보기(참여 버튼), 방 만들기(이름 규칙을 입력 중에 검사: `^[a-z][a-z0-9-]{1,31}$`, 끝 `-`·`--` 금지, 예약어, 팀원 id 와 같은 이름 거부 / 공개·비공개 / 주제). 10초마다 보일 때만 갱신한다.
- **`#/r/<slug>`**: 시간순 타임라인(최신이 아래, 맨 위의 "이전 글 더 보기"로 `before=<seq>` 페이지), 날짜 구분선, "여기부터 새 글" 표시, 답장 인용, 스레드 수. 입력창은 Ctrl+Enter 로 보내고 초안을 `sessionStorage`(`baton.draft|<사람>|room|<slug>`)에 둔다. 언급 고르기는 참여자와 살아 있는 세션(최대 4). 5초마다 보일 때만 최신 글을 읽고, 글이 이미 화면에 있으면 다시 그리지 않으며(입력창은 폴링과 별개 노드라 작성 중에도 유지), 아래에 있지 않으면 "새 글 N개 ↓" 로만 알린다. 보이는 동안 `POST /read {seq}` 로 읽음 커서를 앞으로 보낸다.
- **스레드 옆 창** `#/r/<slug>/t/<tid>`: 그 스레드의 글(불러온 범위 안)과 "이 스레드에 답장". 닫으면 참여자 패널로 돌아간다.
- **참여자 패널**: 명단·역할, owner 는 추가·내보내기·보관, 모두 나가기. 내보내기·나가기·보관은 위험 `confirmDialog`. 보관된 방은 입력창 대신 읽기 전용 안내만 보인다. 비참여·없는 방은 404 와 같은 "방을 찾을 수 없습니다" 화면(존재 여부를 구분하지 않는다).
- **관리자 화면**: "방" 구역에 이름·공개 범위·참여자 수·owner·마지막 활동만 보이고(제목·본문 없음) 보관·owner 지정·내보내기를 한다.
- **구조 안내**: 흐름 6 "방(단톡방)"과 그림의 6 번호(메시지·스레드 블록)를 추가했다.
- **오류 문구**: `not_member`·`room_archived`·`room_exclusive`·`room_hop_cap`·429 를 `roomErr` 가 한국어로 바꾼다.
- **폴링과 입력 보존**: 방 글은 변경 커서에 들지 않으므로 방 화면은 자기 폴러(5초, 보일 때만)를 쓴다. 입력창·참여자 추가 입력칸은 한 번 만든 노드를 계속 쓰고(보관 여부가 바뀔 때만 읽기 전용 안내로 교체), 15초마다 하는 방 상세 갱신은 바뀐 부분(명단·버튼·머리)만 다시 그려 입력 중인 포커스·한글 조합·내용이 끊기지 않는다.
- **글 누락 방지**: 폴링은 화면이 가진 마지막 seq 에 닿을 때까지 `before`/`next_before` 로 거슬러 읽는다(최대 4쪽 200건). 그보다 많이 쌓였으면 타임라인에 "중간 글 더 보기" 구간을 남기고, 읽음 커서는 화면에 이어 붙은 구간(틈 앞의 마지막 seq)까지만 앞으로 보낸다. 순서가 어긋나거나 중복된 글은 seq 로 정렬·중복 제거한다.
- **오류 문구**: 429 는 서버가 준 메시지를 그대로 보인다(방 글 속도, 방 만들기 하루 한도 등을 구분). 방 보관 뒤에도 "방 나가기"는 남는다(참여 방 수 상한에 보관 방도 들어간다).
- **시험**: `rooms.py`(방 흐름 전체), `rooms2.py`(입력 보존·54건 누락·보관 방 나가기). 틈 구간(200건 초과)은 발송 한도(사람 10분 40건) 때문에 e2e 로 만들기 어려워 정적 검사만 한다.

## 16. 본문 마크다운 표시

메시지 본문(상세·스레드 화면·방 타임라인·방 스레드 창)을 마크다운으로 보인다. 외부 라이브러리 없이 `app.js` 의 `md:begin`~`md:end` 구역에 작은 파서를 두었고, 서버는 그대로다(저장값은 원문).

- **지원**: 제목 `#`~`###`(4개 이상은 3단으로), 문단과 줄바꿈(한 줄 바꿈도 `<br>`), `**굵게**`·`*기울임*`·`~~취소선~~`, 인라인 `코드`, 코드 블록(``` 또는 ~~~, 언어 표시는 무시), `>` 인용(최대 3단), 순서 없는·있는 목록(중첩 1단), GFM 표(정렬 `:--`·`:-:`·`--:`), `[글](주소)`, 맨 URL 자동 링크, 수평선. 밑줄 `_` 강조는 쓰지 않는다(`snake_case` 보호).
- **서버가 꺾쇠를 바꾼다**: 저장 시 `<`·`>` 가 `‹`·`›` 로 바뀌므로(API.md) `›` 로 시작하는 줄도 인용으로 본다. HTML 태그는 원래 글자(`‹b›`)로 보인다.
- **안전**: DOM 은 `createElement`·`textContent` 로만 만들고 HTML 은 해석하지 않는다. 링크는 `http`/`https`(`new URL` 로 검증)만 `a`(`target=_blank`, `rel="noopener noreferrer nofollow"`)가 되고 `javascript:`·`data:`·`//host` 등은 원문 그대로 글자로 남는다. 이미지 `![alt](url)` 은 `img` 를 만들지 않고 "이미지: alt" 링크로만 보인다(외부 요청 금지, CSP `img-src 'self'`).
- **비용 상한**: 블록은 줄마다 한 번, 인라인은 문단마다 한 번 훑는다. 역추적하는 정규식은 쓰지 않고, 링크 주소(2048자)·강조 중첩(32단)·인용 깊이(3단)·표(열 64개·칸 4000개, 넘으면 표가 아니라 글자로 보인다)·본문 크기(12만 자 넘으면 서식 없이 글자 그대로)에 상한을 둔다. 실제 입력 상한은 서버의 본문 32KiB 다(이스케이프 전). 백틱·대괄호 짝은 문단마다 한 번 만든 표로 찾는다. 목록 항목 안의 들여쓴 코드 블록(```)을 지원하고, 번호 목록은 `1.` 로 시작할 때만 앞 문단을 끊는다. 서버가 `<url>` 을 `‹url›` 로 바꿔 저장하므로 `‹`·`›` 도 주소 경계다.
- **모양**: `app.css` 의 `.bt-md` 하위 클래스만 쓴다. 코드 블록(`.bt-md__pre`)과 표(`.bt-md__tw`)는 안에서 가로 스크롤하고 페이지는 넘치지 않는다(스레드 목록 그리드에 `minmax(0, 1fr)`).
- **원문 토글**: 메시지 상세의 본문 머리에 "원문"/"서식 보기" 버튼이 있다. 원문은 `pre` 에 서식 없이 보이고(복사하기 쉽게 전체 선택) 상태는 폴링 갱신에도 메시지별로 유지된다.
- **한 줄 미리보기**: 방 답장 대상 줄·인용 줄처럼 본문 첫 줄을 보이는 곳은 `mdPlain` 으로 마크다운 기호를 벗긴 평문을 쓴다(제목은 원래 평문이라 그대로).
- **시험**: `assets_test.go` 의 `TestMarkdownBody`(구역·상한·금지 요소·`pre-wrap` 제거·스크롤 규칙)와 `TestMarkdownParserNode`(파서 구간을 `testdata/mdharness.js` 로 node 에서 돌려 표 상한·항목 안 코드 블록·번호 목록·`‹›` 주소·위험 스킴을 확인, node 가 없으면 건너뜀). e2e `md.py` 는 저장소 밖(작업 스크래치)에 있다: 요소별 렌더, 위험 스킴, `<script>` 글자 표시, 병적 입력 시간, 상세·스레드·방, 390px 가로 넘침과 표·코드 스크롤, 콘솔 오류 0. 저장소의 Playwright 의존이 없으므로 `scripts/testdata` 로 옮기기보다 node 하니스를 늘리는 쪽을 권한다.

## 17. 메시지 목록을 대화(스레드) 단위로 묶기

"내 메시지"(`#/mine/all|in|out`)와 "팀 현황"(`#/team`)의 목록은 한 줄이 메시지가 아니라 **대화(thread_id) 하나**다. 서버가 스레드 요약을 준다(`GET /console/api/mine/threads?box=all|in|out`, `GET /console/api/team/threads`, 계약은 API.md "스레드 목록·읽음"). 화면은 줄마다 스레드를 따로 받지 않고, 한 쪽(기본 50건)을 한 번에 받는다.

- **줄 모양**: 참여자, 마지막 활동 시각, 원글 제목, 마지막 글 미리보기(`보낸 이: 평문`, `mdPlain`), "메시지 N" 건수, 안 읽은 수(숫자 배지 + 스크린리더용 문구), 마지막 글의 종류·상태 배지, 동결(`frozen`) 표시. (처음 설계는 마지막 글이 내가 당사자가 아니면 서버가 `preview` 키를 빼서 "보낸 이 · 본문은 당사자만 봅니다"로 보였다. 2026-12-09 결정 이후 `preview` 는 항상 있다.) 정렬은 서버의 마지막 글 seq 내림차순이고 더 보기는 `next_before` 커서다. 방 글은 목록에 없다(방 탭에서 본다).
- **내 메시지 탭**: `전체`(기본)·`받은 바통`·`넘긴 바통` 은 `box` 값이다. 상태 칩·검색은 서버 필터가 없어 클라이언트에서 마지막 글 상태·참여자·제목·미리보기로 거르고, 비어 보이면 몇 쪽 더 가져온다. 팀 현황은 `person`·`q` 만 서버로 보내고 상태 칩은 같은 방식으로 클라이언트에서 거른다.
- **이동**: 넓은 화면(목록·상세 두 칸이 되는 폭, 860px 초과)에서는 줄을 누르면 목록은 그대로 두고 **오른쪽 칸**에 스레드를 보인다. 해시는 목록 상태와 선택 스레드를 함께 담는다: `#/mine/all|in|out/t/<tid>`, `#/team/t/<tid>`(새로고침·뒤로 가기에 유지). 선택한 줄은 `aria-current` 로 강조한다. 좁은 화면(860px 이하)에서는 전체 화면 `#/t/<tid>` 와 [목록으로] 를 쓰고, `#/t/<tid>` 직접 링크(알림 등)도 그대로 전체 화면이다(좁은 화면에서 분할 해시로 들어오면 칸이 전체로 보이고 [목록으로] 가 있다). 팀 현황에서 내가 참여하지 않은 대화는 오른쪽 칸에 봉투 상세(`#/team/<id>`)를 보인다. 옛 링크 `#/mine/<함>/<id>`·`#/team/<id>`·`#/m/<id>` 는 그대로 메시지 상세다. 카드의 [상세] 는 같은 칸을 메시지 상세로 바꾼다. 스레드 본체는 `threadView(tid, host, {back, live, embedded})` 하나를 전체 화면(`showThread`)과 오른쪽 칸(`selectThread`)이 같이 쓴다. 스레드 화면은 열면서 내 안 읽은 메시지를 `POST /threads/{tid}/read` 한 번으로 읽음 처리하고(탭이 보일 때만), 내가 받은 가장 최근 메시지에 답하는 상자를 보인다(받은 글이 없으면 안내).
- **오른쪽 칸 갱신·정리**: 폴링 한 번이 목록 → 메시지 상세 → 오른쪽 칸 스레드(`refreshThread`) → KPI 를 차례로 갱신하고, 스레드 갱신이 실패하면 refresh 전체가 실패로 끝나 커서를 확정하지 않으므로(403·404 제외) 다음 주기에 다시 받는다. 이미 열린 줄을 다시 누르면 바로 새로 받는다. 스레드 칸에서는 `.bt-det` 의 `aria-live` 를 꺼서 갱신마다 전체가 읽히지 않게 한다(메시지 상세에서는 polite). 답장칸은 한 번만 만들고 갱신은 카드만 다시 그리므로 입력·포커스·IME·답장 대상 고정이 유지된다. 다른 줄·메시지 상세·다른 화면으로 가면 열려 있던 스레드 보기는 `destroy()` 로 정리되어(S.cleanup) 조회·읽음 요청과 탭 가시성 리스너가 멈춘다. 작성 중 확인창은 `S.split.dirty()` 가 오른쪽 칸 답장칸도 본다.
- **갱신**: 변경 커서가 바뀌면 첫 쪽만 다시 받아 줄 서명(`rowSig`)이 바뀐 줄만 다시 그리고 이전 순서를 유지하는 가장 긴 부분(LIS)은 두고 새 줄·순서가 바뀐 줄만 옮긴다(포커스·스크롤 유지). 알림 감시(`/mine?box=in` 폴링)와 탭 제목 (N)은 그대로다.
- **스레드 화면 답장**: 받는 사람은 입력칸 밖 글자("→ 세션 에게 답장 (제목)")로 보인다. 기본은 내가 받은 가장 최근 글이지만, 입력칸에 내용이 있거나 포커스가 있거나 카드의 "이 글에 답장"으로 고른 뒤에는 새 글이 와도 바뀌지 않는다. 폼은 한 번만 만들고 폴링 갱신은 카드 목록만 다시 그려 입력·IME·포커스를 건드리지 않는다. 첫 로드가 실패하면 화면에 오류와 [다시 시도]를 두고 변경 때마다 다시 받으며(403·404 는 멈춤), 읽음 POST 는 화면에 붙고 탭이 보일 때만 보내고 실패하면 다음 갱신에서 다시 한다. 읽음·안 읽음은 내가 받은 글(보낸 이가 내가 아닌 것)만 센다. 목록으로 돌아가는 곳(`S.back`)은 한 번 쓰고 비운다.
- **팀 현황 줄 이동**: (처음 설계) 내가 참여하지 않은 대화는 스레드 본문을 못 여니 마지막 글의 봉투 상세(`#/team/<id>`)로 갔고 미리보기 키가 없으면 "본문은 당사자만"이었다. 2026-12-09 결정으로 미리보기는 항상 있고 참여하지 않은 대화도 스레드로 열린다. 미리보기가 비면 "(본문 없음)", 평문이 비면 "(서식만 있는 글)". 마지막 글이 확인 요청이면 "확인요청" 배지.
- **검색**: 내 메시지는 참여자·마지막 글 보낸 세션·제목·미리보기로 클라이언트에서 거른다(수신 세션 이름은 목록 응답에 없다). 검색어가 있으면 빈 결과에서 자동으로 더 가져오지 않고 [더 보기] 안내만 한다.
- **알아 둘 점**: 이전에는 `mine?box=in` 이 내가 참여한 방에서 나를 언급한 수신 행도 실었지만 스레드 목록에는 방 글이 없다. 언급은 방 탭의 안 읽음·언급 배지로 본다.
- **시험**: `assets_test.go` 의 `TestThreadGroupedLists`. e2e `threads3.py`(오른쪽 칸·해시 유지·뒤로 가기·옛 링크·작성 중 폴링 유지·비참여 대화·정리·390px 전체 화면)와 `threads.py`: 묶기·정렬·건수·미리보기·안 읽음, 줄마다 스레드 조회가 없음, 전체/받은/넘긴, 스레드 열기 읽음 처리(한 번)·답장, 새 대화·새 글 반영, 팀 현황(비당사자 미리보기 없음), 더 보기, 390px, 비참여자, 콘솔 오류 0.

## 18. 첨부 내려받기 칩(파일 전송 1단계)

계약은 [FILES-PLAN.md](FILES-PLAN.md) 4절이다. 콘솔은 받은 첨부를 내려받기만 하고 올리기·미리보기는 하지 않는다.

- **어디에**: 메시지 상세(본문 아래), 스레드 화면의 카드, 방 타임라인 글(2026-12-09 이후 당사자가 아니어도). 목록·봉투 응답에는 서버가 `attachments` 키를 주지 않으므로 칩이 없다.
- **칩**: 이름(`textContent`, 긴 이름은 말줄임), 크기(`fmtBytes`), `<a href="/console/api/attachments/{id}" download="이름">`. 같은 출처 GET 이라 CSRF 헤더 없이 브라우저가 내려받는다(서버가 `Sec-Fetch-Site` 를 본다). 접근 이름은 "이름 내려받기 (크기)".
- **만료**: `expired` 면 링크 없는 `span.bt-att.is-expired`(취소선·"만료"·`aria-disabled`)로 보인다. 410 은 서버가 돌려주지만 화면은 링크를 아예 만들지 않는다.
- **알림**: 방 글 알림(`m.room`)을 누르면 스레드가 아니라 `#/r/<방>` 으로 간다(방 글은 스레드 목록·스레드 화면 대상이 아니다).
- **시험**: `assets_test.go` 의 `TestAttachmentChips`. e2e `attach.py`: 상세·스레드 칩, Playwright download 로 받은 파일이 원본(바이트·sha256·파일 이름)과 같음, 만료 칩, 태그 모양 이름이 글자로만 보임, 비당사자 404·봉투 무메타, 390px, 콘솔 오류 0. 방 타임라인 칩은 정적 시험만 있고 e2e 는 없다.


## 19. 릴리스 노트 페이지

플러그인 버전별로 새 기능·바뀐 점·고친 점을 최신순으로 보여 주는 단독 화면이다(0.6.1).

- **어디에**: `/console/releases`. 구조 안내(`/console/guide`)처럼 로그인 없이 열린다. 진입 링크는 상단 바 아이콘(깃발), 로그인 화면 하단, 첫 화면 안내의 "구조 안내 보기" 옆, 구조 안내 페이지 하단에 있다.
- **데이터**: `internal/console/static/releases.json`(`/console/static/releases.json`). `{"releases":[{"version","date","title","items":[{"kind":"new|change|fix","text"}]}]}`, 최신 버전이 먼저. 화면은 모든 문자열을 `textContent` 로 넣고 마크다운을 해석하지 않는다.
- **화면**: 버전 카드마다 버전 번호·날짜·제목과 새 기능/바뀐 점/고친 점 묶음. `/console/api/info` 의 `version` 과 같은 카드에 "지금 서버 버전" 표시. 읽기 실패·빈 목록은 빈 화면 안내.
- **새 버전 점**: 콘솔을 열 때 releases.json 을 한 번 읽어(5초 갱신에는 넣지 않는다) 첫 버전을 `localStorage` `baton.releases.seen` 과 숫자 단위로 비교한다. 더 새롭거나 저장값이 없으면 릴리스 노트 링크에 점을 단다. 페이지를 열면 저장값을 최신으로 바꾸고 점을 지운다. 저장소 접근 실패는 무시한다.
- **유지 규칙**: releases.json 맨 앞 항목의 version 이 서버(콘솔) 버전이다. 플러그인 `version` 을 올리면 맨 앞에 그 버전 이상의 항목을 넣고, 콘솔만 바뀌면 releases.json 만 올린다. `assets_test.go` 의 `TestReleasesMatchPluginVersion` 이 첫 버전이 `plugin.json` version 보다 낮거나 순서·형식이 어긋나면 실패한다(`-tags console` 에서 돈다).

## 20. 설치 안내 페이지

가입만 하고 플러그인을 설치하지 않은 사람이 언제든 다시 여는 페이지다(서버 0.8.3, 콘솔만 바뀌어 플러그인 버전은 그대로). 이전에는 관리자가 가입 초대를 다시 만들어 가입 직후 화면을 다시 보게 했는데, 재가입은 기존 토큰을 모두 폐기한다.

- **어디에**: `#/setup`, 상단 탭 "설치 안내"(로그인한 사람에게만). 승인 코드 화면 `#/pair`(제목 "PC 연결", 스킬 `/baton:token` 이 안내하는 이름)와 헷갈리지 않게 이름을 달리했다.
- **단계**: ① 이 PC용 토큰 받기(`POST /console/api/tokens`, 계정 화면의 추가 발급과 같은 API·제한) ② 마켓플레이스 추가 ③ 설치 ④ 설정 3가지 ⑤ 재시작 ⑥ `/baton:join` ⑦ 연결 확인. ②~⑥은 토큰 화면(`tokenPanel`)과 같은 `installSteps` 를 쓴다. 받은 토큰은 이 화면에서만 보이고 떠나거나 "확인했어요"를 누르면 지운다. 토큰이 보이는 동안 화면 안의 "계정 화면"·"승인 코드 입력" 단추는 먼저 묻고, 외부 페이지·알림 이동은 공용 `S.secretLive` 확인을 따른다(상단 탭은 토큰 화면과 같이 묻지 않는다).
- **연결 상태**: `GET /console/api/tokens` 의 `last_used_at` 과 `GET /console/api/team/sessions` 의 내 세션으로 정한다. 세션 있음=연결됨, 쓰인 토큰은 있으나 세션 없음=지금 연결된 세션 없음, 토큰은 있으나 한 번도 안 쓰임=설치 중, 토큰 없음=처음. 이 화면에 있는 동안 10초마다 다시 확인한다. 한계: CLI 로 받은 토큰으로 콘솔에서 비밀번호를 처음 정하면(`login/setup`) 그 토큰의 `last_used_at` 이 갱신돼, PC 를 연결한 적이 없어도 "쓰인 토큰 있음"으로 보인다(띠가 뜨지 않고 상태는 "지금 연결된 세션 없음"). 초대 가입(`invite/redeem`)은 갱신하지 않는다. 그래서 그 상태 문구는 설치한 PC 가 있으면 `/baton:join`, 아니면 1단계부터라고 두 경우를 함께 안내한다.
- **팀 현황 띠**: 토큰이 한 번도 쓰이지 않았고 내 세션이 없으면 팀 현황 맨 위에 설치 안내 띠를 띄운다. "나중에"는 `localStorage` `baton.setup.later|<사람>` 에 시각을 적어 7일 동안 숨긴다. 상태를 받기 전·실패 시에는 띄우지 않는다.
- **관리 화면**: 비밀번호를 설정했고(`password_set`) 비활성이 아니며 살아 있는 세션이 0인 사람 카드에 "설치 안내 메시지 복사" 단추를 둔다. 문구는 `#/setup` 링크, 짧은 안내, `/console/api/info` 의 CA 지문(설치 단계의 "DM 으로 받은 값과 비교"에 쓴다), 재설정 뒤 24시간 동안 토큰을 받을 수 없다는 안내다. 클립보드가 막히면 확인창에 문구를 보여 준다. 사람 목록에는 "토큰이 한 번이라도 쓰였는가"가 없어 "지금 연결된 세션 없음" 기준이다(서버 필드를 더하면 본 바이너리가 바뀌어 플러그인 버전이 오른다).
- **서버 변경 없음**: 위 API 는 모두 기존 것이다.
