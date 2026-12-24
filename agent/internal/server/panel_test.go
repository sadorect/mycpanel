package server

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/panelsite"
)

func TestPanelRoutes(t *testing.T) {
	me := os.Getuid()
	s, _ := domainServer(t, nil)
	if code, _ := get(t, s, "/v1/panel", me); code != 503 {
		t.Errorf("off: %d", code)
	}
	dir := t.TempDir()
	s.Panel = &panelsite.Site{Host: "panel.example.com", Port: 8443, Root: "/var/www/mycpanel/web/public", PHPSocket: "/run/mycpanel-panel/php-fpm.sock", User: "mycpanel", Dir: filepath.Join(dir, "web"), NginxEtc: "/etc/nginx", PIDFile: filepath.Join(dir, "pid"),
		Web: s.Domains.Web, SelfDir: filepath.Join(dir, "cert"), Run: s.Domains.Run}
	if err := s.Panel.Ensure(); err != nil {
		t.Fatal(err)
	}
	code, b := get(t, s, "/v1/panel", me)
	if code != 200 || b["self_signed"] != true || b["url"] != "https://panel.example.com:8443/" {
		t.Fatalf("%d %v", code, b)
	}
	if code, b := post(t, s, "/v1/panel/certificate", "application/json", `{}`, me); code != 400 {
		t.Errorf("without ACME: %d %v", code, b)
	}
}
