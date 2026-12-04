#!/bin/sh
# scripts/check-public.sh 거부·통과 시험(공개 전 검사, docs/DIST.md 15.1 반입 규칙). 네트워크를 쓰지 않는다.
# 이 파일은 사설 IP·ULA 주소를 시험 데이터로 일부러 담는다: check-public.sh 의 IP_ALLOW_PATHS 에 경로가 올라 있다.
# 키 블록·토큰·PuTTY 표지는 검사기가 이 파일을 거부하지 않도록 조각내어 쓴다.
set -u
root=$(cd "$(dirname "$0")/.." && pwd)
T=$(mktemp -d "${TMPDIR:-/tmp}/baton-check-test.XXXXXX") || exit 1
trap 'rm -rf "$T"' EXIT
pass=0
failn=0
ok() { pass=$((pass + 1)); }
nok() { failn=$((failn + 1)); printf 'FAIL: %s\n' "$*" >&2; }
SP=' '
AT=@
RU=realuser
FILE=File
PB=$T/src/plugin/baton

gitx() { env GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null git -C "$T/src" -c user.name=t -c user.email=t@t "$@"; }
sha() { sha256sum "$1" | { read -r h _; echo "$h"; }; }
setsha() { printf '%s  plugin/baton/libexec/baton.exe\n' "$(sha "$PB/libexec/baton.exe")" > "$T/src/scripts/launcher.sha256"; }
# 정상 소스: 현재 플러그인에서 exe·빌드 산출물·인증서를 뺀 사본 + 가짜 런처 exe(MZ). 저장소 루트 역할은 $T/src.
mksrc() { # 디렉터리(항상 $T/src)
  rm -rf "$1"
  mkdir -p "$1/plugin/baton" "$1/scripts"
  cp -R "$root/plugin/baton/." "$1/plugin/baton/"
  rm -rf "$PB/dist" "$PB/libexec/baton.exe" "$PB/ca.pem"
  printf 'MZ\220\000fake-launcher' > "$PB/libexec/baton.exe"
  setsha
}
stage() { # 작업 트리를 새 저장소로 스테이지한다
  rm -rf "$T/src/.git"
  gitx init -q
  gitx add -A
}
: > "$T/deny"
printf '# 주석\nbuild.internal.example\n' > "$T/deny"

run() { # 설명 기대(0|1) [환경...]  -- 대상은 $T/src
  _d=$1 _want=$2
  shift 2
  stage
  env BATON_EXPORT_DENYLIST="$T/deny" "$@" sh "$root/scripts/check-public.sh" "$T/src" > "$T/out" 2> "$T/err"
  _rc=$?
  if [ "$_want" = 0 ]; then
    if [ $_rc -eq 0 ]; then ok; else nok "$_d: 통과해야 한다(rc=$_rc): $(cat "$T/err")"; fi
  else
    if [ $_rc -ne 0 ]; then ok; else nok "$_d: 거부해야 한다"; fi
  fi
}
reject() { # 설명 파일(상대) 내용 : 소스에 심고 거부되는지
  mksrc "$T/src"
  mkdir -p "$(dirname "$PB/$2")"
  printf '%s' "$3" > "$PB/$2"
  run "$1" 1
  rm -f "$PB/$2"
}

mksrc "$T/src"
run "정상 소스(런처 SHA 일치)" 0
if grep -q '통과' "$T/out"; then ok; else nok "통과 메시지가 없다"; fi
# 아무것도 쓰거나 push 하지 않는다: 주석 밖에 git push·commit 이 없다
if grep -v '^[[:space:]]*#' "$root/scripts/check-public.sh" | grep -Eq 'git[[:space:]].*(push|commit|add )'; then nok "check-public.sh 가 저장소를 바꾼다"; else ok; fi

# 거부 픽스처
printf '\177ELF\002\001\001\000' > "$T/elf"
reject "ELF(다른 경로)" libexec/tool "$(cat "$T/elf")"
mksrc "$T/src"; cp "$T/elf" "$PB/libexec/baton-elf"; run "ELF 파일" 1
mksrc "$T/src"; printf 'MZ\220\000x' > "$PB/hooks/other.bin"; run "PE(다른 경로)" 1
mksrc "$T/src"; printf '\317\372\355\376x' > "$PB/libexec/macho"; run "Mach-O" 1
mksrc "$T/src"; printf 'NUL\000bytes' > "$PB/hooks/blob"; run "알 수 없는 바이너리" 1
reject "ca.pem" ca.pem '-----BEGIN CERTIFICATE-----
x
-----END CERTIFICATE-----
'
reject "*.pem" certs/server.pem 'x'
reject "*.key" tls/server.key 'x'
reject "*.PEM(대문자)" certs/Server.PEM 'x'
reject "*.p12" certs/client.p12 'x'
reject "*.pfx(대소문자 섞임)" certs/client.PfX 'x'
reject "*.EXE(대문자)" libexec/Other.EXE 'x'
reject "PRIVATE KEY 블록(RSA)" skills/doctor/note.txt '-----BEGIN '"$SP"'RSA PRIVATE KEY-----
abc
'
reject "PRIVATE KEY 블록" skills/doctor/note.txt '-----BEGIN '"$SP"'PRIVATE KEY-----
'
reject "OPENSSH PRIVATE KEY 블록" skills/doctor/note.txt '-----BEGIN '"$SP"'OPENSSH PRIVATE KEY-----
'
reject "파일 이름의 거부 목록 호스트명" skills/doctor/build.internal.example.txt 'x'
reject "100.64.0.0/10 하한" skills/doctor/note.txt 'cgnat 100.64.0.1'
reject "100.64.0.0/10 상한" skills/doctor/note.txt 'cgnat 100.127.255.254 end'
reject "IPv6 ULA fd" skills/doctor/note.txt 'addr fd12:3456:789a::1'
reject "IPv6 ULA fc 대문자" skills/doctor/note.txt '[FC00::1]:7443'
reject "*.exe(다른 이름)" libexec/other.exe 'x'
reject "btk_ 토큰" skills/doctor/note.txt 'token btk'"_"'alice_AbCdEfGhIjKlMnOpQrStUvWxYz0123456789abcdefg'
reject "10.x IP" skills/doctor/note.txt 'server 10.20.30.40:7443'
reject "192.168 IP" skills/doctor/note.txt 'server 192.168.0.5'
reject "172.16 IP" skills/doctor/note.txt 'server 172.20.1.1'
reject "거부 목록 호스트명" skills/doctor/note.txt 'https://Build.Internal.Example:7443'
# 오탐 방지: 127.0.0.1·btk_...·172.32 는 통과
mksrc "$T/src"; printf 'default https://127.0.0.1:7443 and btk_... and 172.32.0.1 and 1.10.2.3.4\n' > "$PB/skills/doctor/ok.txt"; run "허용되는 주소·토큰 표기" 0
mksrc "$T/src"; printf 'a 100.63.255.255 b 100.128.0.1 c 1100.64.0.1 d fe80::1 e fb00::1 f 2001:db8::1 g fdab and fd:1\n' > "$PB/skills/doctor/ok.txt"; run "경계 밖 주소(100.63·100.128·fe80 등)" 0

# 런처 예외는 경로와 SHA 가 모두 맞을 때만
mksrc "$T/src"; printf 'MZ\220\000tampered' > "$PB/libexec/baton.exe"; run "SHA 가 다른 런처" 1
mksrc "$T/src"; mkdir -p "$PB/other"; cp "$PB/libexec/baton.exe" "$PB/other/baton.exe"; run "같은 SHA 라도 다른 경로의 exe" 1
mksrc "$T/src"; rm "$PB/libexec/baton.exe"; run "런처 없음(예외 불필요)" 0
mksrc "$T/src"; : > "$T/src/scripts/launcher.sha256"; run "launcher.sha256 이 비면 런처도 거부" 1
mksrc "$T/src"; ln -s /etc/hostname "$PB/link"; run "심볼릭 링크" 1

# 거부 목록은 fail-closed
mksrc "$T/src"; run "거부 목록 없음" 1 BATON_EXPORT_DENYLIST="$T/no-such-deny"
mksrc "$T/src"; printf '# 주석뿐\n\n' > "$T/deny-empty"; run "거부 목록이 주석뿐" 1 BATON_EXPORT_DENYLIST="$T/deny-empty"
mksrc "$T/src"; run "거부 목록 없음 + 명시 허용 env" 0 BATON_EXPORT_DENYLIST="$T/no-such-deny" BATON_EXPORT_ALLOW_NO_DENYLIST=1
if grep -q '경고' "$T/err"; then ok; else nok "명시 허용 때 경고가 없다"; fi

# 키 형식 확대: PGP·SSH2·ENCRYPTED·PuTTY, 키 확장자
reject "PGP PRIVATE KEY BLOCK" skills/doctor/note.txt '-----BEGIN '"$SP"'PGP PRIVATE KEY BLOCK-----
x
'
reject "ENCRYPTED PRIVATE KEY" skills/doctor/note.txt '-----BEGIN '"$SP"'ENCRYPTED PRIVATE KEY-----
x
'
reject "SSH2 ENCRYPTED PRIVATE KEY(ssh.com)" skills/doctor/note.txt '---- BEGIN '"$SP"'SSH2 ENCRYPTED PRIVATE KEY ----
x
'
reject "확장자 없는 OPENSSH 키 파일" skills/doctor/id_ed25519 '-----BEGIN '"$SP"'OPENSSH PRIVATE KEY-----
x
'
reject "CRLF 줄끝 키 블록" skills/doctor/note.txt "$(printf -- '-----BEGIN '"$SP"'RSA PRIVATE KEY-----\r\nx\r\n')"
reject "PuTTY 키 본문" skills/doctor/note.txt 'PuTTY-User-Key-'"$FILE"'-3: ssh-ed25519
Encryption: none
'
reject "*.ppk" certs/key.ppk 'x'
reject "*.asc" certs/key.asc 'x'
reject "*.gpg" certs/key.gpg 'x'
reject "*.kdbx" certs/vault.kdbx 'x'
reject "*.PPK(대문자)" certs/KEY.PPK 'x'
mksrc "$T/src"; printf 'begin private key\nBEGIN PUBLIC KEY\nthe PRIVATE KEY is secret\n' > "$PB/skills/doctor/ok.txt"; run "키 오탐 방지(소문자 begin·PUBLIC KEY)" 0

# 거부 목록 파싱: CRLF·앞뒤 공백·들여쓴 주석·빈 줄. 유효한 줄이 없으면 실패
printf 'build.internal.example\r\n' > "$T/deny-crlf"
printf '  \t build.internal.example \t \r\n' > "$T/deny-ws"
printf '   # 들여쓴 주석\r\n\n  \n \t \nbuild.internal.example\n' > "$T/deny-mixed"
printf '\r\n \n   # 주석뿐\n\t\r\n' > "$T/deny-novalid"
for dn in deny-crlf deny-ws deny-mixed; do
  mksrc "$T/src"; printf 'https://build.internal.example:7443\n' > "$PB/skills/doctor/note.txt"
  run "거부 목록 $dn: 내용의 호스트명" 1 BATON_EXPORT_DENYLIST="$T/$dn"
  mksrc "$T/src"; printf 'x' > "$PB/skills/doctor/build.internal.example.md"
  run "거부 목록 $dn: 파일 이름의 호스트명" 1 BATON_EXPORT_DENYLIST="$T/$dn"
  mksrc "$T/src"
  run "거부 목록 $dn: 깨끗한 소스는 통과" 0 BATON_EXPORT_DENYLIST="$T/$dn"
done
mksrc "$T/src"; run "유효한 줄이 없는 거부 목록(CR·공백·주석뿐)은 실패" 1 BATON_EXPORT_DENYLIST="$T/deny-novalid"

# 경로 이름: 개행·제어문자 거부, 디렉터리 이름 거부 목록, .git, 특수 파일
mksrc "$T/src"; printf -- '-----BEGIN '"$SP"'PRIVATE KEY-----\n' > "$PB/skills/doctor/x
y.txt"; run "개행이 든 파일 이름(키 내용 포함)" 1
if grep -q '개행·제어문자' "$T/err"; then ok; else nok "개행 이름 거부 사유가 없다: $(cat "$T/err")"; fi
mksrc "$T/src"; printf x > "$PB/skills/doctor/a
b.txt"; run "개행이 든 파일 이름(내용은 무해)" 1
mksrc "$T/src"; printf x > "$PB/skills/doctor/$(printf 'a\tb.txt')"; run "탭이 든 파일 이름" 1
mksrc "$T/src"; printf x > "$PB/skills/doctor/$(printf 'a\033b.txt')"; run "ESC 가 든 파일 이름" 1
mksrc "$T/src"; mkdir -p "$PB/skills/Build.Internal.Example/sub"; printf x > "$PB/skills/Build.Internal.Example/sub/f.txt"; run "거부 목록 이름의 디렉터리(안에 파일)" 1

# 거부 목록 줄은 ASCII 인쇄 문자만: 줄 끝 NBSP·둘째 줄 이후의 BOM 은 호스트명을 조용히 무력화하므로 실패한다
printf 'build.internal.example\302\240\n' > "$T/deny-nbsp"
printf 'other.example\n\357\273\277build.internal.example\n' > "$T/deny-bom-l2"
for dn in deny-nbsp deny-bom-l2; do
  mksrc "$T/src"
  run "거부 목록 $dn: ASCII 가 아닌 글자가 있으면 실패" 1 BATON_EXPORT_DENYLIST="$T/$dn"
  if grep -q 'ASCII' "$T/err"; then ok; else nok "거부 목록 $dn: 원인 안내가 없다: $(cat "$T/err")"; fi
done
# 항목 끝의 '.' 는 무시한다(양쪽)
printf 'build.internal.example.\n' > "$T/deny-dot"
mksrc "$T/src"; printf 'https://build.internal.example:7443\n' > "$PB/skills/doctor/note.txt"
run "거부 목록 항목 끝 점: 점 없는 대상도 걸린다" 1 BATON_EXPORT_DENYLIST="$T/deny-dot"
mksrc "$T/src"; printf 'https://build.internal.example.:7443\n' > "$PB/skills/doctor/note.txt"
run "대상 호스트명 끝 점도 걸린다" 1
mksrc "$T/src"
run "거부 목록 항목 끝 점: 깨끗한 소스는 통과" 0 BATON_EXPORT_DENYLIST="$T/deny-dot"
# 앞에 0 이 붙은 사설 IP
for ip in 010.1.2.3 0192.168.1.1 010.001.002.003 192.168.001.001 172.016.0.1 100.064.0.1 0010.1.2.3; do
  reject "앞 0 사설 IP $ip" skills/doctor/note.txt "서버 $ip 에 접속
"
done
mksrc "$T/src"; printf 'v1.010.1.2 와 8.8.8.8 과 11.0.0.1\n' > "$PB/skills/doctor/note.txt"
run "앞 0 판정이 공인 IP·버전 문자열을 막지 않는다" 0
rm -f "$PB/skills/doctor/note.txt"

# 고정 런처 exe: SHA 가 맞아도 문자열에 사내 정보가 있으면 거부(호스트명·사설 IP·홈 경로)
exe_case() { # 설명 기대(0|1) 내용(printf 형식)
  mksrc "$T/src"
  printf "$3" > "$PB/libexec/baton.exe"
  setsha
  run "$1" "$2"
}
exe_case "런처 exe: 깨끗한 문자열은 통과" 0 'MZ\220\000clean-launcher-string\000more-text-here\000'
exe_case "런처 exe: 거부 목록 호스트명" 1 'MZ\220\000\001https://build.internal.example/x\000'
exe_case "런처 exe: 호스트명 대소문자 무시" 1 'MZ\220\000\001BUILD.Internal.Example\000'
exe_case "런처 exe: 사설 IP(10.x)" 1 'MZ\220\000\001connect 10.20.30.40 failed\000'
exe_case "런처 exe: 사설 IP(192.168)" 1 'MZ\220\000\001connect 192.168.0.9 failed\000'
exe_case "런처 exe: 사설 IP(172.16)" 1 'MZ\220\000\001connect 172.16.5.5 failed\000'
exe_case "런처 exe: CGNAT 100.64" 1 'MZ\220\000\001connect 100.100.1.1 failed\000'
exe_case "런처 exe: 앞 0 사설 IP" 1 'MZ\220\000\001connect 010.1.2.3 failed\000'
exe_case "런처 exe: ULA" 1 'MZ\220\000\001connect fd12:3456::1 failed\000'
exe_case "런처 exe: /home/ 경로" 1 'MZ\220\000\001/home/alice/go/src/x.go\000'
exe_case "런처 exe: /Users/ 경로" 1 'MZ\220\000\001/Users/bob/src/x.go\000'
exe_case "런처 exe: C:\\Users 경로" 1 'MZ\220\000\001C:\\\\Users\\\\bob\\\\x.go\000'
exe_case "런처 exe: 6자 미만 조각은 문자열이 아니다" 0 'MZ\220\000\001/home\000'
mksrc "$T/src"

# 거부 목록 인코딩: UTF-8 BOM 은 떼고 쓴다. NUL 이 있거나(UTF-16) UTF-8 이 아니면 실패
printf '\357\273\277build.internal.example\n' > "$T/deny-bom"
printf '\357\273\277# 주석\r\nbuild.internal.example\r\n' > "$T/deny-bom2"
printf 'b\000u\000i\000l\000d\000\n\000' > "$T/deny-u16"
printf '\377\376b\000u\000i\000l\000d\000\n\000' > "$T/deny-u16bom"
printf 'build.internal.example\n\351\n' > "$T/deny-latin1"
for dn in deny-bom deny-bom2; do
  mksrc "$T/src"; printf 'https://build.internal.example:7443\n' > "$PB/skills/doctor/note.txt"
  run "거부 목록 $dn(BOM): 첫 줄 호스트명도 걸린다" 1 BATON_EXPORT_DENYLIST="$T/$dn"
  mksrc "$T/src"
  run "거부 목록 $dn(BOM): 깨끗한 소스는 통과" 0 BATON_EXPORT_DENYLIST="$T/$dn"
done
for dn in deny-u16 deny-u16bom deny-latin1; do
  mksrc "$T/src"
  run "거부 목록 $dn: NUL·비UTF-8 이면 실패" 1 BATON_EXPORT_DENYLIST="$T/$dn"
  mksrc "$T/src"
  run "거부 목록 $dn: 허용 env 가 있어도 실패(깨진 목록은 목록 없음이 아니다)" 1 BATON_EXPORT_DENYLIST="$T/$dn" BATON_EXPORT_ALLOW_NO_DENYLIST=1
done

# 키 탐지: PGP SECRET KEY(구형 GnuPG 출력 외 SECRET KEY 블록)
reject "PGP SECRET KEY BLOCK" skills/doctor/note.txt '-----BEGIN '"$SP"'PGP SECRET KEY BLOCK-----
x
'
reject "SECRET KEY(일반)" skills/doctor/note.txt '-----BEGIN '"$SP"'SECRET KEY-----
'
mksrc "$T/src"; printf 'the secret key is hidden; BEGIN PUBLIC KEY; begin secret key\n' > "$PB/skills/doctor/ok.txt"; run "SECRET 오탐 방지" 0

# 이름 끝의 공백·점(Windows 가 지운다): 파일·디렉터리 모두 거부
mksrc "$T/src"; printf x > "$PB/skills/doctor/key.pem."; run "이름이 점으로 끝나는 파일" 1
mksrc "$T/src"; printf x > "$PB/skills/doctor/key.pem "; run "이름이 공백으로 끝나는 파일" 1
mksrc "$T/src"; mkdir -p "$PB/skills/dir."; printf x > "$PB/skills/dir./f.txt"; run "이름이 점으로 끝나는 디렉터리" 1
mksrc "$T/src"; mkdir -p "$PB/skills/dir "; printf x > "$PB/skills/dir /f.txt"; run "이름이 공백으로 끝나는 디렉터리" 1
mksrc "$T/src"; printf x > "$PB/skills/doctor/a.b c.txt"; run "이름 중간의 점·공백은 허용" 0

# 바이너리 판정 강화: UTF-8 이 아니거나 \t\r\n\f 외 제어 문자가 든 파일(NUL 없이도)
mksrc "$T/src"; printf 'abc\377\376def\n' > "$PB/skills/doctor/latin.txt"; run "잘못된 UTF-8 바이트" 1
mksrc "$T/src"; printf 'abc\351def\n' > "$PB/skills/doctor/latin1.txt"; run "Latin-1 단독 바이트" 1
mksrc "$T/src"; printf 'a\300\257b\n' > "$PB/skills/doctor/overlong.txt"; run "과대 인코딩 UTF-8" 1
mksrc "$T/src"; printf 'a\355\240\200b\n' > "$PB/skills/doctor/surrogate.txt"; run "서로게이트 UTF-8" 1
mksrc "$T/src"; printf 'a\364\220\200\200b\n' > "$PB/skills/doctor/toobig.txt"; run "U+10FFFF 초과" 1
mksrc "$T/src"; printf 'a\342\202b\n' > "$PB/skills/doctor/trunc.txt"; run "잘린 멀티바이트" 1
mksrc "$T/src"; printf 'a\033[31mred\n' > "$PB/skills/doctor/esc.txt"; run "ESC 제어 문자" 1
mksrc "$T/src"; printf 'a\013b\n' > "$PB/skills/doctor/vt.txt"; run "VT 제어 문자" 1
mksrc "$T/src"; printf 'a\001b\n' > "$PB/skills/doctor/soh.txt"; run "SOH 제어 문자" 1
mksrc "$T/src"; printf 'a\177b\n' > "$PB/skills/doctor/del.txt"; run "DEL" 1
mksrc "$T/src"; printf 'a\tb\r\nc\fd\n' > "$PB/skills/doctor/okctl.txt"; run "\\t \\r \\n \\f 는 허용" 0
mksrc "$T/src"; printf '한국어 \360\237\230\200 \303\251 \355\237\277 \364\217\277\277\n' > "$PB/skills/doctor/utf8.txt"; run "정상 UTF-8(한글·이모지·경계값)" 0

# 개인정보: 메일 주소(noreply·문서용 도메인 제외)와 개인 홈 경로
reject "개인 메일(gmail)" skills/doctor/note.txt 'contact someone'"$AT"'gmail.com now'
reject "회사 메일" skills/doctor/note.txt 'cc: person.name+tag'"$AT"'corp.co.kr'
reject "문서용 도메인이 아닌 example 비슷한 도메인" skills/doctor/note.txt 'a'"$AT"'notexample.com'
reject "/home/<실제 사용자>" skills/doctor/note.txt 'cd /home/'"$RU"'/project'
reject "/home3/<실제 사용자>" skills/doctor/note.txt '/home3/'"$RU"'/x'
reject "/Users/<실제 사용자>" skills/doctor/note.txt 'at /Users/'"$RU"'/src'
reject "C:\Users\<실제 사용자>" skills/doctor/note.txt 'C:\Users\'"$RU"'\x'
reject "C:/Users/<실제 사용자>" skills/doctor/note.txt 'C:/Users/'"$RU"'/x'
mksrc "$T/src"; printf 'Co-Authored-By: X <noreply'"$AT"'anthropic.com>\nnoreply'"$AT"'github.com no-reply'"$AT"'x.io a'"$AT"'example.com b'"$AT"'host.example c'"$AT"'x.example.org d'"$AT"'y.invalid\n' > "$PB/skills/doctor/ok.txt"; run "noreply·문서용 도메인 메일은 통과" 0
mksrc "$T/src"; printf 'cd /home/user/x; C:\\Users\\Me\\.claude; /Users/alice/y\n' > "$PB/skills/doctor/ok.txt"; run "자리표시자 홈 경로는 통과" 0
mksrc "$T/src"; printf 'pkg golang.org/x/sys'"$AT"'v0.1.2 and v1.2.3@\n' > "$PB/skills/doctor/ok.txt"; run "모듈 버전 표기는 메일이 아니다" 0
mksrc "$T/src"; printf 'a\n' > "$PB/skills/doctor/ok.txt"; printf 'zz-secret-id here\n' > "$T/deny-person"
printf 'build.internal.example\nzz-secret-id\n' > "$T/deny-person"; printf 'x zz-secret-id y\n' > "$PB/skills/doctor/ok.txt"
run "거부 목록에 개인 식별자를 넣으면 내용에서 걸린다" 1 BATON_EXPORT_DENYLIST="$T/deny-person"
exe_case "런처 exe: 메일 주소" 1 'MZ\220\000\001maintainer'"$AT"'corp.example.co failed\000'
exe_case "런처 exe: 개인 홈 경로(/home3/<사용자>)" 1 'MZ\220\000\001/home3/'"$RU"'/go/x.go\000'

# 입력 검증: git 작업 트리가 아니면 거부, 추적 파일이 없어도 거부
mkdir -p "$T/notgit"
if sh "$root/scripts/check-public.sh" "$T/notgit" > /dev/null 2>&1; then nok "git 작업 트리가 아니면 거부"; else ok; fi
mksrc "$T/src"; rm -rf "$T/src/.git"; gitx init -q
if env BATON_EXPORT_DENYLIST="$T/deny" sh "$root/scripts/check-public.sh" "$T/src" > /dev/null 2>&1; then nok "추적 파일이 없으면 거부"; else ok; fi

# 서브모듈(gitlink)·작업 트리에서 사라진 추적 파일·사설 IP 허용 목록
mksrc "$T/src"; stage
gitx update-index --add --cacheinfo "160000,0123456789abcdef0123456789abcdef01234567,plugin/baton/sub"
if env BATON_EXPORT_DENYLIST="$T/deny" sh "$root/scripts/check-public.sh" "$T/src" > "$T/out" 2> "$T/err"; then nok "gitlink 거부"; else
  if grep -q 'gitlink' "$T/err"; then ok; else nok "gitlink 거부 사유가 없다: $(cat "$T/err")"; fi
fi
mksrc "$T/src"; stage; rm -f "$PB/hooks/hooks.json"
if env BATON_EXPORT_DENYLIST="$T/deny" sh "$root/scripts/check-public.sh" "$T/src" > /dev/null 2>&1; then nok "작업 트리에 없는 추적 파일은 거부"; else ok; fi
mksrc "$T/src"; mkdir -p "$T/src/scripts"; printf 'addr 192.168.0.5 and fd12:3456::1\n' > "$T/src/scripts/test-check-public.sh"
run "허용 목록 경로(scripts/test-check-public.sh)의 사설 IP 는 통과" 0
mksrc "$T/src"; printf 'addr 192.168.0.5\n' > "$T/src/scripts/test-other.sh"; run "허용 목록 밖 경로의 사설 IP 는 거부" 1
mksrc "$T/src"; printf 'addr 192.168.0.5\n' > "$PB/scripts-test-check-public.sh"; run "허용 목록은 경로 전체 일치(이름만 비슷하면 거부)" 1
mksrc "$T/src"; mkdir -p "$PB/scripts"; printf 'addr 192.168.0.5\n' > "$PB/scripts/test-check-public.sh"; run "허용 목록은 루트 기준 경로만(하위 디렉터리의 같은 이름은 거부)" 1
mksrc "$T/src"; printf 'build.internal.example 10.1.2.3\n' > "$T/src/scripts/test-check-public.sh"; run "허용 목록 파일도 호스트명은 거부" 1
mksrc "$T/src"; printf -- '-----BEGIN '"$SP"'RSA PRIVATE KEY-----\n' > "$T/src/scripts/test-check-public.sh"; run "허용 목록 파일도 키 블록은 거부" 1

# 미커밋 변경: 기본은 경고, CHECK_PUBLIC_REQUIRE_CLEAN=1 이면 실패
mksrc "$T/src"; stage; gitx commit -q -m init
if env BATON_EXPORT_DENYLIST="$T/deny" CHECK_PUBLIC_REQUIRE_CLEAN=1 sh "$root/scripts/check-public.sh" "$T/src" > /dev/null 2>&1; then ok; else nok "깨끗한 커밋은 REQUIRE_CLEAN 으로도 통과"; fi
echo changed >> "$PB/hooks/hooks.json"
if env BATON_EXPORT_DENYLIST="$T/deny" sh "$root/scripts/check-public.sh" "$T/src" > "$T/out" 2> "$T/err"; then
  if grep -q '미커밋' "$T/err"; then ok; else nok "미커밋 경고가 없다"; fi
else nok "미커밋 변경은 기본으로 경고만: $(cat "$T/err")"; fi
if env BATON_EXPORT_DENYLIST="$T/deny" CHECK_PUBLIC_REQUIRE_CLEAN=1 sh "$root/scripts/check-public.sh" "$T/src" > /dev/null 2>&1; then nok "REQUIRE_CLEAN 에서 미커밋 변경은 실패"; else ok; fi

# 허용 런처 SHA 는 작업 트리가 아니라 인덱스의 scripts/launcher.sha256 에서 읽는다
mksrc "$T/src"; printf 'MZ\220\000tampered-in-index' > "$PB/libexec/baton.exe"; stage
setsha
if env BATON_EXPORT_DENYLIST="$T/deny" sh "$root/scripts/check-public.sh" "$T/src" > /dev/null 2>&1; then nok "작업 트리의 launcher.sha256 만 고쳐도(미스테이지) 통과하면 안 된다"; else ok; fi

# 실제 런처 exe 와 기록: 커밋된 baton.exe 는 launcher.sha256 과 일치해 통과해야 한다
if [ -f "$root/plugin/baton/libexec/baton.exe" ] && [ -f "$root/scripts/launcher.sha256" ]; then
  mksrc "$T/src"
  cp "$root/plugin/baton/libexec/baton.exe" "$PB/libexec/baton.exe"
  cp "$root/scripts/launcher.sha256" "$T/src/scripts/launcher.sha256"
  run "실제 런처 exe(고정 SHA)와 기록" 0
fi

# 마켓플레이스: 루트 .claude-plugin/marketplace.json 이 plugin.json 과 맞는다
mp=$root/.claude-plugin/marketplace.json
pj=$root/plugin/baton/.claude-plugin/plugin.json
if [ -f "$mp" ]; then
  pname=$(sed -n 's/^[[:space:]]*"name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*$/\1/p' "$pj" | sed -n 1p)
  if grep -q "\"name\": \"$pname\"" "$mp" && grep -q '"source": "./plugin/baton"' "$mp" && [ -d "$root/plugin/$pname" ]; then ok; else nok "marketplace.json 이 plugin.json(name=$pname)·source 와 안 맞는다"; fi
  if grep -q '"name": "baton"' "$mp"; then ok; else nok "marketplace.json name 이 baton 이 아니다"; fi
else
  nok "marketplace.json 이 없다"
fi

# PNG: docs/images/ 바로 아래 *.png 만, 필수 청크만 있을 때 허용한다.
mkpng() { # 출력파일 청크이름... : IHDR(1x1)·IDAT·IEND 사이에 이름 붙은 빈 청크를 끼운다
  _o=$1
  shift
  python3 -I - "$_o" "$@" <<'PYEOF'
import struct, sys, zlib
out, extra = sys.argv[1], sys.argv[2:]
def ch(t, d=b""):
    t = t.encode("latin1")
    return struct.pack(">I", len(d)) + t + d + struct.pack(">I", zlib.crc32(t + d) & 0xFFFFFFFF)
b = b"\x89PNG\r\n\x1a\n" + ch("IHDR", struct.pack(">IIBBBBB", 1, 1, 8, 2, 0, 0, 0))
for e in extra:
    b += ch(e, b"x")
b += ch("IDAT", zlib.compress(b"\x00\x00\x00\x00")) + ch("IEND")
open(out, "wb").write(b)
PYEOF
}
putpng() { # 설명 기대(0|1) 소스내경로 청크이름...
  _d=$1 _w=$2 _p=$3
  shift 3
  mksrc "$T/src"
  mkdir -p "$(dirname "$T/src/$_p")"
  mkpng "$T/src/$_p" "$@"
  run "$_d" "$_w"
  rm -f "$T/src/$_p"
}
if command -v python3 >/dev/null 2>&1; then
  putpng "PNG 허용(docs/images, 필수·표시 청크만)" 0 docs/images/shot.png sRGB gAMA pHYs
  putpng "PNG 거부: tEXt" 1 docs/images/shot.png tEXt
  putpng "PNG 거부: iTXt" 1 docs/images/shot.png iTXt
  putpng "PNG 거부: zTXt" 1 docs/images/shot.png zTXt
  putpng "PNG 거부: eXIf" 1 docs/images/shot.png eXIf
  putpng "PNG 거부: tIME" 1 docs/images/shot.png tIME
  putpng "PNG 거부: 경로 밖(docs 바로 아래)" 1 docs/shot.png
  putpng "PNG 거부: 하위 디렉터리" 1 docs/images/sub/shot.png
  putpng "PNG 거부: 확장자 대문자 경로 밖" 1 plugin/baton/shot.PNG
  mksrc "$T/src"; mkdir -p "$T/src/docs/images"; mkpng "$T/src/docs/images/a.png"; printf 'tail' >> "$T/src/docs/images/a.png"; run "PNG 거부: IEND 뒤 데이터" 1
  mksrc "$T/src"; mkdir -p "$T/src/docs/images"; printf 'not a png at all' > "$T/src/docs/images/a.png"; run "PNG 거부: 시그니처 아님" 1
  mksrc "$T/src"; mkdir -p "$T/src/docs/images"; mkpng "$T/src/docs/images/a.png"; head -c 1048700 /dev/zero | tr '\0' 'a' >> "$T/src/docs/images/a.png"; run "PNG 거부: 1MiB 초과" 1
fi

# 글꼴: internal/console/static/fonts/ 바로 아래 *.woff2 만, wOF2 시그니처·헤더 길이·크기 상한을 지킬 때 허용한다.
mkwoff() { # 출력파일 [추가바이트수] : 헤더 length 필드가 실제 크기와 같은 가짜 woff2(32바이트 + 추가)
  _n=$((32 + ${2:-0}))
  printf 'wOF2\000\001\000\000' > "$1"
  printf "$(printf '\\%03o\\%03o\\%03o\\%03o' $((_n >> 24 & 255)) $((_n >> 16 & 255)) $((_n >> 8 & 255)) $((_n & 255)))" >> "$1"
  head -c $((_n - 12)) /dev/zero >> "$1"
}
putwoff() { # 설명 기대(0|1) 소스내경로 [추가바이트수]
  mksrc "$T/src"
  mkdir -p "$(dirname "$T/src/$3")"
  mkwoff "$T/src/$3" "${4:-0}"
  run "$1" "$2"
  rm -f "$T/src/$3"
}
putwoff "woff2 허용(fonts 바로 아래)" 0 internal/console/static/fonts/a.woff2
putwoff "woff2 거부: 경로 밖" 1 internal/console/static/a.woff2
putwoff "woff2 거부: fonts 하위 디렉터리" 1 internal/console/static/fonts/sub/a.woff2
putwoff "woff2 거부: 크기 초과" 1 internal/console/static/fonts/a.woff2 524300
mksrc "$T/src"; mkdir -p "$T/src/internal/console/static/fonts"; mkwoff "$T/src/internal/console/static/fonts/a.woff2"; printf 'x' >> "$T/src/internal/console/static/fonts/a.woff2"; run "woff2 거부: 헤더 길이 불일치" 1
mksrc "$T/src"; mkdir -p "$T/src/internal/console/static/fonts"; mkwoff "$T/src/internal/console/static/fonts/a.woff2"; printf 'wOFF' | dd of="$T/src/internal/console/static/fonts/a.woff2" conv=notrunc 2>/dev/null; run "woff2 거부: 시그니처 아님" 1
mksrc "$T/src"; mkdir -p "$T/src/internal/console/static/fonts"; mkwoff "$T/src/internal/console/static/fonts/a.woff2"; printf 'btk''_0123456789abcdefghij' >> "$T/src/internal/console/static/fonts/a.woff2"; run "woff2 거부: btk_ 토큰이 섞임" 1
mksrc "$T/src"; mkdir -p "$T/src/internal/console/static/fonts"; printf 'OTTO' > "$T/src/internal/console/static/fonts/a.otf"; run "글꼴 거부: otf" 1
mksrc "$T/src"; mkdir -p "$T/src/internal/console/static/fonts"; printf '라이선스 원문\n' > "$T/src/internal/console/static/fonts/OFL-X.txt"; run "fonts 의 텍스트 라이선스 허용" 0

echo "통과 $pass, 실패 $failn"
[ "$failn" -eq 0 ]
