package firewall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// Fail2ban runs fail2ban jails for SSH/SFTP, mail logins and the panel's
// own login, banning with nftables.
type Fail2ban struct {
	StateDir   string   // /var/lib/mycpanel/firewall
	JailFile   string   // /etc/fail2ban/jail.d/mycpanel.conf
	FilterFile string   // /etc/fail2ban/filter.d/mycpanel-panel.conf
	Client     []string // fail2ban-client
	Run        execx.Runner
	// PanelLog is the panel's failed-login log ("" = no panel jail).
	PanelLog   string
	PanelPorts string // http,https or the panel's own port
	// SSHPorts and MailOn say which jails apply.
	SSHPorts func() []int
	MailOn   func() bool

	mu sync.Mutex
}

// F2BSettings is what the administrator chose.
type F2BSettings struct {
	Enabled    bool     `json:"enabled"`
	MaxRetry   int      `json:"max_retry"`  // failures...
	FindMin    int      `json:"find_min"`   // ...within this many minutes...
	BanMin     int      `json:"ban_min"`    // ...ban for this long (-1: for ever)
	IgnoreIPs  []string `json:"ignore_ips"` // never banned
	Escalating bool     `json:"escalating"` // ban repeat offenders longer each time
}

type Jail struct {
	Name    string   `json:"name"`
	Why     string   `json:"why"`
	Failed  int      `json:"failed"`
	Banned  []string `json:"banned"`
	Running bool     `json:"running"`
}

type F2BStatus struct {
	Installed bool        `json:"installed"`
	Running   bool        `json:"running"`
	Settings  F2BSettings `json:"settings"`
	Jails     []Jail      `json:"jails"`
	Error     string      `json:"error,omitempty"`
}

func defaultsF2B() F2BSettings {
	return F2BSettings{MaxRetry: 5, FindMin: 10, BanMin: 60, IgnoreIPs: []string{}, Escalating: true}
}

func (f *Fail2ban) statePath() string { return filepath.Join(f.StateDir, "fail2ban.json") }

func (f *Fail2ban) load() (F2BSettings, error) {
	s := defaultsF2B()
	b, err := os.ReadFile(f.statePath())
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(b, &s)
	if s.IgnoreIPs == nil {
		s.IgnoreIPs = []string{}
	}
	return s, err
}

func (f *Fail2ban) installed() bool {
	if f.Client == nil {
		return false
	}
	_, err := os.Stat(filepath.Dir(f.JailFile))
	return err == nil
}

type jailDef struct {
	name, filter, why, port, backend, logpath string
}

func (f *Fail2ban) jails() []jailDef {
	var ports []string
	for _, p := range f.SSHPorts() {
		ports = append(ports, strconv.Itoa(p))
	}
	js := []jailDef{{name: "sshd", filter: "sshd", why: "SSH and SFTP logins", port: strings.Join(ports, ","), backend: "systemd"}}
	if f.MailOn != nil && f.MailOn() {
		js = append(js,
			jailDef{name: "postfix-sasl", filter: "postfix[mode=auth]", why: "mail sending logins (SMTP)", port: "smtp,465,submission", backend: "systemd"},
			jailDef{name: "dovecot", filter: "dovecot", why: "mailbox logins (IMAP, POP3, webmail)", port: "pop3,pop3s,imap,imaps,submission,465,sieve", backend: "systemd"})
	}
	if f.PanelLog != "" {
		js = append(js, jailDef{name: "mycpanel-panel", filter: "mycpanel-panel", why: "the panel's login", port: f.PanelPorts, backend: "auto", logpath: f.PanelLog})
	}
	return js
}

func (f *Fail2ban) client(ctx context.Context, args ...string) (string, error) {
	out, err := f.Run(ctx, f.Client[0], append(append([]string{}, f.Client[1:]...), args...)...)
	return string(out), err
}

func (f *Fail2ban) status(ctx context.Context) F2BStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := F2BStatus{Installed: f.installed(), Jails: []Jail{}}
	st.Settings, _ = f.load()
	if !st.Installed {
		return st
	}
	defs := f.jails()
	out, err := f.client(ctx, "status")
	st.Running = err == nil
	active := map[string]bool{}
	if err == nil {
		for _, line := range strings.Split(out, "\n") {
			if i := strings.Index(line, "Jail list:"); i >= 0 {
				for _, n := range strings.Split(line[i+len("Jail list:"):], ",") {
					active[strings.TrimSpace(n)] = true
				}
			}
		}
	}
	for _, d := range defs {
		j := Jail{Name: d.name, Why: d.why, Banned: []string{}, Running: active[d.name]}
		if j.Running {
			if out, err := f.client(ctx, "status", d.name); err == nil {
				j.Failed, j.Banned = parseJail(out)
			}
		}
		st.Jails = append(st.Jails, j)
	}
	return st
}

// parseJail reads "fail2ban-client status JAIL".
func parseJail(out string) (failed int, banned []string) {
	banned = []string{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimLeft(line, " |`-")
		switch {
		case strings.HasPrefix(line, "Currently failed:"):
			failed, _ = strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "Currently failed:")))
		case strings.HasPrefix(line, "Banned IP list:"):
			banned = append(banned, strings.Fields(strings.TrimPrefix(line, "Banned IP list:"))...)
		}
	}
	return failed, banned
}

// RenderJails is jail.d/mycpanel.conf for s.
func (f *Fail2ban) RenderJails(s F2BSettings) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s (the panel rewrites this file: change it on its Firewall page)\n", marker)
	ignore := append([]string{"127.0.0.1/8", "::1"}, s.IgnoreIPs...)
	ban := strconv.Itoa(s.BanMin) + "m"
	if s.BanMin < 0 {
		ban = "-1"
	}
	for _, j := range f.jails() {
		fmt.Fprintf(&b, "\n[%s]\nenabled = true\nfilter = %s\nport = %s\nbackend = %s\n", j.name, j.filter, j.port, j.backend)
		if j.logpath != "" {
			fmt.Fprintf(&b, "logpath = %s\n", j.logpath)
		}
		fmt.Fprintf(&b, "maxretry = %d\nfindtime = %dm\nbantime = %s\nignoreip = %s\nbanaction = nftables-multiport\nbanaction_allports = nftables-allports\n",
			s.MaxRetry, s.FindMin, ban, strings.Join(ignore, " "))
		if s.Escalating && s.BanMin > 0 {
			b.WriteString("bantime.increment = true\nbantime.maxtime = 1w\n")
		}
	}
	return b.String()
}

// PanelFilter matches the lines the panel writes for failed logins:
// "2026-12-11T10:00:00+00:00 mycpanel login failed from 203.0.113.9".
const PanelFilter = marker + `
[Definition]
failregex = ^\s*mycpanel login failed from <ADDR>\s*$
ignoreregex =
datepattern = ^%%Y-%%m-%%dT%%H:%%M:%%S%%z
`

type F2BSpec struct {
	Settings F2BSettings `json:"settings"`
	DryRun   bool        `json:"dry_run"`
}

func normalizeF2B(s F2BSettings) (F2BSettings, error) {
	if s.MaxRetry < 1 || s.MaxRetry > 100 {
		return s, domains.Invalid("allow 1-100 failures before a ban")
	}
	if s.FindMin < 1 || s.FindMin > 10080 {
		return s, domains.Invalid("count failures over 1 minute to 7 days")
	}
	if s.BanMin != -1 && (s.BanMin < 1 || s.BanMin > 525600) {
		return s, domains.Invalid("ban for 1 minute to a year, or for ever (-1)")
	}
	var ign []string
	for _, a := range s.IgnoreIPs {
		if strings.TrimSpace(a) == "" {
			continue
		}
		p, err := parsePrefix(a)
		if err != nil {
			return s, domains.Invalid(fmt.Sprintf("%q is not an address or range", a))
		}
		ign = append(ign, p.String())
	}
	if len(ign) > 100 {
		return s, domains.Invalid("at most 100 addresses that are never banned")
	}
	sort.Strings(ign)
	if ign == nil {
		ign = []string{}
	}
	s.IgnoreIPs = ign
	return s, nil
}

// Apply writes the jails and reloads fail2ban (or removes them).
func (f *Fail2ban) Apply(ctx context.Context, spec F2BSpec) (*Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.installed() {
		return nil, domains.Invalid("fail2ban is not installed (apt install fail2ban python3-systemd)")
	}
	s, err := normalizeF2B(spec.Settings)
	if err != nil {
		return nil, err
	}
	oldJail, jailErr := os.ReadFile(f.JailFile)
	oldFilter, filterErr := os.ReadFile(f.FilterFile)
	restore := func(path string, old []byte, readErr error) func() error {
		return func() error {
			if readErr != nil {
				return os.Remove(path)
			}
			return writeAtomic(path, old, 0o644)
		}
	}
	var steps []mutate.Step
	if s.Enabled {
		var names []string
		for _, j := range f.jails() {
			names = append(names, j.name)
		}
		steps = append(steps, mutate.Step{Desc: "write the jails " + strings.Join(names, ", ") + " to " + f.JailFile,
			Do: func() error { return writeAtomic(f.JailFile, []byte(f.RenderJails(s)), 0o644) }, Undo: restore(f.JailFile, oldJail, jailErr)})
		if f.PanelLog != "" {
			steps = append(steps, mutate.Step{Desc: "write the panel's login filter " + f.FilterFile,
				Do: func() error {
					os.MkdirAll(filepath.Dir(f.PanelLog), 0o755)
					if _, err := os.Stat(f.PanelLog); errors.Is(err, os.ErrNotExist) {
						os.WriteFile(f.PanelLog, nil, 0o640) // fail2ban refuses a jail whose log is missing
					}
					return writeAtomic(f.FilterFile, []byte(PanelFilter), 0o644)
				}, Undo: restore(f.FilterFile, oldFilter, filterErr)})
		}
		steps = append(steps, mutate.Step{Desc: "test fail2ban's configuration (fail2ban-client -t)", Do: func() error {
			if out, err := f.client(ctx, "-t"); err != nil {
				return fmt.Errorf("fail2ban rejected the configuration: %s", lastLines(out, 6))
			}
			return nil
		}})
	} else {
		steps = append(steps,
			mutate.Step{Desc: "remove the panel's jails " + f.JailFile, Do: func() error { return ignoreMissing(os.Remove(f.JailFile)) }, Undo: restore(f.JailFile, oldJail, jailErr)},
			mutate.Step{Desc: "remove the panel's login filter " + f.FilterFile, Do: func() error { return ignoreMissing(os.Remove(f.FilterFile)) }, Undo: restore(f.FilterFile, oldFilter, filterErr)})
	}
	steps = append(steps,
		mutate.Step{Desc: "reload fail2ban", Do: func() error {
			if s.Enabled {
				f.Run(ctx, "systemctl", "enable", "fail2ban")
			}
			if out, err := f.Run(ctx, "systemctl", "reload-or-restart", "fail2ban"); err != nil {
				return fmt.Errorf("fail2ban did not reload: %s", strings.TrimSpace(string(out)))
			}
			return nil
		}},
		mutate.Step{Desc: "record the settings", Do: func() error {
			os.MkdirAll(f.StateDir, 0o700)
			b, _ := json.MarshalIndent(s, "", "  ")
			return writeAtomic(f.statePath(), b, 0o600)
		}})
	res := &Result{Steps: mutate.Descriptions(steps)}
	if spec.DryRun {
		res.Status = "planned"
		return res, nil
	}
	if err := mutate.Apply(steps); err != nil {
		if mutate.IsIncomplete(err) {
			return nil, err
		}
		return nil, domains.Invalid(err.Error())
	}
	res.Status = "applied"
	return res, nil
}

// Unban lifts a ban on addr in every jail.
func (f *Fail2ban) Unban(ctx context.Context, addr string) error {
	p, err := parsePrefix(addr)
	if err != nil || !p.IsSingleIP() {
		return domains.Invalid("give one address to unban")
	}
	if !f.installed() {
		return domains.Invalid("fail2ban is not installed")
	}
	if out, err := f.client(ctx, "unban", p.Addr().String()); err != nil {
		return fmt.Errorf("fail2ban-client unban: %s", strings.TrimSpace(out))
	}
	return nil
}

func ignoreMissing(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " / ")
}
