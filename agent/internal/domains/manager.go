// Package domains creates and removes web sites: a system user, a document
// root and a web server vhost, applied as one rollback-able plan.
package domains

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/execx"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

type Manager struct {
	Web       *WebServer
	HomeBase  string // normally /home
	StateDir  string // normally /var/lib/mycpanel/domains
	BackupDir string // normally /var/lib/mycpanel/backups
	Users     Users
	Run       execx.Runner
	Now       func() time.Time

	mu sync.Mutex // one mutation at a time
}

// Record is the agent's proof of ownership: it only touches what a record lists.
type Record struct {
	Domain      string    `json:"domain"`
	User        string    `json:"user"`
	CreatedUser bool      `json:"created_user"`
	WebServer   string    `json:"web_server"`
	DocRoot     string    `json:"doc_root"`
	CreatedAt   time.Time `json:"created_at"`
}

type CreateSpec struct {
	Domain string `json:"domain"`
	User   string `json:"user"`
	DryRun bool   `json:"dry_run"`
}

type DeleteSpec struct {
	Domain     string `json:"domain"`
	RemoveUser bool   `json:"remove_user"`
	DryRun     bool   `json:"dry_run"`
}

type Result struct {
	Domain string   `json:"domain"`
	User   string   `json:"user,omitempty"`
	Status string   `json:"status"` // planned | created | unchanged | deleted
	Steps  []string `json:"steps"`
	Config string   `json:"config,omitempty"`
	Notes  []string `json:"notes,omitempty"`
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) paths(domain, user string) (home, siteDir, docRoot, logDir, conf, link string) {
	home = filepath.Join(m.HomeBase, user)
	siteDir = filepath.Join(home, "domains", domain)
	return home, siteDir, filepath.Join(siteDir, "public_html"), filepath.Join(siteDir, "logs"),
		filepath.Join(m.Web.AvailableDir, domain+".conf"), filepath.Join(m.Web.EnabledDir, domain+".conf")
}

func (m *Manager) recordPath(domain string) string { return filepath.Join(m.StateDir, domain+".json") }

func (m *Manager) load(domain string) (*Record, error) {
	b, err := os.ReadFile(m.recordPath(domain))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("corrupt record for %s: %w", domain, err)
	}
	return &r, nil
}

// List returns every domain the agent manages, sorted by name.
func (m *Manager) List() ([]Record, error) {
	entries, err := os.ReadDir(m.StateDir)
	if errors.Is(err, os.ErrNotExist) {
		return []Record{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Record{}
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		r, err := m.load(e.Name()[:len(e.Name())-5])
		if err != nil {
			return nil, err
		}
		if r != nil {
			out = append(out, *r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Domain < out[j].Domain })
	return out, nil
}

// otherSiteOf returns another managed site using the same system user, if any.
func (m *Manager) otherSiteOf(user, except string) (*Record, error) {
	recs, err := m.List()
	if err != nil {
		return nil, err
	}
	for _, r := range recs {
		if r.User == user && r.Domain != except {
			return &r, nil
		}
	}
	return nil, nil
}

// Create plans (and unless DryRun, applies) a new site.
func (m *Manager) Create(spec CreateSpec) (*Result, error) {
	if err := ValidateDomain(spec.Domain); err != nil {
		return nil, err
	}
	if err := ValidateUser(spec.User); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	home, siteDir, docRoot, logDir, conf, link := m.paths(spec.Domain, spec.User)
	res := &Result{Domain: spec.Domain, User: spec.User, Status: "planned"}

	// Idempotency and conflicts.
	existing, err := m.load(spec.Domain)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		if existing.User != spec.User {
			return nil, conflict(fmt.Sprintf("%s already exists, owned by system user %q", spec.Domain, existing.User))
		}
		res.Status = "unchanged"
		res.Steps = []string{}
		return res, nil
	}
	for _, p := range []string{conf, link} {
		if _, err := os.Lstat(p); err == nil {
			return nil, conflict(p + " already exists and was not created by mycpanel; refusing to overwrite it")
		}
	}
	if _, err := os.Lstat(siteDir); err == nil {
		return nil, conflict(siteDir + " already exists; refusing to reuse a directory mycpanel did not create")
	}
	userExists, err := m.Users.Exists(spec.User)
	if err != nil {
		return nil, err
	}
	createUser := !userExists
	// Whether mycpanel created the account is a property of the account, so a
	// site that reuses it inherits that: otherwise deleting the sites in the
	// "wrong" order would leave a mycpanel-made account behind forever.
	userIsOurs := createUser
	if userExists {
		other, err := m.otherSiteOf(spec.User, spec.Domain)
		if err != nil {
			return nil, err
		}
		if other == nil {
			return nil, conflict(fmt.Sprintf("system user %q already exists and is not managed by mycpanel", spec.User))
		}
		userIsOurs = other.CreatedUser
		res.Notes = append(res.Notes, fmt.Sprintf("reusing system user %q (already owns %s)", spec.User, other.Domain))
	}

	config, err := m.Web.Render(vhost{Domain: spec.Domain, DocRoot: docRoot, LogDir: logDir})
	if err != nil {
		return nil, err
	}
	res.Config = config
	rec := Record{Domain: spec.Domain, User: spec.User, CreatedUser: userIsOurs, WebServer: m.Web.Kind, DocRoot: docRoot, CreatedAt: m.now().UTC()}

	var steps []mutate.Step
	if createUser {
		steps = append(steps, mutate.Step{
			Desc: fmt.Sprintf("create system user %s (home %s, no login shell)", spec.User, home),
			Do:   func() error { return m.Users.Create(spec.User, home) },
			Undo: func() error { return m.Users.Delete(spec.User, true) },
		})
	}
	steps = append(steps,
		mutate.Step{
			Desc: "allow the web server to traverse " + home + " (mode 0711)",
			Do:   func() error { return os.Chmod(home, 0o711) },
		},
		mutate.Step{
			Desc: "create " + docRoot + " and " + logDir + " with a placeholder index.html",
			Do: func() error {
				for _, d := range []string{filepath.Join(home, "domains"), siteDir, docRoot, logDir} {
					if err := os.Mkdir(d, 0o755); err != nil && !(errors.Is(err, os.ErrExist) && d == filepath.Join(home, "domains")) {
						return err
					}
				}
				if err := os.Chmod(logDir, 0o750); err != nil {
					return err
				}
				idx := filepath.Join(docRoot, "index.html")
				if err := writeAtomic(idx, []byte("<!doctype html><title>"+spec.Domain+"</title><h1>"+spec.Domain+"</h1><p>Hosted by mycpanel.</p>\n"), 0o644); err != nil {
					return err
				}
				for _, p := range []string{filepath.Join(home, "domains"), siteDir, docRoot, logDir, idx} {
					if err := m.Users.Chown(p, spec.User); err != nil {
						return err
					}
				}
				return nil
			},
			// siteDir did not exist before (checked above), so removing it removes only what we made.
			Undo: func() error { return os.RemoveAll(siteDir) },
		},
		mutate.Step{
			Desc: "write " + m.Web.Kind + " config " + conf,
			Do:   func() error { return writeAtomic(conf, []byte(config), 0o644) },
			Undo: func() error { return removeIfExists(conf) },
		},
		mutate.Step{
			Desc: "enable site: link " + link,
			Do:   func() error { return os.Symlink(conf, link) },
			Undo: func() error { return removeIfExists(link) },
		},
		mutate.Step{
			Desc: "test the " + m.Web.Kind + " configuration (" + joinCmd(m.Web.TestCmd) + ")",
			Do:   func() error { return m.Web.Test(m.Run) },
		},
		mutate.Step{
			Desc: "reload " + m.Web.Service + " if it is running",
			Do: func() error {
				reloaded, err := m.Web.Reload(m.Run)
				if err == nil && !reloaded {
					res.Notes = append(res.Notes, m.Web.Service+" is not running: the site goes live when it is started")
				}
				return err
			},
		},
		mutate.Step{
			Desc: "record ownership in " + m.recordPath(spec.Domain),
			Do:   func() error { return m.saveRecord(rec) },
			Undo: func() error { return removeIfExists(m.recordPath(spec.Domain)) },
		},
	)
	res.Steps = mutate.Descriptions(steps)
	if spec.DryRun {
		return res, nil
	}
	if err := mutate.Apply(steps); err != nil {
		return nil, err
	}
	res.Status = "created"
	return res, nil
}

// Delete removes a site the agent created. Files are kept unless RemoveUser
// is set and no other site uses the same system user.
func (m *Manager) Delete(spec DeleteSpec) (*Result, error) {
	if err := ValidateDomain(spec.Domain); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, err := m.load(spec.Domain)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, notFound(spec.Domain + " is not managed by mycpanel")
	}
	_, siteDir, _, _, conf, link := m.paths(rec.Domain, rec.User)
	res := &Result{Domain: rec.Domain, User: rec.User, Status: "planned"}
	backup := filepath.Join(m.BackupDir, fmt.Sprintf("%s-%s.conf", rec.Domain, m.now().UTC().Format("20060102-150405")))

	steps := []mutate.Step{
		{
			Desc: "back up " + conf + " to " + backup,
			Do: func() error {
				if err := os.MkdirAll(m.BackupDir, 0o700); err != nil {
					return err
				}
				return copyFile(conf, backup)
			},
		},
		{
			Desc: "disable site: remove " + link,
			Do:   func() error { return removeIfExists(link) },
			Undo: func() error { return os.Symlink(conf, link) },
		},
		{
			Desc: "remove " + conf,
			Do:   func() error { return removeIfExists(conf) },
			Undo: func() error { return copyFile(backup, conf) },
		},
		{
			Desc: "test the " + m.Web.Kind + " configuration (" + joinCmd(m.Web.TestCmd) + ")",
			Do:   func() error { return m.Web.Test(m.Run) },
		},
		{
			Desc: "reload " + m.Web.Service + " if it is running",
			Do:   func() error { _, err := m.Web.Reload(m.Run); return err },
		},
		{
			Desc: "forget ownership record",
			Do:   func() error { return removeIfExists(m.recordPath(rec.Domain)) },
			Undo: func() error { return m.saveRecord(*rec) },
		},
	}

	if spec.RemoveUser {
		other, err := m.otherSiteOf(rec.User, rec.Domain)
		switch {
		case err != nil:
			return nil, err
		case !rec.CreatedUser:
			res.Notes = append(res.Notes, fmt.Sprintf("system user %q was not created by mycpanel; kept", rec.User))
		case other != nil:
			res.Notes = append(res.Notes, fmt.Sprintf("system user %q is still used by %s; kept", rec.User, other.Domain))
		default:
			// Irreversible, so it runs last, after the reload has succeeded.
			steps = append(steps, mutate.Step{
				Desc: fmt.Sprintf("delete system user %s and its home directory (irreversible)", rec.User),
				Do:   func() error { return m.Users.Delete(rec.User, true) },
			})
		}
	}
	if !spec.RemoveUser || len(res.Notes) > 0 {
		res.Notes = append(res.Notes, "site files kept in "+siteDir)
	}

	res.Steps = mutate.Descriptions(steps)
	if spec.DryRun {
		return res, nil
	}
	if err := mutate.Apply(steps); err != nil {
		return nil, err
	}
	res.Status = "deleted"
	return res, nil
}

func (m *Manager) saveRecord(r Record) error {
	if err := os.MkdirAll(m.StateDir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(m.recordPath(r.Domain), b, 0o600)
}

// writeAtomic never leaves a half-written file: temp file, fsync, rename.
func writeAtomic(path string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".mycpanel-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	b, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	return writeAtomic(dst, b, 0o644)
}

func removeIfExists(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func joinCmd(c []string) string {
	s := ""
	for i, p := range c {
		if i > 0 {
			s += " "
		}
		s += p
	}
	return s
}
