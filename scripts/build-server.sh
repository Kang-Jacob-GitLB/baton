#!/bin/sh
# 서버 바이너리(linux/amd64)를 빌드하고 SHA-256 을 출력한다. 운영 배포에 쓰는 것과 같은 플래그다. 같은 커밋에서 두 번 빌드하면 바이트가 같다.
# 선택: GO(go 경로, 기본 PATH 의 go. 버전은 GOVERSION 과 같아야 한다), SERVER_OUT(출력 디렉터리, 기본 <저장소>/dist/server), BATON_COMMIT(커밋 표기 덮어쓰기).
# 산출물: $SERVER_OUT/baton-linux-amd64. 배포(업로드·재시작)는 이 스크립트가 하지 않는다.
prog=build-server
. "$(dirname "$0")/build-common.sh"

out="${SERVER_OUT:-$root/dist/server}"
mkdir -p "$out"
echo "build baton-linux-amd64 (version $ver, commit $commit)"
gobuild linux amd64 "$out/baton-linux-amd64" ./cmd/baton
(cd "$out" && hash256 baton-linux-amd64)
