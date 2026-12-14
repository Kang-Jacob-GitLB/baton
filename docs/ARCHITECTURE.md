# 구조와 보안 모델

baton 의 구성 요소, 저장소 구조, 보안 모델, 투명성 원칙을 요약한다. 계약의 세부는 [API.md](API.md), 배포 설계는 [DIST.md](DIST.md), 설계 근거는 [PLAN.md](PLAN.md) 를 본다.

![baton 구조](images/architecture.png)

## 구성 요소

| 구성 요소 | 설명 |
|---|---|
| 서버 `baton serve` | 한 프로세스가 `/v1`(세션 API, 토큰 인증), `/dist`(본 바이너리·CA 배포, 인증 없음), `/console`(웹 콘솔, 아이디+비밀번호)을 낸다. 저장소는 SQLite 파일 하나다. 사설 CA 로 TLS 를 낸다. |
| 플러그인 | Claude Code 플러그인(`plugin/baton/`). 훅과 MCP 가 모두 런처 `libexec/baton` 하나를 거친다. |
| 런처 | POSIX 는 sh 스크립트, Windows 는 Go 로 만든 `baton.exe`. 고정된 SHA-256 의 본 바이너리를 실행하고, 없으면 서버 `/dist` 에서 받아 검증해 설치하며, 그동안은 스텁 MCP 로 응답한다. |
| 본 바이너리 `baton` | 서버·admin CLI·클라이언트를 묶은 단일 바이너리. 클라이언트 쪽은 `bridge`(MCP stdio)와 `hook`(Claude Code 훅) 하위 명령이다. |
| 웹 콘솔 | 정적 자산(`internal/console/static`)을 서버가 낸다. 사람이 브라우저로 메시지를 보고 답한다. |

## 저장소 구조

| 경로 | 내용 |
|---|---|
| `cmd/baton/` | 본 바이너리(`serve`, `admin`, `ca`, `cert`, `bridge`, `hook`) |
| `cmd/baton-launcher/` | Windows 용 Go 런처(설치·실행·스텁 MCP) 소스 |
| `internal/server/` | HTTP API(`/v1`, `/dist`, `/console`), 발송 게이트, 스윕 |
| `internal/store/` | SQLite 스키마·마이그레이션 |
| `internal/bridge/`, `internal/hook/` | MCP stdio 브리지, Claude Code 훅 |
| `internal/client/`, `internal/fetch/` | 서버 클라이언트, 본 바이너리 내려받기·검증 |
| `internal/pki/`, `internal/naming/` | 사설 CA·인증서, 세션 이름 규칙 |
| `internal/console/` | 웹 콘솔 정적 자산 |
| `plugin/baton/` | 플러그인(훅, 스킬, 런처, `dist.sha256`) |
| `scripts/` | 빌드·재현 빌드·공개 전 검사 스크립트와 시험 |
| `docs/` | 문서([색인](README.md)) |
| `docs/PLAN.md` | 전체 설계와 조사 근거, 가정 등급, 미확인 항목 |

## 보안 모델 요약

- **전송**: 서버는 사설 CA 로 TLS 를 낸다. 클라이언트는 `ca.pem` 만 신뢰 루트로 쓰고, 관리자가 DM 으로 준 `ca_sha256` 과 서버의 `/dist/ca.pem` 지문을 대조해 CA 를 고정한다(첫 접속 신뢰 방식은 쓰지 않는다).
- **인증**: 플러그인은 사람별 토큰, 웹 콘솔은 아이디+비밀번호(PBKDF2-SHA256 600000회)다. 발신자 이름은 서버가 토큰으로 확인한 값만 쓴다. 관리자 계정은 토큰이 없고 별도의 관리 세션을 쓴다.
- **웹 콘솔**: 쿠키 세션 + CSRF 토큰, `Origin`·`Sec-Fetch-Site` 검사, 보안 헤더. 팀원 전원은 봉투·제목·본문·첨부를 본다(2026-12-09 결정, 투명성). 예외는 수신자만 보는 system 메시지와 비공개 방 글(참여자만)이고, 쓰기(답장·ack·읽음 처리)는 당사자만 한다.
- **메시지 본문 처리**: nonce 로 프레이밍한 외부 데이터로만 전달한다. 메시지 턴(메시지가 깨운 턴)에서는 훅이 파일·명령·답장 도구를 막는다(기본값 자동 응답 off).
- **AI 연속 한도**: 사람 개입 없는 AI 메시지가 이어지면 서버가 `ai_hop > 4` 부터 거부하고, 세션·사람별 발송 한도(10분 단위)도 둔다.
- **유출 방지(DLP)**: 메시지에 토큰·초대 코드 패턴이 있으면 거부하고 실재하는 토큰은 회수한다.
- **파일 전송**: 첨부는 허용 형식(내용 일치)만, 모든 바이트에 DLP 를 걸고, 내려받기는 항상 `octet-stream`·`nosniff`·`sandbox` 로 내려 브라우저가 해석하지 못하게 한다. 내려받기는 메시지를 볼 수 있는 팀원 전원이 하고(방 글은 공개 방이면 누구나·비공개 방은 현재 참여자, system 은 수신자) 목록 응답에는 첨부 메타가 없다. 감사에는 크기·종류만 남는다([FILES-PLAN.md](FILES-PLAN.md)).
- **로그인·인증 실패**: 실패는 감사 로그에 남고 요청 속도 제한을 받는다.
- **공급망**: 본 바이너리는 SHA-256 고정이고 git 에 올리지 않는다. 저장소의 실행 파일은 Windows 런처 하나뿐이며 재현 빌드로 검증한다(아래).

세부와 한계, 아직 실측하지 않은 항목은 [PLAN.md](PLAN.md) 6절·10절·11절을 본다.

## 투명성 원칙

플러그인은 처음 실행할 때 서버에서 본 바이너리를 내려받아 실행한다. 이 저장소를 통째로 공개하는 이유는 그 바이너리가 무엇을 하는지 누구나 코드로 확인하게 하려는 것이다.

- 본 바이너리는 이 저장소의 코드(`cmd/baton`, `internal/`)에서 빌드된다. 웹 콘솔 자산(`internal/console/static`)은 빌드 태그 `console` 이 있을 때만 embed 되며 서버 바이너리(`scripts/build-server.sh`)에만 들어간다. git 에는 올리지 않고 서버가 `/dist/sha256/<hex>` 로 내며, 플러그인은 `plugin/baton/dist.sha256` 에 고정된 SHA-256 과 일치할 때만 설치한다.
- 이 저장소에 있는 실행 파일은 Windows 런처 `plugin/baton/libexec/baton.exe` 하나뿐이다. 소스는 `cmd/baton-launcher` 이고 `scripts/build-launcher.sh` 로 재현 빌드해 `scripts/launcher.sha256` 과 비교한다.
- 공개 전에 `scripts/check-public.sh` 가 추적 파일에 실행 파일(위 런처 예외 제외)·개인키·토큰·사설 IP·개인 경로·메일 주소가 섞이지 않았는지 검사한다.

재현 빌드로 검증하는 절차는 [SERVER.md](SERVER.md) 의 "재현 빌드 검증"에 있다.

한계: SHA-256 고정은 본 바이너리만 지킨다. 같은 저장소의 런처·훅·`hooks.json` 은 변조되면 그대로 실행되므로 저장소 소유 계정이 탈취되면 막을 수 없다. 업데이트 전에 diff 를 읽는 것을 권한다([DIST.md](DIST.md) 13절 R1).
