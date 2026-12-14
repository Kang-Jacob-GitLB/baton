# 서버 설치·운영

관리자가 서버를 띄우고 사람을 추가하고 상주시키는 방법이다. 문서의 호스트·IP·이름(`baton.example`, `192.0.2.10`, `alice`)은 모두 예시 값이다. 전체 CLI 는 `baton --help`, `baton admin` 과 [API.md](API.md) 의 "admin CLI" 절에 있다. 설계 근거는 [PLAN.md](PLAN.md) 5.11절·8.1절이다.

## 1. 빌드

Go 는 저장소 루트 `GOVERSION` 과 같은 버전이어야 하고 다르면 스크립트가 멈춘다. go 가 PATH 에 없으면 `GO=<go 경로>` 를 앞에 붙인다.

- 개발용: `go build -tags console ./cmd/baton`(태그 없이 빌드한 `baton serve` 는 `--no-console` 을 주지 않으면 시작을 거부한다)
- 운영 배포용(linux/amd64): `scripts/build-server.sh`. 산출물은 `dist/server/baton-linux-amd64`(`SERVER_OUT` 으로 바꾼다). 이 스크립트는 빌드 태그 `console` 을 넣어 웹 콘솔 자산을 embed 하고, 서버 버전을 `internal/console/static/releases.json` 맨 앞 항목의 version 으로 주입한다(PC용 본 바이너리의 버전은 `plugin.json`). 태그 없이 빌드한 `baton serve` 는 `/v1`·`/dist` 는 정상이고 `/console` 정적 페이지는 404 `console_unavailable` 을 낸다. 이 스크립트는 업로드나 재시작을 하지 않는다.

## 2. CA·인증서

```sh
baton ca init --out ~/baton/ca
baton cert issue --ca ~/baton/ca --dns baton.example --ip 192.0.2.10 --out ~/baton/tls
cp ~/baton/ca/ca.pem ~/baton/tls/              # 있어야 /dist/ca.pem 으로 공개된다
baton ca fingerprint --ca ~/baton/tls/ca.pem   # 팀원에게 줄 ca_sha256
```

`ca.key` 는 서버가 아닌 관리자 PC 에 오프라인으로 보관하는 것을 권한다.

## 3. DB·사람 등록

```sh
baton admin init --db ~/baton/data/mail.db
baton admin person add alice --db ~/baton/data/mail.db --url https://baton.example:7443   # 가입 초대 링크 출력
baton admin person add admin --admin --db ~/baton/data/mail.db                            # 웹 콘솔 관리자
baton admin password set admin --db ~/baton/data/mail.db                                  # 터미널에서 대화형 입력
```

- 초대 링크는 24시간·1회용이다. 팀원이 열어서 비밀번호를 정하면 플러그인용 토큰이 발급된다.
- 링크 재발급은 `baton admin invite issue <id>`. 초대 없이 토큰을 직접 줄 때만 `baton admin token issue <id>`.
- 퇴사자는 `baton admin person disable <id> --db ...`: 토큰·살아 있는 세션·콘솔 세션·대기 초대를 회수하고 비밀번호를 지우며, 발송 대상·로그인·팀 목록에서 뺀다(과거 메시지는 남는다). `person enable <id>` 는 플래그만 풀고 접근은 복구하지 않는다(다시 `invite issue`).
- **침해 대응(계정·토큰 유출 의심)**: `baton admin token revoke --all <id> --db ...` 또는 콘솔 관리 화면의 "전부 회수"를 쓴다. 토큰 전부·콘솔 세션·대기 초대를 회수하고 **비밀번호도 지운다**(비밀번호가 독립 자격이라 지우지 않으면 로그인으로 새 토큰을 만들 수 있다). 복구는 `invite issue <id>`. 토큰 하나만 의심되면 `token revoke <prefix>`. 사용자 본인은 콘솔 비밀번호 변경(기본: 다른 토큰 전부 회수)과 토큰 목록(마지막 사용 IP)으로 점검한다. 토큰은 쓰는 동안 연장되지만 발급 후 365일을 넘기지 못한다.
- **업그레이드(0.3.4 → 0.3.5) 때 비밀번호 초기화**: 0.3.4 의 "토큰 전부 회수"는 비밀번호를 지우지 않았고 0.3.4 는 비밀번호 로그인이 최신 활성 토큰에 묶여 그 상태가 접근을 막았다. 0.3.5 는 비밀번호 로그인을 토큰과 분리하므로 그대로 두면 막혔던 계정이 되살아난다. 그래서 v7 마이그레이션이 **활성 토큰이 없는 비관리자의 비밀번호를 초기화**하고(콘솔 세션도 삭제, 대상 수는 감사 `password.migrate_reset{count}`) 해당 사람은 새 가입 초대(`invite issue`)로 복구한다. 토큰이 만료돼 비밀번호만 쓰던 사람도 같은 대상이다. 스키마를 되돌려도(아래) 초기화된 비밀번호는 돌아오지 않는다.
- **PC 연결(장치 승인) 요청은 메모리에만 있다**: `/baton:token` 의 대기 요청(`/v1/pair/*`)은 DB 에 저장하지 않으므로 서버를 재시작하면 사라지고 사용자는 다시 `pair-start` 한다. 승인된 뒤 PC 가 가져가지 않은 토큰은 요청 만료(최소 승인 후 2분)에 서버가 회수한다(`token.revoke{via:pair_expired}`). 재시작·응답 유실로 PC 가 못 받은 토큰이 남을 수 있으니, 사용자가 "토큰이 안 들어왔다"고 하면 콘솔 토큰 목록에서 그 라벨의 토큰을 회수하게 한다. 계약은 API.md 의 "장치 승인".
- **마지막 토큰이 회수돼도 비밀번호는 남는다(0.3.5 설계)**: `token revoke <prefix>`·DLP 자동 회수로 마지막 토큰이 사라져도 비밀번호와 비밀번호 로그인 콘솔 세션은 유지된다(비밀번호 로그인과 토큰을 분리한 설계. 본인이 로그인해 새 토큰을 발급받을 수 있다). 계정이 침해됐다면 이 경로가 아니라 `token revoke --all`(또는 콘솔 "전부 회수")로 비밀번호까지 지운다.
- **스키마 되돌림(v7 → 이전 바이너리)**: v7(0.3.5)은 컬럼 추가뿐이다(`tokens.label`, `persons.disabled`·`disabled_at`). 옛 바이너리는 `DB 스키마(v7)가 이 바이너리(v6)보다 새롭다` 로 기동을 거부하므로, 되돌릴 때는 서버를 멈추고 DB 를 백업한 뒤 `sqlite3 mail.db "DELETE FROM schema_version WHERE version=7"` 로 v7 행만 지운다. 옛 코드는 새 컬럼을 읽지 않고 기본값으로 INSERT 하므로 그대로 돈다. 잃는 것: 토큰 라벨 표시, 비활성화 표시(비활성화된 사람은 토큰·비밀번호·초대가 이미 회수돼 있어 접근이 열리지는 않지만, 옛 바이너리는 발송 대상·팀 목록에서 빼지 않는다). 다시 올리면 v7 이 재적용되며 `ALTER TABLE ADD COLUMN` 이 이미 있는 컬럼에서 실패하므로, 되돌린 뒤 다시 올리려면 새 컬럼을 지우지 말고 `schema_version` 에 `INSERT INTO schema_version(version) VALUES(7)` 만 되돌려 놓는다.
- **스키마 되돌림(v9 → 이전 바이너리)**: v9(파일 전송, [FILES-PLAN.md](FILES-PLAN.md))는 `attachments` 표와 인덱스 추가뿐이다. 되돌릴 때는 서버를 멈추고 DB 를 백업한 뒤 `sqlite3 mail.db "DELETE FROM schema_version WHERE version=9"` 로 v9 행만 지운다. 옛 바이너리는 표를 쓰지 않으므로 그대로 돈다. 잃는 것: 첨부 기능 전부. 옛 바이너리에는 첨부 흔적이 전혀 없다(옛 플러그인용 안내 한 줄은 읽을 때 붙을 뿐 DB 에 저장되지 않는다). 첨부 내용은 DB 가 아니라 `files/` 에 있으므로 이 절차는 파일을 건드리지 않는다. 다시 올리면 v9 가 재적용되며 `CREATE TABLE` 이 실패하므로 `INSERT INTO schema_version(version) VALUES(9)` 만 되돌려 놓는다. **마이그레이션 전에 DB 를 백업한다.**
- **스키마 되돌림(v10 → v9 바이너리)**: v10(대용량 첨부, [FILES-PLAN.md](FILES-PLAN.md) 7절)은 추가뿐이다(`attachments.class` 컬럼, `uploads`·`upload_chunks` 표와 인덱스 2개). **마이그레이션 전에 DB 를 백업한다.** 되돌릴 때는 서버를 멈추고 백업한 뒤 `sqlite3 mail.db "DROP TABLE upload_chunks; DROP TABLE uploads; DELETE FROM schema_version WHERE version=10;"` 를 실행하고 `rm -rf <files-dir>/uploads` 로 올리는 중이던 임시 파일을 손으로 지운다(옛 바이너리는 이 디렉터리를 무시하므로 자동으로 정리되지 않는다). `class` 컬럼은 그대로 둬도 된다(옛 코드의 컬럼 목록이 명시적이다). 잃는 것: 올리는 중이던 대용량 업로드 전부. 주의: 옛 바이너리는 `class` 를 몰라 이미 완성된 대용량 행(`class='large'`)을 일반 사람당 200MiB 풀에 합산하므로, 대용량 첨부가 남아 있는 동안(메시지에 단 뒤 길어야 7일, 미연결은 24시간) 그 사람의 일반 업로드가 막힐 수 있다. 되돌린 바이너리에는 `files-large` 기능 표시 보호(`upgrade_required`)가 없다. 다시 올리면 v10 이 재적용되며 `ALTER TABLE ADD COLUMN` 이 이미 있는 컬럼에서 실패하므로, 되돌린 뒤 다시 올리려면 `class` 컬럼을 지우지 말아야 한다. 그 경우의 재적용 절차(표를 지운 뒤 `schema_version` 을 어떻게 맞출지)는 이 문서에서 검증하지 않았다. 다시 올리기 전에 백업으로 복구하는 편이 안전하다.
- **스키마 되돌림(v11 → v10 바이너리)**: v11(러너 캐릭터)은 `persons.runner` 컬럼과 `persons_runner` 유니크 인덱스 추가뿐이다. **마이그레이션 전에 DB 를 백업한다**(서버를 멈추고 `mail.db` 복사 또는 `.backup`). 되돌릴 때는 서버를 멈추고 백업한 뒤 `sqlite3 mail.db "DELETE FROM schema_version WHERE version=11"` 로 v11 행만 지운다. 컬럼과 인덱스는 둬도 된다(옛 코드의 INSERT·SELECT 는 컬럼을 명시한다). 잃는 것: 러너 캐릭터 표시·선택(번호는 DB 에 남는다). 다시 올리면 v11 이 재적용되며 `ALTER TABLE ADD COLUMN` 이 실패하므로, `INSERT INTO schema_version(version) VALUES(11)` 만 되돌려 놓는다(기존 배정은 유지된다). 마이그레이션은 가입을 마친 일반 사람(관리자·비활성 제외)에게 최대 36명까지 무작위로 번호를 주고 37번째부터는 비워 둔다. 비활성화하면 번호를 반납하고, 재활성화해도 되살리지 않는다(다시 가입 초대를 redeem 할 때 배정받는다). 가입 초대 redeem 과 `login/setup` 으로 가입을 마칠 때 번호가 없으면 남은 번호 중 무작위로 준다. 서버는 시작할 때마다(스키마 버전과 무관한 보조 단계) 비활성·관리자의 번호를 비우므로, v10 으로 되돌린 기간에 비활성화·승격한 사람의 번호는 다시 올리면 자동으로 정리된다. 그 기간에 가입한 사람은 NULL 로 남는다(콘솔에서 고르면 된다).
- **스키마 되돌림(v8 → 이전 바이너리)**: v8(단톡방, [ROOMS-PLAN.md](ROOMS-PLAN.md))도 추가뿐이다(`rooms`·`room_members` 테이블, `messages.room_id`, `recipients.wake`, `sessions.features`). **마이그레이션 전에 DB 를 반드시 백업한다**(서버를 멈추고 `mail.db` 복사). 되돌릴 때는 서버를 멈추고 백업한 뒤 **먼저 방 글의 제목·본문을 지우고**(`sqlite3 mail.db "UPDATE messages SET subject='', body='' WHERE room_id<>0"`), 그다음 `DELETE FROM schema_version WHERE version=8` 로 v8 행만 지운다. 순서가 중요하다: 옛 바이너리는 `room_id` 를 몰라 방 글을 일반 메시지로 취급하므로(수신 행이 없는 글은 팀 현황 등에 발신자만 있는 빈 항목으로 보인다), 본문을 남기면 권한 없는 사람이 `team`·`threads` 로 방 글을 읽을 수 있다. 방 글을 보존해야 하면 `sqlite3 mail.db ".backup mail.db.pre-rollback"` 로 먼저 따로 떠 둔다. 다시 올리면 v8 이 재적용되며 `ALTER TABLE ADD COLUMN` 이 실패하므로, 되돌린 뒤 다시 올리려면 `INSERT INTO schema_version(version) VALUES(8)` 만 되돌려 놓고(지운 본문은 복구되지 않는다) 컬럼은 지우지 않는다. 잃는 것: 방 기능 전부(방 글은 읽을 수 없는 빈 글이 된다), 깨우기 예산, 세션 기능 표시.

## 4. 서버 실행

```sh
baton serve --db ~/baton/data/mail.db --tls-dir ~/baton/tls \
            --listen 0.0.0.0:7443 --dist-dir ~/baton/dist \
            [--files-dir ~/baton/data/files|off] [--files-max 4294967296] [--files-retention 720h] \
            [--files-large-max 53687091200] [--files-large-retention 168h]
```

- 기본 `--listen` 은 `127.0.0.1:7443` 이라 LAN 에 열려면 명시해야 한다. 루프백이 아니면 경고 로그가 나온다.
- 첨부 파일(파일 전송): 내용은 DB 가 아니라 `--files-dir`(기본 `--db` 옆 `files/`, 0700)에 `files/<id>` 로 저장되고 메타는 `attachments` 표(v9)에 있다. `--files-max` 는 서버 전체 보관 상한(바이트, 기본 4GiB), `--files-retention` 은 메시지에 단 첨부의 보존 기간(기본 30일, 지나면 내용만 지우고 행은 남아 내려받기가 410 이 된다). 미연결 업로드는 1시간 뒤 지운다. **백업은 `mail.db` 와 `files/` 를 같은 시점에 함께 뜬다**(`.backup` 으로 DB 를 뜨고 `files/` 를 복사). DB 만 복원하면 내용이 없는 첨부 행이 410 으로 답하고, 파일만 남으면 행 없는 고아로 보고 1시간 뒤 스윕이 지운다. 스윕은 기존 주기(Sweep)에 얹혀 돈다: 한 번에 최대 500건만 처리하고(나머지는 다음 주기), 행 없는 고아·`.tmp` 파일 정리는 1시간에 한 번 쓰기 트랜잭션 밖에서 한다. 내용을 지운 행(`purged_at`)은 메시지가 남는 동안 유지한다(메시지는 지워지지 않으므로 사실상 계속 남는다). `--files-max` 는 0 이하이면 기동 오류이고, `--files-dir off` 는 파일 전송을 끈다(대용량 포함).
- 대용량 첨부(파일 전송 2단계, [FILES-PLAN.md](FILES-PLAN.md) 7절, v10): 10MiB 를 넘고 1GiB 이하인 파일을 조각으로 올린다. `--files-large-max` 는 서버 전체 대용량 보관 상한(바이트, 기본 50GiB = 53687091200. 올리는 중인 업로드의 예약을 포함하고, 0 이하이면 기동 오류), `--files-large-retention` 은 메시지에 단 대용량의 보존 기간(Go duration, 기본 168h = 7일, 0 이하이면 기동 오류, 지나면 내용만 지우고 행은 남아 내려받기가 410 이 된다). 이 풀은 일반 첨부(`--files-max`, 사람당 200MiB)와 따로 센다. 파일당 1GiB·사람당 2GiB(살아 있는 대용량 + 예약 중인 업로드)는 플래그가 없는 고정값이다. 올리는 중인 파일은 `<files-dir>/uploads/<id>.part`(0600)에 쌓이고, 완료하면 `<files-dir>/<id>` 로 옮겨진다. 업로드는 마지막 조각을 받은 뒤 24시간, 완료했지만 메시지에 달지 않은 대용량도 24시간 뒤 지운다. 스윕은 만료된 업로드 행과 `.part` 를 지우고, 한 시간에 한 번 `uploads/` 안에서 업로드 행이 없고 1시간 넘은 `.part` 도 지운다(처리 중인 업로드는 건너뛴다).
  - **디스크 요구량**: 일반 4GiB(`--files-max`) + 대용량 50GiB(`--files-large-max`, 올리는 중인 예약 포함) = 54GiB 이상의 여유를 `--files-dir` 에 둔다. 업로드를 만들 때 linux 는 `fallocate` 로 `.part` 의 블록을 선언 크기만큼 즉시 확보하고(모자라면 507), `fallocate` 를 지원하지 않는 파일 시스템이나 darwin 은 희소 파일로 늘리므로 아직 안 쓴 다른 업로드들의 예약을 더해 여유를 다시 확인한다. 서버는 linux·darwin 에서 디스크 여유가 선언 크기 + 1GiB 보다 작으면 507 `insufficient_storage` 로 거절한다. 쓰는 도중 공간 부족도 507 이다. 그 밖의 OS(Windows 등)는 이 검사를 생략하므로 운영자가 여유를 지킨다. 완료 때 `.part` 를 `files/<id>` 로 같은 파일 시스템 안에서 rename 하므로 `files/uploads/` 를 다른 파일 시스템으로 떼지 않는다.
  - **백업**: 대용량도 파일 내용은 DB 가 아니라 `<files-dir>` 에 있다. 위와 같이 `mail.db` 와 `<files-dir>` 를 같은 시점에 함께 뜬다. `files/` 를 통째로 복사하면 `uploads/`(올리는 중인 `.part`)도 함께 들어간다. 이 저장소에는 백업 스크립트가 없고(운영자가 `.backup` 과 복사를 직접 돌린다) 올리는 중인 업로드를 따로 다루지 않는다. 복원 뒤 올리던 업로드가 이어지는지는 검증하지 않았으므로 복원 시 새로 올리는 것을 전제로 한다. 7일 보존·50GiB 규모라 `files/` 복사 용량이 크게 늘어난다.
  - 대용량 전송 중 서버 메모리는 조각당 32KiB 버퍼(동시 최대 8개)와 완료 검사의 1MiB 창(동시 2개)뿐이라 파일 크기와 무관하다.
- `--dist-dir` 아래에는 `<version>/baton-{linux,darwin}-{amd64,arm64}`, `baton-windows-amd64.exe` 를 둔다. 여러 버전을 동시에 둘 수 있다. 업로드와 공개 저장소 push 의 순서는 [DIST.md](DIST.md) 11.3절이다.
- 팀원에게는 초대 링크, `server_url`, `ca_sha256` 을 DM 으로 전달한다. 서버의 `/console/guide` 에는 로그인 없이 보는 구조 안내 페이지(baton 이 무엇이고 어떻게 동작하는지)가, `/console/releases` 에는 서버(콘솔) 버전별 릴리스 노트가 있다.

## 5. 상주

sudo 없이 상주시키는 방법이다(근거와 미확인 항목은 [PLAN.md](PLAN.md) 5.11절).

| 방식 | 비고 |
|---|---|
| systemd --user + linger | 1순위. `Restart=on-failure`. `loginctl enable-linger` 가 되는지는 환경마다 확인한다(`loginctl show-user $USER -p Linger`). |
| cron `@reboot` + 5분 감시 | linger 가 안 될 때. `*/5 * * * * flock -n <잠금 파일> <baton 경로> serve ...` 처럼 멱등 기동한다. |
| tmux·nohup | 수동 비상용 |

유닛 등록·`enable-linger`·바인드는 서버 설정을 바꾸는 일이므로 조직의 서버 관리 정책에 따라 진행한다.

## 6. 방화벽 확인

규칙을 읽지 않고 실측한다(sudo 불필요).

1. 서버에서 `ss -ltn` 으로 빈 포트를 고르고 임시 리스너(예: `python3 -m http.server <port>`)를 띄운다. 현재 `baton serve` 에는 이런 용도의 옵션이 없다.
2. 클라이언트에서 확인한다. macOS·Linux·WSL 은 `nc -vz <서버> <port>`, Windows 는 `Test-NetConnection <서버> -Port <port>`.
3. 클라이언트 서브넷(유선·무선 등)마다 1대씩 확인한다. 막혀 있으면 네트워크 관리자에게 인바운드 허용을 요청한다.

## 7. 재현 빌드 검증

서버·배포 바이너리·런처가 이 저장소의 코드에서 나온 것인지 확인한다.

1. **서버 바이너리**: `scripts/build-server.sh` 로 빌드한 바이너리가 실행 중인 서버의 것과 같은 소스인지, 서버의 `GET /console/api/info` 응답 `commit` 과 빌드한 커밋의 짧은 sha 가 같은지 본다(빌드 커밋을 주입하지 않은 서버는 `unknown`).
2. **팀원에게 배포되는 바이너리**: `scripts/build-dist.sh --verify` 가 5개 플랫폼(linux·darwin amd64·arm64, windows amd64)을 임시 폴더에 빌드해 커밋된 `plugin/baton/dist.sha256` 과 비교하고 `OK`/`FAIL` 을 낸다. 저장소 파일은 바꾸지 않는다(갱신은 `--update`, 릴리스 때만). 바이너리에는 커밋 해시를 넣지 않으므로 같은 소스·같은 Go 버전이면 어느 커밋에서 빌드해도 같은 해시다([DIST.md](DIST.md) 11.2절).
3. **Windows 런처**: `scripts/build-launcher.sh --verify` 로 다시 빌드해 저장소의 `baton.exe`·`scripts/launcher.sha256` 과 바이트 단위로 대조한다.

## 8. 공개 전 검사

`scripts/check-public.sh` 가 추적 파일 전체를 검사한다(실행 파일, 키, 토큰, 사설 IP, 개인 홈 경로, 메일 주소, 거부 목록 호스트명). 거부 목록은 저장소 밖 `~/.config/baton/export-denylist`(줄마다 호스트명)이고 없으면 기본적으로 실패한다. 공개 직전에는 커밋한 뒤 `CHECK_PUBLIC_REQUIRE_CLEAN=1 scripts/check-public.sh` 로 돈다. 자세한 규칙은 스크립트 머리 주석과 [DIST.md](DIST.md) 12절을 본다.
