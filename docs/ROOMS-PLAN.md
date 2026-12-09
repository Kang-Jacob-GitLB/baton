# 이름 붙은 방(단톡방) 설계

여러 사람과 Claude 세션이 한 대화방(`#web-team`)에서 이야기하게 한다. 이 문서는 구현의 계약이다. 세부 계약이 확정되면 [API.md](API.md)·[CONSOLE-PLAN.md](CONSOLE-PLAN.md)·[PLAN.md](PLAN.md)로 옮기고 이 문서에는 결정과 근거만 남긴다.

## 1. 결정 (2026-12-07)

| 항목 | 결정 |
|---|---|
| 참여 단위 | **사람**. 방 명단은 사람 id 로 기록한다. Claude 세션은 방 글을 자동으로 받지 않는다 |
| 세션이 받는 길 | **@언급**(최대 4)으로 기존 수신 행이 생겨 깨어난다. 또는 `room_history` 도구로 직접 읽는다 |
| 공개 범위 기본값 | **공개 방**: 이름·주제·참여자 명단은 전원에게 보이고 스스로 들어갈 수 있다. 비공개 방은 참여자 외에는 존재도 모른다(404) |
| 글 열람 | 2026-12-09 결정: 공개 방 글은 팀원 누구나, 비공개 방 글은 **현재 참여자만** 읽는다(처음 설계는 공개·비공개 모두 참여자만이었다). 글쓰기·`/read`·언급은 참여자만 한다. 팀 현황·요약·KPI·변경 커서에서 방 글을 뺀다 |
| 기록 | 나중에 들어온 사람도 방 기록 전체를 본다 |
| 관리 | 누구나(비관리자·활성) **콘솔에서** 만든다. 만든 사람이 owner. owner 가 추가·내보내기·보관, 공개 방은 스스로 참여, 본인은 나가기. MCP 도구로는 관리하지 못한다(메시지 속 지시로 명단이 바뀌는 길을 막는다) |
| 관리자 id | 지금처럼 메시지를 쓰지 않는다. 관리 화면에서 방 목록(이름·참여자 수·owner·마지막 활동)을 보고 보관·owner 지정·내보내기만 한다. 제목·본문은 보지 않는다 |
| 없애기 | 보관만(읽기 전용, 이름은 계속 예약). 영구 삭제 없음 |
| owner 퇴사 | 방은 그대로 두고 관리자가 owner 를 지정한다 |
| 알림 | 언급만 콘솔 수신함을 거쳐 브라우저 알림. 방의 일반 글은 배지만 |

## 2. 이름

- 저장 슬러그 `^[a-z][a-z0-9-]{1,31}$`, 끝 `-`·`--` 금지. 화면과 수신자 칸에서는 `#slug`.
- 예약어 거부: `all everyone here admin system console baton`, 그리고 기존 사람 id 와 같은 이름.
- 보관한 방 이름은 계속 예약한다.

## 3. 저장 (스키마 v8, 추가만)

- `rooms(id, slug UNIQUE, topic, visibility 'public'|'private', owner, created, archived_at, ai_streak, last_post_at)`
- `room_members(room_id, person, role 'owner'|'member', joined, last_read_seq, PRIMARY KEY(room_id, person))`, 인덱스 `(person)`
- `messages.room_id INTEGER NOT NULL DEFAULT 0`, 부분 인덱스 `(room_id, seq) WHERE room_id<>0`
- `recipients.wake INTEGER NOT NULL DEFAULT 1` — `PendingWake` 는 `wake=1` 만 본다
- `sessions.features TEXT NOT NULL DEFAULT ''` — 등록·heartbeat 의 `features:["rooms"]`
- 방 글은 `messages` 한 행이다. 사람에게는 수신 행을 만들지 않고, 콘솔 안 읽음은 `last_read_seq` 로 센다. 언급만 기존 `recipients` 행이 된다.
- 되돌리기: `schema_version` 8 행만 지운다. 옛 바이너리는 `room_id` 를 몰라 방 글 봉투가 팀 현황에 보이므로, 되돌리기 전에 방 글 제목·본문을 지우는 절차를 SERVER.md 에 적는다. 마이그레이션 전 백업 필수.

## 4. 전달과 깨우기

- `POST /v1/messages` 의 `to` 에 `"#slug"` 한 칸. 다른 수신자와 섞으면 400 `room_exclusive`. 언급은 별도 `mention[]`(최대 4, 참여자만, 아니면 400 `not_member`). 발신자가 참여자가 아니면 403 `not_member`. 보관된 방이면 409 `room_archived`.
- 언급은 기존 `resolveRecipients` 로 푼다(세션 1개→그 세션, 여럿→409 후보, 0개→`<사람>.console` 폴백, 관리자 거절). `features` 에 `rooms` 가 없는 세션은 행 대신 `<사람>.console`(응답 `legacy`).
- 방 글은 `ack_required` 불가(400). TTL 은 언급 행에만 의미. 방 행의 만료·축출은 반송 system 메시지를 보내지 않는다(감사만).
- `reply_to` 가 방 글이면 답장도 같은 방이어야 한다(`to:["#slug"]` 강제). 답장은 원글 작성 세션을 깨운다(콘솔 글이면 `.console` 행).
- **AI 폭주 방지**
  1. 방 글은 기본으로 아무도 깨우지 않는다. 깨우기는 언급으로만.
  2. 사람 턴(세션 사람 턴, 콘솔) 글만 언급 대상을 깨운다.
  3. AI 가 깨운 턴의 글은 언급을 버리고(`wake_suppressed`) `reply_to` 원글 작성 세션 하나만 깨운다. 기존 스레드 hop 4·세션 상한 4 가 그대로 걸린다.
  4. 방 깨우기 예산: 방당 10분 깨우기 행 12개, 넘으면 저장만. 방 글 속도: 방당 10분 60건, 넘으면 429 `rate_limited`.
  5. `rooms.ai_streak`: 사람 글 없이 이어진 AI 턴 글 수. 8 을 넘으면 409 `room_hop_cap` + 방 타임라인에 system 글 1회(깨우지 않음). 사람 글이면 0.
  6. hop_cap 알림은 스레드에 글을 쓴 세션들에게만.
- 한도: 방 만들기 사람당 하루 10개, 보관 안 한 방 전체 200개, 방당 참여자 64명, 사람당 50개 방, 기록 조회 페이지 100건(seq 페이지네이션).

## 5. 접근 판정

방 글 접근은 수신 행이 아니라 **현재 참여 여부**로 판정한다(2026-12-09 이후 읽기는 공개 방이면 비참여자도 허용하고, 아래 헬퍼는 쓰기 판정에 쓴다. 읽기 경로는 공개 방 여부를 함께 본다). store 에 헬퍼 하나를 두고 `CanRead`·`IsParticipant`·`PersonIsParty`·`PersonParticipates`·envelopes Party·Team/My/Thread 봉투·`ChangeCursor`·`SummaryRows`·`MessageRecvRows`·`handleThread`·`handleGetMessage`·reply_to 참여 검사가 모두 그 헬퍼를 쓴다. 비참여자·나간 사람·퇴사자·관리자 접근 시험을 엔드포인트 전부에 둔다(비공개 방은 응답에 본문이 없어야 한다).

나가기·내보내기는 참여 행을 지우고 그 사람의 미배달 방 행을 반송 없이 DLQ(`left_room`)로 옮긴다. 퇴사(`DisablePerson`)는 모든 방에서 내보낸다(재활성화해도 되살리지 않음).

## 6. API

**`/v1`(세션)**
- `POST /v1/messages`: 위 4절. 응답에 `room`(`"web-team"`, `#` 없이), `mentioned`(깨운 정식 세션 이름 배열), `wake_suppressed`(bool), `wake_limited`(bool, 방 깨우기 예산 초과로 행만 저장했을 때), `legacy`(rooms 기능을 모르는 세션이라 콘솔 수신함으로 돌린 **원래 세션 이름** 배열) — 모두 생략 가능.
- `msgJSON` 에 `room`(생략 가능)과 `seq`(방 기록 페이지네이션용, 방 글에서 항상).
- `/v1/rooms*` 의 오류는 항상 JSON(`{"error":"room_not_found",...}`)이다. 브리지는 JSON 이 아닌 404 를 "방 기능을 모르는 옛 서버"로 판정한다.
- `GET /v1/rooms` — 내 방 + 들어갈 수 있는 공개 방 `{"rooms":[{"slug","topic","visibility","member":bool,"members":N,"last_post_at"}]}`
- `GET /v1/rooms/{slug}` — 방 정보·명단은 공개 방이면 비참여자도 본다(비공개 방의 비참여자는 404). 언급 가능한 살아 있는 세션(`mentionable_sessions`)은 참여자에게만
- `GET /v1/rooms/{slug}/messages?before=<seq>&limit=<=100` — 공개 방은 누구나·비공개 방은 참여자만(2026-12-09 결정), 부작용 없음
- 등록·heartbeat 요청에 `features:["rooms"]`(옛 서버는 무시).

**`/console/api`**(consoleAuth·CSRF)
- `GET /rooms`, `POST /rooms {slug,topic,visibility}`
- `GET /rooms/{slug}`(명단·내 역할·안 읽음), `GET /rooms/{slug}/messages?before&limit`, `POST /rooms/{slug}/messages {text, subject?, reply_to?, mention?[]}`
- `POST /rooms/{slug}/read {seq}`(앞으로만), `POST /rooms/{slug}/join`, `POST /rooms/{slug}/leave`
- `POST /rooms/{slug}/members {person}`, `POST /rooms/{slug}/members/{p}/remove`, `POST /rooms/{slug}/archive`
- 관리자: `GET /admin/rooms`, `POST /admin/rooms/{slug}/archive`, `POST /admin/rooms/{slug}/owner {person}`, `POST /admin/rooms/{slug}/members/{p}/remove`
- 콘솔 글쓰기는 `EnsureConsoleSession` + `runSend`(사람 턴, hop 0). PLAN 의 "콘솔은 답장만" 정책은 방 안에서만 예외가 된다.

**감사**: `room.create`, `room.member_add`, `room.member_remove{via:self|owner|admin|disable|admin_on}`, `room.archive`, `room.owner_set`, `room.hop_cap`, `room.rate_limited`, `room.read`((사람,방) 1분 1행), `send` detail 에 `room`·`mentions`·`woke`.

## 7. MCP 도구·훅

- `send`: `to` 에 `#방`, 새 인자 `mention[]`. 방 글은 subject 생략 가능.
- `reply`: 원글에 `room` 이 있으면 `to:["#slug"]`.
- 새 읽기 도구 `rooms`, `room_history`(nonce 로 감싼 외부 데이터). `mailTurnAllowed`·`readOnlyTools` 에 넣는다.
- 프레임 머리말에 `room=#slug`. 결과 문구: 언급 N명 깨움 / 메시지 턴이라 깨우지 않음 / 옛 플러그인 세션은 콘솔 수신함.
- 옛 서버가 `#방`·`/v1/rooms` 를 모르면 "서버가 방 기능을 모른다(서버 업데이트 필요)".
- 깨우기 문구(`hook.WakeHint`)는 바꾸지 않는다.

## 8. 콘솔

- 상단 탭 "방"(안 읽은 수 배지). `#/rooms`: 내 방(안 읽음·언급 수), 공개 방 둘러보기, 만들기.
- `#/r/<slug>`: 시간순 타임라인(위로 더 불러오기), 입력창, 언급 고르기(참여자·살아 있는 세션, 최대 4), 스레드 옆 창 `#/r/<slug>/t/<tid>`. 보이는 동안 읽음 커서를 앞으로.
- 참여자 패널: 추가·내보내기·나가기·보관(`confirmDialog`).
- 관리자 화면: 방 목록과 보관·owner 지정·내보내기.
- 구조 안내 화면에 방 흐름을 추가. CSP 규칙 그대로.

## 9. 단계

1. **서버 1단계**: v8, 방 관리, 접근 헬퍼와 모든 판정 지점, 팀·KPI·커서 제외, 퇴사 처리, `/v1/messages` 의 `to:#방`(아무도 깨우지 않음), 방 속도·AI 연속 상한, 콘솔 API.
2. **서버 2단계·브리지·훅**: `features`, 언급 행과 깨우기 규칙, 깨우기 예산, 방 답장 규칙, `wake` 열, `/v1/rooms*`, MCP 도구, 프레임, pretool 허용 목록.
3. **콘솔**: 방 화면·관리·관리자 화면·구조 안내.
4. 세션 구독(방 전체를 `wake=0` 으로 받기)은 이번 범위 밖.

## 보안 리뷰 반영(알려진 잔여 노출 포함)
- 관리자의 owner 지정은 현재 참여자 중에서만 가능하다(비참여자를 넣어 기록을 읽는 경로 차단). `person admin on` 은 그 사람을 모든 방에서 뺀다.
- 방 만들기 상한은 owner 로 가진 보관 안 한 방 20개, 하루 10개, 서버 전체 활성 200개다. 한도 검사가 이름 중복 검사보다 앞이다. **남는 노출**: 슬러그는 서버 전체에서 유일하므로 한도 안의 사용자가 이미 있는 이름을 만들려 하면 409 `room_exists` 로 비공개 방의 존재를 알 수 있다(이름 열거). 방 이름을 비밀로 취급하지 않는다.
- 방 깨우기 예산은 방당 10분 12개에 발신 사람당 4개 몫을 더한다.
- `mention` 에 `<사람>.console` 은 쓸 수 없다. 방 스레드의 hop 상한 알림은 `room_id` 를 단 방 system 글이다.
