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
	"github.com/sadorect/mycpanel/agent/internal/keylock"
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

	queries keylock.Locks // statements run from the panel, per database

	mu sync.Mutex
}

type Record struct {
	Engine    string    `json:"engine"`
	Name      string    `json:"name"`
	Owner     string    `json:"owner"` // system user
	CreatedAt time.Time `json:"created_at"`
	SizeBytes *int64    `json:"size_bytes,omitempty"`
	// RemoteHosts may reach the database as the main login.
	RemoteHosts []string `json:"remote_hosts,omitempty"`
	// Logins are additional logins for this database.
	Logins []Login `json:"logins,omitempty"`
}

// Login is an additional login for one database.
type Login struct {
	Name        string    `json:"name"`
	ReadOnly    bool      `json:"read_only"`
	RemoteHosts []string  `json:"remote_hosts,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

const maxLogins = 10

func (r *Record) login(name string) *Login {
	for i := range r.Logins {
		if r.Logins[i].Name == name {
			return &r.Logins[i]
		}
	}
	return nil
}

// LoginSpec adds a login to a database.
type LoginSpec struct {
	Engine   string `json:"engine"`
	Name     string `json:"name"` // database
	Login    string `json:"login"`
	ReadOnly bool   `json:"read_only"`
	DryRun   bool   `json:"dry_run"`
}

type LoginDeleteSpec struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
	Login  string `json:"login"`
	DryRun bool   `json:"dry_run"`
}

// HostsSpec sets which addresses may reach the database as Login (the main
// login when empty), besides local connections.
type HostsSpec struct {
	Engine string   `json:"engine"`
	Name   string   `json:"name"`
	Login  string   `json:"login"`
	Hosts  []string `json:"hosts"`
	DryRun bool     `json:"dry_run"`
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
	Login    string `json:"login"` // empty: the main login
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
	login := rec.Name
	if spec.Login != "" && spec.Login != rec.Name {
		if rec.login(spec.Login) == nil {
			return nil, domains.NotFound("login " + spec.Login + " does not belong to " + rec.Name)
		}
		login = spec.Login
	}
	password := spec.Password
	if password == "" {
		if password, err = GeneratePassword(); err != nil {
			return nil, err
		}
	}
	ctx, cancel := m.ctx(m.SQLTimeout, 30*time.Second)
	defer cancel()
	if err := e.SetPassword(ctx, login, password); err != nil {
		return nil, err
	}
	return &Result{Engine: rec.Engine, Name: rec.Name, User: login, Status: "password_set", Steps: []string{"set a new password for " + login},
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
	)
	for _, l := range rec.Logins {
		l := l
		steps = append(steps, mutate.Step{
			Desc: "drop extra login " + l.Name,
			Do:   func() error { return e.DropLogin(ctx, rec.Name, l.Name) },
		})
	}
	steps = append(steps,
		mutate.Step{
			Desc: "drop login " + rec.Name,
			Do:   func() error { return e.DropUser(ctx, rec.Name) },
		},
		mutate.Step{
			Desc: "forget ownership record",
			Do:   func() error { return m.forget(rec.Engine, rec.Name) },
		},
	)
	if hasRemote(*rec) {
		steps = append(steps, mutate.Step{
			Desc: "remove its remote access rules",
			Do:   func() error { return m.syncHBA(ctx, e, rec.Engine) },
		})
	}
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
	if err := writeDump(ctx, e, rec.Name, path); err != nil {
		return err
	}
	return m.prune(rec)
}

// writeDump dumps database name to path (gzip if it ends in .gz), atomically.
func writeDump(ctx context.Context, e Engine, name, path string) error {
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
	err = e.Dump(ctx, name, w)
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
	return os.Rename(tmp, path)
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

func hasRemote(r Record) bool {
	if len(r.RemoteHosts) > 0 {
		return true
	}
	for _, l := range r.Logins {
		if len(l.RemoteHosts) > 0 {
			return true
		}
	}
	return false
}

// syncHBA rewrites the engine's remote-access file from every record.
func (m *Manager) syncHBA(ctx context.Context, e Engine, kind string) error {
	h, ok := e.(hbaSyncer)
	if !ok {
		return nil
	}
	recs, err := m.List()
	if err != nil {
		return err
	}
	var rules []HBARule
	for _, r := range recs {
		if r.Engine != kind {
			continue
		}
		for _, host := range r.RemoteHosts {
			rules = append(rules, HBARule{DB: r.Name, Login: r.Name, CIDR: pgCIDR(host)})
		}
		for _, l := range r.Logins {
			for _, host := range l.RemoteHosts {
				rules = append(rules, HBARule{DB: r.Name, Login: l.Name, CIDR: pgCIDR(host)})
			}
		}
	}
	return h.SyncHBA(ctx, rules)
}

func (m *Manager) loadOwned(engine, name string) (*Record, error) {
	rec, err := m.load(engine, name)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, domains.NotFound(engine + " database " + name + " is not managed by mycpanel")
	}
	return rec, nil
}

// CreateLogin adds a login (full or read-only) to a database; its password
// is returned once.
func (m *Manager) CreateLogin(spec LoginSpec) (*Result, error) {
	e, err := m.engine(spec.Engine)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, err := m.loadOwned(spec.Engine, spec.Name)
	if err != nil {
		return nil, err
	}
	if err := ValidateName(rec.Owner, spec.Login); err != nil {
		return nil, domains.Invalid(strings.Replace(err.Error(), "database name", "login name", 1))
	}
	res := &Result{Engine: rec.Engine, Name: rec.Name, User: spec.Login, Status: "planned"}
	if l := rec.login(spec.Login); l != nil {
		if l.ReadOnly != spec.ReadOnly {
			return nil, domains.Conflict(spec.Login + " already exists with different access; delete it first")
		}
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	if spec.Login == rec.Name {
		return nil, domains.Conflict(spec.Login + " is the database's main login")
	}
	if len(rec.Logins) >= maxLogins {
		return nil, domains.Invalid(fmt.Sprintf("at most %d extra logins per database", maxLogins))
	}
	ctx, cancel := m.ctx(m.SQLTimeout, 30*time.Second)
	defer cancel()
	if ok, err := e.UserExists(ctx, spec.Login); err != nil {
		return nil, err
	} else if ok {
		return nil, domains.Conflict("a database login named " + spec.Login + " already exists")
	}
	if ok, err := e.DatabaseExists(ctx, spec.Login); err != nil {
		return nil, err
	} else if ok {
		// PostgreSQL logins and databases share the name space of our records
		return nil, domains.Conflict(spec.Login + " is the name of a database; pick another login name")
	}
	if other, _ := m.load(spec.Engine, spec.Login); other != nil {
		return nil, domains.Conflict(spec.Login + " is reserved for a database of the same name")
	}
	access := "all privileges"
	if spec.ReadOnly {
		access = "read-only (SELECT)"
	}
	var password string
	if !spec.DryRun {
		if password, err = GeneratePassword(); err != nil {
			return nil, err
		}
	}
	updated := *rec
	updated.Logins = append(append([]Login{}, rec.Logins...), Login{Name: spec.Login, ReadOnly: spec.ReadOnly, CreatedAt: m.now().UTC()})
	steps := []mutate.Step{
		{
			Desc: fmt.Sprintf("create login %s with %s on %s (local connections only, at most %d at once)", spec.Login, access, rec.Name, m.MaxConnections),
			Do: func() error {
				return e.CreateLogin(ctx, rec.Name, spec.Login, password, spec.ReadOnly, m.MaxConnections)
			},
			Undo: func() error { return e.DropLogin(ctx, rec.Name, spec.Login) },
		},
		{
			Desc: "record the login",
			Do:   func() error { return m.save(updated) },
			Undo: func() error { return m.save(*rec) },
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

// DeleteLogin removes an extra login; anything it created is handed to the
// database's main login.
func (m *Manager) DeleteLogin(spec LoginDeleteSpec) (*Result, error) {
	e, err := m.engine(spec.Engine)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, err := m.loadOwned(spec.Engine, spec.Name)
	if err != nil {
		return nil, err
	}
	l := rec.login(spec.Login)
	if l == nil {
		return nil, domains.NotFound("login " + spec.Login + " does not belong to " + rec.Name)
	}
	updated := *rec
	updated.Logins = nil
	for _, x := range rec.Logins {
		if x.Name != spec.Login {
			updated.Logins = append(updated.Logins, x)
		}
	}
	ctx, cancel := m.ctx(m.SQLTimeout, 30*time.Second)
	defer cancel()
	steps := []mutate.Step{
		{
			Desc: "forget login " + spec.Login,
			Do:   func() error { return m.save(updated) },
			Undo: func() error { return m.save(*rec) },
		},
	}
	if len(l.RemoteHosts) > 0 {
		steps = append(steps, mutate.Step{
			Desc: "remove its remote access rules",
			Do:   func() error { return m.syncHBA(ctx, e, rec.Engine) },
			Undo: func() error { return m.syncHBA(ctx, e, rec.Engine) },
		})
	}
	steps = append(steps, mutate.Step{
		// last: the only irreversible step; DropLogin is safe to repeat
		Desc: "drop login " + spec.Login + " (objects it created go to " + rec.Name + ")",
		Do:   func() error { return e.DropLogin(ctx, rec.Name, spec.Login) },
	})
	res := &Result{Engine: rec.Engine, Name: rec.Name, User: spec.Login, Status: "planned", Steps: mutate.Descriptions(steps)}
	if spec.DryRun {
		return res, nil
	}
	if err := mutate.Apply(steps); err != nil {
		return nil, err
	}
	res.Status = "deleted"
	return res, nil
}

// SetHosts sets the remote addresses allowed for a login. On MySQL every
// address is a separate account that needs the password, so a new one is
// generated and returned once; PostgreSQL keeps the password.
func (m *Manager) SetHosts(spec HostsSpec) (*Result, error) {
	e, err := m.engine(spec.Engine)
	if err != nil {
		return nil, err
	}
	hosts, err := NormalizeHosts(spec.Hosts)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, err := m.loadOwned(spec.Engine, spec.Name)
	if err != nil {
		return nil, err
	}
	login, readOnly, current := rec.Name, false, rec.RemoteHosts
	updated := *rec
	updated.Logins = append([]Login{}, rec.Logins...)
	if spec.Login != "" && spec.Login != rec.Name {
		l := rec.login(spec.Login)
		if l == nil {
			return nil, domains.NotFound("login " + spec.Login + " does not belong to " + rec.Name)
		}
		login, readOnly, current = l.Name, l.ReadOnly, l.RemoteHosts
		for i := range updated.Logins {
			if updated.Logins[i].Name == login {
				updated.Logins[i].RemoteHosts = hosts
			}
		}
	} else {
		updated.RemoteHosts = hosts
	}
	res := &Result{Engine: rec.Engine, Name: rec.Name, User: login, Status: "planned"}
	if strings.Join(current, ",") == strings.Join(hosts, ",") {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	ctx, cancel := m.ctx(m.SQLTimeout, 30*time.Second)
	defer cancel()
	if local, desc := e.Listening(ctx); local && len(hosts) > 0 {
		res.Notes = append(res.Notes, "the "+rec.Engine+" server accepts local connections only ("+desc+"): remote clients cannot connect until an administrator changes that (and restarts it)")
	}
	if len(hosts) > 0 {
		res.Notes = append(res.Notes, "also allow these addresses through the server's firewall to the database port")
	}
	desc := "allow " + login + " from " + strings.Join(hosts, ", ")
	if len(hosts) == 0 {
		desc = "remove remote access for " + login + " (local connections only)"
	}
	var password string
	if e.RemoteNeedsPassword() {
		desc += "; sets a new password for " + login + " (shown once)"
		if !spec.DryRun {
			if password, err = GeneratePassword(); err != nil {
				return nil, err
			}
		}
	}
	steps := []mutate.Step{
		{
			Desc: "record the allowed addresses",
			Do:   func() error { return m.save(updated) },
			Undo: func() error { return m.save(*rec) },
		},
		{
			Desc: desc,
			Do: func() error {
				if err := e.SetRemote(ctx, rec.Name, login, readOnly, password, hosts, m.MaxConnections); err != nil {
					return err
				}
				return m.syncHBA(ctx, e, rec.Engine)
			},
			Undo: func() error { return m.syncHBA(ctx, e, rec.Engine) },
		},
	}
	res.Steps = mutate.Descriptions(steps)
	if spec.DryRun {
		return res, nil
	}
	if err := mutate.Apply(steps); err != nil {
		return nil, err
	}
	res.Status, res.Password = "updated", password
	return res, nil
}
