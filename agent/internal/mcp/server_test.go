package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakePanel answers like the panel's REST API for two tokens.
type fakePanel struct {
	mu   sync.Mutex
	seen []string // "METHOD path?query body"
}

func (f *fakePanel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.seen = append(f.seen, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+string(body)))
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	abilities := map[string]string{"Bearer 1|read": `["read"]`, "Bearer 2|write": `["read","write"]`}[r.Header.Get("Authorization")]
	if abilities == "" {
		w.WriteHeader(401)
		io.WriteString(w, `{"message":"Unauthenticated."}`)
		return
	}
	switch {
	case r.URL.Path == "/api/v1/me":
		io.WriteString(w, `{"id":1,"token":{"name":"t","abilities":`+abilities+`}}`)
	case r.URL.Path == "/api/v1/sites":
		io.WriteString(w, `{"sites":[{"domain":"shop.com","status":"active"}]}`)
	case r.URL.Path == "/api/v1/sites/nope.com/status":
		w.WriteHeader(404)
		io.WriteString(w, `{"message":"No such site."}`)
	case r.URL.Path == "/api/v1/sites/shop.com/mailboxes" && r.Method == "POST":
		w.WriteHeader(422)
		io.WriteString(w, `{"message":"invalid","errors":{"local":["The local field format is invalid."]}}`)
	default:
		io.WriteString(w, `{"ok":true}`)
	}
}

func setup(t *testing.T) (*Server, *fakePanel) {
	f := &fakePanel{}
	ts := httptest.NewServer(f)
	t.Cleanup(ts.Close)
	return &Server{Panel: &Panel{Base: ts.URL, HTTP: ts.Client()}, Version: "test"}, f
}

func rpc(t *testing.T, s *Server, token, msg string) map[string]any {
	t.Helper()
	out := s.HandleMessage(context.Background(), token, []byte(msg))
	if out == nil {
		t.Fatalf("no answer to %s", msg)
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	return m
}

func call(t *testing.T, s *Server, token, name, args string) (string, bool) {
	t.Helper()
	m := rpc(t, s, token, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`)
	res, ok := m["result"].(map[string]any)
	if !ok {
		t.Fatalf("no result: %v", m)
	}
	return res["content"].([]any)[0].(map[string]any)["text"].(string), res["isError"].(bool)
}

func toolNames(t *testing.T, s *Server, token string) []string {
	m := rpc(t, s, token, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	var names []string
	for _, x := range m["result"].(map[string]any)["tools"].([]any) {
		names = append(names, x.(map[string]any)["name"].(string))
	}
	return names
}

func TestInitializeAndList(t *testing.T) {
	s, _ := setup(t)
	m := rpc(t, s, "1|read", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"x","version":"1"}}}`)
	r := m["result"].(map[string]any)
	if r["protocolVersion"] != "2025-03-26" || r["serverInfo"].(map[string]any)["name"] != "mycpanel-mcp" {
		t.Fatalf("initialize: %v", r)
	}
	if m := rpc(t, s, "1|read", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`); m["result"].(map[string]any)["protocolVersion"] != protocolVersions[0] {
		t.Fatal("an unknown version should get the newest")
	}
	if out := s.HandleMessage(context.Background(), "1|read", []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)); out != nil {
		t.Fatalf("a notification got an answer: %s", out)
	}
	read, write := toolNames(t, s, "1|read"), toolNames(t, s, "2|write")
	if strings.Contains(strings.Join(read, ","), "deploy_site") || len(write) != len(tools) || len(read) >= len(write) {
		t.Fatalf("read %v write %v", read, write)
	}
	if m := rpc(t, s, "bad", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`); m["error"] == nil || !strings.Contains(m["error"].(map[string]any)["message"].(string), "refused the API token") {
		t.Fatalf("bad token: %v", m)
	}
	if m := rpc(t, s, "1|read", `{"jsonrpc":"2.0","id":3,"method":"nope"}`); m["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Fatalf("unknown method: %v", m)
	}
	// every schema is valid JSON with the required fields
	for _, x := range tools {
		d := x.describe()
		if _, err := json.Marshal(d); err != nil || d["inputSchema"].(map[string]any)["type"] != "object" {
			t.Fatalf("%s: %v", x.Name, err)
		}
	}
}

func TestCalls(t *testing.T) {
	s, f := setup(t)
	if text, isErr := call(t, s, "1|read", "list_sites", `{}`); isErr || !strings.Contains(text, `"domain": "shop.com"`) {
		t.Fatalf("list_sites: %s", text)
	}
	if _, isErr := call(t, s, "1|read", "get_site_logs", `{"domain":"shop.com","file":"php-error","lines":"20","grep":"Fatal error"}`); isErr {
		t.Fatal("get_site_logs failed")
	}
	if text, isErr := call(t, s, "1|read", "get_site_status", `{"domain":"nope.com"}`); !isErr || !strings.Contains(text, "404: No such site.") {
		t.Fatalf("404: %s", text)
	}
	for args, want := range map[string]string{
		`{"domain":"shop.com","file":"secret"}`:            "file must be one of",
		`{"domain":"shop.com"}`:                            "file is required",
		`{"domain":"../me","file":"error"}`:                "domain is not valid",
		`{"domain":"shop.com","file":"error","lines":2.5}`: "whole number",
		`{"domain":"shop.com","file":"error","x":1}`:       `unknown argument "x"`,
	} {
		if text, isErr := call(t, s, "1|read", "get_site_logs", args); !isErr || !strings.Contains(text, want) {
			t.Errorf("%s: %s", args, text)
		}
	}
	// a read token is refused before the panel is asked; a write token goes through
	if text, isErr := call(t, s, "1|read", "deploy_site", `{"domain":"shop.com"}`); !isErr || !strings.Contains(text, "may only read") {
		t.Fatalf("read token deploy: %s", text)
	}
	if _, isErr := call(t, s, "2|write", "back_up_site", `{"domain":"shop.com","keep":3,"databases":false}`); isErr {
		t.Fatal("back_up_site failed")
	}
	if _, isErr := call(t, s, "2|write", "delete_mailbox", `{"domain":"shop.com","local":"info"}`); isErr {
		t.Fatal("delete_mailbox failed")
	}
	if text, isErr := call(t, s, "2|write", "create_mailbox", `{"domain":"shop.com","local":"a b"}`); !isErr || !strings.Contains(text, "local: The local field format is invalid.") {
		t.Fatalf("validation error: %s", text)
	}
	got := strings.Join(f.seen, "\n")
	for _, want := range []string{
		"GET /api/v1/sites/shop.com/logs?file=php-error&grep=Fatal+error&lines=20",
		`POST /api/v1/sites/shop.com/backups {"databases":false,"keep":3}`,
		"DELETE /api/v1/sites/shop.com/mailboxes/info",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "/deploy") || strings.Contains(got, "..") {
		t.Errorf("refused calls reached the panel:\n%s", got)
	}
}

func TestBatchAndStdio(t *testing.T) {
	s, _ := setup(t)
	out := s.HandleMessage(context.Background(), "1|read", []byte(`[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","method":"notifications/initialized"},{"jsonrpc":"2.0","id":2,"method":"ping"}]`))
	var batch []map[string]any
	if err := json.Unmarshal(out, &batch); err != nil || len(batch) != 2 {
		t.Fatalf("batch: %s", out)
	}
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n\n" + `not json` + "\n" + `{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" + `{"jsonrpc":"2.0","id":"a","method":"tools/call","params":{"name":"list_sites"}}` + "\n")
	var w strings.Builder
	if err := s.ServeStdio(context.Background(), "1|read", in, &w); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(w.String()), "\n")
	if len(lines) != 3 || !strings.Contains(lines[1], "-32700") || !strings.Contains(lines[2], `"id":"a"`) || !strings.Contains(lines[2], "shop.com") {
		t.Fatalf("stdio:\n%s", w.String())
	}
}

func TestHTTP(t *testing.T) {
	s, _ := setup(t)
	h := httptest.NewServer(s.HTTPHandler([]string{"https://app.example"}))
	defer h.Close()
	post := func(token, origin, body string) (*http.Response, string) {
		req, _ := http.NewRequest("POST", h.URL, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		return res, string(b)
	}
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	if res, _ := post("", "", list); res.StatusCode != 401 || res.Header.Get("WWW-Authenticate") == "" {
		t.Fatalf("no token: %d", res.StatusCode)
	}
	if res, _ := post("1|read", "https://evil.example", list); res.StatusCode != 403 {
		t.Fatalf("foreign origin: %d", res.StatusCode)
	}
	for _, o := range []string{"", "http://localhost:3000", "https://app.example"} {
		if res, body := post("2|write", o, list); res.StatusCode != 200 || !strings.Contains(body, "deploy_site") || res.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("origin %q: %d %s", o, res.StatusCode, body)
		}
	}
	if res, _ := post("1|read", "", `{"jsonrpc":"2.0","method":"notifications/initialized"}`); res.StatusCode != 202 {
		t.Fatalf("notification: %d", res.StatusCode)
	}
	if res, err := http.Get(h.URL); err != nil || res.StatusCode != 405 {
		t.Fatalf("GET: %v %v", res.StatusCode, err)
	}
}
