package server

import (
	"regexp"
	"strings"
	"unicode"
)

// dlpRe 는 본문에 섞인 baton 토큰 패턴이다(PLAN 6.3).
var dlpRe = regexp.MustCompile(`btk_[a-z0-9]+_[A-Za-z0-9_-]{43}`)

// inviteRe 는 본문에 섞인 초대 코드(가입 bti_, 재설정 btr_) 패턴이다. 토큰처럼 발송을 거부하고, 실재하는 대기 초대면 폐기한다.
var inviteRe = regexp.MustCompile(`bt[ir]_[A-Za-z0-9_-]{43}`)

// 초대 코드 접두어. findTokens 결과 중 초대 코드를 가르는 데 쓴다.
const (
	inviteCodePrefix      = "bti_"
	resetInviteCodePrefix = "btr_"
)

// isInviteCode 는 findTokens 결과 하나가 초대 코드(가입·재설정)인지 알려 준다.
func isInviteCode(t string) bool {
	return strings.HasPrefix(t, inviteCodePrefix) || strings.HasPrefix(t, resetInviteCodePrefix)
}

// markerRe 는 프레이밍 표식으로 쓰일 수 있는 문자열이다(PLAN 6.1). fold 한 사본에서 대소문자 무시로 찾는다.
var markerRe = regexp.MustCompile(`(?i)<<<|TEAMMAIL|BATON-?DATA`)

const markerPrefix = "‹‹‹"

// globalAngle 는 본문·제목 전체의 꺾쇠 계열을 `‹`·`›` 로 바꾼다(하니스 태그처럼 보이는 문자열 방지).
var globalAngle = strings.NewReplacer("<", "‹", ">", "›", "＜", "‹", "＞", "›", "\uFE64", "‹", "\uFE65", "›", "\u226A", "‹‹", "\u226B", "››")

var angleSwap = strings.NewReplacer("<", "‹", ">", "›", "＜", "‹", "＞", "›", "\uFE64", "‹", "\uFE65", "›", "\u226A", "‹‹", "\u226B", "››")

// isFormat 은 제로폭 문자 등 서식 문자(Cf)인지 알려 준다.
func isFormat(r rune) bool { return unicode.Is(unicode.Cf, r) }

// stripFormat 은 Cf 문자를 제거한다.
func stripFormat(s string) string {
	return strings.Map(func(r rune) rune {
		if isFormat(r) {
			return -1
		}
		return r
	}, s)
}

// isIgnorable 은 표식 판정에서 무시하는 문자다: Cf, 결합 문자(Mn), 변형 선택자(VS, U+FE00~FE0F).
func isIgnorable(r rune) bool {
	return isFormat(r) || unicode.Is(unicode.Mn, r) || (r >= 0xFE00 && r <= 0xFE0F)
}

// stripIgnorable 은 isIgnorable 문자를 제거한다.
func stripIgnorable(s string) string {
	return strings.Map(func(r rune) rune {
		if isIgnorable(r) {
			return -1
		}
		return r
	}, s)
}

// foldRune 은 표식 판정용 접기다. golang.org/x/text 의존성 없이 NFKC 중 표식 우회에 쓰이는 부분만 처리한다:
// 전각 ASCII, 하이픈 변형(소프트 하이픈 포함), 작은/겹 부등호. 빈 문자열이면 그 문자는 버린다.
func foldRune(r rune) string {
	switch {
	case r == 0x00AD: // Cf 이지만 하이픈으로 본다(Cf 판정보다 앞)
		return "-"
	case isIgnorable(r):
		return ""
	case r >= 0xFF01 && r <= 0xFF5E:
		return string(r - 0xFEE0)
	case (r >= 0x2010 && r <= 0x2015) || r == 0x2212 || r == 0xFE63:
		return "-"
	case r == 0xFE64:
		return "<"
	case r == 0xFE65:
		return ">"
	case r == 0x226A:
		return "<<"
	case r == 0x226B:
		return ">>"
	}
	return string(r)
}

// neutralize 는 본문의 프레이밍 표식을 무해화한다. 표식 판정은 fold 한 사본에서 하고(`<​<`, `＜＜＜`, `BATON‑DATA` 포함),
// 치환은 원문 구간에 한다: 서식 문자를 지우고 `<`·`>`·`＜`·`＞` 를 `‹`·`›` 로 바꾼다. 단어 표식은 앞에 `‹‹‹` 를 붙인다.
func neutralize(s string) string {
	var folded []byte
	var bstart, bend []int
	for i, r := range s {
		fr := foldRune(r)
		folded = append(folded, fr...)
		for j := 0; j < len(fr); j++ {
			bstart = append(bstart, i)
			bend = append(bend, i+len(string(r)))
		}
	}
	ms := markerRe.FindAllIndex(folded, -1)
	if ms == nil {
		return globalAngle.Replace(s)
	}
	var b strings.Builder
	last := 0
	for _, m := range ms {
		os, oe := bstart[m[0]], bend[m[1]-1]
		if oe <= last {
			continue
		}
		if os < last { // 겹친 일치는 이미 처리한 부분을 잘라 낸다
			os = last
		}
		b.WriteString(s[last:os])
		seg := angleSwap.Replace(stripIgnorable(s[os:oe]))
		if folded[m[0]] != '<' {
			b.WriteString(markerPrefix)
		}
		b.WriteString(seg)
		last = oe
	}
	b.WriteString(s[last:])
	return globalAngle.Replace(b.String())
}

// stripControl 은 제어문자(Cc)·서식 문자(Cf)·줄/문단 구분자(Zl, Zp)를 제거한다(subject 용).
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return -1
		}
		return r
	}, s)
}

// isDLPNoise 는 DLP 검사 사본에서만 지우는 문자다: Cf, Mn, 변형 선택자(U+FE00~FE0F, U+E0100~E01EF), U+FFFD.
func isDLPNoise(r rune) bool {
	return isIgnorable(r) || (r >= 0xE0100 && r <= 0xE01EF) || r == 0xFFFD
}

func stripDLPNoise(s string) string {
	return strings.Map(func(r rune) rune {
		if isDLPNoise(r) {
			return -1
		}
		return r
	}, s)
}

// findTokens 는 텍스트에서 토큰·초대 코드 패턴 일치를 모두 찾는다(고유, 등장 순서).
// 각 입력은 원문, Cf 제거본, 노이즈(Cf·Mn·VS·U+FFFD) 제거본을 검사한다. 같은 문자열은 한 번만 스캔한다.
// 저장본은 바꾸지 않는다(검사 사본에서만 지운다).
func findTokens(texts ...string) []string {
	seenTok := map[string]bool{}
	scanned := map[string]bool{}
	var out []string
	scan := func(v string) {
		if v == "" || scanned[v] {
			return
		}
		scanned[v] = true
		if !strings.Contains(v, "btk_") && !strings.Contains(v, inviteCodePrefix) && !strings.Contains(v, resetInviteCodePrefix) { // 정규식 앞의 싼 필터
			return
		}
		for _, re := range []*regexp.Regexp{dlpRe, inviteRe} {
			for _, m := range re.FindAllString(v, -1) {
				if !seenTok[m] {
					seenTok[m] = true
					out = append(out, m)
				}
			}
		}
	}
	for _, t := range texts {
		scan(t)
		scan(stripFormat(t))
		scan(stripDLPNoise(t))
	}
	return out
}

// stripBodyControl 은 본문의 제어문자(Cc)를 지운다. 개행·탭은 남긴다.
func stripBodyControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cc, r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}
