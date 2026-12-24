package vimport

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/certs"
	"github.com/sadorect/mycpanel/agent/internal/dns"
	"github.com/sadorect/mycpanel/agent/internal/domains"
)

type Database struct {
	Engine string `json:"engine"` // mysql, postgresql
	Source string `json:"source"` // the name on the Virtualmin server
	Name   string `json:"name"`   // proposed name here
	Size   int64  `json:"size"`
	file   string
}

type Cert struct {
	Names    []string  `json:"names"`
	NotAfter time.Time `json:"not_after"`
	HasKey   bool      `json:"has_key"`
	HasChain bool      `json:"has_chain"`
	Expired  bool      `json:"expired"`
	// Installable: it passes the checks of an uploaded certificate, so the
	// import can install it (Problem says why not). Trusted: browsers
	// accept it (Virtualmin's default self-signed certificates are not).
	Installable bool   `json:"installable"`
	Trusted     bool   `json:"trusted"`
	Problem     string `json:"problem,omitempty"`
	Issuer      string `json:"issuer,omitempty"`
}

type Job struct {
	Schedule string `json:"schedule"`
	Command  string `json:"command"`
}

type Domain struct {
	Domain string `json:"domain"`
	// Kind: server, sub-server (own site in the owner's account),
	// subdomain (Virtualmin's older kind, files inside the parent's
	// public_html), alias.
	Kind           string     `json:"kind"`
	Parent         string     `json:"parent,omitempty"`
	VirtualminUser string     `json:"virtualmin_user"`
	WebDir         string     `json:"web_dir"`
	PHP            bool       `json:"php"`
	PHPMode        string     `json:"php_mode,omitempty"`
	Databases      []Database `json:"databases"`
	Files          int        `json:"files"`
	Bytes          int64      `json:"bytes"`
	Cert           *Cert      `json:"cert,omitempty"`
	Cron           []Job      `json:"cron,omitempty"`
	Aliases        []string   `json:"aliases,omitempty"`
	Mail           bool       `json:"mail"`
	DNS            bool       `json:"dns"`
	// what comes along: mailbox addresses, forwarders, zone records
	Mailboxes   []string `json:"mailboxes,omitempty"`
	Forwarders  int      `json:"forwarders,omitempty"`
	ZoneRecords int      `json:"zone_records,omitempty"`
	Exists      bool     `json:"exists"`
	Import      bool     `json:"import"`
	Notes       []string `json:"notes,omitempty"`

	settings  map[string]string
	home      string // its home on the Virtualmin server
	unit      string // where its home data is in the backup ("" = none)
	sourceDoc string

	mailUsers   []vmUser
	mailAliases []vmAlias
	plain       map[string]string
	dkim        string
	zone        string
}

type Account struct {
	VirtualminUser string   `json:"virtualmin_user"`
	User           string   `json:"user"` // proposed system user here
	Domains        []string `json:"domains"`
}

type Analysis struct {
	ID       string    `json:"id"`
	File     string    `json:"file"`
	Size     int64     `json:"size"`
	Accounts []Account `json:"accounts"`
	Domains  []Domain  `json:"domains"`
	Notes    []string  `json:"notes,omitempty"`
	At       time.Time `json:"analyzed_at"`
	// Rules says which part of which home goes to which site (kept for apply).
	Rules []Rule `json:"rules"`
	// OwnHome is the domain whose home is the top level of the archive.
	OwnHome string `json:"own_home,omitempty"`
}

// Rule maps home data: entries of Unit under Prefix go to Domain's site
// directory under Target (longest prefix wins).
type Rule struct {
	Unit   string `json:"unit"`
	Prefix string `json:"prefix"`
	Domain string `json:"domain"`
	Target string `json:"target"`
}

// Top-level items of a Virtualmin home that are not site files: logs,
// mail (homes/, Maildir), Virtualmin's PHP wrappers and settings.
var excludedTop = map[string]bool{
	"logs": true, "homes": true, "Maildir": true, "tmp": true, "etc": true, "fcgi-bin": true,
	".backup": true, ".virtualmin-src": true, "virtualmin-backup": true, ".ssh": true, ".usermin": true,
	".spamassassin": true, ".procmailrc": true, ".tmp": true, ".cache": true,
}

const maxFeatureFile = 4 << 20

// readSmall reads a feature file that should be small.
func readSmall(e *entry) string {
	if e.r == nil {
		return ""
	}
	b, _ := io.ReadAll(io.LimitReader(e.r, maxFeatureFile))
	return string(b)
}

// parseSettings reads DOMAIN_virtualmin: key=value lines (Webmin's format).
func parseSettings(s string) map[string]string {
	out := map[string]string{}
	for _, l := range strings.Split(s, "\n") {
		if k, v, ok := strings.Cut(strings.TrimRight(l, "\r"), "="); ok && k != "" && !strings.HasPrefix(k, "#") {
			out[k] = v
		}
	}
	return out
}

var (
	docRootRe  = regexp.MustCompile(`(?im)^\s*DocumentRoot\s+"?([^"\s]+)"?`)
	aliasRe    = regexp.MustCompile(`(?im)^\s*ServerAlias\s+(.+)$`)
	directRe   = regexp.MustCompile(`(?im)^\s*(Rewrite\w+|Redirect\w*|Header|Alias|ScriptAlias|ProxyPass\w*|SetEnv\w*|php_\w+|<Location|<Files)\b`)
	cronLineRe = regexp.MustCompile(`^(@\w+|\S+\s+\S+\s+\S+\s+\S+\s+\S+)\s+(.+)$`)
	cronEnvRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	webDirRe   = regexp.MustCompile(`^[a-z0-9_-]{1,32}(/[a-z0-9_-]{1,32}){0,3}$`)
)

func parseCert(certPEM, key, chain string) *Cert {
	c := &Cert{HasKey: strings.Contains(key, "PRIVATE KEY") || strings.Contains(certPEM, "PRIVATE KEY"), HasChain: strings.Contains(chain, "CERTIFICATE")}
	rest := []byte(certPEM)
	for {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			continue
		}
		x, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			continue
		}
		c.Names = append([]string{}, x.DNSNames...)
		if len(c.Names) == 0 && x.Subject.CommonName != "" {
			c.Names = []string{x.Subject.CommonName}
		}
		c.NotAfter = x.NotAfter
		c.Expired = time.Now().After(x.NotAfter)
		break
	}
	return c
}

// certRoots are the roots an existing certificate must chain to for it to
// count as trusted (nil: the system's). Tests replace it.
var certRoots *x509.CertPool

// pemBlocks returns the PEM blocks of s whose type contains want, re-encoded.
func pemBlocks(s, want string) string {
	var out []byte
	rest := []byte(s)
	for {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			return string(out)
		}
		if strings.Contains(b.Type, want) {
			out = append(out, pem.EncodeToMemory(b)...)
		}
	}
}

// certUpload is a site's existing certificate in the form an upload takes:
// the certificate and its chain, and the key (Virtualmin may keep the key
// in the certificate file).
func certUpload(st map[string]string) (certPEM, keyPEM string) {
	certPEM = pemBlocks(st["__ssl_cert"], "CERTIFICATE") + pemBlocks(st["__ssl_ca"], "CERTIFICATE")
	keyPEM = pemBlocks(st["__ssl_key"], "PRIVATE KEY")
	if keyPEM == "" {
		keyPEM = pemBlocks(st["__ssl_cert"], "PRIVATE KEY")
	}
	return certPEM, keyPEM
}

// checkCert applies the checks of an uploaded certificate to c.
func checkCert(c *Cert, domain string, st map[string]string, now time.Time) {
	certPEM, keyPEM := certUpload(st)
	up, err := certs.ParseUpload([]byte(certPEM), []byte(keyPEM), domain, now, certRoots)
	if err != nil {
		c.Problem = err.Error()
		return
	}
	c.Installable, c.Trusted, c.Issuer = true, up.Trusted, up.Info.Issuer
}

func parseCron(s string) []Job {
	var jobs []Job
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") || cronEnvRe.MatchString(l) {
			continue
		}
		if m := cronLineRe.FindStringSubmatch(l); m != nil {
			jobs = append(jobs, Job{Schedule: m[1], Command: m[2]})
		}
	}
	return jobs
}

// scan is one pass over the backup collecting everything the plan needs.
type scan struct {
	doms  map[string]*Domain
	homes map[string]*homeStats // by unit
	files map[string]string     // feature file -> domain (db dumps, for apply)
}

type homeStats struct {
	files int
	bytes int64
	top   map[string]bool
	subs  map[string]bool // first components under domains/ and public_html/
	// files and bytes under each of those (sites taken from a parent's home)
	subFiles map[string]int
	subBytes map[string]int64
}

func (s *scan) dom(name string) *Domain {
	d := s.doms[name]
	if d == nil {
		d = &Domain{Domain: name, Databases: []Database{}, settings: map[string]string{}}
		s.doms[name] = d
	}
	return d
}

func (s *scan) visit(unit string, e *entry) error {
	if unit == unitFeature {
		dom, feature, _ := featureOf(e.name)
		d := s.dom(dom)
		switch {
		case feature == "virtualmin":
			d.settings = parseSettings(readSmall(e))
		case feature == "web":
			d.sourceDoc = readSmall(e)
		case feature == "ssl_cert", feature == "ssl_key", feature == "ssl_ca":
			d.settings["__"+feature] = readSmall(e)
		case feature == "cron":
			d.Cron = parseCron(readSmall(e))
		case strings.HasPrefix(feature, "mysql_"):
			d.Databases = append(d.Databases, Database{Engine: "mysql", Source: strings.TrimPrefix(feature, "mysql_"), Size: e.size, file: e.name})
		case strings.HasPrefix(feature, "postgres_"):
			d.Databases = append(d.Databases, Database{Engine: "postgresql", Source: strings.TrimPrefix(feature, "postgres_"), Size: e.size, file: e.name})
		case feature == "mail_users":
			d.Mail, d.mailUsers = true, parseMailUsers(readSmall(e))
		case feature == "mail_aliases":
			d.Mail, d.mailAliases = true, parseMailAliases(readSmall(e))
		case feature == "mail_plainpass":
			d.plain = parseWebminFile(readSmall(e))
		case feature == "mail_domdkim":
			d.dkim = strings.TrimSpace(readSmall(e))
		case strings.HasPrefix(feature, "mail"):
			d.Mail = true
		case feature == "dns":
			d.DNS, d.zone = true, readSmall(e)
		case strings.HasPrefix(feature, "dns"):
			d.DNS = true
		case feature == "dir":
			d.settings["__dir"] = "1"
		}
		return nil
	}
	h := s.homes[unit]
	if h == nil {
		h = &homeStats{top: map[string]bool{}, subs: map[string]bool{}, subFiles: map[string]int{}, subBytes: map[string]int64{}}
		s.homes[unit] = h
	}
	parts := strings.SplitN(e.name, "/", 3)
	h.top[parts[0]] = true
	if len(parts) > 1 && (parts[0] == "domains" || parts[0] == "public_html") {
		h.subs[parts[0]+"/"+parts[1]] = true
	}
	if e.kind == 'f' {
		h.files++
		h.bytes += e.size
		if len(parts) > 2 && (parts[0] == "public_html" || parts[0] == "domains" && !excludedTop[strings.SplitN(parts[2], "/", 2)[0]]) {
			h.subFiles[parts[0]+"/"+parts[1]]++
			h.subBytes[parts[0]+"/"+parts[1]] += e.size
		}
	}
	return nil
}

// Analyze reads the whole backup and proposes a plan. Existing reports
// whether a domain is already a mycpanel site; userTaken whether a system
// user name is in use (not counting this import's own proposals);
// dbTaken whether a database name is.
func Analyze(ctx context.Context, file string, existing func(string) bool, userTaken func(string) bool, dbTaken func(engine, name string) bool) (*Analysis, error) {
	s := &scan{doms: map[string]*Domain{}, homes: map[string]*homeStats{}, files: map[string]string{}}
	if err := walk(ctx, file, s.visit); err != nil {
		return nil, err
	}
	a := &Analysis{Accounts: []Account{}, Domains: []Domain{}, Rules: []Rule{}, At: time.Now().UTC()}
	if len(s.doms) == 0 {
		a.Notes = append(a.Notes, "no Virtualmin domains found in this file (no DOMAIN_virtualmin settings)")
		return a, nil
	}
	// the home of a per-domain archive belongs to the domain marked with
	// DOMAIN_dir in its .backup (or the only domain)
	if _, ok := s.homes[unitOwnHome]; ok {
		owner := ""
		for name, d := range s.doms {
			if d.settings["__dir"] == "1" && s.homes[unitOwnHome+name] == nil {
				if owner != "" {
					owner = "?"
					break
				}
				owner = name
			}
		}
		if owner == "" && len(s.doms) == 1 {
			for name := range s.doms {
				owner = name
			}
		}
		if owner != "" && owner != "?" {
			s.homes[unitOwnHome+owner] = s.homes[unitOwnHome]
			delete(s.homes, unitOwnHome)
			a.OwnHome = owner
		} else {
			a.Notes = append(a.Notes, "some home files could not be matched to a domain and are not imported")
		}
	}
	byID := map[string]string{}
	for name, d := range s.doms {
		if d.settings["dom"] == "" {
			d.Notes = append(d.Notes, "no settings file (DOMAIN_virtualmin) in the backup: not imported")
			continue
		}
		if id := d.settings["id"]; id != "" {
			byID[id] = name
		}
	}
	names := make([]string, 0, len(s.doms))
	for n := range s.doms {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		d := s.doms[name]
		st := d.settings
		if st["dom"] == "" {
			a.Domains = append(a.Domains, *d)
			continue
		}
		d.VirtualminUser = st["user"]
		d.home = strings.TrimRight(st["home"], "/")
		d.PHPMode = st["php_mode"]
		d.PHP = st["web"] == "1" || st["web"] == "" || d.PHPMode != ""
		if d.PHPMode == "" && st["web"] == "0" {
			d.PHP = false
		}
		switch {
		case st["alias"] != "":
			d.Kind, d.Parent = "alias", byID[st["alias"]]
		case st["subdom"] != "":
			d.Kind, d.Parent = "subdomain", byID[st["subdom"]]
		case st["parent"] != "":
			d.Kind, d.Parent = "sub-server", byID[st["parent"]]
		default:
			d.Kind = "server"
		}
		if (d.Kind == "sub-server" || d.Kind == "subdomain") && d.Parent == "" {
			d.Notes = append(d.Notes, "its parent server is not in this backup: imported as its own account")
			d.Kind = "server"
		}
		if d.sourceDoc != "" {
			if m := docRootRe.FindStringSubmatch(d.sourceDoc); m != nil {
				doc := strings.TrimRight(m[1], "/")
				if rel, ok := strings.CutPrefix(doc, d.home+"/public_html/"); ok && webDirRe.MatchString(rel) {
					d.WebDir = rel
				}
			}
			for _, m := range aliasRe.FindAllStringSubmatch(d.sourceDoc, -1) {
				for _, al := range strings.Fields(m[1]) {
					// www. is served with every name here
					al = strings.TrimPrefix(strings.ToLower(al), "www.")
					if al != name && !strings.HasPrefix(al, "mail.") && !strings.HasPrefix(al, "webmail.") && !strings.HasPrefix(al, "admin.") && !strings.HasPrefix(al, "autoconfig.") && !strings.HasPrefix(al, "autodiscover.") {
						d.Aliases = append(d.Aliases, al)
					}
				}
			}
			if n := len(directRe.FindAllString(d.sourceDoc, -1)); n > 0 {
				d.Notes = append(d.Notes, "the Apache configuration has custom directives (rewrites, redirects, headers...) that are not carried over; .htaccess files are copied, but only read on Apache when an administrator turns them on for the site (Redirects & access)")
			}
		}
		if c := st["__ssl_cert"]; c != "" {
			d.Cert = parseCert(c, st["__ssl_key"], st["__ssl_ca"])
			checkCert(d.Cert, name, st, time.Now())
			switch {
			case !d.Cert.Installable:
				d.Notes = append(d.Notes, "its SSL certificate cannot be used here ("+d.Cert.Problem+"): enable HTTPS (Let's Encrypt) after the import")
			case !d.Cert.Trusted:
				d.Notes = append(d.Notes, "its SSL certificate is not trusted by browsers (self-signed or a private CA): it is installed only if you tick it; Let's Encrypt is the better choice once DNS points here")
			default:
				d.Notes = append(d.Notes, "its SSL certificate is installed with the site unless you untick it (as an uploaded certificate: not renewed here, so switch to Let's Encrypt once DNS points here)")
			}
		}
		if d.Mail {
			d.Notes = append(d.Notes, "has mail: mailboxes are imported with mail support (roadmap step 13)")
		}
		if d.DNS {
			d.Notes = append(d.Notes, "has a DNS zone: imported with DNS support (roadmap step 13)")
		}
		if d.PHPMode == "mod_php" {
			d.Notes = append(d.Notes, "used mod_php: PHP runs as the site's own user here (PHP-FPM); check file permissions the app relies on")
		}
		// databases listed in the settings but missing from the backup
		listed := strings.Fields(st["db_mysql"] + " " + st["db_postgres"])
		for _, db := range listed {
			found := false
			for _, x := range d.Databases {
				found = found || x.Source == db
			}
			if !found {
				d.Notes = append(d.Notes, "database "+db+" is not in this backup")
			}
		}
		d.Exists = existing(name)
		d.Import = d.Kind != "alias" && !d.Exists
		if d.Exists {
			d.Notes = append(d.Notes, "already a site here: not imported")
		}
	}
	// Virtualmin alias domains become aliases of the site they point at
	for _, name := range names {
		d := s.doms[name]
		if d.Kind != "alias" {
			continue
		}
		if p := s.doms[d.Parent]; d.Parent != "" && p != nil && p.Kind != "alias" {
			p.Aliases = append(p.Aliases, name)
			d.Notes = append(d.Notes, "served as an alias of "+d.Parent+" when that site is imported")
		} else {
			d.Notes = append(d.Notes, "the site it points at is not in this backup: add it as an alias of that site by hand")
		}
	}
	for _, name := range names {
		d := s.doms[name]
		if len(d.Aliases) == 0 || d.Kind == "alias" {
			continue
		}
		var kept, bad []string
		for _, al := range d.Aliases {
			if al == name || domains.ValidateDomain(al) != nil {
				bad = append(bad, al)
				continue
			}
			kept = append(kept, al)
		}
		if len(kept) > domains.MaxAliases {
			d.Notes = append(d.Notes, fmt.Sprintf("only the first %d aliases are imported (the limit per site)", domains.MaxAliases))
			kept = kept[:domains.MaxAliases]
		}
		d.Aliases, _ = domains.NormalizeAliases(name, kept)
		var taken []string
		for _, al := range d.Aliases {
			if existing(al) {
				taken = append(taken, al)
			}
		}
		if len(d.Aliases) > 0 {
			d.Notes = append(d.Notes, "also serves "+strings.Join(d.Aliases, ", ")+": imported as aliases of the site (each with its www.)")
		}
		if len(bad) > 0 {
			d.Notes = append(d.Notes, "these names are not valid aliases here and are left out: "+strings.Join(bad, ", "))
		}
		if len(taken) > 0 {
			d.Notes = append(d.Notes, strings.Join(taken, ", ")+" already a site here: the import leaves them out")
		}
	}
	// accounts: a server and its sub-servers and subdomains share one
	taken := map[string]bool{}
	accountOf := map[string]int{}
	var order []string
	for _, name := range names {
		if d := s.doms[name]; d.Kind == "server" {
			order = append(order, name)
		}
	}
	for _, name := range order {
		d := s.doms[name]
		user := proposeUser(d.VirtualminUser, name, func(u string) bool { return taken[u] || userTaken(u) || domains.ValidateUser(u) != nil })
		taken[user] = true
		accountOf[name] = len(a.Accounts)
		a.Accounts = append(a.Accounts, Account{VirtualminUser: d.VirtualminUser, User: user, Domains: []string{name}})
	}
	rootOf := func(name string) string {
		for i := 0; i < 5; i++ {
			d := s.doms[name]
			if d == nil || d.Parent == "" || d.Kind == "server" {
				return name
			}
			name = d.Parent
		}
		return name
	}
	for _, name := range names {
		d := s.doms[name]
		if d.Kind == "sub-server" || d.Kind == "subdomain" || d.Kind == "alias" && d.Parent != "" {
			if i, ok := accountOf[rootOf(name)]; ok && d.Kind != "alias" {
				a.Accounts[i].Domains = append(a.Accounts[i].Domains, name)
			}
		}
	}
	// databases: <user>_<old name>, unique
	dbUsed := map[string]bool{}
	for _, acc := range a.Accounts {
		for _, name := range acc.Domains {
			d := s.doms[name]
			for i := range d.Databases {
				d.Databases[i].Name = ProposeDB(acc.User, d.VirtualminUser, d.Databases[i].Source, func(n string) bool {
					return dbUsed[d.Databases[i].Engine+":"+n] || dbTaken(d.Databases[i].Engine, n)
				})
				dbUsed[d.Databases[i].Engine+":"+d.Databases[i].Name] = true
			}
		}
	}
	// where each site's files come from
	for _, name := range names {
		d := s.doms[name]
		unit := unitOwnHome + name
		if h := s.homes[unit]; h != nil {
			d.unit = unit
			a.Rules = append(a.Rules, Rule{Unit: unit, Prefix: "", Domain: name, Target: ""})
		}
	}
	for _, name := range names {
		d := s.doms[name]
		if d.Parent == "" || d.Kind == "alias" {
			continue
		}
		p := s.doms[d.Parent]
		if p == nil || p.unit == "" {
			continue
		}
		label := strings.TrimSuffix(name, "."+d.Parent)
		switch {
		case d.Kind == "subdomain" && d.unit == "" && s.homes[p.unit].subs["public_html/"+label]:
			d.unit = p.unit
			a.Rules = append(a.Rules, Rule{Unit: p.unit, Prefix: "public_html/" + label + "/", Domain: name, Target: "public_html/"})
		case d.Kind == "sub-server" && d.unit == "" && s.homes[p.unit].subs["domains/"+name]:
			d.unit = p.unit
			a.Rules = append(a.Rules, Rule{Unit: p.unit, Prefix: "domains/" + name + "/", Domain: name, Target: ""})
		case d.Kind == "subdomain" && d.unit == "":
			// files live inside the parent's public_html and come with it
		}
	}
	for _, name := range names {
		d := s.doms[name]
		if d.unit != "" {
			h := s.homes[d.unit]
			if d.unit == unitOwnHome+name {
				d.Files, d.Bytes = h.files, h.bytes
			} else {
				for _, r := range a.Rules {
					if r.Domain == name && r.Unit == d.unit {
						key := strings.TrimSuffix(r.Prefix, "/")
						d.Files, d.Bytes = h.subFiles[key], h.subBytes[key]
					}
				}
			}
			if !h.top["public_html"] && d.unit == unitOwnHome+name {
				d.Notes = append(d.Notes, "no public_html in its home: the site starts empty")
			}
		} else if d.Kind != "alias" && d.settings["dom"] != "" {
			d.Notes = append(d.Notes, "its files are not in this backup (back up with the home directory feature): the site starts empty")
		}
		if d.Kind == "sub-server" && d.unit != "" && d.unit != unitOwnHome+name {
			d.Notes = append(d.Notes, "files taken from "+d.Parent+"'s home (domains/"+name+")")
		}
		a.Domains = append(a.Domains, *d)
	}
	// what of the mail and zones can come along (counted on the final list)
	for i := range a.Domains {
		d := &a.Domains[i]
		if d.Kind == "alias" {
			continue
		}
		var recs []dns.Record
		if d.zone != "" {
			recs, _, _ = dns.ParseZone(d.zone, d.Domain)
			d.ZoneRecords = len(recs)
		}
		if len(d.mailUsers) > 0 || len(d.mailAliases) > 0 {
			exp, _, _ := mailFor(a, *d, "x", false, recs)
			for _, b := range exp.Domain.Mailboxes {
				d.Mailboxes = append(d.Mailboxes, b.Local+"@"+d.Domain)
			}
			d.Forwarders = len(exp.Domain.Aliases)
		}
	}
	return a, nil
}

var userClean = regexp.MustCompile(`[^a-z0-9]`)

// proposeUser turns a Virtualmin user (or the domain) into a valid,
// unused system user name: 3-16 lowercase letters/digits, starting with a
// letter.
func proposeUser(vuser, domain string, taken func(string) bool) string {
	base := userClean.ReplaceAllString(strings.ToLower(vuser), "")
	if base == "" {
		base = userClean.ReplaceAllString(strings.ToLower(strings.SplitN(domain, ".", 2)[0]), "")
	}
	base = strings.TrimLeft(base, "0123456789")
	if len(base) < 3 {
		base += "site"
	}
	if len(base) > 16 {
		base = base[:16]
	}
	cand := base
	for i := 2; taken(cand); i++ {
		suffix := itoa(i)
		b := base
		if len(b)+len(suffix) > 16 {
			b = b[:16-len(suffix)]
		}
		cand = b + suffix
	}
	return cand
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	s := ""
	for ; i > 0; i /= 10 {
		s = string(rune('0'+i%10)) + s
	}
	return s
}

var dbClean = regexp.MustCompile(`[^a-z0-9]+`)

// ProposeDB names an imported database <user>_<old name> (the old
// account prefix dropped), at most 32 characters, unused.
func ProposeDB(user, vuser, source string, taken func(string) bool) string {
	s := dbClean.ReplaceAllString(strings.ToLower(source), "_")
	s = strings.Trim(s, "_")
	if p := dbClean.ReplaceAllString(strings.ToLower(vuser), "_"); p != "" {
		if rest, ok := strings.CutPrefix(s, p+"_"); ok && rest != "" {
			s = rest
		}
	}
	if s == "" {
		s = "db"
	}
	if room := 32 - len(user) - 1; len(s) > room {
		s = strings.Trim(s[:room], "_")
	}
	cand := user + "_" + s
	for i := 2; taken(cand); i++ {
		suffix := "_" + itoa(i)
		b := s
		if len(user)+1+len(b)+len(suffix) > 32 {
			b = strings.Trim(b[:32-len(user)-1-len(suffix)], "_")
		}
		cand = user + "_" + b + suffix
	}
	return cand
}

// pathUnder reports whether name is prefix itself or inside it.
func pathUnder(name, prefix string) bool {
	return prefix == "" || name+"/" == prefix || strings.HasPrefix(name, prefix)
}
