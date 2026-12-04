#!/bin/sh
# baton 설치 절차(docs/DIST.md 8.5)와 진단·재설치(8.4). 런처(libexec/baton)가 부른다. Linux·macOS 전용.
#   bootstrap.sh run session-start [--replace]|wait|bridge  종료 0=이미 있음, 11=이번에 설치함, 1=실패
#                                         session-start 는 실패 시 systemMessage JSON 1줄(24시간 1회)만 stdout 에 쓴다
#   bootstrap.sh check     [--data D] [--server U] [--ca-sha256 H]   진단(해시 재계산 포함)
#   bootstrap.sh reinstall [--data D] [--server U] [--ca-sha256 H]   현재 매니페스트의 본 바이너리만 다시 받아 잠금 안에서 교체
# stdout 에는 위에 적은 것 외에 쓰지 않는다. 상태는 DATA 에만 쓰고 ROOT 에는 쓰지 않는다.

DEFAULT_SERVER=https://127.0.0.1:7443
ALLOWED_NAMES='baton-darwin-amd64 baton-darwin-arm64 baton-linux-amd64 baton-linux-arm64 baton-windows-amd64.exe'

case $0 in
  */*) self_dir=${0%/*} ;;
  *) self_dir=. ;;
esac
ROOT=${CLAUDE_PLUGIN_ROOT:-$self_dir/..}
DATA=${BATON_DATA:-${CLAUDE_PLUGIN_DATA:-}}
# 우선순위: 인자 > BATON_* > CLAUDE_PLUGIN_OPTION_* > 기본값.
SERVER=${BATON_SERVER:-${CLAUDE_PLUGIN_OPTION_SERVER_URL:-$DEFAULT_SERVER}}
CASHA=${BATON_CA_SHA256:-${CLAUDE_PLUGIN_OPTION_CA_SHA256:-}}

# session-start 예산: 본 바이너리의 session-start 가 최대 10초 쓰므로 설치는 18초까지(훅 timeout 30초 안, 8.1).
BUDGET=18
BUDGET_OVERRIDE=${BATON_BOOTSTRAP_BUDGET:-}
KEEP_OLD=
NOPID_ID=
NOPID_I=0
KEEP_LOCK=
# bridge 모드면 1: 예산이 하드 상한이다(남은 예산이 3초 미만이면 받지 않고, 잠금 대기도 예산을 넘지 않는다).
BRIDGE=
STAGE=
DEADLINE_START=0
HAVE_LOCK=
LOCKDIR=
TMP1=
TMP2=
HASHTOOL=
PLAT=
SHA=
ERR_TEXT=
ERR_JSON=
ERR_CODE=
INSTALLED_NOW=
# session-start 가 런처의 --replace 로 부르면 1: SHA 가 맞아도 `version` 이 실행되지 않는 본 바이너리는 "없음"으로 보고 다시 받는다.
REPLACE=

# 실패 원인: 코드 -> ERR_TEXT(사람용 .bootstrap-error), ERR_JSON(ASCII 이스케이프, systemMessage용). @FP@ 는 인자 $2.
set_err() {
  ERR_CODE=$1
  case $1 in
    noconfig) ERR_TEXT='baton: server_url 또는 ca_sha256 미설정 또는 형식 오류. /plugin 설정 후 재시작'; ERR_JSON='baton: server_url \ub610\ub294 ca_sha256 \ubbf8\uc124\uc815 \ub610\ub294 \ud615\uc2dd \uc624\ub958. /plugin \uc124\uc815 \ud6c4 \uc7ac\uc2dc\uc791' ;;
    cafp) ERR_TEXT='baton: 서버가 준 ca.pem 지문이 설정값과 다름(받은 값 앞 12자 @FP@) 중간자 가능, 진행 안 함. 관리자에게 확인'; ERR_JSON='baton: \uc11c\ubc84\uac00 \uc900 ca.pem \uc9c0\ubb38\uc774 \uc124\uc815\uac12\uacfc \ub2e4\ub984(\ubc1b\uc740 \uac12 \uc55e 12\uc790 @FP@) \uc911\uac04\uc790 \uac00\ub2a5, \uc9c4\ud589 \uc548 \ud568. \uad00\ub9ac\uc790\uc5d0\uac8c \ud655\uc778' ;;
    shamismatch) ERR_TEXT='baton: 받은 바이너리 SHA 불일치, 설치 안 함'; ERR_JSON='baton: \ubc1b\uc740 \ubc14\uc774\ub108\ub9ac SHA \ubd88\uc77c\uce58, \uc124\uce58 \uc548 \ud568' ;;
    notfound) ERR_TEXT='baton: 서버에 이 버전 바이너리 없음(404). 관리자가 dist를 올렸는지 확인'; ERR_JSON='baton: \uc11c\ubc84\uc5d0 \uc774 \ubc84\uc804 \ubc14\uc774\ub108\ub9ac \uc5c6\uc74c(404). \uad00\ub9ac\uc790\uac00 dist\ub97c \uc62c\ub838\ub294\uc9c0 \ud655\uc778' ;;
    distdisabled) ERR_TEXT='baton: 서버의 dist가 꺼져 있음(dist_disabled). 관리자에게 확인'; ERR_JSON='baton: \uc11c\ubc84\uc758 dist\uac00 \uaebc\uc838 \uc788\uc74c(dist_disabled). \uad00\ub9ac\uc790\uc5d0\uac8c \ud655\uc778' ;;
    cago) ERR_TEXT='baton: 서버에 ca.pem 없음(ca_unavailable). 관리자에게 확인'; ERR_JSON='baton: \uc11c\ubc84\uc5d0 ca.pem \uc5c6\uc74c(ca_unavailable). \uad00\ub9ac\uc790\uc5d0\uac8c \ud655\uc778' ;;
    busy) ERR_TEXT='baton: 서버가 바쁨(429). 잠시 후 재시도'; ERR_JSON='baton: \uc11c\ubc84\uac00 \ubc14\uc068(429). \uc7a0\uc2dc \ud6c4 \uc7ac\uc2dc\ub3c4' ;;
    tls) ERR_TEXT='baton: TLS 검증 실패. 시계, server_url 호스트명이 인증서 SAN에 있는지 확인'; ERR_JSON='baton: TLS \uac80\uc99d \uc2e4\ud328. \uc2dc\uacc4, server_url \ud638\uc2a4\ud2b8\uba85\uc774 \uc778\uc99d\uc11c SAN\uc5d0 \uc788\ub294\uc9c0 \ud655\uc778' ;;
    net) ERR_TEXT='baton: 서버에 연결할 수 없음. server_url과 네트워크 확인'; ERR_JSON='baton: \uc11c\ubc84\uc5d0 \uc5f0\uacb0\ud560 \uc218 \uc5c6\uc74c. server_url\uacfc \ub124\ud2b8\uc6cc\ud06c \ud655\uc778' ;;
    notool) ERR_TEXT='baton: curl, wget 없음'; ERR_JSON='baton: curl, wget \uc5c6\uc74c' ;;
    nohash) ERR_TEXT='baton: sha256 도구 없음(sha256sum, shasum, openssl)'; ERR_JSON='baton: sha256 \ub3c4\uad6c \uc5c6\uc74c(sha256sum, shasum, openssl)' ;;
    unsupported) ERR_TEXT='baton: 지원하지 않는 OS 또는 아키텍처'; ERR_JSON='baton: \uc9c0\uc6d0\ud558\uc9c0 \uc54a\ub294 OS \ub610\ub294 \uc544\ud0a4\ud14d\ucc98' ;;
    manifest) ERR_TEXT='baton: dist.sha256에 이 플랫폼 항목이 없거나 형식 오류'; ERR_JSON='baton: dist.sha256\uc5d0 \uc774 \ud50c\ub7ab\ud3fc \ud56d\ubaa9\uc774 \uc5c6\uac70\ub098 \ud615\uc2dd \uc624\ub958' ;;
    lock) ERR_TEXT='baton: 다른 설치가 끝나지 않음'; ERR_JSON='baton: \ub2e4\ub978 \uc124\uce58\uac00 \ub05d\ub098\uc9c0 \uc54a\uc74c' ;;
    broken) ERR_TEXT='baton: 설치한 본 바이너리가 실행되지 않음. 재설치 필요'; ERR_JSON='baton: \uc124\uce58\ud55c \ubcf8 \ubc14\uc774\ub108\ub9ac\uac00 \uc2e4\ud589\ub418\uc9c0 \uc54a\uc74c. \uc7ac\uc124\uce58 \ud544\uc694' ;;
    other) ERR_TEXT='baton: 설치 실패'; ERR_JSON='baton: \uc124\uce58 \uc2e4\ud328' ;;
    *) ERR_TEXT='baton: 설치 실패'; ERR_JSON='baton: \uc124\uce58 \uc2e4\ud328' ;;
  esac
  case $ERR_TEXT in
    *@FP@*)
      ERR_TEXT=${ERR_TEXT%%@FP@*}$2${ERR_TEXT#*@FP@}
      ERR_JSON=${ERR_JSON%%@FP@*}$2${ERR_JSON#*@FP@}
      ;;
  esac
}

cleanup() {
  [ -z "$TMP1" ] || rm -f "$TMP1"
  [ -z "$TMP2" ] || rm -f "$TMP2"
  release_lock
}
trap cleanup EXIT
trap 'exit 1' INT TERM HUP

now() {
  _n=$(date +%s 2>/dev/null)
  case $_n in
    ''|*[!0-9]*) _n=0 ;;
  esac
  echo "$_n"
}

# norm_casha VALUE: ca_sha256 을 앞뒤 ASCII 공백(" \t\r\n\v\f")만 떼고 소문자로 만든다.
# 4구현(본 바이너리·Go 런처·sh)이 같은 정규화를 쓴다: 유니코드 공백(NBSP 등)은 떼지 않으므로 형식 오류가 된다.
# [:space:] 는 로케일에 따라 달라 쓰지 않는다.
norm_casha() {
  _v=$1
  _w1=$(printf '\t')
  _w2=$(printf '\r')
  _w3='
'
  _w4=$(printf '\v')
  _w5=$(printf '\f')
  while :; do
    case $_v in
      ' '*|"$_w1"*|"$_w2"*|"$_w3"*|"$_w4"*|"$_w5"*) _v=${_v#?} ;;
      *) break ;;
    esac
  done
  while :; do
    case $_v in
      *' '|*"$_w1"|*"$_w2"|*"$_w3"|*"$_w4"|*"$_w5") _v=${_v%?} ;;
      *) break ;;
    esac
  done
  printf '%s' "$_v" | LC_ALL=C tr 'A-Z' 'a-z'
}

# 실패 원인을 기록한다: fail <코드> [fp12]. 항상 1 을 돌려준다.
# 잠금 대기 시간초과(lock)는 실패가 아니라 다른 설치가 진행 중이라는 뜻이므로 .bootstrap-error 를 남기지 않는다(쿨다운 방지).
# DATA/bin 이 아직 없어도 쓸 수 있게 만든다(0700). 재설치 중에는 스테이징 디렉터리에 쓴다.
state_dir() {
  [ -n "$DATA" ] || return 1
  _sd=${STAGE:-$DATA/bin}
  if [ ! -d "$_sd" ]; then
    mkdir -p "$_sd" 2>/dev/null || return 1
    chmod 700 "$_sd" 2>/dev/null
  fi
  return 0
}

# cfg_key: 쿨다운이 같은 설정에 대한 것인지 가리는 키 "<server>|<ca_sha256>". Go 런처의 configKey 와 같은 정규화(서버 끝 '/' 제거, ca_sha256 정규화).
cfg_key() {
  _ks=$SERVER
  while :; do
    case $_ks in
      */) _ks=${_ks%/} ;;
      *) break ;;
    esac
  done
  printf '%s|%s' "$_ks" "$(norm_casha "$CASHA")"
}

fail() {
  set_err "$1" "${2:-}"
  # 둘째 줄은 기록 시각(epoch 초)이다: 쿨다운은 파일 mtime 이 아니라 이 값으로 판정한다.
  # 셋째 줄은 systemMessage 용 ASCII 이스케이프본(ERR_JSON)이다: 잠금 대기로 끝난 session-start 가 이 원인으로 안내한다.
  if [ "$1" != lock ] && state_dir; then
    printf '%s\n%s\n%s\n%s\n' "$ERR_TEXT" "$(now)" "$ERR_JSON" "$(cfg_key)" > "$_sd/.bootstrap-error" 2>/dev/null
  fi
  return 1
}

detect_hash() {
  if [ -n "$HASHTOOL" ]; then
    return 0
  fi
  if command -v sha256sum >/dev/null 2>&1; then
    HASHTOOL=sha256sum
  elif command -v shasum >/dev/null 2>&1; then
    HASHTOOL=shasum
  elif command -v openssl >/dev/null 2>&1; then
    HASHTOOL=openssl
  else
    return 1
  fi
}

# sha_of FILE: 소문자 hex 를 출력(도구가 없거나 읽기 실패면 빈 출력).
sha_of() {
  detect_hash || return 1
  case $HASHTOOL in
    sha256sum) sha256sum "$1" 2>/dev/null ;;
    shasum) shasum -a 256 "$1" 2>/dev/null ;;
    openssl) openssl dgst -sha256 -r "$1" 2>/dev/null ;;
  esac | {
    read -r _h _rest
    printf '%s' "$_h"
  }
}

detect_platform() {
  case $(uname -s 2>/dev/null) in
    Linux) _os=linux ;;
    Darwin) _os=darwin ;;
    *) return 1 ;;
  esac
  case $(uname -m 2>/dev/null) in
    x86_64|amd64) _arch=amd64 ;;
    arm64|aarch64) _arch=arm64 ;;
    *) return 1 ;;
  esac
  # Rosetta 아래의 x86_64 셸이면 실제 기계는 arm64 다.
  if [ "$_os" = darwin ] && [ "$_arch" = amd64 ] && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null)" = 1 ]; then
    _arch=arm64
  fi
  PLAT=$_os-$_arch
}

# manifest_sha: ROOT/dist.sha256 를 Go 파서와 같게 엄격하게 읽어 PLAT 의 SHA 를 SHA 에 둔다(11.1).
# 줄마다 `<소문자 hex 64자>` + 공백 둘(또는 공백+별표) + 허용 이름. 한 줄이라도 어긋나거나 이름이 겹치면 전체를 거부한다.
# CR 은 줄 끝 정확히 한 글자만 무시한다. 빈 줄은 건너뛰고 공백만 있는 줄은 거부한다. NUL 이 있으면 전체를 거부한다.
manifest_sha() {
  SHA=
  [ -r "$ROOT/dist.sha256" ] || return 1
  # NUL 이 든 매니페스트는 Go 파서처럼 통째로 거부한다(셸의 read 는 NUL 을 조용히 버린다).
  if [ -n "$(tr -cd '\000' < "$ROOT/dist.sha256" 2>/dev/null | tr '\000' x | head -c 1)" ]; then
    return 1
  fi
  _cr=$(printf '\r')
  _seen=
  _want=baton-$PLAT
  while IFS= read -r _line || [ -n "$_line" ]; do
    case $_line in
      *[[:cntrl:]]) _line=${_line%"$_cr"} ;;
    esac
    [ -n "$_line" ] || continue
    _h=${_line%% *}
    case $_h in
      *[!0-9a-f]*) return 1 ;;
    esac
    [ ${#_h} -eq 64 ] || return 1
    _n=${_line#"$_h"}
    case $_n in
      '  '*) _n=${_n#  } ;;
      ' *'*) _n=${_n# \*} ;;
      *) return 1 ;;
    esac
    case $_n in
      ''|*' '*) return 1 ;;
    esac
    case " $ALLOWED_NAMES " in
      *" $_n "*) ;;
      *) return 1 ;;
    esac
    case " $_seen " in
      *" $_n "*) return 1 ;;
    esac
    _seen="$_seen $_n"
    if [ "$_n" = "$_want" ]; then
      SHA=$_h
    fi
  done < "$ROOT/dist.sha256"
  [ -n "$SHA" ]
}

# ---- 잠금(8.3-3): bin/.install.lock/ 를 mkdir 로 얻고 안의 pid 파일에 "<pid> <epoch 초>" 한 줄 ----
# 시간 판정은 파일 mtime(find -mmin)이 아니라 이 파일 안의 epoch 로 한다.
LOCK_STALE_SECS=180
PS_OK=
STALE_N=0

# pid_alive PID: 살아 있으면 0. 다른 사용자의 프로세스도 살아 있다고 본다(kill -0 은 EPERM 을 죽음으로 오판한다).
# ps -p 를 못 쓰는 ps(busybox 등)면 자기 pid 도 못 보므로 그때만 kill -0 으로 물러난다.
pid_alive() {
  if [ -z "$PS_OK" ]; then
    PS_OK=0
    if command -v ps >/dev/null 2>&1 && ps -p "$$" >/dev/null 2>&1; then
      PS_OK=1
    fi
  fi
  if [ "$PS_OK" = 1 ]; then
    ps -p "$1" >/dev/null 2>&1
  else
    kill -0 "$1" 2>/dev/null
  fi
}

# lock_stale DIR WAITED: 낡았으면 0. 낡음 = 죽은 pid 이거나 기록한 epoch 로부터 180초 초과(pid 가 살아 있고 epoch 가 없으면 낡지 않음).
# pid 를 읽을 수 없으면(mkdir 직후 기록 전, 또는 쓰다 죽음) 기록 시각을 알 수 없으니 pid 없는 상태로 처음 관찰된 때부터 5초(WAITED 는 호출부 카운터) 지났을 때 낡았다고 본다.
# pid 가 읽히면 타이머를 지운다.
# 잠금 파일 형식은 3구현 공통 "<pid> <epoch 초>\n" 이다.
# 판단에 쓴 pid 파일 내용(한 줄)을 STALE_SEEN 에 둔다(회수 직전 다시 읽어 대조한다).
lock_stale() {
  _l=$1
  _line=
  if [ -r "$_l/pid" ]; then
    IFS= read -r _line < "$_l/pid" || :
  fi
  STALE_SEEN=$_line
  _pid=${_line%% *}
  _ep=
  case $_line in
    *' '*) _ep=${_line#* } ;;
  esac
  case $_pid in
    ''|*[!0-9]*) _pid= ;;
  esac
  case $_ep in
    ''|*[!0-9]*) _ep= ;;
  esac
  if [ -z "$_pid" ]; then
    # 5초는 이 잠금(같은 디렉터리)이 pid 없는 상태로 처음 관찰된 때부터 센다. 디렉터리가 바뀌었으면 다시 시작한다.
    _id=$(ls -di "$_l" 2>/dev/null)
    _id=${_id:-?}
    if [ "$_id" != "$NOPID_ID" ]; then
      NOPID_ID=$_id
      NOPID_I=${2:-0}
    fi
    [ $((${2:-0} - NOPID_I)) -ge 5 ]
    return
  fi
  NOPID_ID=
  if ! pid_alive "$_pid"; then
    return 0
  fi
  # 살아 있는 pid: epoch 가 없으면(옛 형식·깨짐) 낡지 않았다고 본다. 있으면 180초 초과일 때만 낡음.
  [ -n "$_ep" ] || return 1
  _n=$(now)
  [ "$_n" -gt 0 ] && [ $((_n - _ep)) -gt "$LOCK_STALE_SECS" ]
}

# acquire_lock MAXSEC: 얻으면 0. 낡은 잠금은 이름을 바꿔 치운다(둘이 동시에 치워도 새 잠금을 지우지 않는다).
# 낡다고 본 내용과 옮긴 디렉터리의 pid 파일 내용이 같을 때만 지운다. 다르면(그 사이 다른 설치가 회수·재획득했다)
# 원래 경로가 비어 있을 때만 되돌리고, 아니면 옮긴 것을 지우지 않고 남긴다(남의 잠금을 지우지 않는다).
acquire_lock() {
  _l=$DATA/bin/.install.lock
  _i=0
  NOPID_ID=
  while :; do
    if mkdir "$_l" 2>/dev/null; then
      printf '%s %s\n' "$$" "$(now)" > "$_l/pid"
      HAVE_LOCK=1
      LOCKDIR=$_l
      return 0
    fi
    if lock_stale "$_l" "$_i"; then
      _seen_line=$STALE_SEEN
      STALE_N=$((STALE_N + 1))
      _s=$_l.stale.$$.$STALE_N
      # 이미 있는 이름이면 mv 가 그 디렉터리 안으로 들어가므로 비어 있는 이름이 나올 때까지 카운터를 올린다.
      while [ -e "$_s" ] || [ -L "$_s" ]; do
        STALE_N=$((STALE_N + 1))
        _s=$_l.stale.$$.$STALE_N
      done
      if mv "$_l" "$_s" 2>/dev/null; then
        _moved=
        if [ -r "$_s/pid" ]; then
          IFS= read -r _moved < "$_s/pid" || :
        fi
        if [ "$_moved" = "$_seen_line" ]; then
          rm -rf "$_s"
        elif [ ! -e "$_l" ] && [ ! -L "$_l" ]; then
          mv "$_s" "$_l" 2>/dev/null
        fi
      fi
      _i=$((_i + 1))
    else
      sleep 1
      _i=$((_i + 1))
    fi
    [ "$_i" -le "$1" ] || return 1
  done
}

# 잠금 안 pid 가 자기 것일 때만 지운다(다른 설치가 회수해 다시 얻은 잠금을 지우지 않는다).
release_lock() {
  if [ -n "$HAVE_LOCK" ] && [ -n "$LOCKDIR" ]; then
    _mine=
    if [ -r "$LOCKDIR/pid" ]; then
      read -r _mine _rest < "$LOCKDIR/pid" || :
    fi
    if [ "$_mine" = "$$" ]; then
      rm -rf "$LOCKDIR"
    fi
  fi
  HAVE_LOCK=
}

# wait_lock_release MAXSEC: 잠금이 풀리거나 낡을 때까지 기다린다.
wait_lock_release() {
  _l=$DATA/bin/.install.lock
  _i=0
  NOPID_ID=
  while [ -d "$_l" ] && ! lock_stale "$_l" "$_i" && [ "$_i" -lt "$1" ]; do
    _i=$((_i + 1))
    sleep 1
  done
}

# ---- 내려받기 ----
# 남은 예산(초)을 계산한다. 예산 전체가 훅 timeout 안에 들도록 시도마다 다시 계산한다.
left_budget() {
  _lb=$BUDGET
  if [ "$DEADLINE_START" -gt 0 ]; then
    _lb=$((DEADLINE_START + BUDGET - $(now)))
  fi
  echo "$_lb"
}

# 받는 크기 상한: CA 1MiB, 본 바이너리 64MiB. 상한을 넘으면 받은 파일을 버린다.
MAX_CA=1048576
MAX_BIN=67108864

# too_big FILE MAX: 파일이 MAX 바이트보다 크면 0.
too_big() {
  [ -n "$(find "$1" -prune -size +"$2"c 2>/dev/null)" ]
}

# fetch_once URL OUT INSECURE KIND MAXTIME: 성공 0. 실패 원인은 fail 로 기록하고 1(재시도할 만하면 2).
fetch_once() {
  _url=$1
  _out=$2
  _insecure=$3
  _kind=$4
  _mt=$5
  _max=$MAX_BIN
  [ "$_kind" != ca ] || _max=$MAX_CA
  if command -v curl >/dev/null 2>&1; then
    # -f 대신 -w 로 상태 코드를 받아 오류 본문의 코드(not_found 등)를 읽는다. 재시도는 호출부가 예산 안에서 한다.
    # 리다이렉트는 따라가지 않는다(-L 없음). --max-filesize 는 알려진 길이·수신 중 초과를 끊고, 끝난 뒤 크기를 다시 본다.
    set -- -sS --tlsv1.2 --proto '=https' --noproxy '*' --connect-timeout 5 --max-time "$_mt" --max-filesize "$_max" -o "$_out" -w '%{http_code}'
    if [ "$_insecure" = 1 ]; then
      set -- "$@" -k
    else
      set -- "$@" --cacert "$DATA/ca.pem"
    fi
    _code=$(curl "$@" "$_url" 2>/dev/null)
    _rc=$?
    if [ $_rc -ne 0 ]; then
      case $_rc in
        35|51|53|54|58|59|60|64|66|77|80|82|83|90|91) fail tls; return 1 ;;
        63) fail other; return 1 ;;
        *) fail net; return 2 ;;
      esac
    fi
    if too_big "$_out" "$_max"; then
      fail other
      return 1
    fi
    [ "$_code" = 200 ] && return 0
    _body=$(head -c 4096 "$_out" 2>/dev/null)
    case $_body in
      *dist_disabled*) fail distdisabled ;;
      *ca_unavailable*) fail cago ;;
      *busy*) fail busy ;;
      *not_found*) fail notfound ;;
      *)
        case $_code in
          404) if [ "$_kind" = ca ]; then fail cago; else fail notfound; fi ;;
          429) fail busy ;;
          *) fail other ;;
        esac
        ;;
    esac
    return 1
  elif command -v wget >/dev/null 2>&1; then
    # wget 에는 크기 상한 옵션이 없어 stdout 을 head -c 로 자른다. 리다이렉트는 따라가지 않는다.
    # 총 시간 상한은 timeout 이 있을 때만 건다(-T 는 읽기 단위 제한이다).
    _wt=30
    [ "$_mt" -lt "$_wt" ] && _wt=$_mt
    set -- -q --no-proxy --max-redirect=0 -T "$_wt" -t 1 -O -
    if [ "$_insecure" = 1 ]; then
      set -- "$@" --no-check-certificate
    else
      set -- "$@" "--ca-certificate=$DATA/ca.pem"
    fi
    _to=
    if command -v timeout >/dev/null 2>&1; then
      _to="timeout $_mt"
    fi
    rm -f "$_out.rc"
    { $_to wget "$@" "$_url" 2>/dev/null; echo $? > "$_out.rc"; } | head -c $((_max + 1)) > "$_out"
    _rc=
    if [ -r "$_out.rc" ]; then
      read -r _rc < "$_out.rc"
    fi
    rm -f "$_out.rc"
    if too_big "$_out" "$_max"; then
      fail other
      return 1
    fi
    case $_rc in
      0) return 0 ;;
      5) fail tls; return 1 ;;
      8) if [ "$_kind" = ca ]; then fail cago; else fail notfound; fi; return 1 ;;
      *) fail net; return 2 ;;
    esac
  fi
  fail notool
}

# fetch URL OUT INSECURE KIND: 최대 2번 시도하되 남은 예산(최대 120초)을 넘지 않는다.
fetch() {
  _try=0
  while :; do
    _left=$(left_budget)
    if [ "$_left" -lt 3 ]; then
      # 예산이 거의 없으면 마지막 오류를 유지하고 포기한다(첫 시도는 최소 3초 보장).
      # bridge 는 예산이 상한이다: 3초가 안 남았으면 받지 않는다(원인은 기록하지 않는다. 다른 설치를 기다리다 시간이 다 된 것이다).
      if [ -n "$BRIDGE" ]; then
        [ "$_try" -eq 0 ] && fail lock
        return 1
      fi
      [ "$_try" -eq 0 ] || return 1
      _left=3
    fi
    [ "$_left" -le 120 ] || _left=120
    fetch_once "$1" "$2" "$3" "$4" "$_left"
    _r=$?
    [ "$_r" -eq 2 ] || return $_r
    _try=$((_try + 1))
    [ "$_try" -lt 2 ] || return 1
  done
}

# ---- 설치(8.5) ----
# 설치 대상 파일이 이미 있고 SHA 가 매니페스트와 같을 때만 "이미 있음"으로 본다(다르면 새로 받는다). 빠른 경로(런처)는 해시를 보지 않는다.
bin_installed() {
  [ -f "$BINDIR/baton" ] && [ -x "$BINDIR/baton" ] && [ "$(sha_of "$BINDIR/baton")" = "$SHA" ] || return 1
  [ -z "$REPLACE" ] || version_ok "$BINDIR/baton"
}

# 본 바이너리의 `version` 이 5초(BATON_VERSION_TIMEOUT) 안에 종료 0 으로 끝나는지. stdin 은 /dev/null, 출력은 버린다.
# 런처(libexec/baton)의 version_ok 와 같은 방식이다.
version_ok() {
  "$1" version </dev/null >/dev/null 2>&1 &
  _vp=$!
  _vt=${BATON_VERSION_TIMEOUT:-5}
  case $_vt in
    ''|*[!0-9]*) _vt=5 ;;
  esac
  # 감시 서브셸은 TERM 을 받으면 자기 sleep 도 거두고 끝난다(고아 sleep 이 남지 않게).
  ( sleep "$_vt" & _vs=$!; trap 'kill "$_vs" 2>/dev/null; exit 0' TERM; wait "$_vs" && kill -9 "$_vp" ) >/dev/null 2>&1 </dev/null &
  _vw=$!
  wait "$_vp" 2>/dev/null
  _vr=$?
  kill "$_vw" 2>/dev/null
  wait "$_vw" 2>/dev/null
  return $_vr
}

install_inner() {
  INSTALLED_NOW=
  DEADLINE_START=$(now)
  if [ -z "$DATA" ] || [ -z "$CASHA" ]; then
    fail noconfig
    return 1
  fi
  case $SERVER in
    https://?*) ;;
    *) fail noconfig; return 1 ;;
  esac
  CASHA=$(norm_casha "$CASHA")
  case $CASHA in
    *[!0-9a-f]*) fail noconfig; return 1 ;;
  esac
  [ ${#CASHA} -eq 64 ] || { fail noconfig; return 1; }
  mkdir -p "$DATA/bin" 2>/dev/null || { fail other; return 1; }
  chmod 700 "$DATA/bin" 2>/dev/null
  # 재설치(STAGE)는 새 파일을 스테이징 디렉터리에 완성한 뒤에야 bin 을 바꾼다. 잠금·임시 파일은 실제 bin 에 둔다.
  BB=${STAGE:-$DATA/bin}
  detect_hash || { fail nohash; return 1; }
  detect_platform || { fail unsupported; return 1; }
  if [ "$(cat "$BB/platform" 2>/dev/null)" != "$PLAT" ]; then
    printf '%s\n' "$PLAT" > "$BB/platform.$$" && mv "$BB/platform.$$" "$BB/platform"
  fi
  manifest_sha || { fail manifest; return 1; }
  BINDIR=$BB/v/$SHA
  if bin_installed; then
    return 0
  fi
  _wait=$((DEADLINE_START + BUDGET - $(now)))
  [ "$_wait" -ge 1 ] || _wait=1
  if [ "$DEADLINE_START" -eq 0 ]; then
    _wait=$BUDGET
  fi
  # bridge: acquire_lock 은 MAXSEC+1 번 쉬므로 하나 줄여 예산을 넘지 않게 한다.
  if [ -n "$BRIDGE" ]; then
    _wait=$((_wait - 1))
    [ "$_wait" -ge 0 ] || _wait=0
  fi
  if ! acquire_lock "$_wait"; then
    # 다른 설치가 끝났을 수 있으니 결과만 확인한다.
    if bin_installed; then
      return 0
    fi
    fail lock
    return 1
  fi
  if bin_installed; then
    return 0
  fi
  if ! command -v curl >/dev/null 2>&1 && ! command -v wget >/dev/null 2>&1; then
    fail notool
    return 1
  fi
  _base=${SERVER%/}
  # ca.pem: 없거나 해시가 다르면 검증 없이 받아 지문을 대조한다.
  if [ ! -f "$DATA/ca.pem" ] || [ "$(sha_of "$DATA/ca.pem")" != "$CASHA" ]; then
    TMP1=$(mktemp "$DATA/bin/.tmp-XXXXXX") || { fail other; return 1; }
    fetch "$_base/dist/ca.pem" "$TMP1" 1 ca || return 1
    _got=$(sha_of "$TMP1")
    if [ "$_got" != "$CASHA" ]; then
      fail cafp "${_got%"${_got#????????????}"}"
      return 1
    fi
    chmod 644 "$TMP1"
    mv "$TMP1" "$DATA/ca.pem" || { fail other; return 1; }
    TMP1=
  fi
  # 본 바이너리: 설치한 CA 로 핀해 받고, 같은 디렉터리 임시 파일에서 SHA 를 검증한 뒤 rename 한다.
  TMP2=$(mktemp "$DATA/bin/.tmp-XXXXXX") || { fail other; return 1; }
  fetch "$_base/dist/sha256/$SHA" "$TMP2" 0 bin || return 1
  _got=$(sha_of "$TMP2")
  if [ "$_got" != "$SHA" ]; then
    fail shamismatch
    return 1
  fi
  chmod 755 "$TMP2"
  mkdir -p "$BINDIR" || { fail other; return 1; }
  mv "$TMP2" "$BINDIR/baton" || { fail other; return 1; }
  TMP2=
  rm -f "$BB/.bootstrap-error" "$BB/.bootstrap-notice"
  for _o in "$DATA"/bin.old-*; do
    if [ -e "$_o" ] && [ "$_o" != "$KEEP_OLD" ]; then
      rm -rf "$_o"
    fi
  done
  INSTALLED_NOW=1
  # 다음 session-start 가 설치 완료 안내를 한 번 내도록 표식을 남긴다(수동 reinstall 의 스테이징 중에는 남기지 않는다).
  # 특수 내장(:)의 리디렉션 실패는 dash 에서 셸을 끝낸다(그룹 { } 로도 못 막는다). 서브셸에서 쓰고 실패를 삼킨다.
  [ -n "$STAGE" ] || ( : > "$BB/.just-installed" ) 2>/dev/null || :
  return 0
}

install() {
  install_inner
  _rc=$?
  [ -z "$TMP1" ] || { rm -f "$TMP1"; TMP1=; }
  [ -z "$TMP2" ] || { rm -f "$TMP2"; TMP2=; }
  # 재설치는 성공해도 교체·확인이 끝날 때까지 잠금을 쥐고 간다(KEEP_LOCK). 실패하면 항상 푼다.
  if [ "$_rc" -ne 0 ] || [ -z "$KEEP_LOCK" ]; then
    release_lock
  fi
  return $_rc
}

# recent_epoch FILE LINE SECS: FILE 의 LINE 번째 줄이 epoch 초이고 지금으로부터 0 이상 SECS 미만이면 0.
# 파일 mtime 은 보지 않는다. 줄이 없거나 숫자가 아니거나 미래 시각이면 1.
recent_epoch() {
  [ -r "$1" ] || return 1
  _e=$(sed -n "${2}p" "$1" 2>/dev/null)
  case $_e in
    ''|*[!0-9]*) return 1 ;;
  esac
  [ ${#_e} -le 12 ] || return 1
  _n=$(now)
  [ "$_n" -ge "$_e" ] && [ $((_n - _e)) -lt "$3" ]
}

# session-start 실패 안내: .bootstrap-notice 에 적힌 epoch 가 24시간 안이면 건너뛰고, 아니면 systemMessage 1줄을 내고 지금 epoch 를 적는다.
print_notice() {
  _f=
  if state_dir; then
    _f=$_sd/.bootstrap-notice
    if recent_epoch "$_f" 1 86400; then
      return 0
    fi
  fi
  printf '{"systemMessage":"%s. /baton:doctor"}\n' "$ERR_JSON"
  if [ -n "$_f" ]; then
    printf '%s\n' "$(now)" > "$_f" 2>/dev/null
  fi
}

# adopt_new_error SINCE: .bootstrap-error 의 기록 시각(둘째 줄)이 SINCE(epoch 초) 이후이고 셋째 줄(ERR_JSON)이 있으면
# 그 원인을 ERR_JSON 에 올리고 0. 대기를 시작하기 전부터 있던 기록은 새 원인이 아니다.
adopt_new_error() {
  [ -n "$DATA" ] && [ -r "$DATA/bin/.bootstrap-error" ] || return 1
  _ae=$(sed -n 2p "$DATA/bin/.bootstrap-error" 2>/dev/null)
  case $_ae in
    ''|*[!0-9]*) return 1 ;;
  esac
  [ ${#_ae} -le 12 ] && [ "$_ae" -ge "$1" ] || return 1
  _aj=$(sed -n 3p "$DATA/bin/.bootstrap-error" 2>/dev/null)
  case $_aj in
    ''|*'"'*) return 1 ;;
  esac
  ERR_JSON=$_aj
}

cmd_run() {
  case ${1:-} in
    session-start)
      BUDGET=${BUDGET_OVERRIDE:-18}
      _ss=$(now)
      [ "${2:-}" != --replace ] || REPLACE=1
      # 쿨다운: 같은 설정(server_url·ca_sha256)으로 직전 설치가 5분 안에 실패했으면 네트워크를 쓰지 않고 그 원인으로 안내만 한다
      # (서버가 죽었을 때 세션을 열 때마다 시간 초과를 되풀이하지 않게 한다). 설정을 고쳤으면(키가 다르면) 바로 다시 시도한다.
      # 설치 잠금 대기 전에 보므로 다른 설치가 진행 중이어도 기다리지 않는다. check·reinstall 은 이 쿨다운을 무시한다.
      if [ -n "$DATA" ] && recent_epoch "$DATA/bin/.bootstrap-error" 2 300 &&
        [ "$(sed -n 4p "$DATA/bin/.bootstrap-error" 2>/dev/null)" = "$(cfg_key)" ]; then
        adopt_new_error 0 && print_notice
        exit 1
      fi
      # 설치 성공은 .bootstrap-notice 를 지우므로 replace 모드에서는 미리 읽어 둔다(아래 broken 안내의 24시간 1회 규칙).
      _oldn=
      if [ -n "$REPLACE" ] && state_dir && recent_epoch "$_sd/.bootstrap-notice" 1 86400; then
        _oldn=$(sed -n 1p "$_sd/.bootstrap-notice" 2>/dev/null)
      fi
      if install; then
        # 바꿔 받은 뒤에도 실행되지 않으면 실패로 안내한다(같은 SHA 라 다시 받아도 소용없는 경우: 다른 아키텍처 등).
        if [ -n "$REPLACE" ] && ! version_ok "$BINDIR/baton"; then
          fail broken
          if [ -n "$_oldn" ]; then
            printf '%s\n' "$_oldn" > "$_sd/.bootstrap-notice" 2>/dev/null
          else
            print_notice
          fi
          exit 1
        fi
        [ -n "$INSTALLED_NOW" ] && exit 11
        exit 0
      fi
      # 잠금 대기 시간초과는 실패가 아니라 다른 설치가 진행 중이라는 뜻이다: 안내하지 않고(24시간 억제도 하지 않고) 끝낸다.
      # 다만 기다리는 동안 잠금을 쥔 설치(bridge 등)가 실패해 새 원인을 기록했으면 그 원인으로 안내한다(사용자 안내가 0개가 되지 않게).
      if [ "$ERR_CODE" != lock ] || adopt_new_error "$_ss"; then
        print_notice
      fi
      exit 1
      ;;
    wait)
      BUDGET=${BUDGET_OVERRIDE:-120}
      # 설치 잠금이 풀리기를 최대 60초 기다린다(다른 설치가 끝났을 수 있다).
      if [ -n "$DATA" ] && [ -d "$DATA/bin" ]; then
        wait_lock_release 60
      fi
      # 쿨다운: 직전 설치 실패(.bootstrap-error 둘째 줄의 epoch)가 5분 이내면 네트워크를 쓰지 않고 끝낸다.
      # 잠금 대기 뒤에 본다: 기다리는 동안 다른 설치가 성공했으면 .bootstrap-error 가 지워져 있고, 실패했으면 그 직후라 쿨다운이 걸린다.
      # Stop·PostToolUse 마다 뜨는 wait 가 서버 불통 때 연결 시도를 되풀이하지 않게 한다. check·reinstall 은 무시하고, session-start 는 같은 설정일 때만 같은 쿨다운을 쓴다(아래 session-start 분기).
      if [ -n "$DATA" ] && recent_epoch "$DATA/bin/.bootstrap-error" 2 300; then
        exit 1
      fi
      if install; then
        [ -n "$INSTALLED_NOW" ] && exit 11
        exit 0
      fi
      exit 1
      ;;
    bridge)
      # MCP bridge 가 본 바이너리 없이 떴을 때의 설치다. 총 15초(BATON_BOOTSTRAP_BUDGET) 안에서 잠금이 풀리기를 기다린 뒤(훅이 받는 중일 수 있다)
      # 쿨다운(직전 실패 30초)이 아니면 직접 받는다. 15초는 상한이다(남은 예산이 3초 미만이면 받지 않는다).
      # session-start 의 잠금 대기(18초)보다 짧아야 bridge 가 잠금을 쥔 채 실패해도 session-start 가 그 원인을 안내할 수 있다.
      # 런처의 version 확인(5초)을 더해도 20초 안이다. 쿨다운이 30초인 것은 실패 직후의 /mcp 재연결 재시도를 막지 않으려는 것이다.
      # stdout 은 MCP 채널이라 아무것도 쓰지 않고 실패 안내(.bootstrap-notice)도 내지 않는다.
      # 실패 원인은 .bootstrap-error 에 남는다. 종료 0=이미 있음, 11=이번에 설치함, 1=실패.
      BRIDGE=1
      _bt=${BATON_BOOTSTRAP_BUDGET:-15}
      case $_bt in
        ''|*[!0-9]*) _bt=15 ;;
      esac
      _bs=$(now)
      if [ -n "$DATA" ] && [ -d "$DATA/bin" ]; then
        wait_lock_release "$_bt"
      fi
      if [ -n "$DATA" ] && recent_epoch "$DATA/bin/.bootstrap-error" 2 30; then
        exit 1
      fi
      BUDGET=$((_bt - $(now) + _bs))
      [ "$BUDGET" -ge 1 ] || exit 1
      if install; then
        [ -n "$INSTALLED_NOW" ] && exit 11
        exit 0
      fi
      exit 1
      ;;
    *)
      echo "bootstrap.sh: run 하위 명령 오류: ${1:-}" >&2
      exit 1
      ;;
  esac
}

# 공통 인자: --data --server --ca-sha256 (환경 값을 덮어쓴다). 빈 값은 미설정으로 본다.
parse_args() {
  while [ $# -gt 0 ]; do
    case $1 in
      --data|--server|--ca-sha256)
        [ $# -ge 2 ] || { echo "bootstrap.sh: $1 값이 없다" >&2; exit 1; }
        if [ -n "$2" ]; then
          case $1 in
            --data) DATA=$2 ;;
            --server) SERVER=$2 ;;
            --ca-sha256) CASHA=$2 ;;
          esac
        fi
        shift 2
        ;;
      *)
        echo "bootstrap.sh: 알 수 없는 인자: $1" >&2
        exit 1
        ;;
    esac
  done
}

# ---- check: 진단 ----
CHECK_BAD=0
ok() { printf 'OK    %s\n' "$*"; }
bad() { printf 'FAIL  %s\n' "$*"; CHECK_BAD=1; }

cmd_check() {
  parse_args "$@"
  echo "ROOT=$ROOT"
  echo "DATA=${DATA:-(미설정)}"
  echo "server_url=$SERVER"
  if [ -z "$DATA" ]; then
    bad "DATA 경로를 알 수 없다(--data 또는 CLAUDE_PLUGIN_DATA)"
    exit 1
  fi
  case $SERVER in
    https://?*) ok "server_url 형식" ;;
    *) bad "server_url 은 https:// 로 시작해야 한다" ;;
  esac
  _ca=$(norm_casha "$CASHA")
  _cfg=1
  case $_ca in
    ''|*[!0-9a-f]*) _cfg= ;;
  esac
  if [ -n "$_cfg" ] && [ ${#_ca} -eq 64 ]; then
    ok "ca_sha256 설정됨(앞 12자 ${_ca%"${_ca#????????????}"})"
  else
    _cfg=
    bad "ca_sha256 미설정 또는 형식 오류(64자 hex)"
  fi
  if command -v curl >/dev/null 2>&1; then
    ok "내려받기 도구: curl"
  elif command -v wget >/dev/null 2>&1; then
    ok "내려받기 도구: wget"
  else
    bad "curl·wget 없음"
  fi
  if detect_hash; then
    ok "해시 도구: $HASHTOOL"
  else
    bad "sha256 도구 없음(sha256sum, shasum, openssl)"
  fi
  if detect_platform; then
    ok "플랫폼: $PLAT"
  else
    bad "지원하지 않는 OS 또는 아키텍처: $(uname -s) $(uname -m)"
    exit 1
  fi
  if [ -f "$DATA/bin/platform" ] && [ "$(cat "$DATA/bin/platform")" = "$PLAT" ]; then
    ok "bin/platform = $PLAT"
  else
    bad "bin/platform 이 없거나 다름(설치 전이면 정상)"
  fi
  if manifest_sha; then
    ok "dist.sha256 baton-$PLAT = $SHA"
  else
    bad "dist.sha256 에 baton-$PLAT 항목이 없거나 형식 오류: $ROOT/dist.sha256"
  fi
  if [ -f "$DATA/ca.pem" ]; then
    _got=$(sha_of "$DATA/ca.pem")
    if [ -n "$_cfg" ] && [ "$_got" = "$_ca" ]; then
      ok "ca.pem 지문이 ca_sha256 과 같다"
    else
      bad "ca.pem 지문(${_got:-계산 실패})이 ca_sha256 과 다르다"
    fi
  else
    bad "DATA/ca.pem 없음"
  fi
  _binbad=
  if [ -n "$SHA" ]; then
    _b=$DATA/bin/v/$SHA/baton
    if [ -f "$_b" ]; then
      _got=$(sha_of "$_b")
      if [ "$_got" = "$SHA" ]; then
        ok "본 바이너리 해시 일치: $_b"
      else
        bad "본 바이너리 해시 불일치(실제 ${_got:-계산 실패}): $_b"
        _binbad=1
      fi
      if [ "$_got" != "$SHA" ]; then
        echo "      (해시가 다른 바이너리는 실행하지 않는다)"
      elif [ -x "$_b" ]; then
        if _v=$("$_b" version 2>&1); then
          ok "본 바이너리 실행: $(printf '%s' "$_v" | head -n 1)"
        else
          bad "본 바이너리 실행 실패: $(printf '%s' "$_v" | head -n 1)"
          _binbad=1
        fi
      else
        bad "본 바이너리에 실행 권한이 없다"
        _binbad=1
      fi
    else
      bad "본 바이너리 없음: $_b"
      _binbad=1
    fi
  fi
  if [ -s "$DATA/bin/.bootstrap-error" ]; then
    echo "마지막 설치 실패: $(head -n 1 "$DATA/bin/.bootstrap-error")"
  fi
  if [ -n "$_binbad" ]; then
    echo "본 바이너리 문제는 'launcher reinstall' 로 다시 설치한다."
  fi
  exit $CHECK_BAD
}

# ---- reinstall: 새 파일을 스테이징에 완성한 뒤 대상 파일만 바꾼다(8.4) ----
# 내려받기·검증이 끝나기 전에는 bin 을 건드리지 않는다. 교체·version 실행 확인은 모두 설치 잠금 안에서 하고,
# 확인에 실패하면 옛 파일을 되돌린다. 현재 매니페스트의 v/<sha> 와 platform 만 bin.old-<시각>/ 으로 옮기고
# 다른 v/<sha>·ca 상태·잠금은 건드리지 않는다.

# reinstall_rollback: 새로 둔 v/<sha>·platform 을 치우고 옮겨 둔 옛 것을 되돌린다.
reinstall_rollback() {
  rm -rf "$DATA/bin/v/$SHA"
  if [ -n "$_had_v" ]; then
    mv "$_old/v/$SHA" "$DATA/bin/v/$SHA"
  fi
  rm -f "$DATA/bin/platform"
  if [ -n "$_had_plat" ]; then
    mv "$_old/platform" "$DATA/bin/platform"
  fi
  rmdir "$_old/v" "$_old" 2>/dev/null
}

cmd_reinstall() {
  parse_args "$@"
  BUDGET=${BUDGET_OVERRIDE:-120}
  if [ -z "$DATA" ]; then
    echo "DATA 경로를 알 수 없다(--data 또는 CLAUDE_PLUGIN_DATA)" >&2
    exit 1
  fi
  _stamp=$(date +%Y%m%d%H%M%S 2>/dev/null)
  _old=$DATA/bin.old-$_stamp-$$
  KEEP_OLD=$_old
  STAGE=$DATA/bin.new-$$
  KEEP_LOCK=1
  rm -rf "$STAGE"
  mkdir -p "$STAGE" || { echo "스테이징 디렉터리를 만들지 못했다: $STAGE" >&2; exit 1; }
  chmod 700 "$STAGE" 2>/dev/null
  if install; then
    # 새 파일이 스테이징에 완성됐고 잠금을 쥐고 있다. 대상 파일만 바꾼다(같은 DATA 안이라 rename 이다).
    _b=$DATA/bin/v/$SHA/baton
    _had_v=
    _had_plat=
    if ! mkdir -p "$_old/v" "$DATA/bin/v"; then
      rm -rf "$STAGE"
      echo "디렉터리를 만들지 못했다: $_old" >&2
      exit 1
    fi
    if [ -e "$DATA/bin/v/$SHA" ] || [ -L "$DATA/bin/v/$SHA" ]; then
      if ! mv "$DATA/bin/v/$SHA" "$_old/v/$SHA"; then
        rm -rf "$STAGE"
        echo "옛 본 바이너리를 옮기지 못했다: $DATA/bin/v/$SHA" >&2
        exit 1
      fi
      _had_v=1
    fi
    if [ -e "$DATA/bin/platform" ] || [ -L "$DATA/bin/platform" ]; then
      if ! mv "$DATA/bin/platform" "$_old/platform"; then
        reinstall_rollback
        rm -rf "$STAGE"
        echo "옛 platform 을 옮기지 못했다" >&2
        exit 1
      fi
      _had_plat=1
    fi
    if ! mv "$STAGE/v/$SHA" "$DATA/bin/v/$SHA" || ! mv "$STAGE/platform" "$DATA/bin/platform"; then
      reinstall_rollback
      rm -rf "$STAGE"
      echo "새 파일로 바꾸지 못했다. 옛 파일을 되돌렸다" >&2
      exit 1
    fi
    if ! _v=$("$_b" version 2>&1); then
      reinstall_rollback
      rm -rf "$STAGE"
      echo "재설치했지만 본 바이너리 실행에 실패해 옛 파일을 되돌렸다: $(printf '%s' "$_v" | head -n 1)"
      exit 1
    fi
    rm -f "$DATA/bin/.bootstrap-error" "$DATA/bin/.bootstrap-notice"
    rm -rf "$STAGE"
    STAGE=
    # 옮긴 것이 없으면 빈 백업 디렉터리를 남기지 않는다.
    rmdir "$_old/v" "$_old" 2>/dev/null
    echo "재설치 완료: $_b"
    echo "본 바이너리: $(printf '%s' "$_v" | head -n 1)"
    echo "세션을 다시 시작해야 새 바이너리가 쓰인다."
    exit 0
  fi
  _err=$ERR_TEXT
  rm -rf "$STAGE"
  echo "재설치 실패: ${_err:-원인 불명}"
  exit 1
}

case ${1:-} in
  run) shift; cmd_run "$@" ;;
  check) shift; cmd_check "$@" ;;
  reinstall) shift; cmd_reinstall "$@" ;;
  *)
    echo "usage: bootstrap.sh run session-start|wait | check | reinstall" >&2
    exit 1
    ;;
esac
