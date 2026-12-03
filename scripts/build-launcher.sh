#!/bin/sh
# Windows 런처(cmd/baton-launcher)를 plugin/baton/libexec/baton.exe 로 빌드하고 SHA-256 을
# scripts/launcher.sha256 에 기록한다(DIST.md 10.5). 런처는 드물게만 다시 빌드한다.
#   GO=/path/to/go scripts/build-launcher.sh            빌드 + 기록
#   GO=/path/to/go scripts/build-launcher.sh --verify   다시 빌드해 커밋된 exe·기록과 바이트 단위로 대조(쓰지 않음)
# GO 는 환경변수로만 받는다(개인 경로 기본값 없음). Go 버전은 cmd/baton-launcher/GOVERSION 과 같아야 한다.
set -eu

mode=build
case "${1:-}" in
  "") ;;
  --verify) mode=verify ;;
  *) echo "사용법: GO=<go 경로> $0 [--verify]" >&2; exit 2 ;;
esac

: "${GO:?GO 환경변수로 go 실행 파일 경로를 지정한다}"
root=$(cd "$(dirname "$0")/.." && pwd)
src=cmd/baton-launcher
exe=plugin/baton/libexec/baton.exe
rec=scripts/launcher.sha256

want=$(tr -d ' \r\n' < "$root/$src/GOVERSION")
have=$("$GO" version | awk '{print $3}')
if [ "go$want" != "$have" ]; then
  echo "Go 버전 불일치: $src/GOVERSION=go$want, 실제 $have" >&2
  exit 1
fi

# 런처 버전 문자열의 단일 출처는 main.go 의 기본값이다.
ver=$(sed -n 's/^var launcherVersion = "\(.*\)"$/\1/p' "$root/$src/main.go")
[ -n "$ver" ] || { echo "main.go 에서 launcherVersion 을 읽지 못함" >&2; exit 1; }

hash256() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print $1}'
  else shasum -a 256 "$1" | awk '{print $1}'; fi
}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM

cd "$root"
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 GOAMD64=v1 GOFLAGS= GOWORK=off GOTOOLCHAIN=local \
  "$GO" build -trimpath -buildvcs=false \
  -ldflags "-s -buildid= -X main.launcherVersion=$ver" \
  -o "$tmp/baton.exe" "./$src"
sha=$(hash256 "$tmp/baton.exe")
size=$(wc -c < "$tmp/baton.exe" | tr -d ' ')

if [ "$mode" = verify ]; then
  [ -f "$exe" ] || { echo "$exe 가 없다" >&2; exit 1; }
  if ! cmp -s "$tmp/baton.exe" "$exe"; then
    echo "불일치: 재빌드 결과($sha)가 커밋된 $exe ($(hash256 "$exe"))와 다르다" >&2
    exit 1
  fi
  if [ "$(cat "$rec" 2>/dev/null)" != "$sha  $exe" ]; then
    echo "불일치: $rec 의 기록이 재빌드 SHA($sha)와 다르다" >&2
    exit 1
  fi
  echo "verify OK launcher=$ver $sha $size bytes"
  exit 0
fi

mkdir -p "$(dirname "$exe")"
mv "$tmp/baton.exe" "$exe"
printf '%s  %s\n' "$sha" "$exe" > "$rec"
echo "launcher=$ver $sha $size bytes -> $exe"
