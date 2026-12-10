// Package certs obtains and renews TLS certificates over ACME (Let's
// Encrypt), using HTTP-01 challenges served from a webroot every vhost
// aliases or DNS-01 challenges published in zones this server hosts, and
// installs certificates uploaded by their owners.
package certs

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
)

const LetsEncrypt = "https://acme-v02.api.letsencrypt.org/directory"

// ChallengePath is the URL prefix every vhost serves from Webroot.
const ChallengePath = "/.well-known/acme-challenge/"

type Manager struct {
	DirectoryURL string       // ACME directory; Let's Encrypt by default
	Email        string       // account contact (expiry notices from the CA)
	StateDir     string       // account key and certificates, root-only (0700)
	Webroot      string       // world-readable; served at ChallengePath by every vhost
	HTTPClient   *http.Client // nil: default (tests pass one trusting the test CA)
	Timeout      time.Duration

	mu     sync.Mutex
	client *acme.Client
}

// Info describes an installed certificate.
type Info struct {
	Names     []string  `json:"names"`
	Issuer    string    `json:"issuer"`
	NotBefore time.Time `json:"not_before"`
	NotAfter  time.Time `json:"not_after"`
}

// RenewAt is when a certificate should be renewed: once a third of its
// lifetime remains (30 days for today's 90-day certificates, and it keeps
// working as CAs move to shorter lifetimes).
func (i *Info) RenewAt() time.Time {
	return i.NotAfter.Add(-i.NotAfter.Sub(i.NotBefore) / 3)
}

func (m *Manager) WebrootDir() string { return m.Webroot }

func (m *Manager) dir(domain string) string { return filepath.Join(m.StateDir, "live", domain) }

// Paths returns where the web server finds the certificate chain and key.
func (m *Manager) Paths(domain string) (fullchain, key string) {
	return filepath.Join(m.dir(domain), "fullchain.pem"), filepath.Join(m.dir(domain), "privkey.pem")
}

// Info reads the installed certificate, or nil if there is none.
func (m *Manager) Info(domain string) (*Info, error) {
	chain, _ := m.Paths(domain)
	b, err := os.ReadFile(chain)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, fmt.Errorf("%s: no PEM certificate", chain)
	}
	c, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return nil, err
	}
	i := infoOf(c)
	return &i, nil
}

// Remove deletes a domain's certificate and key.
func (m *Manager) Remove(domain string) error {
	return os.RemoveAll(m.dir(domain))
}

// EnsureDirs creates the webroot (traversable by the web server) and the
// private state directory.
func (m *Manager) EnsureDirs() error {
	if err := os.MkdirAll(filepath.Join(m.Webroot, ".well-known", "acme-challenge"), 0o755); err != nil {
		return err
	}
	for _, d := range []string{m.Webroot, filepath.Join(m.Webroot, ".well-known"), filepath.Join(m.Webroot, ".well-known", "acme-challenge")} {
		if err := os.Chmod(d, 0o755); err != nil {
			return err
		}
	}
	return os.MkdirAll(filepath.Join(m.StateDir, "live"), 0o700)
}

func (m *Manager) acmeClient(ctx context.Context) (*acme.Client, error) {
	if m.client != nil {
		return m.client, nil
	}
	key, err := m.accountKey()
	if err != nil {
		return nil, err
	}
	dir := m.DirectoryURL
	if dir == "" {
		dir = LetsEncrypt
	}
	c := &acme.Client{Key: key, DirectoryURL: dir, HTTPClient: m.HTTPClient, UserAgent: "mycpanel-agent"}
	acct := &acme.Account{}
	if m.Email != "" {
		acct.Contact = []string{"mailto:" + m.Email}
	}
	if _, err := c.Register(ctx, acct, acme.AcceptTOS); err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
		return nil, fmt.Errorf("ACME account registration: %w", err)
	}
	m.client = c
	return c, nil
}

func (m *Manager) accountKey() (crypto.Signer, error) {
	path := filepath.Join(m.StateDir, "account.key")
	if b, err := os.ReadFile(path); err == nil {
		blk, _ := pem.Decode(b)
		if blk == nil {
			return nil, fmt.Errorf("%s: not PEM", path)
		}
		return x509.ParseECPrivateKey(blk.Bytes)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(m.StateDir, 0o700); err != nil {
		return nil, err
	}
	return k, writeAtomic(path, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), 0o600)
}

// DNSSolver publishes DNS-01 challenge records.
type DNSSolver interface {
	// PublishChallenges replaces the challenge TXT records (full name, such
	// as _acme-challenge.example.com, to values; an empty map removes them
	// all) and returns once every authoritative server answers with them.
	PublishChallenges(ctx context.Context, records map[string][]string) error
}

// Obtain gets a certificate for names (the first is the domain the files
// are stored under) over HTTP-01 and installs it atomically. It replaces an
// existing one, which is also how renewal works.
func (m *Manager) Obtain(ctx context.Context, names []string) (*Info, error) {
	return m.obtain(ctx, names, nil)
}

// ObtainDNS is Obtain over DNS-01, which also allows wildcard names
// (*.example.com) and needs no open port 80.
func (m *Manager) ObtainDNS(ctx context.Context, names []string, solver DNSSolver) (*Info, error) {
	if solver == nil {
		return nil, errors.New("DNS-01 needs the DNS hosting of this server")
	}
	return m.obtain(ctx, names, solver)
}

func (m *Manager) obtain(ctx context.Context, names []string, solver DNSSolver) (*Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, m.Timeout)
		defer cancel()
	}
	c, err := m.acmeClient(ctx)
	if err != nil {
		return nil, err
	}
	order, err := c.AuthorizeOrder(ctx, acme.DomainIDs(names...))
	if err != nil {
		return nil, fmt.Errorf("ACME order: %w", err)
	}
	var tokens []string
	defer func() {
		for _, t := range tokens {
			os.Remove(filepath.Join(m.Webroot, ".well-known", "acme-challenge", t))
		}
	}()
	type pending struct {
		z    *acme.Authorization
		chal *acme.Challenge
	}
	var todo []pending
	records := map[string][]string{}
	want := "http-01"
	if solver != nil {
		want = "dns-01"
	}
	for _, u := range order.AuthzURLs {
		z, err := c.GetAuthorization(ctx, u)
		if err != nil {
			return nil, err
		}
		if z.Status == acme.StatusValid {
			continue
		}
		var chal *acme.Challenge
		for _, ch := range z.Challenges {
			if ch.Type == want {
				chal = ch
			}
		}
		if chal == nil {
			return nil, fmt.Errorf("the CA offered no %s challenge for %s", want, z.Identifier.Value)
		}
		if solver == nil {
			ka, err := c.HTTP01ChallengeResponse(chal.Token)
			if err != nil {
				return nil, err
			}
			tokens = append(tokens, chal.Token)
			if err := os.WriteFile(filepath.Join(m.Webroot, ".well-known", "acme-challenge", chal.Token), []byte(ka), 0o644); err != nil {
				return nil, err
			}
		} else {
			v, err := c.DNS01ChallengeRecord(chal.Token)
			if err != nil {
				return nil, err
			}
			// a wildcard's authorization is for the base name: both share one record name
			name := "_acme-challenge." + z.Identifier.Value
			records[name] = append(records[name], v)
		}
		todo = append(todo, pending{z, chal})
	}
	if solver != nil && len(records) > 0 {
		if err := solver.PublishChallenges(ctx, records); err != nil {
			return nil, fmt.Errorf("publishing the DNS-01 challenge: %w", err)
		}
		defer func() {
			cctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			solver.PublishChallenges(cctx, map[string][]string{})
		}()
	}
	how := "over HTTP (does it point at this server, is port 80 open?)"
	if solver != nil {
		how = "over DNS (is the domain delegated to this server's name servers at the registrar?)"
	}
	for _, p := range todo {
		if _, err := c.Accept(ctx, p.chal); err != nil {
			return nil, fmt.Errorf("the CA could not verify %s %s: %w", p.z.Identifier.Value, how, err)
		}
		if _, err := c.WaitAuthorization(ctx, p.z.URI); err != nil {
			return nil, fmt.Errorf("the CA could not verify %s %s: %w", p.z.Identifier.Value, how, err)
		}
	}
	if order, err = c.WaitOrder(ctx, order.URI); err != nil {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: names[0]}, DNSNames: names}, key)
	if err != nil {
		return nil, err
	}
	der, _, err := c.CreateOrderCert(ctx, order.FinalizeURL, csr, true)
	if err != nil {
		return nil, fmt.Errorf("ACME finalize: %w", err)
	}
	var chain []byte
	for _, d := range der {
		chain = append(chain, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: d})...)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	if err := m.install(names[0], chain, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder})); err != nil {
		return nil, err
	}
	return m.Info(names[0])
}

func (m *Manager) install(domain string, chain, key []byte) error {
	if err := os.MkdirAll(m.dir(domain), 0o700); err != nil {
		return err
	}
	chainPath, keyPath := m.Paths(domain)
	// key first: a chain must never be installed next to a key it does not match for long
	if err := writeAtomic(keyPath, key, 0o600); err != nil {
		return err
	}
	return writeAtomic(chainPath, chain, 0o644)
}

// Backup returns the installed chain and key (nil if there are none), for
// restoring them when a later step fails.
func (m *Manager) Backup(domain string) (chain, key []byte) {
	c, k := m.Paths(domain)
	cb, err1 := os.ReadFile(c)
	kb, err2 := os.ReadFile(k)
	if err1 != nil || err2 != nil {
		return nil, nil
	}
	return cb, kb
}

// Restore puts back what Backup returned (nil: removes the certificate).
func (m *Manager) Restore(domain string, chain, key []byte) error {
	if chain == nil {
		return m.Remove(domain)
	}
	return m.install(domain, chain, key)
}

// Installed lists domains with a certificate.
func (m *Manager) Installed() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(m.StateDir, "live"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, err
}

func writeAtomic(path string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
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
	return os.Rename(f.Name(), path)
}
