package domains

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/template"

	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// One logrotate file per system user covers the logs of all its sites and
// its PHP pools. "su" makes logrotate act as the owner inside the owner's
// directories (it refuses user-writable dirs otherwise, and acting as root
// there would allow symlink tricks). copytruncate keeps the web server and
// PHP-FPM writing to the same file, so no reload per rotation is needed.
var logrotateTmpl = template.Must(template.New("logrotate").Parse(managedMarker + ` (do not edit: changes are overwritten)
{{.Home}}/domains/*/logs/*.log {{.Home}}/logs/*.log {
    su {{.User}} {{.User}}
    daily
    maxsize 100M
    rotate 14
    missingok
    notifempty
    compress
    delaycompress
    copytruncate
}
`))

func (m *Manager) logrotateFile(user string) string {
	return filepath.Join(m.LogrotateDir, "mycpanel-"+user)
}

func (m *Manager) renderLogrotate(user string) (string, error) {
	var b bytes.Buffer
	err := logrotateTmpl.Execute(&b, map[string]string{"User": user, "Home": m.home(user)})
	return b.String(), err
}

// logrotateSteps installs user's rotation config if it is not there yet.
func (m *Manager) logrotateSteps(user string) ([]mutate.Step, error) {
	if m.LogrotateDir == "" {
		return nil, nil
	}
	file := m.logrotateFile(user)
	if b, err := os.ReadFile(file); err == nil {
		if strings.HasPrefix(string(b), managedMarker) {
			return nil, nil // already installed for another site of this user
		}
		return nil, conflict(file + " already exists and was not created by mycpanel; refusing to overwrite it")
	}
	cfg, err := m.renderLogrotate(user)
	if err != nil {
		return nil, err
	}
	return []mutate.Step{{
		Desc: "rotate " + user + "'s site and PHP logs daily, keep 14 (" + file + ")",
		Do:   func() error { return writeAtomic(file, []byte(cfg), 0o644) },
		Undo: func() error { return removeIfExists(file) },
	}}, nil
}

// logrotateRemoveSteps drops user's rotation config with their last site.
func (m *Manager) logrotateRemoveSteps(user string) []mutate.Step {
	if m.LogrotateDir == "" {
		return nil
	}
	file := m.logrotateFile(user)
	old, err := os.ReadFile(file)
	if err != nil || !strings.HasPrefix(string(old), managedMarker) {
		return nil
	}
	return []mutate.Step{{
		Desc: "remove log rotation config " + file + " (no sites left for " + user + ")",
		Do:   func() error { return removeIfExists(file) },
		Undo: func() error { return writeAtomic(file, old, 0o644) },
	}}
}

// keepBackups is how many config backups are kept per domain.
const keepBackups = 5

// pruneBackups removes all but the newest keepBackups backups of domain.
// Names embed a sortable UTC timestamp, so name order is age order.
func (m *Manager) pruneBackups(domain string) error {
	matches, err := filepath.Glob(filepath.Join(m.BackupDir, domain+"-*.conf"))
	if err != nil {
		return err
	}
	// guard against prefixes of other domains (a.com vs a.com-x.org is not a valid domain, but be strict)
	var mine []string
	for _, p := range matches {
		ts := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), domain+"-"), ".conf")
		if len(ts) == len("20060102-150405") && strings.Count(ts, "-") == 1 {
			mine = append(mine, p)
		}
	}
	sort.Strings(mine)
	for len(mine) > keepBackups {
		if err := os.Remove(mine[0]); err != nil {
			return err
		}
		mine = mine[1:]
	}
	return nil
}

// siteLogsRotate rotates every site's web and PHP logs. Their folders are
// root's and not writable by the accounts, so no "su" is needed.
func (m *Manager) siteLogsRotate() string {
	return managedMarker + ` (do not edit: changes are overwritten)
` + m.logBase() + `/*/*.log {
    daily
    maxsize 100M
    rotate 14
    missingok
    notifempty
    compress
    delaycompress
    copytruncate
}
`
}

// EnsureLogs prepares the folder of the sites' logs and its rotation.
func (m *Manager) EnsureLogs() error {
	if err := os.MkdirAll(m.logBase(), 0o711); err != nil {
		return err
	}
	if m.LogrotateDir == "" {
		return nil
	}
	if err := os.MkdirAll(m.LogrotateDir, 0o755); err != nil {
		return err
	}
	// no account can be called this: names have no dot
	file := filepath.Join(m.LogrotateDir, "mycpanel-site.logs")
	want := m.siteLogsRotate()
	if b, err := os.ReadFile(file); err == nil && string(b) == want {
		return nil
	}
	return writeAtomic(file, []byte(want), 0o644)
}
