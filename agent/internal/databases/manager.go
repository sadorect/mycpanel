package databases

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

type Manager struct {
	Engines   map[string]Engine // "mysql", "postgresql"
	StateDir  string            // /var/lib/mycpanel/databases
	BackupDir string            // /var/lib/mycpanel/backups/databases
	// MaxConnections caps each login's concurrent connections, so one site
	// cannot exhaust the server for everyone else.
	MaxConnections int
	// OwnerKnown reports whether a system user has a mycpanel site; databases
	// are only created for hosting accounts mycpanel manages.
	OwnerKnown func(user string) (bool, error)
	Now        func() time.Time
	// Timeouts: statements are quick; dumps of big databases are not.
	SQLTimeout, DumpTimeout time.Duration

	mu sync.Mutex
}

type Record struct {
	Engine    string    `json:"engine"`
	Name      string    `json:"name"`
	Owner     string    `json:"owner"` // system user
	CreatedAt time.Time `json:"created_at"`
	SizeBytes *int64    `json:"size_bytes,omitempty"`
}

type CreateSpec struct {
	Engine   string `json:"engine"`
	Owner    string `json:"owner"`
	Name     string `json:"name"`
	Password string `json:"password"` // empty: generated
	DryRun   bool   `json:"dry_run"`
}

// Redacted is what the audit log records.
func (s CreateSpec) Redacted() CreateSpec {
	if s.Password != "" {
		s.Password = "[redacted]"
	}
	return s
}

type PasswordSpec struct {
	Engine   string `json:"engine"`
	Name     string `json:"name"`
	Password string `json:"password"`
}

func (s PasswordSpec) Redacted() PasswordSpec {
	if s.Password != "" {
		s.Password = "[redacted]"
	}
	return s
}

type DeleteSpec struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
	DryRun bool   `json:"dry_run"`
}

type Result struct {
	Engine   string   `json:"engine"`
	Name     string   `json:"name"`
	User     string   `json:"user,omitempty"`
	Status   string   `json:"status"` // planned | created | unchanged | deleted | password_set
	Steps    []string `json:"steps"`
	Password string   `json:"password,omitempty"` // returned once; never stored or logged by the agent
	Backup   string   `json:"backup,omitempty"`
	Notes    []string `json:"notes,omitempty"`
}

type EngineInfo struct {
	Engine  string `json:"engine"`
	Version string `json:"version,omitempty"`
	Error   string `json:"error,omitempty"`
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) ctx(d time.Duration, def time.Duration) (context.Context, context.CancelFunc) {
	if d == 0 {
		d = def
	}
	return context.WithTimeout(context.Background(), d)
}

func (m *Manager) engine(kind string) (Engine, error) {
	e, ok := m.Engines[kind]
	if !ok {
		var have []string
		for k := range m.Engines {
			have = append(have, k)
		}
		sort.Strings(have)
		if len(have) == 0 {
			return nil, domains.Invalid("no database server is configured on this host")
		}
		return nil, domains.Invalid(fmt.Sprintf("database engine %q is not available; available: %s", kind, strings.Join(have, ", ")))
	}
	return e, nil
}

// Engines reports each configured server and whether it answers.
func (m *Manager) EngineInfo() []EngineInfo {
	out := []EngineInfo{}
	for kind, e := range m.Engines {
		ctx, cancel := m.ctx(m.SQLTimeout, 10*time.Second)
		v, err := e.Version(ctx)
		cancel()
		info := EngineInfo{Engine: kind, Version: v}
		if err != nil {
			info.Error = err.Error()
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Engine < out[j].Engine })
	return out
}

func (m *Manager) recordPath(engine, name string) string {
	return filepath.Join(m.StateDir, engine, name+".json")
}

func (m *Manager) load(engine, name string) (*Record, error) {
	b, err := os.ReadFile(m.recordPath(engine, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("corrupt record for %s/%s: %w", engine, name, err)
	}
	return &r, nil
}

func (m *Manager) save(r Record) error {
	if err := os.MkdirAll(filepath.Join(m.StateDir, r.Engine), 0o700); err != nil {
		return err
	}
	r.SizeBytes = nil
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.recordPath(r.Engine, r.Name) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.recordPath(r.Engine, r.Name))
}

func (m *Manager) forget(engine, name string) error {
	if err := os.Remove(m.recordPath(engine, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// List returns every managed database with its current size (when the
// server answers; a down server still lists its records, without sizes).
func (m *Manager) List() ([]Record, error) {
	out := []Record{}
	for kind, e := range m.Engines {
		entries, err := os.ReadDir(filepath.Join(m.StateDir, kind))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		ctx, cancel := m.ctx(m.SQLTimeout, 10*time.Second)
		sizes, sizeErr := e.Sizes(ctx)
		cancel()
		for _, ent := range entries {
			if filepath.Ext(ent.Name()) != ".json" {
				continue
			}
			r, err := m.load(kind, strings.TrimSuffix(ent.Name(), ".json"))
			if err != nil {
				return nil, err
			}
			if r == nil {
				continue
			}
			if sizeErr == nil {
				n := sizes[r.Name]
				r.SizeBytes = &n
			}
			out = append(out, *r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Engine < out[j].Engine
	})
	return out, nil
}

// OwnedBy lists the databases of a system user (used before deleting the account).
func (m *Manager) OwnedBy(user string) ([]string, error) {
	recs, err := m.List()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, r := range recs {
		if r.Owner == user {
			names = append(names, r.Engine+":"+r.Name)
		}
	}
	return names, nil
}

func (m *Manager) Create(spec CreateSpec) (*Result, error) {
	e, err := m.engine(spec.Engine)
	if err != nil {
		return nil, err
	}
	if err := ValidateName(spec.Owner, spec.Name); err != nil {
		return nil, err
	}
	if spec.Password != "" {
		if err := ValidatePassword(spec.Password); err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	res := &Result{Engine: spec.Engine, Name: spec.Name, User: spec.Name, Status: "planned"}
	rec, err := m.load(spec.Engine, spec.Name)
	if err != nil {
		return nil, err
	}
	if rec != nil {
		if rec.Owner != spec.Owner {
			return nil, domains.Conflict(fmt.Sprintf("%s database %s already exists for another owner", spec.Engine, spec.Name))
		}
		res.Status, res.Steps = "unchanged", []string{}
		res.Notes = []string{"the password was not changed; use a password reset to set a new one"}
		return res, nil
	}
	if m.OwnerKnown != nil {
		ok, err := m.OwnerKnown(spec.Owner)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, domains.Invalid(fmt.Sprintf("system user %q has no mycpanel site; create a site for the owner first", spec.Owner))
		}
	}
	ctx, cancel := m.ctx(m.SQLTimeout, 30*time.Second)
	defer cancel()
	if ok, err := e.DatabaseExists(ctx, spec.Name); err != nil {
		return nil, err
	} else if ok {
		return nil, domains.Conflict(spec.Name + " already exists on the server and was not created by mycpanel; refusing to touch it")
	}
	if ok, err := e.UserExists(ctx, spec.Name); err != nil {
		return nil, err
	} else if ok {
		return nil, domains.Conflict("a database login named " + spec.Name + " already exists and was not created by mycpanel")
	}

	password := spec.Password
	if password == "" && !spec.DryRun {
		if password, err = GeneratePassword(); err != nil {
			return nil, err
		}
	}
	steps := []mutate.Step{
		{
			Desc: fmt.Sprintf("create %s login %s (local connections only, at most %d at once)", spec.Engine, spec.Name, m.MaxConnections),
			Do:   func() error { return e.CreateUser(ctx, spec.Name, password, m.MaxConnections) },
			Undo: func() error { return e.DropUser(ctx, spec.Name) },
		},
		{
			Desc: "create database " + spec.Name + " (UTF-8) with all privileges for " + spec.Name + " only",
			Do:   func() error { return e.CreateDatabase(ctx, spec.Name, spec.Name) },
			Undo: func() error { return e.DropDatabase(ctx, spec.Name) },
		},
		{
			Desc: "record ownership in " + m.recordPath(spec.Engine, spec.Name),
			Do: func() error {
				return m.save(Record{Engine: spec.Engine, Name: spec.Name, Owner: spec.Owner, CreatedAt: m.now().UTC()})
			},
			Undo: func() error { return m.forget(spec.Engine, spec.Name) },
		},
	}
	res.Steps = mutate.Descriptions(steps)
	if spec.DryRun {
		return res, nil
	}
	if err := mutate.Apply(steps); err != nil {
		return nil, err
	}
	res.Status, res.Password = "created", password
	return res, nil
}

func (m *Manager) SetPassword(spec PasswordSpec) (*Result, error) {
	e, err := m.engine(spec.Engine)
	if err != nil {
		return nil, err
	}
	if spec.Password != "" {
		if err := ValidatePassword(spec.Password); err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, err := m.load(spec.Engine, spec.Name)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, domains.NotFound(spec.Engine + " database " + spec.Name + " is not managed by mycpanel")
	}
	password := spec.Password
	if password == "" {
		if password, err = GeneratePassword(); err != nil {
			return nil, err
		}
	}
	ctx, cancel := m.ctx(m.SQLTimeout, 30*time.Second)
	defer cancel()
	if err := e.SetPassword(ctx, rec.Name, password); err != nil {
		return nil, err
	}
	return &Result{Engine: rec.Engine, Name: rec.Name, User: rec.Name, Status: "password_set", Steps: []string{"set a new password for " + rec.Name},
		Password: password, Notes: []string{"existing connections stay open; the site must be updated with the new password"}}, nil
}

// keepDumps is how many pre-delete dumps are kept per database.
const keepDumps = 3

func (m *Manager) Delete(spec DeleteSpec) (*Result, error) {
	e, err := m.engine(spec.Engine)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, err := m.load(spec.Engine, spec.Name)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, domains.NotFound(spec.Engine + " database " + spec.Name + " is not managed by mycpanel")
	}
	ctx, cancel := m.ctx(m.DumpTimeout, 30*time.Minute)
	defer cancel()

	ext := e.DumpExt()
	if ext == ".sql" {
		ext = ".sql.gz"
	}
	backup := filepath.Join(m.BackupDir, fmt.Sprintf("%s-%s-%s%s", rec.Engine, rec.Name, m.now().UTC().Format("20060102-150405"), ext))
	res := &Result{Engine: rec.Engine, Name: rec.Name, User: rec.Name, Status: "planned", Backup: backup}

	exists, err := e.DatabaseExists(ctx, rec.Name)
	if err != nil {
		return nil, err
	}
	var steps []mutate.Step
	if exists {
		steps = append(steps, mutate.Step{
			Desc: "dump " + rec.Name + " to " + backup + " (kept: newest " + fmt.Sprint(keepDumps) + ")",
			Do:   func() error { return m.dump(ctx, e, rec, backup) },
		})
	} else {
		res.Notes = append(res.Notes, rec.Name+" no longer exists on the server; nothing to back up")
	}
	// Irreversible from here (the dump is the way back), so these run last;
	// both are IF EXISTS, so a retry after a partial failure completes.
	steps = append(steps,
		mutate.Step{
			Desc: "drop database " + rec.Name + " (disconnects open sessions)",
			Do:   func() error { return e.DropDatabase(ctx, rec.Name) },
		},
		mutate.Step{
			Desc: "drop login " + rec.Name,
			Do:   func() error { return e.DropUser(ctx, rec.Name) },
		},
		mutate.Step{
			Desc: "forget ownership record",
			Do:   func() error { return m.forget(rec.Engine, rec.Name) },
		},
	)
	res.Steps = mutate.Descriptions(steps)
	if spec.DryRun {
		return res, nil
	}
	if err := mutate.Apply(steps); err != nil {
		return nil, err
	}
	res.Status = "deleted"
	if !exists {
		res.Backup = ""
	}
	return res, nil
}

// dump writes the backup atomically (a failed dump never leaves a file that
// looks complete) and prunes older dumps of the same database.
func (m *Manager) dump(ctx context.Context, e Engine, rec *Record, path string) error {
	if err := os.MkdirAll(m.BackupDir, 0o700); err != nil {
		return err
	}
	tmp := path + ".partial"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	var w io.Writer = f
	var gz *gzip.Writer
	if strings.HasSuffix(path, ".gz") {
		gz = gzip.NewWriter(f)
		w = gz
	}
	err = e.Dump(ctx, rec.Name, w)
	if gz != nil {
		if cerr := gz.Close(); err == nil {
			err = cerr
		}
	}
	if serr := f.Sync(); err == nil {
		err = serr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return m.prune(rec)
}

func (m *Manager) prune(rec *Record) error {
	prefix := rec.Engine + "-" + rec.Name + "-"
	entries, err := os.ReadDir(m.BackupDir)
	if err != nil {
		return err
	}
	var mine []string
	for _, ent := range entries {
		n := ent.Name()
		if !strings.HasPrefix(n, prefix) || strings.HasSuffix(n, ".partial") {
			continue
		}
		ts := strings.SplitN(strings.TrimPrefix(n, prefix), ".", 2)[0]
		if len(ts) == len("20060102-150405") && strings.Count(ts, "-") == 1 {
			mine = append(mine, n)
		}
	}
	sort.Strings(mine)
	for len(mine) > keepDumps {
		if err := os.Remove(filepath.Join(m.BackupDir, mine[0])); err != nil {
			return err
		}
		mine = mine[1:]
	}
	return nil
}
