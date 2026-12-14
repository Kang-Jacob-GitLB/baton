// Package bridge 는 baton MCP stdio 서버(JSON-RPC 2.0, 줄 단위)를 구현한다.
package bridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"baton/internal/client"
	"baton/internal/fetch"
)

// Main 은 `baton bridge` 진입점이다.
func Main(args []string) int {
	cfg := client.LoadConfig()
	s := &Server{cfg: cfg, cache: map[string]Message{}, attach: map[string]Attachment{}}
	if err := s.Serve(os.Stdin, os.Stdout); err != nil && !errors.Is(err, io.EOF) {
		fmt.Fprintln(os.Stderr, "baton bridge:", err)
		return 1
	}
	return 0
}

// Server 는 브리지 한 인스턴스다. client 는 첫 도구 호출 때 만든다(설정 오류도 도구 오류로 보이게).
type Server struct {
	cfg Config
	// 테스트에서 주입할 수 있다.
	cl *client.Client

	mu      sync.Mutex
	caTried bool                  // CA 재수령을 이미 시도했다(프로세스당 1회)
	cache   map[string]Message    // 이 프로세스에서 본 메시지(reply 대상 조회용)
	attach  map[string]Attachment // 이 프로세스에서 본 첨부 메타(attachment_save 가 서버가 준 이름·크기·sha256 으로 검증한다)
}

// Config 는 client.Config 의 별칭이다.
type Config = client.Config

// NewServer 는 주어진 설정으로 브리지를 만든다(테스트용).
func NewServer(cfg Config) *Server {
	return &Server{cfg: cfg, cache: map[string]Message{}, attach: map[string]Attachment{}}
}

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcErr         `json:"error,omitempty"`
}

// Serve 는 r 에서 한 줄씩 요청을 읽어 w 로 응답한다. EOF 면 nil.
func (s *Server) Serve(r io.Reader, w io.Writer) error {
	br := bufio.NewReaderSize(r, 1<<20)
	enc := func(v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		_, err = w.Write(append(b, '\n'))
		return err
	}
	for {
		line, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			if resp := s.handle(line); resp != nil {
				if werr := enc(resp); werr != nil {
					return werr
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}

func (s *Server) handle(line []byte) *rpcResp {
	var req rpcReq
	if err := json.Unmarshal(line, &req); err != nil {
		return &rpcResp{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcErr{-32700, "parse error"}}
	}
	if len(req.ID) == 0 { // notification: 응답하지 않는다
		return nil
	}
	resp := &rpcResp{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		resp.Result = map[string]any{
			"protocolVersion": p.ProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "baton", "version": "0.1.0"},
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": toolList()}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = &rpcErr{-32602, "invalid params"}
			break
		}
		resp.Result = s.callTool(p.Name, p.Arguments)
	default:
		resp.Error = &rpcErr{-32601, "method not found: " + req.Method}
	}
	return resp
}

func textResult(text string, isErr bool) map[string]any {
	r := map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
	if isErr {
		r["isError"] = true
	}
	return r
}

var tokenRe = regexp.MustCompile(`btk_[a-z0-9]+_[A-Za-z0-9_-]{43}`)

// errText 는 오류를 사람이 읽을 메시지로 바꾼다. ambiguous_recipient 면 후보를 덧붙인다.
func errText(err error) string {
	var ae *client.APIError
	if errors.As(err, &ae) {
		msg := ae.Message
		if msg == "" {
			msg = ae.Code
		}
		out := fmt.Sprintf("baton 서버 오류 [%s]: %s", ae.Code, msg)
		if ae.Code == "ambiguous_recipient" && len(ae.Candidates) > 0 {
			out += "\n수신자가 모호하다. 후보 중 정확한 이름(예: 사람.호스트.프로젝트#n)으로 다시 지정하라:"
			for _, c := range ae.Candidates {
				var name string
				if json.Unmarshal(c, &name) != nil {
					var o struct {
						Name string `json:"name"`
					}
					if json.Unmarshal(c, &o) == nil && o.Name != "" {
						name = o.Name
					} else {
						name = string(c)
					}
				}
				out += "\n- " + name
			}
		}
		if ae.Code == "recipient_not_found" { // recipient_admin 에는 붙이지 않는다
			out += "\n상대가 세션에서 /baton:join 해야 받을 수 있다."
		}
		switch ae.Code {
		case "mail_turn_attach":
			out += "\n메시지로 깨어난 턴에서는 첨부를 보낼 수 없다. 사람이 직접 지시하라."
		case "upload_too_slow":
			out += "\n업로드가 너무 느려 서버가 끊었다(초당 64KiB 미만). 네트워크를 확인하고 다시 시도하라."
		case "attachment_expired":
			out += "\n보존 기간이 지나 첨부 내용이 지워졌다. 보낸 쪽에 다시 보내 달라고 하라."
		case "cannot_reply_system":
			out += "\n시스템 알림에는 답장할 수 없다. 필요하면 새 메시지로 보내라."
		}
		switch ae.Code {
		case "executable_rejected":
			out += "\n실행 파일(exe·dll·스크립트·앱 패키지 등)은 대용량 첨부로도 보낼 수 없다. 압축(zip·tar·gz)해서 보내라."
		case "upgrade_required":
			out += "\n대용량 첨부를 받으려면 baton 플러그인을 업데이트해야 한다."
		case "upload_incomplete":
			out += "\n올리다 만 조각이 있다. 같은 호출을 다시 하면 이어 올린다."
		case "sha256_mismatch":
			out += "\n올린 내용의 sha256 이 선언값과 다르다(올리는 도중 파일이 바뀌었을 수 있다). 파일을 고정한 뒤 다시 보내라."
		case "too_many_uploads":
			out += "\n올리는 중인 업로드가 너무 많다(최대 4개). 끝나기를 기다리거나 다른 업로드를 정리하라."
		case "insufficient_storage":
			out += "\n서버의 디스크 여유가 부족하다. 관리자에게 알려라."
		}
		var he *hintErr
		if errors.As(err, &he) {
			out += "\n" + he.hint
		}
		switch ae.Status {
		case http.StatusUnauthorized:
			out += "\n토큰이 거부됐다. 콘솔에서 토큰을 재발급받아 /baton:token 으로 바꿔라(토큰을 대화에 붙여 넣지 않는다)."
		}
		return out
	}
	var ce *client.CertError
	if errors.As(err, &ce) {
		return ce.Error()
	}
	var pe *progressErr
	if errors.As(err, &pe) { // 실패가 아니라 진행 보고다
		return pe.Error()
	}
	return "baton 호출 실패: " + err.Error()
}

// hintErr 는 서버 오류에 사람이 읽을 안내를 덧붙인다.
type hintErr struct {
	err  error
	hint string
}

func (e *hintErr) Error() string { return e.err.Error() }
func (e *hintErr) Unwrap() error { return e.err }

// msgNotJoined 는 join 하지 않은 세션이 join 외 도구를 부를 때의 오류다.
const msgNotJoined = "이 세션은 baton에 등록돼 있지 않다. 사용자가 /baton:join 하면 쓸 수 있다."

type callCtx struct {
	st   client.SessionState
	sid  string
	args map[string]json.RawMessage
}

func (a callCtx) str(k string) string {
	var v string
	_ = json.Unmarshal(a.args[k], &v)
	return v
}

func (a callCtx) boolean(k string) bool {
	var v bool
	_ = json.Unmarshal(a.args[k], &v)
	return v
}

func (s *Server) callTool(name string, raw json.RawMessage) map[string]any {
	known := false
	for _, t := range toolList() {
		if t.Name == name {
			known = true
		}
	}
	if !known {
		return textResult("알 수 없는 도구: "+name, true)
	}
	args, err := client.StrictObject(raw)
	if err != nil {
		return textResult("인자가 올바른 JSON 객체가 아니다: "+err.Error(), true)
	}
	for _, t := range toolList() {
		if t.Name != name {
			continue
		}
		props, _ := t.InputSchema["properties"].(map[string]any)
		for k := range args {
			if _, ok := props[k]; !ok {
				return textResult("스키마에 없는 인자: "+k, true)
			}
		}
	}
	c := callCtx{args: args}
	c.sid = c.str("session_ref")
	if c.sid == "" {
		return textResult("session_ref 가 필요하다. 현재 세션 id(${CLAUDE_SESSION_ID})를 넘겨라.", true)
	}
	if !client.ValidSID(c.sid) {
		return textResult("잘못된 session_ref: "+c.sid, true)
	}
	switch name {
	case "join":
		return s.join(c)
	case "leave":
		return s.leave(c)
	}
	if !client.IsJoined(s.cfg.DataDir, c.sid) {
		if name == "whoami" {
			return textResult(fmt.Sprintf("session=(미등록)\nsession_ref=%s\nserver=%s\n%s\n미등록: 사용자가 /baton:join 하면 등록된다.\n%s",
				c.sid, s.cfg.ServerURL, s.serverCheck(), binaryInfo(s.cfg.RootDir)), false)
		}
		return textResult(msgNotJoined, true)
	}
	st, err := client.LoadState(s.cfg.DataDir, c.sid)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return textResult(msgNotJoined, true)
		}
		return textResult(err.Error(), true)
	}
	c.st = st
	cl, err := s.client()
	if err != nil {
		return textResult(err.Error(), true)
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.callTimeout(name, c))
	defer cancel()
	out, err := s.dispatch(ctx, cl, name, c)
	if err != nil {
		return textResult(errText(err), true)
	}
	return textResult(out, false)
}

// joinTimeout 은 join(등록) 한 번의 한도다. 서버가 응답하지 않을 때 도구 호출이 30초씩 붙잡히지 않게 한다.
const joinTimeout = 10 * time.Second

// caRefetchTimeout 은 client() 가 CA 지문 불일치를 만났을 때 ca.pem 을 다시 받는 시도의 한도다.
const caRefetchTimeout = 5 * time.Second

func (s *Server) client() (*client.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cl != nil {
		return s.cl, nil
	}
	cl, err := client.New(s.cfg)
	if errors.Is(err, client.ErrCAMismatch) && !s.caTried && s.cfg.CASHA256 != "" && s.cfg.DataDir != "" {
		// 서버 CA 가 교체돼 ca_sha256 을 새 값으로 바꿨다면 DATA 의 ca.pem 만 낡았다. 설정한 지문과 일치할 때만 한 번 다시 받는다
		// (FetchCA 가 지문을 검증하므로 중간자가 준 파일은 설치되지 않는다).
		s.caTried = true
		f := fetch.Fetcher{Server: s.cfg.ServerURL, DataDir: s.cfg.DataDir, CAPath: s.cfg.CAPath}
		ctx, cancel := context.WithTimeout(context.Background(), caRefetchTimeout)
		ferr := f.FetchCA(ctx, s.cfg.CASHA256)
		cancel()
		if ferr == nil {
			cl, err = client.New(s.cfg)
		}
	}
	if err != nil {
		return nil, err
	}
	s.cl = cl
	return cl, nil
}

func (s *Server) remember(msgs []Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range msgs {
		s.cache[m.ID] = m
		for _, a := range m.Attachments {
			s.attach[a.ID] = a
		}
	}
}

func (s *Server) lookupAttachment(id string) (Attachment, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.attach[id]
	return a, ok
}

func (s *Server) lookup(ctx context.Context, cl *client.Client, c callCtx, id string) (Message, error) {
	s.mu.Lock()
	m, ok := s.cache[id]
	s.mu.Unlock()
	if ok {
		return m, nil
	}
	var got Message
	if err := cl.Do(ctx, "GET", "/v1/messages/"+url.PathEscape(id), c.st.SessionKey, nil, &got); err != nil {
		return Message{}, err
	}
	if got.ID == "" {
		got.ID = id
	}
	s.remember([]Message{got})
	return got, nil
}

func (s *Server) dispatch(ctx context.Context, cl *client.Client, name string, c callCtx) (string, error) {
	key := c.st.SessionKey
	switch name {
	case "whoami":
		return fmt.Sprintf("session=%s\nsession_ref=%s\nserver=%s\n%s", c.st.Name, c.sid, s.cfg.ServerURL, binaryInfo(s.cfg.RootDir)), nil
	case "inbox":
		limit := 20
		var l int
		if json.Unmarshal(c.args["limit"], &l) == nil && l > 0 && l <= 100 {
			limit = l
		}
		var resp struct {
			Messages []Message `json:"messages"`
		}
		if err := cl.Do(ctx, "GET", fmt.Sprintf("/v1/inbox?limit=%d", limit), key, nil, &resp); err != nil {
			return "", err
		}
		s.remember(resp.Messages)
		return renderFrame("inbox", c.st.Name, resp.Messages), nil
	case "get":
		id := c.str("id")
		if id == "" {
			return "", errors.New("id 가 필요하다")
		}
		m, err := s.lookup(ctx, cl, c, id)
		if err != nil {
			return "", err
		}
		return renderFrame("get", c.st.Name, []Message{m}), nil
	case "send":
		var to []string
		_ = json.Unmarshal(c.args["to"], &to)
		var mention []string
		_ = json.Unmarshal(c.args["mention"], &mention)
		kind, subject, text := c.str("kind"), c.str("subject"), c.str("text")
		toRoom := slices.ContainsFunc(to, func(t string) bool { return strings.HasPrefix(t, "#") })
		if len(to) == 0 || kind == "" || (subject == "" && !toRoom) || text == "" {
			return "", errors.New("to, kind, subject, text 가 모두 필요하다(방 글은 subject 생략 가능)")
		}
		if kind == "reply" {
			return "", errors.New("kind=reply 는 reply 도구로 보내라")
		}
		if len(mention) > 0 && !toRoom {
			return "", errors.New("mention 은 #방 글에서만 쓸 수 있다")
		}
		if len(mention) > maxMention {
			return "", fmt.Errorf("mention 은 최대 %d명이다", maxMention)
		}
		body := map[string]any{
			"to": to, "kind": kind, "subject": subject, "text": text,
			"ack_required": c.boolean("ack_required"), "dedup_key": c.str("dedup_key"),
		}
		if len(mention) > 0 {
			body["mention"] = mention
		}
		// 본문 검사(32KiB·DLP)를 업로드보다 앞에 둔다. 본문이 거절돼도 이미 올린 파일이 용량을 차지하지 않게 한다.
		if err := checkPostBody(body); err != nil {
			return "", err
		}
		attIDs, attDone, err := s.attachFrom(ctx, cl, c)
		if err != nil {
			return "", err
		}
		if len(attIDs) > 0 {
			body["attachments"] = attIDs
		}
		out, err := s.post(ctx, cl, key, s.withMailTurn(c.sid, body))
		if err != nil && toRoom {
			err = s.oldServerCheck(ctx, cl, key, err)
		}
		return out, s.afterPost(err, attDone)
	case "reply":
		id, text := c.str("id"), c.str("text")
		if id == "" || text == "" {
			return "", errors.New("id, text 가 필요하다")
		}
		orig, err := s.lookup(ctx, cl, c, id)
		if err != nil {
			return "", err
		}
		room := strings.TrimPrefix(orig.Room, "#")
		to := orig.From.Session
		if to == "" {
			to = orig.From.Person
		}
		if room != "" { // 방 글의 답장은 같은 방에 올린다(서버도 강제한다)
			to = "#" + room
		}
		subject := orig.Subject
		if subject != "" || room == "" {
			if !strings.HasPrefix(subject, "Re: ") {
				subject = "Re: " + subject
			}
			if r := []rune(subject); len(r) > 120 {
				subject = string(r[:120])
			}
		}
		rbody := map[string]any{
			"to": []string{to}, "kind": "reply", "subject": subject, "text": text,
			"reply_to": id, "ack_required": c.boolean("ack_required"),
		}
		if err := checkPostBody(rbody); err != nil {
			return "", err
		}
		attIDs, attDone, aerr := s.attachFrom(ctx, cl, c)
		if aerr != nil {
			return "", aerr
		}
		if len(attIDs) > 0 {
			rbody["attachments"] = attIDs
		}
		out, err := s.post(ctx, cl, key, s.withMailTurn(c.sid, rbody))
		err = s.afterPost(err, attDone)
		if err != nil && room != "" {
			err = s.oldServerCheck(ctx, cl, key, err)
			var ae *client.APIError
			if errors.As(err, &ae) && ae.Code == "invalid_reply_to" {
				err = &hintErr{err, "원글이 방 글이라 같은 방(#방이름)에 올려야 한다. 방 글을 가리킨 일반 답장은 받지 않는다."}
			}
		} else if err != nil {
			var ae *client.APIError
			if errors.As(err, &ae) && ae.Code == "invalid_reply_to" {
				err = &hintErr{err, "메시지 읽기는 팀원 전원에게 공개지만 답장은 그 스레드의 참여자만 할 수 있다. 새 메시지(send)로 보내라."}
			}
		}
		return out, err
	case "attachment_save":
		return s.attachmentSave(ctx, cl, c)
	case "attachment_view":
		return s.attachmentView(ctx, cl, c)
	case "rooms":
		return s.rooms(ctx, cl, c)
	case "room_history":
		return s.roomHistory(ctx, cl, c)
	case "ack":
		id := c.str("id")
		if id == "" {
			return "", errors.New("id 가 필요하다")
		}
		if err := cl.Do(ctx, "POST", "/v1/messages/"+url.PathEscape(id)+"/ack", key, nil, nil); err != nil {
			return "", err
		}
		return "ack 완료: " + id, nil
	case "thread":
		tid := c.str("thread_id")
		if tid == "" {
			return "", errors.New("thread_id 가 필요하다")
		}
		var resp struct {
			ThreadID string    `json:"thread_id"`
			Messages []Message `json:"messages"`
		}
		if err := cl.Do(ctx, "GET", "/v1/threads/"+url.PathEscape(tid), key, nil, &resp); err != nil {
			return "", err
		}
		s.remember(resp.Messages)
		out := renderFrame("thread", c.st.Name, resp.Messages)
		for _, m := range resp.Messages {
			for _, r := range m.Recipients {
				out += fmt.Sprintf("상태 id=%s to=%s delivered_at=%s acked_at=%s\n",
					field(m.ID), field(r.Session), field(r.DeliveredAt), field(r.AckedAt))
			}
		}
		return out, nil
	case "directory":
		var resp struct {
			Sessions []struct {
				Name     string `json:"name"`
				Person   string `json:"person"`
				State    string `json:"state"`
				LastSeen string `json:"last_seen"`
			} `json:"sessions"`
		}
		if err := cl.Do(ctx, "GET", "/v1/directory", key, nil, &resp); err != nil {
			return "", err
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "세션 %d개\n", len(resp.Sessions))
		for _, e := range resp.Sessions {
			fmt.Fprintf(&sb, "- %s [%s] last_seen=%s\n", field(e.Name), field(e.State), field(e.LastSeen))
		}
		return sb.String(), nil
	}
	return "", errors.New("알 수 없는 도구: " + name)
}

// withMailTurn 은 mailturn/<session_ref> 파일이 있으면(메시지로 깨어난 턴) 요청에 mail_turn:true 를 넣는다.
// 서버의 메시지 턴 판정(ai_hop·발송 상한)과 클라이언트 가드를 맞추기 위한 보고다.
func (s *Server) withMailTurn(sid string, body map[string]any) map[string]any {
	if _, err := os.Stat(filepath.Join(s.cfg.DataDir, "mailturn", sid)); err == nil {
		body["mail_turn"] = true
	}
	return body
}

// maxTextBytes 는 서버의 본문 상한(32KiB)이다.
const maxTextBytes = 32 * 1024

// dlpNormalize 는 서버가 저장하는 형태와 같은 정규화다: 서식 문자(Cf)와 제어 문자(Cc, \n·\t 제외)를 지운다.
// 제로폭 문자 등으로 토큰 패턴을 쪼개 DLP 를 피하는 것을 막는다.
func dlpNormalize(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) || (unicode.Is(unicode.Cc, r) && r != '\n' && r != '\t') {
			return -1
		}
		return r
	}, s)
}

// checkPostBody 는 보내기 전에 클라이언트에서 하는 본문 검사다(길이 상한, 토큰 DLP).
func checkPostBody(body map[string]any) error {
	if t, ok := body["text"].(string); ok && len(t) > maxTextBytes {
		return fmt.Errorf("본문이 %d바이트로 상한(32KiB=%d바이트)을 넘는다. 줄여서 다시 보내라", len(t), maxTextBytes)
	}
	// DLP: 토큰 패턴이 본문에 있으면 보내지 않는다(PLAN 6.3). 서버 저장 형태와 같은 정규화 뒤에 검사한다.
	if tokenRe.MatchString(dlpNormalize(fmt.Sprint(body["subject"]))) || tokenRe.MatchString(dlpNormalize(fmt.Sprint(body["text"]))) {
		return errors.New("본문에 baton 토큰 패턴이 있어 보내지 않았다. 비밀값을 제거하라")
	}
	return nil
}

func (s *Server) post(ctx context.Context, cl *client.Client, key string, body map[string]any) (string, error) {
	if err := checkPostBody(body); err != nil {
		return "", err
	}
	for k, v := range body {
		if v == "" || v == nil {
			delete(body, k)
		}
	}
	var resp struct {
		ID       string   `json:"id"`
		ThreadID string   `json:"thread_id"`
		To       []string `json:"to"`
		Queued   []string `json:"queued"`
		Ended    []string `json:"ended"`
		Fallback []string `json:"console_fallback"`
		// 서버가 메시지에 실제로 연결한 첨부(보낸 개수와 같을 때만 "첨부 N개"라고 알린다).
		Attachments []Attachment `json:"attachments"`
		// 서버가 dedup_key 일치로 새로 보내지 않고 기존 메시지를 돌려준 경우(응답 모양은 서버 확정 전 가정: deduped:true).
		Deduped bool `json:"deduped"`
		AIHop   int  `json:"ai_hop"`
		// 방 글 응답(생략 가능). 서버가 이름 목록 또는 개수로 줄 수 있어 느슨하게 읽는다.
		Room           string          `json:"room"`
		Mentioned      json.RawMessage `json:"mentioned"`
		WakeSuppressed bool            `json:"wake_suppressed"`
		WakeLimited    json.RawMessage `json:"wake_limited"` // 서버는 true 를 준다(이름 배열이어도 읽는다)
		Legacy         json.RawMessage `json:"legacy"`
	}
	if err := cl.Do(ctx, "POST", "/v1/messages", key, body, &resp); err != nil {
		return "", err
	}
	legacy, _ := flexList(resp.Legacy)
	attached := ""
	if resp.Deduped {
		attached = "\n이미 보낸 메시지다(dedup_key 일치): 새로 보내지 않았다."
		if len(resp.Attachments) > 0 {
			var names []string
			for _, a := range resp.Attachments {
				names = append(names, field(a.Name))
			}
			attached += fmt.Sprintf(" 원래 연결된 첨부 %d개: %s", len(resp.Attachments), strings.Join(names, ", "))
		}
		if want, _ := body["attachments"].([]string); len(want) > 0 {
			attached += "\n이번에 새로 올린 첨부는 연결되지 않고 서버가 지웠다."
		}
	} else if want, _ := body["attachments"].([]string); len(want) > 0 {
		if len(resp.Attachments) == len(want) {
			var names []string
			for _, a := range resp.Attachments {
				names = append(names, field(a.Name))
			}
			attached = fmt.Sprintf("\n첨부 %d개: %s", len(want), strings.Join(names, ", "))
		} else {
			attached = fmt.Sprintf("\n주의: 첨부 %d개를 올렸지만 메시지에 연결되지 않았다(서버 응답의 첨부 %d개). 같은 메시지로 처리돼 첨부가 빠졌을 수 있다. 첨부가 필요하면 다시 보내라.", len(want), len(resp.Attachments))
		}
	}
	// 서버는 legacy 에 원래 세션 이름을 주고 queued·console_fallback 에는 바뀐 `<사람>.console` 을 준다. 둘을 같은 대상으로 본다.
	legacyAll := slices.Clone(legacy)
	for _, n := range legacy {
		if p, _, ok := strings.Cut(n, "."); ok {
			legacyAll = append(legacyAll, p+".console")
		}
	}
	out := fmt.Sprintf("전송 완료 id=%s thread=%s to=%s", resp.ID, resp.ThreadID, strings.Join(resp.To, ",")) + attached
	if resp.Room != "" {
		out += "\n#" + field(strings.TrimPrefix(resp.Room, "#")) + " 에 올렸다."
		names, n := flexList(resp.Mentioned)
		who := ""
		if len(names) > 0 {
			who = "(" + field(strings.Join(names, ",")) + ")"
		}
		_, hasMention := body["mention"]
		switch {
		case resp.WakeSuppressed && n > 0: // AI 턴 글: 언급은 버리고 reply_to 원글 작성 세션만 깨운다
			out += "\n메시지로 깨어난 턴이라 언급은 깨우지 않고 원글 작성자" + who + "만 깨웠다."
		case resp.WakeSuppressed:
			out += "\n메시지로 깨어난 턴이라 언급한 세션을 깨우지 않았다."
		case n > 0 && !hasMention: // 언급 없는 답장
			out += "\n원글 작성자" + who + "를 깨웠다."
		case n > 0:
			out += fmt.Sprintf(" 언급 %d명을 깨웠다%s.", n, who)
		}
		if limNames, limN := flexList(resp.WakeLimited); limN > 0 {
			out += "\n방 깨우기 한도를 넘어 언급한 세션을 깨우지 않았다"
			if len(limNames) > 0 {
				out += "(" + field(strings.Join(limNames, ",")) + ")"
			}
			out += "(글은 올라갔다. 잠시 뒤 다시 언급하거나 상대가 room_history 로 읽는다)."
		} else if string(resp.WakeLimited) == "true" {
			out += "\n방 깨우기 한도(10분에 12개)를 넘어 언급한 세션을 깨우지 않았다(글은 올라갔다. 잠시 뒤 다시 언급하거나 상대가 room_history 로 읽는다)."
		}
	}
	for _, n := range legacy {
		out += "\n옛 플러그인 세션 " + field(strings.TrimSuffix(n, ".console")) + " 은 콘솔 수신함으로 보냈다(세션은 깨우지 않는다)."
	}
	var queued []string // 폴백으로 푼 콘솔 수신함은 오프라인 대기가 아니라 아래 안내로 알린다
	for _, n := range resp.Queued {
		if !slices.Contains(resp.Fallback, n) && !slices.Contains(legacyAll, n) {
			queued = append(queued, n)
		}
	}
	if len(queued) > 0 {
		out += " (오프라인 대기: " + strings.Join(queued, ",") + ")"
	}
	var who []string // 서버가 세션 없는 사람을 콘솔 수신함으로 푼 경우만 알린다(옛 플러그인 세션 안내와 겹치면 뺀다)
	for _, n := range resp.Fallback {
		if !slices.Contains(legacyAll, n) {
			who = append(who, strings.TrimSuffix(n, ".console"))
		}
	}
	if len(who) > 0 {
		out += "\n받을 세션이 없어 " + strings.Join(who, ",") + " 의 콘솔 수신함으로 보냈다(사람이 콘솔에서 읽는다. 세션은 깨우지 않는다)."
	}
	if len(resp.Ended) > 0 {
		out += "\n주의: 종료된 세션 앞으로 보냈다(" + strings.Join(resp.Ended, ",") + "). 같은 이름으로 다시 등록되는 세션이 없으면 아무도 읽지 않고 만료된다. 급하면 사람 이름이나 person.host.project 로 다시 보내라."
	}
	return out, nil
}

// joinErrText 는 join 의 오류를 사용자가 바로 고칠 수 있는 문구로 바꾼다. 서버가 돌려준 오류(APIError)는 그대로 쓴다.
func joinErrText(err error) string {
	var ae *client.APIError
	var ce *client.CertError
	switch {
	case errors.As(err, &ae):
		return errText(err)
	case errors.As(err, &ce):
		return ce.Error()
	case errors.Is(err, client.ErrCAMismatch):
		return "baton CA 지문이 맞지 않는다. /plugin 에서 ca_sha256 설정을 확인하라."
	}
	var ue *url.Error
	var ne net.Error
	if errors.As(err, &ue) || errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded) {
		return "baton 서버에 연결할 수 없다(server_url·네트워크 확인)."
	}
	return err.Error()
}

// serverCheck 는 미등록 whoami 가 쓰는 한 줄이다. 등록 없이 토큰만으로 부르는 GET /v1/directory 로
// 서버 연결·토큰·CA 를 확인한다(세션을 만들지도 드러내지도 않는다). 값:
// server_check=ok | unreachable | token_invalid | ca_mismatch | config_error | error[ (설명)]
func (s *Server) serverCheck() string {
	cl, err := s.client()
	if err != nil {
		if errors.Is(err, client.ErrCAMismatch) {
			return "server_check=ca_mismatch (/plugin 에서 ca_sha256 설정을 확인하라)"
		}
		return "server_check=config_error (" + err.Error() + ")"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = cl.Do(ctx, "GET", "/v1/directory", "", nil, nil)
	var ae *client.APIError
	var ce *client.CertError
	switch {
	case err == nil:
		return "server_check=ok"
	case errors.As(err, &ce):
		return "server_check=ca_mismatch (서버 인증서를 ca.pem 으로 검증하지 못했다. 서버 CA 가 교체됐을 수 있다: 새 ca_sha256 을 /plugin 에서 바꾸고 재시작하라)"
	case errors.As(err, &ae) && ae.Status == http.StatusUnauthorized:
		return "server_check=token_invalid (콘솔에서 토큰을 재발급받아 /baton:token 으로 바꿔라)"
	case errors.As(err, &ae):
		return fmt.Sprintf("server_check=error (%d %s)", ae.Status, ae.Code)
	}
	return "server_check=unreachable (server_url·네트워크 확인)"
}

// join 은 이 세션을 서버에 등록하고 상태 파일·join 기록을 쓴다. 다시 불러도 같은 결과다(옛 키를 prev 로 싣는다).
// SessionStart 가 남긴 seen 기록이 없으면(-p·SDK 세션, 플러그인 갱신 전에 뜬 세션) 거부한다.
func (s *Server) join(c callCtx) map[string]any {
	seen, err := client.LoadSeen(s.cfg.DataDir, c.sid)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if strings.HasPrefix(os.Getenv("CLAUDE_CODE_ENTRYPOINT"), "sdk") {
				return textResult("이 세션(-p·SDK)은 등록할 수 없다.", true)
			}
			return textResult("이 세션의 시작 기록이 없다. 세션을 재시작한 뒤 다시 /baton:join 하라.", true)
		}
		return textResult(err.Error(), true)
	}
	cl, err := s.client()
	if err != nil {
		return textResult(joinErrText(err), true)
	}
	prev := ""
	if st, err := client.LoadState(s.cfg.DataDir, c.sid); err == nil {
		prev = st.SessionKey
	}
	ctx, cancel := context.WithTimeout(context.Background(), joinTimeout)
	defer cancel()
	res, err := client.Register(ctx, cl, c.sid, seen.CWD, "join", prev)
	if err != nil {
		return textResult(joinErrText(err), true)
	}
	if err := client.SaveState(s.cfg.DataDir, c.sid, client.SessionState{Name: res.Name, SessionKey: res.SessionKey, Server: s.cfg.ServerURL, TokenFP: client.TokenFP(s.cfg.Token)}); err != nil {
		return textResult(err.Error(), true)
	}
	if err := client.SetJoined(s.cfg.DataDir, c.sid); err != nil {
		return textResult(err.Error(), true)
	}
	return textResult(fmt.Sprintf("baton에 등록했다. 이름 %s, session_ref %s. 이제 메시지를 받는다.", res.Name, c.sid), false)
}

// leave 는 서버 등록을 끝내고 join 기록·상태 파일을 지운다. 이미 서버가 끝낸 세션(401·403·410)은 기록만 지운다.
// 서버를 부르지 못하면(네트워크 오류 등) 기록을 남겨 다시 시도할 수 있게 한다.
func (s *Server) leave(c callCtx) map[string]any {
	st, err := client.LoadState(s.cfg.DataDir, c.sid)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return textResult(err.Error(), true)
	}
	if err == nil {
		cl, err := s.client()
		if err != nil {
			return textResult(err.Error(), true)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := cl.Do(ctx, "POST", "/v1/sessions/end", st.SessionKey, nil, nil); err != nil {
			var ae *client.APIError
			if !errors.As(err, &ae) || (ae.Status != http.StatusUnauthorized && ae.Status != http.StatusForbidden && ae.Status != http.StatusGone) {
				return textResult(errText(err), true)
			}
		}
	}
	wasJoined := client.IsJoined(s.cfg.DataDir, c.sid)
	client.RemoveSession(s.cfg.DataDir, c.sid)
	_ = os.Remove(filepath.Join(s.cfg.DataDir, "mailturn", c.sid))
	_ = os.Remove(filepath.Join(s.cfg.DataDir, "idle", c.sid))
	if !wasJoined && err != nil {
		return textResult("이 세션은 baton에 등록돼 있지 않았다.", false)
	}
	return textResult("baton 등록을 끝냈다. 이 세션은 더 이상 메시지를 받지 않는다.", false)
}

// afterPost 는 메시지 발송 결과에 따라 이어 올리기 상태를 정리한다. 성공하면 지운다. 서버가 첨부를 거절했으면(invalid_attachment:
// 다른 세션이 가져갔거나 이미 연결·만료됨) 올려 둔 것이 쓸 수 없으니 상태도 지우고, 다시 호출하면 새로 올린다고 알린다.
func (s *Server) afterPost(err error, done func(invalid bool)) error {
	if err == nil {
		done(false)
		return nil
	}
	if apiCode(err) == "invalid_attachment" {
		done(true)
		return &hintErr{err, "올려 둔 첨부를 서버가 쓸 수 없다고 한다(만료됐거나 이미 연결됐거나 다른 세션이 가져갔다). 같은 호출을 다시 하면 새로 올린다."}
	}
	return err
}

// attachFrom 은 send·reply 의 attach 경로를 올리고 첨부 id 를 돌려준다. attach 가 없으면 아무것도 하지 않는다.
// done 은 메시지를 보낸 뒤에 부른다(대용량의 이어 올리기 상태를 지운다).
func (s *Server) attachFrom(ctx context.Context, cl *client.Client, c callCtx) ([]string, func(bool), error) {
	noop := func(bool) {}
	var paths []string
	if raw, ok := c.args["attach"]; ok {
		if err := json.Unmarshal(raw, &paths); err != nil {
			return nil, noop, errors.New("attach 는 경로 문자열 배열이어야 한다")
		}
	}
	if len(paths) == 0 {
		return nil, noop, nil
	}
	if s.inMailTurn(c.sid) { // 훅(fail-open)에만 기대지 않고 브리지에서도 막는다
		return nil, noop, errNoAttachInMailTurn
	}
	return s.uploadAttachments(ctx, cl, c, paths)
}
