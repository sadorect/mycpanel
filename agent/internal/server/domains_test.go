package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
)

func domainServer(t *testing.T, testFails *bool) (*Server, *bytes.Buffer) {
	t.Helper()
	root := t.TempDir()
	web, _ := domains.NewWebServer("nginx", filepath.Join(root, "etc"))
	os.MkdirAll(web.AvailableDir, 0o755)
	os.MkdirAll(web.EnabledDir, 0o755)
	os.MkdirAll(filepath.Join(root, "home"), 0o755)
	var buf bytes.Buffer
	s := newServer(&buf)
	s.Domains = &domains.Manager{
		Web: web, HomeBase: filepath.Join(root, "home"), StateDir: filepath.Join(root, "state"), BackupDir: filepath.Join(root, "bak"),
		Users: &domains.SandboxUsers{File: filepath.Join(root, "passwd"), HomeBase: filepath.Join(root, "home")},
		Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "nginx" && testFails != nil && *testFails {
				return nil, &execx.ExitError{Err: errors.New("exit 1"), Stderr: "nginx: [emerg] bad thing"}
			}
			if name == "systemctl" && args[0] == "is-active" {
				return []byte("active\n"), nil
			}
			return nil, nil
		},
	}
	return s, &buf
}

func post(t *testing.T, s *Server, path, contentType, body string, uid int) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest("POST", path, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req = req.WithContext(WithUID(req.Context(), uid))
	rec := newRecorder()
	s.Handler().ServeHTTP(rec, req)
	var obj map[string]any
	json.Unmarshal(rec.b.Bytes(), &obj)
	return rec.code, obj
}

func TestDomainLifecycleOverHTTP(t *testing.T) {
	s, audit := domainServer(t, nil)
	me := os.Getuid()

	code, res := post(t, s, "/v1/domains", "application/json", `{"domain":"example.com","user":"examp","dry_run":true}`, me)
	if code != 200 || res["status"] != "planned" || !strings.Contains(res["config"].(string), "example.com") {
		t.Fatalf("dry run: %d %v", code, res)
	}
	code, res = post(t, s, "/v1/domains", "application/json", `{"domain":"example.com","user":"examp"}`, me)
	if code != 200 || res["status"] != "created" {
		t.Fatalf("create: %d %v", code, res)
	}
	code, res = post(t, s, "/v1/domains", "application/json", `{"domain":"example.com","user":"examp"}`, me)
	if code != 200 || res["status"] != "unchanged" {
		t.Fatalf("repeat: %d %v", code, res)
	}
	_, _, list := call(t, s, "/v1/domains")
	if len(list) != 1 || list[0].(map[string]any)["domain"] != "example.com" {
		t.Fatalf("list: %v", list)
	}
	code, res = post(t, s, "/v1/domains/delete", "application/json", `{"domain":"example.com","remove_user":true}`, me)
	if code != 200 || res["status"] != "deleted" {
		t.Fatalf("delete: %d %v", code, res)
	}
	for _, op := range []string{`"op":"domains.create"`, `"op":"domains.delete"`, `"domain":"example.com"`} {
		if !strings.Contains(audit.String(), op) {
			t.Errorf("audit missing %s", op)
		}
	}
}

func TestDomainRequestValidation(t *testing.T) {
	s, _ := domainServer(t, nil)
	me := os.Getuid()
	cases := []struct {
		name, path, ct, body string
		want                 int
	}{
		{"no content type", "/v1/domains", "", `{"domain":"a.com","user":"abc"}`, 400},
		{"form encoded", "/v1/domains", "application/x-www-form-urlencoded", `domain=a.com`, 400},
		{"unknown field", "/v1/domains", "application/json", `{"domain":"a.com","user":"abc","shell":"/bin/bash"}`, 400},
		{"two objects", "/v1/domains", "application/json", `{"domain":"a.com","user":"abc"}{"domain":"b.com","user":"abc"}`, 400},
		{"not json", "/v1/domains", "application/json", `domain=a.com`, 400},
		{"too large", "/v1/domains", "application/json", `{"domain":"` + strings.Repeat("a", 70000) + `.com","user":"abc"}`, 400},
		{"invalid domain", "/v1/domains", "application/json", `{"domain":"bad_domain.com","user":"abc"}`, 400},
		{"reserved user", "/v1/domains", "application/json", `{"domain":"a.com","user":"root"}`, 400},
		{"unknown site", "/v1/domains/delete", "application/json", `{"domain":"nope.com"}`, 404},
	}
	for _, c := range cases {
		if code, body := post(t, s, c.path, c.ct, c.body, me); code != c.want {
			t.Errorf("%s: got %d want %d (%v)", c.name, code, c.want, body)
		}
	}

	post(t, s, "/v1/domains", "application/json", `{"domain":"taken.com","user":"first"}`, me)
	if code, _ := post(t, s, "/v1/domains", "application/json", `{"domain":"taken.com","user":"second"}`, me); code != 409 {
		t.Errorf("conflict: %d", code)
	}

	req, _ := http.NewRequest("GET", "/v1/domains/delete", nil)
	req = req.WithContext(WithUID(req.Context(), me))
	rec := newRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.code != 405 {
		t.Errorf("GET delete: %d want 405", rec.code)
	}
}

func TestConfigTestFailureIs422WithTheServersExplanation(t *testing.T) {
	fails := true
	s, _ := domainServer(t, &fails)

	code, res := post(t, s, "/v1/domains", "application/json", `{"domain":"example.com","user":"examp"}`, os.Getuid())

	if code != 422 || !strings.Contains(res["output"].(string), "emerg") || res["rollback_incomplete"] != false {
		t.Fatalf("got %d %v", code, res)
	}
	if recs, _ := s.Domains.List(); len(recs) != 0 {
		t.Fatal("nothing may remain after a failed config test")
	}
}

func TestDomainWritesNeedAnAllowedPeerAndConfiguration(t *testing.T) {
	s, _ := domainServer(t, nil)
	if code, _ := post(t, s, "/v1/domains", "application/json", `{"domain":"a.com","user":"abc"}`, os.Getuid()+999); code != 403 {
		t.Errorf("foreign peer: %d want 403", code)
	}
	s.Domains = nil
	if code, _ := post(t, s, "/v1/domains", "application/json", `{"domain":"a.com","user":"abc"}`, os.Getuid()); code != 503 {
		t.Errorf("not configured: %d want 503", code)
	}
}

func TestPHPVersionsAndUpdateRoutes(t *testing.T) {
	s, _ := domainServer(t, nil)
	me := os.Getuid()
	s.Domains.PHP = &domains.PHP{Versions: map[string]domains.PHPVersion{
		"8.3": {Version: "8.3", PoolDir: t.TempDir(), Service: "php8.3-fpm", TestCmd: []string{"php-fpm8.3", "-t"}},
	}, SocketDir: "/run/php", WebGroup: "www-data", MaxChildren: 5}

	req, _ := http.NewRequest("GET", "/v1/php", nil)
	req = req.WithContext(WithUID(req.Context(), me))
	rec := newRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.code != 200 || !strings.Contains(rec.b.String(), `"versions":["8.3"]`) {
		t.Fatalf("%d %s", rec.code, rec.b.String())
	}
	post(t, s, "/v1/domains", "application/json", `{"domain":"shop.com","user":"shop"}`, me)
	code, res := post(t, s, "/v1/domains/update", "application/json", `{"domain":"shop.com","php":"8.3","web_dir":"public","dry_run":true}`, me)
	if code != 200 || res["status"] != "planned" || res["pool_config"] == nil {
		t.Fatalf("%d %v", code, res)
	}
	if code, _ := post(t, s, "/v1/domains/update", "application/json", `{"domain":"shop.com","php":"7.0"}`, me); code != 400 {
		t.Errorf("uninstalled version: %d", code)
	}
	if code, _ := post(t, s, "/v1/domains/update", "application/json", `{"domain":"nope.com"}`, me); code != 404 {
		t.Errorf("unknown site: %d", code)
	}
	if code, _ := post(t, s, "/v1/domains/update", "application/json", `{"domain":"shop.com","extra":1}`, me); code != 400 {
		t.Errorf("unknown field: %d", code)
	}
}
