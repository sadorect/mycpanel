package server

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/vimport"
)

func TestImportRoutes(t *testing.T) {
	var buf bytes.Buffer
	s := newServer(&buf)
	if code, _ := get(t, s, "/v1/imports", os.Getuid()); code != 503 {
		t.Errorf("disabled: %d", code)
	}
	d := t.TempDir()
	s.Imports = &vimport.Manager{Dir: filepath.Join(d, "imports"), Incoming: filepath.Join(d, "in"), Sites: s.Domains,
		UserTaken: func(string) bool { return false }, PHP: func() string { return "" }, AsUser: func(_ string, a []string) []string { return a }}
	if r := raw(t, s, "POST", "/v1/imports/upload?name=notes.txt", "application/octet-stream", []byte("not a backup at all")); r.code != 200 {
		t.Fatalf("upload %d %s", r.code, r.b.String())
	} else {
		var meta vimport.Meta
		json.Unmarshal(r.b.Bytes(), &meta)
		body, _ := json.Marshal(map[string]string{"id": meta.ID})
		if r := raw(t, s, "POST", "/v1/imports/analyze", "application/json", body); r.code != 400 || !strings.Contains(r.b.String(), "not a Virtualmin backup") {
			t.Errorf("analyze %d %s", r.code, r.b.String())
		}
		if r := raw(t, s, "POST", "/v1/imports/rollback", "application/json", body); r.code != 409 {
			t.Errorf("rollback before apply %d", r.code)
		}
		if code, b := get(t, s, "/v1/imports", os.Getuid()); code != 200 || len(b["imports"].([]any)) != 1 {
			t.Errorf("list %d %v", code, b)
		}
	}
	if r := raw(t, s, "POST", "/v1/imports/upload?name=../x", "application/octet-stream", nil); r.code != 400 {
		t.Errorf("bad name %d", r.code)
	}
	if r := raw(t, s, "POST", "/v1/imports/adopt", "application/json", []byte(`{"name":"missing.tar"}`)); r.code != 404 {
		t.Errorf("adopt missing %d", r.code)
	}
	if !strings.Contains(buf.String(), `"imports.upload"`) {
		t.Error("audited")
	}
}
