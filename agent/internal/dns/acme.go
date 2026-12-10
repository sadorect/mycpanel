package dns

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

// PublishChallenges puts ACME DNS-01 records into the hosted zones they
// belong to (replacing any published before; an empty map removes them),
// reloads those zones and waits until every name server answers with the
// new records. It implements certs.DNSSolver. The records live in memory
// only: a restart of the agent drops them with the next zone write.
func (m *Manager) PublishChallenges(ctx context.Context, records map[string][]string) error {
	type pending struct{ zone, name string }
	var wait []pending
	m.mu.Lock()
	next := map[string]map[string][]string{}
	for full, vals := range records {
		full = strings.ToLower(strings.TrimSuffix(full, "."))
		zone := m.ZoneOf(full)
		if zone == "" {
			m.mu.Unlock()
			return domains.Invalid(fmt.Sprintf("%s is not in a zone this server hosts: host the domain's DNS here (and delegate it at the registrar) to use DNS validation", strings.TrimPrefix(full, "_acme-challenge.")))
		}
		rel, _ := inZone(full, zone)
		if next[zone] == nil {
			next[zone] = map[string][]string{}
		}
		next[zone][rel] = append(next[zone][rel], vals...)
		wait = append(wait, pending{zone, full})
	}
	touched := map[string]bool{}
	for z := range m.challenges {
		touched[z] = true
	}
	for z := range next {
		touched[z] = true
	}
	old := m.challenges
	m.challenges = next
	zones := make([]string, 0, len(touched))
	for z := range touched {
		zones = append(zones, z)
	}
	sort.Strings(zones)
	for _, z := range zones {
		if err := m.refresh(z); err != nil {
			m.challenges = old
			for _, z2 := range zones {
				m.refresh(z2)
			}
			m.mu.Unlock()
			return err
		}
	}
	m.mu.Unlock()
	for _, p := range wait {
		if err := m.waitServed(ctx, p.zone, p.name, records[p.name]); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) waitServed(ctx context.Context, zone, name string, values []string) error {
	if m.WaitServed != nil {
		return m.WaitServed(ctx, zone, name, values)
	}
	s, err := m.GetSettings()
	if err != nil {
		return err
	}
	local := m.LocalDNS
	if local == "" {
		local = "127.0.0.1:53"
	}
	servers := []string{local}
	for _, ns := range s.Nameservers {
		addrs := []string{ns.IPv4, ns.IPv6}
		if ns.IPv4 == "" && ns.IPv6 == "" {
			lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			addrs, _ = net.DefaultResolver.LookupHost(lctx, ns.Host)
			cancel()
		}
		for _, a := range addrs {
			if a != "" {
				servers = append(servers, net.JoinHostPort(a, "53"))
			}
		}
	}
	return WaitTXT(ctx, servers, name, values, 2*time.Second)
}

// WaitTXT polls each server (host:port) until it answers name with all of
// values, or ctx ends (then the error names the servers still lagging).
func WaitTXT(ctx context.Context, servers []string, name string, values []string, every time.Duration) error {
	seen := map[string]bool{}
	todo := []string{}
	for _, s := range servers {
		if !seen[s] {
			seen[s] = true
			todo = append(todo, s)
		}
	}
	for {
		var lagging []string
		for _, srv := range todo {
			if !answers(ctx, srv, name, values) {
				lagging = append(lagging, srv)
			}
		}
		if len(lagging) == 0 {
			return nil
		}
		todo = lagging
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s is not served yet by %s (is BIND running, and do secondary servers take zone transfers from this one?)", name, strings.Join(lagging, ", "))
		case <-time.After(every):
		}
	}
}

func answers(ctx context.Context, server, name string, values []string) bool {
	r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, server)
	}}
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	got, err := r.LookupTXT(qctx, name)
	if err != nil {
		return false
	}
	have := map[string]bool{}
	for _, g := range got {
		have[g] = true
	}
	for _, v := range values {
		if !have[v] {
			return false
		}
	}
	return true
}

// LookupNS finds a domain's public NS records (nil: the system resolver).
var LookupNS = func(ctx context.Context, domain string) ([]string, error) {
	ns, err := net.DefaultResolver.LookupNS(ctx, domain)
	var out []string
	for _, n := range ns {
		out = append(out, n.Host)
	}
	return out, err
}

// DelegationNote warns when the public DNS does not delegate domain to this
// server's name servers, which DNS validation (and the zone) depend on.
func (m *Manager) DelegationNote(domain string) string {
	s, err := m.GetSettings()
	if err != nil || len(s.Nameservers) == 0 {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	public, err := LookupNS(ctx, domain)
	if err != nil || len(public) == 0 {
		return "could not look up the public name servers of " + domain + ": the CA will fail unless the registrar delegates it to " + strings.Join(nsHosts(s), ", ")
	}
	ours := map[string]bool{}
	for _, h := range nsHosts(s) {
		ours[h] = true
	}
	for _, p := range public {
		if ours[strings.ToLower(strings.TrimSuffix(p, "."))] {
			return ""
		}
	}
	for i := range public {
		public[i] = strings.TrimSuffix(public[i], ".")
	}
	return domain + " is delegated to " + strings.Join(public, ", ") + ", not to this server's name servers (" + strings.Join(nsHosts(s), ", ") + "): change them at the registrar first, or the CA cannot see the challenge"
}
