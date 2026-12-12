package domains

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/template"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/execx"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// Each hosting account runs its own PHP-FPM master per PHP version, as the
// systemd unit mycpanel-phpX.Y@USER.service in the account's slice
// (mycpanel-USER.slice). The slice carries the account's CPU, memory and
// process limits, so PHP is inside them; and one account's PHP restarting
// or crashing never touches another's.

// Slice is the systemd slice of an account's processes.
func Slice(user string) string { return "mycpanel-" + user + ".slice" }

// FPMUnit is the account's PHP-FPM master for one version.
func FPMUnit(version, user string) string { return "mycpanel-php" + version + "@" + user + ".service" }

func (p *PHP) templateFile(v PHPVersion) string {
	return filepath.Join(p.UnitDir, "mycpanel-php"+v.Version+"@.service")
}
func (p *PHP) masterFile(v PHPVersion, user string) string {
	return filepath.Join(p.ConfDir, v.Version, user+".conf")
}
func (p *PHP) poolDir(v PHPVersion, user string) string {
	return filepath.Join(p.ConfDir, v.Version, user+".d")
}
func (p *PHP) poolFile(v PHPVersion, user, domain string) string {
	return filepath.Join(p.poolDir(v, user), domain+".conf")
}
func (p *PHP) binary(v PHPVersion) string {
	dir := p.BinDir
	if dir == "" {
		dir = "/usr/sbin"
	}
	return filepath.Join(dir, "php-fpm"+v.Version)
}

var unitTmpl = template.Must(template.New("unit").Parse(`# managed-by: mycpanel - do not edit, changes are overwritten
# PHP {{.Version}} FPM master of one mycpanel hosting account (%i), inside
# the account's slice, which holds its CPU, memory and process limits.
[Unit]
Description=PHP {{.Version}} FPM for mycpanel account %i
After=network.target

[Service]
Type=notify
ExecStart={{.Binary}} --nodaemonize --fpm-config {{.ConfDir}}/{{.Version}}/%i.conf
ExecReload=/bin/kill -USR2 $MAINPID
Slice=mycpanel-%i.slice
Restart=on-failure
RestartSec=2
# the same hardening as the distribution's php-fpm unit
ProtectSystem=full
PrivateDevices=true
ProtectKernelModules=true
ProtectKernelTunables=true
ProtectControlGroups=true
RestrictRealtime=true
RestrictAddressFamilies=AF_INET AF_INET6 AF_NETLINK AF_UNIX
RestrictNamespaces=true

[Install]
WantedBy=multi-user.target
`))

var masterTmpl = template.Must(template.New("master").Parse(`; managed-by: mycpanel - do not edit, changes are overwritten
; PHP {{.Version}} FPM master of the account {{.User}}: its sites' pools only.
[global]
error_log = syslog
syslog.ident = php{{.Version}}-fpm-{{.User}}
include = {{.PoolDir}}/*.conf
`))

func render(t *template.Template, data any) string {
	var b bytes.Buffer
	if err := t.Execute(&b, data); err != nil {
		panic(err) // templates are constants; data is validated
	}
	return b.String()
}

func (p *PHP) renderUnit(v PHPVersion) string {
	return render(unitTmpl, map[string]string{"Version": v.Version, "Binary": p.binary(v), "ConfDir": p.ConfDir})
}

func (p *PHP) renderMaster(v PHPVersion, user string) string {
	return render(masterTmpl, map[string]string{"Version": v.Version, "User": user, "PoolDir": p.poolDir(v, user)})
}

func (m *Manager) systemctl(args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := m.Run(ctx, "systemctl", args...)
	if err != nil {
		var ee *execx.ExitError
		msg := strings.TrimSpace(string(out))
		if errors.As(err, &ee) {
			msg = strings.TrimSpace(msg + " " + ee.Stderr)
		}
		return fmt.Errorf("systemctl %s: %v %s", strings.Join(args, " "), err, msg)
	}
	return nil
}

func (m *Manager) unitActive(unit string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, _ := m.Run(ctx, "systemctl", "is-active", "--", unit)
	return strings.TrimSpace(string(out)) == "active"
}

// testAccountFPM checks the account's master with all its pools.
func (m *Manager) testAccountFPM(v PHPVersion, user string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := m.Run(ctx, v.TestCmd[0], "-t", "-y", m.PHP.masterFile(v, user))
	if err != nil {
		msg := strings.TrimSpace(string(out))
		var ee *execx.ExitError
		if errors.As(err, &ee) {
			msg = strings.TrimSpace(msg + "\n" + ee.Stderr)
		}
		return &ConfigTestError{Output: "php-fpm " + v.Version + " (" + user + "): " + msg}
	}
	return nil
}

// applyAccountFPM reloads the account's master, or starts (and enables) it.
func (m *Manager) applyAccountFPM(v PHPVersion, user string) error {
	unit := FPMUnit(v.Version, user)
	if m.unitActive(unit) {
		return m.systemctl("reload", "--", unit)
	}
	return m.systemctl("enable", "--now", "--", unit)
}

// templateSteps installs the version's template unit if it is missing or
// outdated.
func (m *Manager) templateSteps(v PHPVersion) []mutate.Step {
	file := m.PHP.templateFile(v)
	want := m.PHP.renderUnit(v)
	old, err := os.ReadFile(file)
	if err == nil && string(old) == want {
		return nil
	}
	return []mutate.Step{{
		Desc: "install the systemd template " + file + " (one PHP " + v.Version + " FPM master per account)",
		Do: func() error {
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				return err
			}
			if err := writeAtomic(file, []byte(want), 0o644); err != nil {
				return err
			}
			return m.systemctl("daemon-reload")
		},
		Undo: func() error {
			if err == nil {
				writeAtomic(file, old, 0o644)
			} else {
				removeIfExists(file)
			}
			return m.systemctl("daemon-reload")
		},
	}}
}

// masterSteps writes the account's master config if needed.
func (m *Manager) masterSteps(v PHPVersion, user string) []mutate.Step {
	file := m.PHP.masterFile(v, user)
	want := m.PHP.renderMaster(v, user)
	old, err := os.ReadFile(file)
	if err == nil && string(old) == want {
		return nil
	}
	return []mutate.Step{{
		Desc: "write the PHP " + v.Version + " FPM master of " + user + " (" + file + ")",
		Do: func() error {
			if err := os.MkdirAll(m.PHP.poolDir(v, user), 0o755); err != nil {
				return err
			}
			return writeAtomic(file, []byte(want), 0o644)
		},
		Undo: func() error {
			if err == nil {
				return writeAtomic(file, old, 0o644)
			}
			return removeIfExists(file)
		},
	}}
}

// otherPools reports whether user has pools for v besides domain's.
func (m *Manager) otherPools(v PHPVersion, user, domain string) bool {
	files, _ := filepath.Glob(filepath.Join(m.PHP.poolDir(v, user), "*.conf"))
	for _, f := range files {
		if filepath.Base(f) != domain+".conf" {
			return true
		}
	}
	return false
}

// stopMasterSteps stops and removes an account's master once its last pool is gone.
func (m *Manager) stopMasterSteps(v PHPVersion, user string) []mutate.Step {
	unit := FPMUnit(v.Version, user)
	master := m.PHP.masterFile(v, user)
	old, _ := os.ReadFile(master)
	return []mutate.Step{
		{
			Desc: "stop and disable " + unit + " (no PHP " + v.Version + " sites left for " + user + ")",
			Do:   func() error { return m.systemctl("disable", "--now", "--", unit) },
		},
		{
			Desc: "remove " + master,
			Do: func() error {
				removeIfExists(master)
				os.Remove(m.PHP.poolDir(v, user))
				return nil
			},
			Undo: func() error { return writeAtomic(master, old, 0o644) },
		},
	}
}

// MigrateToAccountMasters moves pools of agents 0.8-0.10 out of the
// distribution's shared PHP-FPM into each account's own master (and so its
// slice). Per site: write the new pool, remove the old one, reload the
// shared master (freeing the socket), then start the account's master. A
// failure puts the old pool back. Returns nil when there is nothing to do.
func (m *Manager) MigrateToAccountMasters() (*Result, error) {
	if m.PHP == nil || len(m.PHP.Versions) == 0 {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	recs, err := m.List()
	if err != nil {
		return nil, err
	}
	res := &Result{Domain: "(all sites)", Status: "planned"}
	var steps, starts []mutate.Step
	shared := map[string]PHPVersion{}
	started := map[string]bool{}
	for _, r := range recs {
		v, ok := m.PHP.Versions[r.PHP]
		if r.PHP == "" || !ok {
			continue
		}
		oldFile := m.PHP.distroPoolFile(v, r.Domain)
		b, err := os.ReadFile(oldFile)
		if err != nil || !strings.HasPrefix(string(b), poolMarker) {
			continue
		}
		ps, err := m.poolFileSteps(r, res)
		if err != nil {
			return nil, err
		}
		steps = append(steps, ps...)
		steps = append(steps, mutate.Step{
			Desc: "remove the site's pool from the shared " + v.Service + " (" + oldFile + ")",
			Do:   func() error { return removeIfExists(oldFile) },
			Undo: func() error { return writeAtomic(oldFile, b, 0o644) },
		})
		shared[v.Version] = v
		if key := v.Version + "/" + r.User; !started[key] {
			started[key] = true
			v, user := v, r.User
			starts = append(starts, mutate.Step{
				Desc: "test and start " + FPMUnit(v.Version, user),
				Do: func() error {
					if err := m.testAccountFPM(v, user); err != nil {
						return err
					}
					return m.applyAccountFPM(v, user)
				},
				Undo: func() error { return m.systemctl("disable", "--now", "--", FPMUnit(v.Version, user)) },
			})
		}
	}
	if len(steps) == 0 {
		return nil, nil
	}
	for _, v := range shared {
		v := v
		steps = append(steps, mutate.Step{
			Desc: "reload " + v.Service + " so it lets go of the moved pools' sockets",
			Do:   func() error { _, err := reloadFPM(m.Run, v); return err },
			Undo: func() error { _, err := reloadFPM(m.Run, v); return err },
		})
	}
	steps = append(steps, starts...)
	res.Steps = mutate.Descriptions(steps)
	if err := mutate.Apply(steps); err != nil {
		return nil, err
	}
	res.Status = "updated"
	return res, nil
}

// ReloadPHP reloads the PHP-FPM master serving the site (if it runs), so
// workers drop cached code and resolved paths, e.g. after a deploy
// switched the web folder to a new release.
func (m *Manager) ReloadPHP(domain string) error {
	rec, err := m.Get(domain)
	if err != nil {
		return err
	}
	if rec.PHP == "" || m.PHP == nil {
		return nil
	}
	v, err := m.PHP.validate(rec.PHP)
	if err != nil {
		return err
	}
	unit := FPMUnit(v.Version, rec.User)
	if !m.unitActive(unit) {
		return nil
	}
	return m.systemctl("reload", "--", unit)
}
