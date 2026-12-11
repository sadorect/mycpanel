package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/execx"
	"github.com/sadorect/mycpanel/agent/internal/firewall"
	"github.com/sadorect/mycpanel/agent/internal/server"
)

// setupFirewall manages nftables rules for what the enabled features need,
// plus the administrator's own, and fail2ban jails.
func setupFirewall(s *server.Server, stateDir, sandbox string, panelPort int, panelLog string) {
	etc := "/etc"
	var run execx.Runner = execx.Exec
	if sandbox != "" {
		root, _ := filepath.Abs(sandbox)
		etc = filepath.Join(root, "etc")
		os.MkdirAll(filepath.Join(etc, "fail2ban", "jail.d"), 0o755)
		os.MkdirAll(filepath.Join(etc, "ssh"), 0o755)
		run = (&sandboxFirewall{}).run
	} else {
		if _, err := os.Stat("/usr/sbin/nft"); err != nil {
			log.Fatal("--firewall: nft not found (apt install nftables)")
		}
	}
	openings := func() []firewall.Opening {
		var out []firewall.Opening
		add := func(port int, proto, why string) {
			out = append(out, firewall.Opening{Port: strconv.Itoa(port), Proto: proto, Why: why})
		}
		if s.Domains != nil {
			add(80, "tcp", "websites (HTTP, and Let's Encrypt checks)")
			add(443, "tcp", "websites (HTTPS)")
		}
		if panelPort > 0 && panelPort != 80 && panelPort != 443 {
			add(panelPort, "tcp", "this panel")
		}
		if s.DNS != nil {
			add(53, "udp", "DNS hosting")
			add(53, "tcp", "DNS hosting (large answers, zone transfers)")
		}
		if s.Mail != nil {
			for _, p := range s.Mail.PublicPorts() {
				add(p.Port, "tcp", p.Why)
			}
		}
		return out
	}
	panelPorts := "http,https"
	if panelPort > 0 && panelPort != 80 && panelPort != 443 {
		panelPorts = strconv.Itoa(panelPort)
	}
	m := &firewall.Manager{
		StateDir: filepath.Join(stateDir, "firewall"), RulesFile: filepath.Join(etc, "mycpanel", "firewall.nft"),
		Unit: filepath.Join(etc, "systemd", "system", "mycpanel-firewall.service"), Nft: []string{"nft"}, Run: run,
		Openings: openings, SSHConfig: filepath.Join(etc, "ssh", "sshd_config"), UfwConf: filepath.Join(etc, "ufw", "ufw.conf"),
		ConfirmWithin: 2 * time.Minute,
	}
	m.F2B = firewall.Fail2ban{StateDir: m.StateDir, JailFile: filepath.Join(etc, "fail2ban", "jail.d", "mycpanel.conf"),
		FilterFile: filepath.Join(etc, "fail2ban", "filter.d", "mycpanel-panel.conf"), Client: []string{"fail2ban-client"}, Run: run,
		PanelLog: panelLog, PanelPorts: panelPorts, SSHPorts: m.SSHPorts, MailOn: func() bool { return s.Mail != nil && len(s.Mail.PublicPorts()) > 0 }}
	if sandbox == "" {
		if _, err := os.Stat("/usr/bin/fail2ban-client"); err != nil {
			m.F2B.Client = nil // not installed: the page says how to install it
		}
	}
	os.MkdirAll(m.StateDir, 0o700)
	s.Firewall = m
	log.Printf("firewall management enabled (nftables table inet mycpanel)")
}

// sandboxFirewall stands in for nft, fail2ban-client and systemctl.
type sandboxFirewall struct {
	mu   sync.Mutex
	live bool
}

func (f *sandboxFirewall) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	log.Printf("sandbox: simulated %s %s", name, strings.Join(args, " "))
	switch {
	case name == "nft" && len(args) > 0 && args[0] == "list":
		if !f.live {
			return []byte("Error: No such file or directory"), os.ErrNotExist
		}
	case name == "nft" && len(args) > 1 && args[0] == "-f":
		b, _ := os.ReadFile(args[1])
		f.live = strings.Contains(string(b), "chain input")
	case name == "systemctl" && len(args) > 1 && args[0] == "is-active":
		return []byte("inactive\n"), nil
	case name == "fail2ban-client" && len(args) == 1 && args[0] == "status":
		return []byte("Status\n|- Number of jail:\t1\n`- Jail list:\tsshd\n"), nil
	case name == "fail2ban-client" && len(args) == 2 && args[0] == "status":
		return []byte("|  |- Currently failed:\t1\n   `- Banned IP list:\t203.0.113.9\n"), nil
	}
	return nil, nil
}
