// Package mail runs e-mail for site domains: Postfix receives and sends,
// Dovecot stores mail (IMAP/POP3) and checks logins, OpenDKIM signs. Each
// mailbox lives in the home of the account that owns the domain, as that
// account, so its disk quota and backups cover mail too.
package mail

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/databases"
	"github.com/sadorect/mycpanel/agent/internal/dns"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

type Manager struct {
	Postconf     []string // postconf
	Postmap      []string // postmap
	PostfixCheck []string // postfix check
	MapDir       string   // /etc/postfix/mycpanel
	ConfD        string   // /etc/dovecot/conf.d
	// DovecotVersion selects the configuration syntax: "2.3" or "2.4".
	DovecotVersion string
	DovecotTest    []string // doveconf -n
	ProtocolsDir   string   // /usr/share/dovecot/protocols.d (which protocols are installed)
	PasswdFile     string   // /etc/dovecot/mycpanel/passwd
	DKIMDir        string   // /etc/mycpanel/opendkim
	DKIMUnit       string   // /etc/systemd/system/mycpanel-opendkim.service
	OpenDKIM       string   // /usr/sbin/opendkim
	Doveadm        []string // doveadm (quota usage); nil: measure the folders
	SnakeoilCert   string
	SnakeoilKey    string
	StateDir       string // /var/lib/mycpanel/mail
	HomeBase       string
	Run            execx.Runner
	Users          domains.Users
	// UID returns an account's uid and gid (for Dovecot's user database).
	UID func(user string) (uid, gid int, err error)
	// Own changes a path's owner to a system user or group ("opendkim",
	// ":dovecot"); nil in the sandbox.
	Own func(path, owner string) error
	// Sites lists the panel's sites: mail exists for site domains only.
	Sites func() ([]domains.Record, error)
	// Cert returns a site's certificate files and names (ok=false without HTTPS).
	Cert func(domain string) (fullchain, key string, names []string, ok bool)
	// ServerIPs are the server's public addresses (from the DNS settings).
	ServerIPs func() (ipv4, ipv6 string)
	// DNSRefresh rewrites a hosted zone after the domain's mail records changed.
	DNSRefresh func(domain string) error
	// ZoneHosted reports whether the domain's zone is served here.
	ZoneHosted func(domain string) bool
	Lookup     Resolver
	Now        func() time.Time

	// Spam filtering: rspamd's configuration directory (/etc/rspamd; ""
	// = not offered), its test command and Redis (default 127.0.0.1:6379).
	RspamdDir  string
	RspamdTest []string
	RedisAddr  string
	RedisPing  func() error
	// Sieve: the Pigeonhole plugin (its presence turns Sieve on), sievec,
	// and where the panel's global scripts live (/etc/mycpanel/sieve).
	SievePlugin string
	Sievec      []string
	SieveDir    string
	// SRS: postsrsd's binary ("" = not offered), our directory and unit,
	// the socket it listens on and the same socket as Postfix names it
	// (socketmap:unix:mycpanel-srs, inside Postfix's queue directory), the
	// user it runs as and its chroot ("" for neither).
	PostSRSd, SRSDir, SRSUnit, SRSSocket, SRSMap, SRSUser, SRSChroot string
	// Webmail: Roundcube's code (/usr/share/roundcube), its web root
	// (/var/lib/roundcube/public_html) and the package's configuration
	// directory (/etc/roundcube); ours (/etc/mycpanel/roundcube) and its
	// state (/var/lib/mycpanel/roundcube); the PHP CLI for its initdb; the
	// web server and PHP-FPM it is served by.
	Roundcube, RoundcubeWeb, RoundcubeConfDir, WebmailDir, WebmailState string
	WebmailPHP                                                          []string
	WebmailHost                                                         func() (*WebHost, error)
	// MinUID: mail sent on this server by a lower user id is not counted
	// against an account's sending limit (system users; default 1000).
	MinUID int

	mu sync.Mutex
}

// Setup is the server-wide mail configuration.
type Setup struct {
	Enabled     bool            `json:"enabled"`
	Hostname    string          `json:"hostname"`    // the name clients and other servers connect to
	CertDomain  string          `json:"cert_domain"` // the site whose certificate covers Hostname ("" = self-signed)
	SizeLimitMB int             `json:"size_limit_mb"`
	Spam        SpamSettings    `json:"spam"`
	SRS         bool            `json:"srs"`
	Limits      Limits          `json:"limits"`
	Webmail     WebmailSettings `json:"webmail"`
	// the host key (mail sent on this server from ACCOUNT@HOSTNAME)
	HostSelector   string `json:"host_selector,omitempty"`
	HostDKIMPublic string `json:"host_dkim_public,omitempty"`
	// Original holds main.cf values from before setup (nil = was unset).
	Original    map[string]*string `json:"original,omitempty"`
	MasterAdded []string           `json:"master_added,omitempty"`
}

// Domain is a mail domain with its mailboxes and aliases.
type Domain struct {
	Domain     string    `json:"domain"`
	User       string    `json:"user"`
	Selector   string    `json:"selector"`
	DKIMPublic string    `json:"dkim_public"` // base64 SubjectPublicKeyInfo
	CreatedAt  time.Time `json:"created_at"`
	Mailboxes  []Mailbox `json:"mailboxes"`
	Aliases    []Alias   `json:"aliases"`
	// AliasMail: the site's aliases receive mail for the same addresses
	AliasMail bool `json:"alias_mail,omitempty"`

	receive []string // the alias domains it receives for (withReceiving)
}

type Mailbox struct {
	Local     string    `json:"local"`
	Hash      string    `json:"hash,omitempty"`
	QuotaMB   int       `json:"quota_mb"`
	CreatedAt time.Time `json:"created_at"`
	// Sieve: the mailbox's filters and vacation answer
	Filters  []Filter  `json:"filters,omitempty"`
	Vacation *Vacation `json:"vacation,omitempty"`
	// listings only
	Address   string `json:"address,omitempty"`
	UsedBytes *int64 `json:"used_bytes,omitempty"`
}

// Alias forwards an address ("*" = every address without a mailbox or
// alias of its own) to one or more addresses.
type Alias struct {
	Local string   `json:"local"`
	To    []string `json:"to"`
}

type Result struct {
	Domain   string       `json:"domain,omitempty"`
	Status   string       `json:"status"`
	Steps    []string     `json:"steps"`
	Notes    []string     `json:"notes,omitempty"`
	Password string       `json:"password,omitempty"`
	Records  []dns.Record `json:"records,omitempty"`
}

type SetupSpec struct {
	Hostname    string `json:"hostname"`
	CertDomain  string `json:"cert_domain"`
	SizeLimitMB int    `json:"size_limit_mb"`
	// Spam: nil keeps the current spam filtering settings.
	Spam *SpamSettings `json:"spam,omitempty"`
	// SRS: rewrite the sender of forwarded mail (nil keeps the setting)
	SRS *bool `json:"srs,omitempty"`
	// Webmail: nil keeps the setting
	Webmail *WebmailSettings `json:"webmail,omitempty"`
	DryRun  bool             `json:"dry_run"`
}

type DomainSpec struct {
	Domain string `json:"domain"`
	DryRun bool   `json:"dry_run"`
}

type MailboxSpec struct {
	Domain   string `json:"domain"`
	Local    string `json:"local"`
	QuotaMB  int    `json:"quota_mb"`
	Password string `json:"password"`
	DryRun   bool   `json:"dry_run"`
}

func (s MailboxSpec) Redacted() MailboxSpec {
	if s.Password != "" {
		s.Password = "[redacted]"
	}
	return s
}

type AliasesSpec struct {
	Domain  string  `json:"domain"`
	Aliases []Alias `json:"aliases"`
	DryRun  bool    `json:"dry_run"`
}

const (
	maxMailboxes = 1000
	maxAliases   = 1000
	maxTargets   = 50
	maxQuotaMB   = 1 << 20
)

var localRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)

func ctx30() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 30*time.Second)
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) mapPath(name string) string  { return filepath.Join(m.MapDir, name) }
func (m *Manager) dkimConfPath() string        { return filepath.Join(m.DKIMDir, "opendkim.conf") }
func (m *Manager) dkimKeyPath(d string) string { return filepath.Join(m.DKIMDir, "keys", d+".private") }
func (m *Manager) authDropIn() string          { return filepath.Join(m.ConfD, "05-mycpanel-auth.conf") }
func (m *Manager) mainDropIn() string          { return filepath.Join(m.ConfD, "99-mycpanel.conf") }
func (m *Manager) setupPath() string           { return filepath.Join(m.StateDir, "setup.json") }
func (m *Manager) domainPath(d string) string  { return filepath.Join(m.StateDir, "domains", d+".json") }
func (m *Manager) mailboxesDir(user string) string {
	return filepath.Join(m.HomeBase, user, "mailboxes")
}
func (m *Manager) mailboxHome(user, domain, local string) string {
	return filepath.Join(m.mailboxesDir(user), domain, local)
}

// ---- state -------------------------------------------------------------

func (m *Manager) setup() Setup {
	s, _ := m.loadSetup()
	return s
}

func (m *Manager) loadSetup() (Setup, error) {
	var s Setup
	b, err := os.ReadFile(m.setupPath())
	if errors.Is(err, os.ErrNotExist) {
		return Setup{SizeLimitMB: 25}, nil
	}
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(b, &s)
	return s, err
}

func (m *Manager) loadDomain(d string) (*Domain, error) {
	b, err := os.ReadFile(m.domainPath(d))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var dom Domain
	if err := json.Unmarshal(b, &dom); err != nil {
		return nil, err
	}
	return &dom, nil
}

// Domains lists every mail domain (with password hashes: internal use).
func (m *Manager) Domains() ([]Domain, error) {
	entries, err := os.ReadDir(filepath.Join(m.StateDir, "domains"))
	if errors.Is(err, os.ErrNotExist) {
		return []Domain{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Domain{}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		d, err := m.loadDomain(strings.TrimSuffix(e.Name(), ".json"))
		if err != nil {
			return nil, err
		}
		if d != nil {
			out = append(out, *d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Domain < out[j].Domain })
	return out, nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(path, b, 0o600)
}

func (m *Manager) site(domain string) (*domains.Record, error) {
	recs, err := m.Sites()
	if err != nil {
		return nil, err
	}
	for i := range recs {
		if recs[i].Domain == domain {
			return &recs[i], nil
		}
	}
	return nil, nil
}

// ---- rendering of the shared files -------------------------------------

func addr(local, domain string) string { return local + "@" + domain }

// renderMaps produces Postfix's lookup tables from the mail domains.
func renderMaps(ds []Domain) map[string]string {
	var dom, boxes, aliases, senders strings.Builder
	head := "# " + marker + " (do not edit: changes are overwritten)\n"
	for _, b := range []*strings.Builder{&dom, &boxes, &aliases, &senders} {
		b.WriteString(head)
	}
	for _, d := range ds {
		dom.WriteString(d.Domain + " OK\n")
		aliased := map[string]bool{}
		for _, a := range d.Aliases {
			aliased[a.Local] = true
		}
		for _, b := range d.Mailboxes {
			a := addr(b.Local, d.Domain)
			boxes.WriteString(a + " OK\n")
			if !aliased[b.Local] {
				// without it a catch-all would swallow mail for real mailboxes
				aliases.WriteString(a + " " + a + "\n")
			}
		}
		// who may send as each address: the mailbox itself, and mailboxes an
		// alias delivers to
		owners := map[string][]string{}
		for _, b := range d.Mailboxes {
			owners[addr(b.Local, d.Domain)] = append(owners[addr(b.Local, d.Domain)], addr(b.Local, d.Domain))
		}
		boxSet := map[string]bool{}
		for _, b := range d.Mailboxes {
			boxSet[addr(b.Local, d.Domain)] = true
		}
		for _, a := range d.Aliases {
			key := "@" + d.Domain
			if a.Local != "*" {
				key = addr(a.Local, d.Domain)
			}
			aliases.WriteString(key + " " + strings.Join(a.To, ",") + "\n")
			if a.Local == "*" {
				continue
			}
			for _, t := range a.To {
				if boxSet[t] && t != key {
					owners[key] = append(owners[key], t)
				}
			}
		}
		// the same addresses at the site's aliases
		for _, al := range d.receive {
			dom.WriteString(al + " OK\n")
			seen := map[string]bool{}
			for _, b := range d.Mailboxes {
				seen[b.Local] = true
			}
			for _, a := range d.Aliases {
				seen[a.Local] = true
			}
			locals := make([]string, 0, len(seen))
			for l := range seen {
				locals = append(locals, l)
			}
			sort.Strings(locals)
			for _, l := range locals {
				if l == "*" {
					aliases.WriteString("@" + al + " @" + d.Domain + "\n")
				} else {
					aliases.WriteString(addr(l, al) + " " + addr(l, d.Domain) + "\n")
				}
			}
		}
		keys := make([]string, 0, len(owners))
		for k := range owners {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			senders.WriteString(k + " " + strings.Join(owners[k], ",") + "\n")
		}
	}
	return map[string]string{"domains": dom.String(), "mailboxes": boxes.String(), "aliases": aliases.String(), "senders": senders.String()}
}

func (m *Manager) renderPasswd(ds []Domain) (string, error) {
	var b strings.Builder
	b.WriteString("# " + marker + " (do not edit: changes are overwritten)\n")
	for _, d := range ds {
		if len(d.Mailboxes) == 0 {
			continue
		}
		uid, gid, err := m.UID(d.User)
		if err != nil {
			return "", fmt.Errorf("account %s: %w", d.User, err)
		}
		for _, mb := range d.Mailboxes {
			fmt.Fprintf(&b, "%s:{SHA512-CRYPT}%s:%d:%d::%s::%s\n", addr(mb.Local, d.Domain), mb.Hash, uid, gid,
				m.mailboxHome(d.User, d.Domain, mb.Local), quotaField(m.DovecotVersion, mb.QuotaMB))
		}
	}
	return b.String(), nil
}

func (m *Manager) renderDKIMTables(setup Setup, ds []Domain) (keyTable, signingTable string) {
	var k, s strings.Builder
	head := "# " + marker + " (do not edit: changes are overwritten)\n"
	k.WriteString(head)
	s.WriteString(head)
	for _, d := range ds {
		name := d.Selector + "._domainkey." + d.Domain
		fmt.Fprintf(&k, "%s %s:%s:%s\n", name, d.Domain, d.Selector, m.dkimKeyPath(d.Domain))
		fmt.Fprintf(&s, "*@%s %s\n", d.Domain, name)
	}
	if setup.Enabled && hostSigned(setup, ds) {
		name := setup.HostSelector + "._domainkey." + setup.Hostname
		fmt.Fprintf(&k, "%s %s:%s:%s\n", name, setup.Hostname, setup.HostSelector, m.dkimKeyPath(setup.Hostname))
		fmt.Fprintf(&s, "*@%s %s\n", setup.Hostname, name)
	}
	return k.String(), s.String()
}

// fileStep writes a file (undo puts the old content back).
func fileStep(desc, path, content string, perm fs.FileMode, own func() error) (mutate.Step, bool) {
	old, err := os.ReadFile(path)
	if err == nil && string(old) == content {
		return mutate.Step{}, false
	}
	existed := err == nil
	return mutate.Step{
		Desc: desc,
		Do: func() error {
			if err := writeAtomic(path, []byte(content), perm); err != nil {
				return err
			}
			if own != nil {
				return own()
			}
			return nil
		},
		Undo: func() error {
			if !existed {
				return removeIfExists(path)
			}
			if err := writeAtomic(path, old, perm); err != nil {
				return err
			}
			if own != nil {
				return own()
			}
			return nil
		},
	}, true
}

func (m *Manager) owner(path, who string) func() error {
	if m.Own == nil {
		return nil
	}
	return func() error { return m.Own(path, who) }
}

// syncSteps rewrites Postfix's maps, Dovecot's user database and the DKIM
// tables for the given set of mail domains, and reloads what changed.
func (m *Manager) syncSteps(ds []Domain) ([]mutate.Step, error) {
	return m.syncStepsFor(m.setup(), ds)
}

// syncStepsFor is syncSteps with the given setup; once mail is set up it
// also keeps the certificates served per name (SNI) and Dovecot's settings
// in step.
func (m *Manager) syncStepsFor(s Setup, ds []Domain) ([]mutate.Step, error) {
	var steps []mutate.Step
	mapsChanged := false
	maps := renderMaps(m.withReceiving(ds))
	for _, name := range []string{"domains", "mailboxes", "aliases", "senders"} {
		if st, ok := fileStep("write Postfix table "+m.mapPath(name), m.mapPath(name), maps[name], 0o644, nil); ok {
			steps = append(steps, st)
			mapsChanged = true
		}
	}
	pw, err := m.renderPasswd(ds)
	if err != nil {
		return nil, err
	}
	// root and Dovecot's group only: it holds password hashes
	if st, ok := fileStep("write Dovecot's mailbox list "+m.PasswdFile, m.PasswdFile, pw, 0o640, m.owner(m.PasswdFile, ":dovecot")); ok {
		steps = append(steps, st)
	}
	kt, st := m.renderDKIMTables(s, ds)
	dkimChanged := false
	for _, f := range []struct{ name, content string }{{"KeyTable", kt}, {"SigningTable", st}} {
		p := filepath.Join(m.DKIMDir, f.name)
		if s, ok := fileStep("write DKIM "+f.name, p, f.content, 0o644, nil); ok {
			steps = append(steps, s)
			dkimChanged = true
		}
	}
	dovecotChanged := false
	if s.Enabled {
		entries := m.sniEntries(s, ds)
		ss, changed, err := m.sniSteps(entries)
		if err != nil {
			return nil, err
		}
		steps = append(steps, ss...)
		mapsChanged = mapsChanged || changed
		_, main := m.renderDovecot(s, entries)
		if st, ok := fileStep("write Dovecot settings "+m.mainDropIn(), m.mainDropIn(), main, 0o644, nil); ok {
			steps = append(steps, st, m.test("check Dovecot's configuration (doveconf)", m.DovecotTest, "doveconf"))
			dovecotChanged = true
		}
	}
	steps = append(steps, m.srsDomainSteps(s, ds)...)
	if st, ok := m.limitScriptStep(s, ds); ok {
		steps = append(steps, st, mutate.Step{Desc: "reload rspamd (sending limits know the mail domains)", Do: func() error { return m.reloadIfActive(rspamdService) }})
	}
	if mapsChanged {
		steps = append(steps, mutate.Step{Desc: "reload Postfix (it reads the tables at start)", Do: func() error { return m.reloadIfActive("postfix") }})
	}
	if dovecotChanged {
		steps = append(steps, mutate.Step{Desc: "reload Dovecot (certificates per mail host name)", Do: func() error { return m.reloadIfActive("dovecot") }})
	}
	if dkimChanged {
		steps = append(steps, mutate.Step{Desc: "reload DKIM signing", Do: func() error { return m.reloadIfActive(dkimService) }})
	}
	return steps, nil
}

const dkimService = "mycpanel-opendkim"

func (m *Manager) systemctl(args ...string) error {
	ctx, cancel := ctx30()
	defer cancel()
	out, err := m.Run(ctx, "systemctl", args...)
	if err != nil {
		return fmt.Errorf("systemctl %s: %s", strings.Join(args, " "), toolOutput(out, err))
	}
	return nil
}

func (m *Manager) active(unit string) bool {
	ctx, cancel := ctx30()
	defer cancel()
	out, _ := m.Run(ctx, "systemctl", "is-active", "--", unit+".service")
	return strings.TrimSpace(string(out)) == "active"
}

func (m *Manager) reloadIfActive(unit string) error {
	if !m.active(unit) {
		return nil
	}
	return m.systemctl("reload", "--", unit+".service")
}

func toolOutput(out []byte, err error) string {
	msg := strings.TrimSpace(string(out))
	var ee *execx.ExitError
	if errors.As(err, &ee) {
		msg = strings.TrimSpace(msg + "\n" + ee.Stderr)
	}
	if msg == "" {
		msg = err.Error()
	}
	return msg
}

func (m *Manager) stateStep(dom *Domain, old *Domain) mutate.Step {
	path := m.domainPath(dom.Domain)
	return mutate.Step{
		Desc: "record mail domain " + dom.Domain,
		Do:   func() error { return writeJSON(path, dom) },
		Undo: func() error {
			if old == nil {
				return removeIfExists(path)
			}
			return writeJSON(path, old)
		},
	}
}

func (m *Manager) dnsStep(domain string) []mutate.Step {
	if m.DNSRefresh == nil {
		return nil
	}
	return []mutate.Step{{
		Desc: "update the domain's DNS zone if it is hosted here (MX, SPF, DKIM, DMARC)",
		Do:   func() error { return m.DNSRefresh(domain) },
	}}
}

// replace returns ds with dom in place of the domain of the same name (or
// added; dom == nil removes name).
func replace(ds []Domain, name string, dom *Domain) []Domain {
	out := []Domain{}
	found := false
	for _, d := range ds {
		if d.Domain == name {
			found = true
			if dom != nil {
				out = append(out, *dom)
			}
			continue
		}
		out = append(out, d)
	}
	if !found && dom != nil {
		out = append(out, *dom)
		sort.Slice(out, func(i, j int) bool { return out[i].Domain < out[j].Domain })
	}
	return out
}

func (m *Manager) finish(res *Result, steps []mutate.Step, dryRun bool, status string) (*Result, error) {
	res.Steps = mutate.Descriptions(steps)
	if dryRun {
		return res, nil
	}
	if err := mutate.Apply(steps); err != nil {
		return nil, err
	}
	res.Status = status
	return res, nil
}

func (m *Manager) requireSetup() error {
	if !m.setup().Enabled {
		return domains.Invalid("mail is not set up on this server yet: an administrator sets the mail host name first")
	}
	return nil
}

// ---- mail domains ------------------------------------------------------

// EnableDomain turns on mail for a site's domain: Postfix accepts mail for
// it, a DKIM key is made, and its zone (if hosted here) gets MX, SPF, DKIM
// and DMARC records.
func (m *Manager) EnableDomain(spec DomainSpec) (*Result, error) {
	if err := domains.ValidateDomain(spec.Domain); err != nil {
		return nil, err
	}
	if err := m.requireSetup(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	site, err := m.site(spec.Domain)
	if err != nil {
		return nil, err
	}
	if site == nil {
		return nil, domains.NotFound(spec.Domain + " is not a site on this server")
	}
	res := &Result{Domain: spec.Domain, Status: "planned"}
	if d, err := m.loadDomain(spec.Domain); err != nil {
		return nil, err
	} else if d != nil {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	if local, err := m.localDestinations(); err != nil {
		return nil, err
	} else if local[spec.Domain] {
		return nil, domains.Conflict(spec.Domain + " is one of Postfix's local destinations (mydestination); remove it there first")
	}
	all, err := m.Domains()
	if err != nil {
		return nil, err
	}
	dom := &Domain{Domain: spec.Domain, User: site.User, Selector: "mc" + m.now().UTC().Format("200601"), CreatedAt: m.now().UTC(),
		Mailboxes: []Mailbox{}, Aliases: []Alias{}}
	keyPath := m.dkimKeyPath(spec.Domain)
	steps := []mutate.Step{{
		Desc: "create a 2048-bit DKIM key " + keyPath + " (selector " + dom.Selector + ")",
		Do: func() error {
			pub, err := m.makeDKIMKey(keyPath)
			dom.DKIMPublic = pub
			return err
		},
		Undo: func() error { return removeIfExists(keyPath) },
	}}
	box := filepath.Join(m.mailboxesDir(site.User), spec.Domain)
	steps = append(steps, mutate.Step{
		Desc: "create " + box + " (owned by " + site.User + ")",
		Do:   func() error { return m.mkdirOwned(site.User, m.mailboxesDir(site.User), box) },
		Undo: func() error { os.Remove(box); return nil },
	})
	steps = append(steps, m.stateStep(dom, nil))
	// the tables need only the selector and key path, known now
	ss, err := m.syncSteps(replace(all, spec.Domain, dom))
	if err != nil {
		return nil, err
	}
	steps = append(steps, ss...)
	steps = append(steps, m.dnsStep(spec.Domain)...)
	res.Notes = m.domainNotes(spec.Domain)
	out, err := m.finish(res, steps, spec.DryRun, "enabled")
	if out != nil {
		out.Records = m.records(dom, false) // with the new key once applied
	}
	return out, err
}

func (m *Manager) domainNotes(domain string) []string {
	if m.DNSRefresh != nil && m.ZoneHosted != nil && m.ZoneHosted(domain) {
		return []string{"the DNS records are added to the zone on this server"}
	}
	return []string{"publish the DNS records shown at the domain's DNS provider; until MX points here, mail for the domain does not arrive"}
}

// DisableDomain turns mail off for a domain without mailboxes.
func (m *Manager) DisableDomain(spec DomainSpec) (*Result, error) {
	if err := domains.ValidateDomain(spec.Domain); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	dom, err := m.loadDomain(spec.Domain)
	if err != nil {
		return nil, err
	}
	if dom == nil {
		return nil, domains.NotFound("mail is not enabled for " + spec.Domain)
	}
	if n := len(dom.Mailboxes); n > 0 {
		return nil, domains.Conflict(fmt.Sprintf("%s still has %d mailbox(es); delete them first", spec.Domain, n))
	}
	all, err := m.Domains()
	if err != nil {
		return nil, err
	}
	res := &Result{Domain: spec.Domain, Status: "planned"}
	path := m.domainPath(spec.Domain)
	steps := []mutate.Step{{
		Desc: "forget mail domain " + spec.Domain + fmt.Sprintf(" (and its %d alias(es))", len(dom.Aliases)),
		Do:   func() error { return removeIfExists(path) },
		Undo: func() error { return writeJSON(path, dom) },
	}}
	ss, err := m.syncSteps(replace(all, spec.Domain, nil))
	if err != nil {
		return nil, err
	}
	steps = append(steps, ss...)
	steps = append(steps, m.dnsStep(spec.Domain)...)
	key := m.dkimKeyPath(spec.Domain)
	steps = append(steps, mutate.Step{
		Desc: "remove the DKIM key and " + filepath.Join(m.mailboxesDir(dom.User), spec.Domain),
		Do: func() error {
			os.Remove(filepath.Join(m.mailboxesDir(dom.User), spec.Domain)) // empty: no mailboxes
			return removeIfExists(key)
		},
	})
	return m.finish(res, steps, spec.DryRun, "disabled")
}

// InUse reports what blocks deleting a site: its mail domain.
func (m *Manager) InUse(domain string) ([]string, error) {
	d, err := m.loadDomain(domain)
	if err != nil || d == nil {
		return nil, err
	}
	return []string{fmt.Sprintf("mail (%d mailbox(es), %d alias(es))", len(d.Mailboxes), len(d.Aliases))}, nil
}

func (m *Manager) makeDKIMKey(path string) (string, error) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", err
	}
	der := x509.MarshalPKCS1PrivateKey(k)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der})
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return "", err
	}
	// OpenDKIM refuses keys others can read
	if err := writeAtomic(path, pemBytes, 0o600); err != nil {
		return "", err
	}
	if m.Own != nil {
		if err := m.Own(path, "opendkim"); err != nil {
			return "", err
		}
	}
	pub, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(pub), nil
}

// mkdirOwned creates dirs (in order) owned by user, mode 0700.
func (m *Manager) mkdirOwned(user string, dirs ...string) error {
	for _, d := range dirs {
		if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if fi, err := os.Lstat(d); err != nil || !fi.IsDir() {
			return fmt.Errorf("%s is not a directory", d)
		}
		if err := m.Users.Chown(d, user); err != nil {
			return err
		}
	}
	return nil
}

// localDestinations are the domains Postfix delivers to system users.
func (m *Manager) localDestinations() (map[string]bool, error) {
	ctx, cancel := ctx30()
	defer cancel()
	out, err := m.Run(ctx, m.Postconf[0], append(append([]string{}, m.Postconf[1:]...), "-x", "-h", "mydestination")...)
	if err != nil {
		return nil, fmt.Errorf("postconf: %s", toolOutput(out, err))
	}
	set := map[string]bool{}
	for _, f := range strings.FieldsFunc(string(out), func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' }) {
		set[strings.ToLower(f)] = true
	}
	return set, nil
}

// ---- mailboxes ---------------------------------------------------------

func validLocal(l string) error {
	if !localRe.MatchString(l) || strings.Contains(l, "..") {
		return domains.Invalid("the part before @ must be 1-64 lowercase letters, digits, dots, hyphens or underscores (no + : it is used for sub-addresses)")
	}
	return nil
}

func validQuota(q int) error {
	if q < 0 || q > maxQuotaMB {
		return domains.Invalid(fmt.Sprintf("quota must be 0 (no limit) to %d MB", maxQuotaMB))
	}
	return nil
}

func (m *Manager) editDomain(name string) (*Domain, []Domain, error) {
	if err := domains.ValidateDomain(name); err != nil {
		return nil, nil, err
	}
	dom, err := m.loadDomain(name)
	if err != nil {
		return nil, nil, err
	}
	if dom == nil {
		return nil, nil, domains.NotFound("mail is not enabled for " + name)
	}
	all, err := m.Domains()
	return dom, all, err
}

func clone(d *Domain) *Domain {
	b, _ := json.Marshal(d)
	var c Domain
	json.Unmarshal(b, &c)
	return &c
}

func password(pw string) (string, error) {
	if pw == "" {
		return databases.GeneratePassword()
	}
	return pw, databases.ValidatePassword(pw)
}

// CreateMailbox adds a mailbox; its password is returned once.
func (m *Manager) CreateMailbox(spec MailboxSpec) (*Result, error) {
	if err := validLocal(spec.Local); err != nil {
		return nil, err
	}
	if err := validQuota(spec.QuotaMB); err != nil {
		return nil, err
	}
	pw, err := password(spec.Password)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	dom, all, err := m.editDomain(spec.Domain)
	if err != nil {
		return nil, err
	}
	for _, b := range dom.Mailboxes {
		if b.Local == spec.Local {
			return nil, domains.Conflict(addr(spec.Local, spec.Domain) + " already exists")
		}
	}
	if len(dom.Mailboxes) >= maxMailboxes {
		return nil, domains.Invalid(fmt.Sprintf("a domain may have at most %d mailboxes", maxMailboxes))
	}
	res := &Result{Domain: spec.Domain, Status: "planned"}
	nd := clone(dom)
	home := m.mailboxHome(dom.User, dom.Domain, spec.Local)
	steps := []mutate.Step{{
		Desc: "create " + home + " (owned by " + dom.User + ")",
		Do: func() error {
			return m.mkdirOwned(dom.User, m.mailboxesDir(dom.User), filepath.Dir(home), home)
		},
		Undo: func() error { return os.RemoveAll(home) },
	}}
	h, err := HashPassword(pw)
	if err != nil {
		return nil, err
	}
	nd.Mailboxes = append(nd.Mailboxes, Mailbox{Local: spec.Local, Hash: h, QuotaMB: spec.QuotaMB, CreatedAt: m.now().UTC()})
	sort.Slice(nd.Mailboxes, func(i, j int) bool { return nd.Mailboxes[i].Local < nd.Mailboxes[j].Local })
	ss, err := m.syncSteps(replace(all, nd.Domain, nd))
	if err != nil {
		return nil, err
	}
	steps = append(steps, m.stateStep(nd, dom))
	steps = append(steps, ss...)
	out, err := m.finish(res, steps, spec.DryRun, "created")
	if out != nil && !spec.DryRun {
		out.Password = pw
	}
	return out, err
}

func (m *Manager) mailboxIndex(dom *Domain, local string) (int, error) {
	for i, b := range dom.Mailboxes {
		if b.Local == local {
			return i, nil
		}
	}
	return -1, domains.NotFound(addr(local, dom.Domain) + " does not exist")
}

// UpdateMailbox changes a mailbox's quota.
func (m *Manager) UpdateMailbox(spec MailboxSpec) (*Result, error) {
	if err := validQuota(spec.QuotaMB); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	dom, all, err := m.editDomain(spec.Domain)
	if err != nil {
		return nil, err
	}
	i, err := m.mailboxIndex(dom, spec.Local)
	if err != nil {
		return nil, err
	}
	res := &Result{Domain: spec.Domain, Status: "planned"}
	if dom.Mailboxes[i].QuotaMB == spec.QuotaMB {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	nd := clone(dom)
	nd.Mailboxes[i].QuotaMB = spec.QuotaMB
	return m.commitDomain(res, dom, nd, all, spec.DryRun, "updated", false)
}

// commitDomain saves a changed mail domain and rewrites the shared files.
func (m *Manager) commitDomain(res *Result, old, nd *Domain, all []Domain, dryRun bool, status string, dnsToo bool) (*Result, error) {
	ss, err := m.syncSteps(replace(all, nd.Domain, nd))
	if err != nil {
		return nil, err
	}
	steps := append([]mutate.Step{m.stateStep(nd, old)}, ss...)
	if dnsToo {
		steps = append(steps, m.dnsStep(nd.Domain)...)
	}
	return m.finish(res, steps, dryRun, status)
}

// SetPassword sets (or generates) a mailbox's password, returned once.
func (m *Manager) SetPassword(spec MailboxSpec) (*Result, error) {
	pw, err := password(spec.Password)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	dom, all, err := m.editDomain(spec.Domain)
	if err != nil {
		return nil, err
	}
	i, err := m.mailboxIndex(dom, spec.Local)
	if err != nil {
		return nil, err
	}
	h, err := HashPassword(pw)
	if err != nil {
		return nil, err
	}
	nd := clone(dom)
	nd.Mailboxes[i].Hash = h
	res, err := m.commitDomain(&Result{Domain: spec.Domain}, dom, nd, all, false, "password_set", false)
	if res != nil {
		res.Password = pw
	}
	return res, err
}

// DeleteMailbox removes a mailbox and, as the last step, its mail.
func (m *Manager) DeleteMailbox(spec MailboxSpec) (*Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dom, all, err := m.editDomain(spec.Domain)
	if err != nil {
		return nil, err
	}
	i, err := m.mailboxIndex(dom, spec.Local)
	if err != nil {
		return nil, err
	}
	nd := clone(dom)
	nd.Mailboxes = append(nd.Mailboxes[:i], nd.Mailboxes[i+1:]...)
	a := addr(spec.Local, spec.Domain)
	for _, al := range dom.Aliases {
		for _, t := range al.To {
			if t == a {
				name := al.Local + "@" + spec.Domain
				if al.Local == "*" {
					name = "the catch-all"
				}
				return nil, domains.Conflict(fmt.Sprintf("%s forwards to %s; change it first", name, a))
			}
		}
	}
	res := &Result{Domain: spec.Domain, Status: "planned"}
	ss, err := m.syncSteps(replace(all, nd.Domain, nd))
	if err != nil {
		return nil, err
	}
	steps := append([]mutate.Step{m.stateStep(nd, dom)}, ss...)
	home := m.mailboxHome(dom.User, dom.Domain, spec.Local)
	steps = append(steps, mutate.Step{
		Desc: "delete " + home + " with all its mail (irreversible)",
		Do:   func() error { return os.RemoveAll(home) },
	})
	return m.finish(res, steps, spec.DryRun, "deleted")
}

// SetAliases replaces the domain's aliases (forwarders and catch-all).
func (m *Manager) SetAliases(spec AliasesSpec) (*Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dom, all, err := m.editDomain(spec.Domain)
	if err != nil {
		return nil, err
	}
	aliases, err := normalizeAliases(spec.Aliases, dom)
	if err != nil {
		return nil, err
	}
	res := &Result{Domain: spec.Domain, Status: "planned"}
	ja, _ := json.Marshal(dom.Aliases)
	jb, _ := json.Marshal(aliases)
	if string(ja) == string(jb) {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	nd := clone(dom)
	nd.Aliases = aliases
	for _, a := range aliases {
		for _, t := range a.To {
			if !strings.HasSuffix(t, "@"+spec.Domain) && !m.setup().SRS {
				res.Notes = append(res.Notes, "mail forwarded to other providers can fail their SPF checks; forwarding works best to addresses on this server (or turn on sender rewriting, SRS, in the mail settings)")
				goto done
			}
		}
	}
done:
	if extra := m.aliasScriptSteps(dom, nd); len(extra) > 0 {
		ss, err := m.syncSteps(replace(all, nd.Domain, nd))
		if err != nil {
			return nil, err
		}
		steps := append([]mutate.Step{m.stateStep(nd, dom)}, ss...)
		return m.finish(res, append(steps, extra...), spec.DryRun, "updated")
	}
	return m.commitDomain(res, dom, nd, all, spec.DryRun, "updated", false)
}

func normalizeAliases(in []Alias, dom *Domain) ([]Alias, error) {
	if len(in) > maxAliases {
		return nil, domains.Invalid(fmt.Sprintf("at most %d aliases per domain", maxAliases))
	}
	boxes := map[string]bool{}
	for _, b := range dom.Mailboxes {
		boxes[addr(b.Local, dom.Domain)] = true
	}
	seen := map[string]bool{}
	out := []Alias{}
	for _, a := range in {
		a.Local = strings.ToLower(strings.TrimSpace(a.Local))
		if a.Local != "*" {
			if err := validLocal(a.Local); err != nil {
				return nil, err
			}
		}
		if seen[a.Local] {
			return nil, domains.Invalid("alias " + a.Local + " is listed twice")
		}
		seen[a.Local] = true
		if len(a.To) == 0 || len(a.To) > maxTargets {
			return nil, domains.Invalid(fmt.Sprintf("an alias forwards to 1-%d addresses", maxTargets))
		}
		var to []string
		dup := map[string]bool{}
		for _, t := range a.To {
			t = strings.ToLower(strings.TrimSpace(t))
			p, err := mail.ParseAddress(t)
			at := strings.LastIndex(t, "@")
			if err != nil || p.Address != t || at < 1 || strings.ContainsAny(t, ", \t\"'\\") || domains.ValidateDomain(t[at+1:]) != nil && !strings.HasPrefix(t[at+1:], "www.") {
				return nil, domains.Invalid(fmt.Sprintf("%q is not a valid e-mail address", t))
			}
			if strings.HasSuffix(t, "@"+dom.Domain) && !boxes[t] && t[:at] != a.Local {
				// a local target must exist (another alias cannot be resolved by the sender checks)
				if !seenLocal(in, t[:at]) {
					return nil, domains.Invalid(fmt.Sprintf("%s has no mailbox or alias on this domain", t))
				}
			}
			if a.Local == "*" && t == "@"+dom.Domain {
				return nil, domains.Invalid("the catch-all cannot forward to itself")
			}
			if !dup[t] {
				dup[t] = true
				to = append(to, t)
			}
		}
		out = append(out, Alias{Local: a.Local, To: to})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Local < out[j].Local })
	return out, nil
}

func seenLocal(in []Alias, local string) bool {
	for _, a := range in {
		if strings.ToLower(strings.TrimSpace(a.Local)) == local {
			return true
		}
	}
	return false
}

// ---- listings ----------------------------------------------------------

// DomainSummary is one line of the mail overview.
type DomainSummary struct {
	Domain    string `json:"domain"`
	User      string `json:"user"`
	Mailboxes int    `json:"mailboxes"`
	Aliases   int    `json:"aliases"`
}

type Overview struct {
	Setup          Setup           `json:"setup"`
	DovecotVersion string          `json:"dovecot_version"`
	Domains        []DomainSummary `json:"domains"`
	// What this server can offer: spam filtering needs rspamd (and Redis),
	// filters and vacation replies Dovecot's Sieve plugin.
	SpamAvailable  bool   `json:"spam_available"`
	SpamProblem    string `json:"spam_problem,omitempty"`
	SieveAvailable bool   `json:"sieve_available"`
	SRSAvailable   bool   `json:"srs_available"`
	// HostRecords: SPF and DKIM for the mail host name (mail sent on this
	// server), published automatically when HostZone is hosted here.
	HostRecords []dns.Record `json:"host_records"`
	HostZone    string       `json:"host_zone,omitempty"`
	// Webmail: whether Roundcube can be offered, and where it is
	WebmailAvailable bool   `json:"webmail_available"`
	WebmailProblem   string `json:"webmail_problem,omitempty"`
	WebmailURL       string `json:"webmail_url,omitempty"`
}

func (m *Manager) Overview() (*Overview, error) {
	s, err := m.loadSetup()
	if err != nil {
		return nil, err
	}
	s.Original, s.MasterAdded = nil, nil
	hr := hostRecords(s)
	ds, err := m.Domains()
	if err != nil {
		return nil, err
	}
	o := &Overview{Setup: s, DovecotVersion: m.DovecotVersion, Domains: []DomainSummary{}, SieveAvailable: m.sieveOn(), SRSAvailable: m.srsAvailable()}
	probe := s
	probe.Spam.Enabled = true
	if err := m.spamChecks(probe); err != nil {
		o.SpamProblem = err.Error()
	} else {
		o.SpamAvailable = true
	}
	if err := m.webmailAvailable(); err != nil {
		o.WebmailProblem = err.Error()
	} else {
		o.WebmailAvailable = true
	}
	o.WebmailURL = WebmailURL(s)
	o.HostRecords = []dns.Record{}
	if s.Enabled && hostSigned(s, ds) {
		o.HostRecords, o.HostZone = hr, m.hostZone(s.Hostname)
	}
	for _, d := range ds {
		o.Domains = append(o.Domains, DomainSummary{Domain: d.Domain, User: d.User, Mailboxes: len(d.Mailboxes), Aliases: len(d.Aliases)})
	}
	return o, nil
}

// DomainView is one mail domain as the panel shows it.
type DomainView struct {
	Domain      string       `json:"domain"`
	User        string       `json:"user"`
	Selector    string       `json:"selector"`
	Mailboxes   []Mailbox    `json:"mailboxes"`
	Aliases     []Alias      `json:"aliases"`
	Records     []dns.Record `json:"records"`
	ZoneHosted  bool         `json:"zone_hosted"`
	Hostname    string       `json:"hostname"`    // what mail clients use: mail.DOMAIN when a certificate covers it
	ServerHost  string       `json:"server_host"` // the server's mail host name (MX)
	SizeLimitMB int          `json:"size_limit_mb"`
	WebmailURL  string       `json:"webmail_url,omitempty"`
	// the site's aliases, and whether they receive mail
	SiteAliases []string      `json:"site_aliases"`
	AliasMail   bool          `json:"alias_mail"`
	AliasZones  []AliasRecord `json:"alias_zones,omitempty"`
}

// View returns a mail domain with mailbox usage and the DNS records it needs.
func (m *Manager) View(domain string) (*DomainView, error) {
	if err := domains.ValidateDomain(domain); err != nil {
		return nil, err
	}
	d, err := m.loadDomain(domain)
	if err != nil {
		return nil, err
	}
	if d == nil {
		return nil, domains.NotFound("mail is not enabled for " + domain)
	}
	s := m.setup()
	v := &DomainView{Domain: d.Domain, User: d.User, Selector: d.Selector, Aliases: d.Aliases, Records: m.records(d, true),
		Hostname: m.ClientHost(s, d.Domain), ServerHost: s.Hostname, SizeLimitMB: s.SizeLimitMB, Mailboxes: []Mailbox{}, WebmailURL: WebmailURL(s)}
	v.ZoneHosted = m.ZoneHosted != nil && m.ZoneHosted(domain)
	v.SiteAliases, v.AliasMail = m.siteAliases()[domain], d.AliasMail
	if v.SiteAliases == nil {
		v.SiteAliases = []string{}
	}
	if d.AliasMail {
		for _, a := range v.SiteAliases {
			v.AliasZones = append(v.AliasZones, AliasRecord{Domain: a, ZoneHosted: m.ZoneHosted != nil && m.ZoneHosted(a), Records: m.aliasRecords()})
		}
	}
	for _, b := range d.Mailboxes {
		b.Hash = ""
		b.Address = addr(b.Local, d.Domain)
		if used, ok := m.usage(d.User, d.Domain, b.Local); ok {
			b.UsedBytes = &used
		}
		v.Mailboxes = append(v.Mailboxes, b)
	}
	return v, nil
}

// usage asks Dovecot for a mailbox's quota usage, or measures its folder.
func (m *Manager) usage(user, domain, local string) (int64, bool) {
	if m.Doveadm != nil {
		ctx, cancel := ctx30()
		defer cancel()
		out, err := m.Run(ctx, m.Doveadm[0], append(append([]string{}, m.Doveadm[1:]...), "-f", "tab", "quota", "get", "-u", addr(local, domain))...)
		if err == nil {
			for _, l := range strings.Split(string(out), "\n") {
				f := strings.Split(l, "\t")
				// Quota name, Type, Value, Limit, %  (Value in KiB for STORAGE)
				if len(f) >= 3 && strings.EqualFold(f[1], "STORAGE") {
					if kb, err := strconv.ParseInt(f[2], 10, 64); err == nil {
						return kb * 1024, true
					}
				}
			}
		}
	}
	var total int64
	err := filepath.WalkDir(m.mailboxHome(user, domain, local), func(_ string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if e.Type().IsRegular() {
			if fi, err := e.Info(); err == nil {
				total += fi.Size()
			}
		}
		return nil
	})
	return total, err == nil
}

// records are the DNS records the domain's mail needs. With managed set,
// they are marked for the zone writer.
func (m *Manager) records(d *Domain, managed bool) []dns.Record {
	s := m.setup()
	tag := ""
	if managed {
		tag = "mail"
	}
	out := []dns.Record{
		{Name: "@", Type: "MX", Priority: 10, Value: s.Hostname, Managed: tag},
		{Name: "@", Type: "TXT", Value: "v=spf1 mx ~all", Managed: tag},
	}
	if d.DKIMPublic != "" {
		out = append(out, dns.Record{Name: d.Selector + "._domainkey", Type: "TXT", Value: "v=DKIM1; k=rsa; p=" + d.DKIMPublic, Managed: tag})
	}
	out = append(out, dns.Record{Name: "_dmarc", Type: "TXT", Value: "v=DMARC1; p=none; adkim=r; aspf=r", Managed: tag})
	// the mail host name inside this very zone needs an address, and so
	// does mail.DOMAIN, which clients can use once a certificate covers it
	if m.ServerIPs != nil {
		v4, v6 := m.ServerIPs()
		labels := []string{"mail"}
		if label, ok := within(s.Hostname, d.Domain); ok && label != "mail" {
			labels = append(labels, label)
		}
		for _, label := range labels {
			if v4 != "" {
				out = append(out, dns.Record{Name: label, Type: "A", Value: v4, Managed: tag})
			}
			if v6 != "" {
				out = append(out, dns.Record{Name: label, Type: "AAAA", Value: v6, Managed: tag})
			}
		}
	}
	return out
}

func within(host, zone string) (string, bool) {
	if host == zone {
		return "@", true
	}
	if strings.HasSuffix(host, "."+zone) {
		return strings.TrimSuffix(host, "."+zone), true
	}
	return "", false
}

// Contrib is the DNS zone writer's hook: the records of a mail domain. It
// reads state from disk only (no locks: it runs inside DNS changes that a
// mail change may have started).
func (m *Manager) Contrib(zone string) []dns.Record {
	s := m.setup()
	if !s.Enabled {
		return nil
	}
	var out []dns.Record
	if d, err := m.loadDomain(zone); err == nil && d != nil {
		out = m.records(d, true)
	} else if _, ok := m.aliasDomainOf(zone); ok {
		out = m.aliasRecords()
	}
	ds, _ := m.Domains()
	return append(out, hostRecordsIn(s, zone, ds)...)
}

// ---- helpers -----------------------------------------------------------

func removeIfExists(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func writeAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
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
