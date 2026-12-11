package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/firewall"
)

func TestFirewallRoutes(t *testing.T) {
	me := os.Getuid()
	s, audit := domainServer(t, nil)
	if code, _ := get(t, s, "/v1/firewall", me); code != 503 {
		t.Errorf("off: %d", code)
	}
	dir := t.TempDir()
	live := false
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name == "nft" && args[0] == "list" && !live {
			return nil, os.ErrNotExist
		}
		if name == "nft" && args[0] == "-f" {
			live = true
		}
		if name == "systemctl" && args[0] == "is-active" {
			return []byte("inactive"), nil
		}
		return nil, nil
	}
	s.Firewall = &firewall.Manager{StateDir: dir, RulesFile: filepath.Join(dir, "fw.nft"), Unit: filepath.Join(dir, "fw.service"), Nft: []string{"nft"}, Run: run,
		SSHConfig: filepath.Join(dir, "sshd_config"), UfwConf: filepath.Join(dir, "ufw.conf"), ConfirmWithin: time.Hour}
	s.Firewall.F2B.SSHPorts = s.Firewall.SSHPorts
	code, b := get(t, s, "/v1/firewall", me)
	if code != 200 || b["live"] != false || len(b["managed"].([]any)) != 1 {
		t.Fatalf("status: %d %v", code, b)
	}
	if code, b := post(t, s, "/v1/firewall", "application/json", `{"settings":{"enabled":true,"rules":[{"port":"99999","proto":"tcp"}]}}`, me); code != 400 {
		t.Errorf("bad port: %d %v", code, b)
	}
	code, b = post(t, s, "/v1/firewall", "application/json", `{"settings":{"enabled":true,"rules":[],"blocked":[]}}`, me)
	if code != 200 || b["status"] != "pending" || b["token"] == "" {
		t.Fatalf("apply: %d %v", code, b)
	}
	if code, _ := post(t, s, "/v1/firewall/confirm", "application/json", `{"token":"nope"}`, me); code != 404 {
		t.Errorf("bad token: %d", code)
	}
	if code, b := post(t, s, "/v1/firewall/confirm", "application/json", `{"token":"`+b["token"].(string)+`"}`, me); code != 200 || b["status"] != "confirmed" {
		t.Fatalf("confirm: %d %v", code, b)
	}
	if strings.Contains(audit.String(), b["token"].(string)) {
		t.Error("the token reached the audit log")
	}
	if code, b := post(t, s, "/v1/firewall/fail2ban", "application/json", `{"settings":{"enabled":true,"max_retry":5,"find_min":10,"ban_min":60}}`, me); code != 400 || !strings.Contains(b["error"].(string), "not installed") {
		t.Errorf("fail2ban missing: %d %v", code, b)
	}
}
