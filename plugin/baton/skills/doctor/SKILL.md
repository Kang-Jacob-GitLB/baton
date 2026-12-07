---
name: doctor
description: baton 연결 상태(서버, 토큰, CA, 본 바이너리 설치, 세션 등록)를 점검한다
---

baton 연결을 점검한다.

1. baton MCP 도구가 없거나 `whoami` 가 실패하면 런처 진단을 먼저 돌린다. Bash·PowerShell 도구 env 에는 플러그인 변수가 없으니 값을 인자로 넘긴다(사용자 승인 후 실행).
   - **셸에 넣기 전에 값을 검사한다.** `server_url` 이 정규식 `^https://[A-Za-z0-9.:\[\]-]+/?$` 에, `ca_sha256` 이 `^[0-9a-fA-F]{64}$` 에 맞는지 먼저 확인한다. 하나라도 맞지 않으면 명령을 실행하지 말고 값이 잘못됐다고 사용자에게 알린다. 통과한 값도 Bash·PowerShell 모두 **작은따옴표**로 감싸 넣는다(큰따옴표는 셸이 값을 해석한다). `data` 경로도 작은따옴표로 감싼다.
   - Bash(POSIX, Git Bash 있는 Windows 포함): `'${CLAUDE_PLUGIN_ROOT}/libexec/baton' launcher check --data '${CLAUDE_PLUGIN_DATA}' --server '${user_config.server_url}' --ca-sha256 '${user_config.ca_sha256}'`
   - Git Bash 없는 Windows(PowerShell 도구): `& '${CLAUDE_PLUGIN_ROOT}\libexec\baton.exe' launcher check --data '${CLAUDE_PLUGIN_DATA}' --server '${user_config.server_url}' --ca-sha256 '${user_config.ca_sha256}'`. PowerShell 은 이 진단 한 줄에만 쓴다.
   - `DATA/bin/.bootstrap-error` 가 있으면 그 한 줄을 그대로 보여 준다.
2. `launcher check` 가 해시 불일치나 실행 실패를 보고하면 `launcher reinstall` 을 제안한다(사용자 승인 후, 인자는 1번과 같다). 끝나면 세션을 다시 시작하라고 안내한다. rename 실패 시에는 다른 Claude Code 세션을 모두 닫은 뒤 다시 실행한다.
   - 본 바이너리가 없거나 깨져서 시작에 실패하는 경우에도, 메시지 턴 가드로 도구가 막히면 사람이 메시지를 직접 한 번 입력하면 가드가 풀린다(무바이너리 `hook prompt` 가 사람 입력일 때만 이 세션의 메시지 턴 표식을 지운다). 풀린 뒤 위 `launcher reinstall` 로 바이너리를 복구한다.
   - **예외:** sh 런처에서 본 바이너리가 stdin 을 읽은 뒤 죽으면 런처가 세션 id 를 알 수 없어 표식을 지우지 못한다(무바이너리 판정은 입력 앞 64KiB 만 본다). 이때는 사람이 입력해도 풀리지 않을 수 있으니(sh 런처의 deny 사유가 "사람이 입력해도 풀리지 않으면 /baton:doctor 안내대로 DATA/mailturn 의 이 세션 항목을 지운다"고 이 절차를 가리킨다), 사용자에게 터미널에서 `DATA/mailturn/<sid>` 파일을 직접 지우라고 안내한다. `DATA` 는 `${CLAUDE_PLUGIN_DATA}` 값(Claude 안에서 `/plugin` 설정·`launcher check` 보고의 data 경로로 확인, 보통 `~/.claude/plugins/data/` 아래 baton 디렉터리)이고, `<sid>` 는 `ls DATA/mailturn/` 로 보이는 파일 이름 중 이 세션의 것이다(하나뿐이면 그것). 지울 파일 경로를 사용자에게 보여 주고 확인받은 뒤에만 지운다.
   - 진단이 모두 정상(본 바이너리 실행 확인)인데 baton 메시지 도구(`join` 등)만 없으면 MCP 가 아직 연결되지 않은 것이다. `/restart`(또는 `/mcp` 에서 `plugin:baton:mail` 재연결)를 안내하고, 연결된 뒤 `/baton:join` 으로 등록하라고 알린다.
   - 메시지 도구가 0개이고 baton MCP 안내에 "본 바이너리가 실행되지 않는다"가 보이면 본 바이너리가 있으나 `version` 확인에 실패해 런처가 안내용 스텁으로 응답한 것이다(MCP 연결 실패 캐시가 아니다). `launcher reinstall` 을 제안하고(사용자 승인 후, 인자는 1번과 같다) 끝나면 세션을 다시 시작하라고 안내한다.
3. 설치는 정상인데 MCP 만 없으면 MCP 연결 실패 캐시(약 15분)일 수 있다. `/mcp` 에서 `plugin:baton:mail` 을 재연결하라고 안내한다(세션 재시작으로는 풀리지 않는다). 캐시 파일을 직접 고치지 않는다.
4. baton `whoami` 를 `session_ref` = `${CLAUDE_SESSION_ID}` 로 부른다. 세션 등록은 자동이 아니라 `/baton:join` 으로 한다. `whoami` 가 미등록이라고 답하면 오류가 아니다. 그 사실을 알리고 "메시지를 받으려면 /baton:join" 을 안내한다. 미등록이어도 join 전에 서버·토큰·CA 를 진단할 수 있다. 미등록 `whoami` 의 `server_check` 값을 읽는다(등록 없이 토큰만으로 서버를 확인한 결과이고 세션은 만들어지지 않는다).
   - `ok`: 서버·토큰·CA 정상.
   - `token_invalid`: 토큰이 거부됐다. 콘솔 계정에서 토큰을 재발급받은 뒤 `/baton:token` 으로 바꾸게 안내한다(토큰을 대화에 붙여 넣게 하지 않는다).
   - `unreachable`: `/plugin` 의 `server_url` 과 네트워크를 확인하게 안내한다.
   - `ca_mismatch`: `/plugin` 의 `ca_sha256` 을 확인하게 안내한다.
   - `config_error`·`error`: 괄호 안 설명을 그대로 보여 주고 설정(`server_url`·`token`·`ca_sha256`)을 확인하게 안내한다.
   등록했는데도 실패하면 서버 주소·토큰·CA 지문을 확인한다.
5. `whoami` 로 이 세션의 이름과 서버 주소를 확인한다(미등록이면 이름 없이 서버 주소·`server_check`·바이너리 정보만 온다). 확장 필드 `binary=<버전> sha=<앞12> expected=<매니페스트 SHA 전체 64자> launcher_abi=<n>` 도 읽는다. `expected` 가 비어 있으면 매니페스트를 읽지 못한 것이니 판정하지 않는다. 채워져 있는데 `sha`(앞 12자)가 `expected` 의 앞 12자와 다르면 재설치(2번)를 제안한다. `launcher_abi` 가 비어 있으면 런처를 거치지 않고 뜬 것이다.
6. 등록된 세션이면 baton `directory` 로 서버 응답과 살아 있는 세션 목록을 확인한다(미등록이면 `directory` 가 막히므로 건너뛰고 4번의 `server_check` 를 서버 응답 근거로 쓴다). 401 이면 토큰, 인증서 오류면 `DATA/ca.pem` 과 `ca_sha256` 을 의심한다.
7. 결과를 사용자에게 한두 줄로 요약한다.
