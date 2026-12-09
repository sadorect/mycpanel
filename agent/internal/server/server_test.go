package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/audit"
	"github.com/sadorect/mycpanel/agent/internal/processes"
	"github.com/sadorect/mycpanel/agent/internal/services"
	"github.com/sadorect/mycpanel/agent/internal/sysinfo"
)

func newServer(buf *bytes.Buffer) *Server {
	m := services.NewManager([]string{"nginx"})
	m.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		// must never receive anything but the allowlisted unit
		unit := ""
		for i, a := range args {
			if a == "nginx.service" {
				unit = a
			}
			if (a == "-u" || a == "--") && i+1 < len(args) && args[i+1] != "nginx.service" {
				panic("unexpected unit " + args[i+1])
			}
		}
		if unit == "" {
			panic("no allowlisted unit in args")
		}
		if name == "journalctl" {
			return []byte("2026-01-01T00:00:00+00:00 host nginx[1]: started\n2026-01-01T00:00:01+00:00 host nginx[1]: error <script>alert(1)</script>\n"), nil
		}
		return []byte("active\n"), nil
	}
	return &Server{
		Sys:         sysinfo.New(),
		Procs:       processes.New(),
		Sample:      5 * time.Millisecond,
		Services:    m,
		Audit:       audit.New(buf),
		AllowedUIDs: map[int]bool{os.Getuid(): true},
	}
}

func TestSocketEndToEnd(t *testing.T) {
	var buf bytes.Buffer
	s := newServer(&buf)
	sock := filepath.Join(t.TempDir(), "a.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Serve(ctx, sock, 0o660, -1)
	for i := 0; i < 50; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cl := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}

	resp, err := cl.Get("http://agent/v1/system/info")
	if err != nil {
		t.Fatal(err)
	}
	var info map[string]any
	json.NewDecoder(resp.Body).Decode(&info)
	if resp.StatusCode != 200 || info["hostname"] == "" {
		t.Fatalf("status %d body %v", resp.StatusCode, info)
	}

	resp, _ = cl.Get("http://agent/v1/services/nginx")
	if resp.StatusCode != 200 {
		t.Fatalf("services status %d", resp.StatusCode)
	}
	resp, _ = cl.Get("http://agent/v1/services/sshd;rm")
	if resp.StatusCode != 403 {
		t.Fatalf("expected 403 for non-allowlisted, got %d", resp.StatusCode)
	}
	if !strings.Contains(buf.String(), `"result":"denied"`) {
		t.Errorf("denial not audited: %s", buf.String())
	}
}

func TestPeerNotAllowed(t *testing.T) {
	var buf bytes.Buffer
	s := newServer(&buf)
	req, _ := http.NewRequest("GET", "/v1/health", nil)
	req = req.WithContext(WithUID(req.Context(), os.Getuid()+12345))
	rec := newRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.code != 403 {
		t.Fatalf("got %d", rec.code)
	}
}

func TestParseUIDs(t *testing.T) {
	m, err := ParseUIDs("0, 33")
	if err != nil || !m[0] || !m[33] || len(m) != 2 {
		t.Fatalf("%v %v", m, err)
	}
	if _, err := ParseUIDs("0,abc"); err == nil {
		t.Fatal("expected error")
	}
}

type rec struct {
	code int
	h    http.Header
	b    bytes.Buffer
}

func newRecorder() *rec                    { return &rec{h: http.Header{}, code: 200} }
func (r *rec) Header() http.Header         { return r.h }
func (r *rec) Write(p []byte) (int, error) { return r.b.Write(p) }
func (r *rec) WriteHeader(c int)           { r.code = c }

func call(t *testing.T, s *Server, path string) (int, map[string]any, []any) {
	t.Helper()
	req, _ := http.NewRequest("GET", path, nil)
	req = req.WithContext(WithUID(req.Context(), os.Getuid()))
	rec := newRecorder()
	s.Handler().ServeHTTP(rec, req)
	var obj map[string]any
	var arr []any
	if json.Unmarshal(rec.b.Bytes(), &obj) != nil {
		json.Unmarshal(rec.b.Bytes(), &arr)
	}
	return rec.code, obj, arr
}

func TestMetricsAndProcesses(t *testing.T) {
	s := newServer(&bytes.Buffer{})

	code, m, _ := call(t, s, "/v1/system/metrics")
	if code != 200 || m["cpu_count"] == nil || m["network"] == nil {
		t.Fatalf("metrics: %d %v", code, m)
	}

	code, _, procs := call(t, s, "/v1/system/processes?sort=mem&limit=5")
	if code != 200 || len(procs) == 0 || len(procs) > 5 {
		t.Fatalf("processes: %d len=%d", code, len(procs))
	}
	first := procs[0].(map[string]any)
	if _, leaked := first["cmdline"]; leaked || first["name"] == nil || first["pid"] == nil {
		t.Errorf("unexpected process shape (cmdline must never be exposed): %v", first)
	}
}

func TestBadParametersAre400(t *testing.T) {
	s := newServer(&bytes.Buffer{})
	for _, p := range []string{
		"/v1/system/processes?limit=0", "/v1/system/processes?limit=abc", "/v1/system/processes?limit=9999",
		"/v1/system/processes?sort=bogus",
		"/v1/services/nginx/logs?lines=0", "/v1/services/nginx/logs?lines=501", "/v1/services/nginx/logs?priority=9",
		"/v1/services/nginx/logs?lines=1;id",
	} {
		if code, _, _ := call(t, s, p); code != 400 {
			t.Errorf("%s: got %d want 400", p, code)
		}
	}
}

func TestServicesListAndLogs(t *testing.T) {
	var buf bytes.Buffer
	s := newServer(&buf)

	code, _, list := call(t, s, "/v1/services")
	if code != 200 || len(list) != 1 || list[0].(map[string]any)["name"] != "nginx" {
		t.Fatalf("list: %d %v", code, list)
	}

	code, obj, _ := call(t, s, "/v1/services/nginx/logs?lines=20&grep=ERROR")
	lines, _ := obj["lines"].([]any)
	if code != 200 || len(lines) != 1 || !strings.Contains(lines[0].(string), "<script>") {
		t.Fatalf("logs: %d %v (raw text must pass through unmodified; escaping is the UI's job)", code, obj)
	}

	if code, _, _ := call(t, s, "/v1/services/sshd/logs"); code != 403 {
		t.Errorf("non-allowlisted logs: %d want 403", code)
	}
	if code, _, _ := call(t, s, "/v1/services/nginx/logs/extra"); code != 404 {
		t.Errorf("extra path: %d want 404", code)
	}
	if !strings.Contains(buf.String(), `"op":"services.logs"`) {
		t.Errorf("log reads must be audited: %s", buf.String())
	}
}

func TestNewEndpointsRequireAllowedPeer(t *testing.T) {
	s := newServer(&bytes.Buffer{})
	for _, p := range []string{"/v1/system/metrics", "/v1/system/processes", "/v1/services", "/v1/services/nginx/logs"} {
		req, _ := http.NewRequest("GET", p, nil)
		req = req.WithContext(WithUID(req.Context(), os.Getuid()+777))
		rec := newRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.code != 403 {
			t.Errorf("%s: %d want 403", p, rec.code)
		}
	}
}

func TestPostIsRejected(t *testing.T) {
	s := newServer(&bytes.Buffer{})
	req, _ := http.NewRequest("POST", "/v1/services/nginx", nil)
	req = req.WithContext(WithUID(req.Context(), os.Getuid()))
	rec := newRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.code != 405 {
		t.Fatalf("got %d want 405", rec.code)
	}
}

func TestLogTimeoutIs504(t *testing.T) {
	s := newServer(&bytes.Buffer{})
	s.Services.JournalTimeout = 20 * time.Millisecond
	s.Services.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		<-ctx.Done()
		return nil, errors.New("signal: killed")
	}
	if code, _, _ := call(t, s, "/v1/services/nginx/logs"); code != 504 {
		t.Fatalf("got %d want 504", code)
	}
}
