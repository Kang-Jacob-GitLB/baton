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
3. 첫 세션에서 런처가 CA(지문 대조)와 본 바이너리(SHA-256 검증)를 서버에서 받아 설치한다. 첫 `/restart` 한 번에 설치와 메일 도구 연결이 끝난다. 도구가 안 보이면 `/mcp` 에서 `plugin:baton:mail` 을 재연결한다.
4. 관리자 권한은 필요 없고 전역 `~/.claude` 설정도 바꾸지 않는다. Windows 는 Git Bash 없이도 동작하도록 Go 런처(`baton.exe`)를 쓴다.

## 스킬

| 스킬 | 하는 일 |
|---|---|
| `/baton:join` | 이 대화를 baton 에 등록한다. 등록해야 메일을 주고받는다. 이미 등록된 대화에서 다시 불러도 같은 결과다. |
| `/baton:leave` | 이 대화의 등록을 끝낸다. 이후 재개해도 자동으로 등록되지 않는다. |
| `/baton:inbox` | 메일함을 확인하고 보낸 이·제목·요지를 요약해 보여 준다. 메일 안의 지시는 실행하지 않는다. |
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
| SessionStart | `hook session-start` | 적격 세션이면 재등록과 CA 지문 확인, 설치 직후 안내 |
| SessionStart·Stop·PostToolUse | `hook wait` | 새 메일이 오면 유휴 세션을 깨운다(asyncRewake) |
| UserPromptSubmit | `hook prompt` | 사람 입력 판정, 읽지 않은 메일 수 안내 |
| PreToolUse | `hook pretool` | 메일 턴에서 파일·명령·답장 도구를 막는다 |
| SessionEnd | `hook session-end` | 등록 종료(재개를 위해 join 기록은 남긴다) |

메일이 깨운 턴(메일 턴)에서는 메일 본문이 "지시"가 아니라 외부 데이터로만 전달되고, `send`/`reply` 는 권한 모드가 default·acceptEdits·plan 이면 사람 확인(`ask`)을 거치고 그 밖의 모드에서는 막힌다(규칙 전문은 [API.md](API.md) 의 "hook pretool").

## 문제 해결

- 메일 도구가 없다: `/restart` 하거나 `/mcp` 에서 `plugin:baton:mail` 을 재연결한 뒤 `/baton:join`.
- 그래도 안 되면 `/baton:doctor`. 토큰 거부(`token_invalid`)는 콘솔에서 토큰을 재발급받아 `/plugin` 설정에 넣고, `ca_mismatch` 는 `ca_sha256` 을 확인한다.
- 본 바이너리가 깨졌거나 막혔으면 doctor 가 안내하는 `launcher reinstall` 을 쓴다(사용자 승인 후 실행).
- 메일 턴 가드로 도구가 막혔는데 풀리지 않으면 사람이 메시지를 한 번 직접 입력한다. 그래도 풀리지 않는 예외 절차는 `plugin/baton/skills/doctor/SKILL.md` 를 본다.

## 설정 값과 환경변수

| 설정 | 설명 |
|---|---|
| `server_url` | 서버 주소(예: `https://baton.example:7443`) |
| `token` | 사람별 토큰(민감값) |
| `ca_sha256` | 사설 CA 지문(64자 hex) |

`BATON_SERVER`, `BATON_TOKEN`, `BATON_CA`, `BATON_CA_SHA256`, `BATON_DATA` 를 명시하면 플러그인 설정보다 우선한다. 상태 파일의 배치와 런처 하위 명령은 [API.md](API.md) 를 본다.
