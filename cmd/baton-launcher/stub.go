package main

import (
	"bufio"
	"encoding/json"
	"io"
)

// 스텁 MCP(DIST.md 6.3): 바이너리가 아직 없을 때 연결에 성공만 하고 도구는 내지 않는다.
// 연결이 성공해야 실패 캐시(15분)에 들어가지 않는다.

const stubInstructions = "baton 실행 파일을 아직 설치하지 못했다. /restart 하거나(또는 /mcp 에서 plugin:baton:mail 재연결) 그래도 안 되면 /baton:doctor 로 점검하라. 메시지를 받으려면 그 다음 /baton:join 으로 등록한다. 사용자에게 안내하라."

// brokenInstructions 는 본 바이너리가 있지만 실행되지 않을 때 스텁이 내는 안내다.
const brokenInstructions = "baton 본 바이너리가 실행되지 않는다(차단 또는 손상). 사용자에게 /baton:doctor 로 launcher reinstall 을 하고 세션을 다시 시작하라고 안내하라."

type rpcRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// validID 는 JSON-RPC 요청 id(문자열 또는 숫자)인지 본다.
func validID(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	c := raw[0]
	return c == '"' || c == '-' || (c >= '0' && c <= '9')
}

// validProtocol 은 protocolVersion 을 그대로 돌려줘도 되는 값인지 본다([0-9A-Za-z._-] 만, 빈 값 제외).
func validProtocol(v string) bool {
	if v == "" {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// stubReply 는 한 줄에 대한 응답을 만든다. 응답할 게 없으면(알림·해석 불가) nil 이다.
func stubReply(line []byte, instructions string) []byte {
	var req rpcRequest
	if json.Unmarshal(line, &req) != nil || req.Method == "" || !validID(req.ID) {
		return nil
	}
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		if !validProtocol(p.ProtocolVersion) {
			p.ProtocolVersion = fallbackProtocol
		}
		resp.Result = map[string]any{
			"protocolVersion": p.ProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "baton-setup", "version": launcherVersion},
			"instructions":    instructions,
		}
	case "tools/list":
		resp.Result = map[string]any{"tools": []any{}}
	case "ping":
		resp.Result = map[string]any{}
	default:
		resp.Error = &rpcError{Code: -32601, Message: "Method not found"}
	}
	return asciiJSON(resp)
}

// runStub 는 stdin EOF 까지 줄 단위로 응답하고 0 을 돌려준다.
func runStub(in io.Reader, out io.Writer) int { return runStubWith(in, out, stubInstructions) }

// runStubWith 는 runStub 에 instructions 문구를 지정한다.
func runStubWith(in io.Reader, out io.Writer, instructions string) int {
	r := bufio.NewReader(in)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			if reply := stubReply(line, instructions); reply != nil {
				if _, werr := out.Write(append(reply, '\n')); werr != nil {
					return 0 // 상대가 이미 닫았다
				}
			}
		}
		if err != nil {
			return 0
		}
	}
}
