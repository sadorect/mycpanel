package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/update"
)

func TestUpdateRoutes(t *testing.T) {
	me := os.Getuid()
	s, _ := domainServer(t, nil)
	if code, _ := get(t, s, "/v1/update", me); code != 503 {
		t.Errorf("off: %d", code)
	}
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{"tag_name": "v9.0.0", "body": "big"}})
	}))
	defer gh.Close()
	s.Updates = &update.Manager{StateDir: t.TempDir(), API: gh.URL, Current: Version, Arch: "amd64",
		Run: func(ctx context.Context, name string, args ...string) ([]byte, error) { return []byte("inactive"), nil }}
	code, b := get(t, s, "/v1/update", me)
	if code != 200 || b["available"] != false || b["current"] != Version {
		t.Fatalf("status: %d %v", code, b)
	}
	if _, ok := b["checked_at"]; ok {
		t.Fatalf("never checked, yet checked_at is set: %v", b)
	}
	// the panel sends {} (an empty PHP array would be [])
	if code, b := post(t, s, "/v1/update/check", "application/json", `[]`, me); code != 400 {
		t.Errorf("array body: %d %v", code, b)
	}
	code, b = post(t, s, "/v1/update/check", "application/json", `{}`, me)
	if code != 200 || b["available"] != true || b["latest"].(map[string]any)["version"] != "9.0.0" {
		t.Fatalf("check: %d %v", code, b)
	}
	if code, b := post(t, s, "/v1/update/settings", "application/json", `{"auto":true,"channel":"nightly"}`, me); code != 400 {
		t.Errorf("bad channel: %d %v", code, b)
	}
	if code, b := post(t, s, "/v1/update/settings", "application/json", `{"auto":true,"channel":"beta"}`, me); code != 200 || b["auto"] != true {
		t.Errorf("settings: %d %v", code, b)
	}
	// no release key in a test build: nothing is installed
	if code, b := post(t, s, "/v1/update/apply", "application/json", `{"version":"9.0.0"}`, me); code != 400 {
		t.Errorf("apply without a key: %d %v", code, b)
	}
}
