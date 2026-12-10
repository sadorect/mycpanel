package mail

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sadorect/mycpanel/agent/internal/certs"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// Mail clients may connect to mail.DOMAIN instead of the server's mail host
// name when the site of DOMAIN has a certificate covering it: Postfix and
// Dovecot then pick that certificate by SNI.

type sniEntry struct {
	Host, Chain, Key string
}

// ClientHost is the name a domain's mail clients should use.
func (m *Manager) ClientHost(s Setup, domain string) string {
	if _, ok := m.sniCert(domain); ok {
		return "mail." + domain
	}
	return s.Hostname
}

func (m *Manager) sniCert(domain string) (sniEntry, bool) {
	if m.Cert == nil {
		return sniEntry{}, false
	}
	chain, key, names, ok := m.Cert(domain)
	host := "mail." + domain
	if !ok || !certs.Covers(names, host) {
		return sniEntry{}, false
	}
	return sniEntry{Host: host, Chain: chain, Key: key}, true
}

// sniEntries: the default host name (as Postfix advises, so its SNI gets
// a positive answer) and every mail domain whose certificate covers mail.D.
func (m *Manager) sniEntries(s Setup, ds []Domain) []sniEntry {
	cert, key := m.certPaths(s)
	out := []sniEntry{{Host: s.Hostname, Chain: cert, Key: key}}
	for _, d := range ds {
		if e, ok := m.sniCert(d.Domain); ok && e.Host != s.Hostname {
			out = append(out, e)
		}
	}
	sort.Slice(out[1:], func(i, j int) bool { return out[1+i].Host < out[1+j].Host })
	return out
}

func (m *Manager) sniDir() string { return filepath.Join(m.MapDir, "sni-chains") }

// dbType is Postfix's default indexed table type (hash or lmdb): postmap -F
// needs an indexed table.
func (m *Manager) dbType() string {
	if t, err := m.postconf("-h", "default_database_type"); err == nil && strings.TrimSpace(t) != "" {
		return strings.TrimSpace(t)
	}
	return "hash"
}

func (m *Manager) sniMap() string { return m.dbType() + ":" + m.mapPath("sni") }

// sniSteps write one key-plus-chain file per name (Postfix's format), the
// SNI table, and index it with postmap -F, which copies the files' contents
// into the table: it is rebuilt whenever a certificate changes.
func (m *Manager) sniSteps(entries []sniEntry) ([]mutate.Step, bool, error) {
	var steps []mutate.Step
	changed := false
	var table strings.Builder
	table.WriteString("# " + marker + " (do not edit: changes are overwritten)\n")
	keep := map[string]bool{}
	for _, e := range entries {
		k, err := os.ReadFile(e.Key)
		if err != nil {
			return nil, false, fmt.Errorf("certificate key for %s: %w", e.Host, err)
		}
		c, err := os.ReadFile(e.Chain)
		if err != nil {
			return nil, false, fmt.Errorf("certificate for %s: %w", e.Host, err)
		}
		path := filepath.Join(m.sniDir(), e.Host+".pem")
		keep[filepath.Base(path)] = true
		combined := strings.TrimRight(string(k), "\n") + "\n" + strings.TrimRight(string(c), "\n") + "\n"
		if st, ok := fileStep("write the key and certificate Postfix offers for "+e.Host, path, combined, 0o600, nil); ok {
			steps = append(steps, st)
			changed = true
		}
		fmt.Fprintf(&table, "%s %s\n", e.Host, path)
	}
	existing, _ := filepath.Glob(filepath.Join(m.sniDir(), "*.pem"))
	for _, f := range existing {
		if keep[filepath.Base(f)] {
			continue
		}
		f := f
		old, _ := os.ReadFile(f)
		steps = append(steps, mutate.Step{Desc: "remove " + f, Do: func() error { return removeIfExists(f) }, Undo: func() error { return writeAtomic(f, old, 0o600) }})
		changed = true
	}
	if st, ok := fileStep("write Postfix's SNI table "+m.mapPath("sni"), m.mapPath("sni"), table.String(), 0o644, nil); ok {
		steps = append(steps, st)
		changed = true
	}
	db := m.dbType()
	ext := map[string]string{"hash": ".db", "btree": ".db", "lmdb": ".lmdb", "cdb": ".cdb"}[db]
	if _, err := os.Stat(m.mapPath("sni") + ext); err != nil {
		changed = true // never indexed
	}
	if !changed {
		return nil, false, nil
	}
	var backup map[string][]byte
	steps = append(steps, mutate.Step{
		Desc: "index the SNI table (postmap -F " + db + ":" + m.mapPath("sni") + ")",
		Do: func() error {
			backup = map[string][]byte{}
			indexes, _ := filepath.Glob(m.mapPath("sni") + ".*")
			for _, f := range indexes {
				backup[f], _ = os.ReadFile(f)
			}
			ctx, cancel := ctx30()
			defer cancel()
			out, err := m.Run(ctx, m.Postmap[0], append(append([]string{}, m.Postmap[1:]...), "-F", db+":"+m.mapPath("sni"))...)
			if err != nil {
				return fmt.Errorf("postmap -F: %s", toolOutput(out, err))
			}
			// the index holds private keys
			indexes, _ = filepath.Glob(m.mapPath("sni") + ".*")
			for _, f := range indexes {
				if err := os.Chmod(f, 0o600); err != nil {
					return err
				}
			}
			return nil
		},
		Undo: func() error {
			for f, b := range backup {
				if err := writeAtomic(f, b, 0o600); err != nil {
					return err
				}
			}
			return nil
		},
	})
	return steps, true, nil
}

// CertChanged updates the certificates mail serves after a site's
// certificate was obtained, uploaded or removed.
func (m *Manager) CertChanged(domain string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.setup()
	if !s.Enabled {
		return nil
	}
	ds, err := m.Domains()
	if err != nil {
		return err
	}
	steps, err := m.syncSteps(ds)
	if err != nil {
		return err
	}
	if s.CertDomain == domain {
		steps = append(steps, mutate.Step{Desc: "reload Postfix and Dovecot (new default certificate)", Do: m.reloadMail})
	}
	return mutate.Apply(steps)
}

func (m *Manager) reloadMail() error {
	if err := m.reloadIfActive("postfix"); err != nil {
		return err
	}
	return m.reloadIfActive("dovecot")
}
