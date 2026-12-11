package firewall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeHost simulates nft (the live table), systemctl and fail2ban-client.
type fakeHost struct {
	mu       sync.Mutex
	live     string // the script last loaded ("" = no table)
	cmds     []string
	reject   string // nft -c refuses scripts containing this
	firewall string // systemctl is-active firewalld
	f2b      map[string]string
}

func (h *fakeHost) run(_ context.Context, name string, args ...string) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cmds = append(h.cmds, name+" "+strings.Join(args, " "))
	switch name {
	case "nft":
		if args[0] == "list" {
			if h.live == "" {
				return []byte("Error: No such file or directory"), errors.New("exit 1")
			}
			return []byte(h.live), nil
		}
		check := args[0] == "-c"
		b, _ := os.ReadFile(args[len(args)-1])
		if h.reject != "" && strings.Contains(string(b), h.reject) {
			return []byte("Error: syntax error"), errors.New("exit 1")
		}
		if !check {
			if strings.Contains(string(b), "chain input") {
				h.live = string(b)
			} else {
				h.live = ""
			}
		}
		return nil, nil
	case "systemctl":
		if args[0] == "is-active" {
			return []byte(h.firewall + "\n"), nil
		}
		return nil, nil
	case "fail2ban-client":
		if out, ok := h.f2b[strings.Join(args, " ")]; ok {
			return []byte(out), nil
		}
		return []byte("ERROR"), errors.New("exit 255")
	}
	return nil, nil
}

// Live is the loaded script, read under the lock (the rollback timer writes it).
func (h *fakeHost) Live() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.live
}

func rig(t *testing.T) (*Manager, *fakeHost) {
	dir := t.TempDir()
	h := &fakeHost{firewall: "inactive", f2b: map[string]string{}}
	os.MkdirAll(filepath.Join(dir, "ssh", "sshd_config.d"), 0o755)
	os.WriteFile(filepath.Join(dir, "ssh", "sshd_config"), []byte("Include /etc/ssh/sshd_config.d/*.conf\n#Port 22\n"), 0o644)
	os.MkdirAll(filepath.Join(dir, "fail2ban", "jail.d"), 0o755)
	m := &Manager{StateDir: filepath.Join(dir, "state"), RulesFile: filepath.Join(dir, "etc", "firewall.nft"), Unit: filepath.Join(dir, "systemd", "mycpanel-firewall.service"),
		Nft: []string{"nft"}, Run: h.run, SSHConfig: filepath.Join(dir, "ssh", "sshd_config"), UfwConf: filepath.Join(dir, "ufw.conf"), ConfirmWithin: time.Hour,
		Openings: func() []Opening {
			return []Opening{{"80", "tcp", "websites"}, {"443", "tcp", "websites"}, {"53", "udp", "DNS"}, {"53", "tcp", "DNS"}}
		}}
	os.MkdirAll(m.StateDir, 0o700)
	m.F2B = Fail2ban{StateDir: m.StateDir, JailFile: filepath.Join(dir, "fail2ban", "jail.d", "mycpanel.conf"), FilterFile: filepath.Join(dir, "fail2ban", "filter.d", "mycpanel-panel.conf"),
		Client: []string{"fail2ban-client"}, Run: h.run, PanelLog: filepath.Join(dir, "panel", "auth-failures.log"), PanelPorts: "http,https", SSHPorts: m.SSHPorts, MailOn: func() bool { return true }}
	return m, h
}

var ctx = context.Background()

func TestSSHPortsComeFromTheConfigAndDropIns(t *testing.T) {
	m, _ := rig(t)
	if p := m.SSHPorts(); len(p) != 1 || p[0] != 22 {
		t.Fatalf("default %v", p)
	}
	os.WriteFile(filepath.Join(filepath.Dir(m.SSHConfig), "sshd_config.d", "port.conf"), []byte("Port 2222\nport 22 # both\nMatch User x\nPort 9\n"), 0o644)
	if p := m.SSHPorts(); len(p) != 2 || p[0] != 22 || p[1] != 2222 {
		t.Fatalf("%v", p)
	}
}

func TestRulesAreCheckedAndRendered(t *testing.T) {
	for _, bad := range []Settings{
		{Enabled: true, Rules: []Rule{{Port: "0", Proto: "tcp"}}},
		{Enabled: true, Rules: []Rule{{Port: "90-80", Proto: "tcp"}}},
		{Enabled: true, Rules: []Rule{{Port: "80", Proto: "icmp"}}},
		{Enabled: true, Rules: []Rule{{Port: "80", Proto: "tcp", From: []string{"10.0.0.0/33"}}}},
		{Enabled: true, Rules: []Rule{{Port: "80", Proto: "tcp", Note: `x"; flush ruleset; "`}}},
		{Enabled: true, Blocked: []string{"0.0.0.0/0"}},
		{Enabled: true, Blocked: []string{"127.0.0.1"}},
	} {
		if _, err := normalize(bad, nil); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	s, err := normalize(Settings{Enabled: true, Rules: []Rule{{Port: " 3306 ", Proto: "TCP", From: []string{"198.51.100.7", "2001:db8::/32", "10.1.2.3/8"}, Note: "office DB"}, {Port: "6000-6010", Proto: "udp"}},
		Blocked: []string{"203.0.113.9", "203.0.113.9", "2001:db8:bad::/48"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := Render(s, []Opening{{"22", "tcp", "SSH"}})
	for _, want := range []string{
		"policy drop;",
		"elements = { 203.0.113.9/32 }",
		"elements = { 2001:db8:bad::/48 }",
		"ct state established,related accept",
		`tcp dport 22 accept comment "SSH"`,
		`ip saddr { 198.51.100.7/32, 10.0.0.0/8 } tcp dport 3306 accept comment "office DB"`,
		`ip6 saddr { 2001:db8::/32 } tcp dport 3306 accept comment "office DB"`,
		"udp dport 6000-6010 accept\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Index(out, "@blocked4 drop") > strings.Index(out, "established,related accept") {
		t.Error("blocked addresses must be refused before established connections are let through")
	}
}

func TestAChangeIsRolledBackUnlessConfirmed(t *testing.T) {
	m, h := rig(t)
	m.ConfirmWithin = 50 * time.Millisecond
	dry, err := m.Apply(ctx, Spec{Settings: Settings{Enabled: true}, DryRun: true})
	if err != nil || dry.Status != "planned" || !strings.Contains(dry.Ruleset, `tcp dport 22 accept comment "SSH and SFTP (always open)"`) || h.Live() != "" {
		t.Fatalf("%v %+v live=%q", err, dry, h.Live())
	}
	res, err := m.Apply(ctx, Spec{Settings: Settings{Enabled: true, Blocked: []string{"203.0.113.9"}}})
	if err != nil || res.Status != "pending" || h.Live() == "" {
		t.Fatalf("%v %+v", err, res)
	}
	if _, err := m.Apply(ctx, Spec{Settings: Settings{Enabled: true}}); err == nil {
		t.Error("a second change while one is pending")
	}
	st, _ := m.Status(ctx)
	if !st.Pending || !st.Live || st.Token != res.Token || len(st.Settings.Blocked) != 1 {
		t.Errorf("status %+v", st)
	}
	time.Sleep(200 * time.Millisecond)
	if h.Live() != "" {
		t.Fatal("not rolled back")
	}
	if _, err := m.Confirm(ctx, res.Token); err == nil {
		t.Error("confirmed after the rollback")
	}
	if _, err := os.Stat(m.RulesFile); err == nil {
		t.Error("unconfirmed rules written for boot")
	}
	if st, _ := m.Status(ctx); st.Pending || st.Settings.Enabled {
		t.Errorf("after rollback %+v", st)
	}

	m.ConfirmWithin = time.Hour
	res, _ = m.Apply(ctx, Spec{Settings: Settings{Enabled: true, Rules: []Rule{{Port: "8443", Proto: "tcp", Note: "panel"}}}})
	if _, err := m.Confirm(ctx, "wrong"); err == nil {
		t.Error("wrong token")
	}
	if _, err := m.Confirm(ctx, res.Token); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(m.RulesFile)
	unit, _ := os.ReadFile(m.Unit)
	if !strings.Contains(string(b), "tcp dport 8443 accept") || !strings.Contains(string(unit), "ExecStart=/usr/sbin/nft -f "+m.RulesFile) || !strings.Contains(strings.Join(h.cmds, "\n"), "systemctl enable mycpanel-firewall.service") {
		t.Errorf("not persisted:\n%s\n%s", b, unit)
	}

	// a later unconfirmed change goes back to the confirmed rules, not to nothing
	m.ConfirmWithin = 50 * time.Millisecond
	m.Apply(ctx, Spec{Settings: Settings{Enabled: true}})
	time.Sleep(200 * time.Millisecond)
	if !strings.Contains(h.Live(), "tcp dport 8443 accept") {
		t.Errorf("rolled back to %q", h.Live())
	}

	if _, err := m.Apply(ctx, Spec{Settings: Settings{Enabled: false}}); err != nil || h.Live() != "" {
		t.Fatalf("disable: %v live=%q", err, h.Live())
	}
	if _, err := os.Stat(m.RulesFile); err == nil {
		t.Error("boot rules kept after disabling")
	}
}

func TestRefusedRulesAndOtherFirewalls(t *testing.T) {
	m, h := rig(t)
	h.reject = "6000"
	if _, err := m.Apply(ctx, Spec{Settings: Settings{Enabled: true, Rules: []Rule{{Port: "6000", Proto: "tcp"}}}}); err == nil || !strings.Contains(err.Error(), "nft rejected") || h.Live() != "" {
		t.Fatalf("%v", err)
	}
	h.reject = ""
	os.WriteFile(m.UfwConf, []byte("# comment\nENABLED=yes\n"), 0o644)
	if _, err := m.Apply(ctx, Spec{Settings: Settings{Enabled: true}}); err == nil || !strings.Contains(err.Error(), "ufw") {
		t.Fatalf("ufw: %v", err)
	}
	os.WriteFile(m.UfwConf, []byte("ENABLED=no\n"), 0o644)
	h.firewall = "active"
	if st, _ := m.Status(ctx); !strings.Contains(st.Conflict, "firewalld") {
		t.Errorf("firewalld: %+v", st)
	}
}

func TestFail2banJails(t *testing.T) {
	m, h := rig(t)
	f := &m.F2B
	if _, err := f.Apply(ctx, F2BSpec{Settings: F2BSettings{Enabled: true, MaxRetry: 0, FindMin: 10, BanMin: 60}}); err == nil {
		t.Error("0 retries accepted")
	}
	s := F2BSettings{Enabled: true, MaxRetry: 4, FindMin: 15, BanMin: 120, IgnoreIPs: []string{"198.51.100.7"}, Escalating: true}
	if _, err := f.Apply(ctx, F2BSpec{Settings: s}); err == nil || !strings.Contains(err.Error(), "rejected the configuration") {
		t.Fatalf("a failing test must stop it: %v", err)
	}
	if _, err := os.Stat(f.JailFile); err == nil {
		t.Error("jail file left after a failed test")
	}
	h.f2b["-t"] = "OK: configuration test is successful"
	if _, err := f.Apply(ctx, F2BSpec{Settings: s}); err != nil {
		t.Fatal(err)
	}
	jail, _ := os.ReadFile(f.JailFile)
	for _, want := range []string{"[sshd]\nenabled = true\nfilter = sshd\nport = 22\nbackend = systemd", "[postfix-sasl]", "filter = postfix[mode=auth]", "[dovecot]",
		"[mycpanel-panel]", "logpath = " + f.PanelLog, "maxretry = 4", "findtime = 15m", "bantime = 120m", "ignoreip = 127.0.0.1/8 ::1 198.51.100.7/32", "bantime.increment = true"} {
		if !strings.Contains(string(jail), want) {
			t.Errorf("missing %q in\n%s", want, jail)
		}
	}
	if _, err := os.Stat(f.PanelLog); err != nil {
		t.Error("the panel log must exist for fail2ban to start the jail")
	}
	h.f2b["status"] = "Status\n|- Number of jail:\t2\n`- Jail list:\tsshd, dovecot\n"
	h.f2b["status sshd"] = "Status for the jail: sshd\n|- Filter\n|  |- Currently failed:\t3\n|  |- Total failed:\t40\n`- Actions\n   |- Currently banned:\t2\n   `- Banned IP list:\t203.0.113.9 2001:db8::1\n"
	h.f2b["status dovecot"] = "|  |- Currently failed:\t0\n   `- Banned IP list:\t\n"
	st := f.status(ctx)
	if !st.Running || len(st.Jails) != 4 || st.Jails[0].Failed != 3 || len(st.Jails[0].Banned) != 2 || st.Jails[3].Running || st.Settings.MaxRetry != 4 {
		t.Errorf("%+v", st)
	}
	h.f2b["unban 203.0.113.9"] = "1"
	if err := f.Unban(ctx, "203.0.113.9"); err != nil {
		t.Error(err)
	}
	if err := f.Unban(ctx, "203.0.113.0/24"); err == nil {
		t.Error("unbanned a range")
	}
	if _, err := f.Apply(ctx, F2BSpec{Settings: F2BSettings{Enabled: false, MaxRetry: 4, FindMin: 15, BanMin: 120}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.JailFile); err == nil {
		t.Error("jails left when turned off")
	}
}
