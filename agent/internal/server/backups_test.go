package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/backup"
	"github.com/sadorect/mycpanel/agent/internal/domains"
)

func TestBackupRoutes(t *testing.T) {
	var buf bytes.Buffer
	s := newServer(&buf)
	me := os.Getuid()
	if code, _ := post(t, s, "/v1/backups", "application/json", `{"domain":"a.test"}`, me); code != 503 {
		t.Errorf("disabled: %d", code)
	}
	root := t.TempDir()
	sites := &domains.Manager{HomeBase: filepath.Join(root, "home"), StateDir: filepath.Join(root, "domains"),
		Users: &domains.SandboxUsers{File: filepath.Join(root, "passwd"), HomeBase: filepath.Join(root, "home")}}
	os.MkdirAll(sites.StateDir, 0o700)
	b, _ := json.Marshal(domains.Record{Domain: "a.test", User: "alice"})
	os.WriteFile(filepath.Join(sites.StateDir, "a.test.json"), b, 0o600)
	os.MkdirAll(filepath.Join(root, "home/alice/domains/a.test/public_html"), 0o755)
	os.WriteFile(filepath.Join(root, "home/alice/domains/a.test/public_html/index.html"), []byte("hi"), 0o644)
	s.Backups = &backup.Manager{Sites: sites, Dir: filepath.Join(root, "bk"), ConfigPath: filepath.Join(root, "s3.json"),
		AsUser: func(_ string, argv []string) []string { return argv }}

	code, res := post(t, s, "/v1/backups", "application/json", `{"domain":"a.test","destination":"local"}`, me)
	if code != 200 || res["status"] != "done" {
		t.Fatalf("%d %v", code, res)
	}
	id := res["id"].(string)
	files := res["manifest"].(map[string]any)["files"].(map[string]any)

	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req = req.WithContext(WithUID(req.Context(), me))
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
	rec := get("/v1/backups?domain=a.test&destination=local")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), id) {
		t.Errorf("list: %d %s", rec.Code, rec.Body)
	}
	rec = get("/v1/backups/download?domain=a.test&destination=local&id=" + id + "&file=files.tar.gz")
	if rec.Code != 200 || int64(rec.Body.Len()) != int64(files["size"].(float64)) || rec.Header().Get("Content-Length") == "" {
		t.Errorf("download: %d %d bytes", rec.Code, rec.Body.Len())
	}
	if rec := get("/v1/backups/download?domain=a.test&destination=local&id=" + id + "&file=..%2F..%2Fs3.json"); rec.Code != 404 {
		t.Errorf("file outside the backup: %d %s", rec.Code, rec.Body)
	}
	req := httptest.NewRequest("GET", "/v1/backups/download?domain=a.test&destination=local&id="+id+"&file=files.tar.gz", nil)
	req = req.WithContext(WithUID(req.Context(), 4242))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("unknown peer: %d", w.Code)
	}

	if code, res := post(t, s, "/v1/backups/restore", "application/json", `{"domain":"a.test","id":"`+id+`","destination":"local","files":true,"dry_run":true}`, me); code != 200 || res["status"] != "planned" {
		t.Errorf("restore dry run: %d %v", code, res)
	}
	if code, _ := post(t, s, "/v1/backups/restore", "application/json", `{"domain":"a.test","id":"20200101-000000","destination":"local","files":true}`, me); code != 404 {
		t.Errorf("missing backup: %d", code)
	}
	if code, res := post(t, s, "/v1/backups/verify", "application/json", `{"domain":"a.test","destination":"local"}`, me); code != 200 || res["status"] != "passed" || res["id"] != id {
		t.Errorf("verify: %d %v", code, res)
	}
	if code, res := post(t, s, "/v1/backups/copy", "application/json", `{"from":"a.test","to":"a.test","files":true,"dry_run":true}`, me); code != 400 || !strings.Contains(res["error"].(string), "onto itself") {
		t.Errorf("copy onto itself: %d %v", code, res)
	}
	if code, _ := post(t, s, "/v1/backups/copy", "application/json", `{"from":"a.test","to":"missing.test","files":true}`, me); code != 404 {
		t.Errorf("copy to a missing site: %d", code)
	}
	code, res = post(t, s, "/v1/backups/destinations", "application/json", `{"s3":{"region":"eu-west-2","bucket":"bkt","access_key":"AKIAEXAMPLE1234","secret_key":"super-secret-value","endpoint":"http://127.0.0.1:1"}}`, me)
	if code != 400 || !strings.Contains(res["error"].(string), "could not be used") {
		t.Errorf("unreachable bucket: %d %v", code, res)
	}
	if strings.Contains(buf.String(), "super-secret-value") {
		t.Fatalf("secret in the audit log:\n%s", buf.String())
	}
	if code, _ := post(t, s, "/v1/backups/delete", "application/json", `{"domain":"a.test","id":"`+id+`","destination":"local"}`, me); code != 200 {
		t.Errorf("delete: %d", code)
	}
}
