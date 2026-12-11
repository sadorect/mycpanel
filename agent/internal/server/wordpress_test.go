package server

import (
	"os"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/wordpress"
)

func TestWordPressRoute(t *testing.T) {
	me := os.Getuid()
	s, audit := domainServer(t, nil)
	body := `{"domain":"shop.test","title":"Shop","admin":"ann","email":"ann@example.net","db":{"name":"shop_wp","user":"shop_wp","password":"db secret pw"}}`
	if code, _ := post(t, s, "/v1/wordpress/install", "application/json", body, me); code != 503 {
		t.Fatalf("off: %d", code)
	}
	s.WordPress = &wordpress.Installer{Sites: s.Domains}
	// refused before anything happens: a static site is not managed here
	if code, b := post(t, s, "/v1/wordpress/install", "application/json", strings.Replace(body, `"ann"`, `"ann smith"`, 1), me); code != 400 {
		t.Fatalf("bad admin: %d %v", code, b)
	}
	if code, _ := post(t, s, "/v1/wordpress/install", "application/json", body, me); code != 404 {
		t.Fatalf("unknown site: %d", code)
	}
	if strings.Contains(audit.String(), "db secret pw") || !strings.Contains(audit.String(), `"db":"shop_wp"`) {
		t.Fatalf("audit log: %s", audit.String())
	}
}
