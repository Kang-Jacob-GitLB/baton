# 런처 공통 시험 픽스처

POSIX sh 런처(`plugin/baton/libexec/baton`)와 Windows Go 런처(`cmd/baton-launcher`)가 같은 계약을 지키는지 대조하는 입력·기대값이다(docs/DIST.md 15.1).

## stub-mcp/ (6.3 스텁 MCP)

- `NN-이름.in`: 런처 `bridge`의 stdin(줄 단위 JSON-RPC). 마지막 줄에 개행이 없는 경우도 있다(05번).
- `NN-이름.out`: 기대 stdout. 줄 단위 JSON이고 **JSON 값으로 비교한다(키 순서·공백 무관, `"<any>"` 와일드카드는 compare.py 참고)**. 줄 수가 같아야 한다.
- 런처의 실제 stdout은 ASCII만 담아야 한다(한국어는 `\uXXXX`). `.out`에는 읽기 쉽게 한국어 원문이 있다.
- 기대 종료 코드 0(stdin EOF). 도구 목록은 항상 빈 배열, `serverInfo.name` = `baton-setup`. `serverInfo.version` 은 구현마다 다른 문자열(런처 버전)이라 `.out` 에 `"<any>"` 로 적고, 비어 있지 않은 문자열이면 통과한다.
- `compare.py GOT WANT`: sh 시험이 쓰는 비교기. Go 시험은 같은 규칙으로 직접 비교하면 된다.
- 규칙 요약: `initialize` -> 요청의 `protocolVersion` 그대로(없거나 `[0-9A-Za-z._-]` 밖이면 `2025-06-18`), `tools/list` -> `{"tools":[]}`, `ping` -> `{}`, 그 밖의 요청(`server/discover` 포함) -> 오류 -32601 `Method not found`, 알림(`notifications/*`)·id 없는 메시지 -> 무응답. 요청 `id`는 숫자 또는 문자열, `params` 안의 `id` 키가 아니라 **마지막 최상위 `id`** 를 쓴다.

## launcher/ (8.1 표, 설치 절차, env 계약)

- `fake-baton`: 본 바이너리 대역. 인자와 `BATON_LAUNCHED`·`BATON_LAUNCHER_ABI`·`BATON_JUST_INSTALLED`·`BATON_PARENT_PID`·`BATON_LAUNCHER_PID` 를 출력한다(`version` 은 한 줄만). 시험용 env: `FAKE_RC`(그 코드로 종료), `FAKE_SIG`(그 신호로 자살), `FAKE_STDERR`(stderr 한 줄), `FAKE_STDERR_FILE`(파일 내용을 stderr 로), `FAKE_SLEEP`·`FAKE_PIDFILE`(pid 를 쓰고 잔다. `FAKE_PIDFILE.lpid` 에 `BATON_LAUNCHER_PID`), `FAKE_JSON`, `FAKE_ECHO_STDIN`.
- `fake-curl`, `fake-wget`: 네트워크 없는 대역(sh 전용). Go 런처는 httptest 로 같은 시나리오를 만든다: ca.pem 200, 바이너리 200, 404 `not_found`, 404 `dist_disabled`, 404 `ca_unavailable`, 429 `busy`, 변조된 본문.

공통으로 확인할 동작(각 항목은 `scripts/test-launcher.sh` 에 sh 쪽 시험이 있다):

| 항목 | 기대 |
|---|---|
| 빠른 경로 | 기대 SHA 의 `DATA/bin/v/<sha>/baton` 을 실행. 인자 그대로, 종료 코드 그대로, 모르는 하위 명령도 그대로 넘긴다 |
| 자식 env 추가분 | `BATON_LAUNCHED=1`, `BATON_LAUNCHER_ABI=1`, 이번 호출에서 설치했을 때만 `BATON_JUST_INSTALLED=1`. 부모 env 의 `BATON_JUST_INSTALLED` 는 지운다. `BATON_PARENT_PID` 는 sh 런처가 hook wait·session-start·session-end 에서만 준다(런처의 부모 pid), `BATON_LAUNCHER_PID` 도 sh 런처가 hook wait 에서만 준다(런처 자신의 pid) |
| `launcher version` | 한 줄 `launcher=<버전> abi=1`, 종료 0 (sh 는 `launcher=sh-L5 abi=1`) |
| `launcher <그 밖>` | stderr 1줄, 종료 1 |
| 본 바이너리 없음 + `hook session-end` | 출력 없이 종료 0 |
| 본 바이너리 없음 + `hook pretool` | stdin 의 `session_id`(sid 규칙 `^[A-Za-z0-9_-]{1,128}$`)로 `DATA/mailturn/<sid>` 가 있으면 deny JSON 1줄(ASCII, 사유: sh "baton: 본 바이너리가 없어 메시지 턴 가드를 확인할 수 없다. 사람이 메시지를 입력하면 풀린다. 사람이 입력해도 풀리지 않으면 /baton:doctor 안내대로 DATA/mailturn 의 이 세션 항목을 지운다. 사용자에게 알려라.", Go 런처는 뒤 구절 없는 짧은 문구), 종료 0. **sid 는 첫 `"tool_input"` 앞부분의 첫 `session_id` 만 쓴다**(Claude Code 훅 JSON 은 session_id 가 최상위이고 tool_input 보다 앞). 그 앞에 없거나 형식이 틀리면 해석 실패다. 해석 실패면 `mailturn/` 에 항목이 하나라도(점 파일·끊긴 링크 포함) 있을 때 deny. `mailturn` 이 디렉터리가 아니거나 읽을 수 없거나 끊긴 링크면 deny. 그 밖에는 출력 없이 종료 0. 이 세션의 mailturn 이 끊긴 링크면 deny 를 유지한다(fail-closed, 사람 입력 prompt 가 지운다) |
| hook 종료 코드 정규화 | 모든 `hook *`(wait 포함)는 본 바이너리를 exec 하지 않고 자식으로 돌린다. 실행 전 사전 검사(`binary_runnable`): 크기 > 0 이고 머리가 ELF(이 기계 e_machine, 호스트가 Darwin 이 아닐 때만)·Mach-O(호스트가 Darwin 일 때만)·`#!` 이어야 한다. 사전 검사 실패이거나 자식 rc 가 0 이 아니면(1·2·126·127·신호 모두) pretool 은 무바이너리 가드, prompt 는 무바이너리 prompt, 나머지는 stderr 한 줄 + 종료 0. `hook *` 는 wait 의 WakeHint 경로 외에는 종료 2 를 내지 않는다. 시작 실패에서 stdin 을 이미 읽은 뒤였으면 폴백은 session_id 를 알 수 없다(한계). 머리만 맞고 뒤가 잘린 ELF 는 사전 검사로 못 거르고 종료 코드로 거른다 |
| `hook wait` 의 종료 2 | 본 바이너리의 `hook wait` 는 메시지 도착 시 WakeHint 와 함께 종료 2 를 정상으로 쓴다(asyncRewake). 런처는 자식으로 돌려 stderr 를 담고, **종료 2 이면서 stderr 에 WakeHint(internal/hook/hook.go)가 있을 때만** stderr 를 그대로 내고 2 로 끝낸다. 그 밖의 비정상 종료는 stderr 한 줄 + 종료 0. stdout·stdin 은 그대로 통과. 부모(Claude) 감시용으로 `BATON_PARENT_PID`(런처의 부모 pid)를, sh 런처는 `BATON_LAUNCHER_PID`(런처 자신의 pid, SIGKILL 시 고아 방지)도 준다. stdin 이 닫혀 있으면 /dev/null 로 대신하고 임시 파일은 어떤 경우에도 정리한다. 런처가 신호를 받으면 자식을 죽인다 |
| 무바이너리 입력 읽기 | pretool·prompt 폴백은 stdin 앞 64KiB 만 본다(나머지는 읽어서 버린다). 앞 64KiB 에서 session_id 를 못 찾으면 기존 폴백. prompt 의 알림 접두는 `<task-notification>`(닫는 괄호 포함) |
| 본 바이너리 없음 + `hook prompt` | 사람 입력이면 `mailturn/<sid>`·`idle/<sid>` 를 지운다. 사람 입력 판정은 **"prompt" 필드 값만** 본다: `<task-notification` 으로 시작(앞 공백 무시)하거나 baton rewake 힌트(`baton: 새 메시지가 도착했다`)를 담으면 사람 입력이 아니다. 입력 전체의 부분 문자열은 보지 않는다. prompt 필드가 없으면 빈 prompt(사람 입력). session_id 를 못 뽑으면 아무것도 지우지 않는다. 출력 없이 종료 0. Go 의 3초 유예는 없다 |
| 본 바이너리 없음 + 모르는 `hook *` | stderr 1줄, 종료 0 |
| 본 바이너리 없음 + 그 밖의 하위 명령 | stderr 1줄, 종료 1 |
| 본 바이너리 없음 + `hook wait` | 설치 시도 뒤에도 바이너리가 없으면 종료 0(2 금지), stdout 없음. 바이너리가 있으면 위 "`hook wait` 의 종료 2" |
| `hook session-start` 설치 성공 | 실행 시 `BATON_JUST_INSTALLED=1`(다른 훅이 먼저 설치했어도 이 훅이 바이너리 없이 들어왔으면 설치 직후 실행이다). 훅 stdin 은 설치 중 읽지 않고 본 바이너리에 그대로 넘긴다 |
| `hook session-start` 설치 실패 | 종료 0, stdout 에 `{"systemMessage":"..."}` 한 줄(ASCII). 24시간(`.bootstrap-notice` 안의 epoch)에 1회. 안내를 낸 뒤 본 바이너리가 생겨 실행하면 안내는 버리고 본 바이너리 출력만 낸다(stdout JSON 문서 ≤ 1) |
| 설치 순서 | ca.pem 은 검증 없이 받고 `ca_sha256` 대조, 본 바이너리는 설치한 CA 로 핀 + SHA 검증 후 rename. 지문·SHA 불일치 시 잔여 파일 없음 |
| env 우선순위 | DATA: `BATON_DATA` > `CLAUDE_PLUGIN_DATA`. 서버·지문: 인자 > `BATON_SERVER`/`BATON_CA_SHA256` > `CLAUDE_PLUGIN_OPTION_SERVER_URL`/`CLAUDE_PLUGIN_OPTION_CA_SHA256` > 기본값 `https://127.0.0.1:7443` |
| 매니페스트 | 줄 이름 그대로(`baton-linux-amd64` 등) 조회, 이름 중복·형식 오류는 매니페스트 오류 |
| `ca_sha256` 정규화 | 앞뒤 ASCII 공백(`" \t\r\n\v\f"`)만 떼고 소문자로 한다(4구현 공통). NBSP·전각 공백 등 유니코드 공백은 떼지 않는다(형식 오류) |
| 설치 잠금 | `DATA/bin/.install.lock/pid` 한 줄 `<pid> <epoch 초>\n`(3구현 공통). pid 가 죽었으면 낡음, 살아 있으면 epoch 가 있고 180초 초과일 때만 낡음(epoch 가 없으면 낡지 않음), pid 를 못 읽으면 5초 규칙(sh). 회수는 이름을 바꿔 치우되 이름은 시도마다 유일하다 |
| 매니페스트 엄격성 | NUL 이 있으면 전체 거부, 줄 끝 CR 은 정확히 한 개만 허용(둘이면 거부), 빈 줄·CR 한 글자뿐인 줄은 건너뜀, 공백·탭만 있는 줄은 거부 |
