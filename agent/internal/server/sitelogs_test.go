package server

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/sitelogs"
)

func TestSiteLogRoutes(t *testing.T) {
	me := os.Getuid()
	s, _ := domainServer(t, nil)
	if code, b := post(t, s, "/v1/domains", "application/json", `{"domain":"shop.test","user":"shop"}`, me); code != 200 {
		t.Fatalf("create: %d %v", code, b)
	}
	dir, err := s.Domains.LogDir("shop.test")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "error.log"), []byte("first\nsecond boom\n"), 0o644)
	code, b := get(t, s, "/v1/sites/logs?domain=shop.test&file=error&lines=10&grep=BOOM", me)
	if code != 200 || len(b["lines"].([]any)) != 1 || b["lines"].([]any)[0] != "second boom" {
		t.Fatalf("logs: %d %v", code, b)
	}
	if code, _ := get(t, s, "/v1/sites/logs?domain=shop.test&file=shadow", me); code != 400 {
		t.Fatalf("bad file: %d", code)
	}
	if code, _ := get(t, s, "/v1/sites/stats?domain=shop.test", me); code != 503 {
		t.Fatalf("stats off: %d", code)
	}
	s.Stats = &sitelogs.Stats{StateDir: t.TempDir(), Sites: s.Domains}
	code, b = get(t, s, "/v1/sites/stats?domain=shop.test&days=7", me)
	if code != 200 || len(b["days"].([]any)) != 7 {
		t.Fatalf("stats: %d %v", code, b)
	}
	if code, _ := get(t, s, "/v1/sites/stats?domain=nope.test", me); code != 404 {
		t.Fatalf("unknown site: %d", code)
	}
}
