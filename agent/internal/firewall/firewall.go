// Package firewall keeps the server's incoming traffic to what its
// features need (nftables, in a table of its own: inet mycpanel) and runs
// fail2ban jails against password guessing.
//
// Changes that could cut the administrator off are applied live first and
// rolled back automatically unless the panel confirms them within
// ConfirmWithin: the panel confirms from the next browser request, which
// proves the panel is still reachable. Only a confirmed ruleset is written
// to disk and loaded at boot (mycpanel-firewall.service), so a reboot also
// brings back the last good rules. The SSH ports are always open.
package firewall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

const (
	marker     = "# managed-by: mycpanel"
	table      = "mycpanel"
	maxRules   = 200
	maxBlocked = 2000
)

// Opening is a port a feature of this server needs open to everyone.
type Opening struct {
	Port  string `json:"port"`
	Proto string `json:"proto"`
	Why   string `json:"why"`
}

// Rule is an extra opening an administrator added.
type Rule struct {
	Port  string   `json:"port"`           // 8080 or 6000-6010
	Proto string   `json:"proto"`          // tcp or udp
	From  []string `json:"from,omitempty"` // addresses or CIDR ranges; none = anywhere
	Note  string   `json:"note,omitempty"`
}

// Settings is what the administrator chose.
type Settings struct {
	Enabled bool     `json:"enabled"`
	Rules   []Rule   `json:"rules"`
	Blocked []string `json:"blocked"` // addresses or ranges refused entirely
}

type Manager struct {
	StateDir  string // /var/lib/mycpanel/firewall
	RulesFile string // /etc/mycpanel/firewall.nft (loaded at boot)
	Unit      string // /etc/systemd/system/mycpanel-firewall.service
	Nft       []string
	Run       execx.Runner
	// Openings lists what the enabled features need (web, DNS, mail...).
	Openings func() []Opening
	// SSHConfig is sshd_config; its Port lines (and those of its
	// sshd_config.d drop-ins) say which ports stay open.
	SSHConfig string
	// UfwConf and the firewalld unit tell whether another firewall manages
	// this server (then the panel's stays off).
	UfwConf       string
	ConfirmWithin time.Duration
	Now           func() time.Time

	F2B Fail2ban

	mu      sync.Mutex
	pending *pending
}

type pending struct {
	token    string
	deadline time.Time
	prev     Settings
	prevLive bool
	next     Settings
	timer    *time.Timer
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) statePath() string { return filepath.Join(m.StateDir, "settings.json") }

func (m *Manager) load() (Settings, error) {
	var s Settings
	b, err := os.ReadFile(m.statePath())
	if errors.Is(err, os.ErrNotExist) {
		return Settings{Rules: []Rule{}, Blocked: []string{}}, nil
	}
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(b, &s)
	if s.Rules == nil {
		s.Rules = []Rule{}
	}
	if s.Blocked == nil {
		s.Blocked = []string{}
	}
	return s, err
}

func (m *Manager) save(s Settings) error {
	if err := os.MkdirAll(m.StateDir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(s, "", "  ")
	return writeAtomic(m.statePath(), b, 0o600)
}

func writeAtomic(path string, b []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

var sshPortRe = regexp.MustCompile(`(?i)^\s*Port\s+(\d{1,5})\s*(#.*)?$`)

// SSHPorts reads the Port lines of sshd_config and its drop-ins (22 when
// none is set).
func (m *Manager) SSHPorts() []int {
	files := []string{m.SSHConfig}
	if d, err := filepath.Glob(filepath.Join(filepath.Dir(m.SSHConfig), "sshd_config.d", "*.conf")); err == nil {
		sort.Strings(d)
		files = append(files, d...)
	}
	seen := map[int]bool{}
	var out []int
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "match ") {
				break // Port cannot be set inside Match blocks
			}
			if mm := sshPortRe.FindStringSubmatch(line); mm != nil {
				if p, _ := strconv.Atoi(mm[1]); p > 0 && p < 65536 && !seen[p] {
					seen[p] = true
					out = append(out, p)
				}
			}
		}
	}
	if len(out) == 0 {
		out = []int{22}
	}
	sort.Ints(out)
	return out
}

func (m *Manager) managed() []Opening {
	var out []Opening
	for _, p := range m.SSHPorts() {
		out = append(out, Opening{strconv.Itoa(p), "tcp", "SSH and SFTP (always open)"})
	}
	if m.Openings != nil {
		out = append(out, m.Openings()...)
	}
	return out
}

// Conflict names another firewall that manages this server, if any.
func (m *Manager) Conflict(ctx context.Context) string {
	if b, err := os.ReadFile(m.UfwConf); err == nil && regexp.MustCompile(`(?m)^\s*ENABLED\s*=\s*yes`).Match(b) {
		return "ufw is enabled on this server: turn it off (ufw disable) to let the panel manage the firewall, or keep managing it with ufw"
	}
	if out, _ := m.Run(ctx, "systemctl", "is-active", "firewalld"); strings.TrimSpace(string(out)) == "active" {
		return "firewalld is running on this server: stop and disable it to let the panel manage the firewall, or keep managing it with firewalld"
	}
	return ""
}

// Status is the firewall as the panel shows it.
type Status struct {
	Settings Settings  `json:"settings"`
	Managed  []Opening `json:"managed"`
	Live     bool      `json:"live"`
	Conflict string    `json:"conflict,omitempty"`
	// Pending: applied, waiting for the panel's confirmation.
	Pending  bool      `json:"pending"`
	Token    string    `json:"token,omitempty"`
	Deadline time.Time `json:"deadline,omitempty"`
	Fail2ban F2BStatus `json:"fail2ban"`
}

func (m *Manager) Status(ctx context.Context) (*Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.load()
	if err != nil {
		return nil, err
	}
	st := &Status{Settings: s, Managed: m.managed(), Conflict: m.Conflict(ctx)}
	_, err = m.Run(ctx, m.Nft[0], append(m.Nft[1:], "list", "table", "inet", table)...)
	st.Live = err == nil
	if p := m.pending; p != nil {
		st.Settings, st.Pending, st.Token, st.Deadline = p.next, true, p.token, p.deadline
	}
	st.Fail2ban = m.F2B.status(ctx)
	return st, nil
}

var (
	portRe = regexp.MustCompile(`^([0-9]{1,5})(?:-([0-9]{1,5}))?$`)
	noteRe = regexp.MustCompile(`^[\p{L}\p{N} .,:()/_-]{0,60}$`)
)

func parsePrefix(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return p, err
		}
		return p.Masked(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()), nil
}

func normalize(s Settings, ssh []int) (Settings, error) {
	out := Settings{Enabled: s.Enabled, Rules: []Rule{}, Blocked: []string{}}
	if len(s.Rules) > maxRules {
		return out, domains.Invalid(fmt.Sprintf("at most %d rules", maxRules))
	}
	for i, r := range s.Rules {
		mm := portRe.FindStringSubmatch(strings.TrimSpace(r.Port))
		if mm == nil {
			return out, domains.Invalid(fmt.Sprintf("rule %d: the port is a number (8080) or a range (6000-6010)", i+1))
		}
		lo, _ := strconv.Atoi(mm[1])
		hi := lo
		if mm[2] != "" {
			hi, _ = strconv.Atoi(mm[2])
		}
		if lo < 1 || hi > 65535 || hi < lo {
			return out, domains.Invalid(fmt.Sprintf("rule %d: ports are 1-65535", i+1))
		}
		port := strconv.Itoa(lo)
		if hi != lo {
			port += "-" + strconv.Itoa(hi)
		}
		proto := strings.ToLower(strings.TrimSpace(r.Proto))
		if proto != "tcp" && proto != "udp" {
			return out, domains.Invalid(fmt.Sprintf("rule %d: the protocol is tcp or udp", i+1))
		}
		var from []string
		for _, f := range r.From {
			if strings.TrimSpace(f) == "" {
				continue
			}
			p, err := parsePrefix(f)
			if err != nil {
				return out, domains.Invalid(fmt.Sprintf("rule %d: %q is not an address or range", i+1, f))
			}
			from = append(from, p.String())
		}
		if len(from) > 50 {
			return out, domains.Invalid(fmt.Sprintf("rule %d: at most 50 sources", i+1))
		}
		note := strings.TrimSpace(r.Note)
		if !noteRe.MatchString(note) {
			return out, domains.Invalid(fmt.Sprintf("rule %d: the note is up to 60 letters, digits, spaces and . , : ( ) / _ -", i+1))
		}
		out.Rules = append(out.Rules, Rule{Port: port, Proto: proto, From: from, Note: note})
	}
	if len(s.Blocked) > maxBlocked {
		return out, domains.Invalid(fmt.Sprintf("at most %d blocked addresses", maxBlocked))
	}
	seen := map[string]bool{}
	for _, b := range s.Blocked {
		if strings.TrimSpace(b) == "" {
			continue
		}
		p, err := parsePrefix(b)
		if err != nil {
			return out, domains.Invalid(fmt.Sprintf("%q is not an address or range to block", b))
		}
		if p.Bits() < 8 && p.Addr().Is4() || p.Bits() < 16 && p.Addr().Is6() {
			return out, domains.Invalid(fmt.Sprintf("%s is too wide to block", p))
		}
		if p.Addr().IsLoopback() {
			return out, domains.Invalid("this server's own loopback addresses cannot be blocked")
		}
		if !seen[p.String()] {
			seen[p.String()] = true
			out.Blocked = append(out.Blocked, p.String())
		}
	}
	_ = ssh
	return out, nil
}

// Render is the nftables script for s: it replaces the mycpanel table in
// one transaction.
func Render(s Settings, managed []Opening) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s (the panel rewrites this file: change the firewall on its Firewall page)\n", marker)
	b.WriteString("table inet " + table + "\ndelete table inet " + table + "\n")
	b.WriteString("table inet " + table + " {\n")
	var v4, v6 []string
	for _, p := range s.Blocked {
		if strings.Contains(p, ":") {
			v6 = append(v6, p)
		} else {
			v4 = append(v4, p)
		}
	}
	set := func(name, typ string, elems []string) {
		fmt.Fprintf(&b, "\tset %s {\n\t\ttype %s\n\t\tflags interval\n", name, typ)
		if len(elems) > 0 {
			fmt.Fprintf(&b, "\t\tauto-merge\n\t\telements = { %s }\n", strings.Join(elems, ", "))
		}
		b.WriteString("\t}\n")
	}
	set("blocked4", "ipv4_addr", v4)
	set("blocked6", "ipv6_addr", v6)
	b.WriteString(`	chain input {
		type filter hook input priority filter; policy drop;
		ip saddr @blocked4 drop
		ip6 saddr @blocked6 drop
		ct state established,related accept
		ct state invalid drop
		iif "lo" accept
		meta l4proto icmp accept
		meta l4proto ipv6-icmp accept
		udp dport 68 accept comment "DHCP"
		ip6 saddr fe80::/10 udp dport 546 accept comment "DHCPv6"
`)
	for _, o := range managed {
		fmt.Fprintf(&b, "\t\t%s dport %s accept comment %q\n", o.Proto, o.Port, cut(o.Why))
	}
	for _, r := range s.Rules {
		comment := ""
		if r.Note != "" {
			comment = fmt.Sprintf(" comment %q", r.Note)
		}
		if len(r.From) == 0 {
			fmt.Fprintf(&b, "\t\t%s dport %s accept%s\n", r.Proto, r.Port, comment)
			continue
		}
		var f4, f6 []string
		for _, f := range r.From {
			if strings.Contains(f, ":") {
				f6 = append(f6, f)
			} else {
				f4 = append(f4, f)
			}
		}
		if len(f4) > 0 {
			fmt.Fprintf(&b, "\t\tip saddr { %s } %s dport %s accept%s\n", strings.Join(f4, ", "), r.Proto, r.Port, comment)
		}
		if len(f6) > 0 {
			fmt.Fprintf(&b, "\t\tip6 saddr { %s } %s dport %s accept%s\n", strings.Join(f6, ", "), r.Proto, r.Port, comment)
		}
	}
	b.WriteString("\t}\n}\n")
	return b.String()
}

func cut(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '"' || r == '\\' || r < ' ' {
			return -1
		}
		return r
	}, s)
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}

const disableScript = "table inet " + table + "\ndelete table inet " + table + "\n"

func (m *Manager) nftFile(ctx context.Context, check bool, script string) error {
	f, err := os.CreateTemp(m.StateDir, "candidate-*.nft")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(script); err != nil {
		f.Close()
		return err
	}
	f.Close()
	args := append([]string{}, m.Nft[1:]...)
	if check {
		args = append(args, "-c")
	}
	args = append(args, "-f", f.Name())
	if out, err := m.Run(ctx, m.Nft[0], args...); err != nil {
		return fmt.Errorf("nft rejected the rules: %s", strings.TrimSpace(string(out)+" "+err.Error()))
	}
	return nil
}

func (m *Manager) live(ctx context.Context) bool {
	_, err := m.Run(ctx, m.Nft[0], append(m.Nft[1:], "list", "table", "inet", table)...)
	return err == nil
}

// Spec changes the firewall.
type Spec struct {
	Settings Settings `json:"settings"`
	DryRun   bool     `json:"dry_run"`
}

type Result struct {
	Status   string    `json:"status"`
	Steps    []string  `json:"steps"`
	Ruleset  string    `json:"ruleset,omitempty"`
	Token    string    `json:"token,omitempty"`
	Deadline time.Time `json:"deadline,omitempty"`
	Notes    []string  `json:"notes,omitempty"`
}

// Apply puts new settings in place. Turning the firewall on or changing
// its rules is live at once and rolled back unless Confirm(token) follows
// within ConfirmWithin; turning it off takes effect for good at once.
func (m *Manager) Apply(ctx context.Context, spec Spec) (*Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending != nil {
		return nil, domains.Conflict("a firewall change is waiting for confirmation: wait for it to be confirmed or rolled back")
	}
	next, err := normalize(spec.Settings, m.SSHPorts())
	if err != nil {
		return nil, err
	}
	prev, err := m.load()
	if err != nil {
		return nil, err
	}
	managed := m.managed()
	res := &Result{}
	if !next.Enabled {
		res.Steps = []string{"remove the panel's firewall rules (all incoming traffic is allowed again, unless another firewall filters it)",
			"stop loading them at boot (disable mycpanel-firewall.service)"}
		if spec.DryRun {
			res.Status = "planned"
			return res, nil
		}
		steps := []mutate.Step{
			{Desc: res.Steps[0], Do: func() error { return m.nftFile(ctx, false, disableScript) }},
			{Desc: res.Steps[1], Do: func() error {
				m.Run(ctx, "systemctl", "disable", "mycpanel-firewall.service")
				os.Remove(m.RulesFile)
				return nil
			}},
			{Desc: "record the settings", Do: func() error { return m.save(next) }},
		}
		if err := mutate.Apply(steps); err != nil {
			return nil, err
		}
		res.Status = "disabled"
		return res, nil
	}
	if c := m.Conflict(ctx); c != "" {
		return nil, domains.Conflict(c)
	}
	script := Render(next, managed)
	res.Ruleset = script
	res.Steps = []string{fmt.Sprintf("allow incoming traffic only to %d managed and %d custom opening(s); refuse %d blocked address(es)", len(managed), len(next.Rules), len(next.Blocked)),
		fmt.Sprintf("roll back automatically unless the panel confirms within %s (it confirms from your next page load)", human(m.ConfirmWithin)),
		"once confirmed, load these rules at boot (" + m.RulesFile + ")"}
	if err := m.nftFile(ctx, true, script); err != nil {
		return nil, domains.Invalid(err.Error())
	}
	if spec.DryRun {
		res.Status = "planned"
		return res, nil
	}
	prevLive := m.live(ctx)
	if err := m.nftFile(ctx, false, script); err != nil {
		return nil, err
	}
	token := randomToken()
	p := &pending{token: token, deadline: m.now().Add(m.ConfirmWithin), prev: prev, prevLive: prevLive, next: next}
	p.timer = time.AfterFunc(m.ConfirmWithin, func() { m.expire(token) })
	m.pending = p
	res.Status, res.Token, res.Deadline = "pending", token, p.deadline
	return res, nil
}

// expire rolls an unconfirmed change back.
func (m *Manager) expire(token string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.pending
	if p == nil || p.token != token {
		return
	}
	m.pending = nil
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := m.restore(ctx, p); err != nil {
		log.Printf("firewall: rolling back an unconfirmed change failed: %v", err)
		return
	}
	log.Printf("firewall: change not confirmed within %s, rolled back", human(m.ConfirmWithin))
}

func (m *Manager) restore(ctx context.Context, p *pending) error {
	if p.prevLive && p.prev.Enabled {
		return m.nftFile(ctx, false, Render(p.prev, m.managed()))
	}
	return m.nftFile(ctx, false, disableScript)
}

// Confirm makes a pending change permanent.
func (m *Manager) Confirm(ctx context.Context, token string) (*Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.pending
	if p == nil || p.token != token {
		return nil, domains.NotFound("no firewall change is waiting for this confirmation (it may have been rolled back)")
	}
	p.timer.Stop()
	m.pending = nil
	script := Render(p.next, m.managed())
	unit := fmt.Sprintf(`%s
[Unit]
Description=mycpanel firewall rules
Wants=network-pre.target
Before=network-pre.target
DefaultDependencies=no
After=local-fs.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=%s -f %s
ExecStop=%s delete table inet %s

[Install]
WantedBy=multi-user.target
`, marker, nftPath(m.Nft[0]), m.RulesFile, nftPath(m.Nft[0]), table)
	steps := []mutate.Step{
		{Desc: "write " + m.RulesFile, Do: func() error { return writeAtomic(m.RulesFile, []byte(script), 0o600) }},
		{Desc: "write " + m.Unit, Do: func() error { return writeAtomic(m.Unit, []byte(unit), 0o644) }},
		{Desc: "load the rules at boot", Do: func() error {
			if out, err := m.Run(ctx, "systemctl", "daemon-reload"); err != nil {
				return fmt.Errorf("systemctl daemon-reload: %s", out)
			}
			if out, err := m.Run(ctx, "systemctl", "enable", "mycpanel-firewall.service"); err != nil {
				return fmt.Errorf("systemctl enable: %s", out)
			}
			return nil
		}},
		{Desc: "record the settings", Do: func() error { return m.save(p.next) }},
	}
	if err := mutate.Apply(steps); err != nil {
		m.restore(ctx, p)
		return nil, err
	}
	return &Result{Status: "confirmed", Steps: mutate.Descriptions(steps)}, nil
}

func nftPath(n string) string {
	if strings.HasPrefix(n, "/") {
		return n
	}
	return "/usr/sbin/" + n
}

// human says a duration the way the panel shows it: "2 minutes".
func human(d time.Duration) string {
	switch {
	case d >= time.Minute && d%time.Minute == 0:
		if d == time.Minute {
			return "1 minute"
		}
		return strconv.Itoa(int(d/time.Minute)) + " minutes"
	case d >= time.Second && d%time.Second == 0:
		return strconv.Itoa(int(d/time.Second)) + " seconds"
	}
	return d.String()
}
