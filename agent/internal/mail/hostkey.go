package mail

import (
	"os"
	"strings"

	"github.com/sadorect/mycpanel/agent/internal/dns"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// The host key: mail sent on this server whose From is not a mail domain
// (PHP's mail() and sendmail use ACCOUNT@HOSTNAME by default: myorigin is
// the host name) is signed with a DKIM key for the mail host name, whose
// SPF and DKIM records are published when its zone is hosted here and
// listed on the settings page otherwise.

// hostSigned reports whether the host name gets a key of its own (not when
// it is itself a mail domain, whose key signs it).
func hostSigned(s Setup, ds []Domain) bool {
	if s.HostSelector == "" || s.Hostname == "" {
		return false
	}
	for _, d := range ds {
		if d.Domain == s.Hostname {
			return false
		}
	}
	return true
}

// hostKeySteps creates the host key on first setup and when the host name
// changes (the old one goes). ns is filled in when the step runs.
func (m *Manager) hostKeySteps(old Setup, ns *Setup) []mutate.Step {
	path := m.dkimKeyPath(ns.Hostname)
	if _, err := os.Stat(path); err == nil && ns.HostSelector != "" && old.Hostname == ns.Hostname && ns.HostDKIMPublic != "" {
		return nil
	}
	ns.HostSelector, ns.HostDKIMPublic = "mc"+m.now().UTC().Format("200601"), ""
	steps := []mutate.Step{{
		Desc: "create a 2048-bit DKIM key for mail sent from " + ns.Hostname + " (local PHP and sendmail) " + path,
		Do: func() error {
			pub, err := m.makeDKIMKey(path)
			ns.HostDKIMPublic = pub
			return err
		},
		Undo: func() error { return removeIfExists(path) },
	}}
	if old.Hostname != "" && old.Hostname != ns.Hostname && old.HostSelector != "" {
		oldPath := m.dkimKeyPath(old.Hostname)
		if b, err := os.ReadFile(oldPath); err == nil && !m.isMailDomain(old.Hostname) {
			steps = append(steps, mutate.Step{Desc: "remove the DKIM key of the previous host name " + oldPath,
				Do: func() error { return removeIfExists(oldPath) }, Undo: func() error { return writeAtomic(oldPath, b, 0o600) }})
		}
	}
	return steps
}

func (m *Manager) isMailDomain(name string) bool {
	d, err := m.loadDomain(name)
	return err == nil && d != nil
}

// hostRecords are the host name's records (absolute names).
func hostRecords(s Setup) []dns.Record {
	if s.HostSelector == "" || s.HostDKIMPublic == "" {
		return nil
	}
	return []dns.Record{
		{Name: s.Hostname, Type: "TXT", Value: "v=spf1 a mx ~all"},
		{Name: s.HostSelector + "._domainkey." + s.Hostname, Type: "TXT", Value: "v=DKIM1; k=rsa; p=" + s.HostDKIMPublic},
	}
}

// hostRecordsIn are those records relative to a zone containing the host name.
func hostRecordsIn(s Setup, zone string, ds []Domain) []dns.Record {
	if !hostSigned(s, ds) {
		return nil
	}
	var out []dns.Record
	for _, r := range hostRecords(s) {
		if label, ok := within(r.Name, zone); ok {
			r.Name, r.Managed = label, "mail"
			out = append(out, r)
		}
	}
	return out
}

// hostZone is the zone hosted here that contains the host name ("" if none).
func (m *Manager) hostZone(host string) string {
	if m.ZoneHosted == nil {
		return ""
	}
	parts := strings.Split(host, ".")
	for i := 0; i < len(parts)-1; i++ {
		z := strings.Join(parts[i:], ".")
		if m.ZoneHosted(z) {
			return z
		}
	}
	return ""
}
