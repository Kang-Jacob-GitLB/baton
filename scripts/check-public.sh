#!/bin/sh
# 공개 전 검사: 저장소의 추적 파일(git ls-files, 바이너리 포함) 전체가 공개 GitHub 저장소로 나가도 되는지 본다.
# 이 저장소 전체를 그대로 공개하므로(plugin/baton 만 따로 내보내던 export-plugin.sh 는 없어졌다) push 전에 이 검사를 통과해야 한다.
# 사용: scripts/check-public.sh [저장소 루트]   (기본: 이 스크립트가 든 저장소). 아무것도 쓰거나 push 하지 않는다. 위반이 있으면 종료 코드 1.
# 환경(모두 선택):
#   BATON_EXPORT_DENYLIST             저장소 밖 거부 목록(기본 ~/.config/baton/export-denylist, 줄마다 호스트명.
#                                     CR·앞뒤 공백은 떼고 빈 줄과 # 주석은 무시한다. 유효한 줄이 하나도 없으면 실패)
#   BATON_EXPORT_ALLOW_NO_DENYLIST=1  거부 목록이 없거나 비어도 경고만 하고 진행(시험용. 기본은 fail-closed)
#   CHECK_PUBLIC_REQUIRE_CLEAN=1      추적 파일에 미커밋 변경이 있으면 실패(기본은 경고만. 공개 직전에는 1 로 돈다)
# 허용: docs/images/ 바로 아래 *.png 는 시그니처·청크 목록·크기(1 MiB)를 검사하고 통과하면 텍스트 검사를 하지 않는다(메타데이터 청크가 있으면 거부).
# 허용: internal/console/static/fonts/ 바로 아래 *.woff2 는 wOF2 시그니처·헤더 길이=파일 크기·크기(512 KiB)를 검사하고 통과하면 텍스트 검사를 하지 않는다(다른 경로의 글꼴 파일은 거부).
# 거부: ELF·PE·Mach-O 매직, 알 수 없는 바이너리(NUL, UTF-8 이 아님, \t\r\n\f 외 제어 문자), *.pem *.key *.p12 *.pfx *.ppk *.asc *.gpg *.kdbx *.exe(대소문자 무시),
#       PRIVATE/SECRET KEY 블록(BEGIN ... PRIVATE KEY·SECRET KEY: RSA·EC·OPENSSH·ENCRYPTED·PGP·SSH2 등)과 PuTTY 키 파일, btk_ 토큰,
#       사설 IP(RFC1918, 100.64.0.0/10, IPv6 ULA fc00::/7), 거부 목록 호스트명(파일·디렉터리 이름 포함),
#       개행·제어문자가 든 경로, 공백·점으로 끝나는 이름, 거부 목록의 BOM 제외·NUL·비UTF-8 은 실패, 서브모듈(gitlink), 심볼릭 링크, 작업 트리에 없는 추적 파일.
#       개인 메일 주소(noreply 계열·문서용 도메인 제외), 개인 홈 경로(/home*/<사용자>·/Users/<사용자>·C:\Users\<사용자>, 자리표시자 사용자명 제외).
#       실명·아이디 같은 개인 식별자는 거부 목록 파일에 한 줄씩 적으면 내용·경로에서 걸린다.
# 예외 1: plugin/baton/libexec/baton.exe 이고 SHA-256 이 scripts/launcher.sha256(인덱스 값)과 같을 때(DIST.md 10.6). 이때도 exe 문자열에 거부 목록 호스트명·사설 IP·홈 경로가 있으면 거부한다.
# 예외 2: 아래 IP_ALLOW_PATHS 의 파일은 사설 IP 검사만 건너뛴다(시험 데이터로 일부러 사설 주소를 담는 파일). 다른 검사는 그대로 받는다. 파일 경로 단위로만 늘린다.
set -eu
LC_ALL=C
export LC_ALL

# 사설 IP 검사를 면제하는 추적 파일(저장소 루트 기준 경로, 줄마다 하나). 환경변수로는 바꿀 수 없다.
IP_ALLOW_PATHS='scripts/check-public.sh
scripts/test-check-public.sh'
LAUNCHER_REL=plugin/baton/libexec/baton.exe
LAUNCHER_SHA_REL=scripts/launcher.sha256

if [ $# -gt 1 ]; then
  echo "사용: $0 [저장소 루트]" >&2
  exit 2
fi
if [ $# -eq 1 ]; then
  root=$(cd "$1" && pwd)
else
  root=$(cd "$(dirname "$0")/.." && pwd)
fi
denylist="${BATON_EXPORT_DENYLIST:-${HOME:-/nonexistent}/.config/baton/export-denylist}"

if ! git -C "$root" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  echo "check-public: git 작업 트리가 아니다: $root" >&2
  exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
  hash256() { sha256sum "$1" | { read -r h _; echo "$h"; }; }
elif command -v shasum >/dev/null 2>&1; then
  hash256() { shasum -a 256 "$1" | { read -r h _; echo "$h"; }; }
else
  echo "check-public: sha256sum 또는 shasum 이 필요하다" >&2
  exit 1
fi

# is_utf8 FILE: 모든 줄이 올바른 UTF-8(RFC 3629: 과대 인코딩·서로게이트·U+10FFFF 초과 제외)이면 0. iconv 에 기대지 않고 C 로케일 grep 으로 본다.
UTF8_RE=
utf8_re() {
  _c() { printf "\\$1"; }
  _lo=$(_c 200)
  _hi=$(_c 277)
  _cb="[$_lo-$_hi]"
  UTF8_RE="^([^$(_c 200)-$(_c 377)]|[$(_c 302)-$(_c 337)]$_cb|$(_c 340)[$(_c 240)-$(_c 277)]$_cb|[$(_c 341)-$(_c 354)$(_c 356)$(_c 357)]$_cb$_cb|$(_c 355)[$(_c 200)-$(_c 237)]$_cb|$(_c 360)[$(_c 220)-$(_c 277)]$_cb$_cb|[$(_c 361)-$(_c 363)]$_cb$_cb$_cb|$(_c 364)[$(_c 200)-$(_c 217)]$_cb$_cb)*\$"
}
is_utf8() {
  [ -n "$UTF8_RE" ] || utf8_re
  ! grep -Evq "$UTF8_RE" "$1"
}

work=$(mktemp -d "${TMPDIR:-/tmp}/baton-check.XXXXXX")
trap 'rm -rf "$work"' EXIT
viol=$work/violations
: > "$viol"
bad() { printf '%s\n' "$*" >> "$viol"; }
# 거부 목록: CR 과 앞뒤 공백을 떼고 빈 줄·# 주석은 버린다(CRLF 파일의 호스트명이 \r 때문에 안 맞는 일이 없게).
deny=$work/deny
: > "$deny"
# UTF-8 BOM 은 떼고, NUL 이 있거나 UTF-8 이 아니면(UTF-16 등) 거부한다: 그대로 두면 호스트명이 한 글자도 안 맞아 검사가 조용히 무력해진다.
if [ -r "$denylist" ]; then
  if [ -n "$(tr -cd '\000' < "$denylist" | tr '\000' x | head -c 1)" ]; then
    echo "check-public: 거부 목록에 NUL 이 있다(UTF-16 등). UTF-8 로 저장한다: $denylist" >&2
    exit 1
  fi
  if ! is_utf8 "$denylist"; then
    echo "check-public: 거부 목록이 UTF-8 이 아니다: $denylist" >&2
    exit 1
  fi
  bom=$(printf '\357\273\277')
  sed -e "1s/^$bom//" "$denylist" | tr -d '\r' | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//' | grep -v '^#' | grep -v '^$' > "$deny" || true
  # 줄은 ASCII 인쇄 문자만 쓴다: 줄 끝 NBSP·둘째 줄 이후의 BOM 같은 보이지 않는 문자가 있으면 호스트명이 조용히 안 맞는다.
  if grep -q "[^ -~]" "$deny"; then
    echo "check-public: 거부 목록 줄에 ASCII 인쇄 문자가 아닌 글자(NBSP·BOM 등)가 있다: $denylist" >&2
    exit 1
  fi
  # 항목 끝의 '.'(FQDN 표기)는 무시한다: 대상 쪽은 부분 문자열로 보므로 `host.` 도 `host` 도 걸린다. 점만 남는 줄은 버린다.
  sed -e 's/\.*$//' "$deny" | grep -v '^$' > "$deny.n" || true
  mv "$deny.n" "$deny"
fi
if [ ! -s "$deny" ]; then
  # 호스트명 검사 없이 공개하면 사내 호스트명이 샐 수 있다: 기본은 fail-closed.
  if [ "${BATON_EXPORT_ALLOW_NO_DENYLIST:-}" = 1 ]; then
    echo "check-public: 경고: 거부 목록이 없거나 비어 호스트명 검사를 건너뛴다: $denylist" >&2
  else
    echo "check-public: 거부 목록이 없거나 비어 있다: $denylist (줄마다 호스트명 하나. 시험용으로만 BATON_EXPORT_ALLOW_NO_DENYLIST=1)" >&2
    exit 1
  fi
fi

# 추적 목록을 NUL 구분으로 받는다(`<모드> <해시> <스테이지>\t<경로>`). 개행·제어문자가 든 경로는 줄 단위 처리가 안전하지 않으니 무조건 거부한다.
tree_nul=$work/tree.nul
if ! git -C "$root" ls-files -s -z > "$tree_nul"; then
  echo "check-public: 추적 파일 목록을 읽지 못했다" >&2
  exit 1
fi
tr '\000' '\n' < "$tree_nul" > "$work/tree.txt"
if [ ! -s "$work/tree.txt" ]; then
  echo "check-public: 추적 파일이 하나도 없다" >&2
  exit 1
fi
tab=$(printf '\t')
if grep -Ev "^[0-7]{6} [0-9a-f]{40,64} [0-3]${tab}[^[:cntrl:]]+\$" "$work/tree.txt" > "$work/tree.bad"; then
  echo "check-public: 개행·제어문자가 든 경로가 있다. 공개할 수 없다" >&2
  exit 1
fi

# 미커밋 변경: 검사는 작업 트리 파일을 읽으므로 커밋된 내용과 다르면 검사 결과가 공개 내용과 달라질 수 있다.
dirty=$(git -C "$root" status --porcelain --untracked-files=no)
if [ -n "$dirty" ]; then
  if [ "${CHECK_PUBLIC_REQUIRE_CLEAN:-}" = 1 ]; then
    bad "추적 파일에 미커밋 변경이 있다(CHECK_PUBLIC_REQUIRE_CLEAN=1)"
  else
    echo "check-public: 경고: 추적 파일에 미커밋 변경이 있다. 작업 트리 내용을 검사한다. 공개 직전에는 커밋한 뒤 CHECK_PUBLIC_REQUIRE_CLEAN=1 로 다시 돈다" >&2
  fi
fi

# 허용된 런처 SHA(없으면 빈 값: 예외 없음). 작업 트리가 아니라 인덱스 값을 읽는다(스테이지·커밋하지 않고 고친 값으로 다른 exe 를 통과시키지 못하게).
want_launcher=$(git -C "$root" show ":$LAUNCHER_SHA_REL" 2>/dev/null | { read -r h _ || true; printf '%s' "${h:-}"; })

# 사설·내부 주소: RFC1918, CGNAT 100.64.0.0/10(100.64-127), IPv6 ULA fc00::/7(첫 묶음 fcXX·fdXX). 앞에 0 이 붙은 옥텟(010.1.2.3)도 본다.
RFC1918='(^|[^0-9.])(0*10\.[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}|0*192\.0*168\.[0-9]{1,4}\.[0-9]{1,4}|0*172\.0*(1[6-9]|2[0-9]|3[01])\.[0-9]{1,4}\.[0-9]{1,4}|0*100\.0*(6[4-9]|[7-9][0-9]|1[01][0-9]|12[0-7])\.[0-9]{1,4}\.[0-9]{1,4})([^0-9]|$)'
ULA6='(^|[^0-9A-Fa-f:.])[fF][cdCD][0-9A-Fa-f]{2}:[0-9A-Fa-f:]'
PRIVKEY='BEGIN [A-Z0-9 ]*(PRIVATE|SECRET) KEY'
PUTTY='PuTTY-User-Key-F''ile'
CTRL_RE="[$(printf '\001-\010\013\016-\037\177')]"
TOKEN='btk_[A-Za-z0-9_-]{16,}'

# 개인정보: 메일 주소 전부와 개인 홈 경로(/home/<사용자>, /home3/<사용자>, /Users/<사용자>, C:\\Users\\<사용자>)를 거부한다.
# 메일은 noreply 계열(공개 서비스 주소)과 문서용 도메인(example.com·*.example·.invalid·.test)만 허용한다.
# 홈 경로는 사용자 자리가 일반 자리표시자(user·me·alice·bob 등)일 때만 허용한다. 실명·아이디 같은 개인 식별자는 거부 목록(호스트명과 같은 파일)에 적는다.
EMAIL_RE='[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}'
EMAIL_OK='^(no-?reply[A-Za-z0-9._%+-]*@|[A-Za-z0-9._%+-]+@([A-Za-z0-9-]+\.)*(example\.(com|org|net)|example|invalid|test)$)'
HOME_USER_RE='(^|[^A-Za-z0-9_])(/home[0-9]*/|/Users/|/root/|[A-Za-z]:[\\/]+Users[\\/]+)[A-Za-z0-9._-]+'
HOME_USER_OK='^[^A-Za-z0-9_]*(/home[0-9]*/|/Users/|/root/|[A-Za-z]:[\\/]+Users[\\/]+)(user|users|username|you|me|name|example|alice|bob|carol|dave|erin|runner|build|ci|\.\.\.)$'
# has_personal FILE: 개인 메일·홈 경로가 있으면 사유를 표준출력에 한 줄씩 낸다.
# docs/images/ 바로 아래의 *.png 만 허용한다. 시그니처와 청크 목록을 직접 파싱해 화면 캡처에 필요한 청크 외(tEXt·iTXt·zTXt·eXIf·tIME 등
# 메타데이터)가 있거나, IHDR 로 시작하지 않거나, IEND 뒤에 데이터가 더 있거나, 1 MiB 를 넘으면 거부한다. 거부 사유를 PNG_ERR 에 담는다.
PNG_MAX=1048576
png_check() {
  PNG_ERR=
  _sz=$(wc -c < "$1" | tr -d ' ')
  if [ "$_sz" -gt "$PNG_MAX" ]; then PNG_ERR="크기가 ${PNG_MAX} 바이트를 넘는다"; return 1; fi
  if [ "$(od -An -v -tx1 -N8 "$1" | tr -d ' \n')" != 89504e470d0a1a0a ]; then PNG_ERR="PNG 시그니처가 아니다"; return 1; fi
  _off=8 _first=1 _end=0
  while [ "$_off" -lt "$_sz" ]; do
    _h=$(od -An -v -tx1 -j "$_off" -N8 "$1" | tr -d ' \n')
    if [ "${#_h}" -ne 16 ]; then PNG_ERR="청크 머리가 잘렸다"; return 1; fi
    _len=$((0x$(printf '%s' "$_h" | cut -c1-8)))
    _ty=$(printf '%s' "$_h" | cut -c9-16)
    if [ "$_end" = 1 ]; then PNG_ERR="IEND 뒤에 데이터가 있다"; return 1; fi
    if [ "$_first" = 1 ] && [ "$_ty" != 49484452 ]; then PNG_ERR="첫 청크가 IHDR 이 아니다"; return 1; fi
    _first=0
    case $_ty in
      49484452|504c5445|49444154|73524742|67414d41|6348524d|70485973|74524e53|624b4744) ;;
      49454e44) _end=1 ;;
      *) PNG_ERR="허용되지 않는 청크(type hex $_ty)"; return 1 ;;
    esac
    _off=$((_off + 12 + _len))
  done
  if [ "$_end" != 1 ] || [ "$_off" -ne "$_sz" ]; then PNG_ERR="IEND 로 끝나지 않거나 길이가 맞지 않는다"; return 1; fi
  return 0
}

# internal/console/static/fonts/ 바로 아래의 *.woff2 만 허용한다. wOF2 시그니처, 헤더 length 필드(오프셋 8, 빅엔디언)가 실제 크기와 같은지, 크기 상한(512 KiB)을 본다.
# 압축된 본문은 읽을 수 없으니 토큰·개인 키 문자열만 바이너리로 찾는다(글꼴 이름 표는 fonts/README.md 의 서브셋 명령으로 필요한 항목만 남긴다).
FONT_DIR=internal/console/static/fonts
FONT_MAX=524288
font_check() {
  FONT_ERR=
  _sz=$(wc -c < "$1" | tr -d ' ')
  if [ "$_sz" -gt "$FONT_MAX" ]; then FONT_ERR="크기가 ${FONT_MAX} 바이트를 넘는다"; return 1; fi
  if [ "$(od -An -v -tx1 -N4 "$1" | tr -d ' \n')" != 774f4632 ]; then FONT_ERR="wOF2 시그니처가 아니다"; return 1; fi
  _len=$((0x$(od -An -v -tx1 -j 8 -N4 "$1" | tr -d ' \n')))
  if [ "$_len" -ne "$_sz" ]; then FONT_ERR="헤더 길이($_len)가 파일 크기($_sz)와 다르다"; return 1; fi
  return 0
}

has_personal() {
  grep -Eoa -e "$EMAIL_RE" "$1" 2>/dev/null | grep -Eiv "$EMAIL_OK" | sed 's/^/메일 주소 /' || true
  grep -Eoa -e "$HOME_USER_RE" "$1" 2>/dev/null | grep -Eiv "$HOME_USER_OK" | sed 's/^[^/A-Za-z]*//; s/^/개인 홈 경로 /' || true
}
# 고정 런처 exe 의 문자열(6자 이상)에서 거부 목록 호스트명·사설 IP·홈 디렉터리 절대 경로를 찾는다.
HOMEPATH_RE='(^|[^A-Za-z0-9_])(/home[0-9]*/|/Users/|/root/|[A-Za-z]:[\\/]+Users[\\/])'
scan_launcher() { # 파일
  if command -v strings >/dev/null 2>&1; then
    strings -n 6 "$1" > "$work/lstr" 2>/dev/null || : > "$work/lstr"
  else
    grep -a -o -E '[ -~]{6,}' "$1" > "$work/lstr" 2>/dev/null || : > "$work/lstr"
  fi
  if [ -s "$deny" ] && grep -iFq -f "$deny" "$work/lstr"; then
    bad "$rel: 런처 exe 문자열에 거부 목록 호스트명"
  fi
  if grep -Eq "$RFC1918" "$work/lstr"; then
    bad "$rel: 런처 exe 문자열에 사설 IP(RFC1918·100.64/10) 주소"
  fi
  if grep -Eq "$ULA6" "$work/lstr"; then
    bad "$rel: 런처 exe 문자열에 IPv6 ULA(fc00::/7) 주소"
  fi
  if grep -Eq "$HOMEPATH_RE" "$work/lstr"; then
    bad "$rel: 런처 exe 문자열에 홈 디렉터리 절대 경로(/home/ 등)"
  fi
  has_personal "$work/lstr" > "$work/pers"
  if [ -s "$work/pers" ]; then
    bad "$rel: 런처 exe 문자열에 $(sed -n 1p "$work/pers")"
  fi
}

while IFS= read -r tl; do
  rel=${tl#*"$tab"}
  thead=${tl%%"$tab"*}
  f=$root/$rel
  case $thead in
    160000' '*) bad "$rel: 서브모듈(gitlink)"; continue ;;
    120000' '*) bad "$rel: 심볼릭 링크"; continue ;;
  esac
  # 경로(디렉터리 이름 포함)에 거부 목록 호스트명이 있으면 거부한다.
  if [ -s "$deny" ] && printf '%s\n' "$rel" | grep -iFq -f "$deny"; then
    bad "$rel: 경로에 거부 목록 호스트명"
  fi
  # Windows 는 이름 끝의 공백·점을 지우므로(`key.pem.` -> `key.pem`) 확장자 검사를 피하는 데 쓰일 수 있다: 파일·디렉터리 이름이 공백이나 점으로 끝나면 거부한다.
  case $rel in
    *' '|*.|*' /'*|*./*) bad "$rel: 이름이 공백이나 점으로 끝나는 파일·디렉터리"; continue ;;
  esac
  if [ ! -f "$f" ] || [ -L "$f" ]; then
    bad "$rel: 작업 트리에 일반 파일로 없다"
    continue
  fi
  if [ "$rel" = "$LAUNCHER_REL" ]; then
    got=$(hash256 "$f")
    if [ -n "$want_launcher" ] && [ "$got" = "$want_launcher" ]; then
      # SHA 가 맞아도 고정 런처에 사내 정보가 박혀 있으면 공개하지 않는다(빌드 환경의 호스트명·사설 IP·홈 경로).
      scan_launcher "$f"
      continue
    fi
    bad "$rel: 런처 SHA-256 이 $LAUNCHER_SHA_REL 과 다르다(실제 $got)"
    continue
  fi
  lrel=$(printf '%s' "$rel" | tr 'A-Z' 'a-z')
  case $lrel in
    *.pem|*.key|*.p12|*.pfx|*.ppk|*.asc|*.gpg|*.kdbx|*.exe) bad "$rel: 허용되지 않는 파일 종류" ;;
  esac
  case $lrel in
    docs/images/*/*) ;;
    docs/images/*.png)
      if png_check "$f"; then :; else bad "$rel: PNG 거부: $PNG_ERR"; fi
      # 압축하지 않은 IDAT 등에 평문을 숨길 수 있으니 바이너리로도 토큰·개인 키 문자열은 찾는다(그림 내용은 사람이 본다).
      if LC_ALL=C grep -aEq "$TOKEN" "$f"; then bad "$rel: btk_ 토큰 패턴"; fi
      if LC_ALL=C grep -aEq -e "$PRIVKEY" "$f"; then bad "$rel: PRIVATE KEY 블록"; fi
      continue
      ;;
  esac
  case $lrel in
    "$FONT_DIR"/*/*) bad "$rel: 글꼴은 $FONT_DIR 바로 아래에만 둘 수 있다"; continue ;;
    "$FONT_DIR"/*.woff2)
      if font_check "$f"; then :; else bad "$rel: woff2 거부: $FONT_ERR"; fi
      if LC_ALL=C grep -aEq "$TOKEN" "$f"; then bad "$rel: btk_ 토큰 패턴"; fi
      if LC_ALL=C grep -aEq -e "$PRIVKEY" "$f"; then bad "$rel: PRIVATE KEY 블록"; fi
      continue
      ;;
    *.woff2|*.woff|*.ttf|*.otf|*.ttc) bad "$rel: 허용되지 않는 글꼴 파일(허용 위치 $FONT_DIR/*.woff2)"; continue ;;
  esac
  magic=$(od -An -tx1 -N4 "$f" | tr -d ' \n')
  case $magic in
    7f454c46) bad "$rel: ELF 실행 파일" ;;
    feedface|feedfacf|cefaedfe|cffaedfe|cafebabe|bebafeca) bad "$rel: Mach-O 실행 파일" ;;
    4d5a*) bad "$rel: PE 실행 파일" ;;
  esac
  # NUL 바이트가 있으면 바이너리다(grep -I 는 구현마다 달라 쓰지 않는다).
  if [ -s "$f" ] && ! tr -d '\000' < "$f" | cmp -s - "$f"; then
    bad "$rel: 알 수 없는 바이너리 파일"
    continue
  fi
  # 고정된 런처 exe 외에는 텍스트여야 한다: UTF-8 이 아니거나 \t \r \n \f 외의 제어 문자(C0·DEL)가 든 파일은 거부한다.
  if ! is_utf8 "$f" || grep -Eq "$CTRL_RE" "$f"; then
    bad "$rel: 텍스트가 아닌 파일(UTF-8 이 아니거나 제어 문자 포함)"
    continue
  fi
  if grep -Eq "$TOKEN" "$f"; then
    bad "$rel: btk_ 토큰 패턴"
  fi
  if grep -Eq -e "$PRIVKEY" "$f"; then
    bad "$rel: PRIVATE KEY 블록"
  fi
  if grep -Eq -e "$PUTTY" "$f"; then
    bad "$rel: PuTTY 개인 키 파일"
  fi
  has_personal "$f" > "$work/pers"
  if [ -s "$work/pers" ]; then
    bad "$rel: $(sed -n 1p "$work/pers") 등 개인정보($(wc -l < "$work/pers" | tr -d ' ')건)"
  fi
  ipok=0
  if printf '%s\n' "$IP_ALLOW_PATHS" | grep -qxF -- "$rel"; then
    ipok=1
  fi
  if [ "$ipok" = 0 ]; then
    if grep -Eq "$RFC1918" "$f"; then
      bad "$rel: 사설 IP(RFC1918·100.64/10) 주소"
    fi
    if grep -Eq "$ULA6" "$f"; then
      bad "$rel: IPv6 ULA(fc00::/7) 주소"
    fi
  fi
  if [ -s "$deny" ] && grep -iFq -f "$deny" "$f"; then
    bad "$rel: 거부 목록 호스트명"
  fi
done < "$work/tree.txt"

if [ -s "$viol" ]; then
  echo "check-public: 공개할 수 없다. 아래를 해소한다:" >&2
  sed 's/^/  - /' "$viol" >&2
  exit 1
fi
echo "check-public: 통과($(wc -l < "$work/tree.txt" | tr -d ' ')개 추적 파일)"
