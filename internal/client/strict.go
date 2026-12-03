package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// StrictObject 는 최상위 JSON 객체를 map 으로 읽되, 키가 정확히 중복되거나
// 대소문자만 다른 키가 둘 이상이면 오류를 돌려준다(session_ref 위장 방지).
func StrictObject(raw []byte) (map[string]json.RawMessage, error) {
	out := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(raw)) == 0 {
		return out, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, errors.New("JSON 객체가 아니다")
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := kt.(string)
		for k := range out {
			if strings.EqualFold(k, key) {
				return nil, fmt.Errorf("중복되거나 대소문자만 다른 키: %q, %q", k, key)
			}
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		out[key] = v
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("JSON 객체 뒤에 데이터가 있다")
	}
	return out, nil
}
