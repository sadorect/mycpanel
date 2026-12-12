package mcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

var protocolVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

const instructions = "Tools for a site hosting account on a mycpanel server. They act only on the token owner's own sites. " +
	"When a site misbehaves, look at get_site_status and get_recent_errors first. Tools that change things " +
	"(back_up_site, deploy_site, create_mailbox, delete_mailbox) need a token with write access; ask the user before using them."

// Server answers MCP requests (JSON-RPC 2.0).
type Server struct {
	Panel   *Panel
	Version string
	Logf    func(format string, args ...any)

	mu        sync.Mutex
	abilities map[[32]byte]abilityEntry
}

type abilityEntry struct {
	write bool
	at    time.Time
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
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

func (s *Server) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

// HandleMessage answers one JSON-RPC message, or a batch (an array). It
// returns nil when there is nothing to answer (only notifications).
func (s *Server) HandleMessage(ctx context.Context, token string, raw []byte) []byte {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '[' {
		var batch []json.RawMessage
		if err := json.Unmarshal(raw, &batch); err != nil || len(batch) == 0 {
			return mustJSON(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}})
		}
		var out []json.RawMessage
		for _, m := range batch {
			if r := s.handleOne(ctx, token, m); r != nil {
				out = append(out, r)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return mustJSON(out)
	}
	return s.handleOne(ctx, token, raw)
}

func (s *Server) handleOne(ctx context.Context, token string, raw []byte) []byte {
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return mustJSON(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}})
	}
	if req.Method == "" {
		if req.ID != nil { // a response from the client: we never ask, so ignore it
			return nil
		}
		return mustJSON(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32600, "invalid request"}})
	}
	result, rerr := s.dispatch(ctx, token, req)
	if req.ID == nil || string(req.ID) == "null" { // notification
		return nil
	}
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	if rerr != nil {
		resp.Error = rerr
	} else {
		resp.Result = result
	}
	return mustJSON(resp)
}

func (s *Server) dispatch(ctx context.Context, token string, req rpcRequest) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		v := protocolVersions[0]
		for _, pv := range protocolVersions {
			if pv == p.ProtocolVersion {
				v = pv
			}
		}
		return map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "mycpanel-mcp", "title": "mycpanel", "version": s.Version},
			"instructions":    instructions,
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "notifications/initialized", "notifications/cancelled":
		return nil, nil
	case "tools/list":
		write, err := s.canWrite(ctx, token)
		if err != nil {
			return nil, &rpcError{-32001, err.Error()}
		}
		list := []any{}
		for i := range tools {
			if !tools[i].Write || write {
				list = append(list, tools[i].describe())
			}
		}
		return map[string]any{"tools": list}, nil
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &rpcError{-32602, "invalid params"}
		}
		t := toolByName(p.Name)
		if t == nil {
			return nil, &rpcError{-32602, "unknown tool " + p.Name}
		}
		return s.callTool(ctx, token, t, p.Arguments), nil
	}
	if strings.HasPrefix(req.Method, "notifications/") {
		return nil, nil
	}
	return nil, &rpcError{-32601, "method not found: " + req.Method}
}

func (s *Server) callTool(ctx context.Context, token string, t *tool, args map[string]any) map[string]any {
	if args == nil {
		args = map[string]any{}
	}
	if t.Write {
		if write, err := s.canWrite(ctx, token); err != nil {
			return toolError(err.Error())
		} else if !write {
			return toolError("this API token may only read; create a token with write access in the panel (Settings → API tokens) to " + strings.ToLower(t.Title))
		}
	}
	start := time.Now()
	raw, err := t.call(ctx, s.Panel, token, args)
	s.logf("tool %s %s (%s)", t.Name, map[bool]string{true: "failed", false: "ok"}[err != nil], time.Since(start).Round(time.Millisecond))
	if err != nil {
		return toolError(err.Error())
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, raw, "", "  ") != nil {
		pretty.Reset()
		pretty.Write(raw)
	}
	res := map[string]any{"content": []any{map[string]any{"type": "text", "text": pretty.String()}}, "isError": false}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) == nil {
		res["structuredContent"] = obj
	}
	return res
}

func toolError(msg string) map[string]any {
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": msg}}, "isError": true}
}

// canWrite asks the panel what the token may do (cached for a minute).
func (s *Server) canWrite(ctx context.Context, token string) (bool, error) {
	if token == "" {
		return false, errors.New("no panel API token: set MYCPANEL_TOKEN (create one in the panel under Settings → API tokens)")
	}
	key := sha256.Sum256([]byte(token))
	s.mu.Lock()
	if s.abilities == nil {
		s.abilities = map[[32]byte]abilityEntry{}
	}
	e, ok := s.abilities[key]
	s.mu.Unlock()
	if ok && time.Since(e.at) < time.Minute {
		return e.write, nil
	}
	raw, err := s.Panel.Do(ctx, token, "GET", "/me", nil, nil)
	if err != nil {
		return false, err
	}
	var me struct {
		Token struct {
			Abilities []string `json:"abilities"`
		} `json:"token"`
	}
	if err := json.Unmarshal(raw, &me); err != nil {
		return false, fmt.Errorf("unexpected answer from the panel: %w", err)
	}
	write := false
	for _, a := range me.Token.Abilities {
		if a == "write" || a == "*" {
			write = true
		}
	}
	s.mu.Lock()
	if len(s.abilities) > 1000 {
		s.abilities = map[[32]byte]abilityEntry{}
	}
	s.abilities[key] = abilityEntry{write: write, at: time.Now()}
	s.mu.Unlock()
	return write, nil
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// ServeStdio speaks MCP over stdin/stdout, one JSON message per line.
func (s *Server) ServeStdio(ctx context.Context, token string, in io.Reader, out io.Writer) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	w := bufio.NewWriter(out)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if resp := s.HandleMessage(ctx, token, line); resp != nil {
			w.Write(resp)
			w.WriteByte('\n')
			if err := w.Flush(); err != nil {
				return err
			}
		}
	}
	return sc.Err()
}

// HTTPHandler speaks MCP's Streamable HTTP transport (plain JSON answers,
// no server-sent events). Every request brings its own panel API token as
// "Authorization: Bearer"; nothing is stored. Browsers' requests from
// other sites are refused (Origin), which stops DNS rebinding.
func (s *Server) HTTPHandler(allowedOrigins []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o := r.Header.Get("Origin"); o != "" && !originAllowed(o, allowedOrigins) {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		switch r.Method {
		case http.MethodPost:
		case http.MethodDelete: // ending a session: there are none
			w.WriteHeader(http.StatusNoContent)
			return
		default:
			w.Header().Set("Allow", "POST")
			http.Error(w, "use POST", http.StatusMethodNotAllowed)
			return
		}
		token := ""
		if h := r.Header.Get("Authorization"); len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
			token = strings.TrimSpace(h[7:])
		}
		if token == "" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="mycpanel"`)
			http.Error(w, "send your panel API token as Authorization: Bearer", http.StatusUnauthorized)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			http.Error(w, "cannot read the request", http.StatusBadRequest)
			return
		}
		resp := s.HandleMessage(r.Context(), token, body)
		if resp == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(resp)
	})
}

func originAllowed(origin string, allowed []string) bool {
	for _, a := range allowed {
		if strings.EqualFold(strings.TrimRight(a, "/"), origin) {
			return true
		}
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	h := u.Hostname()
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
