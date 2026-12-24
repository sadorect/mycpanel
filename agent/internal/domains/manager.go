// Package domains creates, updates and removes web sites: a system user, a
// document root, an optional PHP-FPM pool and a web server vhost, each change
// applied as one rollback-able plan.
package domains

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/certs"
	"github.com/sadorect/mycpanel/agent/internal/execx"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

type Manager struct {
	Web       *WebServer
	PHP       *PHP   // nil or empty: PHP sites unavailable
	HomeBase  string // normally /home
	StateDir  string // normally /var/lib/mycpanel/domains
	BackupDir string // normally /var/lib/mycpanel/backups
	// AuthDir holds the password files of protected folders (readable by
	// the web server's group AuthGID); "" disables protected folders.
	AuthDir string
	AuthGID int
	// LogrotateDir is normally /etc/logrotate.d; empty disables log rotation config.
	LogrotateDir string
	// UserInUse lists other resources (e.g. databases) still owned by a
	// system user; the account is kept while it returns anything.
	UserInUse func(user string) ([]string, error)
	// BeforeUserRemove runs just before an account is deleted (e.g. to
	// remove its crontab, which needs the account to exist).
	BeforeUserRemove func(user string) error
	// UserRemoved cleans up after an account is deleted (e.g. its SFTP keys).
	UserRemoved func(user string) error
	// UserCreated runs right after a new account is created (e.g. to give
	// it the default resource limits); undone with UserRemoved.
	UserCreated func(user string) error
	// DomainInUse lists what blocks deleting a site (e.g. its mail domain
	// with mailboxes, or its certificate serving mail).
	DomainInUse func(domain string) ([]string, error)
	// NameInUse lists what blocks removing an alias (e.g. its DNS zone).
	NameInUse func(name string) ([]string, error)
	// DomainRemoveSteps are extra steps of a site's deletion (e.g. removing
	// its DNS zone); they run before the ownership record is forgotten.
	DomainRemoveSteps func(domain string) ([]mutate.Step, error)
	// SiteSteps are extra steps of a site's update (e.g. restarting its
	// Laravel processes with the new PHP version); an error refuses it.
	SiteSteps func(old, updated Record) ([]mutate.Step, error)
	// CertInUse reports a certificate other services use (HTTPS cannot be
	// turned off while it does).
	CertInUse func(domain string) bool
	// CertsRenewed runs after renewed certificates were installed (e.g. to
	// reload Postfix and Dovecot).
	CertsRenewed func(domains []string) error
	// CertChanged runs after a site's certificate was obtained, uploaded or
	// removed (mail serves it for mail.DOMAIN).
	CertChanged func(domain string) error
	// DNSSolver publishes DNS-01 challenges (nil without DNS hosting);
	// ZoneHosted says whether a name lies in a zone hosted here.
	DNSSolver  certs.DNSSolver
	ZoneHosted func(name string) bool
	// DNSRoute, when set, says how a name's DNS-01 challenge is published
	// (a zone hosted here, a CNAME into one, a provider account) or why it
	// cannot be; it replaces the ZoneHosted check.
	DNSRoute func(name string) (string, error)
	// DelegationNote warns when a domain's public NS records do not point
	// at this server's name servers ("" = fine or cannot tell).
	DelegationNote func(domain string) string
	Users          Users
	// LogBase holds a folder of logs per site (default: /var/log/mycpanel/sites).
	LogBase string
	Run     execx.Runner
	// Certs is nil when HTTPS is not configured.
	Certs CertIssuer
	// Resolve looks up a host name (net.LookupHost if nil); used to check
	// DNS before asking the CA, which rate-limits failures.
	Resolve func(host string) ([]string, error)
	Now     func() time.Time

	mu sync.Mutex // one mutation at a time
}

// Record is the agent's proof of ownership: it only touches what records list.
type Record struct {
	Domain      string `json:"domain"`
	User        string `json:"user"`
	CreatedUser bool   `json:"created_user"`
	WebServer   string `json:"web_server"`
	DocRoot     string `json:"doc_root"`
	PHP         string `json:"php,omitempty"`
	WebDir      string `json:"web_dir,omitempty"`
	// PHPSettings: nil means the defaults.
	PHPSettings *PHPSettings `json:"php_settings,omitempty"`
	CreatedAt   time.Time    `json:"created_at"`
	HTTPS       *HTTPS       `json:"https,omitempty"`
	// Aliases are extra domains the site serves (each with its www.).
	Aliases []string `json:"aliases,omitempty"`
	// Proxies are paths served by app processes (longest first).
	Proxies []Proxy `json:"proxies,omitempty"`
	// Rules: redirects, preferred host, protected folders, error pages.
	Rules *Rules `json:"rules,omitempty"`
	// Htaccess: Apache reads the site's .htaccess files. Off unless an
	// administrator turned it on: Apache applies them as the user that
	// serves every account, so the site's owner must be trusted with all.
	Htaccess bool `json:"htaccess,omitempty"`
	// Cert is filled in for API listings only, from the installed file.
	Cert *certs.Info `json:"cert,omitempty"`
}

// HTTPS is a site's TLS state.
type HTTPS struct {
	Names []string `json:"names"`
	HSTS  bool     `json:"hsts"`
	// Method is how the certificate is obtained: "" (HTTP-01), "dns-01"
	// (through a zone hosted here) or "upload" (never renewed by us).
	Method      string     `json:"method,omitempty"`
	RenewError  string     `json:"renew_error,omitempty"`
	RenewFailed *time.Time `json:"renew_failed_at,omitempty"`
}

type CreateSpec struct {
	Domain string `json:"domain"`
	User   string `json:"user"`
	PHP    string `json:"php"`     // "" = static site, else an installed version like "8.3"
	WebDir string `json:"web_dir"` // "" = public_html, else e.g. "public" (Laravel)
	// PHPSettings: nil = defaults
	PHPSettings *PHPSettings `json:"php_settings,omitempty"`
	DryRun      bool         `json:"dry_run"`
}

// UpdateSpec is the complete desired state for the changeable settings.
type UpdateSpec struct {
	Domain string `json:"domain"`
	PHP    string `json:"php"`
	WebDir string `json:"web_dir"`
	// PHPSettings: nil keeps the current settings.
	PHPSettings *PHPSettings `json:"php_settings,omitempty"`
	DryRun      bool         `json:"dry_run"`
}

type DeleteSpec struct {
	Domain     string `json:"domain"`
	RemoveUser bool   `json:"remove_user"`
	DryRun     bool   `json:"dry_run"`
}

type Result struct {
	Domain  string   `json:"domain"`
	User    string   `json:"user,omitempty"`
	PHP     string   `json:"php,omitempty"`
	DocRoot string   `json:"doc_root,omitempty"`
	Status  string   `json:"status"` // planned | created | updated | unchanged | deleted
	Steps   []string `json:"steps"`
	Config  string   `json:"config,omitempty"`
	Pool    string   `json:"pool_config,omitempty"`
	Notes   []string `json:"notes,omitempty"`
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) home(user string) string { return filepath.Join(m.HomeBase, user) }

func (m *Manager) siteDir(domain, user string) string {
	return filepath.Join(m.home(user), "domains", domain)
}

func (m *Manager) docRoot(domain, user, webDir string) string {
	d := filepath.Join(m.siteDir(domain, user), "public_html")
	if webDir != "" {
		d = filepath.Join(d, filepath.FromSlash(webDir))
	}
	return d
}

// logDir is outside the account's home: the web server and PHP-FPM open
// these files as root, so the folder (and every folder above it) must be
// one the account cannot change.
func (m *Manager) logDir(domain, _ string) string { return filepath.Join(m.logBase(), domain) }

func (m *Manager) logBase() string {
	if m.LogBase != "" {
		return m.LogBase
	}
	return filepath.Join(filepath.Dir(m.HomeBase), "var", "log", "mycpanel", "sites")
}

// makeLogDir creates a site's log folder: root's, readable by the account's
// group. The PHP error log is written by the account's own PHP, so that
// file belongs to it.
func (m *Manager) makeLogDir(domain, user string) error {
	if err := os.MkdirAll(m.logBase(), 0o711); err != nil {
		return err
	}
	dir := m.logDir(domain, user)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := m.Users.ChownRoot(dir, user); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o750); err != nil {
		return err
	}
	file := filepath.Join(dir, "php-error.log")
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	f.Close()
	return m.Users.Chown(file, user)
}

func (m *Manager) confPaths(domain string) (conf, link string) {
	return filepath.Join(m.Web.AvailableDir, domain+".conf"), filepath.Join(m.Web.EnabledDir, domain+".conf")
}

// paths is kept for tests: home, siteDir, docRoot, logDir, conf, link.
func (m *Manager) paths(domain, user string) (string, string, string, string, string, string) {
	conf, link := m.confPaths(domain)
	return m.home(user), m.siteDir(domain, user), m.docRoot(domain, user, ""), m.logDir(domain, user), conf, link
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
		r, err := m.load(strings.TrimSuffix(e.Name(), ".json"))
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

// PHPVersions lists installed PHP-FPM versions, oldest first.
func (m *Manager) PHPVersions() []string { return m.PHP.List() }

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

// Settings returns the site's effective PHP limits.
func (r Record) Settings() PHPSettings {
	if r.PHPSettings == nil {
		return DefaultPHPSettings
	}
	return r.PHPSettings.WithDefaults()
}

func (m *Manager) render(domain, user, webDir, php string) (string, error) {
	return m.renderRecord(Record{Domain: domain, User: user, WebDir: webDir, PHP: php})
}

// renderRecord renders the vhost for a site's complete desired state.
func (m *Manager) renderRecord(r Record) (string, error) {
	v := vhost{Domain: r.Domain, DocRoot: m.docRoot(r.Domain, r.User, r.WebDir), LogDir: m.logDir(r.Domain, r.User), Htaccess: r.Htaccess}
	if r.PHP != "" {
		v.PHPSocket = m.PHP.socket(m.PHP.Versions[r.PHP], r.Domain)
		s := r.Settings()
		v.MaxBodyMB, v.TimeoutSec = s.PostMB(), s.TimeoutSec()
	}
	if m.Certs != nil {
		v.ACMEWebroot = m.Certs.WebrootDir()
		if r.HTTPS != nil {
			v.CertFile, v.KeyFile = m.Certs.Paths(r.Domain)
			v.HSTS = r.HTTPS.HSTS
		}
	}
	for _, p := range r.Proxies {
		if p.Path == "/" {
			v.RootProxy = p.Port
		} else {
			v.PathProxies = append(v.PathProxies, p)
		}
	}
	v.Rules = m.renderRules(r)
	for _, a := range r.Aliases {
		if v.CertFile != "" && !certs.Covers(r.HTTPS.Names, a) {
			v.Uncovered = append(v.Uncovered, a)
		} else {
			v.Aliases = append(v.Aliases, a)
		}
	}
	return m.Web.Render(v)
}

// validatePHP checks the version is installed and the web server can serve it.
func (m *Manager) validatePHP(version string) (PHPVersion, error) {
	v, err := m.PHP.validate(version)
	if err != nil {
		return v, err
	}
	return v, m.Web.CheckPHPSupport(m.Run)
}

// poolSteps writes (or rewrites) the site's PHP-FPM pool for r.PHP, tests
// FPM and reloads it. An existing file not written for this site is refused.
func (m *Manager) poolSteps(r Record, res *Result) ([]mutate.Step, error) {
	steps, err := m.poolFileSteps(r, res)
	if err != nil || steps == nil {
		return steps, err
	}
	v := m.PHP.Versions[r.PHP]
	unit := FPMUnit(v.Version, r.User)
	return append(steps,
		mutate.Step{
			Desc: "test " + r.User + "'s PHP " + v.Version + " FPM configuration (" + v.TestCmd[0] + " -t -y " + m.PHP.masterFile(v, r.User) + ")",
			Do:   func() error { return m.testAccountFPM(v, r.User) },
		},
		mutate.Step{
			Desc: "reload (or start) " + unit + " so the pool's socket exists",
			Do:   func() error { return m.applyAccountFPM(v, r.User) },
		},
	), nil
}

// poolFileSteps writes the files of a site's pool (template unit, the
// account's master, the pool) without testing or reloading anything.
func (m *Manager) poolFileSteps(r Record, res *Result) ([]mutate.Step, error) {
	v := m.PHP.Versions[r.PHP]
	file := m.PHP.poolFile(v, r.User, r.Domain)
	home := m.home(r.User)
	cfg, err := m.PHP.renderPool(v, r.Domain, r.User, home, m.logDir(r.Domain, r.User), r.Settings())
	if err != nil {
		return nil, err
	}
	old, readErr := os.ReadFile(file)
	if readErr == nil && !strings.HasPrefix(string(old), poolMarker) {
		return nil, conflict(file + " already exists and was not created for a mycpanel site; refusing to overwrite it")
	}
	if readErr == nil && string(old) == cfg {
		return nil, nil
	}
	res.Pool = cfg
	verb := "write"
	if readErr == nil {
		verb = "rewrite"
	}
	unit := FPMUnit(v.Version, r.User)
	steps := []mutate.Step{
		{
			Desc: "create " + home + "/tmp (private) and " + home + "/logs for PHP",
			Do: func() error {
				for d, mode := range map[string]os.FileMode{filepath.Join(home, "tmp"): 0o700, filepath.Join(home, "logs"): 0o750} {
					if fileExists(d) {
						continue
					}
					if err := os.Mkdir(d, mode); err != nil {
						return err
					}
					if err := m.Users.Chown(d, r.User); err != nil {
						return err
					}
				}
				return nil
			},
		},
	}
	steps = append(steps, m.templateSteps(v)...)
	steps = append(steps, m.masterSteps(v, r.User)...)
	steps = append(steps, mutate.Step{
		Desc: verb + " PHP " + v.Version + " FPM pool " + file + " (runs as " + r.User + "; " + describeSettings(r.Settings(), m.PHP.MaxChildren) + ")",
		Do: func() error {
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				return err
			}
			return writeAtomic(file, []byte(cfg), 0o644)
		},
		// Removing the file is not enough: FPM keeps the pool until reloaded.
		Undo: func() error {
			var err error
			if readErr == nil {
				err = writeAtomic(file, old, 0o644)
			} else {
				err = removeIfExists(file)
			}
			if err != nil {
				return err
			}
			if m.unitActive(unit) {
				if readErr != nil && !m.otherPools(v, r.User, r.Domain) {
					return m.systemctl("disable", "--now", "--", unit)
				}
				return m.systemctl("reload", "--", unit)
			}
			return nil
		},
	})
	return steps, nil
}

func describeSettings(s PHPSettings, defChildren int) string {
	children := defChildren
	if s.MaxChildren > 0 {
		children = s.MaxChildren
	}
	return fmt.Sprintf("memory %d MB, uploads %d MB, %d s, %d workers", s.MemoryMB, s.UploadMB, s.MaxExecSec, children)
}

// poolRemoveSteps removes the site's pool for version; the account's
// master stops with its last pool.
func (m *Manager) poolRemoveSteps(domain, user, version string, res *Result) ([]mutate.Step, error) {
	if version == "" {
		return nil, nil
	}
	var v PHPVersion
	ok := false
	if m.PHP != nil {
		v, ok = m.PHP.Versions[version]
	}
	if !ok {
		res.Notes = append(res.Notes, "PHP "+version+" is no longer installed; nothing to clean up for it")
		return nil, nil
	}
	file := m.PHP.poolFile(v, user, domain)
	old, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	unit := FPMUnit(v.Version, user)
	steps := []mutate.Step{{
		Desc: "remove PHP " + version + " FPM pool " + file,
		Do:   func() error { return removeIfExists(file) },
		Undo: func() error {
			if err := writeAtomic(file, old, 0o644); err != nil {
				return err
			}
			return m.applyAccountFPM(v, user)
		},
	}}
	if !m.otherPools(v, user, domain) {
		return append(steps, m.stopMasterSteps(v, user)...), nil
	}
	return append(steps, mutate.Step{
		Desc: "reload " + unit + " to stop the pool's workers",
		Do: func() error {
			if !m.unitActive(unit) {
				return nil
			}
			return m.systemctl("reload", "--", unit)
		},
	}), nil
}

// docRootSteps creates the web directory chain under public_html if missing,
// removing on undo only what it created.
func (m *Manager) docRootSteps(domain, user, webDir string) []mutate.Step {
	root := m.docRoot(domain, user, webDir)
	var created []string
	return []mutate.Step{{
		Desc: "create web directory " + root,
		Do: func() error {
			base := filepath.Join(m.siteDir(domain, user), "public_html")
			cur := base
			for _, part := range append([]string{""}, strings.Split(webDir, "/")...) {
				if part != "" {
					cur = filepath.Join(cur, part)
				}
				if fileExists(cur) {
					continue
				}
				if err := os.Mkdir(cur, 0o755); err != nil {
					return err
				}
				created = append(created, cur)
				if err := m.Users.Chown(cur, user); err != nil {
					return err
				}
			}
			return nil
		},
		Undo: func() error {
			for i := len(created) - 1; i >= 0; i-- {
				os.Remove(created[i]) // only removes if still empty
			}
			return nil
		},
	}}
}

func placeholder(domain, php string) (name, body string) {
	d := html.EscapeString(domain)
	if php == "" {
		return "index.html", "<!doctype html><title>" + d + "</title><h1>" + d + "</h1><p>Hosted by mycpanel.</p>\n"
	}
	return "index.php", "<!doctype html><title>" + d + "</title><h1>" + d + "</h1>\n<p>Hosted by mycpanel, running PHP <?= htmlspecialchars(PHP_VERSION) ?>.</p>\n"
}

// Create plans (and unless DryRun, applies) a new site.
func (m *Manager) Create(spec CreateSpec) (*Result, error) {
	if err := ValidateDomain(spec.Domain); err != nil {
		return nil, err
	}
	if err := ValidateUser(spec.User); err != nil {
		return nil, err
	}
	if err := ValidateWebDir(spec.WebDir); err != nil {
		return nil, err
	}
	if spec.PHPSettings != nil {
		if err := spec.PHPSettings.Validate(); err != nil {
			return nil, err
		}
	}
	if spec.PHP != "" {
		if _, err := m.validatePHP(spec.PHP); err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	home, siteDir := m.home(spec.User), m.siteDir(spec.Domain, spec.User)
	docRoot, logDir := m.docRoot(spec.Domain, spec.User, spec.WebDir), m.logDir(spec.Domain, spec.User)
	conf, link := m.confPaths(spec.Domain)
	res := &Result{Domain: spec.Domain, User: spec.User, PHP: spec.PHP, DocRoot: docRoot, Status: "planned"}

	existing, err := m.load(spec.Domain)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		if existing.User != spec.User {
			return nil, conflict(fmt.Sprintf("%s already exists, owned by system user %q", spec.Domain, existing.User))
		}
		if existing.PHP != spec.PHP || existing.WebDir != spec.WebDir {
			return nil, conflict(spec.Domain + " already exists with different settings; use update to change them")
		}
		res.Status = "unchanged"
		res.Steps = []string{}
		return res, nil
	}
	if owner, err := m.nameOwner(spec.Domain, spec.Domain); err != nil {
		return nil, err
	} else if owner != "" {
		return nil, conflict(spec.Domain + " is an alias of " + owner + "; remove it there first")
	}
	for _, p := range []string{conf, link} {
		if fileExists(p) {
			return nil, conflict(p + " already exists and was not created by mycpanel; refusing to overwrite it")
		}
	}
	if fileExists(siteDir) {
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
	var kept *KeptAccount
	if userExists {
		other, err := m.otherSiteOf(spec.User, spec.Domain)
		if err != nil {
			return nil, err
		}
		if other == nil {
			if kept, err = m.loadKept(spec.User); err != nil {
				return nil, err
			}
			if kept == nil {
				return nil, conflict(fmt.Sprintf("system user %q already exists and is not managed by mycpanel", spec.User))
			}
			userIsOurs = true
			res.Notes = append(res.Notes, fmt.Sprintf("reusing system user %q (kept since its last site was deleted)", spec.User))
		} else {
			userIsOurs = other.CreatedUser
			res.Notes = append(res.Notes, fmt.Sprintf("reusing system user %q (already owns %s)", spec.User, other.Domain))
		}
	}

	rec := Record{Domain: spec.Domain, User: spec.User, CreatedUser: userIsOurs, WebServer: m.Web.Kind, DocRoot: docRoot,
		PHP: spec.PHP, WebDir: spec.WebDir, PHPSettings: spec.PHPSettings, CreatedAt: m.now().UTC()}
	config, err := m.renderRecord(rec)
	if err != nil {
		return nil, err
	}
	res.Config = config

	var steps []mutate.Step
	if createUser {
		steps = append(steps, mutate.Step{
			Desc: fmt.Sprintf("create system user %s (home %s, no login shell)", spec.User, home),
			Do:   func() error { return m.Users.Create(spec.User, home) },
			Undo: func() error { return m.Users.Delete(spec.User, true) },
		})
		if m.UserCreated != nil {
			steps = append(steps, mutate.Step{
				Desc: "give " + spec.User + " the default resource limits",
				Do:   func() error { return m.UserCreated(spec.User) },
				Undo: func() error {
					if m.UserRemoved != nil {
						return m.UserRemoved(spec.User)
					}
					return nil
				},
			})
		}
	}
	if kept != nil {
		k := *kept
		steps = append(steps, mutate.Step{
			Desc: "the kept account " + spec.User + " has a site again",
			Do:   func() error { return removeIfExists(m.keptPath(spec.User)) },
			Undo: func() error {
				b, _ := json.MarshalIndent(k, "", "  ")
				return writeAtomic(m.keptPath(spec.User), b, 0o600)
			},
		})
	}
	idxName, idxBody := placeholder(spec.Domain, spec.PHP)
	steps = append(steps,
		mutate.Step{
			Desc: "allow the web server to traverse " + home,
			Do: func() error {
				fi, err := os.Stat(home)
				if err != nil {
					return err
				}
				// an SFTP-jailed home (root-owned) keeps 0751; otherwise 0711
				if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid == 0 {
					return os.Chmod(home, 0o751)
				}
				return os.Chmod(home, fi.Mode().Perm()&0o700|0o011)
			},
		},
		mutate.Step{
			Desc: "create " + docRoot + " and " + logDir + " with a placeholder " + idxName,
			Do: func() error {
				domainsDir := filepath.Join(home, "domains")
				if err := os.Mkdir(domainsDir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
					return err
				}
				if err := m.Users.Chown(domainsDir, spec.User); err != nil {
					return err
				}
				if err := os.MkdirAll(docRoot, 0o755); err != nil {
					return err
				}
				// logs of an earlier site of this name are not this owner's
				if err := os.RemoveAll(logDir); err != nil {
					return err
				}
				if err := m.makeLogDir(spec.Domain, spec.User); err != nil {
					return err
				}
				idx := filepath.Join(docRoot, idxName)
				if err := writeAtomic(idx, []byte(idxBody), 0o644); err != nil {
					return err
				}
				// chown every path from the site dir down to the docroot, plus the index
				paths := []string{idx}
				for p := docRoot; ; p = filepath.Dir(p) {
					paths = append(paths, p)
					if p == siteDir {
						break
					}
				}
				for _, p := range paths {
					if err := m.Users.Chown(p, spec.User); err != nil {
						return err
					}
				}
				return nil
			},
			// siteDir did not exist before (checked above), so this removes only what we made.
			Undo: func() error { return errors.Join(os.RemoveAll(siteDir), os.RemoveAll(logDir)) },
		},
	)
	if spec.PHP != "" {
		ps, err := m.poolSteps(rec, res)
		if err != nil {
			return nil, err
		}
		steps = append(steps, ps...)
	}
	lr, err := m.logrotateSteps(spec.User)
	if err != nil {
		return nil, err
	}
	steps = append(steps, lr...)
	steps = append(steps, m.vhostSteps(spec.Domain, config, res)...)
	steps = append(steps, mutate.Step{
		Desc: "record ownership in " + m.recordPath(spec.Domain),
		Do:   func() error { return m.saveRecord(rec) },
		Undo: func() error { return removeIfExists(m.recordPath(spec.Domain)) },
	})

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

// vhostSteps writes and enables a new vhost, tests it and reloads.
func (m *Manager) vhostSteps(domain, config string, res *Result) []mutate.Step {
	conf, link := m.confPaths(domain)
	return []mutate.Step{
		{
			Desc: "write " + m.Web.Kind + " config " + conf,
			Do:   func() error { return writeAtomic(conf, []byte(config), 0o644) },
			Undo: func() error { return removeIfExists(conf) },
		},
		{
			Desc: "enable site: link " + link,
			Do:   func() error { return os.Symlink(conf, link) },
			Undo: func() error { return removeIfExists(link) },
		},
		m.webTestStep(),
		m.webReloadStep(res),
	}
}

func (m *Manager) webTestStep() mutate.Step {
	return mutate.Step{
		Desc: "test the " + m.Web.Kind + " configuration (" + joinCmd(m.Web.TestCmd) + ")",
		Do:   func() error { return m.Web.Test(m.Run) },
	}
}

func (m *Manager) webReloadStep(res *Result) mutate.Step {
	return mutate.Step{
		Desc: "reload " + m.Web.Service + " if it is running",
		Do: func() error {
			reloaded, err := m.Web.Reload(m.Run)
			if err == nil && !reloaded && res != nil {
				res.Notes = append(res.Notes, m.Web.Service+" is not running: changes go live when it is started")
			}
			return err
		},
	}
}

// Update changes a site's PHP version (or turns PHP on/off) and web directory.
func (m *Manager) Update(spec UpdateSpec) (*Result, error) {
	if err := ValidateDomain(spec.Domain); err != nil {
		return nil, err
	}
	if err := ValidateWebDir(spec.WebDir); err != nil {
		return nil, err
	}
	if spec.PHPSettings != nil {
		if err := spec.PHPSettings.Validate(); err != nil {
			return nil, err
		}
	}
	if spec.PHP != "" {
		if _, err := m.validatePHP(spec.PHP); err != nil {
			return nil, err
		}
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
	res := &Result{Domain: rec.Domain, User: rec.User, PHP: spec.PHP, DocRoot: m.docRoot(rec.Domain, rec.User, spec.WebDir), Status: "planned"}
	updated := *rec
	updated.PHP, updated.WebDir, updated.DocRoot = spec.PHP, spec.WebDir, res.DocRoot
	if spec.PHPSettings != nil {
		s := *spec.PHPSettings
		if s == (PHPSettings{}) {
			updated.PHPSettings = nil
		} else {
			updated.PHPSettings = &s
		}
	}
	settingsChanged := rec.Settings() != updated.Settings()
	if rec.PHP == spec.PHP && rec.WebDir == spec.WebDir && !settingsChanged {
		res.Status = "unchanged"
		res.Steps = []string{}
		return res, nil
	}
	conf, _ := m.confPaths(rec.Domain)
	oldConfig, err := os.ReadFile(conf)
	if err != nil {
		return nil, fmt.Errorf("reading current config: %w", err)
	}
	config, err := m.renderRecord(updated)
	if err != nil {
		return nil, err
	}
	res.Config = config

	var steps []mutate.Step
	if spec.PHP != "" {
		ps, err := m.poolSteps(updated, res) // nothing when the pool is already as wanted
		if err != nil {
			return nil, err
		}
		steps = append(steps, ps...)
	}
	if spec.WebDir != rec.WebDir {
		steps = append(steps, m.docRootSteps(rec.Domain, rec.User, spec.WebDir)...)
	}
	if string(oldConfig) != config {
		steps = append(steps,
			mutate.Step{
				Desc: "rewrite " + m.Web.Kind + " config " + conf,
				Do:   func() error { return writeAtomic(conf, []byte(config), 0o644) },
				Undo: func() error { return writeAtomic(conf, oldConfig, 0o644) },
			},
			m.webTestStep(),
			m.webReloadStep(res),
		)
	}
	steps = append(steps,
		mutate.Step{
			Desc: "update ownership record",
			Do:   func() error { return m.saveRecord(updated) },
			Undo: func() error { return m.saveRecord(*rec) },
		},
	)
	if rec.PHP != spec.PHP {
		rs, err := m.poolRemoveSteps(rec.Domain, rec.User, rec.PHP, res)
		if err != nil {
			return nil, err
		}
		steps = append(steps, rs...)
	}
	if m.SiteSteps != nil {
		extra, err := m.SiteSteps(*rec, updated)
		if err != nil {
			return nil, err
		}
		steps = append(steps, extra...)
	}
	res.Steps = mutate.Descriptions(steps)
	if spec.DryRun {
		return res, nil
	}
	if err := mutate.Apply(steps); err != nil {
		return nil, err
	}
	res.Status = "updated"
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
	if m.DomainInUse != nil {
		used, err := m.DomainInUse(rec.Domain)
		if err != nil {
			return nil, err
		}
		if len(used) > 0 {
			return nil, conflict(rec.Domain + " still has " + strings.Join(used, ", ") + "; remove that first")
		}
	}
	siteDir := m.siteDir(rec.Domain, rec.User)
	conf, link := m.confPaths(rec.Domain)
	res := &Result{Domain: rec.Domain, User: rec.User, PHP: rec.PHP, Status: "planned"}
	backup := filepath.Join(m.BackupDir, fmt.Sprintf("%s-%s.conf", rec.Domain, m.now().UTC().Format("20060102-150405")))

	steps := []mutate.Step{
		{
			Desc: "back up " + conf + " to " + backup,
			Do: func() error {
				if err := os.MkdirAll(m.BackupDir, 0o700); err != nil {
					return err
				}
				if err := copyFile(conf, backup); err != nil {
					return err
				}
				return m.pruneBackups(rec.Domain)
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
		m.webTestStep(),
		m.webReloadStep(nil),
	}
	// The pool goes before the account: userdel refuses while FPM workers run as the user.
	rs, err := m.poolRemoveSteps(rec.Domain, rec.User, rec.PHP, res)
	if err != nil {
		return nil, err
	}
	steps = append(steps, rs...)
	other, err := m.otherSiteOf(rec.User, rec.Domain)
	if err != nil {
		return nil, err
	}
	if other == nil {
		steps = append(steps, m.logrotateRemoveSteps(rec.User)...)
	}
	if m.DomainRemoveSteps != nil {
		extra, err := m.DomainRemoveSteps(rec.Domain)
		if err != nil {
			return nil, err
		}
		steps = append(steps, extra...)
		extra, err = m.aliasRemoveSteps(*rec)
		if err != nil {
			return nil, err
		}
		steps = append(steps, extra...)
	}
	steps = append(steps, mutate.Step{
		Desc: "forget ownership record",
		Do:   func() error { return removeIfExists(m.recordPath(rec.Domain)) },
		Undo: func() error { return m.saveRecord(*rec) },
	})
	if rec.Rules != nil && len(rec.Rules.Protected) > 0 {
		steps = append(steps, mutate.Step{
			Desc: "remove the password files of " + rec.Domain,
			Do:   func() error { return m.removeAuthDir(rec.Domain) },
		})
	}
	if rec.HTTPS != nil && m.Certs != nil {
		// Otherwise the renewal loop would keep asking the CA for a dead site.
		steps = append(steps, mutate.Step{
			Desc: "remove the TLS certificate for " + rec.Domain,
			Do:   func() error { return m.Certs.Remove(rec.Domain) },
		})
	}

	steps = append(steps, mutate.Step{
		Desc: "remove the logs of " + rec.Domain,
		Do:   func() error { return os.RemoveAll(m.logDir(rec.Domain, rec.User)) },
	})

	removing := false
	if spec.RemoveUser {
		switch {
		case !rec.CreatedUser:
			res.Notes = append(res.Notes, fmt.Sprintf("system user %q was not created by mycpanel; kept", rec.User))
		case other != nil:
			res.Notes = append(res.Notes, fmt.Sprintf("system user %q is still used by %s; kept", rec.User, other.Domain))
		case m.usedElsewhere(rec.User, res):
		default:
			removing = true
			// Irreversible, so it runs last, after everything else has succeeded.
			steps = append(steps, mutate.Step{
				Desc: fmt.Sprintf("delete system user %s and its home directory (irreversible)", rec.User),
				Do: func() error {
					if m.BeforeUserRemove != nil {
						if err := m.BeforeUserRemove(rec.User); err != nil {
							return err
						}
					}
					if err := m.Users.Delete(rec.User, true); err != nil {
						return err
					}
					if m.UserRemoved != nil {
						return m.UserRemoved(rec.User)
					}
					return nil
				},
			})
		}
	}
	if other == nil && rec.CreatedUser && !removing {
		steps = append(steps, m.keepStep(rec.User))
		res.Notes = append(res.Notes, fmt.Sprintf("system user %q has no site now; it is kept and can be deleted later", rec.User))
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

// usedElsewhere adds a note and reports true if the account still owns
// resources outside the domains package (an error also keeps the account).
func (m *Manager) usedElsewhere(user string, res *Result) bool {
	if m.UserInUse == nil {
		return false
	}
	used, err := m.UserInUse(user)
	if err != nil {
		res.Notes = append(res.Notes, fmt.Sprintf("could not check what else system user %q owns (%v); kept", user, err))
		return true
	}
	if len(used) > 0 {
		res.Notes = append(res.Notes, fmt.Sprintf("system user %q still owns %s; kept (delete those first)", user, strings.Join(used, ", ")))
		return true
	}
	return false
}

func (m *Manager) saveRecord(r Record) error {
	if err := os.MkdirAll(m.StateDir, 0o700); err != nil {
		return err
	}
	r.Cert = nil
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

func joinCmd(c []string) string { return strings.Join(c, " ") }

// Get returns the record of a managed site, or a not-found error.
func (m *Manager) Get(domain string) (*Record, error) {
	if err := ValidateDomain(domain); err != nil {
		return nil, err
	}
	rec, err := m.load(domain)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, notFound(domain + " is not managed by mycpanel")
	}
	return rec, nil
}

// SiteDir is where a site's files live: ~user/domains/DOMAIN.
func (m *Manager) SiteDir(r Record) string { return m.siteDir(r.Domain, r.User) }

// LogDir is the folder of a site's web and PHP logs.
func (m *Manager) LogDir(domain string) (string, error) {
	rec, err := m.Get(domain)
	if err != nil {
		return "", err
	}
	return m.logDir(rec.Domain, rec.User), nil
}

// SitePaths are where a site lives: absolute paths, and the web folder as
// its account sees it (from the home, for the file manager).
type SitePaths struct {
	Record  *Record
	Home    string
	DocRoot string
	// DocRootRel: "/domains/DOMAIN/public_html[/WEBDIR]"
	DocRootRel string
	SiteRel    string // "/domains/DOMAIN"
}

func (m *Manager) Paths(domain string) (*SitePaths, error) {
	rec, err := m.Get(domain)
	if err != nil {
		return nil, err
	}
	site := "/domains/" + rec.Domain
	rel := site + "/public_html"
	if rec.WebDir != "" {
		rel += "/" + rec.WebDir
	}
	return &SitePaths{Record: rec, Home: m.home(rec.User), DocRoot: m.docRoot(rec.Domain, rec.User, rec.WebDir), DocRootRel: rel, SiteRel: site}, nil
}

// URL is the site's address: https when it has a certificate, and the
// preferred host when one is set.
func (r *Record) URL() string {
	scheme, host := "http://", r.Domain
	if r.HTTPS != nil {
		scheme = "https://"
	}
	if r.Rules != nil && r.Rules.Canonical == "www" {
		host = "www." + r.Domain
	}
	return scheme + host
}
