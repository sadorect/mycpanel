package firewall

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/execx"
)

// TestLiveNftables runs against the real nft as root (FIREWALL_LIVE=1, in a
// container with CAP_NET_ADMIN): check mode, apply, rollback, confirm, boot
// file, disable. FIREWALL_KEEP=path leaves the confirmed rules there for a
// traffic test from another container.
func TestLiveNftables(t *testing.T) {
	if os.Getenv("FIREWALL_LIVE") == "" {
		t.Skip("FIREWALL_LIVE not set")
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "sshd_config"), []byte("Port 22\n"), 0o644)
	m := &Manager{StateDir: filepath.Join(dir, "state"), RulesFile: filepath.Join(dir, "firewall.nft"), Unit: filepath.Join(dir, "mycpanel-firewall.service"),
		Nft: []string{"nft"}, Run: execx.Exec, SSHConfig: filepath.Join(dir, "sshd_config"), UfwConf: filepath.Join(dir, "ufw.conf"), ConfirmWithin: 300 * time.Millisecond,
		Openings: func() []Opening { return []Opening{{"80", "tcp", "websites"}, {"53", "udp", "DNS"}} }}
	m.F2B.SSHPorts = m.SSHPorts
	os.MkdirAll(m.StateDir, 0o700)
	list := func() string {
		out, _ := execx.Exec(ctx, "nft", "list", "table", "inet", "mycpanel")
		return string(out)
	}
	allowFrom := os.Getenv("FIREWALL_ALLOW_FROM")
	if allowFrom == "" {
		allowFrom = "192.0.2.1"
	}
	s := Settings{Enabled: true, Rules: []Rule{{Port: "8080", Proto: "tcp", From: []string{allowFrom, "2001:db8::/32"}, Note: "office"}, {Port: "6000-6010", Proto: "udp"}},
		Blocked: []string{"203.0.113.0/24", "2001:db8:bad::1"}}
	if os.Getenv("FIREWALL_BLOCK") != "" {
		s.Blocked = append(s.Blocked, os.Getenv("FIREWALL_BLOCK"))
	}
	if _, err := m.Apply(ctx, Spec{Settings: s, DryRun: true}); err != nil {
		t.Fatalf("real nft -c refused the rules: %v", err)
	}
	if strings.Contains(list(), "chain input") {
		t.Fatal("a dry run changed the rules")
	}
	res, err := m.Apply(ctx, Spec{Settings: s})
	if err != nil {
		t.Fatal(err)
	}
	got := list()
	for _, want := range []string{"policy drop", "tcp dport 22 accept", "tcp dport 8080 accept", "udp dport 6000-6010 accept", "203.0.113.0/24", "@blocked4 drop"} {
		if !strings.Contains(got, want) {
			t.Errorf("live ruleset lacks %q:\n%s", want, got)
		}
	}
	time.Sleep(time.Second)
	if strings.Contains(list(), "chain input") {
		t.Fatal("not rolled back")
	}
	m.ConfirmWithin = time.Hour
	res, err = m.Apply(ctx, Spec{Settings: s})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Confirm(ctx, res.Token); err != nil && !strings.Contains(err.Error(), "systemctl") {
		t.Fatal(err)
	}
	b, err := os.ReadFile(m.RulesFile)
	if err != nil {
		t.Fatal("no boot file: ", err)
	}
	// the boot file loads on its own (as the unit does), also over existing rules
	if out, err := execx.Exec(ctx, "nft", "-f", m.RulesFile); err != nil {
		t.Fatalf("boot file: %s %v", out, err)
	}
	if keep := os.Getenv("FIREWALL_KEEP"); keep != "" {
		os.WriteFile(keep, b, 0o644)
		return
	}
	if _, err := m.Apply(ctx, Spec{Settings: Settings{Enabled: false}}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(list(), "chain input") {
		t.Error("rules left after disabling")
	}
}
