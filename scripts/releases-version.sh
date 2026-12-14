#!/bin/sh
# internal/console/static/releases.json 맨 앞 항목의 version(= 서버 버전)을 출력한다. build-server.sh 와 시험(TestReleasesScriptVersion)이 쓴다.
# 한 줄 JSON 이어도 첫 "version" 키만 뽑는다(키 순서: 항목의 version 이 먼저). 형식이 X.Y.Z 가 아니면 실패한다.
set -eu
f="$(cd "$(dirname "$0")/.." && pwd)/internal/console/static/releases.json"
v=$(grep -o '"version"[[:space:]]*:[[:space:]]*"[^"]*"' "$f" | sed -n 1p | sed 's/.*:[[:space:]]*"\(.*\)"$/\1/')
case $v in
  [0-9]*.[0-9]*.[0-9]*) ;;
  *) echo "releases-version: 맨 앞 version 을 읽을 수 없다: '$v'" >&2; exit 1 ;;
esac
printf '%s' "$v" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' || { echo "releases-version: X.Y.Z 형식이 아니다: '$v'" >&2; exit 1; }
printf '%s\n' "$v"
