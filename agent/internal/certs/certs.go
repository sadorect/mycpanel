// Package certs obtains and renews TLS certificates over ACME (Let's
// Encrypt) using HTTP-01 challenges served from a webroot every vhost aliases.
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
	"strings"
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
	issuer := c.Issuer.CommonName
	if len(c.Issuer.Organization) > 0 {
		issuer = c.Issuer.Organization[0] + " " + issuer
	}
	return &Info{Names: c.DNSNames, Issuer: strings.TrimSpace(issuer), NotBefore: c.NotBefore, NotAfter: c.NotAfter}, nil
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

// Obtain gets a certificate for names (the first is the domain the files
// are stored under) and installs it atomically. It replaces an existing one,
// which is also how renewal works.
func (m *Manager) Obtain(ctx context.Context, names []string) (*Info, error) {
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
			if ch.Type == "http-01" {
				chal = ch
			}
		}
		if chal == nil {
			return nil, fmt.Errorf("the CA offered no http-01 challenge for %s", z.Identifier.Value)
		}
		ka, err := c.HTTP01ChallengeResponse(chal.Token)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, chal.Token)
		if err := os.WriteFile(filepath.Join(m.Webroot, ".well-known", "acme-challenge", chal.Token), []byte(ka), 0o644); err != nil {
			return nil, err
		}
		if _, err := c.Accept(ctx, chal); err != nil {
			return nil, fmt.Errorf("the CA could not verify %s over HTTP (does it point at this server, is port 80 open?): %w", z.Identifier.Value, err)
		}
		if _, err := c.WaitAuthorization(ctx, z.URI); err != nil {
			return nil, fmt.Errorf("the CA could not verify %s over HTTP (does it point at this server, is port 80 open?): %w", z.Identifier.Value, err)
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
	if err := os.MkdirAll(m.dir(names[0]), 0o700); err != nil {
		return nil, err
	}
	chainPath, keyPath := m.Paths(names[0])
	// key first: a chain must never be installed next to a key it does not match for long
	if err := writeAtomic(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), 0o600); err != nil {
		return nil, err
	}
	if err := writeAtomic(chainPath, chain, 0o644); err != nil {
		return nil, err
	}
	return m.Info(names[0])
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
