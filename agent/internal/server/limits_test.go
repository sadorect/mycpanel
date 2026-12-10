package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/limits"
)

func TestLimitsRoutes(t *testing.T) {
	var buf bytes.Buffer
	s := newServer(&buf)
	me := os.Getuid()
	if code, _ := post(t, s, "/v1/limits", "application/json", `{"user":"shop"}`, me); code != 503 {
		t.Errorf("disabled: %d", code)
	}
	d := t.TempDir()
	s.Limits = &limits.Manager{StateDir: filepath.Join(d, "s"), UnitDir: filepath.Join(d, "u"), CgroupRoot: d, HomeBase: d,
		Run:      func(context.Context, string, ...string) ([]byte, error) { return nil, nil },
		Accounts: func() ([]string, error) { return []string{"shop"}, nil },
		UID:      func(string) (int, error) { return 1001, nil }}
	if code, res := post(t, s, "/v1/limits", "application/json", `{"user":"shop","custom":true,"limits":{"memory_mb":512}}`, me); code != 200 || res["status"] != "updated" {
		t.Fatalf("%d %v", code, res)
	}
	if code, _ := post(t, s, "/v1/limits", "application/json", `{"user":"ghost","custom":true}`, me); code != 404 {
		t.Errorf("unknown account: %d", code)
	}
	if code, _ := post(t, s, "/v1/limits/defaults", "application/json", `{"limits":{"memory_mb":5}}`, me); code != 400 {
		t.Errorf("invalid defaults: %d", code)
	}
	code, res := get(t, s, "/v1/limits?user=shop", me)
	accs, _ := res["accounts"].([]any)
	if code != 200 || len(accs) != 1 || accs[0].(map[string]any)["limits"].(map[string]any)["memory_mb"].(float64) != 512 {
		t.Errorf("%d %v", code, res)
	}
}

func get(t *testing.T, s *Server, path string, uid int) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest("GET", path, nil)
	req = req.WithContext(WithUID(req.Context(), uid))
	rec := newRecorder()
	s.Handler().ServeHTTP(rec, req)
	var obj map[string]any
	json.Unmarshal(rec.b.Bytes(), &obj)
	return rec.code, obj
}
