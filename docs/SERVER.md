# 서버 설치·운영

관리자가 서버를 띄우고 사람을 추가하고 상주시키는 방법이다. 문서의 호스트·IP·이름(`baton.example`, `192.0.2.10`, `alice`)은 모두 예시 값이다. 전체 CLI 는 `baton --help`, `baton admin` 과 [API.md](API.md) 의 "admin CLI" 절에 있다. 설계 근거는 [PLAN.md](PLAN.md) 5.11절·8.1절이다.

## 1. 빌드

Go 는 저장소 루트 `GOVERSION` 과 같은 버전이어야 하고 다르면 스크립트가 멈춘다. go 가 PATH 에 없으면 `GO=<go 경로>` 를 앞에 붙인다.

- 개발용: `go build ./cmd/baton`
- 운영 배포용(linux/amd64): `scripts/build-server.sh`. 산출물은 `dist/server/baton-linux-amd64`(`SERVER_OUT` 으로 바꾼다). 이 스크립트는 업로드나 재시작을 하지 않는다.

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

## 4. 서버 실행

```sh
baton serve --db ~/baton/data/mail.db --tls-dir ~/baton/tls \
            --listen 0.0.0.0:7443 --dist-dir ~/baton/dist
```

- 기본 `--listen` 은 `127.0.0.1:7443` 이라 LAN 에 열려면 명시해야 한다. 루프백이 아니면 경고 로그가 나온다.
- `--dist-dir` 아래에는 `<version>/baton-{linux,darwin}-{amd64,arm64}`, `baton-windows-amd64.exe` 를 둔다. 여러 버전을 동시에 둘 수 있다. 업로드와 공개 저장소 push 의 순서는 [DIST.md](DIST.md) 11.3절이다.
- 팀원에게는 초대 링크, `server_url`, `ca_sha256` 을 DM 으로 전달한다. 서버의 `/console/guide` 에는 로그인 없이 보는 구조 안내 페이지(baton 이 무엇이고 어떻게 동작하는지)가 있다.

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
