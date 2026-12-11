package mail

import (
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// SRS: mail forwarded to another provider keeps its original sender, whose
// SPF does not list this server, so it would fail there. postsrsd rewrites
// the envelope sender of such mail to SRS0=...@HOSTNAME (and bounces back
// to the original sender); Postfix asks it through a socketmap. It runs as
// our own unit with our own configuration, next to any packaged instance.

const srsService = "mycpanel-postsrsd"

func (m *Manager) srsAvailable() bool {
	if m.PostSRSd == "" {
		return false
	}
	_, err := os.Stat(m.PostSRSd)
	return err == nil
}

func (m *Manager) srsConf() string    { return filepath.Join(m.SRSDir, "postsrsd.conf") }
func (m *Manager) srsDomains() string { return filepath.Join(m.SRSDir, "domains") }
func (m *Manager) srsSecret() string  { return filepath.Join(m.SRSDir, "secret") }

// srsParams are Postfix's settings for SRS: envelope senders leaving are
// rewritten, SRS recipients (bounces) are turned back.
func (m *Manager) srsParams() [][2]string {
	return [][2]string{
		{"sender_canonical_maps", m.SRSMap + ":forward"},
		{"sender_canonical_classes", "envelope_sender"},
		{"recipient_canonical_maps", m.SRSMap + ":reverse"},
		{"recipient_canonical_classes", "envelope_recipient, header_recipient"},
	}
}

func (m *Manager) renderSRS(s Setup) (conf, unit string) {
	q := func(v string) string { return `"` + strings.ReplaceAll(v, `"`, ``) + `"` }
	conf = "# " + marker + " (do not edit: changes are overwritten)\n" +
		"domains-file = " + q(m.srsDomains()) + "\n" +
		"srs-domain = " + q(s.Hostname) + "\n" +
		"socketmap = " + q(m.SRSSocket) + "\n" +
		"keep-alive = 30\n" +
		"original-envelope = embedded\n" +
		"secrets-file = " + q(m.srsSecret()) + "\n" +
		"separator = \"=\"\nhash-length = 4\nhash-minimum = 4\nalways-rewrite = off\n" +
		"unprivileged-user = " + q(m.SRSUser) + "\n" +
		"chroot-dir = " + q(m.SRSChroot) + "\n" +
		"syslog = on\n"
	unit = "# " + marker + "\n[Unit]\nDescription=mycpanel: sender rewriting (SRS) for forwarded mail\nBefore=postfix.service\nAfter=network.target\n\n" +
		"[Service]\nExecStart=" + m.PostSRSd + " -C " + m.srsConf() + "\nRestart=on-failure\n\n[Install]\nWantedBy=multi-user.target\n"
	return conf, unit
}

// srsDomainList: postsrsd leaves mail from these domains alone (they are
// ours: their SPF lists this server).
func srsDomainList(s Setup, ds []Domain) string {
	var b strings.Builder
	b.WriteString(s.Hostname + "\n")
	for _, d := range ds {
		b.WriteString(d.Domain + "\n")
	}
	return b.String()
}

// srsDomainSteps keeps the domain list current (postsrsd reads it at start).
func (m *Manager) srsDomainSteps(s Setup, ds []Domain) []mutate.Step {
	if !s.Enabled || !s.SRS || m.SRSDir == "" {
		return nil
	}
	st, ok := fileStep("write the domains sender rewriting leaves alone "+m.srsDomains(), m.srsDomains(), srsDomainList(s, ds), 0o644, nil)
	if !ok {
		return nil
	}
	return []mutate.Step{st, {Desc: "reload sender rewriting (restarted: it reads its domains at start)", Do: func() error {
		if !m.active(srsService) {
			return nil
		}
		return m.systemctl("restart", "--", srsService+".service")
	}}}
}

// srsSteps turns SRS on (configuration, secret, unit, start) or off.
// The domain list is written by the shared sync steps, before these.
func (m *Manager) srsSteps(old, ns Setup) []mutate.Step {
	if m.SRSDir == "" {
		return nil
	}
	var steps []mutate.Step
	if !ns.SRS {
		if !old.SRS || !old.Enabled {
			return nil
		}
		steps = append(steps, mutate.Step{Desc: "stop sender rewriting (" + srsService + ") and disable it at boot", Do: func() error {
			return m.systemctl("disable", "--now", "--", srsService+".service")
		}, Undo: func() error { return m.systemctl("enable", "--now", "--", srsService+".service") }})
		return steps
	}
	conf, unit := m.renderSRS(ns)
	changed := !old.SRS || !old.Enabled
	steps = append(steps, mutate.Step{Desc: "create " + m.SRSDir, Do: func() error { return os.MkdirAll(m.SRSDir, 0o755) }})
	created := false
	steps = append(steps, mutate.Step{
		Desc: "create the secret SRS addresses are signed with " + m.srsSecret() + " (once)",
		Do: func() error {
			if _, err := os.Stat(m.srsSecret()); err == nil {
				return nil
			}
			b := make([]byte, 24)
			if _, err := rand.Read(b); err != nil {
				return err
			}
			created = true
			return writeAtomic(m.srsSecret(), []byte(base64.StdEncoding.EncodeToString(b)+"\n"), 0o600)
		},
		Undo: func() error {
			if created {
				return removeIfExists(m.srsSecret())
			}
			return nil
		},
	})
	if st, ok := fileStep("write sender rewriting settings "+m.srsConf(), m.srsConf(), conf, 0o644, nil); ok {
		steps = append(steps, st)
		changed = true
	}
	if st, ok := fileStep("write the "+srsService+" service unit", m.SRSUnit, unit, 0o644, nil); ok {
		steps = append(steps, st, mutate.Step{Desc: "systemctl daemon-reload", Do: func() error { return m.systemctl("daemon-reload") }, Undo: func() error { return m.systemctl("daemon-reload") }})
		changed = true
	}
	if changed {
		steps = append(steps, mutate.Step{Desc: "start sender rewriting (" + srsService + ") and enable it at boot", Do: func() error {
			if err := m.systemctl("enable", "--", srsService+".service"); err != nil {
				return err
			}
			return m.systemctl("restart", "--", srsService+".service")
		}, Undo: func() error {
			if old.SRS && old.Enabled {
				return m.systemctl("restart", "--", srsService+".service")
			}
			return m.systemctl("disable", "--now", "--", srsService+".service")
		}})
	}
	return steps
}

// srsParamSteps restores Postfix's own settings when SRS is turned off.
func (m *Manager) srsParamSteps(ns Setup) ([]mutate.Step, error) {
	if ns.SRS || m.SRSMap == "" {
		return nil, nil
	}
	var steps []mutate.Step
	for _, p := range m.srsParams() {
		name := p[0]
		orig, known := ns.Original[name]
		if !known {
			continue
		}
		cur, err := m.explicit(name)
		if err != nil {
			return nil, err
		}
		if (cur == nil) == (orig == nil) && (cur == nil || *cur == *orig) {
			continue
		}
		was := "unset"
		if orig != nil {
			was = *orig
		}
		steps = append(steps, mutate.Step{
			Desc: "restore " + name + " in main.cf (" + was + ")",
			Do:   func() error { return m.restoreParam(name, orig) },
			Undo: func() error { return m.restoreParam(name, cur) },
		})
	}
	return steps, nil
}

// srsRemoveSteps removes our files (teardown).
func (m *Manager) srsRemoveSteps() []mutate.Step {
	if m.SRSDir == "" {
		return nil
	}
	var steps []mutate.Step
	for _, p := range []string{m.srsConf(), m.srsDomains(), m.srsSecret(), m.SRSUnit} {
		p := p
		old, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		mode := os.FileMode(0o644)
		if p == m.srsSecret() {
			mode = 0o600
		}
		steps = append(steps, mutate.Step{Desc: "remove " + p, Do: func() error { return removeIfExists(p) }, Undo: func() error { return writeAtomic(p, old, mode) }})
	}
	return steps
}

func (m *Manager) srsChecks(s Setup) error {
	if !s.SRS {
		return nil
	}
	if !m.srsAvailable() {
		return domains.Invalid("sender rewriting needs postsrsd 2 (package postsrsd)")
	}
	if b, err := os.ReadFile(m.SRSUnit); err == nil && !strings.Contains(firstLine(string(b)), marker) {
		return domains.Conflict(m.SRSUnit + " exists and was not written by mycpanel; refusing to overwrite it")
	}
	return nil
}
