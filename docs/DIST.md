# baton 바이너리 배포 설계 (DIST)

> 목적: 플랫폼별 실행 파일 5개(linux·darwin amd64·arm64, windows amd64, 각 약 12MB)를 git에 올리지 않고 배포한다. 빌드서버의 `baton serve`가 같은 HTTPS 포트에서 바이너리를 내고, 플러그인 런처가 처음 실행 때(또는 버전이 바뀌었을 때) 받아 SHA-256으로 검증한다. 기대값은 플러그인 저장소에 고정한다.
>
> 상태: **설계 확정본 3판(2026-12-02).** 개정 이력은 1.4절. 3판의 핵심은 "Windows는 저장소에 넣은 작은 Go 런처 exe가 설치·실행·스텁을 모두 한다"이다. 이로써 Windows에서 PowerShell·폴리글랏 훅·ROOT 미러가 모두 사라졌다. 구현 담당은 이 문서를 단일 출처로 쓴다. `docs/API.md`의 `/dist` 계약과 이 문서가 다르면 이 문서가 우선하고, 0단계에서 API.md를 이 문서에 맞춘다. 구현은 이 저장소에 들어와 있고(internal/fetch, internal/server/dist.go, internal/hook/dist.go, cmd/baton-launcher, sh 런처), 이 문서는 그 계약을 적는다. 아직 실측하지 않은 항목은 「M0 대기」로 표시한다.
>
> 표기: PLAN.md와 같다. `[문서: URL 절]` 공식 문서, `[자체확인 2026-12-02 …]` 이번 설계 중 직접 실행·조회한 것, `[스파이크]` M0 스파이크(Claude Code 2.1.334, Linux, `--plugin-dir`), `[크기 실측]` 런처 크기 시험 빌드(16.4절), `[바이너리 판독]` 같은 버전 Claude Code 실행 파일의 문자열을 읽어 확인한 것(실측 아님), `[설계 판단]` 근거 없이 내린 판단, `파일:줄`은 설계 시점(커밋 5962a99)의 이 저장소 기준이며 이후 줄 번호는 달라졌을 수 있다. **「M0 대기」** 는 아직 확인하지 못한 항목이다(16절).

---

## 1. 결정 요약

### 1.1 설계 결정 (3판 기준)

| # | 결정 |
|---|---|
| U-1 | 바이너리 5개는 git에 올리지 않는다. 빌드서버 `baton serve`가 같은 HTTPS 포트(7443)에서 사설 CA 핀 검증 TLS로 직접 배포한다. |
| U-2 | 플러그인(훅·스킬·런처·설정)은 GitHub 공개 저장소 마켓플레이스로 배포한다. 이 저장소는 서버·클라이언트 소스까지 담은 단일 공개 저장소다(투명성). 저장소에 실행 파일·서버 주소·`ca.pem`·토큰을 넣지 않는다. **예외(U-11): Windows 런처 exe 한 파일.** |
| U-3 | 런처가 처음 실행 때(또는 버전 불일치 때) 바이너리를 받아 SHA-256으로 검증한다. 기대값은 플러그인 저장소에 고정한다(배포원 빌드서버와 분리). |
| U-4 | 외부 서비스·`curl \| sh` 설치 스크립트·전역 `~/.claude` 설정 변경 금지. 관리자 권한 없이 설치된다(PLAN 8절). |
| U-5 | CA 신뢰는 `userConfig.ca_sha256`(64자 hex)을 관리자가 토큰과 함께 DM으로 전달한다. |
| U-6 | Windows는 Git Bash가 **없어도** 지원한다(필수 전제로 두지 않는다). |
| U-7 | 첫 설치는 `/restart` 1회에 끝난다: 그 재시작에서 SessionStart 훅과 MCP bridge 가 같은 설치 잠금으로 본 바이너리를 받고, bridge 는 설치가 끝나면 본 바이너리로 뜬다(6.3). 다운로드 실패·시간 초과일 때만 스텁이 되어 `/mcp` 재연결이 필요하다. |
| U-8 | 저장소 보호: 2FA·패스키, force-push 금지, main ruleset(PR 필수·서명 커밋). 저장소 소유자가 직접 설정하고, 문서는 PLAN·설치 안내에 적기만 한다. |
| U-9 | Windows에서 사설 CA 핀이 불가능하면 바이너리 다운로드만 SHA 검증으로 대체한다. `Add-Type`은 쓰지 않는다. **3판에서는 Go 런처가 직접 핀을 하므로 이 대체 경로가 필요 없다(10.3).** |
| U-10 | Git Bash 미검출 시험은 Windows PC에서 `CLAUDE_CODE_GIT_BASH_PATH`를 없는 경로로 주어 흉내 낸다. 시험 PC의 소유자 확인 후에만 한다. |
| U-11 | (2판 Q1 채택) 공개 저장소에 작은 Windows 런처 exe `plugin/baton/libexec/baton.exe`를 넣는다. U-2의 유일한 예외다. |
| U-12 | (2판 Q4) 사용자 안내는 느려도 동기 훅으로 사용자에게 보이게 한다. **3판에는 PowerShell을 띄우는 훅이 없어 지연 문제 자체가 없다(7.2).** |

### 1.2 계약 수정 (설계 검토 결과)

| # | 내용 | 반영 절 |
|---|---|---|
| C-a | 클라이언트 배포 바이너리(`scripts/build-dist.sh`)에는 `-X main.version`만 임베드하고 커밋 해시는 넣지 않으며, 웹 콘솔 자산도 넣지 않는다(빌드 태그 `console` 없음. 콘솔만 바뀌면 이 해시·플러그인 버전은 그대로다). 서버를 직접 빌드해 띄우는 경로(`scripts/build-server.sh`)는 `-tags console` 로 콘솔 자산을 embed 하고, 버전은 `releases.json` 맨 앞 항목에서 읽으며, 짧은 커밋 sha를 주입해 `GET /console/api/info`의 `commit`으로 낸다(투명성: 실행 중인 서버가 어느 소스인지 대조, `docs/API.md`). 릴리스 빌드는 squash 머지 후 `main`에서만 한다. | 11.2 |
| C-b | `build-dist.sh`는 더러운 트리를 기본 거부하지 않는다. `RELEASE=1`일 때만 거부한다. | 11.2 |
| C-c | 교체하지 않는 안정 진입점의 위험. 2판부터 DATA의 안정 진입점은 없다. 3판의 Windows 런처 exe는 저장소 파일이라 플러그인 버전과 함께 바뀌지만, **드물게 바뀌도록 기능을 최소로 묶고 런처 ABI를 본 바이너리와 분리한다(10.4).** 버전 사이에 남는 DATA 약속은 동결 계약으로 적고, doctor에 재설치 경로를 둔다. | 8.3, 8.4, 10.4 |
| C-d | `ca.pem`의 SHA-256 == `ca_sha256`을 매 세션 확인하고, 다르면 다시 받는다. Go `hook session-start`가 모든 OS에서 한다. | 7.4 |
| C-e | `cmd/baton/main.go`는 한 담당이 순서대로 고친다. | 14 |

### 1.3 설계 결정 한 줄 요약

1. 훅·MCP 명령은 모든 OS에서 지금과 같은 exec form `${CLAUDE_PLUGIN_ROOT}/libexec/baton`이다. hooks.json에 셸 형식 훅이 하나도 없다.
2. **POSIX:** 이 경로는 저장소의 sh 런처다(2판과 같음). 기대 SHA의 바이너리를 실행하고(`hook *`는 자식 프로세스, `bridge`·그 밖은 exec), 없으면 하위 명령별로 설치·대기·통과·스텁 MCP를 고른다.
3. **Windows:** 같은 경로가 저장소의 `libexec/baton.exe`(Go 런처, 약 7.0MB [크기 실측])로 풀린다. 런처가 POSIX sh 런처와 같은 표를 따르고, 설치(핀 TLS 다운로드·SHA 검증)도 직접 한다. PowerShell·Git Bash·`curl.exe`를 쓰지 않는다.
4. 두 OS 모두 첫 spawn 때 명령이 존재하고 MCP는 바이너리가 없으면 스텁으로 연결되므로, **첫 세션에 MCP 실패 캐시가 생기지 않는다.** 첫 설치의 `/restart` 한 번에 훅이 설치하고 bridge 가 그 설치를 기다렸다가 본 바이너리로 떠서 메시지 도구도 바로 생긴다(U-7, 6.3). 다운로드 실패·시간 초과이면 스텁으로 뜨므로 `/mcp` 에서 plugin:baton:mail 재연결(또는 `/restart`)이 필요하다. 메시지를 받으려면 그 세션에서 `/baton:join` 으로 등록해야 한다. 바이너리가 있어도 실행되지 않으면(손상·차단) `bridge`는 실행 전 `version` 확인(실행 확인, 8.1)으로 이를 알아보고 같은 방식으로 스텁(깨짐 안내판, 6.3)으로 응답하며, `hook session-start`는 그 바이너리를 replace 모드로 다시 받아 복구한다(8.1·8.5).
5. 서버는 인증 없는 `GET /dist/sha256/{hex}`와 `GET /dist/ca.pem`을 낸다(3절, 1판부터 변경 없음).
6. 사용자 안내는 동기 훅 `hook session-start`의 `systemMessage`로만 한다.

### 1.4 개정 이력

| 판 | 구조 | 버린 이유 |
|---|---|---|
| 1판 | 모든 OS에서 `${CLAUDE_PLUGIN_DATA}/bin/baton`(안정 진입점) + Go 디스패처, 비동기 폴리글랏 부트스트랩 | M0 스파이크: MCP가 SessionStart를 기다리지 않아 첫 세션 MCP가 ENOENT, 플러그인 stdio MCP 연결 실패는 15분 캐시, async `systemMessage`는 사용자에게 안 보임 |
| 2판 | POSIX sh 런처 + 스텁, Windows는 부트스트랩(PowerShell)이 ROOT에 미러 exe를 만들고 동기 폴리글랏 훅 | Windows 첫 설치 MCP 실패가 구조적으로 불가피했고(저장소에 exe 없음), 매 세션 PowerShell 기동 지연·폴리글랏·GPO·Schannel 등 Windows 전용 미확인 항목이 많았다. 사용자가 U-11로 런처 exe 반입을 허용 |
| 3판 | POSIX sh 런처 + 스텁(그대로), Windows 저장소 Go 런처 exe(설치·실행·스텁) | — |

M0 스파이크에서 확인한 사실(2판에서 반영, 3판에서도 유효):
- `${CLAUDE_PLUGIN_DATA}`는 훅 exec form과 .mcp.json command·env에서 치환되고, DATA 디렉터리는 미리 만들어진다(`bin/`은 없다).
- `onFailure`("continue"/"block")와 `engines` 범위 문법을 인식한다.
- **플러그인 stdio MCP가 한 번 연결 실패하면 약 15분간 세션 시작 때 띄우지 않는다.** MCP 기동은 SessionStart 훅 완료를 기다리지 않는다(MCP 시작 41.566, 훅 종료 41.678).
- async SessionStart의 `systemMessage`는 모델 컨텍스트로만 가고, 동기 훅의 것만 사용자에게 보인다.
- 훅 command/args의 `${user_config.X}`는 기본값을 쓰지 않고 미설정이면 훅이 spawn되지 않는다. .mcp.json env는 기본값을 적용한다. `CLAUDE_PLUGIN_OPTION_*`는 값을 실제로 설정한 경우에만 훅 env에 있고 MCP env에는 없다.
- 필수 userConfig가 미설정이면 그것을 참조하는 훅·MCP가 조용히 spawn되지 않는다(실패 캐시에 안 들어감).

실패 캐시 동작 [바이너리 판독, 2.1.334]:
- 플러그인 stdio 서버의 연결 실패(spawn 실패, 초기화 전 연결 종료, 연결 시간 초과 등, 정지(suspended) 상태만 제외)면 서버 이름을 키로 시각과 설정 지문을 기록한다. 스파이크에서 spawn은 됐지만 MCP를 말하지 않고 닫힌 서버(CONNECTION_CLOSED)도 다음 실행에서 건너뛰었다 [스파이크 run2a→run2b]. **그래서 런처는 "존재"만으로는 부족하고 MCP 핸드셰이크에 실제로 응답해야 한다.**
- 세션 시작 때의 일괄 연결만 이 캐시를 본다. TTL 15분(900000ms), 시계 오차 60초 허용. 설정 지문이 바뀌면 무효다.
- 연결에 성공하면(일괄 연결이든 `/mcp` 재연결이든) 항목을 지운다. `/mcp` 수동 재연결 경로는 캐시를 보지 않는다.

---

## 2. 전체 구조와 신뢰 경계

```
[GitHub 공개 저장소(마켓플레이스)]                    [빌드서버 baton serve :7443, TLS(사설 CA)]
  plugin/baton/                                         GET /dist/ca.pem        (인증 없음)
    hooks/hooks.json, .mcp.json  (명령 = ROOT/libexec/baton)       GET /dist/sha256/{hex}  (인증 없음)
    .claude-plugin/plugin.json   (version, userConfig)            /v1/...                 (토큰)
    libexec/baton        POSIX sh 런처 + 스텁 MCP
    libexec/baton.exe    Windows Go 런처(설치·실행·스텁), 약 7.0MB  ← U-11 예외
    libexec/bootstrap.sh POSIX 설치 절차
    dist.sha256          본 바이너리 기대 SHA (신뢰 루트)
        │ /plugin install·update(수동)
        ▼
[클라이언트]
  ROOT = ~/.claude/plugins/cache/<mkt>/baton/<version>/   (버전마다 새로, 14일 후 정리, 쓰지 않음)
  DATA = ~/.claude/plugins/data/<id>/                     (업데이트 간 유지)
    ca.pem, bin/v/<sha>/baton[.exe], bin/platform, 상태 파일
```

| 신뢰 대상 | 무엇을 보장하나 | 근거 |
|---|---|---|
| 플러그인 저장소 | 실행 구성(훅·sh 런처·**Windows 런처 exe**) 전체와 본 바이너리 기대 SHA. **저장소가 신뢰 루트다.** 런처 exe는 저장소의 다른 파일과 같은 신뢰 수준이다(별도 서명 없음, 12.2의 저장소 보호에 의존) | U-3, U-11 |
| DM으로 받은 `ca_sha256` | `ca.pem`의 진위. 저장소와 서버 어느 쪽도 바꿀 수 없다. | U-5 |
| 빌드서버 | 가용성만. 서버가 변조된 바이너리를 내도 SHA 불일치로 설치되지 않는다. | 3절 |

---

## 3. 서버: `/dist` 엔드포인트

### 3.1 계약

| 항목 | 결정 | 근거 |
|---|---|---|
| 경로 | `GET`·`HEAD /dist/sha256/{sha}`, `GET`·`HEAD /dist/ca.pem`. 목록 엔드포인트 없음 | `/v1` API와 분리. 현 라우팅 패턴 문법(internal/server/server.go:87-100)을 그대로 쓴다 |
| 인증 | **없음.** `Authorization` 헤더를 읽지 않는다(토큰 DB 조회·`auth.fail` 감사 없음) | (1) 무결성은 저장소 고정 SHA가 보장하고 바이너리에 비밀이 없다(internal/client/config.go:13 기본값은 127.0.0.1뿐). (2) `ca.pem`은 TLS 신뢰 이전에 받아야 한다. (3) sh 런처가 토큰을 보내면 argv 노출 또는 임시 파일이 필요하다(PLAN.md:343). (4) 토큰 만료·회수와 무관하게 갱신·doctor가 돌아야 한다 |
| 설정 | `baton serve --dist-dir DIR`(선택). 비면 `/dist/sha256`은 404 `dist_disabled`. CA는 `--tls-dir/ca.pem`(internal/pki/pki.go:21 `pki.CACert`)이 있으면 서빙, 없으면 404 `ca_unavailable`. 형식 불량·인덱스에 없는 해시는 404 `not_found`. 오류 본문은 기존 API 오류 형식(`{"error","message"}`) | serve 플래그 구조(cmd/baton/main.go:82-95) |
| 디렉터리 | `~/baton/dist/<version>/baton-{linux,darwin}-{amd64,arm64}`, `baton-windows-amd64.exe`. **여러 버전을 동시에 보관한다** | 사용자가 `plugin.json` version에 고정되고 서드파티 마켓플레이스 자동 업데이트는 기본 꺼짐 [문서: https://code.claude.com/docs/en/plugins/loading Which marketplaces and plugins auto-update] |
| 인덱스 | 시작 시 `os.OpenRoot(distDir)` 아래 깊이 2까지 정규 파일만(`Lstat`, 심볼릭 링크 제외), 이름 허용 정규식, 64MiB 이하만 SHA-256 계산 → `map[hex]{rel,size,mtime}`. 맵에 없는 해시 요청 시 30초 간격 제한 재스캔. 서빙 시 크기·mtime이 인덱스와 다르면 재스캔 후 1회 재시도 | go.mod `go 1.27` → `os.Root`로 탈출·심볼릭 링크 차단 |
| 입력 | `{sha}`는 `^[0-9a-f]{64}$`만. 대문자·`..`·`%2e`·`%2f`는 404 | 요청이 경로로 쓰이지 않으므로 트래버설 불성립 |
| 응답 | `http.ServeContent`(Range·HEAD·조건부). `Content-Type: application/octet-stream`, `X-Content-Type-Options: nosniff`, `ETag: "sha256:<hex>"`. 바이너리 `Cache-Control: public, max-age=31536000, immutable`, `ca.pem`은 `no-cache` | |
| `ca.pem` 정규화 | 서버는 PEM→DER→`pem.Encode`(LF, 64열)로 재인코딩한 바이트를 낸다. **`ca_sha256` = 이 정규 PEM 바이트의 SHA-256.** `baton ca fingerprint --ca FILE`과 serve 시작 로그가 같은 값을 출력한다 | sh 런처·Windows Go 런처·본 바이너리(3판 구현) 모두 "받은 파일 해시"만 계산하면 된다. pki.go:68도 같은 방식으로 쓴다 |
| 남용 제한 | `/dist/sha256/{sha}`의 동시 다운로드 IP당 2, 전체 8. 넘으면 429 `busy` + `Retry-After: 5`. **`/dist/ca.pem`은 이 게이트를 거치지 않는다**(작은 고정 바이트라 비용이 작고, 바이너리 다운로드가 슬롯을 다 써도 CA 수령·doctor가 막히면 안 된다). 쓰기 기한은 `http.NewResponseController(w).SetWriteDeadline`으로 **크기에 비례**해 건다: 30초 + MiB당 2초(올림), 상한 180초(64MiB 파일은 158초). 바이너리는 게이트 통과 때 30초로 시작해 크기를 안 뒤 늘리고, `ca.pem`은 30초 | `http.Server`에 WriteTimeout이 없다(server.go:103-111). 고정 180초는 작은 파일에서 느린 클라이언트가 슬롯을 오래 잡게 한다(보안 리뷰 #3) |
| 감사 | `dist.download`(actor `anonymous`, target sha 앞 12자, ip)를 `auditReject`식 1분 1행(server.go:171-187). 로거에는 건마다 | |
| TLS | 서버 MinVersion 1.2 유지(cmd/baton/main.go:115). Go 클라이언트(본 바이너리 API, Windows 런처)는 1.3 강제(internal/client/client.go:54, 10.3). PLAN.md:196 "TLS 1.3 전용"은 "Go 클라이언트 1.3, 서버는 POSIX 설치용 curl·wget을 위해 1.2 허용"으로 고친다 | 1.2가 필요한 것은 POSIX의 curl·wget뿐이다. 1.3 전용으로 올릴지는 16.3-7 |
| 바인드 | 변경 없음(기본 `127.0.0.1:7443`, main.go:86). 0.0.0.0은 이번 작업 범위 밖 | |

### 3.2 서버 쪽 산출물

- `ca.pem`(공개 정보)을 서버 `~/baton/tls/`에 둔다. PLAN 8.1 2단계에 추가한다.
- serve 시작 로그: `CA 지문(ca_sha256)=<hex>`, `dist 인덱스: N개 파일`.

---

## 4. 부트스트랩 신뢰와 첫 설치 순서

### 4.1 입력 출처

| 값 | 출처 | 훅 프로세스 | MCP 프로세스 |
|---|---|---|---|
| 서버 주소 | `userConfig.server_url`(기존, plugin.json:6-11, 기본값 있음) | `CLAUDE_PLUGIN_OPTION_SERVER_URL`. **사용자가 값을 직접 설정했을 때만 있다** [스파이크]. 없으면 내장 기본값 `https://127.0.0.1:7443`(internal/client/config.go:13과 같은 값을 sh 런처·Windows 런처에도 상수로 둔다) | .mcp.json env `BATON_SERVER=${user_config.server_url}`(기본값 적용됨 [스파이크]) |
| CA 지문 | **신규** `userConfig.ca_sha256`(string, `required: true`, 비민감). 읽는 쪽은 4구현 모두 앞뒤 ASCII 공백(" \t\r\n\v\f")만 자르고 ASCII 소문자로 바꾼다(7.4-1) | `CLAUDE_PLUGIN_OPTION_CA_SHA256`(설정했을 때만) | 신규 env `BATON_CA_SHA256=${user_config.ca_sha256}` |
| 토큰 | `userConfig.token`(sensitive). **`required: true`로 바꾼다** | `CLAUDE_PLUGIN_OPTION_TOKEN` | `BATON_TOKEN=${user_config.token}` |
| `ca.pem` | 런처의 설치 절차가 `/dist/ca.pem`을 받아 지문 대조 후 `DATA/ca.pem`에 둔다 | DATA에서 유도 | `BATON_CA=${CLAUDE_PLUGIN_DATA}/ca.pem`(.mcp.json:10 교체) |
| 매니페스트 | `ROOT/dist.sha256` | `CLAUDE_PLUGIN_ROOT` | `CLAUDE_PLUGIN_ROOT` |

- **훅 `command`·`args`에 `${user_config.*}`를 쓰지 않는다.** 기본값이 적용되지 않고 미설정이면 훅 자체가 뜨지 않는다 [스파이크]. 훅은 env를 읽고, 없으면 기본값 또는 "미설정" 처리한다. 현재 hooks.json에는 해당 참조가 없다(확인함).
- MCP env는 `${user_config.ca_sha256}`·`${user_config.token}`을 참조한다. 둘 중 하나라도 미설정이면 MCP가 **실패 캐시에 들어가지 않고 조용히** 뜨지 않는다 [스파이크]. 설정을 마치고 재시작하면 정상 기동한다. 의도한 동작이다.
- `ca_sha256`은 비민감이라 스킬 본문의 `${user_config.ca_sha256}`로 치환된다 [문서: https://code.claude.com/docs/en/plugins-reference Reference a saved value]. 미설정일 때 스킬 치환 결과는 「M0 대기」(doctor가 빈 값을 "미설정"으로 다룬다).
- 탈락: 지문을 공개 저장소에 고정(사내 정보 배제 취지, CA 교체 시 릴리스 필요), TOFU(LAN 중간자 허용), 사용자가 `ca.pem` 파일을 직접 두기(OS별 경로 안내 필요).

### 4.2 `internal/client` 변경

- `Config.CAPath` 기본값: `CLAUDE_PLUGIN_ROOT/ca.pem`(config.go:46-49) → `DataDir/ca.pem`. `Validate` 문구(config.go:65-66) 수정.
- `Config.CASHA256` 추가(`BATON_CA_SHA256` > `CLAUDE_PLUGIN_OPTION_CA_SHA256`).
- 서버 주소는 `BATON_SERVER` > `CLAUDE_PLUGIN_OPTION_SERVER_URL` > `DefaultServer` 순서임을 테스트로 고정한다(훅 env에 옵션이 없을 수 있다).
- `client.New`(client.go:39-57)에서 `TLSConfig(caPath, wantSHA string) (*tls.Config, error)`를 분리한다. `wantSHA`가 있으면 파일 해시를 대조하고 불일치면 "CA 지문 불일치: 관리자에게 확인". 선반입(8.2)과 CA 재수령(7.4)이 재사용한다. 프록시 미사용(client.go:52-53)과 TLS 1.3 강제는 그대로.

### 4.3 첫 설치 순서 (PLAN 8.2 2~4단계 교체)

1. 관리자가 `server_url`, 토큰, `ca_sha256` 세 값을 DM으로 준다(토큰 전달 채널과 같다, PLAN.md:338).
2. `/plugin marketplace add <owner>/<repo>` → `/plugin install baton@<mkt>` → 설정 대화상자에 세 값 입력.
3. 첫 세션(모든 OS 공통, Windows는 Git Bash 유무 무관):
   - 동기 `hook session-start`(런처)가 `ca.pem`·본 바이너리를 설치하고 실행 → `systemMessage` "baton 설치 완료. 메시지를 받으려면 이 세션에서 /baton:join 으로 등록하라. (메시지 도구가 안 보이면 /mcp 에서 plugin:baton:mail 재연결)"(사용자 표시). 서버 등록은 `/baton:join` 이 한다(API.md "수동 등록").
   - 비동기 `hook wait`는 설치 잠금이 풀리기를 기다렸다 실행한다. join 한 세션에서만 대기자가 돌고, join 기록이 없으면 바로 끝난다.
   - MCP bridge 는 같은 재시작에서 훅과 동시에 뜬다. 런처는 곧장 스텁으로 굳지 않고 같은 설치 잠금으로 설치가 끝나길 기다린(또는 직접 받은) 뒤 본 바이너리 `bridge`로 뜬다(6.3). 다운로드 실패·시간 초과일 때만 **스텁 MCP**로 응답한다(연결 성공, 실패 캐시 없음, 도구 0개).
   - 이후 훅(prompt·pretool·Stop)은 정상.
4. 첫 `/restart` 한 번(U-7)에 메시지 도구 포함 전부 정상. 도구가 안 보이면 `/mcp` 에서 plugin:baton:mail 재연결. `/baton:doctor`로 확인.

- 스텁은 다운로드 실패·시간 초과 때만 남는다(6.3). 설치 대기가 연결 시간 제한 안에 드는지는 M0-9 로 실측해야 한다.

### 4.4 doctor 스킬 연계 (`plugin/baton/skills/doctor/SKILL.md`)

1. baton MCP 도구가 없거나 `whoami`가 실패하면 런처 진단을 돌린다. 런처 진단은 두 OS 모두 런처의 하위 명령 `launcher check`다(8.1·10.2). Bash·PowerShell 도구 env에는 플러그인 변수가 없으므로 [문서: plugins-reference Where each variable resolves] 값을 인자로 넘긴다.
   - POSIX: Bash 도구로 `"${CLAUDE_PLUGIN_ROOT}/libexec/baton" launcher check --data "${CLAUDE_PLUGIN_DATA}" --server "${user_config.server_url}" --ca-sha256 "${user_config.ca_sha256}"`(사용자 승인).
   - Windows: Git Bash가 있으면 Bash 도구로 위와 같은 명령, 없으면 PowerShell 도구로 `& "<ROOT>\libexec\baton.exe" launcher check --data … --server … --ca-sha256 …`. Git Bash 없는 Windows에서는 PowerShell 도구가 자동으로 켜진다 [문서: https://code.claude.com/docs/en/tools-reference PowerShell tool]. PowerShell은 이 진단 한 줄을 실행하는 데만 쓴다.
   - 위 두 명령에 값을 넣기 전에 `server_url`이 `^https://[A-Za-z0-9.:\[\]-]+/?$`, `ca_sha256`이 `^[0-9a-fA-F]{64}$`에 맞는지 확인하고 아니면 실행하지 않는다. 값은 Bash·PowerShell 모두 작은따옴표로 감싼다(보안 리뷰 #5).
   - `DATA/bin/.bootstrap-error`가 있으면 그 한 줄을 그대로 보여 준다.
2. **MCP 실패 캐시:** 설치는 정상인데 MCP만 없으면 "`/mcp`에서 plugin:baton:mail 재연결"을 안내한다(세션 재시작으로는 15분 안에 풀리지 않는다). 3판의 정상 경로에서는 생기지 않지만 런처가 실행 차단(AppLocker·Defender)되면 생길 수 있다. 캐시 파일을 직접 고치지 않는다(U-4 취지).
   - **깨진 본 바이너리:** 메시지 도구가 0개이고 `initialize`의 instructions에 "본 바이너리가 실행되지 않는다"는 안내가 보이면, 본 바이너리가 있으나 `version`이 실패한 것이다(6.3의 깨짐 안내판 스텁). 연결은 성공했으므로 실패 캐시가 아니다. `launcher reinstall`(3번) 후 세션을 다시 시작하라고 안내한다. doctor SKILL.md도 같은 항목을 갖는다.
3. **재설치 경로(C-c):** `launcher check`가 해시 불일치·실행 실패를 보고하면 `launcher reinstall`을 제안한다(8.4).
4. `whoami`에 `binary=<version> sha=<앞12> expected=<매니페스트 값> launcher_abi=<n>`을 추가한다(internal/bridge/bridge.go:297-298 확장, `launcher_abi`는 런처가 넘긴 env `BATON_LAUNCHER_ABI`, 런처를 거치지 않았으면 비움. 10.4. 형식은 `docs/API.md`의 bridge 절 계약).
5. 이후 단계(directory, TLS, 토큰)는 기존 SKILL.md 3단계와 같다.

---

## 5. 클라이언트 배치

### 5.1 DATA (`${CLAUDE_PLUGIN_DATA}`)

`${CLAUDE_PLUGIN_DATA}` = `~/.claude/plugins/data/<plugin-id>/`, 업데이트 간 유지, 첫 실행 전에 디렉터리가 만들어져 있다(`bin/`은 없다) [스파이크]. 상태를 두는 유일한 곳이다. ROOT에는 아무것도 쓰지 않는다.

```
ca.pem                         /dist/ca.pem, ca_sha256 검증 후 설치 (0644)
bin/                           0700
bin/platform                   설치 때 판정한 플랫폼 이름 1줄(예: linux-amd64). sh 런처 빠른 경로가 fork 없이 읽는다
bin/v/<sha256>/baton[.exe]     검증된 버전별 본 바이너리(내용 주소, 0755)
bin/v/<sha256>/.used           마지막 사용 시각(GC용, Go session-start가 갱신)
bin/.install.lock/             설치 잠금(mkdir 원자성, 안에 "<pid> <epoch 초>" 한 줄의 pid 파일). 8.3 동결
bin/.tmp-*                     임시 다운로드
bin/.bootstrap-error           마지막 설치 실패 원인 1줄(doctor용)
bin/.bootstrap-notice          실패 안내 시각(24시간 1회 판정. sh는 파일 안 epoch, Go 런처는 파일 mtime, 9.3)
bin/old/                       재설치 때 rename-away 된 파일(Windows). POSIX는 `bin.old-<시각>`
sessions/ idle/ wait/ mailturn/   (기존, `docs/API.md` "상태 파일" 절)
```

- 동결 계약(8.3)에 속하는 것은 `ca.pem`, `bin/platform`, `bin/v/<sha>/baton[.exe]`, `bin/.install.lock/`뿐이다. `.used`, `.tmp-*`, `.bootstrap-error`, `.bootstrap-notice`, `old/`(`bin.old-*`)는 구현 세부이며 버전 사이에 바뀔 수 있다.
- 업데이트 후 최대 14일 공존하는 옛 버전 세션 [문서: https://code.claude.com/docs/en/plugins/loading Cleanup of previous versions]은 각자 자기 ROOT의 런처·매니페스트를 따르므로 내용 주소 캐시로 그대로 성립한다.

### 5.2 저장소의 Windows 런처 (`libexec/baton.exe`)

- 저장소에 커밋된 실제 파일이다(U-11). 설치 시점부터 ROOT에 있으므로 첫 spawn에도 존재한다.
- Windows에서 확장자 없는 경로 `libexec/baton`이 이 파일로 풀린다. Git Bash 있는 PC에서 같은 디렉터리에 확장자 없는 POSIX 스크립트와 `.exe`를 두었을 때 훅·MCP 모두 `.exe`가 실행됐다(PLAN.md:417-418). **Git Bash 없을 때는 「M0 대기」(M0-5).**
- 동작·빌드·버전 관리는 10절.

---

## 6. MCP 기동 경로

### 6.1 요구와 충족

| # | 요구 | 3판 |
|---|---|---|
| R-a | 첫 세션에 MCP가 연결 실패를 내 실패 캐시(15분)에 들어가지 않는다 | 두 OS 모두 충족(스텁) |
| R-b | 세 OS 공통 단일 `.mcp.json` | 충족 |
| R-c | Git Bash 없는 Windows 포함 | 충족(런처 exe는 셸을 쓰지 않는다) |
| R-d | 저장소에 실행 파일을 넣지 않는다 | **U-11 예외 1건**(Windows 런처). 2판에서 이 예외 없이는 Windows R-a가 불가능함을 보였다(첫 spawn 때 존재하는 PE 파일을 단일 경로로 가리킬 방법이 없음) |

### 6.2 결정

- `.mcp.json`의 `command`는 지금과 같은 `${CLAUDE_PLUGIN_ROOT}/libexec/baton`, `args`는 `["bridge"]`. 서버 이름 `mail`도 유지한다.
- 이 경로는 POSIX에서 sh 런처, Windows에서 Go 런처 exe다. 둘 다 저장소 파일이라 첫 spawn 때도 존재한다.
- 런처는 기대 SHA의 본 바이너리가 있으면 먼저 **실행 확인**(8.1: `version`이 5초 안에 종료 0)을 하고 통과하면 그것을 실행한다(`bridge`는 POSIX에서 exec, Windows에서 자식 프로세스). 없으면 같은 설치 잠금으로 총 15초 안에서 설치를 기다린 뒤(6.3 "설치 대기") 실행 확인을 통과하면 본 바이너리를 실행하고, 설치하지 못했으면 **스텁 MCP로 응답한다**. 있는데 실행 확인에 실패해도 스텁으로 응답한다(깨짐 안내판, 6.3). 실행하다 실패하면 Claude Code가 서버를 연결 실패로 캐시(15분)하므로, 실패할 바이너리는 실행하지 않고 연결에 성공하는 스텁을 낸다. 스텁은 연결에 성공하므로 실패 캐시에 들어가지 않고, 성공 연결은 기존 항목도 지운다 [바이너리 판독].
- 업데이트 때는 이전 버전 세션의 `hook wait`가 새 버전 바이너리를 미리 받는다(선반입, 8.2). 그러면 업데이트 후 첫 세션도 스텁 없이 정상이다.

### 6.3 스텁 MCP 계약 (두 런처 공통)

줄 단위 JSON-RPC 2.0(stdio). 스텁은 **도구를 하나도 내지 않는다.** 안내는 `initialize` 결과의 `instructions`(모델 컨텍스트)와 Go session-start의 동기 `systemMessage`(사용자 표시)로 한다. 도구를 내지 않는 이유는 다음 세션에 실제 서버로 바뀔 때 도구 목록 캐시(discovery cache)에 스텁 도구가 남아 모델이 없는 도구를 부르는 일을 막기 위해서다.

| 받은 메시지 | 응답 |
|---|---|
| `initialize` | `result`: 요청의 `protocolVersion`을 그대로 돌려준다(추출 실패 시 상수 `2025-06-18`), `capabilities`는 tools 빈 객체, `serverInfo.name` = `baton-setup`, `instructions` = 설치 중 안내판 "baton 실행 파일을 아직 설치하지 못했다. /restart 하거나(또는 /mcp 에서 plugin:baton:mail 재연결) 그래도 안 되면 /baton:doctor 로 점검하라. 메시지를 받으려면 그 다음 /baton:join 으로 등록한다. 사용자에게 안내하라." 또는, 본 바이너리가 있으나 실행되지 않을 때는 깨짐 안내판(아래) |
| `tools/list` | 빈 목록 |
| `ping` | 빈 결과 |
| 그 밖의 요청(`server/discover` 탐침 포함, `id` 있음) | JSON-RPC 오류 `-32601`(method not found). 일반 레거시 MCP 서버와 같은 반응이다 |
| 알림(`id` 없음, 예: `notifications/initialized`) | 무시 |
| stdin EOF | exit 0 |

- **POSIX(sh):** `while IFS= read -r line` + `sed`로 `method`·`id`·`protocolVersion`만 뽑는다. `id`는 숫자 또는 문자열이다. MCP TS SDK는 `id`를 요청 객체 끝에 붙이므로 탐욕적 정규식으로 **마지막** `"id":` 값을 쓴다(`params` 안의 `id` 키 오인 방지). 출력은 ASCII만.
- **Windows(Go):** `encoding/json`으로 파싱·생성한다. 문자열 탐색 구현보다 약 0.8MB 크지만 [크기 실측] 핸드셰이크 정확성이 실패 캐시 회피를 좌우하므로 정확성을 고른다.
- **깨짐 안내판:** 기대 SHA의 본 바이너리 파일이 있지만 실행 확인(8.1)에 실패하면 두 런처 모두 같은 스텁(도구 0개, 위 표 그대로)을 쓰되 `instructions`만 바꾼다. 문구는 두 런처가 같은 뜻이고 글자는 다르다(둘 다 "baton 본 바이너리가 실행되지 않는다"로 시작하고 `/baton:doctor`, `launcher reinstall`, 세션 재시작을 말한다).
  - sh: "baton 본 바이너리가 실행되지 않는다. /baton:doctor 로 launcher reinstall 을 한 뒤 세션을 다시 시작해야 메시지 도구를 쓸 수 있다. 사용자에게 알려라."
  - Go: "baton 본 바이너리가 실행되지 않는다(차단 또는 손상). 사용자에게 /baton:doctor 로 launcher reinstall 을 하고 세션을 다시 시작하라고 안내하라."
  - Go 런처는 이 경우 `DATA/bin/.bootstrap-error`에 원인 1줄("본 바이너리를 실행할 수 없음(차단 또는 손상) → /baton:doctor 의 launcher reinstall")을 남기고 stderr에도 한 줄 낸다. 확인은 통과했는데 자식을 띄우는 시점에 시작이 실패한 경우(확인과 실행 사이에 파일이 바뀐 경우 등)에도 같은 스텁으로 응답한다. sh 런처는 `.bootstrap-error`를 쓰지 않는다.
  - 이것은 "설치 중" 안내가 아니라 "복구 필요" 안내다. 스텁은 이 세션 안에서 복구되지 않으므로(아래) `launcher reinstall` 뒤 재시작이 필요하다. 다음 세션의 `hook session-start`가 자동으로 replace 설치를 시도하므로(8.1), 그것이 성공했으면 doctor 없이도 다음 재시작에 풀린다.
- 스텁은 바이너리가 설치돼도 그 세션 안에서 자신을 바꾸지 않는다(이미 초기화된 연결을 다른 프로세스로 넘길 수 없다).
- Claude Code 2.1.334가 스텁과 실제로 연결에 성공하는지, `server/discover` 탐침에 대한 `-32601` 응답 후 레거시 `initialize`로 넘어가는지, 다음 세션에 도구 목록 캐시가 실제 서버 목록으로 바뀌는지는 **「M0 대기」(M0-10).**
- **설치 대기(2026-12-04 채택, M0-9 미실측):** 바이너리가 없을 때 `bridge`는 곧장 스텁이 되지 않고 같은 설치 잠금을 쓰는 설치(sh: `bootstrap.sh run bridge`, Go: `bridgeBootstrap`)를 총 15초 안에서 기다리거나 직접 수행한다. 15초는 상한이다: sh 는 잠금을 기다리다 남은 예산이 3초 미만이 되면 받지 않고, 받는 중에도 남은 예산을 넘기지 않는다. session-start 의 잠금 대기(18초)보다 짧아서, bridge 가 잠금을 쥔 채 실패해도 session-start 가 잠금 시간 초과로 끝나기 전에 사정이 정해진다. 훅이 받는 중이면 잠금이 풀리길 기다리고, 직전 실패가 30초 안이면 네트워크를 쓰지 않는다(스텁이 권하는 `/mcp` 재연결이 5분 쿨다운에 막히지 않게 wait 의 5분보다 짧다). 끝난 뒤 기대 SHA 본 바이너리가 `version` 확인(최대 5초)을 통과하면 본 바이너리 `bridge`를 실행하고, 아니면 스텁이다. 최악 15+5=20초로 MCP 시작 제한(30초) 안이다. 잠금 대기가 시간 초과로 끝난 session-start 는, 기다리는 동안 새로 기록된 `.bootstrap-error`(sh 는 둘째 줄 epoch 가 대기 시작 이후, 셋째 줄은 systemMessage 용 이스케이프본. Go 는 파일 mtime)가 있으면 그 원인으로 안내한다. bootstrap 의 출력은 stdout(MCP 채널)·stdin 에 닿지 않고(sh 는 `>/dev/null 2>&1 </dev/null`, Go 는 쓰지 않는다) 실패 안내(`.bootstrap-notice`)도 내지 않아 session-start 의 안내를 가리지 않는다. 실패 원인은 `.bootstrap-error`에 남는다. 스텁 안내문은 "baton 실행 파일을 아직 설치하지 못했다. /restart 하거나(또는 /mcp 에서 plugin:baton:mail 재연결) 그래도 안 되면 /baton:doctor 로 점검하라. …"다. 아래는 채택 전 우려로 남긴다: 그러나 Claude Code는 연결 직후 `server/discover` 탐침을 보내고, 탐침 시간 초과 뒤의 처리 경로(레거시 재시작, 재시도 가능한 연결 시간 초과로 기록)가 복잡하다 [바이너리 판독]. 늦게 응답하는 서버가 연결 실패로 분류되는지는 M0-9 에서 실측한다(실패로 분류되면 대기를 줄인다).

### 6.4 OS·시점별 결과 (두 OS 같음)

| 시점 | 결과 |
|---|---|
| 첫 설치 세션 | MCP = 스텁(연결 성공, 도구 0개). 훅 정상(session-start가 설치) |
| 첫 재시작(1회) | 훅과 bridge 가 같은 잠금으로 설치하고 bridge 는 본 바이너리로 떠서 전부 정상. 다운로드 실패·시간 초과면 스텁(`/mcp` 재연결) |
| 업데이트 후 첫 세션(선반입 됨) | 전부 정상 |
| 업데이트 후 첫 세션(선반입 안 됨: 업데이트 직후 턴 없이 재시작) | MCP 도 설치를 기다려 새 바이너리로 뜬다(실패 시 스텁), session-start가 새 바이너리를 설치한다. 재시작은 필요 없고, 스텁이 됐을 때만 `/restart` 한 번 |
| 본 바이너리가 있으나 실행되지 않음(손상·차단·다른 아키텍처) | MCP = 깨짐 안내판 스텁(연결 성공, 도구 0개, "본 바이너리가 실행되지 않는다"). session-start는 replace 설치로 복구를 시도하고, 복구되면 그 세션의 훅은 정상이다(MCP는 재시작 후). 복구에 실패하면 본 바이너리를 실행하지 않고 실패 안내(9.3). doctor가 `launcher reinstall` 안내 |
| 런처 자체가 실행 차단됨(AppLocker·Defender) | MCP 실패·캐시, 훅 실패(`pretool`은 `onFailure: continue`). doctor가 원인 안내(R4) |
| 평상시 | 런처 빠른 경로 → 본 바이너리 |

---

## 7. 플러그인 배선

### 7.1 `hooks/hooks.json`

| 훅 | 변경 |
|---|---|
| 기존 7개(hooks.json:8-98) | `command` 그대로 `${CLAUDE_PLUGIN_ROOT}/libexec/baton`, exec form·`args` 유지. `args`에 `${user_config.*}`를 넣지 않는다(4.1) |
| SessionStart `session-start` | timeout 10 → 30(hooks.json:13). 런처가 첫 설치를 이 훅 안에서 한다(8.1) |
| PreToolUse `pretool` | `"onFailure": "continue"` 명시(2.1.334가 인식함 [스파이크]) |
| 부트스트랩 훅 | **없다.** 2판의 폴리글랏 셸 형식 훅은 3판에서 삭제한다 |

- 모든 훅이 exec form이라 `shell` 필드가 무시되고 [문서: https://code.claude.com/docs/en/hooks Command hook fields] 어느 OS에서도 sh·Git Bash·PowerShell 기동이 훅 경로에 끼지 않는다(POSIX는 sh 런처 자체의 기동만, 7.6).

### 7.2 사용자 안내를 동기 훅으로 하는 판단 (U-12)

- 사용자에게 보이는 것은 동기 훅의 `systemMessage`뿐이다 [스파이크]. 3판의 안내(설치 완료·재시작 권고·설치 실패 원인)는 전부 동기 `hook session-start`에서 나온다. 본 바이너리가 있으면 Go가, 설치에 실패해 본 바이너리가 없으면 런처가 직접 출력한다.
- 2판의 "매 세션 PowerShell 기동 지연"은 PowerShell을 띄우는 훅이 없어져 사라졌다. 남는 비용은 첫 설치·업데이트 세션의 다운로드 시간(LAN에서 12MB, 수 초)뿐이고 U-7로 수용한다.

### 7.3 `.mcp.json`

- `command` `${CLAUDE_PLUGIN_ROOT}/libexec/baton`, `args: ["bridge"]` 유지(6.2).
- env: `BATON_SERVER=${user_config.server_url}`, `BATON_TOKEN=${user_config.token}`(기존), `BATON_DATA=${CLAUDE_PLUGIN_DATA}`(기존), `BATON_CA=${CLAUDE_PLUGIN_DATA}/ca.pem`(교체), `BATON_CA_SHA256=${user_config.ca_sha256}`(신규).
- MCP env에는 `CLAUDE_PLUGIN_OPTION_*`가 없으므로 [스파이크] 값은 전부 위 env로 넘긴다. `ca_sha256`·`token`이 미설정이면 MCP는 조용히 뜨지 않는다(4.1).

### 7.4 Go `hook session-start`의 추가 책임 (모든 OS)

1. **CA 확인(C-d):** `ca_sha256`은 모든 구현(sh, Windows 런처, 본 바이너리의 client config·fetch)이 앞뒤 ASCII 공백(`" \t\r\n\v\f"`)만 자르고 ASCII 소문자로 바꿔 쓴다(유니코드 공백은 자르지 않아 형식 검사에서 걸린다). 정규화한 값이 64자 hex 가 아니면 등록을 멈추고 `systemMessage` "baton: ca_sha256 형식 오류 — /plugin 에서 다시 입력"을 낸다(조용한 실패 금지). 그다음 `sha256(DATA/ca.pem)` == `ca_sha256`. 다르거나 없으면 `/dist/ca.pem`을 다시 받아(인증서 검증 없이 받되 지문 대조) 원자적으로 교체한다. 그래도 다르면 등록을 진행하지 않고 `systemMessage` "CA 지문 불일치 → 관리자 확인".
2. **설치 직후 안내:** env `BATON_JUST_INSTALLED=1`(런처가 `hook session-start`에 진입했을 때 본 바이너리가 없었고 그 뒤 본 바이너리를 실행하게 되면 붙인다. 이번 호출이 설치했든, 잠금을 기다리는 사이 다른 세션이 설치했든 같다)이면 `systemMessage` "baton 설치 완료. 메시지를 받으려면 이 세션에서 /baton:join 으로 등록하라. (메시지 도구가 안 보이면 /mcp 에서 plugin:baton:mail 재연결)" 런처가 설치에 성공하면(sh·Go, 수동 reinstall 제외) `DATA/bin/.just-installed` 표식도 남기고, bridge 가 먼저 설치해 env 가 없는 첫 `hook session-start`는 이 표식을 지우면서(원자적·한 번만, 1시간 넘으면 안내 없이 삭제) 같은 안내를 낸다. env 와 표식이 겹쳐도 안내는 1회다.
3. **사용 기록·GC:** 자기 ROOT 매니페스트의 현재 플랫폼 SHA에 대해 `DATA/bin/v/<sha>/.used`를 갱신(1시간 단위)하고, `.used`가 14일 넘었고 어떤 형제 ROOT 매니페스트에도 없는 `bin/v/<sha>`를 최선 노력으로 지운다(실행 중이면 실패를 무시).
4. 출력은 기존 session-start JSON에 `systemMessage`를 합친다. stdout JSON 문서는 어떤 경로에서도 항상 1개 이하다(런처 안내와 본 바이너리 출력이 겹치지 않는다).

### 7.5 `.claude-plugin/plugin.json`

- `userConfig.ca_sha256` 추가: type string, title "baton CA 지문", description "관리자가 토큰과 함께 준 ca_sha256(64자 hex)", `required: true`.
- `userConfig.token`에 `required: true` 추가(미설정 시 MCP가 실패 없이 꺼지게, 4.1).
- `version` 올림(사용자 갱신 단위).
- `engines` `claude-code >=2.1.323`(범위 문법 인식 확인 [스파이크]).
- `server_url` 기본값(`https://127.0.0.1:7443`)은 유지한다.
- **플러그인 이름은 `baton`이어야 한다(제약).** 메시지 가드(`hook pretool`)가 baton 도구를 정확한 접두 `mcp__plugin_baton_mail__`(플러그인 이름 `baton` + MCP 서버 이름 `mail`)로 판정하므로 이름이 바뀌면 가드가 baton 도구를 알아보지 못한다. 마켓플레이스로 설치할 때도 플러그인 이름 `baton`을 유지한다(`marketplace.json`의 이름을 바꾸지 않는다). 서버 이름 `mail`도 같다(6.2).

### 7.6 정상 경로의 비용과 프로세스 구조

- **POSIX:** 훅마다 sh 런처 1회 + 본 바이너리를 자식으로 실행(fork 1회). `bridge`·그 밖의 비hook 하위 명령만 `exec`한다. 사전 검사(8.1)는 셸 내장을 우선 쓴다. 런처가 중간에 있으므로 sh 런처도 `hook wait`의 자식 env에 `BATON_PARENT_PID=$PPID`(Claude)와 `BATON_LAUNCHER_PID=$$`(런처 자신)를 주고(`hook session-start`·`hook session-end`에는 /clear 인계 키용으로 `BATON_PARENT_PID`만), 본 바이너리의 `watchParent`(internal/hook/parent_unix.go)가 두 pid의 생존(`kill -0`, Linux는 `/proc/<pid>/stat`의 좀비 상태 Z도 죽은 것으로 본다)을 본다. 런처가 SIGKILL로 죽으면 정리 trap이 돌지 못해 대기자가 고아로 남아 깨움을 삼키는데, `BATON_LAUNCHER_PID` 감시로 이를 막는다. `BATON_PARENT_PID`가 없거나 양의 정수가 아니면 기존 getppid 비교로 돌아간다. dash 기동은 수 ms, macOS `/bin/sh`(bash 3.2)는 그보다 크다. **실측 「M0 대기」(M0-13).**
- **Windows:** exec가 없어 런처가 본 바이너리를 자식으로 띄우고 끝날 때까지 기다린다(중간 프로세스 1개, Go 런처 기동 수 ms 추정). 두 OS 모두 `hook *`의 구조가 같다.
  1. 런처가 Job Object(`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`)를 만들어 자신을 넣는다. 자식이 상속하므로 Claude가 런처를 종료하면 자식도 죽는다. `syscall.NewLazyDLL`로 kernel32를 직접 부르면 외부 의존성이 없다 [크기 실측 프로그램에 포함].
  2. 자식 env에 `BATON_PARENT_PID=<런처의 ppid>`(Go 런처는 모든 자식, sh 런처는 `hook wait`·`hook session-start`·`hook session-end`). session-start·session-end 는 /clear 인계(carry)의 키로도 쓴다. 본 바이너리의 `watchParent`(internal/hook/parent_windows.go, parent_unix.go)가 이 값을 우선해 Claude를 감시한다. 없으면 대기자가 런처를 부모로 보고 Claude 종료 뒤에도 남는다.
  3. `bridge`는 stdio 핸들을 그대로 상속한다(복사 고루틴 없음, MCP stdio 바이트 그대로). `hook pretool`·`hook prompt`는 Go 런처가 stdin을 미리 읽어(4MiB 상한) 자식에 넘기고, `hook wait`는 stderr를 버퍼링해 깨우기 판정에 쓴다(8.1). 종료 코드는 8.1의 규칙을 따른다. `ERROR_SHARING_VIOLATION`(Defender 검사)이면 2초간 재시도.
  4. 자식 env에 `BATON_LAUNCHED=1`, `BATON_LAUNCHER_ABI=1`(이 둘은 POSIX sh 런처도 본 바이너리를 실행하기 전에 설정한다. 8.1).
- Windows 런처 경로의 stdio 상속·종료 코드·Job Object 동작은 **「M0 대기」(M0-15).**
- `pretool`의 `onFailure: "continue"`: 런처는 첫 spawn부터 있으므로 평소에는 의미가 없다. 런처가 실행 차단됐을 때 모든 도구(복구용 PowerShell 도구 포함)가 막히는 교착을 막는 보험이다 [문서: hooks Failed hooks on Windows without Git Bash]. 메시지 턴 fail-closed는 본 바이너리 내부가 계속 집행한다(`docs/API.md` "hook pretool" 절). 본 바이너리가 없는 동안(또는 시작에 실패했을 때)에는 런처가 이 세션의 `DATA/mailturn/<sid>`만 보고 있으면 가드를 확인할 수 없으므로 deny 한다(8.1 표). 없으면 지킬 대상이 없어 통과한다. 무바이너리 `hook prompt`는 **사람 입력일 때만** 이 세션의 mailturn·idle을 지우므로 사람이 입력하면 교착이 풀린다. 바이너리가 깨져 시작에 실패하는 경우도 같다(8.1의 종료 코드 처리). 예외: sh에서 본 바이너리가 stdin을 읽은 뒤 죽으면 sid를 알 수 없어 지우지 못한다. 이때는 doctor가 터미널에서 `DATA/mailturn/<sid>`를 직접 지우도록 안내한다.

---

## 8. 실행 경로와 버전 간 계약

### 8.1 런처 하위 명령 표 (POSIX sh 런처와 Windows Go 런처 공통)

빠른 경로:
1. `ROOT` = `$CLAUDE_PLUGIN_ROOT`(없으면 런처 자기 위치의 상위), `DATA` = `$BATON_DATA` > `$CLAUDE_PLUGIN_DATA`.
2. 플랫폼: POSIX는 `DATA/bin/platform`을 셸 내장 `read`로 읽는다(fork 0회). Windows는 상수 `windows-amd64`.
3. `ROOT/dist.sha256`에서 이름이 `baton-<플랫폼>`(Windows는 `baton-windows-amd64.exe`, 매니페스트 줄 이름 그대로)인 줄의 SHA를 찾는다(sh는 `while read -r h n`).
4. `DATA/bin/v/<sha>/baton[.exe]`가 있으면 실행한다(`hook *`는 두 런처 모두 자식 프로세스, `bridge`·그 밖은 POSIX `exec`·Windows 자식, 7.6). 두 런처 모두 실행 전에 `BATON_LAUNCHED=1`, `BATON_LAUNCHER_ABI=1`을 설정하고, `hook session-start`에 진입했을 때 본 바이너리가 없었고 그 뒤 실행하게 되면(설치했든 다른 세션이 설치했든) `BATON_JUST_INSTALLED=1`도 설정한다. 두 런처 모두 `BATON_PARENT_PID`(런처의 부모 = Claude)를 설정한다(런처가 중간에 있으므로 대기자가 Claude를 감시하게 한다).
5. **실행 확인(`version` 확인):** 4번에서 바이너리 파일이 있어도 `bridge`와 `hook session-start`만 실행 전에 한 번 더 본다. 본 바이너리의 `version`을 stdin 없이 실행해 **5초 안에 종료 0**이면 통과, 시작 실패·종료 코드≠0·시간 초과는 실패다(출력은 버린다). sh는 먼저 사전 검사(`binary_runnable`, 8.1 아래 "사전 검사")를 하고 이어서 `version`을 돌린다(`binary_works`). 시간 제한은 감시 서브셸이 5초 뒤 `kill -9`로 건다(환경 변수 `BATON_VERSION_TIMEOUT`이 숫자면 그 초로 바꾼다, 시험용). Go 런처는 `version`만 5초 제한으로 돈다. 사전 검사만으로는 머리만 맞고 뒤가 잘린 ELF 같은 깨진 파일을 못 거르므로, 실제로 실행해서 거른다. **다른 hook(`wait`·`prompt`·`pretool`·`session-end`)과 그 밖의 하위 명령은 실행 확인을 하지 않는다.** 확인은 프로세스 1개를 더 띄우는 비용이라 평상시 빈번한 경로(매 턴 훅)에 두지 않고, 세션당 한 번 도는 `bridge`·`session-start`에만 둔다(성능 측정은 하지 않았다).
   - `bridge`가 실패하면 본 바이너리를 실행하지 않고 **깨짐 안내판 스텁**(6.3)으로 응답한다. 종료 0.
   - `hook session-start`가 실패하면 깨진 것으로 보고 **replace 설치**(아래 표)를 한다.

빠른 경로가 실패하면(플랫폼 파일 없음, 바이너리 없음) 하위 명령별로:

| 하위 명령 | 동작 | stdout | 종료 |
|---|---|---|---|
| `hook session-start` | 설치(8.5, 잠금, 예산 18초 — 본 바이너리의 session-start 가 최대 10초 쓰므로 훅 timeout 30 안) → 성공하면 `BATON_JUST_INSTALLED=1`로 실행(진입 때 바이너리가 없었으므로). 잠금 대기 시간초과 뒤에도 그 사이 다른 세션이 설치했으면 같은 방식으로 실행. **본 바이너리 파일은 있는데 실행 확인(5번)이 실패하면(깨짐)** 같은 절차를 replace 모드로 한다(8.5-5): SHA가 맞아도 다시 받아 검증한 뒤 교체하고, 교체한 것의 `version` 확인에 통과하면 `BATON_JUST_INSTALLED=1`로 실행한다. 확인에 실패하면 깨진 본 바이너리는 **실행하지 않고** 위 설치 실패와 같은 안내 규칙(`systemMessage` 24시간 1회, 종료 0)을 따른다. 깨짐 상태의 잠금 대기 시간초과·설치 실패 뒤 재확인에서는 다른 세션이 그사이 놓은 바이너리가 `version`까지 통과할 때만 실행한다 | 실패 시에만 `systemMessage` JSON 1줄(24시간 1회, 9.3) | 0 |
| `hook wait`(asyncRewake) | 설치 잠금이 풀리기를 최대 60초 기다린다 → 그래도 없으면 스스로 설치 시도(예산 120초; 직전 실패 후 5분 쿨다운, 쿨다운은 잠금 대기가 끝난 뒤에 판정) → 생기면 실행 | 없음 | 0, 단 본 바이너리가 rc 2를 내고 stderr에 `WakeHint`가 있을 때만 2를 전달한다(8.1 실행 규칙) |
| `hook prompt` | 네트워크 없이 통과. **사람 입력**(prompt가 `<task-notification>`으로 시작하지 않고 rewake 힌트가 없음)일 때만 이 세션의 `DATA/mailturn/<sid>`·`DATA/idle/<sid>`를 지운다(본 바이너리가 없어 가드를 풀 수 없을 때의 교착 방지). Go 런처는 mailturn이 생성 3초 이내면 지우지 않고 유예한다(본 바이너리와 같다). sh는 유예가 없다: 본 바이너리가 없으면 새 mailturn이 생기지 않기 때문이다 | 없음 | 0 |
| `hook session-end` | 네트워크 없이 즉시 통과 | 없음 | 0 |
| `hook pretool` | 네트워크 없이 이 세션의 `DATA/mailturn/<sid>`만 본다. 있으면(메시지로 깨어난 턴이라 가드를 확인할 수 없다) `permissionDecision: deny` JSON(ASCII 이스케이프)을 낸다. sid 추출: sh는 첫 `"tool_input"` 이전의 첫 `session_id`만 본다(tool_input 안의 같은 이름 키를 보지 않는다), Go는 JSON 파싱. sid를 얻지 못하면 디렉터리 전체를 보고(폴백), 읽기 오류는 deny. 이 세션의 mailturn이 **끊긴 링크**(대상이 없는 심볼릭 링크)면 sh는 deny(fail-closed), Go는 통과한다(두 런처의 차이). 없으면 통과. 본 바이너리 시작에 실패했을 때도 같은 가드를 적용한다 | deny 때만 JSON 1줄 | 0 |
| `bridge` | 바이너리가 없으면 설치를 기다린 뒤(6.3) 본 바이너리 bridge, 실패·시간 초과면 스텁 MCP(6.3). 바이너리 파일이 있으나 실행 확인(5번)에 실패한 경우에도 깨짐 안내판 스텁(6.3)으로 응답한다 | JSON-RPC | 0 |
| `launcher version` | 런처 ABI·런처 버전 출력 | 1줄 | 0 |
| `launcher check` | 진단(해시 재계산 포함, 4.4) | 사람이 읽는 보고 | 0/1 |
| `launcher reinstall` | 8.4 | 사람이 읽는 보고 | 0/1 |
| 그 밖(런처가 모르는 하위 명령) | 판정하지 않고 본 바이너리에 그대로 넘긴다(빠른 경로). 본 바이너리가 없으면 `hook *`는 위 행, `bridge`는 스텁, 나머지는 stderr 1줄 | 없음 | 1 |

**본 바이너리 실행과 종료 코드 처리(`hook *`, 최종안):**
- 두 런처 모두 모든 `hook *`를 **자식 프로세스**로 실행한다. sh의 `hook wait`도 이제 자식이다(예전의 "sh wait만 exec"는 폐기). 부모(Claude) 감시는 두 런처가 `BATON_PARENT_PID`로 넘기는 pid로 하고, sh 런처는 자신의 pid도 `BATON_LAUNCHER_PID`로 넘긴다(7.6). `bridge`와 그 밖의 비hook 하위 명령만 POSIX에서 exec한다.
- **사전 검사(sh):** 실행 전에 본 바이너리가 크기 > 0이고, 이 기계의 ELF(Darwin에서는 Mach-O) 또는 `#!` 스크립트인지 본다. 통과하지 못하면 자식을 띄우지 않고 아래 실패 처리로 간다. Go 런처는 프로세스 생성 실패(`startError`)가 같은 역할이다. 이것은 모든 `hook *`가 하는 값싼 검사다. `version`을 실제로 돌리는 실행 확인(위 5번)은 `bridge`·`hook session-start`에서만 더한다(`bridge`는 `binary_runnable`을 거쳐야 하므로 sh에서는 사전 검사가 실행 확인의 앞 단계다).
- **자식 rc≠0 처리:** `hook pretool` = 무바이너리 가드, `hook prompt` = 무바이너리 prompt(이 세션 mailturn·idle 삭제 포함), `hook wait` = rc 2이고 **stderr에 `WakeHint`가 있을 때만** 2를 전달(정상 깨우기), 그 밖의 rc≠0은 stderr 1줄 + exit 0, `session-start`·`session-end` 등 나머지도 stderr 1줄 + exit 0. 정상(rc 0)은 그대로 0.
- **왜 이렇게 하나:** Go 런타임은 panic 때도 종료 코드 2를 낸다. 종료 코드 2만으로는 `hook wait`의 정상 깨우기와 구분되지 않으므로 stderr의 `WakeHint`를 함께 본다. 또 훅에서 exit 2는 모델을 깨우거나(asyncRewake) 도구·프롬프트를 막는 신호라, 런처가 깨우기 외에 2를 내면 안 된다. **런처는 `hook wait`의 `WakeHint` 깨우기 외에는 hook에서 exit 2를 내지 않는다.**
- stdin: Go 런처는 `hook pretool`·`hook prompt`에서만 stdin을 4MiB까지 미리 읽어 자식에 넘긴다(무바이너리 처리가 sid·prompt를 알아야 하므로). `hook wait`는 stderr를 버퍼링해 `WakeHint` 여부를 판정한 뒤 전달한다. sh는 사전 검사에 통과해 본 바이너리를 실행할 때는 stdin을 상속시키고, 무바이너리 처리에서만 stdin 앞 **64KiB**를 읽어 sid·prompt를 판정한다(64KiB를 넘는 입력의 뒷부분은 보지 않는다). sh에서 본 바이너리가 stdin을 읽은 뒤 죽으면 stdin은 이미 소비되어 sid를 알 수 없고, 이때 pretool은 디렉터리 전체 폴백, prompt는 mailturn을 지우지 못한다(doctor 안내 참조).
- 본 바이너리의 `hook *`가 2를 내는 것은 `hook wait`의 깨우기, 그리고 훅 설정으로는 닿지 않는 사용법 오류(하위 명령 없음·모르는 하위 명령)뿐이다.

- 런처 자체 오류(설치 실패, 매니페스트 읽기 실패 등)는 `hook *` 경로에서 exit 0 + stderr 1줄(9.3 규칙), 그 밖 경로(`launcher *` 등)는 exit 1. 어느 경우에도 런처 자신은 exit 2를 내지 않는다.

- 런처는 본 바이너리를 SHA로 지정된 내용 주소 디렉터리에서만 실행한다. 받은 바이트는 설치 때 한 번 검증하고 검증 후에만 rename한다.
- 런처가 stdin을 읽는 것은 스텁 MCP, sh의 무바이너리 처리(앞 64KiB), Go 런처의 `hook *` 사전 읽기(4MiB)뿐이다. 그 밖에는 읽지 않고 본 바이너리가 그대로 쓰게 한다. stdout에는 위 표에 적은 것 외에 쓰지 않는다(훅 JSON·MCP stdio를 본 바이너리가 그대로 쓰도록).

### 8.2 선반입 (Go `hook wait`, 모든 OS)

- 목적: 사용자가 `/plugin update`를 한 뒤 재시작했을 때 새 버전 본 바이너리가 이미 있게 한다.
- 동작: 장기 실행 훅 `hook wait`가 1시간에 1회, `ROOT`의 부모 디렉터리에서 형제 버전 디렉터리(`../<ver>/dist.sha256`)를 찾는다. 그 매니페스트의 현재 플랫폼 SHA가 `DATA/bin/v`에 없으면 핀 TLS로 받아 검증해 넣는다. ROOT에는 쓰지 않는다.
- 신뢰: 형제 매니페스트는 이미 설치된 플러그인 버전의 파일이라 자기 ROOT와 같은 신뢰 수준이다. 받는 것은 SHA로 지정한 바이트뿐이다.
- 한계: 업데이트 후 이전 세션에서 턴이 한 번도 돌지 않고 바로 재시작하면 선반입이 일어나지 않는다(6.4). `--plugin-dir` 개발 로드에서는 형제 디렉터리가 없어 아무것도 하지 않는다.
- 캐시 디렉터리 배치(`~/.claude/plugins/cache/<mkt>/<plugin>/<version>/`)는 합리적 가정이다. **「M0 대기」(M0-14).** 불가면 선반입을 빼고 "선반입 안 됨" 행이 기본이 된다.

### 8.3 버전 간 공유 계약 (C-c, 동결)

여러 플러그인 버전(최대 14일 공존)과 두 런처(sh, Go), 본 바이너리가 함께 읽고 쓰는 DATA 쪽 약속이다.

1. 본 바이너리 경로 `DATA/bin/v/<소문자 sha256>/baton`(Windows `baton.exe`)와, 그 디렉터리에는 검증된 바이트만 rename으로 들어간다는 규칙.
2. `DATA/bin/platform`: 한 줄 `<os>-<arch>` + LF(POSIX만 쓴다).
3. 설치 잠금 `DATA/bin/.install.lock/`: `mkdir`로 얻고 안에 `pid` 파일 한 줄 `<pid> <epoch 초>` + LF(sh·Go 런처·본 바이너리 모두 같은 형식). 낡음 판정: pid가 죽었으면 낡음. 살아 있으면 낡지 않음, 단 epoch가 있고 180초를 넘었으면 낡음. pid만 있는 옛 형식도 읽는다(살아 있으면 낡지 않음). pid를 읽지 못하면(기록 전·형식 불량) 구현마다 다르다: sh 런처는 pid 없는 상태로 처음 관찰된 뒤 5초, Go 런처는 디렉터리 mtime 5초, `internal/fetch`(본 바이너리 선반입)는 디렉터리 mtime 180초가 지나면 낡음으로 본다. 낡은 잠금은 유일한 이름으로 rename 해 치우고, 낡음 판정 때 본 내용과 옮긴 내용이 다르면 되돌린다. 회수 경합의 최악 피해는 설치(다운로드)가 중복되거나 설치가 최대 180초 지연되는 것이다. sh·Go 런처·본 바이너리(선반입)가 모두 이 규칙을 쓴다.
4. 매니페스트 v1 형식(11.1)과 다운로드 URL `{server}/dist/sha256/<sha>`.
5. `DATA/ca.pem` 위치와 `ca_sha256` 정의(정규 PEM 바이트의 SHA-256).
6. 런처는 `hook wait`의 `WakeHint` 깨우기 외에는 hook에서 종료 코드 2를 내지 않는다. 본 바이너리의 `hook wait`가 깨우려고 내는 2(stderr에 `WakeHint`)만 런처가 전달한다(8.1).

위 항목을 바꿔야 하면 제자리 변경이 아니라 새 경로(예: `bin/v2/`)를 만들어 옛 버전과 공존시킨다. Windows 런처와 본 바이너리 사이의 계약은 10.4의 런처 ABI로 따로 관리한다.

### 8.4 재설치 (`launcher reinstall`)

- 새 바이너리를 먼저 받아 검증한 뒤에 기존 것을 교체한다. 교체나 설치가 실패하면 원래 것으로 되돌린다(실패했는데 바이너리가 없는 상태로 두지 않는다).
- 두 런처 모두 **설치 잠금 안에서** 현재 매니페스트 SHA의 `bin/v/<sha>`와 `bin/platform`(POSIX)만 `bin.old-*`로 옮긴다(`DATA/bin` 전체를 rename 하지 않는다). 순서: 스테이징 → 교체 → `version` 확인 → 실패 시 원복. 다른 버전의 `bin/v/<sha>`와 잠금·상태 파일은 그대로 둔다.
- POSIX: 옮긴 것은 `DATA/bin.old-<시각>/`에 둔다(실행 중인 프로세스는 옛 inode를 계속 쓴다) → 설치 → 재시작 안내.
- Windows: 현재 SHA 디렉터리의 `baton.exe`를 `DATA\bin\old\baton-<시각>.exe`로 rename-away(실행 중이어도 같은 볼륨 안 이름 바꾸기는 허용된다는 가정, **「M0 대기」(M0-6)**) → 설치 → 재시작 안내. rename이 실패하면 "다른 Claude Code 세션을 모두 닫은 뒤 다시 실행"을 안내한다. 런처 자신(ROOT의 저장소 파일)은 건드리지 않는다. 런처가 손상됐으면 `/plugin`에서 플러그인을 다시 설치한다.
- 설치·교체·실행 확인은 모두 설치 잠금 안에서 한다. 새 바이너리 실행 확인에 실패하면 원래 것으로 되돌린다. 다른 버전의 `bin/v/<sha>`는 보존한다(재설치는 현재 매니페스트 SHA만 다룬다).
- `bin.old-*`·`bin\old\*`는 다음 설치 때 최선 노력으로 지운다.

### 8.5 설치 절차 (두 런처 공통 순서)

1. 값 검증: `server_url`이 `https://`로 시작, `ca_sha256` `^[0-9a-f]{64}$`(앞뒤 ASCII 공백만 자르고 ASCII 소문자로 바꾼 뒤). `ca_sha256`이 없으면 "미설정" 실패.
2. 플랫폼 판정과 기록(POSIX만 `bin/platform`).
3. 잠금(8.3-3, `<pid> <epoch 초>` 형식과 낡음 판정 규칙). sh는 시간 판정을 파일 mtime이 아니라 잠금 안 epoch로 하고, pid 생존은 `ps -p`로 한다(접근 거부는 살아 있음). 못 얻으면 보유자가 끝나기를 예산 안에서 기다린 뒤 결과만 확인한다.
4. `ca.pem`이 없거나 해시가 `ca_sha256`과 다르면 `/dist/ca.pem`을 인증서 검증 없이 받아 지문 대조 후 rename.
5. 매니페스트의 현재 플랫폼 SHA로 `/dist/sha256/<sha>`를 설치한 CA로 핀해 받는다 → 같은 디렉터리 임시 파일 → SHA 검증 → 0755 → `bin/v/<sha>/`로 rename. **대상 파일이 이미 있으면 SHA를 다시 계산해 일치할 때만 건너뛰고, 불일치(손상·변조)면 다시 받아 교체한다**(보안 리뷰 #4). 이 재확인은 설치 절차(느린 경로) 안에서만 하고, 빠른 경로(8.1)는 매 훅마다 해시를 계산하지 않으므로 확인하지 않는다. 따라서 DATA는 **사용자 전용 위치**여야 하고(다른 사용자가 쓸 수 있는 공유 위치에 DATA를 두지 말 것), 빠른 경로의 신뢰는 이 전제에 기댄다. 의심되면 `launcher check`(해시 재계산)·`launcher reinstall`을 쓴다.
   - **replace 모드:** `hook session-start`가 실행 확인(8.1-5)에 실패한 바이너리를 만났을 때만 쓴다(sh는 `bootstrap.sh run session-start --replace`). 대상 파일의 SHA가 맞아도 "이미 있음"으로 건너뛰지 않고 `version`까지 통과해야 "있음"으로 본다. 즉 받은 바이트가 같은 SHA여도 다시 받는다(손상이 DATA 쪽에서 났을 때를 고치는 것이다).
   - Go 런처는 새로 받아 SHA를 검증한 **뒤에만** 옛 파일을 `bin/old/`로 rename-away하고 새것을 놓은 다음 `version`을 확인한다. 확인에 실패하면 새것을 지우고 옛 파일을 되돌린다(원인 `exec_failed`). sh는 바꿔 받은 뒤 `version`을 다시 확인해, 실패하면 원인 `broken`("설치한 본 바이너리가 실행되지 않음. 재설치 필요")을 기록하고 종료 1로 끝낸다(안내는 9.3, 같은 SHA를 다시 받아도 소용없는 경우, 예를 들면 다른 아키텍처의 파일).
6. 성공하면 `.bootstrap-error`·`.bootstrap-notice`를 지우고, 실패하면 원인 1줄을 `.bootstrap-error`에 쓴다.

---

## 9. POSIX: `libexec/baton`(sh 런처)와 `libexec/bootstrap.sh`

2판과 같다. 3판에서 줄인 것:
- 폴리글랏 훅이 없어졌으므로 `bootstrap.sh --hook` 모드와 Windows(`MINGW*`·`MSYS*`·`CYGWIN*`) 분기, Git Bash 미러 생성을 삭제한다. sh 런처·bootstrap.sh는 Linux·macOS 전용이다. Git Bash에서 sh 런처가 불릴 일은 없다(Windows exec form은 `.exe`로 풀림).
- `launcher check|reinstall|version`은 sh 런처가 `bootstrap.sh`에 넘긴다(Windows 런처와 같은 이름).

### 9.1 구성

- `libexec/baton`: 8.1 표, 6.3 스텁. 짧게 유지한다(빠른 경로가 매 훅 실행된다).
- `libexec/bootstrap.sh`: 8.5 설치 절차, `check`, `reinstall`. dash 호환.
- 입력: env `CLAUDE_PLUGIN_ROOT`, `BATON_DATA` > `CLAUDE_PLUGIN_DATA`, `BATON_SERVER` > `CLAUDE_PLUGIN_OPTION_SERVER_URL` > 내장 기본값, `BATON_CA_SHA256` > `CLAUDE_PLUGIN_OPTION_CA_SHA256`(명시한 `BATON_*`가 우선, 본 바이너리와 같은 순서). 인자 `--data --server --ca-sha256`가 덮어쓴다.

### 9.2 도구

- 플랫폼: `uname -s`(Linux, Darwin), `uname -m`(x86_64·amd64→amd64, arm64·aarch64→arm64). Darwin에서 `sysctl -n sysctl.proc_translated`=1이면 arm64.
- 해시: `sha256sum` → `shasum -a 256` → `openssl dgst -sha256 -r`.
- 내려받기(`bootstrap.sh`): curl(`-sS --tlsv1.2 --proto '=https' --noproxy '*' --connect-timeout 5 --max-time <호출별 상한> --max-filesize <상한> -o <임시 파일> -w '%{http_code}'`), 없으면 wget(`-q --no-proxy --max-redirect=0 -T <min(30, 호출별 상한)> -t 1 -O -`, `timeout`이 있으면 호출별 상한으로 감싸고 출력은 `head -c`로 크기 상한까지만 받는다). `-f`·`-L`·`--retry`를 쓰지 않는다: 상태 코드와 오류 본문(`not_found` 등)을 직접 읽고, 리다이렉트를 따라가지 않으며, 재시도는 curl·wget 옵션이 아니라 호출부가 남은 예산 안에서 한다. 크기 상한은 `ca.pem` 1MiB, 본 바이너리 64MiB(넘으면 받은 파일을 버린다). `ca.pem`은 `-k`/`--no-check-certificate`로 받되 지문 대조, 본 바이너리는 `--cacert`/`--ca-certificate`로 핀.
- 임시 파일: `mktemp`로 `bin/.tmp-XXXXXX`, 종료 시 정리.
- macOS: curl 다운로드에는 quarantine 속성이 붙지 않고, Go 링커가 darwin/arm64를 ad-hoc 서명한다(둘 다 합리적, 미실측).

### 9.3 출력 규칙 (두 런처 공통)

| 상황 | 종료 | stdout | 재안내 |
|---|---|---|---|
| 할 일 없음·설치 성공 후 본 바이너리 실행 | 본 바이너리의 것 | 본 바이너리의 것 | — |
| `hook session-start`에서 설치 실패(설정 미입력, 서버 불통, 404, 지문 불일치, TLS 실패, 도구 없음, OS 미지원) | **0** | 24시간에 한 번만 `systemMessage` JSON 1줄("baton: 원인. /baton:doctor"). 판정: sh는 `.bootstrap-notice` 안의 epoch(첫 줄)가 24시간 안이면 건너뛰고, Go 런처는 `.bootstrap-notice` 파일 mtime이 24시간 안이면 건너뛴다. 원인은 `.bootstrap-error`에 1줄 | 24시간 1회, 그 사이는 조용히 재시도. 설치 잠금 대기 시간초과(`lock_timeout`, sh·Windows 모두)는 실패가 아니라 다른 설치가 진행 중이라는 뜻이라 안내하지 않고 24시간 억제도 걸지 않는다 |
| `hook session-start`에서 본 바이너리 파일은 있으나 `version` 확인 실패(깨짐) → replace 설치도 실패하거나, 바꾼 뒤에도 실행되지 않음 | **0** | 위 행과 같은 `systemMessage` 1줄, 같은 24시간 1회 규칙. 깨진 본 바이너리는 실행하지 않으므로 stdout 문서는 이 안내 하나뿐이다. sh의 원인은 `broken`("설치한 본 바이너리가 실행되지 않음. 재설치 필요")이고 24시간 안에 이미 안내했으면 조용히 끝내고 그 시각을 그대로 되돌려 두며, 아니면 안내한다(replace 설치 성공이 `.bootstrap-notice`를 지우므로 미리 읽어 두었다가 되돌린다). Go 런처는 replace 설치가 낸 오류(`exec_failed` 등)를 그대로 안내한다 | 24시간 1회 |

- **`hook session-start` 의 설치 실패 쿨다운(L4/sh-L4)**: 같은 설정(`server_url`·`ca_sha256` 정규화 값)으로 직전 설치가 5분 안에 실패했으면 네트워크를 쓰지 않고 그 원인으로만 안내한다(24시간 1회 규칙은 그대로). 서버가 죽었을 때 세션을 열 때마다 시간 초과(최대 18초)를 되풀이하지 않게 하려는 것이다. 설정을 고치면 키가 달라져 바로 다시 시도한다. 키는 `.bootstrap-error` 에 `<server>|<ca_sha256>` 로 기록한다(sh 는 4번째 줄, Go 는 2번째 줄). `launcher check`·`reinstall` 은 쿨다운을 무시한다. 서버가 되살아난 뒤 같은 설정으로 5분 안에 열면 `/baton:doctor`(reinstall)가 필요하다.
- **Windows Ctrl-C(L4)**: Go 런처는 자식이 도는 동안 Ctrl-C 를 받아 무시한다(같은 콘솔의 자식이 직접 받아 콘솔 모드를 되돌린다).
- `hook wait`의 설치 실패 쿨다운(직전 실패 후 5분. `bridge`는 30초)도 같다: sh는 `.bootstrap-error` 둘째 줄의 epoch, Go 런처는 `.bootstrap-error` 파일 mtime으로 판정한다. `lock_timeout`은 두 파일 모두 남기지 않는다.
- 런처 자체 오류는 `hook *` 경로에서 exit 0 + stderr 1줄, 그 밖 경로는 exit 1(8.1). 런처 자신은 훅 경로에서 종료 코드 1·2를 쓰지 않는다(`hook wait`의 `WakeHint` 깨우기 2만 예외이고, 본 바이너리의 그 밖의 rc≠0은 stderr 1줄 + 0으로 바꾼다. 8.1). 0·2 외 종료는 매 세션 "(훅 이름) hook error … Failed with non-blocking status code" 안내가 된다 [문서: hooks Exit code output].
- stdout은 ASCII만 쓴다. 한국어 문구는 유니코드 이스케이프(역슬래시 u + hex 4자리)로 미리 바꾼 상수로 둔다(해석 불가 JSON은 실패로 계산된다 [같은 문서]).
- 실패 원인 문구(요지): "server_url·ca_sha256 미설정 → /plugin 설정 후 재시작", "서버가 준 ca.pem 지문이 설정값과 다름(받은 값 앞 12자) → 중간자 가능, 진행 안 함, 관리자에게 확인", "받은 바이너리 SHA 불일치 → 설치 안 함", "서버에 이 버전 바이너리 없음(404) → 관리자가 dist를 올렸는지 확인", "TLS 검증 실패 → 시계, server_url 호스트명이 인증서 SAN에 있는지", "curl·wget 없음"(POSIX만), "지원하지 않는 OS·아키텍처".

---

## 10. Windows 런처 `libexec/baton.exe` (U-11)

### 10.1 결정: 런처가 다운로드까지 한다 (약 7.0MB)

런처가 핀 TLS 다운로드를 직접 하면 Windows에서 PowerShell·폴리글랏 훅·`bootstrap.ps1`·`curl.exe`가 **모두 필요 없어진다.** 실행과 스텁만 하는 런처(약 1.8MB)로는 누가 본 바이너리를 받느냐가 남고, 그 답은 2판의 PowerShell 부트스트랩(매 세션 셸 형식 훅)밖에 없다.

[크기 실측] 개발 서버의 Go 1.27.4, `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 -trimpath -ldflags=-s`. 모두 매니페스트 읽기 + 본 바이너리 실행(`os/exec`, 핸들 상속, 종료 코드 전달) + Job Object(kernel32 직접 호출)를 포함한다.

| 변형 | 추가 구성 | 크기(바이트) | MiB |
|---|---|---|---|
| A2 | 스텁을 문자열 탐색으로(`encoding/json` 없음), 네트워크 없음 | 1,847,296 | 1.76 |
| A | 스텁을 `encoding/json`으로, 네트워크 없음 | 2,970,112 | 2.83 |
| C | A2 + `crypto/tls`·`crypto/x509` 직접 + 손으로 쓴 HTTP/1.1 GET | 5,028,352 | 4.80 |
| B3 | A2 + `net/http` 핀 다운로드 | 6,209,536 | 5.92 |
| **B (채택)** | A + `net/http` 핀 다운로드 | **6,986,752** | **6.66** |
| 참고 | 본 바이너리(Windows) | 약 12MB | PLAN.md:647 |

- `-ldflags=-s`와 `-s -w`의 결과가 같았다(이 Go에서는 `-s`가 DWARF도 뺀다). 재현성 플래그(`-buildid=`)를 더하면 6,987,264바이트.
- **B를 고른 이유:** 스텁의 JSON 정확성(약 0.8MB)과 표준 HTTP 클라이언트(C 대비 약 1.2MB)를 크기보다 우선한다. 스텁 핸드셰이크가 틀리면 실패 캐시를 피한다는 목적 자체가 깨지고, 손으로 쓴 HTTP 파서는 드물게 다시 빌드하는 보안 경로에 두기에 유지 비용이 크다(C의 파싱 오류는 SHA 검증에서 막히므로 안전하긴 하다).
- **탈락:** A2 + PowerShell 부트스트랩(2판 Windows 경로가 그대로 남는다: 매 세션 PowerShell 기동, 폴리글랏, GPO, Schannel 핀 3단계, 관련 M0 4건). 본 바이너리 전체를 저장소에 넣기(약 12MB가 릴리스마다 이력에 쌓이고 U-1과 정면 충돌).
- **포기하는 것:** 공개 저장소 이력에 런처 개정마다 약 7MB가 쌓인다. 네트워크·TLS 코드가 SHA 고정 체계 밖(저장소 신뢰만)의 바이너리에 들어간다. Go의 `crypto/tls`·`net/http` 보안 수정이 런처 재빌드 사유가 될 수 있다(10.4).

### 10.2 동작

- 8.1 표와 8.5 설치 절차를 그대로 따르고, 6.3 스텁, 7.6 프로세스 구조(Job Object, `BATON_PARENT_PID`, 핸들 상속, 종료 코드 전달)를 구현한다.
- 입력: env `CLAUDE_PLUGIN_ROOT`(없으면 자기 실행 파일 위치의 상위), `BATON_DATA` > `CLAUDE_PLUGIN_DATA`, `BATON_SERVER` > `CLAUDE_PLUGIN_OPTION_SERVER_URL` > 내장 기본값, `BATON_CA_SHA256` > `CLAUDE_PLUGIN_OPTION_CA_SHA256`(명시한 `BATON_*`가 우선). `launcher check|reinstall`은 `--data --server --ca-sha256` 인자를 받는다.
- 잠금은 8.3-3의 디렉터리 잠금(`os.Mkdir`). pid 생존 확인은 `OpenProcess`(kernel32)이고 접근 거부는 살아 있음으로 본다. Windows의 `lock_timeout`은 사용자 안내를 내지 않는다(안내도 24시간 억제도 없음).
- 출력 규칙은 9.3. 런처는 셸을 띄우지 않는다.

### 10.3 핀 TLS

- `crypto/tls` `RootCAs` = `DATA/ca.pem`만 담은 풀, `ServerName` = URL 호스트(IP면 IP SAN 검증), **`MinVersion` TLS 1.3**(본 바이너리 API 클라이언트 internal/client/client.go:54와 같다. 서버도 Go라 1.3이 된다), `Proxy` 없음, 응답 64MiB 제한, 시간 상한 120초.
- `ca.pem`은 `InsecureSkipVerify`로 받되 받은 바이트의 SHA-256을 `ca_sha256`과 대조한다(POSIX의 `-k`와 같은 방식).
- Windows 인증서 저장소·Schannel·폐기 확인을 쓰지 않으므로 2판의 `--ssl-no-revoke`, 콜백 핀, U-9의 "SHA만" 대체 경로가 모두 없다.

### 10.4 런처 ABI와 버전 (C-c)

- **런처는 본 바이너리와 따로 버전을 매긴다.** 상수 `launcherVersion`(예: `L4`)과 정수 `LAUNCHER_ABI`(현재 1). `launcher version`이 둘을 출력하고, 자식 env `BATON_LAUNCHER_ABI`로 본 바이너리에 알린다(doctor·whoami 표시). 런처 동작이 바뀌면(bridge 설치 대기 예산·쿨다운, probe 재시도) 버전만 올리고(Go `L4`, sh `sh-L4`) ABI 는 그대로 1이다.
- **LAUNCHER_ABI 1이 묶는 것:**
  1. argv를 그대로 넘긴다. stdio 핸들을 그대로 상속한다. hook 은 자식 rc≠0 을 정규화한다(pretool 은 무바이너리 가드, prompt 는 무바이너리 prompt, wait 는 rc 2 이면서 stderr 에 `WakeHint` 가 있을 때만 2, 나머지는 stderr 1줄 + 종료 0). `bridge` 등 비hook 하위 명령만 자식(exec) 종료 코드를 그대로 돌려준다.
  2. 자식 env에 더하는 것은 `BATON_LAUNCHED=1`, `BATON_LAUNCHER_ABI=1`, (`hook session-start` 진입 때 바이너리가 없었고 그 뒤 실행하게 되면) `BATON_JUST_INSTALLED=1`, (Go 런처는 모든 자식, sh 런처는 `hook wait`·`hook session-start`·`hook session-end`에서만) `BATON_PARENT_PID`, (sh 런처가 `hook wait`에서만) `BATON_LAUNCHER_PID`뿐이다. POSIX sh 런처도 앞의 둘을 설정한다.
  3. 읽는 입력은 10.2의 env와 8.3 공유 계약(매니페스트 v1, DATA 배치, 잠금, URL, `ca.pem`)뿐이다.
  4. 8.1 하위 명령 표와 6.3 스텁 계약.
- 본 바이너리는 `BATON_LAUNCHER_ABI`가 없거나(런처를 거치지 않은 직접 실행·개발) 1 이상이면 정상 동작해야 한다. 런처에 새 env를 요구하는 본 바이너리 변경은 금지하고, 필요하면 ABI를 올린 새 런처와 함께 낸다.
- **런처를 다시 빌드하는 경우만:** ABI 변경, 8.3 공유 계약 변경(새 경로), 런처 버그, Go `crypto/tls`·`net/http`·`os/exec`의 보안 수정 중 런처의 클라이언트 경로(프록시 없음, 핀 CA, 단일 서버)에 실제로 해당하는 것. 그 밖의 Go 버전 갱신·본 바이너리 변경으로는 다시 빌드하지 않는다.
- **최소 기능 원칙:** 런처는 `internal/*` 패키지를 import하지 않는다(본 바이너리 코드 변경이 런처 재빌드로 번지지 않게). 표준 라이브러리만 쓴다. 이를 테스트로 고정한다(`go list -deps ./cmd/baton-launcher`에 저장소 모듈 경로가 없을 것).

### 10.5 빌드·재현성

- 소스: `cmd/baton-launcher/`(신규, `//go:build windows` 파일과 플랫폼 무관 파일로 나눠 Linux에서 단위 테스트 가능하게).
- 스크립트: `scripts/build-launcher.sh`(신규). `GO`는 환경변수로만 받는다(개인 경로 기본값을 두지 않는다). `cmd/baton-launcher/GOVERSION` 파일에 적은 Go 버전과 `go version`이 다르면 거부한다.
- 플래그: `CGO_ENABLED=0 GOOS=windows GOARCH=amd64`, `-trimpath -buildvcs=false`, ldflags `-s -buildid= -X main.launcherVersion=<L>`.
- [크기 실측] 같은 소스를 다른 디렉터리·별도 `GOCACHE`에서 위 플래그(버전 주입 제외)로 두 번 빌드해 SHA-256이 같았다(`a8409d4f…`). 다른 머신·OS에서의 재현성은 「M0 대기」(M0-17).
- 기록: 빌드 결과를 `plugin/baton/libexec/baton.exe`에 쓰고, SHA-256을 `scripts/launcher.sha256`(런처 재현 빌드 대조용, 1줄 `<hex>  plugin/baton/libexec/baton.exe`)에 쓴다.
- 확인: `scripts/build-launcher.sh --verify`가 다시 빌드해 커밋된 exe·기록과 바이트 단위로 대조한다. 런처를 바꾸는 PR은 런처만 담은 별도 PR로 하고, 작성자 외 한 명이 `--verify` 결과를 PR에 남긴다.

### 10.6 저장소 반입 규칙

- **`.gitignore`:** 13행 `/plugin/baton/libexec/baton.exe`를 삭제하고, 16행 `*.exe` 바로 아래에 `!/plugin/baton/libexec/baton.exe`를 둔다. `*.exe`는 파일 패턴이고 상위 디렉터리를 제외하지 않으므로 부정 규칙이 동작한다. `git check-ignore -v`로 이 한 파일만 추적되고 다른 `.exe`는 여전히 무시되는지 시험한다.
- **`.gitattributes`(신규):** `plugin/baton/libexec/baton.exe binary`(diff·병합·줄끝 변환 방지).
- **`build-dist.sh`:** 17행의 `baton.exe` 복사를 삭제한다(본 바이너리를 런처 자리에 덮어쓰면 안 된다). 본 바이너리 출력은 `dist/<ver>/`(11.2).
- **공개 전 검사(`check-public.sh`, 12.1):** 실행 파일 거부 규칙의 예외는 경로 `plugin/baton/libexec/baton.exe` 하나이고, 그 파일의 SHA-256이 `scripts/launcher.sha256`과 같을 때만 허용한다. 다른 경로의 PE·ELF·Mach-O, 같은 경로라도 SHA가 다르면 거부한다.
- 크기: 약 7MB는 GitHub 경고 기준(50MB) 아래라 LFS가 필요 없다. 플러그인 설치 크기도 그만큼 는다(Linux·macOS 사용자도 받는다).

---

## 11. 매니페스트·빌드·릴리스

### 11.1 매니페스트 v1 (`plugin/baton/dist.sha256`)

- 본 바이너리 5개의 기대 SHA다. Windows 런처의 SHA는 여기 넣지 않는다(런처는 저장소 파일 자체라 따로 기록, 10.5).
- `.gitignore:12`(`/plugin/baton/dist/`) 밖이라 커밋된다.
- GNU sha256sum 출력과 같은 형식, LF, 이름순 5줄, 주석 없음(sha256sum 검사 모드 호환):

```
<64hex>  baton-darwin-amd64
<64hex>  baton-darwin-arm64
<64hex>  baton-linux-amd64
<64hex>  baton-linux-arm64
<64hex>  baton-windows-amd64.exe
```

- 파서(sh 런처, Go 런처, 본 바이너리): 줄마다 소문자 hex 64자, 공백, 공백 또는 별표, 허용 이름 5개 중 하나만 받는다. CR은 줄 끝에 정확히 한 개만 허용(두 개 이상은 거부), NUL이 있으면 거부(**예외: sh 빠른 경로.** 셸 `read`가 NUL을 버리고 fork 0 설계라 NUL을 따로 검사할 수 없다. 설치·`launcher check` 경로의 sh와 Go 런처·본 바이너리는 거부한다. 수용한 한계), 공백·탭만 있는 줄은 형식 오류로 거부(길이 0인 줄만 건너뜀), 이름 중복 거부. 유효 줄이 하나도 없는 매니페스트는 GC 판단에 쓰지 않는다(삭제 생략). 네 구현(sh, Windows 런처, 본 바이너리 fetch)이 같은 규칙이다(위 sh 빠른 경로 예외 제외). 형식은 8.3-4로 동결.

### 11.2 `scripts/build-dist.sh` (C-a, C-b)

- PC용 본 바이너리 버전의 단일 출처는 `plugin.json` `version`(sed로 읽는다, jq 미사용). 서버 바이너리(`build-server.sh`)의 버전은 `internal/console/static/releases.json` 맨 앞 항목이고 `plugin.json` 이상이어야 한다.
- 빌드 env 고정: `CGO_ENABLED=0 GOAMD64=v1 GOARM64=v8.0 GOFLAGS= GOWORK=off`(호출자 환경의 값이 해시를 바꾸지 못하게 한다). 빌드 플래그: `-trimpath`, `-buildvcs=false`, ldflags `-s -X main.version=<ver>`. 커밋 해시는 임베드하지 않는다(C-a).
- 출력: `dist/<ver>/`(저장소 루트, `.gitignore:10`). build-dist.sh:6의 `plugin/baton/dist`를 대체한다.
- 매니페스트 생성 후 `dist/<ver>/`에서 sha256sum 검사 모드로 자체 확인한다.
- build-dist.sh:17의 `baton.exe` 복사를 삭제한다(10.6).
- 더러운 트리: 기본은 허용(개발 검증용). `RELEASE=1`이면 작업 트리에 변경이 있거나 현재 브랜치가 `main`이 아니면 거부한다(C-b).
- **릴리스 빌드는 squash 머지 후 `main`에서만 `RELEASE=1`로 한다(C-a).** 재현성은 같은 Go 버전·같은 커밋·같은 플래그로 보장하고, 릴리스 때 두 번째 사람이 다시 빌드해 해시를 대조한다.
- `GO`: 기본은 PATH 의 `go`이고 `GO=<경로>`로 지정한다(특정 사용자 홈 경로를 기본값으로 두지 않는다). 버전이 루트 `GOVERSION`과 다르면 실패한다. 모드: 인자 없음(빌드만, `--out DIR` 또는 `dist/<ver>/`에 매니페스트 생성, 커밋된 `plugin/baton/dist.sha256`은 덮어쓰지 않고 차이만 표시), `--verify`(임시 폴더에 빌드해 커밋된 매니페스트와 비교, OK/FAIL), `--update`(커밋된 매니페스트 덮어쓰기, 릴리스 때만). 서버 업로드는 하지 않는다.
- Windows 런처는 이 스크립트가 아니라 `scripts/build-launcher.sh`가 빌드한다(10.5). 릴리스마다 다시 빌드하지 않는다.

### 11.3 릴리스 순서 (★ = 외부 쓰기, 관리자가 직접)

1. `main`에서 `RELEASE=1`로 build-dist.sh 실행.
2. ★ 서버 `~/baton/dist/<ver>/`에 업로드. 옛 버전은 지우지 않는다.
3. 사설 CA를 신뢰 루트로 5개 해시 각각 `/dist/sha256/<hex>` 수령 확인.
4. `dist.sha256`과 `plugin.json` 버전 커밋(PR → squash 머지). 런처를 바꾸는 경우는 그보다 먼저 런처 전용 PR(10.5).
5. `scripts/check-public.sh`로 공개 전 검사(12.1).
6. ★ 공개 저장소 push.

업로드가 push보다 먼저여야 한다(반대면 사용자가 404를 받는다). 사용자는 `/plugin marketplace update` → `/plugin update`로 수동 갱신한다.

---

## 12. 공개 저장소 내보내기와 보호

### 12.1 `scripts/check-public.sh` (공개 전 검사)

3판 설계 당시에는 `plugin/baton`만 별도 공개 저장소로 내보내는 `scripts/export-plugin.sh`를 뒀다. 지금은 **저장소 전체를 한 곳에 공개**하므로, 공개(push) 전에 `scripts/check-public.sh`로 같은 종류의 거부 검사를 한다. 아래 목록은 export-plugin.sh의 검사 항목을 이어받은 것이다. 스크립트의 실제 동작·예외는 `scripts/check-public.sh` 머리말 주석이 기준이며, 거기에는 아래에 더해 개인 메일 주소·개인 홈 경로(`/home/<사용자>`, `C:\Users\<사용자>` 등)·심볼릭 링크·알 수 없는 바이너리 거부와 환경변수 `BATON_EXPORT_DENYLIST`(거부 목록 위치), `CHECK_PUBLIC_REQUIRE_CLEAN=1`(공개 직전 미커밋 변경 거부)이 있다. 실명·아이디 같은 개인 식별자도 거부 목록에 한 줄씩 적으면 걸린다.

- 추적 파일(`git ls-files`)만 검사해 작업 트리의 미추적·무시 파일이 섞이지 않게 한다. 파일 목록은 NUL 구분으로 다루고 제어문자가 든 경로는 거부한다. gitlink(서브모듈)가 있으면 거부한다. `scripts/launcher.sha256`은 작업 트리가 아니라 HEAD의 것을 쓴다. 거부 목록 파일이 없거나 읽을 수 없으면 호스트명 검사를 건너뛰지 않고 실패한다(필수). 거부 목록은 UTF-8(BOM은 제거)이어야 하고 NUL이나 비UTF-8이 있으면 실패한다. 이름 끝이 공백·점인 경로는 거부한다(Windows가 끝 공백·점을 지워 다른 파일이 된다). 고정 런처(`libexec/baton.exe`) 외의 파일은 비UTF-8 바이트·제어 문자가 있으면 거부한다.
- 거부 검사: ELF·PE·Mach-O 매직, `*.pem`·`*.key`·`*.exe`, `btk_` 토큰 패턴, RFC1918 IP, 저장소 밖 거부 목록(조직별 호스트명·도메인·개인 식별자)의 항목, `BEGIN … PRIVATE KEY`·`BEGIN … SECRET KEY` 키 레이블(RSA·EC·OPENSSH·ENCRYPTED·PGP PRIVATE/SECRET·SSH2 등)과 PuTTY 개인키 파일. **범위 밖:** 소문자 `begin` 헤더, base64로 감싼 비밀, 암호화 컨테이너(검사하지 못한다). 거부 목록은 줄 끝 CR·앞뒤 공백을 정리해 읽고 유효 항목이 0개면 실패한다. **예외 1건:** `plugin/baton/libexec/baton.exe`이고 SHA-256이 `scripts/launcher.sha256`과 같을 때(10.6).
- 검사 스크립트는 push하지 않는다.
- **공개 저장소 운영 수칙:** (1) 커밋 이메일은 GitHub noreply 주소를 쓴다(개인·조직 메일 노출 방지). (2) 거부 목록에는 조직 도메인·내부 호스트명을 반드시 넣는다(필수). (3) 런처 exe도 문자열 검사를 거친다: 고정 런처는 구조 검사(매직·SHA) 외에 내용을 눈으로 볼 수 없으므로, 바이트에서 뽑은 문자열(`strings` 상당)에 거부 목록 항목·RFC1918 IP·`btk_`·개인 경로(빌드 경로 `-trimpath` 확인)가 없는지 검사한다.
- 3판 설계는 소스 저장소를 비공개로 두려 했다(내부 호스트명·개인 경로가 섞여 있었기 때문). 공개 결정 후에는 그 식별 정보를 문서·스크립트에서 제거하고 위 검사로 재발을 막는다.

### 12.2 저장소 보호 (U-8, 사용자가 설정)

- GitHub 계정 2FA·패스키.
- main ruleset: PR 필수, 서명 커밋 필수, force-push 금지.
- 저장소 이름 변경·삭제 금지(이름 재등록 공격 방지).
- 팀 안내: 업데이트 전 `~/.claude/plugins/marketplaces/<name>`에서 diff를 읽는다. 런처 exe가 바뀐 업데이트는 diff로 읽을 수 없으므로, 릴리스 노트에 `launcherVersion`과 SHA를 적고 사용자가 `launcher version`으로 대조할 수 있게 한다.
- PLAN 8·10절과 설치 안내에 위를 적는다.

---

## 13. 위험

| # | 위험 | 대응·잔여 |
|---|---|---|
| R1 | **공개 저장소 탈취 = 업데이트한 전원의 원격 코드 실행.** 공격자가 런처(sh 또는 **exe**)·`hooks.json`을 바꾸면 SHA 기대값이 같은 저장소에 있어 SHA 고정은 무력하고, 훅 env의 토큰도 유출된다. 런처 exe는 diff로 검토할 수 없어 바꿔치기를 눈으로 잡기 어렵다 | 서드파티 마켓플레이스 자동 업데이트 기본 꺼짐 + version 고정으로 수동 갱신이 필요하다 [문서: https://code.claude.com/docs/en/plugins/loading]. 12.2절 보호, 런처 재현 빌드와 `launcher version` 대조(10.5, 12.2). 서명(minisign·ssh-sig)은 저장소를 쥔 공격자가 검증 코드를 우회하므로 이득이 없어 탈락. 근본 대안(사내 git)은 U-2로 범위 밖 |
| R2 | SHA 고정의 한계: 빌드 시점 오염 툴체인은 오염된 해시를 고정한다(런처도 같다) | 재현 빌드와 두 번째 사람 재빌드 대조(11.2, 10.5). 막는 것: 빌드서버·dist 변조, LAN 중간자 |
| R3 | 버전 간 공유 계약(8.3)·런처 ABI(10.4)를 제자리에서 바꾸면 공존하는 옛 버전 세션이 깨진다 | 동결 + 새 경로·ABI 증가로만 변경 |
| R4 | Windows 실행 차단(AppLocker·WDAC, Defender 오탐 격리, PLAN U14). 서명 없는 약 7MB 네트워크 기능 exe가 플러그인 캐시에 놓인다 | 차단되면 훅·MCP가 실패한다(6.4). doctor 문구. 정책 차단은 해소 불가로 안내. Defender 반응은 「M0 대기」(M0-16) |
| R5 | Windows에서 확장자 없는 `${CLAUDE_PLUGIN_ROOT}/libexec/baton`이 `baton.exe`로 풀린다는 가정 | Git Bash 있는 PC에서는 확인(PLAN.md:418). **Git Bash 없을 때 「M0 대기」(M0-5).** 실패하면 Windows 진입 경로 전체를 재검토한다 |
| R6 | 런처 exe 개정이 잦아져 이력이 커지고 매번 검토 부담이 생긴다 | 10.4 재빌드 사유 제한, 최소 기능 |
| R7 | 인증 없는 `/dist` | 공개물만 낸다. 동시 실행 상한. 0.0.0.0 바인드 시 LAN 누구나 받을 수 있음을 수용 |
| R8 | Windows 중간 프로세스(런처)가 stdio·종료 코드·부모 감시를 깨뜨림 | 7.6 설계, 「M0 대기」(M0-15) |
| R9 | 스텁 MCP가 Claude Code 협상(`server/discover` 탐침)과 맞지 않아 연결 실패로 분류됨 | 「M0 대기」(M0-10). 실패하면 첫 설치 세션의 MCP가 실패 캐시에 들어간다 → 안내를 "재시작 + `/mcp` 재연결"로 바꾼다 |

### 13.1 보안 리뷰의 수용된 위험

- **프로젝트 settings의 `env`로 `BATON_*`를 주입하면 `server_url`·`ca_sha256`을 바꿀 수 있다.** 런처·본 바이너리가 `BATON_*` 환경변수를 userConfig보다 우선해 읽기 때문이다. 신뢰된 프로젝트 설정은 이미 임의 훅을 실행할 수 있으므로 새로운 공격면은 **훅이 정책으로 막힌 환경**에 한정된다(그 환경에서 env 주입이 통하는지는 미실측). 수용한다.
- **sh 런처의 `curl --cacert`는 빌드에 따라 시스템 CA도 신뢰할 수 있다.** 그래도 받는 것은 바이너리(SHA-256으로 검증)와 CA(지문으로 검증)뿐이고 토큰을 보내지 않으므로, 이 경로는 보안 경계가 아니다. 토큰은 본 바이너리의 핀 TLS로만 나간다.
- **공개 저장소 계정 탈취는 공급망 위험이다**(R1). 2FA·ruleset(12.2)과 운영 수칙(12.1)으로 낮출 뿐 없애지 못한다. 수용한다.
- **빠른 경로는 설치된 바이너리의 해시를 다시 확인하지 않는다**(8.5). DATA는 사용자 전용 위치라는 전제이며, 공유 가능한 위치에 두지 않는다.

**되돌리기 어렵거나 외부 영향이 있는 것:** `ca_sha256` 정의(정규 PEM 바이트 SHA — 바꾸면 전원 재입력), 필수 userConfig 추가(`ca_sha256`, `token` — 기존 설치의 재입력 요구 여부 미확인), **공개 저장소에 들어간 런처 exe(이력에서 지울 수 없다)**, 공개 저장소 생성·push, 서버 dist 업로드, 8.3 공유 계약, LAUNCHER_ABI 1.

---

## 14. 구현 단계와 파일 소유

### 0단계: 계약 (먼저, 1인)

`docs/API.md`에 옮긴다: `/dist` 경로·응답·오류 코드(3.1), `ca_sha256` 정의, DATA 배치(5.1, `.used`·`.bootstrap-*`·`old/`는 구현 세부), `whoami` 확장 필드(4.4-4), 매니페스트 v1(11.1), env 이름(`BATON_CA_SHA256`, `BATON_JUST_INSTALLED`, `BATON_LAUNCHED`, `BATON_PARENT_PID`, `BATON_LAUNCHER_ABI`), 런처 하위 명령 표(8.1), 설치 절차(8.5), 스텁 MCP 계약(6.3), 버전 간 공유 계약(8.3), LAUNCHER_ABI 1(10.4), 출력 규칙(9.3). `docs/API.md`의 "클라이언트 동작 > 플러그인" 절도 갱신한다. **소유: 0단계 담당. 이후 API.md 변경은 DIST.md와 함께 검토한다.**

### 1단계: 병렬 묶음

| 묶음 | 대상 파일 | 비고 |
|---|---|---|
| **A 서버** | `internal/server/dist.go`(신규), `internal/server/dist_test.go`(신규), `internal/server/server.go`(`Config.DistDir`·`CAPEM` 필드, `Handler()` 경로 2개), `internal/pki/pki.go`(`Fingerprint(pemBytes) (canonical []byte, hex string, err error)`), `internal/pki/pki_test.go` | `cmd/baton/main.go`는 건드리지 않는다. 필요한 시그니처를 0단계 계약대로 제공하고 B에게 넘긴다 |
| **B 본 바이너리(Go)** | `internal/client/config.go`·`client.go`(4.2), `internal/fetch/`(신규: SHA 지정 다운로드·검증·rename, 디렉터리 잠금 8.3-3 — 선반입·CA 재수령용), `internal/hook/`(session-start 7.4, wait 선반입 8.2, `parent_windows.go`의 `BATON_PARENT_PID` 우선), `internal/bridge/bridge.go`(`whoami`), **`cmd/baton/main.go`(유일 소유자)** | main.go 순서(C-e): ① `version` 하위 명령과 `var version` ② A 산출물 머지 후 serve `--dist-dir`·CA 로드·지문 로그, `ca fingerprint` |
| **C POSIX 스크립트** | `plugin/baton/libexec/baton`(재작성: 8.1 표 + 6.3 스텁), `plugin/baton/libexec/bootstrap.sh`(신규: 8.5, `check`, `reinstall`), `scripts/build-dist.sh`, `scripts/export-plugin.sh`(신규. 공개 단일 저장소 전환 후 `scripts/check-public.sh`로 대체), 픽스처(`scripts/testdata/` 등) | — |
| **D Windows 런처** | `cmd/baton-launcher/`(신규, `GOVERSION` 포함), `scripts/build-launcher.sh`(신규), `scripts/launcher.sha256`(신규), 빌드 산출물 `plugin/baton/libexec/baton.exe` | 표준 라이브러리만, `internal/*` import 금지(10.4). 다운로드 코드는 B의 `internal/fetch`와 같은 계약을 따로 구현한다(공유하지 않는 것이 의도). C와 같은 8.1 표·6.3 스텁을 시험 픽스처로 공유한다 |

공유 파일 소유자: `cmd/baton/main.go` = B. `docs/API.md` = 0단계 담당. `internal/hook/*` = B. `plugin/baton/libexec/baton`·`bootstrap.sh` = C. `plugin/baton/libexec/baton.exe`·`cmd/baton-launcher/` = D. `plugin/baton/`의 설정 파일(hooks.json·.mcp.json·plugin.json·SKILL.md·dist.sha256), `.gitignore`, `.gitattributes` = 2단계. `PLAN.md` = 설계 담당(이 문서 요약과 링크만 반영: 4절 194·196행, 5.1 211·213행, 5.10 420-422행, 5.12 455-466행·U29·U32 해소, 7절 571행, 8.1·8.2, 10절, 11절 U13·U16·U29, U-2 예외 U-11).

### 2단계: 플러그인 배선 (1단계 C·D 경로 확정 후, 1인)

`plugin/baton/hooks/hooks.json`, `plugin/baton/.mcp.json`, `plugin/baton/.claude-plugin/plugin.json`(7절), `plugin/baton/skills/doctor/SKILL.md`(4.4), `plugin/baton/dist.sha256`(build-dist.sh 생성물 커밋), `.gitignore`(13행 삭제, 16행 아래 부정 규칙, 10.6), `.gitattributes`(신규).

### 3단계: 검증

15.1·15.2절. 로컬 E2E와 실제 두 세션 시험 재실행(알림 보류·메시지 턴 가드·답장·크래시 후 resume).

### 4단계: Windows 실측 (사용자 확인 후)

15.3절. PC 접근과 PC 쪽 쓰기는 실행 직전 사용자 확인 후에만 한다.

---

## 15. 검증

### 15.1 단위 테스트

- **서버(A):** `/dist/sha256`에 대문자·63/65자·`..`·`%2e%2e`·`%2f` → 404. 본문 바이트와 해시 일치, HEAD·Range. 디렉터리 밖을 가리키는 심볼릭 링크 미색인. 인덱스 후 파일 교체 → 재스캔. IP당 3번째 동시 요청 429. `ca.pem` 정규화 바이트와 `pki.Fingerprint` 일치, 없으면 404. `--dist-dir` 비면 404 `dist_disabled`. 잘못된 토큰을 붙여도 200이고 `auth.fail` 감사 0건.
- **본 바이너리(B):** 서버 주소 우선순위(옵션 env 없음 → 기본값). CA 지문 불일치 오류와 재수령. `fetch`: SHA 불일치 시 잔여 없음, 동시 설치 → httptest 요청 1회, 낡은 잠금 회수. 선반입: 형제 ROOT 2개 중 없는 SHA만 받는지. `BATON_PARENT_PID` 우선. `hook wait`가 어떤 경로에서도 스스로 2로 끝나지 않는지. `GOOS=windows` vet·빌드.
- **런처 공통 픽스처(C·D):** 8.1 표의 하위 명령별 동작, 6.3 스텁 대화(숫자·문자열 id, `params` 안의 `id` 키, `server/discover` → `-32601`, 알림 무응답, EOF exit 0, 출력 ASCII), 설치 실패 시 9.3 출력. 같은 픽스처를 sh 런처와 Go 런처(Linux에서 플랫폼 무관 부분, Windows 빌드는 vet)에 모두 돌린다.
- **sh 런처(C):** shellcheck, dash·`bash --posix`·busybox sh·macOS `/bin/sh`. 빠른 경로 fork 0회(시스템 호출 추적으로 새 프로그램 실행이 최종 바이너리 1회뿐인지). PATH 심으로 curl을 숨겨 wget 경로, sha256sum을 숨겨 shasum·openssl 경로.
- **Go 런처(D):** `go list -deps`에 저장소 내부 패키지 없음. 종료 코드 전달(0·1·2), 자식 env 목록이 10.4-2와 정확히 같음. `build-launcher.sh --verify` 통과.
- **반입 규칙:** `git check-ignore -v`로 `plugin/baton/libexec/baton.exe`만 추적, 다른 `.exe` 무시. 공개 전 검사 스크립트(`check-public.sh`, 3판 당시 이름은 `export-plugin.sh`)에 `ca.pem`·ELF·다른 경로 PE·SHA가 다른 런처·`btk_` 토큰·`10.x` IP 심은 픽스처 → 거부, 정상 런처 → 통과. `build-dist.sh`: 더러운 트리 기본 통과, `RELEASE=1`이면 거부, `libexec/baton.exe`를 건드리지 않음.

### 15.2 로컬 E2E (127.0.0.1, 개발 서버)

1. 임시 디렉터리에서 `baton ca init` → `cert issue --dns localhost --ip 127.0.0.1` → `ca.pem`을 TLS 디렉터리에 복사. build-dist.sh → `baton serve --listen 127.0.0.1:17443 --tls-dir … --dist-dir dist`.
2. 사설 CA로 5개 해시 수령·확인, 트래버설 시도 404.
3. 빈 DATA로 sh 런처 `hook session-start` → 설치·exec, 재실행 시 빠른 경로. `bridge`를 바이너리 없이 실행해 스텁 핸드셰이크를 손으로 주고받기.
4. 실제 Claude Code(`claude --plugin-dir plugin/baton`, 빈 DATA):
   - 첫 세션: session-start 등록 성공, `systemMessage` 표시, MCP `mail`이 스텁으로 **연결됨**, 디버그 로그에 연결 실패 없음, 실패 캐시 파일에 `plugin:baton:mail` 키 없음(읽기만, M0-10).
   - 재시작: 실제 도구 목록, 스텁 흔적 없음.
   - **실제 두 세션 시험 재실행** — PLAN 9절의 알림 보류(사람 턴 도중 도착 메시지는 Stop까지 보류), 메시지 턴 가드(인젝션 메시지로 깨어난 턴에서 도구 deny, 파일 생성 없음), 사람 지시 후 답장과 상대 wake, 크래시 후 resume 이름 유지. `claude -p` 비정지.
5. 업데이트 모의: 버전을 올린 두 번째 ROOT를 형제 디렉터리로 두고 첫 버전 세션에서 한 턴 → 선반입 확인 → 두 번째 ROOT로 세션 시작 시 스텁 없이 정상.
6. 미설정 모의: `ca_sha256`을 비운 설정으로 시작 → MCP가 뜨지 않고 실패 캐시에도 없음, session-start `systemMessage` "미설정".

### 15.3 Windows·macOS 실측 (사용자 확인 후)

- Windows·macOS 시험 PC에서는 0.0.0.0 바인드를 하지 않으므로 시험 PC에서 개발 서버로 SSH 로컬 포워드(7443 → 127.0.0.1:17443)를 열고 `server_url=https://localhost:7443`을 쓴다(SAN에 localhost, PLAN.md:193).
- Git Bash 있음과 미검출(U-10, `CLAUDE_CODE_GIT_BASH_PATH`를 없는 경로로, 실행 직전 재확인, 재현 여부는 취약) 두 조건에서 같은 항목을 본다: 확장자 없는 ROOT 경로의 `.exe` 해석(훅·MCP, M0-5), 첫 설치(등록·대기자·스텁 연결·실패 캐시 없음), 재시작 후 정상, 런처 중간 프로세스(MCP stdio, asyncRewake의 2 전달, 세션 종료 시 대기자 종료 — M0-15), 미설정·서버 불통 시 24시간 1회 안내, `launcher reinstall` rename-away(M0-6), 업데이트 선반입, Defender 반응(M0-16), 세션 시작 지연이 늘지 않는지.
- macOS: Rosetta 판정, curl `--cacert`, Gatekeeper, `/bin/sh` 런처 지연(M0-13).

---

## 16. M0 항목, 가정 등급, 열린 질문

### 16.1 M0 항목

| # | 항목 | 상태 | 영향·대안 |
|---|---|---|---|
| M0-1 | `${CLAUDE_PLUGIN_DATA}` 치환(훅 exec form, .mcp.json command·env), DATA 사전 생성 | **확인됨** [스파이크] | — |
| M0-2 | `onFailure`·`engines` 인식 | **확인됨** [스파이크] | — |
| M0-3 | async SessionStart `systemMessage`의 사용자 표시 | **아님** [스파이크] | 안내는 동기 session-start로(7.2) |
| M0-4 | 폴리글랏 훅 | **3판에서 불필요**(폴리글랏 삭제) | — |
| M0-5 | **Git Bash 없는 Windows에서 확장자 없는 ROOT 경로가 `baton.exe`로 풀리는가(훅·MCP)** | 대기. 3판 Windows 경로의 유일한 전제 | 실패 시 Windows 진입 재검토(R5) |
| M0-6 | Windows에서 실행 중인 exe의 rename-away | 대기(재설치 때만) | 실패 시 "세션 모두 닫기" 안내만 |
| M0-7 | GPO 실행 정책 강제 환경 | **3판에서 무관**(PowerShell 미사용) | — |
| M0-8 | 셸 형식 동기 훅의 PowerShell 기동 지연 | **3판에서 무관**(셸 형식 훅 없음) | — |
| M0-9 | stdio 서버가 최대 20초 늦게 응답해도 연결 실패로 분류되지 않는가 | 대기 | Q2 는 이미 채택. 실패 분류되면 대기를 줄인다 |
| M0-10 | 스텁 MCP가 2.1.334와 연결되는가(`server/discover` → `-32601` → 레거시 `initialize`), 실패 캐시 미기록, 다음 세션 도구 목록 교체. sh 스텁(Linux에서 먼저)과 Go 스텁(Windows) 둘 다 | 대기 | 실패 시 R9 |
| M0-11 | `/mcp` 수동 재연결이 실패 캐시를 무시하고 성공 시 항목을 지우는가 | [바이너리 판독]으로 합리적, 실측 대기 | 3판에서는 런처 실행 차단 같은 예외 경로의 복구 안내에만 쓰인다 |
| M0-12 | ROOT에 미러 exe를 더해도 되는가 | **3판에서 불필요**(미러 삭제) | — |
| M0-13 | POSIX sh 런처 빠른 경로 지연(dash, macOS bash 3.2) | 대기 | 크면 런처를 더 줄인다 |
| M0-14 | 플러그인 캐시 디렉터리 배치(형제 버전 디렉터리)로 선반입이 가능한가 | 대기 | 불가면 선반입 제거 |
| M0-15 | **Windows 런처 중간 프로세스:** MCP stdio 핸들 상속이 바이트 그대로인가, asyncRewake의 종료 코드 2가 전달되는가, Claude가 런처를 끝내면 Job Object로 자식이 끝나는가, `BATON_PARENT_PID` 감시가 동작하는가 | 신규·대기 | 실패 항목별로 7.6 수정 |
| M0-16 | **Defender·SmartScreen이 서명 없는 약 7MB 런처 exe(플러그인 캐시 안)를 막거나 격리하는가** | 신규·대기 | 막히면 R4. 코드 서명은 비용·인증서 관리 문제로 이번 범위 밖(Q8) |
| M0-17 | 런처 재현 빌드가 다른 머신·OS에서도 같은 SHA인가 | 신규·대기. 같은 머신 다른 디렉터리·캐시는 일치 [크기 실측] | 불일치면 빌드 환경을 고정(컨테이너 등)하거나 대조를 같은 환경 두 번으로 낮춘다 |

### 16.2 가정 등급

| 가정 | 등급 |
|---|---|
| 현 훅이 전부 exec form이고 3초 가드 대상이 pretool·prompt임, 훅 args에 `${user_config.*}` 없음 | 확인됨(hooks.json, `docs/API.md` "hook pretool" 절) |
| 플러그인 stdio MCP 연결 실패가 15분 캐시되고 MCP가 SessionStart를 기다리지 않음 | 확인됨([스파이크], [바이너리 판독]) |
| 필수 userConfig 미설정 시 해당 MCP가 실패 캐시 없이 꺼짐 | 확인됨 [스파이크] |
| `ca.pem`이 이미 `.gitignore` 대상이고 서버 인증서는 leaf만 | 확인됨(.gitignore:14,17, pki.go) |
| Windows 런처 크기 약 7.0MB, 같은 환경 재현 빌드 | 확인됨 [크기 실측] |
| `.gitignore` 부정 규칙으로 한 파일만 추적 | 합리적(git 규칙상 상위 디렉터리를 제외하지 않으면 동작, 15.1에서 시험) |
| `/mcp` 재연결의 캐시 우회 | 합리적(M0-11) |
| 스텁 MCP 호환 | 합리적(M0-10) |
| Go 런처의 핸들 상속·종료 코드 전달·Job Object | 합리적(M0-15) |
| macOS curl 다운로드 quarantine 없음, darwin/arm64 ad-hoc 서명 | 합리적 |
| `CLAUDE_CODE_GIT_BASH_PATH`로 미검출 재현 | 취약 |
| Windows 실행 중 exe rename-away | 취약(M0-6) |
| Git Bash 없을 때 확장자 없는 경로의 `.exe` 해석 | 취약(M0-5) |
| 서명 없는 런처 exe에 대한 Defender 반응 | 취약(M0-16) |
| 필수 userConfig 추가 시 기존 설치의 재입력 요구 | 취약 |

### 16.3 열린 질문

1. **Q2(채택됨, 실측 대기):** 스텁을 "설치를 기다린 뒤 실행"으로 바꿨다(두 런처 공통, 6.3). M0-9 실측에서 20초 대기가 연결 실패로 분류되면 대기 시간을 줄이거나 되돌린다.
2. **Q3:** `token`을 필수로 바꾸면 기존 설치자에게 재입력을 요구하는지(취약). 요구하면 공지가 필요하다.
3. **Q8(신규):** M0-16에서 Defender가 런처를 막으면 코드 서명(인증서 구입·보관·갱신 비용)을 할지, Windows 사용자에게 예외 등록을 안내할지.
4. **Q9(신규):** 런처 exe가 Linux·macOS 사용자의 플러그인 설치에도 약 7MB를 더한다. Windows 전용 플러그인을 따로 두면 줄일 수 있지만 마켓플레이스 항목이 둘이 되고 설치 안내가 OS별로 갈린다. 지금은 단일 플러그인을 유지하는 것으로 두었다.
5. 서버 바인드: 0.0.0.0(LAN 노출) 전환 시점과 그때 `/dist` 인증 없음 수용 여부(R7). 이번 범위 밖.
6. CA 교체 절차: 새 `ca_sha256`을 전원에게 DM으로 다시 주는 것 외에 공존 기간을 둘지.
7. 서버 TLS 최소 버전: Windows 경로가 Go 런처(TLS 1.3)로 바뀌어 1.2가 필요한 클라이언트는 POSIX의 curl·wget뿐이다. 대상 OS의 curl·wget이 모두 1.3을 지원하는지 확인되면 서버를 1.3 전용(PLAN.md:196 원안)으로 올릴지.

(2판의 Q1은 U-11, Q4는 U-12로 결정되어 목록에서 뺐다.)

### 16.4 크기 실측 기록

- 위치: 세션 스크래치의 `size/`(`a/`·`a2/`·`b/`·`b3/`·`c/` 소스와 같은 이름의 `.exe` 결과). 크기 측정용 시험 프로그램이라 기능 검증은 하지 않았다(특히 `a2` 스텁의 출력 JSON은 완전하지 않다). 패키지 구성이 같으면 크기는 같다는 가정으로 비교했다.
- 도구: Go 1.27.4 linux/amd64 교차 빌드.

---

## 17. 문서 근거

- https://code.claude.com/docs/en/hooks — Exec form and shell form, Command hook fields(`shell`, `onFailure`), Exit code output, Failed hooks on Windows without Git Bash, Block the action when a hook fails.
- https://code.claude.com/docs/en/plugins-reference — Environment variables(`CLAUDE_PLUGIN_ROOT`·`CLAUDE_PLUGIN_DATA`), Where each variable resolves, Reference a saved value(userConfig), `engines`.
- https://code.claude.com/docs/en/plugins/loading — Which marketplaces and plugins auto-update, Cleanup of previous versions(14일).
- https://code.claude.com/docs/en/tools-reference — PowerShell tool(Git Bash 없는 Windows 자동 활성).
- M0 스파이크 로그(Claude Code 2.1.334, Linux): 세션 스크래치의 `spike/log/` — run2a(DATA 경로 MCP ENOENT, MCP 시작 41.566 / 훅 종료 41.678, MCP가 아닌 프로그램의 CONNECTION_CLOSED), run2b·run2c(두 서버 모두 캐시로 미기동), run3sync·run3async(`systemMessage` 표시 차이), run5u1~u5(userConfig 기본값·미설정 동작).
- [바이너리 판독] 같은 버전 실행 파일 문자열: 실패 캐시 기록 함수(플러그인 stdio 연결 실패 시, 정지 상태 제외), 조회 함수(TTL 900000ms, 설정 지문 비교), 일괄 연결 경로만 조회, 재연결·연결 성공 시 항목 삭제, `server/discover` 탐침 시간 초과 처리 문구.
- [크기 실측] 16.4.
- 저장소: PLAN.md(4·5.7·5.10·5.12·7·8·10·11절), docs/API.md, scripts/build-dist.sh, .gitignore, plugin/baton/**, internal/{client,server,pki,hook,bridge}, cmd/baton/main.go.
