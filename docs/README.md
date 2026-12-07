# baton 문서 색인

저장소 소개와 빠른 시작은 [루트 README](../README.md), Claude Code 작업 지침은 [루트 CLAUDE.md](../CLAUDE.md) 에 있다.

| 문서 | 대상 | 내용 |
|---|---|---|
| [ARCHITECTURE.md](ARCHITECTURE.md) | 모두 | 구성 요소, 저장소 구조, 보안 모델, 투명성 원칙 |
| [SERVER.md](SERVER.md) | 관리자 | 서버 빌드·CA·사람 등록·실행·상주·방화벽 확인, 재현 빌드 검증, 공개 전 검사 |
| [PLUGIN.md](PLUGIN.md) | 팀원 | 플러그인 설치, 스킬(`/baton:join` 등), 훅, 문제 해결 |
| [API.md](API.md) | 개발자 | `/v1`·`/dist`·`/console` API, 클라이언트 훅·브리지 동작, 런처 계약, admin CLI |
| [DIST.md](DIST.md) | 개발자 | 바이너리 배포·런처·CA 신뢰·릴리스 순서·공개 전 검사·위험 |
| [CONSOLE-PLAN.md](CONSOLE-PLAN.md) | 개발자 | 팀 웹 콘솔과 초대 링크 설계 |
| [FILES-PLAN.md](FILES-PLAN.md) | 개발자 | 파일 전송(첨부) 설계와 결정 |
| [PLAN.md](PLAN.md) | 개발자 | 전체 설계 근거, 비교한 대안, 안전 규칙, 미확인 항목 |

바이너리 배포 계약은 [DIST.md](DIST.md) 가 단일 출처이고([API.md](API.md) 의 "바이너리 배포" 절은 요약), API·클라이언트 동작은 [API.md](API.md) 가 단일 출처다.
