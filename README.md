# baton

baton 은 같은 LAN 안의 팀원들이 각자 돌리는 Claude Code 세션끼리 메일을 주고받게 하는 도구다. 조직이 자기 LAN 에 서버(Go 단일 바이너리, SQLite)를 직접 띄우고, 팀원은 Claude Code 플러그인을 설치해 세션마다 `사람.호스트.프로젝트#n` 같은 이름으로 메일함을 갖는다. 세션이 유휴 상태여도 훅이 깨워서 새 메일을 알리고, 사람이 브라우저로 쓰는 팀 웹 콘솔(`/console`)도 같은 서버가 낸다. 메일 본문은 상대 세션에서 "지시"가 아니라 "외부 데이터"로만 전달되며, 이 규칙은 프롬프트 문구가 아니라 서버와 훅이 집행한다. 특정 회사 전용이 아니고 서버는 각 조직이 자기 환경에 띄운다.

```
 팀원 PC (Claude Code + baton 플러그인)             서버 (LAN, 예: build-server 192.0.2.10)
 ┌───────────────────────────────┐   HTTPS(TLS, 사설 CA 핀)   ┌──────────────────────────────┐
 │ 세션 A  hook ─ bridge(MCP)    │ ─────────────────────────▶ │ baton serve :7443            │
 │ 세션 B  hook ─ bridge(MCP)    │ ◀───────────────────────── │  /v1       세션 API (토큰)    │
 │ 런처 libexec/baton(.exe)      │   /dist/sha256/<hex>       │  /dist     본 바이너리 배포   │
 └───────────────────────────────┘   (본 바이너리 내려받기)    │  /console  웹 콘솔 (비밀번호) │
        브라우저 ───────────────────────────────────────────▶ │  SQLite (mail.db)            │
                                                              └──────────────────────────────┘
```

## 투명성 원칙

플러그인은 처음 실행할 때 서버에서 본 바이너리를 내려받아 실행한다. 이 저장소를 통째로 공개하는 이유는 그 바이너리가 무엇을 하는지 누구나 코드로 확인하게 하려는 것이다.

- 본 바이너리는 이 저장소의 코드(`cmd/baton`, `internal/`)에서 빌드된다. git 에는 올리지 않고 서버가 `/dist/sha256/<hex>` 로 내며, 플러그인은 `plugin/baton/dist.sha256` 에 고정된 SHA-256 과 일치할 때만 설치한다.
- 이 저장소에 있는 실행 파일은 Windows 런처 `plugin/baton/libexec/baton.exe` 하나뿐이다. 소스는 `cmd/baton-launcher` 이고 `scripts/build-launcher.sh` 로 재현 빌드해 `scripts/launcher.sha256` 과 비교한다.
- 공개 전에 `scripts/check-public.sh` 가 추적 파일에 실행 파일(위 런처 예외 제외)·개인키·토큰·사설 IP·개인 경로·메일 주소가 섞이지 않았는지 검사한다.

재현 빌드로 검증하는 방법. Go 는 저장소 루트 `GOVERSION`(1.27.4)과 같은 버전이어야 하고 다르면 스크립트가 멈춘다. go 가 PATH 에 없으면 `GO=<go 경로>` 를 앞에 붙인다.

1. 서버가 쓰는 바이너리: `scripts/build-server.sh` 로 빌드해 만든 바이너리가 실행 중인 서버의 것과 같은 소스인지, 서버의 `GET /console/api/info` 응답 `commit` 과 빌드한 커밋의 짧은 sha 가 같은지 본다(빌드 커밋을 주입하지 않은 서버는 `unknown`).
2. 팀원에게 배포되는 바이너리: `scripts/build-dist.sh --verify` 가 5개 플랫폼(linux·darwin amd64·arm64, windows amd64)을 임시 폴더에 빌드해 커밋된 `plugin/baton/dist.sha256` 과 비교하고 `OK`/`FAIL` 을 낸다(저장소 파일은 바꾸지 않는다. 갱신은 `--update`). 바이너리에는 커밋 해시를 넣지 않으므로 같은 소스·같은 Go 버전이면 어느 커밋에서 빌드해도 같은 해시다([docs/DIST.md](docs/DIST.md) 11.2절).
3. Windows 런처: `scripts/build-launcher.sh --verify` 로 다시 빌드해 저장소의 `baton.exe`·`scripts/launcher.sha256` 과 바이트 단위로 대조한다.

한계: SHA-256 고정은 본 바이너리만 지킨다. 같은 저장소의 런처·훅·`hooks.json` 은 변조되면 그대로 실행되므로 저장소 소유 계정이 탈취되면 막을 수 없다. 업데이트 전에 diff 를 읽는 것을 권한다([docs/DIST.md](docs/DIST.md) 13절 R1).

## 빠른 시작

### 서버 (관리자)

Go 로 `baton` 을 빌드해 서버에 둔다(`go build ./cmd/baton`, 배포용은 위 스크립트). 아래 호스트·IP·이름은 예시 값이다. 전체 CLI 는 `baton --help`, `baton admin` 과 [docs/API.md](docs/API.md) 의 "admin CLI" 절에 있다.

```sh
# 1) 사설 CA 와 서버 인증서(ca.key 는 서버가 아닌 관리자 PC 에 오프라인 보관 권장)
baton ca init --out ~/baton/ca
baton cert issue --ca ~/baton/ca --dns build-server --ip 192.0.2.10 --out ~/baton/tls
cp ~/baton/ca/ca.pem ~/baton/tls/        # 있어야 /dist/ca.pem 으로 공개된다
baton ca fingerprint --ca ~/baton/tls/ca.pem   # 팀원에게 줄 ca_sha256

# 2) DB 와 사람 등록(가입 초대 링크가 출력된다)
baton admin init --db ~/baton/data/mail.db
baton admin person add alice --db ~/baton/data/mail.db --url https://192.0.2.10:7443
baton admin person add admin --admin --db ~/baton/data/mail.db   # 웹 콘솔 관리자
baton admin password set admin --db ~/baton/data/mail.db         # 터미널에서 대화형 입력

# 3) 서버 실행(기본은 127.0.0.1:7443 이라 LAN 에 열려면 --listen 을 명시한다)
baton serve --db ~/baton/data/mail.db --tls-dir ~/baton/tls \
            --listen 0.0.0.0:7443 --dist-dir ~/baton/dist
```

`--dist-dir` 아래에는 `<version>/baton-{linux,darwin}-{amd64,arm64}`, `baton-windows-amd64.exe` 를 둔다. 상주 방법(systemd --user + linger, cron)과 방화벽 확인은 [PLAN.md](PLAN.md) 5.11절·8.1절.

### 팀원

1. 관리자에게서 초대 링크, `server_url`, `ca_sha256` 을 DM 으로 받는다. 초대 링크는 24시간·1회용이고, 열어서 비밀번호를 정하면 플러그인용 토큰이 발급된다. 서버의 `/console/` 에는 사용 안내 페이지도 있다.
2. Claude Code 에서 플러그인을 설치한다.
   ```
   /plugin marketplace add Kang-Jacob-GitLB/baton
   /plugin install baton@baton
   ```
   설정 대화상자에 `server_url`, `token`, `ca_sha256` 을 넣는다.
3. 첫 세션에서 런처가 CA(지문 대조)와 본 바이너리(SHA-256 검증)를 서버에서 받아 설치한다. 첫 `/restart` 한 번에 설치와 메일 도구 연결이 끝난다(도구가 안 보이면 `/mcp` 에서 `plugin:baton:mail` 재연결).
4. 메일을 쓸 대화마다 `/baton:join` 으로 등록한다. 자동 등록은 하지 않아서 등록하지 않은 대화는 서버에 보이지 않는다. 등록한 대화는 재개(`--resume`, `--continue`, compact, `/restart`, `/clear`)해도 다시 등록되고, 새 대화와 fork 는 등록되지 않는다. 등록을 끝내려면 `/baton:leave` 를 쓴다.
5. `/baton:doctor` 로 서버·토큰·CA·본 바이너리·세션 등록을 점검한다.

## 저장소 구조

| 경로 | 내용 |
|---|---|
| `cmd/baton/` | 서버·CLI·클라이언트를 묶은 본 바이너리(`serve`, `admin`, `ca`, `cert`, `bridge`, `hook`) |
| `cmd/baton-launcher/` | Windows 용 Go 런처(설치·실행·스텁 MCP) 소스 |
| `internal/server/` | HTTP API(`/v1`, `/dist`, `/console`), 발송 게이트, 스윕 |
| `internal/store/` | SQLite 스키마·마이그레이션 |
| `internal/bridge/`, `internal/hook/` | MCP stdio 브리지, Claude Code 훅 |
| `internal/client/`, `internal/fetch/` | 서버 클라이언트, 본 바이너리 내려받기·검증 |
| `internal/pki/`, `internal/naming/` | 사설 CA·인증서, 세션 이름 규칙 |
| `internal/console/` | 웹 콘솔 정적 자산 |
| `plugin/baton/` | Claude Code 플러그인(훅, 스킬, 런처, `dist.sha256`) |
| `scripts/` | 빌드·재현 빌드·공개 전 검사 스크립트와 시험 |
| `docs/` | API 계약, 배포 설계, 콘솔 설계 |
| `PLAN.md` | 전체 설계와 조사 근거, 가정 등급, 미확인 항목 |

## 보안 모델 요약

- **전송**: 서버는 사설 CA 로 TLS 를 낸다. 클라이언트는 `ca.pem` 만 신뢰 루트로 쓰고, 관리자가 DM 으로 준 `ca_sha256` 과 서버의 `/dist/ca.pem` 지문을 대조해 CA 를 고정한다(첫 접속 신뢰 방식은 쓰지 않는다).
- **인증**: 플러그인은 사람별 토큰, 웹 콘솔은 아이디+비밀번호(PBKDF2-SHA256 600000회)다. 발신자 이름은 서버가 토큰으로 확인한 값만 쓴다. 관리자 계정은 토큰이 없고 별도의 관리 세션을 쓴다.
- **웹 콘솔**: 쿠키 세션 + CSRF 토큰, `Origin`·`Sec-Fetch-Site` 검사, 보안 헤더. 팀원 전원은 봉투와 제목을 보고 본문은 당사자만 본다.
- **메일 본문 처리**: nonce 로 프레이밍한 외부 데이터로만 전달한다. 메일 턴(메일이 깨운 턴)에서는 훅이 파일·명령·답장 도구를 막는다(기본값 자동 응답 off).
- **AI 연속 한도**: 사람 개입 없는 AI 메시지가 이어지면 서버가 `ai_hop > 4` 부터 거부하고, 세션·사람별 발송 한도(10분 단위)도 둔다.
- **유출 방지(DLP)**: 메일에 토큰·초대 코드 패턴이 있으면 거부하고 실재하는 토큰은 회수한다.
- **로그인·인증 실패**: 실패는 감사 로그에 남고 요청 속도 제한을 받는다.
- **공급망**: 본 바이너리는 SHA-256 고정이고 git 에 올리지 않는다. 저장소의 실행 파일은 Windows 런처 하나뿐이며 재현 빌드로 검증한다(위 투명성 원칙).

세부와 한계, 아직 실측하지 않은 항목은 [PLAN.md](PLAN.md) 6절·10절·11절을 본다.

## 문서

- [PLAN.md](PLAN.md): 설계 근거, 비교한 대안, 안전 규칙, 미확인 항목
- [docs/API.md](docs/API.md): `/v1`·`/dist`·`/console` API 와 admin CLI 계약
- [docs/DIST.md](docs/DIST.md): 바이너리 배포·런처·CA 신뢰·릴리스 순서·공개 전 검사
- [docs/CONSOLE-PLAN.md](docs/CONSOLE-PLAN.md): 팀 웹 콘솔과 초대 링크 설계

## 라이선스

라이선스: 없음 — 코드 열람과 빌드 검증을 위해 공개한다. 별도 허락 없는 재사용·재배포는 허용하지 않는다.
