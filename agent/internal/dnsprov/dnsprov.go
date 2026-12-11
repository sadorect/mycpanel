// Package dnsprov publishes ACME DNS-01 challenges for domains whose DNS
// is not hosted here: through a DNS provider's API (Cloudflare, Route 53)
// with credentials an administrator stored, or by following a CNAME from
// _acme-challenge.DOMAIN into a zone this server hosts.
package dnsprov

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/dns"
	"github.com/sadorect/mycpanel/agent/internal/domains"
)

const (
	KindCloudflare = "cloudflare"
	KindRoute53    = "route53"
	maxAccounts    = 20
)

// Account is a stored DNS provider credential. Secrets never leave the
// agent: listings carry Redacted copies.
type Account struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Name      string    `json:"name"`
	Token     string    `json:"token,omitempty"`      // Cloudflare API token (Zone:Read, DNS:Edit)
	AccessKey string    `json:"access_key,omitempty"` // Route 53
	SecretKey string    `json:"secret_key,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// listings only: which domains it can validate is found per request
	Secret string `json:"secret,omitempty"` // "set" when a secret is stored
}

func (a Account) Redacted() Account {
	r := Account{ID: a.ID, Kind: a.Kind, Name: a.Name, AccessKey: a.AccessKey, CreatedAt: a.CreatedAt, Secret: "set"}
	if len(r.AccessKey) > 4 {
		r.AccessKey = r.AccessKey[:4] + strings.Repeat("*", len(r.AccessKey)-4)
	}
	return r
}

type AddSpec struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Token     string `json:"token"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"`
}

func (s AddSpec) Redacted() AddSpec {
	if s.Token != "" {
		s.Token = "[redacted]"
	}
	if s.SecretKey != "" {
		s.SecretKey = "[redacted]"
	}
	return s
}

// provider is one DNS provider's API.
type provider interface {
	check(ctx context.Context) error
	// zone returns the provider's zone holding name (its id and name), or "" if none.
	zone(ctx context.Context, name string) (id, zone string, err error)
	// set replaces name's TXT values in the zone (none: removes them).
	set(ctx context.Context, zoneID, zone, name string, values []string) error
}

// Manager stores the accounts and routes challenges.
type Manager struct {
	Path string // /var/lib/mycpanel/dns-providers.json (0600)
	HTTP *http.Client
	// API endpoints (tests point them at fakes)
	CloudflareURL, Route53URL string
	Now                       func() time.Time
	// Local is this server's DNS hosting (nil without --dns).
	Local Local
	// LookupCNAME follows a name's CNAME (nil: the system resolver).
	LookupCNAME func(ctx context.Context, name string) (string, error)
	// Wait returns once the zone's authoritative servers answer name with
	// values (nil: ask them over DNS).
	Wait func(ctx context.Context, zone, name string, values []string) error

	mu        sync.Mutex
	published []published // what the last PublishChallenges put at providers
}

// Local is what routing needs of the DNS hosting here.
type Local interface {
	ZoneOf(name string) string
	PublishChallenges(ctx context.Context, records map[string][]string) error
}

type published struct {
	account, zoneID, zone, name string
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) client() *http.Client {
	if m.HTTP != nil {
		return m.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (m *Manager) load() ([]Account, error) {
	b, err := os.ReadFile(m.Path)
	if errors.Is(err, os.ErrNotExist) {
		return []Account{}, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Account
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (m *Manager) save(accts []Account) error {
	b, _ := json.MarshalIndent(accts, "", "  ")
	if err := os.MkdirAll(filepath.Dir(m.Path), 0o700); err != nil {
		return err
	}
	tmp := m.Path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.Path)
}

// List returns the accounts without their secrets.
func (m *Manager) List() ([]Account, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	accts, err := m.load()
	if err != nil {
		return nil, err
	}
	out := make([]Account, 0, len(accts))
	for _, a := range accts {
		out = append(out, a.Redacted())
	}
	return out, nil
}

var (
	nameRe   = regexp.MustCompile(`^[\p{L}\p{N} ._-]{1,60}$`)
	tokenRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{20,200}$`)
	akRe     = regexp.MustCompile(`^[A-Z0-9]{16,128}$`)
	secretRe = regexp.MustCompile(`^[A-Za-z0-9/+=]{20,128}$`)
)

func (m *Manager) providerFor(a Account) provider {
	switch a.Kind {
	case KindCloudflare:
		return &cloudflare{base: strings.TrimRight(or(m.CloudflareURL, "https://api.cloudflare.com/client/v4"), "/"), token: a.Token, http: m.client()}
	case KindRoute53:
		return &route53{base: strings.TrimRight(or(m.Route53URL, "https://route53.amazonaws.com"), "/"), ak: a.AccessKey, sk: a.SecretKey, http: m.client(), now: m.now}
	}
	return nil
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Add stores an account after the provider accepted its credentials.
func (m *Manager) Add(spec AddSpec) (Account, error) {
	spec.Name = strings.TrimSpace(spec.Name)
	if !nameRe.MatchString(spec.Name) {
		return Account{}, domains.Invalid("give the account a name of 1-60 letters, digits, spaces, dots, dashes or underscores")
	}
	a := Account{Kind: spec.Kind, Name: spec.Name, CreatedAt: m.now().UTC()}
	switch spec.Kind {
	case KindCloudflare:
		a.Token = strings.TrimSpace(spec.Token)
		if !tokenRe.MatchString(a.Token) {
			return Account{}, domains.Invalid("a Cloudflare API token is 20-200 letters, digits, - and _ (create one with Zone:Read and DNS:Edit)")
		}
	case KindRoute53:
		a.AccessKey, a.SecretKey = strings.TrimSpace(spec.AccessKey), strings.TrimSpace(spec.SecretKey)
		if !akRe.MatchString(a.AccessKey) || !secretRe.MatchString(a.SecretKey) {
			return Account{}, domains.Invalid("give the access key ID and secret access key of an IAM user allowed route53:ListHostedZonesByName, route53:ChangeResourceRecordSets and route53:ListHostedZones")
		}
	default:
		return Account{}, domains.Invalid("the provider is cloudflare or route53")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := m.providerFor(a).check(ctx); err != nil {
		return Account{}, domains.Invalid("the provider refused these credentials: " + err.Error())
	}
	b := make([]byte, 6)
	rand.Read(b)
	a.ID = hex.EncodeToString(b)
	m.mu.Lock()
	defer m.mu.Unlock()
	accts, err := m.load()
	if err != nil {
		return Account{}, err
	}
	if len(accts) >= maxAccounts {
		return Account{}, domains.Invalid(fmt.Sprintf("at most %d accounts", maxAccounts))
	}
	for _, o := range accts {
		if strings.EqualFold(o.Name, a.Name) {
			return Account{}, domains.Conflict("an account named " + o.Name + " exists")
		}
	}
	if err := m.save(append(accts, a)); err != nil {
		return Account{}, err
	}
	return a.Redacted(), nil
}

// Remove forgets an account.
func (m *Manager) Remove(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	accts, err := m.load()
	if err != nil {
		return err
	}
	for i, a := range accts {
		if a.ID == id {
			return m.save(append(accts[:i], accts[i+1:]...))
		}
	}
	return domains.NotFound("no DNS provider account " + id)
}

// route is how one challenge name gets published.
type route struct {
	local   bool   // in a zone hosted here, at target
	target  string // where the TXT goes (the name, or its CNAME target)
	account *Account
	zoneID  string
	zone    string
	how     string
}

func (m *Manager) lookupCNAME(ctx context.Context, name string) string {
	f := m.LookupCNAME
	if f == nil {
		f = net.DefaultResolver.LookupCNAME
	}
	c, err := f(ctx, name)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSuffix(c, "."))
}

func (m *Manager) route(ctx context.Context, name string) (*route, error) {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if m.Local != nil && m.Local.ZoneOf(name) != "" {
		return &route{local: true, target: name, how: "the zone is hosted here"}, nil
	}
	// a CNAME into a zone hosted here; the target's first label must be
	// _acme-challenge, so a CNAME cannot add records beside other names
	if m.Local != nil {
		if t := m.lookupCNAME(ctx, name); t != "" && t != name {
			if strings.HasPrefix(t, "_acme-challenge.") && m.Local.ZoneOf(t) != "" {
				return &route{local: true, target: t, how: "CNAME to " + t + " (hosted here)"}, nil
			}
		}
	}
	m.mu.Lock()
	accts, err := m.load()
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	base := strings.TrimPrefix(name, "_acme-challenge.")
	for i := range accts {
		a := &accts[i]
		id, zone, err := m.providerFor(*a).zone(ctx, base)
		if err != nil || id == "" {
			continue
		}
		return &route{account: a, target: name, zoneID: id, zone: zone, how: providerName(a.Kind) + " account " + a.Name}, nil
	}
	return nil, domains.Invalid(fmt.Sprintf("the DNS of %s is not hosted on this server and no DNS provider account holds it: host it here, add a CNAME from %s to a name starting with _acme-challenge. in a zone hosted here, or add the provider's account in the mail & DNS settings", base, name))
}

func providerName(kind string) string {
	if kind == KindRoute53 {
		return "Route 53"
	}
	return "Cloudflare"
}

// Route says how the challenge for domain (a name to certify) would be
// published, or why it cannot be.
func (m *Manager) Route(domain string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := m.route(ctx, "_acme-challenge."+strings.TrimPrefix(domain, "*."))
	if err != nil {
		return "", err
	}
	return r.how, nil
}

// Hosted reports whether the challenge goes into a zone hosted here.
func (m *Manager) Hosted(domain string) bool {
	return m.Local != nil && m.Local.ZoneOf(domain) != ""
}

// PublishChallenges implements certs.DNSSolver across the routes: records
// for zones hosted here (directly or through a CNAME) go to the DNS
// hosting, the others to their provider. An empty map removes everything
// the previous call published.
func (m *Manager) PublishChallenges(ctx context.Context, records map[string][]string) error {
	if len(records) == 0 {
		return m.cleanup(ctx)
	}
	m.cleanup(ctx) // leftovers of an interrupted run
	local := map[string][]string{}
	type remote struct {
		r      *route
		values []string
	}
	var remotes []remote
	names := make([]string, 0, len(records))
	for n := range records {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		r, err := m.route(ctx, n)
		if err != nil {
			return err
		}
		if r.local {
			local[r.target] = append(local[r.target], records[n]...)
			continue
		}
		remotes = append(remotes, remote{r, records[n]})
	}
	if len(local) > 0 {
		if err := m.Local.PublishChallenges(ctx, local); err != nil {
			return err
		}
	}
	for _, rm := range remotes {
		p := m.providerFor(*rm.r.account)
		m.mu.Lock()
		m.published = append(m.published, published{account: rm.r.account.ID, zoneID: rm.r.zoneID, zone: rm.r.zone, name: rm.r.target})
		m.mu.Unlock()
		if err := p.set(ctx, rm.r.zoneID, rm.r.zone, rm.r.target, rm.values); err != nil {
			return fmt.Errorf("%s: %w", rm.r.how, err)
		}
	}
	for _, rm := range remotes {
		if err := m.wait(ctx, rm.r.zone, rm.r.target, rm.values); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) cleanup(ctx context.Context) error {
	var first error
	if m.Local != nil {
		first = m.Local.PublishChallenges(ctx, map[string][]string{})
	}
	m.mu.Lock()
	pubs := m.published
	m.published = nil
	accts, _ := m.load()
	m.mu.Unlock()
	for _, p := range pubs {
		for _, a := range accts {
			if a.ID == p.account {
				if err := m.providerFor(a).set(ctx, p.zoneID, p.zone, p.name, nil); err != nil && first == nil {
					first = err
				}
			}
		}
	}
	return first
}

// wait asks the zone's public name servers until they answer.
func (m *Manager) wait(ctx context.Context, zone, name string, values []string) error {
	if m.Wait != nil {
		return m.Wait(ctx, zone, name, values)
	}
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	hosts, err := dns.LookupNS(lctx, zone)
	cancel()
	if err != nil || len(hosts) == 0 {
		return fmt.Errorf("could not find the name servers of %s: %v", zone, err)
	}
	var servers []string
	for _, h := range hosts {
		lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		addrs, _ := net.DefaultResolver.LookupHost(lctx, h)
		cancel()
		for _, a := range addrs {
			servers = append(servers, net.JoinHostPort(a, "53"))
		}
	}
	if len(servers) == 0 {
		return fmt.Errorf("the name servers of %s have no addresses", zone)
	}
	return dns.WaitTXT(ctx, servers, name, values, 3*time.Second)
}
