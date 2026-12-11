package mail

import (
	"sort"

	"github.com/sadorect/mycpanel/agent/internal/dns"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// Mail for a site's aliases (domains showing the same site): when a mail
// domain turns it on, every mailbox and forwarder of the domain also
// receives mail at the same name of each alias. Each address is listed on
// its own (no wildcard, which would accept mail for addresses that do not
// exist and bounce it later); the catch-all is the exception, as it
// accepts everything anyway. Mail is sent from the domain's own
// addresses.

type AliasMailSpec struct {
	Domain  string `json:"domain"`
	Enabled bool   `json:"enabled"`
	DryRun  bool   `json:"dry_run"`
}

// siteAliases returns each site's aliases by domain.
func (m *Manager) siteAliases() map[string][]string {
	out := map[string][]string{}
	if m.Sites == nil {
		return out
	}
	recs, err := m.Sites()
	if err != nil {
		return out
	}
	for _, r := range recs {
		if len(r.Aliases) > 0 {
			a := append([]string{}, r.Aliases...)
			sort.Strings(a)
			out[r.Domain] = a
		}
	}
	return out
}

// withReceiving fills in the alias domains each mail domain receives for.
func (m *Manager) withReceiving(ds []Domain) []Domain {
	aliases := m.siteAliases()
	out := make([]Domain, len(ds))
	for i, d := range ds {
		d.receive = nil
		if d.AliasMail {
			d.receive = aliases[d.Domain]
		}
		out[i] = d
	}
	return out
}

// aliasDomainOf returns the mail domain receiving for zone as one of its
// site's aliases.
func (m *Manager) aliasDomainOf(zone string) (*Domain, bool) {
	ds, err := m.Domains()
	if err != nil {
		return nil, false
	}
	for _, d := range m.withReceiving(ds) {
		for _, a := range d.receive {
			if a == zone {
				return &d, true
			}
		}
	}
	return nil, false
}

// aliasRecords: an alias receiving mail needs MX and SPF; nothing is signed
// for it, so no DKIM.
func (m *Manager) aliasRecords() []dns.Record {
	s := m.setup()
	return []dns.Record{
		{Name: "@", Type: "MX", Priority: 10, Value: s.Hostname, Managed: "mail"},
		{Name: "@", Type: "TXT", Value: "v=spf1 mx ~all", Managed: "mail"},
	}
}

// AliasRecord is an alias domain with the records it needs.
type AliasRecord struct {
	Domain     string       `json:"domain"`
	ZoneHosted bool         `json:"zone_hosted"`
	Records    []dns.Record `json:"records"`
}

// SetAliasMail turns mail for the site's aliases on or off.
func (m *Manager) SetAliasMail(spec AliasMailSpec) (*Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dom, all, err := m.editDomain(spec.Domain)
	if err != nil {
		return nil, err
	}
	res := &Result{Domain: spec.Domain, Status: "planned"}
	if dom.AliasMail == spec.Enabled {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	aliases := m.siteAliases()[spec.Domain]
	if spec.Enabled && len(aliases) == 0 {
		return nil, domains.Invalid(spec.Domain + " has no aliases")
	}
	nd := clone(dom)
	nd.AliasMail = spec.Enabled
	ss, err := m.syncSteps(replace(all, nd.Domain, nd))
	if err != nil {
		return nil, err
	}
	steps := append([]mutate.Step{m.stateStep(nd, dom)}, ss...)
	steps = append(steps, m.aliasDNSSteps(aliases)...)
	if spec.Enabled {
		for _, a := range aliases {
			if m.ZoneHosted == nil || !m.ZoneHosted(a) {
				res.Notes = append(res.Notes, "publish an MX record for "+a+" pointing to "+m.setup().Hostname+" where its DNS is hosted")
			}
		}
	}
	return m.finish(res, steps, spec.DryRun, "updated")
}

func (m *Manager) aliasDNSSteps(aliases []string) []mutate.Step {
	if m.DNSRefresh == nil {
		return nil
	}
	var steps []mutate.Step
	for _, a := range aliases {
		a := a
		if m.ZoneHosted != nil && !m.ZoneHosted(a) {
			continue
		}
		steps = append(steps, mutate.Step{Desc: "update the DNS zone of " + a + " (MX, SPF)", Do: func() error { return m.DNSRefresh(a) }})
	}
	return steps
}

// SiteAliasesChanged follows a change of a site's aliases: the mail tables
// and the zones of aliases that came or went. Called after the change.
func (m *Manager) SiteAliasesChanged(domain string, before []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, err := m.loadDomain(domain)
	if err != nil || d == nil || !d.AliasMail {
		return err
	}
	all, err := m.Domains()
	if err != nil {
		return err
	}
	ss, err := m.syncSteps(all)
	if err != nil {
		return err
	}
	now := m.siteAliases()[domain]
	changed := map[string]bool{}
	for _, a := range before {
		changed[a] = true
	}
	for _, a := range now {
		changed[a] = !changed[a]
	}
	var touched []string
	for a, c := range changed {
		if c {
			touched = append(touched, a)
		}
	}
	sort.Strings(touched)
	return mutate.Apply(append(ss, m.aliasDNSSteps(touched)...))
}
