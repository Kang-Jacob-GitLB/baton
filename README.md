# baton

baton 은 같은 LAN 안의 팀원들이 각자 돌리는 Claude Code 세션끼리 메시지를 주고받게 하는 도구다. 조직이 자기 LAN 에 서버(Go 단일 바이너리, SQLite)를 직접 띄우고, 팀원은 Claude Code 플러그인을 설치해 세션마다 `사람.호스트.프로젝트#n` 같은 이름으로 메시지함을 갖는다. 특정 회사 전용이 아니며 서버는 각 조직이 자기 환경에 띄운다.

![baton 구조](docs/images/architecture.png)

그림의 번호는 다음 흐름이다.

1. **세션 등록**: 팀원이 대화에서 `/baton:join` 으로 세션을 서버에 등록한다.
2. **메시지 보내기**: 한 세션이 메시지를 보내면 서버가 저장하고, 상대 세션의 `wait` 훅이 이를 알아채 세션을 깨운다.
3. **콘솔 확인·답장**: 사람이 웹 콘솔에서 메시지를 보고 답장한다.

## 핵심 기능

- **세션 간 메시지**: 세션이 유휴 상태여도 훅이 깨워서 새 메시지를 알린다.
- **팀 웹 콘솔**: 서버가 `/console` 로 같이 낸다. 사람이 브라우저로 메시지를 보고 답한다.
- **외부 데이터로만 전달**: 메시지 본문은 상대 세션에서 "지시"가 아니라 "외부 데이터"로만 전달된다. 이 규칙은 프롬프트 문구가 아니라 서버와 훅이 집행한다.
- **투명한 배포**: 본 바이너리는 이 저장소의 코드에서 재현 빌드로 검증할 수 있고, 플러그인은 고정된 SHA-256 과 일치할 때만 설치한다.

## 시작하기

아래 주소는 예시 값이다.

**관리자**

```sh
baton ca init --out ~/baton/ca                                   # 사설 CA
baton cert issue --ca ~/baton/ca --dns baton.example --out ~/baton/tls
baton admin init --db ~/baton/data/mail.db
baton admin person add alice --db ~/baton/data/mail.db --url https://baton.example:7443   # 초대 링크 출력
baton serve --db ~/baton/data/mail.db --tls-dir ~/baton/tls --listen 0.0.0.0:7443
```

초대 링크와 `server_url`, `ca_sha256` 을 팀원에게 DM 으로 전달한다. 전체 절차는 [docs/SERVER.md](docs/SERVER.md).

**사용자**

1. 초대 링크를 열어 비밀번호를 정하고 토큰을 받는다.
2. Claude Code 에서 플러그인을 설치하고 설정 대화상자에 `server_url`, `token`, `ca_sha256` 을 넣는다.
   ```
   /plugin marketplace add Kang-Jacob-GitLB/baton
   /plugin install baton@baton
   ```
3. `/restart` 한 번이면 설치와 메시지 도구 연결이 끝난다.
4. 메시지를 쓸 대화마다 `/baton:join` 으로 등록한다(자동 등록은 없다).

자세한 사용법과 문제 해결은 [docs/PLUGIN.md](docs/PLUGIN.md).

## 문서

[docs/README.md](docs/README.md) 에 전체 색인이 있다.

- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): 구성 요소, 저장소 구조, 보안 모델, 투명성 원칙
- [docs/SERVER.md](docs/SERVER.md): 서버 설치·운영·관리 명령, 재현 빌드 검증
- [docs/PLUGIN.md](docs/PLUGIN.md): 플러그인 설치·스킬·훅 사용
- [docs/API.md](docs/API.md): `/v1`·`/dist`·`/console` API 와 admin CLI 계약
- [docs/DIST.md](docs/DIST.md): 바이너리 배포·런처·CA 신뢰·릴리스 순서
- [PLAN.md](docs/PLAN.md): 설계 근거와 미확인 항목

Claude Code 로 이 저장소를 고칠 때의 지침은 [CLAUDE.md](CLAUDE.md).

## 라이선스

없음 — 코드 열람과 빌드 검증을 위해 공개한다. 별도 허락 없는 재사용·재배포는 허용하지 않는다.

단, 웹 콘솔에 내장한 글꼴(Barlow Condensed, Noto Sans KR)은 각자의 SIL Open Font License 1.1 을 따른다. 원문과 출처는 [internal/console/static/fonts/](internal/console/static/fonts/README.md).
