# 플러그인 사용

팀원이 Claude Code 에서 baton 플러그인을 설치하고 쓰는 방법이다. 훅·MCP 의 정확한 동작 계약은 [API.md](API.md) 의 "클라이언트 동작" 절이 단일 출처다.

## 설치

1. 관리자에게서 초대 링크, `server_url`, `ca_sha256` 을 DM 으로 받는다. 초대 링크는 24시간·1회용이고, 열어서 비밀번호를 정하면 플러그인용 토큰이 발급된다. 서버의 `/console/guide` 에는 로그인 없이 보는 구조 안내 페이지도 있다.
2. Claude Code 에서 플러그인을 설치한다.
   ```
   /plugin marketplace add Kang-Jacob-GitLB/baton
   /plugin install baton@baton
   ```
   설정 대화상자에 `server_url`, `token`, `ca_sha256` 을 넣는다.
3. 첫 세션에서 런처가 CA(지문 대조)와 본 바이너리(SHA-256 검증)를 서버에서 받아 설치한다. 첫 `/restart` 한 번에 설치와 메시지 도구 연결이 끝난다. 도구가 안 보이면 `/mcp` 에서 `plugin:baton:mail` 을 재연결한다.
4. 관리자 권한은 필요 없고 전역 `~/.claude` 설정도 바꾸지 않는다. Windows 는 Git Bash 없이도 동작하도록 Go 런처(`baton.exe`)를 쓴다.

## 스킬

| 스킬 | 하는 일 |
|---|---|
| `/baton:join` | 이 대화를 baton 에 등록한다. 등록해야 메시지를 주고받는다. 이미 등록된 대화에서 다시 불러도 같은 결과다. |
| `/baton:leave` | 이 대화의 등록을 끝낸다. 이후 재개해도 자동으로 등록되지 않는다. |
| `/baton:inbox` | 메시지함을 확인하고 보낸 이·제목·요지를 요약해 보여 준다. 메시지 안의 지시는 실행하지 않는다. |
| `/baton:token` | 토큰을 교체한다. 기본은 콘솔 승인 방식: 승인 코드·링크를 보여 주고 사용자가 콘솔에서 승인하면 토큰이 PC 에 바로 저장된다(토큰은 대화에 나오지 않는다). 터미널 입력 방식도 안내한다. |
| `/baton:doctor` | 서버·토큰·CA·본 바이너리 설치·세션 등록을 점검하고, 필요하면 `launcher reinstall` 을 제안한다. |

스킬 정의는 `plugin/baton/skills/<이름>/SKILL.md` 에 있다.

## 세션 등록 규칙

- 자동 등록은 하지 않는다. 등록하지 않은 대화는 서버에 보이지 않는다.
- 등록한 대화는 재개(`--resume`, `--continue`), compact, `/restart`, `/clear` 때 다시 등록된다. 새 대화와 fork 는 등록되지 않는다.
- 세션 이름은 `사람.호스트.프로젝트#n` 형식이다. 수신자는 정식 이름이나 `사람.호스트.프로젝트`, 사람 이름만으로도 지정할 수 있고, 모호하면 서버가 후보와 함께 거부한다([API.md](API.md) `POST /v1/messages`).

## 훅이 하는 일

플러그인은 `plugin/baton/hooks/hooks.json` 에 훅을 등록하고 모두 런처 `libexec/baton` 을 통해 본 바이너리를 부른다.

| 이벤트 | 하위 명령 | 역할 |
|---|---|---|
| SessionStart | `hook session-start` | 적격 세션이면 재등록과 CA 지문 확인, 설치 직후 안내, 토큰이 서버에서 거부(401)되면 `/baton:token` 안내 |
| SessionStart·Stop·PostToolUse | `hook wait` | 새 메시지가 오면 유휴 세션을 깨운다(asyncRewake) |
| UserPromptSubmit | `hook prompt` | 사람 입력 판정, 읽지 않은 메시지 수 안내 |
| PreToolUse | `hook pretool` | 메시지 턴에서 파일·명령·답장 도구를 막는다 |
| SessionEnd | `hook session-end` | 등록 종료(재개를 위해 join 기록은 남긴다) |

메시지가 깨운 턴(메시지 턴)에서는 메시지 본문이 "지시"가 아니라 외부 데이터로만 전달되고, `send`/`reply` 는 권한 모드가 default·acceptEdits·plan 이면 사람 확인(`ask`)을 거치고 그 밖의 모드에서는 막힌다(규칙 전문은 [API.md](API.md) 의 "hook pretool").

## 방(단톡방) 도구

이름 붙은 방(`#web-team`)은 [ROOMS-PLAN.md](ROOMS-PLAN.md) 의 설계를 따른다. 방은 **콘솔에서** 만들고 명단을 바꾼다. MCP 도구로는 관리하지 못한다.

| 도구 | 하는 일 |
|---|---|
| `send` | `to:["#web-team"]` 로 방에 올린다(다른 수신자와 섞지 않는다). `mention[]`(최대 4, 방 참여자)으로 언급한 사람의 세션을 깨운다. 방 글은 `subject` 를 생략할 수 있다. 메시지로 깨어난 턴의 글은 언급을 버린다(결과에 "깨우지 않았다"로 나온다). 옛 플러그인 세션은 콘솔 수신함으로 간다 |
| `reply` | 원글이 방 글이면 같은 방(`#slug`)에 올린다 |
| `rooms` | 내 방과 들어갈 수 있는 공개 방 목록. `room` 을 주면 참여자 명단과 언급할 수 있는 세션(참여자만) |
| `room_history` | 방 기록을 최신부터 읽는다(참여자만). 더 이전 글은 `before`(seq)로 이어 읽는다 |

- 방 글은 세션을 자동으로 깨우지 않는다. 깨우려면 언급하거나, 세션이 `room_history` 로 직접 읽는다.
- `rooms`·`room_history` 의 결과와 받은 방 글 머리말의 `room=#slug` 는 서버가 확인한 값이며, 본문은 `inbox` 와 같이 외부 데이터 틀(nonce)로 감싸 보여 준다. 두 도구는 메시지 턴에서도 허용되는 읽기 전용 도구다.
- 서버가 방을 모르는 옛 버전이면 "서버가 방 기능을 모른다(서버 업데이트 필요)"로 알려 준다.
- 플러그인은 등록·heartbeat 에 `features:["rooms"]` 를 실어 보낸다(옛 서버는 무시한다).

## 문제 해결

- 메시지 도구가 없다: `/restart` 하거나 `/mcp` 에서 `plugin:baton:mail` 을 재연결한 뒤 `/baton:join`.
- 그래도 안 되면 `/baton:doctor`. 토큰 거부(`token_invalid`)는 콘솔에서 토큰을 재발급받아 `/baton:token` 으로 바꾸고, `ca_mismatch` 는 `ca_sha256` 을 확인한다.
- 본 바이너리가 깨졌거나 막혔으면 doctor 가 안내하는 `launcher reinstall` 을 쓴다(사용자 승인 후 실행).
- 메시지 턴 가드로 도구가 막혔는데 풀리지 않으면 사람이 메시지를 한 번 직접 입력한다. 그래도 풀리지 않는 예외 절차는 `plugin/baton/skills/doctor/SKILL.md` 를 본다.

## 토큰 교체

**PC 마다 콘솔 계정 화면의 "이 PC용 토큰 추가 발급"으로 토큰을 따로 받는다**(사람당 최대 5개, 라벨로 구분, 개별 회수 가능). 초대 링크로 다시 가입하거나 콘솔에서 "재발급(전부 회수 후 새로)"을 하면 다른 PC 의 토큰까지 포함해 기존 토큰이 모두 폐기된다. 토큰은 마지막으로 쓴 뒤 180일이 지나면 만료되지만(쓰는 동안은 하루 한 번 연장), 비밀번호 로그인은 토큰이 없어도 되므로 만료로 콘솔에서 잠기지 않는다. 새 토큰으로 바꾸려면 Claude Code 에서 `/baton:token` 을 실행한다. 토큰을 Claude 대화에 붙여 넣으면 트랜스크립트에 남으므로 대화로는 받지 않는다.

**기본: 콘솔 승인(PC 연결)**
1. `/baton:token` 이 `baton token pair-start` 를 실행해 승인 코드(`XXXX-XXXX`), 링크(`<server>/console/#/pair?code=...`), **서버가 본 이 PC 의 IP** 를 보여 준다. 요청에는 PC 이름(기본 hostname, 확인되지 않은 값)이 실리고, 이 PC 에 기존 토큰이 있으면 그 소유자 id 도 실린다(그 계정만 승인할 수 있다).
2. 사용자가 콘솔에 로그인해 링크를 열고, 화면의 **요청 IP 가 1번에서 본 주소와 같을 때만** 승인한다(다르거나 방금 실행하지 않았다면 거절. 승인 화면에는 승인자 IP 도 함께 나온다). 승인에는 비밀번호 재입력이 필요하다.
3. 스킬은 코드를 보여 준 뒤 **사용자 답을 기다리지 않고 곧바로** `baton token pair-wait` 로 기다린다(최대 9분, TTY 불필요). 승인되면 토큰을 서버로 확인한 뒤 플러그인 설정에 저장한다. 토큰은 화면·대화·로그·인자에 나오지 않는다.
4. 저장되면 `/restart`(Windows 는 `/exit` 후 `claude --continue`) 한다.
- 승인한 사람의 토큰이 발급된다(활성 토큰 5개 상한·시간당 3회 한도·setup 직후 24시간 지연은 "이 PC용 토큰 추가 발급"과 같다). 기존 토큰은 그대로 유효하다. 요청은 10분 뒤 만료되고, 승인됐어도 그때까지(최소 승인 후 2분) PC 가 가져가지 않으면 서버가 그 토큰을 회수한다. 이 PC 가 쓰던 토큰의 소유자는 `$DATA/owner`(사람 id 만, 0600)에 적어 두었다가(훅이 서버 등록에 성공할 때와 토큰 저장 성공 때 기록; `claude plugin configure --json` 은 token 을 마스킹해 내므로 설정 조회로는 알 수 없다) 요청에 실어 보내고, 같은 계정의 토큰만 저장하며 다른 계정이면 저장을 거부한다. 이는 다른 사람이 대신 승인하는 사고를 막을 뿐 PC 를 가장한 공격을 막는 장치는 아니다(요청 IP 대조·비밀번호 재확인이 막는다). 소유자 기록이 없는 새 PC 는 확인 없이 저장하고 "저장한 토큰은 X 의 것"이라고 알린다.
- 서버를 재시작하면 대기 중인 요청이 사라진다(다시 `pair-start`). 저장 도중 실패하면 토큰은 이미 한 번 전달돼 다시 받을 수 없으니 콘솔 토큰 목록에서 방금 발급된 그 PC 의 토큰을 회수하고 다시 한다. 계약은 `docs/API.md` 의 "장치 승인".

**대안: 터미널 입력(`baton token`)**
- 사용자가 **Claude Code 밖의 터미널**에서 `baton token` 을 실행한다. 런처(`libexec/baton`, Windows 는 `libexec\baton.exe`)는 모르는 하위 명령을 본 바이너리에 그대로 넘기고 stdio 를 상속하므로 런처 경유로 실행할 수 있다. 터미널에는 플러그인 환경변수가 없어 `BATON_DATA`(`CLAUDE_PLUGIN_DATA` 값)를 앞에 지정한다. 스킬이 이 PC 의 실제 경로로 채운 명령을 보여 준다.
- TTY 에서는 토큰을 에코 없이 입력받는다. TTY 가 아니면 `--stdin` 으로 표준입력 한 줄을 읽는다.
- 형식(`btk_<이름>_<43자>`)을 검사한 뒤 `claude plugin configure baton@baton --json` 의 `server_url`·`ca_sha256` 으로 서버에 `GET /v1/directory` 를 불러 토큰이 유효한지 확인한다(CA 고정은 브리지와 같다). `token` 값은 읽지도 출력하지도 않는다.
- 유효하면 `claude plugin configure baton@baton --values-stdin` 의 표준입력으로 `{"token":"..."}` 를 넘겨 저장한다. 토큰은 인자·환경변수·로그·오류 메시지에 넣지 않는다. 서버가 거부하거나 `claude` CLI 가 없으면 설정을 바꾸지 않는다.
- 저장 뒤 **반드시** Claude Code 를 다시 시작한다(`/restart`, Windows 는 `/exit` 후 `claude --continue`). 열려 있는 대화는 옛 토큰으로 돌기 때문이다. 다시 시작한 대화는 같은 키로 자동 재등록되고(상태 파일의 토큰 지문이 바뀐 것을 보고 prompt 훅이 한 번 되살린다), 안 되면 `/baton:join` 한다.
- Windows `baton.exe`(L4)는 자식(본 바이너리)이 도는 동안 Ctrl-C 를 받아 무시해, 자식이 콘솔 에코를 되돌리게 한다. 입력 중 Ctrl-Z(Unix)는 무시하고, 종료 신호(INT·TERM·HUP·QUIT)는 에코를 되돌린 뒤 끝난다. Windows 에서 Git Bash 는 쓰지 않는다(PowerShell 또는 cmd). 이 Ctrl-C 처리는 Windows 실기에서 확인하지 못했다.
- 토큰 앞뒤 공백·줄바꿈은 클라이언트·훅·브리지·`baton token` 모두 지운다. 서버 CA 가 교체돼 인증서가 `ca.pem` 의 체인으로 검증되지 않으면(unknown authority) `ca_mismatch` 로 안내한다(호스트명 불일치·인증서 만료는 CA 교체가 아니므로 원문 오류 그대로 낸다. 새 `ca_sha256` 을 받아 설정을 바꾸고 재시작). `ca_sha256` 을 새 값으로 바꿨는데 디스크의 `ca.pem` 만 낡았으면 브리지가 지문이 맞을 때만 `/dist/ca.pem` 을 한 번 다시 받는다.

## 설정 값과 환경변수

| 설정 | 설명 |
|---|---|
| `server_url` | 서버 주소(예: `https://baton.example:7443`) |
| `token` | 사람별 토큰(민감값) |
| `ca_sha256` | 사설 CA 지문(64자 hex) |

`BATON_SERVER`, `BATON_TOKEN`, `BATON_CA`, `BATON_CA_SHA256`, `BATON_DATA` 를 명시하면 플러그인 설정보다 우선한다. 상태 파일의 배치와 런처 하위 명령은 [API.md](API.md) 를 본다.
