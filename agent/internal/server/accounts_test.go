package server

import (
	"os"
	"strings"
	"testing"
)

func TestKeptAccountsOverHTTP(t *testing.T) {
	s, audit := domainServer(t, nil)
	me := os.Getuid()
	post(t, s, "/v1/domains", "application/json", `{"domain":"example.com","user":"examp"}`, me)
	if code, res := post(t, s, "/v1/domains/delete", "application/json", `{"domain":"example.com"}`, me); code != 200 {
		t.Fatalf("delete site: %d %v", code, res)
	}
	code, res := get(t, s, "/v1/accounts/kept", me)
	accs, _ := res["accounts"].([]any)
	if code != 200 || len(accs) != 1 || accs[0].(map[string]any)["user"] != "examp" {
		t.Fatalf("kept: %d %v", code, res)
	}
	if code, res := post(t, s, "/v1/accounts/delete", "application/json", `{"user":"examp"}`, me); code != 200 || res["status"] != "deleted" {
		t.Fatalf("delete account: %d %v", code, res)
	}
	if code, _ := post(t, s, "/v1/accounts/delete", "application/json", `{"user":"examp"}`, me); code != 404 {
		t.Fatalf("second delete: %d", code)
	}
	if code, _ := post(t, s, "/v1/accounts/delete", "application/json", `{"user":"Root!"}`, me); code != 400 {
		t.Fatalf("bad name: %d", code)
	}
	if !strings.Contains(audit.String(), `"op":"accounts.delete"`) {
		t.Error("not audited")
	}
}
