// Package apps runs long-running processes for sites: Laravel queue
// workers, Horizon, Reverb and Octane, and apps in any language (Go, Rust,
// Node…) that serve HTTP themselves. Each app is a systemd service running
// as the site's account inside its slice (so the account's CPU, memory and
// process limits cover it), restarted when it exits, with its output in the
// journal. An app with a port listens on 127.0.0.1:PORT and can be given a
// path of its site (or the whole site): the web server passes those
// requests, WebSockets included, to it.
package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// Kinds of app.
const (
	Custom         = "custom"
	LaravelQueue   = "laravel-queue"
	LaravelHorizon = "laravel-horizon"
	LaravelReverb  = "laravel-reverb"
	LaravelOctane  = "laravel-octane"
)

// Ports apps are given, on 127.0.0.1.
const (
	PortMin = 20000
	PortMax = 29999
)

const maxPerSite = 20

// App is one managed process. Its definition is the agent's record; the
// systemd unit and environment file are rendered from it.
type App struct {
	Domain string `json:"domain"`
	Name   string `json:"name"`
	User   string `json:"user"`
	Kind   string `json:"kind"`
	// Command: for custom apps the command line (run by /bin/sh, as the
	// account); for Laravel kinds extra arguments to artisan's command.
	Command string `json:"command,omitempty"`
	// Dir is the working directory, relative to the site's folder
	// (~/domains/DOMAIN): public_html for a Laravel project deployed there.
	Dir  string `json:"dir"`
	Port int    `json:"port,omitempty"`
	// Path is the part of the site the web server passes to the app: "/"
	// (the whole site), "/app"…, or "" (not reachable from outside).
	Path     string            `json:"path,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	MemoryMB int               `json:"memory_mb,omitempty"`
	Enabled  bool              `json:"enabled"`
	// Status is filled in for listings, from systemd.
	Status    *Status   `json:"status,omitempty"`
	Unit      string    `json:"unit"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Status struct {
	State    string `json:"state"`     // active, inactive, failed, activating…
	SubState string `json:"sub_state"` // running, exited, auto-restart…
	PID      int    `json:"pid,omitempty"`
	Restarts int    `json:"restarts"`
	Since    int64  `json:"since,omitempty"` // unix seconds the current run started
	Memory   int64  `json:"memory_bytes,omitempty"`
}

// SetSpec creates an app or changes one (matched by domain and name).
type SetSpec struct {
	Domain   string            `json:"domain"`
	Name     string            `json:"name"`
	Kind     string            `json:"kind"`
	Command  string            `json:"command"`
	Dir      string            `json:"dir"`
	Path     string            `json:"path"`
	Env      map[string]string `json:"env"`
	MemoryMB int               `json:"memory_mb"`
	// Enabled: nil keeps the current state (on for a new app).
	Enabled *bool `json:"enabled"`
	DryRun  bool  `json:"dry_run"`
}

type DeleteSpec struct {
	Domain string `json:"domain"`
	Name   string `json:"name"`
	DryRun bool   `json:"dry_run"`
}

type ActionSpec struct {
	Domain string `json:"domain"`
	Name   string `json:"name"`
	Action string `json:"action"` // start, stop, restart
}

type Result struct {
	App    *App     `json:"app,omitempty"`
	Status string   `json:"status"`
	Steps  []string `json:"steps"`
	Notes  []string `json:"notes,omitempty"`
}

// Sites is what apps need from the domains manager.
type Sites interface {
	Get(domain string) (*domains.Record, error)
	SiteDir(r domains.Record) string
	SetProxies(c domains.ProxyChange) (*domains.Result, error)
}

type Manager struct {
	StateDir string // apps.json
	UnitDir  string // /etc/systemd/system
	EnvDir   string // /etc/mycpanel/apps (root-only environment files)
	Sites    Sites
	Run      execx.Runner
	// PHPBin is the CLI binary of a PHP version (default /usr/bin/phpX.Y).
	PHPBin func(version string) string
	// StartCheck: how long a started app must stay up before the change is
	// kept (0 skips the check, e.g. in sandbox mode).
	StartCheck time.Duration
	// PortFree reports whether nothing listens on a port (default: try to bind it).
	PortFree func(port int) bool
	Now      func() time.Time

	mu sync.Mutex
}

var (
	nameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}[a-z0-9]$|^[a-z]$`)
	envRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	argRe  = regexp.MustCompile(`^[A-Za-z0-9=,:._/@+-]+$`)
	// folders: no spaces, quotes or systemd specifiers (WorkingDirectory= takes the path verbatim)
	dirRe = regexp.MustCompile(`^[A-Za-z0-9._/@+-]+$`)
)

// reserved environment variables: set by the agent.
var reserved = map[string]bool{"PORT": true, "HOST": true, "HOME": true, "USER": true, "LOGNAME": true}

func invalid(msg string) error  { return domains.Invalid(msg) }
func conflict(msg string) error { return domains.Conflict(msg) }
func notFound(msg string) error { return domains.NotFound(msg) }

// UnitName is the systemd service of an app (domains and names never
// contain "_", so it is unambiguous).
func UnitName(domain, name string) string { return "mycpanel-app-" + domain + "_" + name + ".service" }

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) statePath() string { return filepath.Join(m.StateDir, "apps.json") }

func (m *Manager) load() ([]App, error) {
	b, err := os.ReadFile(m.statePath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var apps []App
	if err := json.Unmarshal(b, &apps); err != nil {
		return nil, fmt.Errorf("reading %s: %w", m.statePath(), err)
	}
	return apps, nil
}

func (m *Manager) save(apps []App) error {
	sort.Slice(apps, func(i, j int) bool {
		if apps[i].Domain != apps[j].Domain {
			return apps[i].Domain < apps[j].Domain
		}
		return apps[i].Name < apps[j].Name
	})
	for i := range apps {
		apps[i].Status = nil
	}
	b, err := json.MarshalIndent(apps, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.StateDir, 0o700); err != nil {
		return err
	}
	return writeAtomic(m.statePath(), append(b, '\n'), 0o600)
}

func find(apps []App, domain, name string) int {
	for i, a := range apps {
		if a.Domain == domain && a.Name == name {
			return i
		}
	}
	return -1
}

// List returns the apps of a site, of an account (user) or all of them, with
// their current status.
func (m *Manager) List(ctx context.Context, domain, user string) ([]App, error) {
	m.mu.Lock()
	all, err := m.load()
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	out := []App{}
	for _, a := range all {
		if (domain == "" || a.Domain == domain) && (user == "" || a.User == user) {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		return out, nil
	}
	units := make([]string, len(out))
	for i, a := range out {
		units[i] = a.Unit
	}
	st := m.statuses(ctx, units)
	for i := range out {
		if s, ok := st[out[i].Unit]; ok {
			s := s
			out[i].Status = &s
		}
	}
	return out, nil
}

// statuses reads the state of units from systemd (missing ones are left out).
func (m *Manager) statuses(ctx context.Context, units []string) map[string]Status {
	args := append([]string{"show", "--timestamp=unix", "-p", "Id,ActiveState,SubState,MainPID,NRestarts,ActiveEnterTimestamp,MemoryCurrent", "--"}, units...)
	out, _ := m.Run(ctx, "systemctl", args...)
	res := map[string]Status{}
	for _, block := range strings.Split(strings.TrimSpace(string(out)), "\n\n") {
		var id string
		var s Status
		for _, line := range strings.Split(block, "\n") {
			k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
			if !ok {
				continue
			}
			switch k {
			case "Id":
				id = v
			case "ActiveState":
				s.State = v
			case "SubState":
				s.SubState = v
			case "MainPID":
				s.PID, _ = strconv.Atoi(v)
			case "NRestarts":
				s.Restarts, _ = strconv.Atoi(v)
			case "ActiveEnterTimestamp":
				s.Since, _ = strconv.ParseInt(strings.TrimPrefix(v, "@"), 10, 64)
			case "MemoryCurrent":
				s.Memory, _ = strconv.ParseInt(v, 10, 64) // "[not set]" stays 0
			}
		}
		if id != "" && s.State != "" {
			res[id] = s
		}
	}
	return res
}

// normalize checks a spec against its site and fills in the defaults.
func (m *Manager) normalize(spec SetSpec, rec *domains.Record, old *App) (App, error) {
	a := App{Domain: rec.Domain, User: rec.User, Name: strings.TrimSpace(spec.Name), Kind: spec.Kind,
		Command: strings.TrimSpace(spec.Command), Dir: strings.TrimRight(strings.TrimSpace(spec.Dir), "/"),
		Path: strings.TrimSpace(spec.Path), MemoryMB: spec.MemoryMB, Enabled: true}
	if !nameRe.MatchString(a.Name) {
		return a, invalid(fmt.Sprintf("%q is not an app name (lowercase letters, digits and -, up to 32)", a.Name))
	}
	if a.Kind == "" {
		a.Kind = Custom
	}
	switch a.Kind {
	case Custom:
		if a.Command == "" {
			return a, invalid("a custom app needs the command that starts it")
		}
		if len(a.Command) > 2000 || strings.ContainsAny(a.Command, "\x00\r\n") || strings.HasSuffix(a.Command, `\`) {
			return a, invalid("the command must be one line, up to 2000 characters")
		}
	case LaravelQueue, LaravelHorizon, LaravelReverb, LaravelOctane:
		if rec.PHP == "" {
			return a, invalid(a.Kind + " runs artisan, and PHP is off for " + rec.Domain + ": turn PHP on first")
		}
		if len(a.Command) > 500 {
			return a, invalid("too many arguments")
		}
		for _, arg := range strings.Fields(a.Command) {
			if !argRe.MatchString(arg) {
				return a, invalid(fmt.Sprintf("%q is not an artisan argument (letters, digits and =,:._/@+- only)", arg))
			}
		}
		a.Command = strings.Join(strings.Fields(a.Command), " ")
	default:
		return a, invalid("unknown kind of app " + strconv.Quote(a.Kind))
	}
	if a.Dir == "" {
		a.Dir = "public_html"
	}
	clean := filepath.ToSlash(filepath.Clean(a.Dir))
	if clean != a.Dir || clean == "." || strings.HasPrefix(clean, "..") || strings.Contains(clean, "/../") || filepath.IsAbs(a.Dir) ||
		!dirRe.MatchString(a.Dir) || len(a.Dir) > 200 {
		return a, invalid(fmt.Sprintf("%q is not a folder inside the site's folder (e.g. public_html or app)", spec.Dir))
	}
	if fi, err := os.Stat(filepath.Join(m.Sites.SiteDir(*rec), a.Dir)); err != nil || !fi.IsDir() {
		return a, invalid("the folder ~/domains/" + rec.Domain + "/" + a.Dir + " does not exist: upload the app first")
	}
	if a.Kind != Custom {
		if _, err := os.Stat(filepath.Join(m.Sites.SiteDir(*rec), a.Dir, "artisan")); err != nil {
			return a, invalid("there is no Laravel project (artisan) in ~/domains/" + rec.Domain + "/" + a.Dir)
		}
	}
	if a.MemoryMB != 0 && (a.MemoryMB < 32 || a.MemoryMB > 1<<20) {
		return a, invalid("the memory limit is at least 32 MB (or 0 for the account's limit only)")
	}
	if len(spec.Env) > 100 {
		return a, invalid("at most 100 environment variables")
	}
	for k, v := range spec.Env {
		if !envRe.MatchString(k) {
			return a, invalid(fmt.Sprintf("%q is not an environment variable name", k))
		}
		if reserved[k] {
			return a, invalid(k + " is set by the panel")
		}
		if strings.ContainsAny(v, "\x00\r\n") || len(v) > 4000 {
			return a, invalid("the value of " + k + " must be one line, up to 4000 characters")
		}
		if a.Env == nil {
			a.Env = map[string]string{}
		}
		a.Env[k] = v
	}
	if a.Path != "" {
		if a.Kind == LaravelQueue || a.Kind == LaravelHorizon {
			return a, invalid("a " + a.Kind + " process does not serve requests: leave its path empty")
		}
		ps, err := domains.NormalizeProxies([]domains.Proxy{{Path: a.Path, Port: PortMin}})
		if err != nil {
			return a, err
		}
		a.Path = ps[0].Path
	}
	if old != nil {
		a.Port, a.CreatedAt, a.Enabled = old.Port, old.CreatedAt, old.Enabled
	}
	if spec.Enabled != nil {
		a.Enabled = *spec.Enabled
	}
	if a.Path != "" && !a.Enabled {
		return a, invalid("an app that serves " + a.Path + " must be running: remove the path to stop it")
	}
	a.Unit = UnitName(a.Domain, a.Name)
	return a, nil
}

// needsPort: apps that serve HTTP get a port (custom apps always do: they
// read it from $PORT).
func needsPort(kind string) bool { return kind != LaravelQueue && kind != LaravelHorizon }

func (m *Manager) portFree(p int) bool {
	if m.PortFree != nil {
		return m.PortFree(p)
	}
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(p))
	if err != nil {
		return false
	}
	l.Close()
	return true
}

func (m *Manager) allocPort(apps []App) (int, error) {
	used := map[int]bool{}
	for _, a := range apps {
		used[a.Port] = true
	}
	for p := PortMin; p <= PortMax; p++ {
		if !used[p] && m.portFree(p) {
			return p, nil
		}
	}
	return 0, conflict("no free port left for apps")
}

func (m *Manager) phpBin(version string) string {
	if m.PHPBin != nil {
		return m.PHPBin(version)
	}
	return "/usr/bin/php" + version
}

// argv is the command the unit starts.
func (m *Manager) argv(a App, php string) []string {
	art := func(cmd ...string) []string {
		return append(append([]string{m.phpBin(php), "artisan"}, cmd...), strings.Fields(a.Command)...)
	}
	port := strconv.Itoa(a.Port)
	switch a.Kind {
	case LaravelQueue:
		return art("queue:work", "--sleep=3", "--tries=3", "--max-time=3600")
	case LaravelHorizon:
		return art("horizon")
	case LaravelReverb:
		return art("reverb:start", "--host=127.0.0.1", "--port="+port)
	case LaravelOctane:
		return art("octane:start", "--host=127.0.0.1", "--port="+port)
	}
	return []string{"/bin/sh", "-c", "exec " + a.Command}
}

// quote renders one argument for a unit file: systemd parses C-style
// escapes inside double quotes and expands % specifiers and $VARIABLES.
func quote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$")
	return `"` + r.Replace(s) + `"`
}

var unitTmpl = template.Must(template.New("unit").Parse(`# managed-by: mycpanel - do not edit, changes are overwritten
# app {{.Name}} of {{.Domain}} ({{.Kind}}), run as the account {{.User}}
# inside its slice: the account's CPU, memory and process limits apply.
[Unit]
Description=mycpanel app {{.Name}} of {{.Domain}}
After=network.target
# a crash loop stops after 10 starts in 5 minutes (state: failed)
StartLimitIntervalSec=300
StartLimitBurst=10

[Service]
Type=simple
User={{.User}}
Group={{.User}}
Slice=mycpanel-{{.User}}.slice
WorkingDirectory={{.WorkDir}}
EnvironmentFile={{.EnvFile}}
ExecStart={{.ExecStart}}
Restart=always
RestartSec=3
KillMode=mixed
TimeoutStopSec=30
SyslogIdentifier={{.Ident}}
{{- if .MemoryMB}}
MemoryMax={{.MemoryMB}}M
{{- end}}
UMask=0027
NoNewPrivileges=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectSystem=full
ProtectKernelModules=yes
ProtectKernelTunables=yes
ProtectControlGroups=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes

[Install]
WantedBy=multi-user.target
`))

func (m *Manager) envPath(a App) string {
	return filepath.Join(m.EnvDir, strings.TrimSuffix(a.Unit, ".service")+".env")
}

func (m *Manager) render(a App, rec *domains.Record) (unit, env string) {
	args := m.argv(a, rec.PHP)
	q := make([]string, len(args))
	for i, s := range args {
		q[i] = quote(s)
	}
	var b strings.Builder
	unitTmpl.Execute(&b, map[string]any{
		"Name": a.Name, "Domain": a.Domain, "Kind": a.Kind, "User": a.User, "MemoryMB": a.MemoryMB,
		"WorkDir": filepath.Join(m.Sites.SiteDir(*rec), a.Dir), "EnvFile": m.envPath(a),
		"ExecStart": strings.Join(q, " "), "Ident": "app-" + a.Domain + "-" + a.Name,
	})
	var e strings.Builder
	e.WriteString("# managed-by: mycpanel - do not edit, changes are overwritten\n")
	if a.Port != 0 {
		fmt.Fprintf(&e, "PORT=%d\nHOST=127.0.0.1\n", a.Port)
	}
	keys := make([]string, 0, len(a.Env))
	for k := range a.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	for _, k := range keys {
		fmt.Fprintf(&e, "%s=\"%s\"\n", k, esc.Replace(a.Env[k]))
	}
	return b.String(), e.String()
}

func (m *Manager) site(domain string) (*domains.Record, error) {
	rec, err := m.Sites.Get(domain)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, notFound(domain + " is not managed by mycpanel")
	}
	return rec, nil
}

// proxies are the site's paths with the app list after a change.
func proxies(apps []App, domain string) []domains.Proxy {
	var ps []domains.Proxy
	for _, a := range apps {
		if a.Domain == domain && a.Path != "" {
			ps = append(ps, domains.Proxy{Path: a.Path, Port: a.Port, App: a.Name})
		}
	}
	return ps
}

// Set creates or changes an app and (re)starts it.
func (m *Manager) Set(spec SetSpec) (*Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, err := m.site(spec.Domain)
	if err != nil {
		return nil, err
	}
	apps, err := m.load()
	if err != nil {
		return nil, err
	}
	i := find(apps, rec.Domain, strings.TrimSpace(spec.Name))
	var old *App
	if i >= 0 {
		o := apps[i]
		old = &o
	} else {
		n := 0
		for _, a := range apps {
			if a.Domain == rec.Domain {
				n++
			}
		}
		if n >= maxPerSite {
			return nil, conflict(fmt.Sprintf("a site has at most %d apps", maxPerSite))
		}
	}
	a, err := m.normalize(spec, rec, old)
	if err != nil {
		return nil, err
	}
	for _, o := range apps {
		if o.Domain == a.Domain && o.Name != a.Name && a.Path != "" && o.Path == a.Path {
			return nil, conflict(a.Path + " is already served by the app " + o.Name)
		}
	}
	if !needsPort(a.Kind) {
		a.Port = 0
	} else if a.Port == 0 {
		if a.Port, err = m.allocPort(apps); err != nil {
			return nil, err
		}
	}
	now := m.now()
	if old == nil {
		a.CreatedAt = now
	}
	a.UpdatedAt = now

	next := append([]App{}, apps...)
	if i >= 0 {
		next[i] = a
	} else {
		next = append(next, a)
	}
	unit, env := m.render(a, rec)
	res := &Result{App: &a, Status: "planned"}
	before := m.unitSteps(a, old, unit, env, res)
	if old != nil {
		oldUnit, oldEnv := m.render(*old, rec)
		if oldUnit == unit && oldEnv == env && old.Enabled == a.Enabled && old.Path == a.Path {
			// the app stays as it is; the site's web server config is still
			// brought up to date if an older agent wrote it
			dr, err := m.Sites.SetProxies(domains.ProxyChange{Domain: rec.Domain, Proxies: proxies(apps, rec.Domain), DryRun: spec.DryRun})
			if err != nil {
				return nil, err
			}
			res.Status, res.Steps, res.Notes = dr.Status, dr.Steps, append(res.Notes, dr.Notes...)
			return res, nil
		}
	}
	return m.apply(rec.Domain, next, apps, before, nil, spec.DryRun, res, map[bool]string{true: "updated", false: "created"}[old != nil])
}

// apply rewrites the site's proxies, with before and after (and saving the
// list) as one change.
func (m *Manager) apply(domain string, next, prev []App, before, after []mutate.Step, dryRun bool, res *Result, status string) (*Result, error) {
	after = append(append([]mutate.Step{}, after...), mutate.Step{
		Desc: "record the site's apps",
		Do:   func() error { return m.save(next) },
		Undo: func() error { return m.save(prev) },
	})
	dr, err := m.Sites.SetProxies(domains.ProxyChange{Domain: domain, Proxies: proxies(next, domain), DryRun: dryRun, Before: before, After: after})
	if err != nil {
		return nil, err
	}
	res.Steps, res.Notes = dr.Steps, append(res.Notes, dr.Notes...)
	if !dryRun {
		res.Status = status
	}
	return res, nil
}

// unitSteps write the unit and environment file and bring the service to
// its wanted state. On rollback the old files come back and the service
// returns to how it was.
func (m *Manager) unitSteps(a App, old *App, unit, env string, res *Result) []mutate.Step {
	unitPath, envPath := filepath.Join(m.UnitDir, a.Unit), m.envPath(a)
	var oldUnit, oldEnv []byte
	wasActive := false
	steps := []mutate.Step{
		{
			Desc: "write the environment file " + envPath + " (readable by root only)",
			Do: func() error {
				oldEnv, _ = os.ReadFile(envPath)
				if err := os.MkdirAll(m.EnvDir, 0o700); err != nil {
					return err
				}
				return writeAtomic(envPath, []byte(env), 0o600)
			},
			Undo: func() error { return restore(envPath, oldEnv, 0o600) },
		},
		{
			Desc: "write the service " + unitPath + " and reload systemd",
			Do: func() error {
				oldUnit, _ = os.ReadFile(unitPath)
				if old != nil {
					wasActive = m.active(a.Unit)
				}
				if err := writeAtomic(unitPath, []byte(unit), 0o644); err != nil {
					return err
				}
				return m.systemctl("daemon-reload")
			},
			Undo: func() error {
				if old == nil || !wasActive {
					m.systemctl("disable", "--now", "--", a.Unit)
				}
				if err := restore(unitPath, oldUnit, 0o644); err != nil {
					return err
				}
				m.systemctl("daemon-reload")
				if old != nil && wasActive {
					return m.systemctl("restart", "--", a.Unit)
				}
				return nil
			},
		},
	}
	if a.Enabled {
		steps = append(steps, mutate.Step{
			Desc: "start " + a.Unit + " (and at boot)",
			Do: func() error {
				if err := m.systemctl("enable", "--", a.Unit); err != nil {
					return err
				}
				m.systemctl("reset-failed", "--", a.Unit)
				if err := m.systemctl("restart", "--", a.Unit); err != nil {
					return err
				}
				return m.checkUp(a)
			},
		})
	} else {
		steps = append(steps, mutate.Step{
			Desc: "stop " + a.Unit + " (and not at boot)",
			Do:   func() error { return m.systemctl("disable", "--now", "--", a.Unit) },
		})
	}
	return steps
}

// checkUp waits StartCheck and fails (with the app's last output) if the
// app is not running or has restarted meanwhile.
func (m *Manager) checkUp(a App) error {
	if m.StartCheck <= 0 {
		return nil
	}
	time.Sleep(m.StartCheck)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st, ok := m.statuses(ctx, []string{a.Unit})[a.Unit]
	if ok && st.State == "active" && st.SubState == "running" && st.Restarts == 0 {
		return nil
	}
	logs, _ := m.journal(ctx, a.Unit, 15)
	msg := fmt.Sprintf("%s did not stay running (%s/%s)", a.Name, st.State, st.SubState)
	if len(logs) > 0 {
		msg += "; its last output:\n" + strings.Join(logs, "\n")
	}
	return invalid(msg)
}

func (m *Manager) active(unit string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, _ := m.Run(ctx, "systemctl", "is-active", "--", unit)
	return strings.TrimSpace(string(out)) == "active"
}

func (m *Manager) systemctl(args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	out, err := m.Run(ctx, "systemctl", args...)
	if err != nil {
		msg := strings.TrimSpace(string(out))
		var ee *execx.ExitError
		if errors.As(err, &ee) {
			msg = strings.TrimSpace(msg + " " + ee.Stderr)
		}
		return fmt.Errorf("systemctl %s: %s", strings.Join(args, " "), firstNonEmpty(msg, err.Error()))
	}
	return nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (m *Manager) get(domain, name string) (*domains.Record, []App, int, error) {
	rec, err := m.site(domain)
	if err != nil {
		return nil, nil, -1, err
	}
	apps, err := m.load()
	if err != nil {
		return nil, nil, -1, err
	}
	i := find(apps, rec.Domain, name)
	if i < 0 {
		return nil, nil, -1, notFound("no app " + name + " on " + rec.Domain)
	}
	return rec, apps, i, nil
}

// Delete stops an app and removes it (and its path from the site).
func (m *Manager) Delete(spec DeleteSpec) (*Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, apps, i, err := m.get(spec.Domain, spec.Name)
	if err != nil {
		return nil, err
	}
	a := apps[i]
	next := append(append([]App{}, apps[:i]...), apps[i+1:]...)
	res := &Result{App: &a, Status: "planned"}
	return m.apply(rec.Domain, next, apps, nil, m.removeSteps(a), spec.DryRun, res, "deleted")
}

// removeSteps stop and remove an app's service; they run after the site's
// proxies stop pointing at it.
func (m *Manager) removeSteps(a App) []mutate.Step {
	unitPath, envPath := filepath.Join(m.UnitDir, a.Unit), m.envPath(a)
	var oldUnit, oldEnv []byte
	wasActive := false
	return []mutate.Step{{
		Desc: "stop " + a.Unit + " and remove it",
		Do: func() error {
			wasActive = m.active(a.Unit)
			oldUnit, _ = os.ReadFile(unitPath)
			oldEnv, _ = os.ReadFile(envPath)
			if err := m.systemctl("disable", "--now", "--", a.Unit); err != nil && len(oldUnit) > 0 {
				return err
			}
			if err := removeIfExists(unitPath); err != nil {
				return err
			}
			if err := removeIfExists(envPath); err != nil {
				return err
			}
			m.systemctl("reset-failed", "--", a.Unit)
			return m.systemctl("daemon-reload")
		},
		Undo: func() error {
			if len(oldUnit) == 0 {
				return nil
			}
			restore(envPath, oldEnv, 0o600)
			if err := restore(unitPath, oldUnit, 0o644); err != nil {
				return err
			}
			m.systemctl("daemon-reload")
			if a.Enabled {
				m.systemctl("enable", "--", a.Unit)
			}
			if wasActive {
				return m.systemctl("start", "--", a.Unit)
			}
			return nil
		},
	}}
}

// Action starts, stops or restarts an app. Start and stop also decide
// whether it runs at boot.
func (m *Manager) Action(spec ActionSpec) (*Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, apps, i, err := m.get(spec.Domain, spec.Name)
	if err != nil {
		return nil, err
	}
	a := apps[i]
	res := &Result{App: &a}
	switch spec.Action {
	case "restart":
		if !a.Enabled {
			return nil, conflict(a.Name + " is stopped: start it instead")
		}
		res.Steps = []string{"restart " + a.Unit}
		m.systemctl("reset-failed", "--", a.Unit)
		if err := m.systemctl("restart", "--", a.Unit); err != nil {
			return nil, err
		}
		res.Status = "restarted"
		return res, nil
	case "start", "stop":
		want := spec.Action == "start"
		if !want && a.Path != "" {
			return nil, conflict(a.Name + " serves " + a.Path + " of " + a.Domain + ": remove its path before stopping it")
		}
		if a.Enabled == want && (want == m.active(a.Unit)) {
			res.Status, res.Steps = "unchanged", []string{}
			return res, nil
		}
		a.Enabled = want
		next := append([]App{}, apps...)
		next[i] = a
		unit, env := m.render(a, rec)
		return m.apply(rec.Domain, next, apps, m.unitSteps(a, &apps[i], unit, env, res), nil, false, res, map[bool]string{true: "started", false: "stopped"}[want])
	}
	return nil, invalid("unknown action " + strconv.Quote(spec.Action) + " (start, stop or restart)")
}

// Logs returns the app's last lines of output from the journal.
func (m *Manager) Logs(ctx context.Context, domain, name string, lines int) ([]string, error) {
	m.mu.Lock()
	_, apps, i, err := m.get(domain, name)
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if lines <= 0 || lines > 2000 {
		lines = 200
	}
	return m.journal(ctx, apps[i].Unit, lines)
}

func (m *Manager) journal(ctx context.Context, unit string, lines int) ([]string, error) {
	out, err := m.Run(ctx, "journalctl", "-u", unit, "-n", strconv.Itoa(lines), "--no-pager", "-o", "short-iso", "-q")
	if err != nil {
		return nil, fmt.Errorf("reading the journal: %w", err)
	}
	s := strings.TrimRight(string(out), "\n")
	if s == "" {
		return []string{}, nil
	}
	return strings.Split(s, "\n"), nil
}

// SiteSteps restart a site's Laravel processes with its new PHP version
// (part of the site's update). Turning PHP off is refused while they exist.
func (m *Manager) SiteSteps(old, updated domains.Record) ([]mutate.Step, error) {
	if old.PHP == updated.PHP {
		return nil, nil
	}
	m.mu.Lock()
	all, err := m.load()
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var steps []mutate.Step
	var names []string
	for _, a := range all {
		if a.Domain != updated.Domain || a.Kind == Custom {
			continue
		}
		names = append(names, a.Name)
		if updated.PHP != "" {
			unit, env := m.render(a, &updated)
			a := a
			steps = append(steps, m.unitSteps(a, &a, unit, env, &Result{})...)
		}
	}
	if updated.PHP == "" && len(names) > 0 {
		return nil, conflict("the Laravel processes " + strings.Join(names, ", ") + " run with PHP: delete them before turning PHP off")
	}
	return steps, nil
}

// RemovalSteps remove a site's apps when the site is deleted (its vhost,
// and so its proxies, go with it).
func (m *Manager) RemovalSteps(domain string) ([]mutate.Step, error) {
	m.mu.Lock()
	apps, err := m.load()
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var steps []mutate.Step
	var keep []App
	for _, a := range apps {
		if a.Domain == domain {
			steps = append(steps, m.removeSteps(a)...)
		} else {
			keep = append(keep, a)
		}
	}
	if len(steps) == 0 {
		return nil, nil
	}
	return append(steps, mutate.Step{
		Desc: "forget the apps of " + domain,
		Do: func() error {
			m.mu.Lock()
			defer m.mu.Unlock()
			cur, err := m.load()
			if err != nil {
				return err
			}
			var rest []App
			for _, a := range cur {
				if a.Domain != domain {
					rest = append(rest, a)
				}
			}
			return m.save(rest)
		},
		Undo: func() error {
			m.mu.Lock()
			defer m.mu.Unlock()
			return m.save(apps)
		},
	}), nil
}

func writeAtomic(path string, b []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func restore(path string, old []byte, mode os.FileMode) error {
	if old == nil {
		return removeIfExists(path)
	}
	return writeAtomic(path, old, mode)
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// RestartSite restarts the site's running apps (e.g. after a deploy
// switched its folder to a new release); stopped apps stay stopped.
func (m *Manager) RestartSite(domain string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	apps, err := m.load()
	if err != nil {
		return nil, err
	}
	var done []string
	var errs []string
	for _, a := range apps {
		if a.Domain != domain || !a.Enabled {
			continue
		}
		m.systemctl("reset-failed", "--", a.Unit)
		if err := m.systemctl("restart", "--", a.Unit); err != nil {
			errs = append(errs, err.Error())
			continue
		}
		done = append(done, a.Name)
	}
	if len(errs) > 0 {
		return done, errors.New(strings.Join(errs, "; "))
	}
	return done, nil
}
