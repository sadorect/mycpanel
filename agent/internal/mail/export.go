package mail

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// Export is a mail domain as a site backup holds it: its mailboxes (with
// password hashes), forwarders, filters and DKIM key. The mail itself is
// the folder Folder names, archived beside it.
type Export struct {
	Format  int    `json:"format"`
	Domain  Domain `json:"domain"`
	DKIMKey string `json:"dkim_key,omitempty"` // PEM; empty: a new key is made
}

var (
	selectorRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// a crypt(3) hash: $id$..., nothing that could break a passwd line
	cryptRe = regexp.MustCompile(`^\$[0-9a-z]{1,3}\$[A-Za-z0-9./$=,]{8,200}$`)
)

// Folder is where a mail domain's mailboxes live.
func (m *Manager) Folder(user, domain string) string {
	return filepath.Join(m.mailboxesDir(user), domain)
}

// MailboxesDir is the account's folder of mail domains (it must be a real
// directory of the account before anything is swapped inside it).
func (m *Manager) MailboxesDir(user string) string { return m.mailboxesDir(user) }

// Lock holds the mail state for a caller planning and applying
// RestoreSteps.
func (m *Manager) Lock() func() {
	m.mu.Lock()
	return m.mu.Unlock
}

// Export returns the domain's mail for a backup (nil: no mail).
func (m *Manager) Export(domain string) (*Export, error) {
	d, err := m.loadDomain(domain)
	if err != nil || d == nil {
		return nil, err
	}
	key, err := os.ReadFile(m.dkimKeyPath(domain))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return &Export{Format: 1, Domain: *d, DKIMKey: string(key)}, nil
}

// parseDKIMKey reads an RSA private key (PKCS#1 or PKCS#8) and returns it
// as PKCS#1 PEM with its public key for DNS.
func parseDKIMKey(p string) (pemOut []byte, public string, err error) {
	b, _ := pem.Decode([]byte(p))
	if b == nil {
		return nil, "", domains.Invalid("the DKIM key is not PEM")
	}
	var k *rsa.PrivateKey
	if k, err = x509.ParsePKCS1PrivateKey(b.Bytes); err != nil {
		any, err2 := x509.ParsePKCS8PrivateKey(b.Bytes)
		var ok bool
		if k, ok = any.(*rsa.PrivateKey); err2 != nil || !ok {
			return nil, "", domains.Invalid("the DKIM key is not an RSA private key")
		}
	}
	if n := k.N.BitLen(); n < 1024 || n > 4096 {
		return nil, "", domains.Invalid(fmt.Sprintf("the DKIM key has %d bits (1024-4096 work)", n))
	}
	pub, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		return nil, "", err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}), base64.StdEncoding.EncodeToString(pub), nil
}

// normalizeExport checks a domain from a backup or another panel as if
// each part were entered here, for the site's current owner.
func (m *Manager) normalizeExport(exp *Export, user string) (*Domain, []byte, []string, error) {
	var notes []string
	d := exp.Domain
	if err := domains.ValidateDomain(d.Domain); err != nil {
		return nil, nil, nil, err
	}
	nd := &Domain{Domain: d.Domain, User: user, Selector: d.Selector, CreatedAt: d.CreatedAt, Mailboxes: []Mailbox{}, Aliases: []Alias{}}
	if nd.CreatedAt.IsZero() {
		nd.CreatedAt = m.now().UTC()
	}
	var key []byte
	if exp.DKIMKey != "" {
		k, pub, err := parseDKIMKey(exp.DKIMKey)
		if err != nil {
			return nil, nil, nil, err
		}
		if !selectorRe.MatchString(nd.Selector) {
			return nil, nil, nil, domains.Invalid(fmt.Sprintf("DKIM selector %q is not a DNS label", nd.Selector))
		}
		key, nd.DKIMPublic = k, pub
	} else {
		nd.Selector = "mc" + m.now().UTC().Format("200601")
	}
	if len(d.Mailboxes) > maxMailboxes {
		return nil, nil, nil, domains.Invalid(fmt.Sprintf("a domain may have at most %d mailboxes", maxMailboxes))
	}
	seen := map[string]bool{}
	for _, b := range d.Mailboxes {
		if err := validLocal(b.Local); err != nil {
			return nil, nil, nil, fmt.Errorf("mailbox %q: %w", b.Local, err)
		}
		if seen[b.Local] {
			return nil, nil, nil, domains.Invalid("mailbox " + b.Local + " is listed twice")
		}
		seen[b.Local] = true
		if err := validQuota(b.QuotaMB); err != nil {
			return nil, nil, nil, err
		}
		if !cryptRe.MatchString(b.Hash) {
			return nil, nil, nil, domains.Invalid("mailbox " + b.Local + " has no usable password hash")
		}
		nb := Mailbox{Local: b.Local, Hash: b.Hash, QuotaMB: b.QuotaMB, CreatedAt: b.CreatedAt}
		if nb.CreatedAt.IsZero() {
			nb.CreatedAt = m.now().UTC()
		}
		self := addr(b.Local, d.Domain)
		f, err := normalizeFilters(b.Filters, self)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("filters of %s: %w", self, err)
		}
		nb.Filters = f
		v, err := normalizeVacation(b.Vacation, m.now())
		if err != nil {
			if !strings.Contains(err.Error(), "already ended") {
				return nil, nil, nil, fmt.Errorf("vacation answer of %s: %w", self, err)
			}
			notes = append(notes, "the vacation answer of "+self+" had ended and stays off")
			v = nil
		}
		nb.Vacation = v
		nd.Mailboxes = append(nd.Mailboxes, nb)
	}
	sort.Slice(nd.Mailboxes, func(i, j int) bool { return nd.Mailboxes[i].Local < nd.Mailboxes[j].Local })
	aliases, err := normalizeAliases(d.Aliases, nd)
	if err != nil {
		return nil, nil, nil, err
	}
	nd.Aliases = aliases
	if d.AliasMail {
		if len(m.siteAliases()[d.Domain]) > 0 {
			nd.AliasMail = true
		} else {
			notes = append(notes, "mail for the site's aliases stays off: the site has no aliases now")
		}
	}
	if !m.sieveOn() {
		for _, b := range nd.Mailboxes {
			if len(b.Filters) > 0 || b.Vacation != nil {
				notes = append(notes, "filters and vacation answers are kept but not applied: Sieve is not installed")
				break
			}
		}
	}
	return nd, key, notes, nil
}

// RestoreSteps plans putting a domain's mail settings back (replacing the
// current ones) for user, the site's owner now. The mailbox folders are
// the caller's (restored first); each mailbox's Sieve script is rewritten
// from its settings. Call with Lock held, through applying the steps.
func (m *Manager) RestoreSteps(exp *Export, user string) ([]mutate.Step, []string, error) {
	if err := m.requireSetup(); err != nil {
		return nil, nil, err
	}
	site, err := m.site(exp.Domain.Domain)
	if err != nil {
		return nil, nil, err
	}
	if site == nil || site.User != user {
		return nil, nil, domains.Invalid(exp.Domain.Domain + " is not a site of " + user)
	}
	if local, err := m.localDestinations(); err != nil {
		return nil, nil, err
	} else if local[exp.Domain.Domain] {
		return nil, nil, domains.Conflict(exp.Domain.Domain + " is one of Postfix's local destinations (mydestination); remove it there first")
	}
	nd, key, notes, err := m.normalizeExport(exp, user)
	if err != nil {
		return nil, nil, err
	}
	cur, err := m.loadDomain(nd.Domain)
	if err != nil {
		return nil, nil, err
	}
	all, err := m.Domains()
	if err != nil {
		return nil, nil, err
	}
	keyPath := m.dkimKeyPath(nd.Domain)
	oldKey, oldErr := os.ReadFile(keyPath)
	var steps []mutate.Step
	if key != nil {
		steps = append(steps, mutate.Step{
			Desc: "put back the DKIM key " + keyPath + " (selector " + nd.Selector + ")",
			Do:   func() error { return m.writeDKIMKey(keyPath, key) },
			Undo: func() error {
				if oldErr != nil {
					return removeIfExists(keyPath)
				}
				return m.writeDKIMKey(keyPath, oldKey)
			},
		})
	} else {
		steps = append(steps, mutate.Step{
			Desc: "create a 2048-bit DKIM key " + keyPath + " (selector " + nd.Selector + ")",
			Do: func() error {
				pub, err := m.makeDKIMKey(keyPath)
				nd.DKIMPublic = pub
				return err
			},
			Undo: func() error {
				if oldErr != nil {
					return removeIfExists(keyPath)
				}
				return m.writeDKIMKey(keyPath, oldKey)
			},
		})
	}
	dirs := []string{m.mailboxesDir(user), m.Folder(user, nd.Domain)}
	for _, b := range nd.Mailboxes {
		dirs = append(dirs, m.mailboxHome(user, nd.Domain, b.Local))
	}
	steps = append(steps, mutate.Step{
		Desc: fmt.Sprintf("make sure %s and its %d mailbox folder(s) exist (owned by %s)", m.Folder(user, nd.Domain), len(nd.Mailboxes), user),
		Do:   func() error { return m.mkdirOwned(user, dirs...) },
	})
	steps = append(steps, m.stateStep(nd, cur))
	ss, err := m.syncSteps(replace(all, nd.Domain, nd))
	if err != nil {
		return nil, nil, err
	}
	steps = append(steps, ss...)
	if m.sieveOn() {
		for _, b := range nd.Mailboxes {
			old := ""
			if cur != nil {
				old = m.scriptFor(cur, b.Local)
			}
			steps = append(steps, m.scriptStep(user, nd.Domain, b.Local, old, m.scriptFor(nd, b.Local)))
		}
	}
	steps = append(steps, m.dnsStep(nd.Domain)...)
	if nd.AliasMail {
		steps = append(steps, m.aliasDNSSteps(m.siteAliases()[nd.Domain])...)
	}
	if cur == nil {
		notes = append(notes, m.domainNotes(nd.Domain)...)
	} else if cur.Selector != nd.Selector || cur.DKIMPublic != nd.DKIMPublic && key != nil {
		notes = append(notes, "the DKIM key changes back to the backup's (selector "+nd.Selector+"): publish its record where the DNS is not hosted here")
	}
	return steps, notes, nil
}

func (m *Manager) writeDKIMKey(path string, key []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	if err := writeAtomic(path, key, 0o600); err != nil {
		return err
	}
	if m.Own != nil {
		return m.Own(path, "opendkim")
	}
	return nil
}

// ValidLocal checks the part of an address before @ as mailbox names are
// checked here.
func ValidLocal(l string) error { return validLocal(l) }

// UsableHash reports whether a password hash from elsewhere can be used
// as it is (a crypt(3) hash Dovecot reads).
func UsableHash(h string) bool { return cryptRe.MatchString(h) }

// DKIMPublic returns the public key (base64, as published in DNS) of a
// DKIM private key in PEM.
func DKIMPublic(key string) (string, error) {
	_, pub, err := parseDKIMKey(key)
	return pub, err
}

// Remove forgets a mail domain entirely, with its mailboxes and their mail
// and its DKIM key: it undoes an import that brought the domain in.
func (m *Manager) Remove(domain string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	dom, err := m.loadDomain(domain)
	if err != nil || dom == nil {
		return err
	}
	all, err := m.Domains()
	if err != nil {
		return err
	}
	path := m.domainPath(domain)
	steps := []mutate.Step{{
		Desc: "forget mail domain " + domain,
		Do:   func() error { return removeIfExists(path) },
		Undo: func() error { return writeJSON(path, dom) },
	}}
	ss, err := m.syncSteps(replace(all, domain, nil))
	if err != nil {
		return err
	}
	steps = append(steps, ss...)
	steps = append(steps, m.dnsStep(domain)...)
	steps = append(steps, mutate.Step{
		Desc: "remove the DKIM key and the mail of " + domain,
		Do: func() error {
			if err := os.RemoveAll(m.Folder(dom.User, domain)); err != nil {
				return err
			}
			return removeIfExists(m.dkimKeyPath(domain))
		},
	})
	return mutate.Apply(steps)
}
