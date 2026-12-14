#!/bin/sh
# 본 바이너리 5개를 빌드하고 SHA-256 매니페스트를 만든다(docs/DIST.md 11.2). 커밋 해시는 임베드하지 않는다(C-a, -X main.version 만).
# 같은 소스·같은 Go 버전(루트 GOVERSION)이면 어느 커밋에서 빌드해도 바이트가 같으므로, 매니페스트를 커밋해도 순환이 없다.
#   scripts/build-dist.sh --verify [--out DIR]   빌드해 커밋된 plugin/baton/dist.sha256 과 비교한다. 같으면 OK(0), 다르면 FAIL(1). 저장소 파일을 쓰지 않는다.
#   scripts/build-dist.sh [--out DIR]            빌드만 한다. 매니페스트는 DIR 안에 만들고 커밋된 것과의 차이를 보여 준다(저장소 파일을 덮어쓰지 않는다).
#   scripts/build-dist.sh --update               빌드 결과로 plugin/baton/dist.sha256 을 덮어쓴다(릴리스 때만).
# DIR 기본: --verify 는 임시 폴더(끝나면 지움), 그 밖에는 <저장소>/dist/<버전>. DIR 을 주면 바이너리 5개와 dist.sha256 이 그 안에 남는다.
# GO: go 경로(기본 PATH 의 go). 버전이 GOVERSION 과 다르면 실패한다. RELEASE=1: 작업 트리가 깨끗하고 main 일 때만 빌드한다.
# 버전은 plugin.json 의 version 이 단일 출처다. 빌드 태그는 쓰지 않는다(웹 콘솔 자산은 서버 바이너리에만 들어가므로 콘솔만 바뀌면 이 해시는 변하지 않는다). Windows 런처(libexec/baton.exe)는 scripts/build-launcher.sh 가 빌드한다.
prog=build-dist
embed_commit=0
gotags=
. "$(dirname "$0")/build-common.sh"

mode=build
out=
while [ $# -gt 0 ]; do
  case $1 in
    --verify) mode=verify ;;
    --update) mode=update ;;
    --out)
      [ $# -ge 2 ] || { echo "사용법: $0 [--verify|--update] [--out DIR]" >&2; exit 2; }
      out=$2; shift ;;
    *) echo "사용법: $0 [--verify|--update] [--out DIR]" >&2; exit 2 ;;
  esac
  shift
done

if [ "${RELEASE:-}" = 1 ]; then
  if [ -n "$(git status --porcelain)" ]; then
    echo "build-dist: RELEASE=1 인데 작업 트리에 변경이 있다" >&2
    exit 1
  fi
  branch=$(git rev-parse --abbrev-ref HEAD)
  if [ "$branch" != main ]; then
    echo "build-dist: RELEASE=1 은 main 에서만 빌드한다(현재 $branch)" >&2
    exit 1
  fi
fi

committed="$root/plugin/baton/dist.sha256"
if [ -z "$out" ]; then
  if [ "$mode" = verify ]; then
    out=$(mktemp -d)
    trap 'rm -rf "$out"' EXIT INT TERM
  else
    out="$root/dist/$ver"
  fi
fi
mkdir -p "$out"

names=
for t in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64; do
  os=${t%/*}
  arch=${t#*/}
  ext=""
  [ "$os" = windows ] && ext=".exe"
  name="baton-$os-$arch$ext"
  echo "build $name (version $ver)"
  gobuild "$os" "$arch" "$out/$name" ./cmd/baton
  names="$names $name"
done

# GNU sha256sum 출력 형식(해시, 공백 둘, 이름), 이름순 5줄, LF, 주석 없음(11.1).
(cd "$out" && hash256 $names) > "$out/dist.sha256"
cat "$out/dist.sha256"

case $mode in
  update)
    cp "$out/dist.sha256" "$committed"
    echo
    echo "매니페스트 갱신: $committed"
    echo "바이너리: $out (서버 ~/baton/dist/$ver/ 에 5개를 올리는 일은 이 스크립트가 하지 않는다. 수령 확인 뒤 매니페스트와 plugin.json 버전을 커밋한다.)"
    ;;
  verify)
    if diff -u "$committed" "$out/dist.sha256" >/dev/null; then
      echo
      echo "OK: 빌드 결과가 plugin/baton/dist.sha256 과 같다"
    else
      echo
      diff -u "$committed" "$out/dist.sha256" || true
      echo "FAIL: 빌드 결과가 plugin/baton/dist.sha256 과 다르다" >&2
      exit 1
    fi
    ;;
  *)
    echo
    if diff -u "$committed" "$out/dist.sha256" >/dev/null 2>&1; then
      echo "plugin/baton/dist.sha256 과 같다"
    else
      echo "plugin/baton/dist.sha256 과 다르다(저장소 파일은 건드리지 않았다. 갱신은 --update)"
    fi
    echo "산출물: $out"
    ;;
esac
