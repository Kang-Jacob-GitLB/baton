package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf16"
)

// escapeNonASCII 는 JSON 텍스트의 비 ASCII 문자를 \uXXXX 로 바꾼다. 비 ASCII 는 문자열 안에만
// 나타나므로 결과도 유효한 JSON 이다. 훅·MCP stdout 은 ASCII 만 쓴다(9.3).
func escapeNonASCII(b []byte) []byte {
	var sb strings.Builder
	for _, r := range string(b) {
		switch {
		case r < 0x80:
			sb.WriteRune(r)
		case r < 0x10000:
			fmt.Fprintf(&sb, `\u%04x`, r)
		default:
			r1, r2 := utf16.EncodeRune(r)
			fmt.Fprintf(&sb, `\u%04x\u%04x`, r1, r2)
		}
	}
	return []byte(sb.String())
}

// asciiJSON 은 v 를 한 줄 ASCII JSON 으로 만든다.
func asciiJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("{}")
	}
	return escapeNonASCII(b)
}
