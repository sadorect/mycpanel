package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/apps"
	"github.com/sadorect/mycpanel/agent/internal/domains"
)

func TestAppRoutes(t *testing.T) {
	me := os.Getuid()
	s, audit := domainServer(t, nil)
	if code, _ := get(t, s, "/v1/apps", me); code != 503 {
		t.Errorf("off: %d", code)
	}
	if _, err := s.Domains.Create(domains.CreateSpec{Domain: "shop.com", User: "shop"}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	s.Apps = &apps.Manager{StateDir: dir, UnitDir: dir, EnvDir: filepath.Join(dir, "env"), Sites: s.Domains,
		Run:      func(_ context.Context, name string, args ...string) ([]byte, error) { return nil, nil },
		PortFree: func(int) bool { return true }}

	code, b := post(t, s, "/v1/apps", "application/json", `{"domain":"shop.com","name":"api","command":"./api","path":"/api","env":{"SECRET_KEY":"hunter2-very-secret"}}`, me)
	if code != 200 || b["status"] != "created" {
		t.Fatalf("set: %d %v", code, b)
	}
	if strings.Contains(audit.String(), "hunter2") || !strings.Contains(audit.String(), "SECRET_KEY") {
		t.Errorf("audit must name variables, not their values:\n%s", audit.String())
	}
	if code, b := post(t, s, "/v1/apps", "application/json", `{"domain":"shop.com","name":"Bad"}`, me); code != 400 {
		t.Errorf("bad name: %d %v", code, b)
	}
	code, b = get(t, s, "/v1/apps?domain=shop.com", me)
	if list := b["apps"].([]any); code != 200 || len(list) != 1 || list[0].(map[string]any)["port"].(float64) != 20000 {
		t.Fatalf("list: %d %v", code, b)
	}
	if code, b := get(t, s, "/v1/apps/logs?domain=shop.com&name=api&lines=20", me); code != 200 || b["lines"] == nil {
		t.Errorf("logs: %d %v", code, b)
	}
	if code, _ := get(t, s, "/v1/apps/logs?domain=shop.com&name=nope", me); code != 404 {
		t.Errorf("unknown app logs: %d", code)
	}
	if code, b := post(t, s, "/v1/apps/action", "application/json", `{"domain":"shop.com","name":"api","action":"stop"}`, me); code != 409 {
		t.Errorf("stop with a path: %d %v", code, b)
	}
	if code, b := post(t, s, "/v1/apps/delete", "application/json", `{"domain":"shop.com","name":"api"}`, me); code != 200 || b["status"] != "deleted" {
		t.Errorf("delete: %d %v", code, b)
	}
}
