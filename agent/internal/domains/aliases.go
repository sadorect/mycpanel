package domains

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/sadorect/mycpanel/agent/internal/certs"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// MaxAliases bounds the extra names of one site (a certificate holds at
// most 100 names; each alias may bring its www.).
const MaxAliases = 40

// AliasSpec is the complete list of a site's aliases.
type AliasSpec struct {
	Domain  string   `json:"domain"`
	Aliases []string `json:"aliases"`
	DryRun  bool     `json:"dry_run"`
}

// NormalizeAliases validates aliases for domain and returns them sorted
// without duplicates. Each is a bare domain like a site's own ("www." is
// served with it).
func NormalizeAliases(domain string, aliases []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, a := range aliases {
		a = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(a)), ".")
		if a == "" || seen[a] {
			continue
		}
		if err := ValidateDomain(a); err != nil {
			return nil, invalid("alias " + quote(a) + ": " + err.Error())
		}
		if a == domain {
			return nil, invalid(a + " is the site's own name, not an alias")
		}
		seen[a] = true
		out = append(out, a)
	}
	if len(out) > MaxAliases {
		return nil, invalid(fmt.Sprintf("at most %d aliases per site", MaxAliases))
	}
	sort.Strings(out)
	return out, nil
}

// nameOwner returns the site that serves name (as its domain or an alias),
// ignoring the site except.
func (m *Manager) nameOwner(name, except string) (string, error) {
	recs, err := m.List()
	if err != nil {
		return "", err
	}
	for _, r := range recs {
		if r.Domain == except {
			continue
		}
		if r.Domain == name {
			return r.Domain, nil
		}
		for _, a := range r.Aliases {
			if a == name {
				return r.Domain, nil
			}
		}
	}
	return "", nil
}

// aliasCertNames is what a certificate obtained by method can cover of the
// aliases: those that resolve (HTTP-01) or lie in a zone hosted here
// (DNS-01), each with its www. when the site's www. is covered too.
func (m *Manager) aliasCertNames(method string, aliases []string, withWWW bool, res *Result) []string {
	ok := func(h string) bool {
		if method == MethodDNS {
			if m.DNSRoute != nil {
				_, err := m.DNSRoute(h)
				if err != nil && res != nil {
					res.Notes = append(res.Notes, "the certificate does not cover "+h+": "+err.Error())
				}
				return err == nil
			}
			if m.ZoneHosted != nil && m.ZoneHosted(h) {
				return true
			}
			if res != nil {
				res.Notes = append(res.Notes, "the DNS of "+h+" is not hosted on this server, so the certificate does not cover it")
			}
			return false
		}
		if addrs, err := m.resolve(h); err == nil && len(addrs) > 0 {
			return true
		}
		if res != nil {
			res.Notes = append(res.Notes, h+" does not resolve, so the certificate does not cover it")
		}
		return false
	}
	var names []string
	for _, a := range aliases {
		// www.alias only along with the alias: an alias is served over
		// HTTPS when the certificate covers it
		if !ok(a) {
			continue
		}
		names = append(names, a)
		if withWWW && ok("www."+a) {
			names = append(names, "www."+a)
		}
	}
	return names
}

// withoutAliases drops the names that belong to aliases (and their www.).
func withoutAliases(names, aliases []string) []string {
	drop := map[string]bool{}
	for _, a := range aliases {
		drop[a], drop["www."+a] = true, true
	}
	var out []string
	for _, n := range names {
		if !drop[n] {
			out = append(out, n)
		}
	}
	return out
}

func uncovered(names, aliases []string) []string {
	var out []string
	for _, a := range aliases {
		if !certs.Covers(names, a) {
			out = append(out, a)
		}
	}
	return out
}

// SetAliases replaces a site's aliases. With a certificate obtained here,
// it is extended to the aliases it can cover; if the CA refuses, the
// aliases are still served and the old certificate kept (a note says so),
// and over plain HTTP the uncovered ones redirect to the site's name.
func (m *Manager) SetAliases(spec AliasSpec) (*Result, error) {
	if err := ValidateDomain(spec.Domain); err != nil {
		return nil, err
	}
	aliases, err := NormalizeAliases(spec.Domain, spec.Aliases)
	if err != nil {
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
	res := &Result{Domain: rec.Domain, User: rec.User, PHP: rec.PHP, DocRoot: rec.DocRoot, Status: "planned"}
	if strings.Join(aliases, ",") == strings.Join(rec.Aliases, ",") {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	old := map[string]bool{}
	for _, a := range rec.Aliases {
		old[a] = true
	}
	keep := map[string]bool{}
	for _, a := range aliases {
		keep[a] = true
		if old[a] {
			continue
		}
		owner, err := m.nameOwner(a, rec.Domain)
		if err != nil {
			return nil, err
		}
		if owner != "" {
			return nil, conflict(a + " is already served by " + owner)
		}
	}
	for a := range old {
		if keep[a] || m.NameInUse == nil {
			continue
		}
		used, err := m.NameInUse(a)
		if err != nil {
			return nil, err
		}
		if len(used) > 0 {
			return nil, conflict("the alias " + a + " still has " + strings.Join(used, ", ") + "; remove that first")
		}
	}

	updated := *rec
	updated.Aliases = aliases
	if len(aliases) == 0 {
		updated.Aliases = nil
	}
	// the certificate: extended to the new aliases where it can be
	extended := updated
	if h := rec.HTTPS; h != nil && m.Certs != nil {
		if h.Method == MethodUpload {
			if u := uncovered(h.Names, aliases); len(u) > 0 {
				res.Notes = append(res.Notes, "the uploaded certificate does not cover "+strings.Join(u, ", ")+": over HTTP they redirect to https://"+rec.Domain+"; upload a certificate that covers them to serve them over HTTPS")
			}
		} else {
			base := withoutAliases(h.Names, rec.Aliases)
			names := append(append([]string{}, base...), m.aliasCertNames(h.Method, aliases, certs.Covers(base, "www."+rec.Domain), res)...)
			if !sameNames(names, h.Names) {
				nh := *h
				nh.Names = names
				extended.HTTPS = &nh
			}
		}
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
	configExt, err := m.renderRecord(extended)
	if err != nil {
		return nil, err
	}
	res.Config = configExt

	newCert := extended.HTTPS != updated.HTTPS
	var steps []mutate.Step
	var oldChain, oldKey []byte
	if newCert {
		steps = append(steps, mutate.Step{
			Desc: "request a certificate for " + strings.Join(extended.HTTPS.Names, ", ") + " (if the CA refuses, the current one stays and the aliases it lacks redirect to https://" + rec.Domain + ")",
			Do: func() error {
				oldChain, oldKey = m.Certs.Backup(rec.Domain)
				if err := m.obtainFor(extended.HTTPS.Method, extended.HTTPS.Names); err != nil {
					newCert = false
					res.Notes = append(res.Notes, "the certificate was not extended to the aliases: "+err.Error())
					return m.Certs.Restore(rec.Domain, oldChain, oldKey)
				}
				return nil
			},
			Undo: func() error { return m.Certs.Restore(rec.Domain, oldChain, oldKey) },
		})
	}
	chosen := func() (string, Record) {
		if newCert {
			return configExt, extended
		}
		return config, updated
	}
	steps = append(steps,
		mutate.Step{
			Desc: "rewrite " + m.Web.Kind + " config " + conf,
			Do:   func() error { c, _ := chosen(); return writeAtomic(conf, []byte(c), 0o644) },
			Undo: func() error { return writeAtomic(conf, oldConfig, 0o644) },
		},
		m.webTestStep(),
		m.webReloadStep(res),
		mutate.Step{
			Desc: "update ownership record",
			Do:   func() error { _, r := chosen(); return m.saveRecord(r) },
			Undo: func() error { return m.saveRecord(*rec) },
		},
	)
	if len(aliases) > 0 {
		res.Notes = append(res.Notes, "point each alias (and its www.) at this server in DNS")
	}
	out, err := m.finish(res, steps, spec.DryRun, "updated")
	if err == nil && !spec.DryRun && newCert {
		m.certChanged(rec.Domain, out)
	}
	return out, err
}

// aliasRemoveSteps are the extra removal steps (e.g. DNS zones) of a
// deleted site's aliases.
func (m *Manager) aliasRemoveSteps(rec Record) ([]mutate.Step, error) {
	var steps []mutate.Step
	if m.DomainRemoveSteps == nil {
		return nil, nil
	}
	for _, a := range rec.Aliases {
		extra, err := m.DomainRemoveSteps(a)
		if err != nil {
			return nil, err
		}
		steps = append(steps, extra...)
	}
	return steps, nil
}
