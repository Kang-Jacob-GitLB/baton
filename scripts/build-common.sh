#!/bin/sh
# build-server.sh·build-dist.sh 가 source 하는 공통 조각(직접 실행하지 않는다). 같은 커밋에서 두 번 빌드하면 바이트 동일한 산출물이 나오게 환경을 고정한다.
# 고정: CGO_ENABLED=0, GOFLAGS 비움, GOWORK=off, GOTOOLCHAIN=local(툴체인을 내려받지 않는다), GOAMD64=v1, GOARM64=v8.0,
#       -trimpath -buildvcs=false, ldflags 의 -buildid= 와 -s. Go 버전은 저장소 루트 GOVERSION 과 정확히 같아야 한다(런처는 cmd/baton-launcher/GOVERSION).
# GO: go 실행 파일 경로. 없으면 PATH 의 go 를 쓴다. 버전이 GOVERSION 과 다르면 실패한다.
# embed_commit: source 하기 전에 0 으로 두면 -X main.commit 을 주입하지 않는다(build-dist.sh. 같은 소스면 어느 커밋에서 빌드해도 같은 해시). 기본 1.
# gotags: source 하기 전에 두면 go build -tags 로 넘긴다(build-server.sh 는 console. build-dist.sh 는 비워 둔다 — PC용 본 바이너리에는 콘솔 자산이 들어가지 않는다).
# 제공: root, GO, ver(plugin.json 의 version), commit(짧은 해시. 추적 파일이 바뀌어 있으면 -dirty), hash256, gobuild OS ARCH 출력 패키지
set -eu

GO="${GO:-go}"
if [ ! -x "$GO" ] && ! command -v "$GO" >/dev/null 2>&1; then
  echo "${prog:-build}: go 를 실행할 수 없다: $GO (GO=<go 실행 파일 경로> 로 지정한다)" >&2
  exit 1
fi
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

want_go=$(tr -d ' \r\n' < GOVERSION)
have_go=$("$GO" version | awk '{print $3}')
if [ "go$want_go" != "$have_go" ]; then
  echo "${prog:-build}: Go 버전 불일치: GOVERSION=go$want_go, 실제 $have_go (GOVERSION 과 같은 Go 를 GO=<경로> 로 지정한다)" >&2
  exit 1
fi

ver=$(sed -n 's/^[[:space:]]*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*$/\1/p' plugin/baton/.claude-plugin/plugin.json | sed -n 1p)
case $ver in
  ''|.*|*[!0-9A-Za-z._+-]*)
    echo "${prog:-build}: plugin.json 의 version 을 읽을 수 없거나 경로로 쓸 수 없다: '$ver'" >&2
    exit 1
    ;;
esac

# 커밋: BATON_COMMIT 으로 덮어쓸 수 있다(영숫자와 -). 기본은 HEAD 의 짧은 해시이고, 추적 파일에 변경이 있으면 -dirty 를 붙인다(재현되지 않는 빌드 표시).
commit=${BATON_COMMIT:-}
if [ -z "$commit" ]; then
  commit=$(git rev-parse --short=12 HEAD 2>/dev/null || echo unknown)
  if [ "$commit" != unknown ] && [ -n "$(git status --porcelain --untracked-files=no 2>/dev/null)" ]; then
    commit="$commit-dirty"
  fi
fi
case $commit in
  ''|*[!0-9A-Za-z-]*) echo "${prog:-build}: 커밋 표기가 올바르지 않다: '$commit'" >&2; exit 1 ;;
esac

if command -v sha256sum >/dev/null 2>&1; then
  hash256() { sha256sum "$@"; }
elif command -v shasum >/dev/null 2>&1; then
  hash256() { shasum -a 256 "$@"; }
else
  echo "${prog:-build}: sha256sum 또는 shasum 이 필요하다" >&2
  exit 1
fi

# gobuild OS ARCH 출력 패키지
gobuild() {
  if [ "${embed_commit:-1}" = 1 ]; then
    ldx="-X main.version=$ver -X main.commit=$commit"
  else
    ldx="-X main.version=$ver"
  fi
  CGO_ENABLED=0 GOOS=$1 GOARCH=$2 GOAMD64=v1 GOARM64=v8.0 GOFLAGS= GOWORK=off GOTOOLCHAIN=local \
    "$GO" build -trimpath -buildvcs=false ${gotags:+-tags "$gotags"} \
    -ldflags "-s -buildid= $ldx" -o "$3" "$4"
}
