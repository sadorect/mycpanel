package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/files"
)

// The server tests' binary doubles as the file helper.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "file-helper" {
		os.Exit(files.RunHelper(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

func raw(t *testing.T, s *Server, method, path, ct string, body []byte) *rec {
	t.Helper()
	req, _ := http.NewRequest(method, path, bytes.NewReader(body))
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	req = req.WithContext(WithUID(req.Context(), os.Getuid()))
	rec := newRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func TestFileRoutes(t *testing.T) {
	var buf bytes.Buffer
	s := newServer(&buf)
	if code, _ := get(t, s, "/v1/files?user=shop&path=/", os.Getuid()); code != 503 {
		t.Errorf("disabled: %d", code)
	}
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "shop"), 0o755)
	exe, _ := os.Executable()
	s.Files = &files.Manager{HomeBase: d, Exe: exe, AsUser: func(_, _ string, a []string) []string { return a },
		Accounts: func() ([]string, error) { return []string{"shop"}, nil }}

	body := []byte("hello\x00binary")
	if r := raw(t, s, "POST", "/v1/files/write?user=shop&path=/a.bin", "application/octet-stream", body); r.code != 200 {
		t.Fatalf("write %d %s", r.code, r.b.String())
	}
	if r := raw(t, s, "POST", "/v1/files/write?user=shop&path=/a.bin", "application/octet-stream", body); r.code != 409 {
		t.Errorf("no overwrite: %d", r.code)
	}
	if r := raw(t, s, "POST", "/v1/files/write?user=shop&path=/a.bin", "application/json", body); r.code != 400 {
		t.Errorf("content type: %d", r.code)
	}
	r := raw(t, s, "GET", "/v1/files/read?user=shop&path=/a.bin", "", nil)
	if r.code != 200 || !bytes.Equal(r.b.Bytes(), body) || r.h.Get("Content-Length") != "12" || r.h.Get("X-Mtime") == "" {
		t.Errorf("read %d %q %v", r.code, r.b.String(), r.h)
	}
	if r := raw(t, s, "GET", "/v1/files/read?user=shop&path=/nope", "", nil); r.code != 404 || !strings.Contains(r.b.String(), "no such file") {
		t.Errorf("missing: %d %s", r.code, r.b.String())
	}
	if r := raw(t, s, "POST", "/v1/files/op", "application/json", []byte(`{"user":"shop","op":"mkdir","path":"/dir"}`)); r.code != 200 {
		t.Errorf("mkdir %d %s", r.code, r.b.String())
	}
	code, res := get(t, s, "/v1/files?user=shop&path=/", os.Getuid())
	b, _ := json.Marshal(res)
	if code != 200 || !strings.Contains(string(b), `"name":"dir"`) || !strings.Contains(string(b), `"name":"a.bin"`) {
		t.Errorf("list %d %s", code, b)
	}
	if code, _ := get(t, s, "/v1/files?user=ghost&path=/", os.Getuid()); code != 404 {
		t.Errorf("unknown account: %d", code)
	}
	if !strings.Contains(buf.String(), `"op":"files.write"`) {
		t.Error("writes are audited")
	}
	if strings.Contains(buf.String(), "binary") {
		t.Error("file content must not reach the audit log")
	}
}
