package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/audit"
	"github.com/sadorect/mycpanel/agent/internal/services"
	"github.com/sadorect/mycpanel/agent/internal/sysinfo"
)

func newServer(buf *bytes.Buffer) *Server {
	m := services.NewManager([]string{"nginx"})
	m.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		// must never receive anything but the allowlisted unit
		if args[len(args)-1] != "nginx.service" {
			panic("unexpected unit " + args[len(args)-1])
		}
		return []byte("active\n"), nil
	}
	return &Server{
		Sys:         sysinfo.New(),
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
