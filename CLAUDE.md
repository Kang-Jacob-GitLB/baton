# CLAUDE.md

Claude Code 가 이 저장소에서 일할 때 읽는 지침이다. 사람용 소개는 [README.md](README.md), 문서 색인은 [docs/README.md](docs/README.md). 이 저장소는 **공개 GitHub 저장소**다.

## 구성

| 경로 | 역할 |
|---|---|
| `cmd/baton/` | 본 바이너리(`serve`, `admin`, `ca`, `cert`, `bridge`, `hook`) |
| `cmd/baton-launcher/` | Windows Go 런처 소스. 외부 모듈과 `internal/*` 를 import 하지 않는다 |
| `internal/server/` | HTTP API(`/v1`, `/dist`, `/console`) |
| `internal/store/` | SQLite 스키마·마이그레이션 |
| `internal/client/`, `internal/fetch/` | 서버 클라이언트, 본 바이너리 내려받기·검증 |
| `internal/hook/`, `internal/bridge/` | Claude Code 훅, MCP stdio 브리지 |
| `internal/console/` | 웹 콘솔 정적 자산(`static/`, embed) |
| `internal/pki/`, `internal/naming/` | 사설 CA·인증서, 세션 이름 규칙 |
| `plugin/baton/` | 플러그인: `hooks/hooks.json`, `.mcp.json`, `skills/`, `libexec/`(sh 런처 `baton`, `bootstrap.sh`, Windows `baton.exe`), `dist.sha256`, `.claude-plugin/plugin.json` |
| `scripts/` | 빌드·재현 빌드·시험·공개 전 검사. 시험 픽스처는 `scripts/testdata/` |
| `docs/` | 문서. 계약은 `docs/API.md`·`docs/DIST.md`, 설계 근거는 `docs/PLAN.md` |

## 빌드·시험

Go 는 루트 `GOVERSION`(런처는 `cmd/baton-launcher/GOVERSION`)과 같은 버전이어야 하고 스크립트는 다르면 멈춘다. go 가 PATH 에 없으면 `GO=<go 경로>` 를 앞에 붙인다.

```sh
go build ./... && go vet ./...
go test -race ./...
go test -race -tags console ./...           # 콘솔 자산 시험은 이 태그에서만 돈다
gofmt -l .                                  # 출력이 없어야 한다
scripts/test-launcher.sh                    # POSIX 런처·bootstrap.sh 시험(네트워크 없음)
scripts/test-check-public.sh                # check-public.sh 시험
scripts/build-launcher.sh --verify          # 런처 재현 빌드가 저장소의 baton.exe·launcher.sha256 과 같은가
scripts/build-dist.sh --verify              # 본 바이너리 5개 재현 빌드가 plugin/baton/dist.sha256 과 같은가
scripts/build-dist.sh --update              # dist.sha256 갱신(릴리스·해시가 바뀐 변경에서만)
scripts/build-server.sh                     # 서버 바이너리(linux/amd64) 빌드. 업로드·재시작은 하지 않는다
scripts/check-public.sh                     # 공개 전 검사
```

`scripts/check-public.sh` 는 저장소 밖 거부 목록(`~/.config/baton/export-denylist`)이 없으면 실패한다. 공개 직전에는 커밋한 뒤 `CHECK_PUBLIC_REQUIRE_CLEAN=1` 로 돈다.

## 바뀌면 함께 해야 하는 것

- **웹 콘솔 자산만 바꿨다**(`internal/console/static`): 콘솔 자산은 빌드 태그 `console` 일 때만 embed 되어 서버 바이너리에만 들어가므로 `dist.sha256`·플러그인 버전은 그대로다. `internal/console/static/releases.json` 맨 앞에 새 서버 버전 항목(사용자가 체감하는 새 기능·바뀐 점·고친 점)을 넣고 `scripts/build-server.sh` 로 서버만 빌드한다. 서버 버전은 releases.json 맨 앞 항목이다.
- **본 바이너리 소스(`cmd/baton`, 콘솔이 아닌 `internal/`)를 바꿨다**: `plugin/baton/.claude-plugin/plugin.json` 의 `version` 을 올리고 `scripts/build-dist.sh --update` 로 매니페스트를 갱신한 뒤 `--verify` 로 확인한다. 플러그인 버전은 `releases.json` 맨 앞 버전보다 **큰 번호**로 올리고 그 항목을 맨 앞에 넣는다(한 번호 = 한 내용, 사용자가 체감하는 변경 노트). 시험 `TestReleasesMatchPluginVersion` 이 plugin.json version 이 releases.json 에 있는지, 맨 앞 버전 ≥ plugin.json version 인지, 내림차순인지 확인한다.
- **런처를 바꿨다**(`cmd/baton-launcher/`): `baton.exe` 를 `GO=<go> scripts/build-launcher.sh` 로 다시 빌드해 `scripts/launcher.sha256` 과 함께 커밋하고 `--verify` 로 대조한다. 런처 버전(`cmd/baton-launcher/main.go` 의 `launcherVersion`)을 올린다. sh 런처(`plugin/baton/libexec/baton`)도 바꿨다면 `LAUNCHER_VERSION`(`sh-L<n>`)을 같이 올리고 `scripts/test-launcher.sh` 를 돈다. `scripts/testdata/README.md` 의 기대값과 어긋나면 함께 고친다.
- **스텁 MCP 문구를 바꿨다**: sh 런처(`plugin/baton/libexec/baton`), Go 런처(`cmd/baton-launcher/stub.go`), `scripts/testdata/stub-mcp/*.out` 세 곳을 같이 맞춘다.
- **API·훅 동작을 바꿨다**: `docs/API.md` 를 같이 고친다. 배포·런처 계약은 `docs/DIST.md`. 코드와 어긋난 낡은 서술을 방치하지 않는다.
- **문서 파일을 옮기거나 이름을 바꿨다**: 코드 주석·스크립트·`SKILL.md` 의 경로 참조(`docs/DIST.md`, `docs/API.md` 등)를 `grep` 으로 찾아 함께 고친다.

## 웹 콘솔 규칙

`internal/console/static/` 은 CSP `default-src 'self'` 아래에서 돈다(`internal/server/console_static.go`).

- `innerHTML`·`eval`·인라인 `<script>`·인라인 스타일·`style` 속성을 쓰지 않는다.
- DOM 은 `textContent`·`createElement` 로 만든다. 서버가 준 문자열은 항상 텍스트로 넣는다.
- 모양은 `app.css` 의 클래스로만 바꾼다.

## 시험 원칙

- 회귀 시험은 수정 전 코드에서 실패하는 것을 먼저 확인한 뒤 고친다.
- 시험은 네트워크를 쓰지 않는다. 런처 시험은 `scripts/testdata/` 의 대역을 쓴다.
- 검증하지 않은 동작을 "확인됨"으로 문서에 적지 않는다.

## 공개 저장소 규칙

- 개인정보·사내 정보를 넣지 않는다: 실명, 메일 주소, 사내 IP·호스트명, 운영 서버의 경로·포트 구체값, 토큰. 예시는 `https://baton.example:7443`, `192.0.2.10`, `alice` 같은 문서용 값을 쓴다.
- 커밋 전에 `scripts/check-public.sh` 를 통과시킨다.
- 커밋 author·committer 메일은 GitHub noreply 주소를 쓴다.
- 실행 파일·키·인증서를 추적 파일에 넣지 않는다(예외는 고정된 Windows 런처 `plugin/baton/libexec/baton.exe` 하나).
- 원격 push, 릴리스, 서버에 바이너리 업로드는 외부 쓰기이므로 사용자 확인 후에만 한다.

## 문서 위치

- 개요: [README.md](README.md), 색인: [docs/README.md](docs/README.md)
- 구조·보안: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md), 서버 운영: [docs/SERVER.md](docs/SERVER.md), 플러그인: [docs/PLUGIN.md](docs/PLUGIN.md)
- 계약: [docs/API.md](docs/API.md), [docs/DIST.md](docs/DIST.md), 콘솔 설계: [docs/CONSOLE-PLAN.md](docs/CONSOLE-PLAN.md), 설계 근거: [docs/PLAN.md](docs/PLAN.md)
