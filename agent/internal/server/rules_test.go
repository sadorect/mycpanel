package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRulesRoute(t *testing.T) {
	me := os.Getuid()
	s, audit := domainServer(t, nil)
	s.Domains.AuthDir = filepath.Join(t.TempDir(), "htpasswd")
	if code, b := post(t, s, "/v1/domains", "application/json", `{"domain":"shop.test","user":"shop"}`, me); code != 200 {
		t.Fatalf("create: %d %v", code, b)
	}
	body := `{"domain":"shop.test","rules":{"canonical":"bare","redirects":[{"from":"/old","to":"/new"}],
		"protected":[{"path":"/admin","users":[{"name":"ann","password":"very secret pw"}]}],"error_pages":{"404":"/404.html"}}}`
	code, b := post(t, s, "/v1/domains/rules", "application/json", body, me)
	if code != 200 || b["status"] != "updated" {
		t.Fatalf("rules: %d %v", code, b)
	}
	if strings.Contains(audit.String(), "very secret pw") || !strings.Contains(audit.String(), `"password":"(new)"`) {
		t.Fatalf("audit log: %s", audit.String())
	}
	rec, err := s.Domains.Get("shop.test")
	if err != nil || strings.Contains(toJSON(rec), "secret") || !strings.Contains(toJSON(rec), `"/admin"`) || !strings.Contains(toJSON(rec), `"name":"ann"`) {
		t.Fatalf("record: %v %s", err, toJSON(rec))
	}
	if code, b := post(t, s, "/v1/domains/rules", "application/json", `{"domain":"shop.test","rules":{"redirects":[{"from":"/a","to":"/b; deny all"}]}}`, me); code != 400 {
		t.Fatalf("bad target: %d %v", code, b)
	}
}

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
