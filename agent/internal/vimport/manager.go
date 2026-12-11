package vimport

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/certs"
	"github.com/sadorect/mycpanel/agent/internal/cron"
	"github.com/sadorect/mycpanel/agent/internal/databases"
	"github.com/sadorect/mycpanel/agent/internal/domains"
)

type Sites interface {
	Create(domains.CreateSpec) (*domains.Result, error)
	Delete(domains.DeleteSpec) (*domains.Result, error)
	Get(string) (*domains.Record, error)
	SiteDir(domains.Record) string
	SetHTTPS(domains.HTTPSSpec) (*domains.Result, error)
	SetAliases(domains.AliasSpec) (*domains.Result, error)
}

type DBs interface {
	Create(databases.CreateSpec) (*databases.Result, error)
	Delete(databases.DeleteSpec) (*databases.Result, error)
	ImportDump(ctx context.Context, engine, name, owner string, r io.Reader) (*databases.ImportResult, error)
}

type Cron interface {
	List(user string) ([]cron.Job, error)
	Set(cron.SetSpec) (*cron.Result, error)
}

type Manager struct {
	Dir      string // /var/lib/mycpanel/imports: one folder per import
	Incoming string // where admins may copy backups (scp) to import them
	Sites    Sites
	DBs      DBs   // nil without --databases
	Cron     Cron  // nil without --cron
	Mail     Mail  // nil without --mail
	Zones    Zones // nil without --dns
	// UserTaken: the name is a system user or a mycpanel account.
	UserTaken func(string) bool
	DBTaken   func(engine, name string) bool
	// PHP is the version new PHP sites get ("" = none installed).
	PHP func() string
	// HTTPS: certificates can be installed (nil or false: HTTPS is off).
	HTTPS  func() bool
	AsUser func(user string, argv []string) []string
	Now    func() time.Time

	mu      sync.Mutex
	running sync.Mutex
}

type Meta struct {
	ID       string    `json:"id"`
	File     string    `json:"file"`
	Size     int64     `json:"size"`
	Created  time.Time `json:"created"`
	Status   string    `json:"status"` // uploaded, analyzed, applying, applied, rolled_back, rollback_failed
	Error    string    `json:"error,omitempty"`
	Analysis *Analysis `json:"analysis,omitempty"`
	Result   *Result   `json:"result,omitempty"`
	Journal  []Action  `json:"journal,omitempty"`
}

// Action is one journaled change, enough to undo it.
type Action struct {
	Kind        string     `json:"kind"` // site, database, cron
	Domain      string     `json:"domain,omitempty"`
	User        string     `json:"user,omitempty"`
	CreatedUser bool       `json:"created_user,omitempty"`
	Engine      string     `json:"engine,omitempty"`
	Name        string     `json:"name,omitempty"`
	PrevJobs    []cron.Job `json:"prev_jobs,omitempty"`
	At          time.Time  `json:"at"`
	Undone      bool       `json:"undone,omitempty"`
}

var idRe = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9a-f]{6}$`)

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) dir(id string) (string, error) {
	if !idRe.MatchString(id) {
		return "", domains.Invalid("bad import id")
	}
	d := filepath.Join(m.Dir, id)
	if _, err := os.Stat(d); err != nil {
		return "", domains.NotFound("no import " + id)
	}
	return d, nil
}

func (m *Manager) load(id string) (*Meta, error) {
	d, err := m.dir(id)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(d, "meta.json"))
	if err != nil {
		return nil, err
	}
	var meta Meta
	return &meta, json.Unmarshal(b, &meta)
}

func (m *Manager) save(meta *Meta) error {
	b, _ := json.MarshalIndent(meta, "", "  ")
	p := filepath.Join(m.Dir, meta.ID, "meta.json")
	if err := os.WriteFile(p+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

func (m *Manager) newID() string {
	b := make([]byte, 3)
	rand.Read(b)
	return m.now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b)
}

var fileNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,200}$`)

// Upload stores a backup streamed from the panel.
func (m *Manager) Upload(name string, r io.Reader) (*Meta, error) {
	if !fileNameRe.MatchString(name) {
		return nil, domains.Invalid("file name must be letters, digits, dots, dashes and underscores")
	}
	meta := &Meta{ID: m.newID(), File: name, Created: m.now().UTC(), Status: "uploaded"}
	d := filepath.Join(m.Dir, meta.ID)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(d, "source"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	n, err := io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.RemoveAll(d)
		return nil, fmt.Errorf("storing the upload: %w", err)
	}
	meta.Size = n
	return meta, m.save(meta)
}

type IncomingFile struct {
	Name     string    `json:"name"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

// ListIncoming lists the backups copied to the incoming folder.
func (m *Manager) ListIncoming() ([]IncomingFile, error) {
	out := []IncomingFile{}
	ents, err := os.ReadDir(m.Incoming)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		fi, err := e.Info()
		if err != nil || !fi.Mode().IsRegular() || !fileNameRe.MatchString(e.Name()) {
			continue
		}
		out = append(out, IncomingFile{Name: e.Name(), Size: fi.Size(), Modified: fi.ModTime().UTC()})
	}
	return out, nil
}

// Adopt moves a backup from the incoming folder into a new import.
func (m *Manager) Adopt(name string) (*Meta, error) {
	if !fileNameRe.MatchString(name) {
		return nil, domains.Invalid("bad file name")
	}
	src := filepath.Join(m.Incoming, name)
	fi, err := os.Lstat(src)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, domains.NotFound(name + " is not in " + m.Incoming)
	}
	meta := &Meta{ID: m.newID(), File: name, Size: fi.Size(), Created: m.now().UTC(), Status: "uploaded"}
	d := filepath.Join(m.Dir, meta.ID)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return nil, err
	}
	if err := os.Rename(src, filepath.Join(d, "source")); err != nil {
		os.RemoveAll(d)
		return nil, fmt.Errorf("moving %s (keep the incoming folder on the same filesystem as %s): %w", name, m.Dir, err)
	}
	os.Chmod(filepath.Join(d, "source"), 0o600)
	return meta, m.save(meta)
}

func (m *Manager) List() ([]Meta, error) {
	out := []Meta{}
	ents, _ := os.ReadDir(m.Dir)
	for _, e := range ents {
		if !idRe.MatchString(e.Name()) {
			continue
		}
		meta, err := m.load(e.Name())
		if err != nil {
			continue
		}
		meta.Analysis, meta.Journal = nil, nil
		out = append(out, *meta)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

func (m *Manager) Get(id string) (*Meta, error) { return m.load(id) }

func (m *Manager) lock() (func(), error) {
	if !m.running.TryLock() {
		return nil, domains.Conflict("another import is being analyzed, applied or rolled back; try again when it is done")
	}
	return m.running.Unlock, nil
}

// Analyze reads the backup and stores the proposed plan.
func (m *Manager) Analyze(ctx context.Context, id string) (*Meta, error) {
	unlock, err := m.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	meta, err := m.load(id)
	if err != nil {
		return nil, err
	}
	if meta.Status != "uploaded" && meta.Status != "analyzed" && meta.Status != "rolled_back" {
		return nil, domains.Conflict("import " + id + " is " + meta.Status + "; analyze it again only before it is applied or after it was rolled back")
	}
	existing := func(d string) bool { _, err := m.Sites.Get(d); return err == nil }
	dbTaken := func(e, n string) bool { return m.DBTaken != nil && m.DBTaken(e, n) }
	a, err := Analyze(ctx, filepath.Join(m.Dir, id, "source"), existing, m.UserTaken, dbTaken)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || ctx.Err() != nil {
			return nil, err
		}
		// what is wrong is the file: not a backup, damaged, encrypted
		return nil, domains.Invalid(err.Error())
	}
	a.ID, a.File, a.Size = id, meta.File, meta.Size
	if m.DBs == nil {
		for _, d := range a.Domains {
			if len(d.Databases) > 0 {
				a.Notes = append(a.Notes, "databases are in the backup but database management is off on this agent (--databases): they are not imported")
				break
			}
		}
	}
	if m.Cron == nil {
		a.Notes = append(a.Notes, "cron management is off on this agent (--cron): cron jobs are not imported")
	}
	meta.Analysis, meta.Status, meta.Error = a, "analyzed", ""
	return meta, m.save(meta)
}

// ApplySpec is the admin's decisions on the plan.
type ApplySpec struct {
	ID       string          `json:"id"`
	Accounts []AccountChoice `json:"accounts"`
	Domains  []DomainChoice  `json:"domains"`
	DryRun   bool            `json:"dry_run"`
}

type AccountChoice struct {
	VirtualminUser string `json:"virtualmin_user"`
	User           string `json:"user"`
}

type DomainChoice struct {
	Domain string  `json:"domain"`
	Import bool    `json:"import"`
	PHP    *string `json:"php,omitempty"` // nil: newest if the site had PHP
	WebDir *string `json:"web_dir,omitempty"`
	// Cert: install the site's existing certificate (nil: if browsers trust it).
	Cert *bool `json:"cert,omitempty"`
	// Aliases: serve the site's other names (nil: yes).
	Aliases *bool `json:"aliases,omitempty"`
	// Mail: its mailboxes, their mail and forwarders; DNS: host its zone
	// here (nil: yes, when the backup has them and the feature is on).
	Mail *bool `json:"mail,omitempty"`
	DNS  *bool `json:"dns,omitempty"`
}

type SiteResult struct {
	Domain string `json:"domain"`
	User   string `json:"user"`
	PHP    string `json:"php"`
	WebDir string `json:"web_dir"`
	// Cert is the existing certificate when it was installed.
	Cert *CertResult `json:"cert,omitempty"`
	// Aliases it serves.
	Aliases []string `json:"aliases,omitempty"`
}

type CertResult struct {
	Names    []string  `json:"names"`
	NotAfter time.Time `json:"not_after"`
	Issuer   string    `json:"issuer"`
}

type DBResult struct {
	Engine  string `json:"engine"`
	Name    string `json:"name"`
	Owner   string `json:"owner"`
	Domain  string `json:"domain"`
	Source  string `json:"source"`
	Dropped int    `json:"dropped_statements,omitempty"`
}

type Result struct {
	Status    string       `json:"status"`
	Steps     []string     `json:"steps"`
	Sites     []SiteResult `json:"sites"`
	Databases []DBResult   `json:"databases"`
	Files     int          `json:"files"`
	Rewritten []string     `json:"rewritten,omitempty"`
	CronJobs  int          `json:"cron_jobs"`
	Mailboxes int          `json:"mailboxes"`
	Messages  int          `json:"messages"`
	Zones     []string     `json:"zones,omitempty"`
	Skipped   []string     `json:"skipped,omitempty"`
	Notes     []string     `json:"notes,omitempty"`
}

// plan is the resolved apply: accounts in order with their domains.
type plannedSite struct {
	d       Domain
	user    string
	php     string
	webDir  string
	dbs     []Database
	cert    bool // install the existing certificate
	aliases []string
	mail    bool // its mailboxes and forwarders
	dns     bool // its zone
}

func (m *Manager) resolve(a *Analysis, spec ApplySpec) ([]plannedSite, error) {
	users := map[string]string{}
	for _, c := range spec.Accounts {
		users[c.VirtualminUser] = c.User
	}
	choices := map[string]DomainChoice{}
	for _, c := range spec.Domains {
		choices[c.Domain] = c
	}
	doms := map[string]Domain{}
	for _, d := range a.Domains {
		doms[d.Domain] = d
	}
	var out []plannedSite
	seenUser := map[string]string{}
	for _, acc := range a.Accounts {
		user := acc.User
		if u, ok := users[acc.VirtualminUser]; ok && u != "" {
			user = u
		}
		if err := domains.ValidateUser(user); err != nil {
			return nil, err
		}
		if other, dup := seenUser[user]; dup && other != acc.VirtualminUser {
			return nil, domains.Invalid("two accounts cannot both become " + user)
		}
		seenUser[user] = acc.VirtualminUser
		included := false
		for _, name := range acc.Domains {
			d := doms[name]
			c, ok := choices[name]
			if ok && !c.Import || !ok && !d.Import || d.Exists || d.Kind == "alias" {
				continue
			}
			ps := plannedSite{d: d, user: user}
			if d.PHP {
				ps.php = m.PHP()
			}
			if c.PHP != nil {
				ps.php = *c.PHP
			}
			ps.webDir = d.WebDir
			if c.WebDir != nil {
				ps.webDir = *c.WebDir
			}
			if err := domains.ValidateWebDir(ps.webDir); err != nil {
				return nil, err
			}
			if !ok || c.Aliases == nil || *c.Aliases {
				for _, al := range d.Aliases {
					if _, err := m.Sites.Get(al); err != nil { // not a site here
						ps.aliases = append(ps.aliases, al)
					}
				}
			}
			if c := d.Cert; c != nil && c.Installable {
				ps.cert = c.Trusted
				if ch, ok := choices[name]; ok && ch.Cert != nil {
					ps.cert = *ch.Cert
				}
			}
			ps.mail = m.Mail != nil && len(d.Mailboxes)+d.Forwarders > 0
			if c.Mail != nil {
				ps.mail = ps.mail && *c.Mail
			}
			ps.dns = m.Zones != nil && d.ZoneRecords > 0
			if c.DNS != nil {
				ps.dns = ps.dns && *c.DNS
			}
			for _, db := range d.Databases {
				if user != acc.User {
					db.Name = ProposeDB(user, d.VirtualminUser, db.Source, func(n string) bool { return m.DBTaken != nil && m.DBTaken(db.Engine, n) })
				}
				ps.dbs = append(ps.dbs, db)
			}
			out = append(out, ps)
			included = true
		}
		if included && m.UserTaken(user) {
			return nil, domains.Conflict("system user " + user + " already exists: an import always creates new accounts; choose another name")
		}
	}
	if len(out) == 0 {
		return nil, domains.Invalid("nothing selected to import")
	}
	return out, nil
}

func describe(p []plannedSite, dbsOn, cronOn, httpsOn bool) []string {
	var steps []string
	created := map[string]bool{}
	for _, s := range p {
		php := "static"
		if s.php != "" {
			php = "PHP " + s.php
		}
		acct := "in the account " + s.user
		if !created[s.user] {
			acct = "with the new account " + s.user
			created[s.user] = true
		}
		web := ""
		if s.webDir != "" {
			web = ", web directory public_html/" + s.webDir
		}
		steps = append(steps, fmt.Sprintf("create the site %s %s (%s%s)", s.d.Domain, acct, php, web))
		for _, db := range s.dbs {
			if dbsOn {
				steps = append(steps, fmt.Sprintf("create the %s database %s and load %s (%d bytes) into it", db.Engine, db.Name, db.Source, db.Size))
			}
		}
		if s.d.unit != "" || s.d.Files > 0 {
			steps = append(steps, fmt.Sprintf("copy %s's files (%d files) as %s, pointing wp-config.php/.env at the new databases", s.d.Domain, s.d.Files, s.user))
		}
		if len(s.aliases) > 0 {
			steps = append(steps, fmt.Sprintf("serve %s as aliases of %s", strings.Join(s.aliases, ", "), s.d.Domain))
		}
		if s.cert {
			c := s.d.Cert
			if httpsOn {
				steps = append(steps, fmt.Sprintf("install the existing certificate for %s (%s, expires %s) and switch %s to HTTPS", strings.Join(c.Names, ", "), c.Issuer, c.NotAfter.UTC().Format("2006-01-02"), s.d.Domain))
			} else {
				steps = append(steps, fmt.Sprintf("not install the existing certificate of %s: HTTPS is not configured on this server (agent without --acme-email)", s.d.Domain))
			}
		}
		if s.mail {
			steps = append(steps, fmt.Sprintf("set up mail for %s: %d mailbox(es) with their mail and passwords, %d forwarder(s)", s.d.Domain, len(s.d.Mailboxes), s.d.Forwarders))
		}
		if s.dns {
			steps = append(steps, fmt.Sprintf("host the DNS zone of %s with its %d record(s) (addresses of the old server pointed here)", s.d.Domain, s.d.ZoneRecords))
		}
		if cronOn && len(s.d.Cron) > 0 {
			steps = append(steps, fmt.Sprintf("add %d cron job(s) for %s, disabled until you enable them", len(s.d.Cron), s.user))
		}
	}
	return steps
}

// Apply carries out the plan; on failure everything done is undone.
func (m *Manager) Apply(ctx context.Context, spec ApplySpec) (*Result, error) {
	unlock, err := m.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	meta, err := m.load(spec.ID)
	if err != nil {
		return nil, err
	}
	if meta.Analysis == nil || meta.Status != "analyzed" {
		return nil, domains.Conflict("import " + spec.ID + " is " + meta.Status + "; it must be analyzed (and not applied yet)")
	}
	// rules and units are not exported; analyze again to restore them
	a, err := m.reanalyze(ctx, meta)
	if err != nil {
		return nil, err
	}
	plan, err := m.resolve(a, spec)
	if err != nil {
		return nil, err
	}
	res := &Result{Status: "planned", Steps: describe(plan, m.DBs != nil, m.Cron != nil, m.httpsOn()), Sites: []SiteResult{}, Databases: []DBResult{}}
	if spec.DryRun {
		return res, nil
	}
	meta.Status, meta.Journal, meta.Error = "applying", nil, ""
	m.save(meta)
	journal := func(act Action) {
		act.At = m.now().UTC()
		meta.Journal = append(meta.Journal, act)
		m.save(meta)
	}
	fail := func(err error) (*Result, error) {
		undoErr := m.undo(meta)
		// undone: ready to be applied again (with other choices)
		meta.Status, meta.Error = "analyzed", err.Error()
		if undoErr != nil {
			meta.Status, meta.Error = "rollback_failed", err.Error()+"; undoing it also failed: "+undoErr.Error()
		}
		m.save(meta)
		os.RemoveAll(filepath.Join(m.Dir, meta.ID, "staging"))
		if undoErr != nil {
			return nil, fmt.Errorf("%v (and undoing what was done failed: %v; see the import's journal)", err, undoErr)
		}
		return nil, fmt.Errorf("%v (everything done was undone)", err)
	}

	// 1. stage the dumps (they may come in any order)
	staging := filepath.Join(m.Dir, meta.ID, "staging")
	if m.DBs != nil {
		want := map[string]bool{}
		for _, p := range plan {
			for _, db := range p.dbs {
				want[db.file] = true
			}
		}
		if len(want) > 0 {
			if err := os.MkdirAll(staging, 0o700); err != nil {
				return fail(err)
			}
			err := walk(ctx, filepath.Join(m.Dir, meta.ID, "source"), func(unit string, e *entry) error {
				if unit != unitFeature || !want[e.name] || e.r == nil {
					return nil
				}
				f, err := os.OpenFile(filepath.Join(staging, e.name), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
				if err != nil {
					return err
				}
				_, err = io.Copy(f, e.r)
				if cerr := f.Close(); err == nil {
					err = cerr
				}
				return err
			})
			if err != nil {
				return fail(fmt.Errorf("reading the database dumps: %w", err))
			}
		}
	}
	defer os.RemoveAll(staging)

	// 2. sites, 3. databases
	creds := map[string]Cred{}
	siteDirs := map[string]string{} // domain -> site dir
	for _, p := range plan {
		if _, err := m.Sites.Create(domains.CreateSpec{Domain: p.d.Domain, User: p.user, PHP: p.php, WebDir: p.webDir}); err != nil {
			return fail(fmt.Errorf("creating %s: %w", p.d.Domain, err))
		}
		rec, err := m.Sites.Get(p.d.Domain)
		if err != nil {
			return fail(err)
		}
		journal(Action{Kind: "site", Domain: p.d.Domain, User: p.user, CreatedUser: rec.CreatedUser})
		res.Sites = append(res.Sites, SiteResult{Domain: p.d.Domain, User: p.user, PHP: p.php, WebDir: p.webDir})
		siteDirs[p.d.Domain] = m.Sites.SiteDir(*rec)
		if p.d.Files > 0 || p.d.unit != "" {
			// the placeholder page would shadow the imported index
			pub := filepath.Join(siteDirs[p.d.Domain], "public_html")
			for _, n := range []string{"index.html", "index.php"} {
				if b, err := os.ReadFile(filepath.Join(pub, n)); err == nil && bytes.Contains(b, []byte("Hosted by mycpanel")) && len(b) < 400 {
					os.Remove(filepath.Join(pub, n))
				}
			}
		}
		if m.DBs == nil {
			continue
		}
		for _, db := range p.dbs {
			r, err := m.DBs.Create(databases.CreateSpec{Engine: db.Engine, Owner: p.user, Name: db.Name})
			if err != nil {
				return fail(fmt.Errorf("creating the database %s: %w", db.Name, err))
			}
			journal(Action{Kind: "database", Domain: p.d.Domain, User: p.user, Engine: db.Engine, Name: db.Name})
			f, err := os.Open(filepath.Join(staging, db.file))
			if err != nil {
				return fail(fmt.Errorf("the dump of %s was not found in the backup", db.Source))
			}
			ir, err := m.DBs.ImportDump(ctx, db.Engine, db.Name, p.user, f)
			f.Close()
			if err != nil {
				return fail(fmt.Errorf("loading %s into %s: %w", db.Source, db.Name, err))
			}
			creds[db.Engine+":"+db.Source] = Cred{Engine: db.Engine, Name: db.Name, Login: db.Name, Password: r.Password}
			res.Databases = append(res.Databases, DBResult{Engine: db.Engine, Name: db.Name, Owner: p.user, Domain: p.d.Domain, Source: db.Source, Dropped: ir.Dropped})
		}
	}

	// 4. files, streamed per account into tar running as the account
	n, rewritten, skipped, err := m.copyFiles(ctx, meta, a, plan, siteDirs, creds)
	if err != nil {
		return fail(err)
	}
	res.Files, res.Rewritten, res.Skipped = n, rewritten, skipped

	// 4b. aliases. Like certificates, one that cannot be added (e.g. a name
	// another site took meanwhile) is a note: the site works without it.
	for _, p := range plan {
		if len(p.aliases) == 0 {
			continue
		}
		ar, err := m.Sites.SetAliases(domains.AliasSpec{Domain: p.d.Domain, Aliases: p.aliases})
		if err != nil {
			res.Notes = append(res.Notes, p.d.Domain+": the aliases "+strings.Join(p.aliases, ", ")+" were not added ("+err.Error()+"); add them on the domains page")
			continue
		}
		for _, n := range ar.Notes {
			res.Notes = append(res.Notes, p.d.Domain+": "+n)
		}
		for j := range res.Sites {
			if res.Sites[j].Domain == p.d.Domain {
				res.Sites[j].Aliases = p.aliases
			}
		}
	}

	// 4b'. mail: settings first (checked like a restore), then the Maildirs
	if err := m.applyMail(ctx, meta, a, plan, res, journal); err != nil {
		return fail(err)
	}
	// 4b''. zones; a site's zone goes with the site on rollback
	m.applyZones(plan, res)

	// 4c. existing certificates, installed like uploads. A certificate that
	// does not go in leaves a working HTTP site, so it is a note, not a
	// failure; deleting the site (rollback) removes it.
	for i, p := range plan {
		if !p.cert {
			continue
		}
		if !m.httpsOn() {
			res.Notes = append(res.Notes, p.d.Domain+": the existing certificate was not installed because HTTPS is not configured on this server")
			continue
		}
		certPEM, keyPEM := certUpload(p.d.settings)
		hr, err := m.Sites.SetHTTPS(domains.HTTPSSpec{Domain: p.d.Domain, Enable: true, Method: domains.MethodUpload, Cert: certPEM, Key: keyPEM,
			WWW: certCovers(p.d.Cert.Names, "www."+p.d.Domain)})
		if err != nil {
			res.Notes = append(res.Notes, p.d.Domain+": the existing certificate was not installed ("+err.Error()+"); enable HTTPS on the domains page")
			continue
		}
		for _, n := range hr.Notes {
			res.Notes = append(res.Notes, p.d.Domain+": "+n)
		}
		for j := range res.Sites {
			if res.Sites[j].Domain == plan[i].d.Domain {
				res.Sites[j].Cert = &CertResult{Names: p.d.Cert.Names, NotAfter: p.d.Cert.NotAfter, Issuer: p.d.Cert.Issuer}
			}
		}
	}

	// 5. cron jobs, disabled: the old server may still be running them
	if m.Cron != nil {
		byUser := map[string][]cron.Job{}
		for _, p := range plan {
			for _, j := range p.d.Cron {
				cmd := j.Command
				if p.d.home != "" {
					cmd = strings.ReplaceAll(cmd, p.d.home+"/public_html", siteDirs[p.d.Domain]+"/public_html")
				}
				byUser[p.user] = append(byUser[p.user], cron.Job{Schedule: j.Schedule, Command: cmd, TimeoutMin: 60, Enabled: false})
			}
		}
		users := make([]string, 0, len(byUser))
		for u := range byUser {
			users = append(users, u)
		}
		sort.Strings(users)
		for _, u := range users {
			prev, _ := m.Cron.List(u)
			jobs := append(append([]cron.Job{}, prev...), byUser[u]...)
			if len(jobs) > cron.MaxJobs {
				jobs = jobs[:cron.MaxJobs]
				res.Notes = append(res.Notes, "only the first "+fmt.Sprint(cron.MaxJobs)+" cron jobs of "+u+" were imported")
			}
			var kept []cron.Job
			for _, j := range jobs {
				if err := cron.ValidateSchedule(j.Schedule); err != nil || strings.ContainsAny(j.Command, "\n\r") {
					res.Skipped = append(res.Skipped, "cron job \""+j.Schedule+" "+trim(j.Command, 60)+"\" (not valid here)")
					continue
				}
				kept = append(kept, j)
			}
			if _, err := m.Cron.Set(cron.SetSpec{User: u, Jobs: kept}); err != nil {
				return fail(fmt.Errorf("adding the cron jobs of %s: %w", u, err))
			}
			journal(Action{Kind: "cron", User: u, PrevJobs: prev})
			res.CronJobs += len(kept) - len(prev)
		}
		if res.CronJobs > 0 {
			res.Notes = append(res.Notes, "cron jobs were added disabled: enable them in Cron jobs once the site runs here (after the DNS change), so they do not run on both servers")
		}
	}
	for _, p := range plan {
		res.Notes = append(res.Notes, prefixNotes(p.d)...)
	}
	res.Status = "applied"
	meta.Status, meta.Result = "applied", res
	return res, m.save(meta)
}

func (m *Manager) httpsOn() bool { return m.HTTPS != nil && m.HTTPS() }

func certCovers(names []string, host string) bool { return certs.Covers(names, host) }

func prefixNotes(d Domain) []string {
	var out []string
	for _, n := range d.Notes {
		out = append(out, d.Domain+": "+n)
	}
	return out
}

func trim(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// reanalyze rebuilds the private parts of the plan (homes, rules) the
// stored JSON does not hold, from the stored analysis's own inputs.
func (m *Manager) reanalyze(ctx context.Context, meta *Meta) (*Analysis, error) {
	existing := func(d string) bool { _, err := m.Sites.Get(d); return err == nil }
	dbTaken := func(e, n string) bool { return m.DBTaken != nil && m.DBTaken(e, n) }
	a, err := Analyze(ctx, filepath.Join(m.Dir, meta.ID, "source"), existing, m.UserTaken, dbTaken)
	if err != nil {
		return nil, err
	}
	// keep the names proposed when the admin looked at the plan
	stored := map[string]Domain{}
	for _, d := range meta.Analysis.Domains {
		stored[d.Domain] = d
	}
	for i, d := range a.Domains {
		if s, ok := stored[d.Domain]; ok && len(s.Databases) == len(d.Databases) {
			for j := range d.Databases {
				a.Domains[i].Databases[j].Name = s.Databases[j].Name
			}
		}
	}
	for i, acc := range a.Accounts {
		for _, s := range meta.Analysis.Accounts {
			if s.VirtualminUser == acc.VirtualminUser {
				a.Accounts[i].User = s.User
			}
		}
	}
	return a, nil
}

// copyFiles streams the home data into each account's sites.
func (m *Manager) copyFiles(ctx context.Context, meta *Meta, a *Analysis, plan []plannedSite, siteDirs map[string]string, creds map[string]Cred) (int, []string, []string, error) {
	users := map[string]string{} // domain -> user
	for _, p := range plan {
		users[p.d.Domain] = p.user
	}
	type sink struct {
		tw    *tar.Writer
		stdin io.WriteCloser
		cmd   *exec.Cmd
		errb  *bytes.Buffer
	}
	sinks := map[string]*sink{}
	open := func(user, domainsDir string) (*sink, error) {
		if s := sinks[user]; s != nil {
			return s, nil
		}
		argv := m.AsUser(user, []string{"tar", "--extract", "--file=-", "--directory=" + domainsDir, "--no-same-owner", "--preserve-permissions", "--delay-directory-restore"})
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		var errb bytes.Buffer
		cmd.Stderr = &errb
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		s := &sink{tw: tar.NewWriter(stdin), stdin: stdin, cmd: cmd, errb: &errb}
		sinks[user] = s
		return s, nil
	}
	closeAll := func() error {
		var first error
		for u, s := range sinks {
			if err := s.tw.Close(); err != nil && first == nil {
				first = err
			}
			s.stdin.Close()
			if err := s.cmd.Wait(); err != nil && first == nil {
				first = fmt.Errorf("unpacking the files of %s: %v: %s", u, err, trim(strings.TrimSpace(s.errb.String()), 1500))
			}
		}
		return first
	}
	rules := a.Rules
	sort.Slice(rules, func(i, j int) bool { return len(rules[i].Prefix) > len(rules[j].Prefix) })
	count := 0
	var rewritten, skipped []string
	err := walk(ctx, filepath.Join(m.Dir, meta.ID, "source"), func(unit string, e *entry) error {
		if unit == unitFeature {
			return nil
		}
		if unit == unitOwnHome {
			if a.OwnHome == "" {
				return nil
			}
			unit = unitOwnHome + a.OwnHome
		}
		var rule *Rule
		for i := range rules {
			if rules[i].Unit == unit && pathUnder(e.name, rules[i].Prefix) {
				rule = &rules[i]
				break
			}
		}
		if rule == nil {
			return nil
		}
		user, ok := users[rule.Domain]
		if !ok {
			return nil // not imported
		}
		rest := strings.TrimPrefix(strings.TrimPrefix(e.name, rule.Prefix), "/")
		if rest == "" && rule.Prefix != "" {
			return nil
		}
		top := strings.SplitN(rest, "/", 2)[0]
		if excludedTop[top] || top == "domains" || top == "" {
			return nil
		}
		target := path.Join(rule.Target, rest)
		name := rule.Domain + "/" + target
		switch e.kind {
		case 'd', 'f':
		case 'l':
			if !safeLink(target, e.link) {
				if len(skipped) < 50 {
					skipped = append(skipped, rule.Domain+": "+target+" (symbolic link pointing outside the site)")
				}
				return nil
			}
		default:
			return nil
		}
		s, err := open(user, filepath.Dir(siteDirs[rule.Domain]))
		if err != nil {
			return err
		}
		h := &tar.Header{Name: name, Mode: int64(e.mode & 0o777), ModTime: e.mtime, Format: tar.FormatPAX}
		switch e.kind {
		case 'd':
			h.Typeflag, h.Name, h.Mode = tar.TypeDir, name+"/", int64(e.mode&0o777|0o700)
			return s.tw.WriteHeader(h)
		case 'l':
			h.Typeflag, h.Linkname = tar.TypeSymlink, e.link
			return s.tw.WriteHeader(h)
		}
		base := path.Base(target)
		if (base == "wp-config.php" || base == ".env") && e.size < 1<<20 && len(creds) > 0 {
			b, err := io.ReadAll(io.LimitReader(e.r, e.size+1))
			if err != nil {
				return err
			}
			src := string(b)
			out, changed := src, false
			if base == "wp-config.php" {
				out, changed = rewriteWP(src, creds)
			} else {
				out, changed = rewriteEnv(src, creds)
			}
			if changed {
				rewritten = append(rewritten, rule.Domain+": "+target)
			}
			h.Typeflag, h.Size = tar.TypeReg, int64(len(out))
			if err := s.tw.WriteHeader(h); err != nil {
				return err
			}
			_, err = io.WriteString(s.tw, out)
			count++
			return err
		}
		h.Typeflag, h.Size = tar.TypeReg, e.size
		if err := s.tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.CopyN(s.tw, e.r, e.size); err != nil {
			return err
		}
		count++
		return nil
	})
	cerr := closeAll()
	if err == nil {
		err = cerr
	}
	if err != nil {
		return 0, nil, nil, fmt.Errorf("copying the files: %w", err)
	}
	return count, rewritten, skipped, nil
}

// safeLink: relative, and never climbing above the site directory.
func safeLink(name, link string) bool {
	if link == "" || strings.HasPrefix(link, "/") || strings.ContainsRune(link, 0) {
		return false
	}
	depth := strings.Count(name, "/")
	for _, part := range strings.Split(link, "/") {
		switch part {
		case "", ".":
		case "..":
			if depth--; depth < 0 {
				return false
			}
		default:
			depth++
		}
	}
	return true
}

// undo reverses the journal (newest first), marking what it undid.
func (m *Manager) undo(meta *Meta) error {
	var errs []string
	for i := len(meta.Journal) - 1; i >= 0; i-- {
		act := &meta.Journal[i]
		if act.Undone {
			continue
		}
		var err error
		switch act.Kind {
		case "cron":
			_, err = m.Cron.Set(cron.SetSpec{User: act.User, Jobs: act.PrevJobs})
		case "database":
			_, err = m.DBs.Delete(databases.DeleteSpec{Engine: act.Engine, Name: act.Name})
			if domains.KindOf(err) == domains.KindNotFound {
				err = nil
			}
		case "mail":
			err = m.Mail.Remove(act.Domain)
		case "site":
			removeUser := act.CreatedUser
			for j := 0; j < i; j++ {
				if meta.Journal[j].Kind == "site" && meta.Journal[j].User == act.User && !meta.Journal[j].Undone {
					removeUser = false // an earlier site of the account remains for now
				}
			}
			_, err = m.Sites.Delete(domains.DeleteSpec{Domain: act.Domain, RemoveUser: removeUser})
			if domains.KindOf(err) == domains.KindNotFound {
				err = nil
			}
		}
		if err != nil {
			errs = append(errs, act.Kind+" "+act.Domain+act.Name+act.User+": "+err.Error())
			continue
		}
		act.Undone = true
		m.save(meta)
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// Rollback undoes an applied import: its sites (with their files),
// databases and cron jobs go.
func (m *Manager) Rollback(id string) (*Meta, error) {
	unlock, err := m.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	meta, err := m.load(id)
	if err != nil {
		return nil, err
	}
	if meta.Status != "applied" && meta.Status != "rollback_failed" {
		return nil, domains.Conflict("only an applied import can be rolled back (this one is " + meta.Status + ")")
	}
	if err := m.undo(meta); err != nil {
		meta.Status, meta.Error = "rollback_failed", err.Error()
		m.save(meta)
		return nil, fmt.Errorf("rolling back: %v", err)
	}
	meta.Status, meta.Error = "rolled_back", ""
	return meta, m.save(meta)
}

// Delete removes an import's files (the uploaded backup). An applied
// import can no longer be rolled back afterwards.
func (m *Manager) Delete(id string) error {
	unlock, err := m.lock()
	if err != nil {
		return err
	}
	defer unlock()
	meta, err := m.load(id)
	if err != nil {
		return err
	}
	if meta.Status == "applying" {
		return domains.Conflict("import " + id + " is being applied")
	}
	return os.RemoveAll(filepath.Join(m.Dir, id))
}
