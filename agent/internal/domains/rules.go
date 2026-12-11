package domains

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/sadorect/mycpanel/agent/internal/certs"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// Rules are a site's own web settings: redirects, the preferred host
// name, password-protected folders and custom error pages. Every value is
// validated against a strict pattern before it reaches a template.
type Rules struct {
	// Canonical: "" (both), "www" (www.DOMAIN) or "bare" (DOMAIN): the
	// other form is redirected.
	Canonical  string            `json:"canonical,omitempty"`
	Redirects  []Redirect        `json:"redirects,omitempty"`
	Protected  []Protected       `json:"protected,omitempty"`
	ErrorPages map[string]string `json:"error_pages,omitempty"` // "404" -> "/404.html"
}

// Redirect sends a path elsewhere.
type Redirect struct {
	From string `json:"from"` // /old
	To   string `json:"to"`   // /new or https://example.com/new
	Code int    `json:"code"` // 301 or 302
	// Prefix: /old/anything goes to TO/anything as well.
	Prefix bool `json:"prefix"`
}

// Protected is a folder that needs a user name and password.
type Protected struct {
	Path  string          `json:"path"`
	Realm string          `json:"realm"`
	Users []ProtectedUser `json:"users"`
}

// ProtectedUser: Password is set only in requests ("" keeps the current
// one); the record keeps names, the hashes live in the password file.
type ProtectedUser struct {
	Name     string `json:"name"`
	Password string `json:"password,omitempty"`
}

var (
	rulePathRe  = regexp.MustCompile(`^/(?:[A-Za-z0-9._~%-]+(?:/[A-Za-z0-9._~%-]+)*)?$`)
	ruleLocalRe = regexp.MustCompile(`^/[A-Za-z0-9._~%/-]*(?:\?[A-Za-z0-9._~%=&/-]*)?$`)
	ruleURLRe   = regexp.MustCompile(`^https?://[A-Za-z0-9.-]+(?::[0-9]{1,5})?(?:/[A-Za-z0-9._~%/-]*)?(?:\?[A-Za-z0-9._~%=&/-]*)?$`)
	realmRe     = regexp.MustCompile(`^[A-Za-z0-9 ._-]{1,60}$`)
	authUserRe  = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)
	errorCodes  = map[string]bool{"400": true, "401": true, "403": true, "404": true, "405": true, "410": true, "429": true, "500": true, "502": true, "503": true, "504": true}
)

// Limits on how many rules a site may have.
const (
	maxRedirects = 200
	maxProtected = 50
	maxAuthUsers = 100
)

func reservedPath(p string) bool {
	return p == "/.well-known" || strings.HasPrefix(p, "/.well-known/")
}

func checkRulePath(what, p string) (string, error) {
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	if !rulePathRe.MatchString(p) || strings.Contains(p, "/../") || strings.HasSuffix(p, "/..") || strings.Contains(p, "/./") {
		return "", invalid(fmt.Sprintf("%s %q is not a valid path (like /old-page)", what, p))
	}
	if reservedPath(p) {
		return "", invalid(what + " cannot be under /.well-known (certificate checks use it)")
	}
	return p, nil
}

// normalizeRules validates r and puts it in a stable order.
func normalizeRules(r Rules) (Rules, error) {
	out := Rules{Canonical: r.Canonical}
	if r.Canonical != "" && r.Canonical != "www" && r.Canonical != "bare" {
		return out, invalid("preferred host must be empty, www or bare")
	}
	if len(r.Redirects) > maxRedirects {
		return out, invalid(fmt.Sprintf("at most %d redirects", maxRedirects))
	}
	seen := map[string]bool{}
	for _, rd := range r.Redirects {
		from, err := checkRulePath("redirect source", rd.From)
		if err != nil {
			return out, err
		}
		if from == "/" && rd.Prefix {
			return out, invalid("to send the whole site elsewhere, redirect / without \"and everything below\" or point the domain's DNS elsewhere")
		}
		if seen[from] {
			return out, invalid("two redirects for " + from)
		}
		seen[from] = true
		if rd.Code == 0 {
			rd.Code = 301
		}
		if rd.Code != 301 && rd.Code != 302 {
			return out, invalid("redirect code must be 301 (permanent) or 302 (temporary)")
		}
		to := strings.TrimSpace(rd.To)
		if len(to) > 2000 || strings.HasPrefix(to, "//") || !(ruleLocalRe.MatchString(to) || ruleURLRe.MatchString(to)) {
			return out, invalid(fmt.Sprintf("redirect target %q must be a path (/new) or an http(s) address, without spaces or quotes", rd.To))
		}
		if rd.Prefix && strings.Contains(to, "?") {
			return out, invalid("a redirect of everything below " + from + " cannot have a ? in its target")
		}
		if to == from {
			return out, invalid("redirect " + from + " points to itself")
		}
		out.Redirects = append(out.Redirects, Redirect{From: from, To: to, Code: rd.Code, Prefix: rd.Prefix})
	}
	// longest first: the most specific rule wins in both servers
	sort.SliceStable(out.Redirects, func(i, j int) bool { return len(out.Redirects[i].From) > len(out.Redirects[j].From) })

	if len(r.Protected) > maxProtected {
		return out, invalid(fmt.Sprintf("at most %d protected folders", maxProtected))
	}
	seen = map[string]bool{}
	for _, p := range r.Protected {
		path, err := checkRulePath("protected folder", p.Path)
		if err != nil {
			return out, err
		}
		if seen[path] {
			return out, invalid(path + " is protected twice")
		}
		seen[path] = true
		realm := strings.TrimSpace(p.Realm)
		if realm == "" {
			realm = "Restricted area"
		}
		if !realmRe.MatchString(realm) {
			return out, invalid("the name shown at the password prompt may use letters, digits, spaces, . _ - (up to 60)")
		}
		if len(p.Users) == 0 {
			return out, invalid(path + " needs at least one user")
		}
		if len(p.Users) > maxAuthUsers {
			return out, invalid(fmt.Sprintf("at most %d users per folder", maxAuthUsers))
		}
		names := map[string]bool{}
		var users []ProtectedUser
		for _, u := range p.Users {
			if !authUserRe.MatchString(u.Name) {
				return out, invalid(fmt.Sprintf("user name %q may use letters, digits, . _ @ - (up to 64)", u.Name))
			}
			if names[u.Name] {
				return out, invalid(u.Name + " is listed twice for " + path)
			}
			names[u.Name] = true
			if u.Password != "" && (len(u.Password) < 8 || len(u.Password) > 72) {
				return out, invalid("passwords need 8 to 72 characters")
			}
			users = append(users, u)
		}
		sort.Slice(users, func(i, j int) bool { return users[i].Name < users[j].Name })
		out.Protected = append(out.Protected, Protected{Path: path, Realm: realm, Users: users})
	}
	// shortest first: in nginx the last match wins (the most specific)
	sort.SliceStable(out.Protected, func(i, j int) bool { return len(out.Protected[i].Path) < len(out.Protected[j].Path) })

	for code, page := range r.ErrorPages {
		if !errorCodes[code] {
			return out, invalid("no custom page for status " + code + " (allowed: 400 401 403 404 405 410 429 500 502 503 504)")
		}
		if page == "" {
			continue
		}
		p, err := checkRulePath("error page", page)
		if err != nil || p == "/" {
			return out, invalid(fmt.Sprintf("error page %q must be a file of the site, like /404.html", page))
		}
		if out.ErrorPages == nil {
			out.ErrorPages = map[string]string{}
		}
		out.ErrorPages[code] = p
	}
	return out, nil
}

// ---- rendering ---------------------------------------------------------

// vhostRules is what the templates get.
type vhostRules struct {
	Canonical  string
	Redirects  []Redirect
	Protected  []vhostAuth
	ErrorPages []vhostErrorPage
}

type vhostAuth struct {
	Path, Realm, File string
}

// Regex is the path and everything below it (nginx and Apache PCRE);
// / protects the whole site except Let's Encrypt's checks.
func (a vhostAuth) Regex() string {
	if a.Path == "/" {
		return `^/(?!\.well-known/acme-challenge/)`
	}
	return "^" + regexp.QuoteMeta(a.Path) + "(?:/|$)"
}

type vhostErrorPage struct {
	Code string
	Page string
}

// RegexFrom: the exact path for Apache's RedirectMatch.
func (r Redirect) RegexFrom() string { return "^" + regexp.QuoteMeta(r.From) + "$" }

// RegexBelow: everything below the path, the rest captured.
func (r Redirect) RegexBelow() string { return "^" + regexp.QuoteMeta(r.From) + "/(.*)$" }

// ExactTarget keeps the query string unless the target has its own.
func (r Redirect) ExactTarget() string {
	if strings.Contains(r.To, "?") {
		return r.To
	}
	return r.To + "$is_args$args"
}

// RegexPath is the path, quoted for a regex.
func (r Redirect) RegexPath() string { return regexp.QuoteMeta(r.From) }

// ToBase is the target without a trailing slash, for prefix redirects.
func (r Redirect) ToBase() string { return strings.TrimRight(r.To, "/") }

// Permanent says whether nginx's rewrite should use "permanent".
func (r Redirect) Permanent() bool { return r.Code == 301 }

func (m *Manager) authFile(domain, path string) string {
	h := sha256.Sum256([]byte(path))
	return filepath.Join(m.AuthDir, domain, hex.EncodeToString(h[:8]))
}

func (m *Manager) renderRules(r Record) vhostRules {
	var v vhostRules
	if r.Rules == nil {
		return v
	}
	v.Canonical, v.Redirects = r.Rules.Canonical, r.Rules.Redirects
	for _, p := range r.Rules.Protected {
		v.Protected = append(v.Protected, vhostAuth{Path: p.Path, Realm: p.Realm, File: m.authFile(r.Domain, p.Path)})
	}
	codes := make([]string, 0, len(r.Rules.ErrorPages))
	for c := range r.Rules.ErrorPages {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	for _, c := range codes {
		v.ErrorPages = append(v.ErrorPages, vhostErrorPage{Code: c, Page: r.Rules.ErrorPages[c]})
	}
	return v
}

// ---- password files ------------------------------------------------------

// readAuthFile returns the user -> hash lines of a password file.
func readAuthFile(path string) map[string]string {
	out := map[string]string{}
	b, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, l := range strings.Split(string(b), "\n") {
		if name, hash, ok := strings.Cut(l, ":"); ok {
			out[name] = hash
		}
	}
	return out
}

// HashPassword makes a bcrypt hash both nginx (libxcrypt) and Apache read.
func HashPassword(pw string) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(pw), 10)
	if err != nil {
		return "", err
	}
	return "$2y$" + strings.TrimPrefix(string(h), "$2a$"), nil
}

// authSteps writes the password files of the new rules and removes those
// no longer used; Undo puts the previous files back.
func (m *Manager) authSteps(domain string, old, updated *Rules) ([]mutate.Step, error) {
	if m.AuthDir == "" {
		if updated != nil && len(updated.Protected) > 0 {
			return nil, invalid("password-protected folders are not available on this agent")
		}
		return nil, nil
	}
	dir := filepath.Join(m.AuthDir, domain)
	files := map[string][]byte{} // path -> content, nil = remove
	if old != nil {
		for _, p := range old.Protected {
			files[m.authFile(domain, p.Path)] = nil
		}
	}
	if updated != nil {
		for i, p := range updated.Protected {
			file := m.authFile(domain, p.Path)
			current := readAuthFile(file)
			var b strings.Builder
			for j, u := range p.Users {
				hash := current[u.Name]
				if u.Password != "" {
					h, err := HashPassword(u.Password)
					if err != nil {
						return nil, err
					}
					hash = h
				}
				if hash == "" {
					return nil, invalid(fmt.Sprintf("%s: %s needs a password", p.Path, u.Name))
				}
				fmt.Fprintf(&b, "%s:%s\n", u.Name, hash)
				// the record keeps names only
				updated.Protected[i].Users[j].Password = ""
			}
			files[file] = []byte(b.String())
		}
	}
	if len(files) == 0 {
		return nil, nil
	}
	previous := map[string][]byte{}
	for f := range files {
		if b, err := os.ReadFile(f); err == nil {
			previous[f] = b
		}
	}
	write := func(set map[string][]byte) error {
		if err := os.MkdirAll(dir, 0o711); err != nil {
			return err
		}
		_ = os.Chmod(m.AuthDir, 0o711)
		_ = os.Chmod(dir, 0o711)
		for f, b := range set {
			if b == nil {
				if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				continue
			}
			if err := writeAtomic(f, b, 0o640); err != nil {
				return err
			}
			if m.AuthGID > 0 {
				if err := os.Chown(f, 0, m.AuthGID); err != nil {
					return err
				}
			}
		}
		return nil
	}
	undo := map[string][]byte{}
	for f := range files {
		undo[f] = previous[f] // nil when it did not exist: removed again
	}
	return []mutate.Step{{
		Desc: "write password files for protected folders of " + domain,
		Do:   func() error { return write(files) },
		Undo: func() error { return write(undo) },
	}}, nil
}

// ---- the operation -------------------------------------------------------

// RulesSpec replaces a site's rules.
type RulesSpec struct {
	Domain string `json:"domain"`
	Rules  Rules  `json:"rules"`
	DryRun bool   `json:"dry_run"`
}

// SetRules replaces a site's redirects, preferred host, protected folders
// and error pages: one change, tested by the web server and rolled back
// as a whole if it refuses.
func (m *Manager) SetRules(spec RulesSpec) (*Result, error) {
	rules, err := normalizeRules(spec.Rules)
	if err != nil {
		return nil, err
	}
	if rules.Canonical != "" {
		if err := m.Web.CheckRewriteSupport(m.Run); err != nil {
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
	if rules.Canonical != "" && rec.HTTPS != nil {
		want := rec.Domain
		if rules.Canonical == "www" {
			want = "www." + rec.Domain
		}
		if !certs.Covers(rec.HTTPS.Names, want) {
			return nil, invalid(fmt.Sprintf("the certificate does not cover %s: add it to the certificate before making it the preferred name", want))
		}
	}
	for _, p := range rules.Protected {
		for _, u := range p.Users {
			if u.Password == "" && readAuthFile(m.authFile(rec.Domain, p.Path))[u.Name] == "" {
				return nil, invalid(fmt.Sprintf("%s: %s needs a password", p.Path, u.Name))
			}
		}
	}
	if err := rulesConflict(rules.Redirects, rec.Proxies); err != nil {
		return nil, err
	}
	res := &Result{Domain: rec.Domain, User: rec.User, PHP: rec.PHP, DocRoot: rec.DocRoot, Status: "planned"}
	changedPw := false
	for _, p := range rules.Protected {
		for _, u := range p.Users {
			changedPw = changedPw || u.Password != ""
		}
	}
	var newRules *Rules
	if !rules.empty() {
		newRules = &rules
	}
	if !changedPw && sameRules(rec.Rules, newRules) {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	auth, err := m.authSteps(rec.Domain, rec.Rules, newRules)
	if err != nil {
		return nil, err
	}
	updated := *rec
	updated.Rules = newRules
	conf, _ := m.confPaths(rec.Domain)
	oldConfig, err := os.ReadFile(conf)
	if err != nil {
		return nil, fmt.Errorf("reading current config: %w", err)
	}
	config, err := m.renderRecord(updated)
	if err != nil {
		return nil, err
	}
	steps := append(auth, m.rewriteSteps(conf, config, oldConfig, res)...)
	steps = append(steps, m.recordStep(updated, *rec))
	return m.finish(res, steps, spec.DryRun, "updated")
}

// rulesConflict refuses a redirect of a path an app serves.
func rulesConflict(rs []Redirect, ps []Proxy) error {
	for _, r := range rs {
		for _, p := range ps {
			if r.From == p.Path {
				return invalid(fmt.Sprintf("%s is served by the app %s: remove its path there before redirecting it", r.From, p.App))
			}
		}
	}
	return nil
}

func (r Rules) empty() bool {
	return r.Canonical == "" && len(r.Redirects) == 0 && len(r.Protected) == 0 && len(r.ErrorPages) == 0
}

func sameRules(a, b *Rules) bool {
	return fmt.Sprintf("%+v", deref(a)) == fmt.Sprintf("%+v", deref(b))
}

func deref(r *Rules) Rules {
	if r == nil {
		return Rules{}
	}
	return *r
}

// removeAuthDir deletes a site's password files (with the site).
func (m *Manager) removeAuthDir(domain string) error {
	if m.AuthDir == "" {
		return nil
	}
	return os.RemoveAll(filepath.Join(m.AuthDir, domain))
}

// CheckRewriteSupport makes sure Apache can redirect by host name.
func (w *WebServer) CheckRewriteSupport(run func(ctx context.Context, name string, args ...string) ([]byte, error)) error {
	if w.Kind != "apache" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := run(ctx, "apache2ctl", "-M")
	if err != nil && len(out) == 0 {
		return fmt.Errorf("could not list Apache modules: %w", err)
	}
	if !strings.Contains(string(out), "rewrite_module") {
		return invalid("Apache cannot redirect to the preferred host name until mod_rewrite is enabled (run: a2enmod rewrite && systemctl restart apache2)")
	}
	return nil
}
