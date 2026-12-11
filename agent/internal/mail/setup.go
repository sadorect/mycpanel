package mail

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// certPaths are the files Postfix and Dovecot present: the chosen site's
// certificate, or the distribution's self-signed one.
func (m *Manager) certPaths(s Setup) (cert, key string) {
	if s.CertDomain != "" && m.Cert != nil {
		if c, k, _, ok := m.Cert(s.CertDomain); ok {
			return c, k
		}
	}
	return m.SnakeoilCert, m.SnakeoilKey
}

func covers(names []string, host string) bool {
	for _, n := range names {
		if n == host || (strings.HasPrefix(n, "*.") && strings.Count(host, ".") == strings.Count(n, ".") && strings.HasSuffix(host, n[1:])) {
			return true
		}
	}
	return false
}

func (m *Manager) postconf(args ...string) (string, error) {
	ctx, cancel := ctx30()
	defer cancel()
	out, err := m.Run(ctx, m.Postconf[0], append(append([]string{}, m.Postconf[1:]...), args...)...)
	if err != nil {
		return "", fmt.Errorf("postconf %s: %s", strings.Join(args, " "), toolOutput(out, err))
	}
	return string(out), nil
}

// explicit returns a main.cf parameter's value if it is set in main.cf.
func (m *Manager) explicit(name string) (*string, error) {
	out, err := m.postconf("-n", name)
	if err != nil {
		return nil, err
	}
	line := strings.TrimSpace(out)
	if line == "" {
		return nil, nil
	}
	_, v, _ := strings.Cut(line, "=")
	v = strings.TrimSpace(v)
	return &v, nil
}

func (m *Manager) hasProtocol(name string) bool {
	if m.ProtocolsDir == "" {
		return true
	}
	_, err := os.Stat(filepath.Join(m.ProtocolsDir, name+".protocol"))
	return err == nil
}

func (m *Manager) test(desc string, cmd []string, what string) mutate.Step {
	return mutate.Step{Desc: desc, Do: func() error {
		ctx, cancel := ctx30()
		defer cancel()
		out, err := m.Run(ctx, cmd[0], cmd[1:]...)
		if err != nil {
			return &domains.ConfigTestError{Output: what + ": " + toolOutput(out, err)}
		}
		return nil
	}}
}

// Setup turns on (or changes) the server's mail service: Postfix for
// receiving and authenticated sending, Dovecot for mailboxes, OpenDKIM.
func (m *Manager) Setup(spec SetupSpec) (*Result, error) {
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(spec.Hostname)), ".")
	if err := domains.ValidateDomain(host); err != nil && !strings.HasPrefix(host, "www.") {
		return nil, domains.Invalid("the mail host name must be a full host name such as mail.example.com")
	}
	if spec.SizeLimitMB == 0 {
		spec.SizeLimitMB = 25
	}
	if spec.SizeLimitMB < 1 || spec.SizeLimitMB > 200 {
		return nil, domains.Invalid("the message size limit must be 1-200 MB")
	}
	res := &Result{Status: "planned"}
	if spec.CertDomain != "" {
		if m.Cert == nil {
			return nil, domains.Invalid("HTTPS is not configured on this agent, so no site certificate can be used")
		}
		_, _, names, ok := m.Cert(spec.CertDomain)
		if !ok {
			return nil, domains.Invalid(spec.CertDomain + " has no HTTPS certificate")
		}
		if !covers(names, host) {
			return nil, domains.Invalid(fmt.Sprintf("the certificate of %s covers %s, not %s: create a site named %s with HTTPS, or pick a site whose certificate covers it", spec.CertDomain, strings.Join(names, ", "), host, host))
		}
	} else {
		res.Notes = append(res.Notes, "no certificate chosen: mail programs will warn about the self-signed certificate until a site whose certificate covers "+host+" is selected")
	}
	if !m.hasProtocol("imapd") || !m.hasProtocol("lmtpd") {
		return nil, domains.Invalid("Dovecot's IMAP and LMTP servers are not installed (packages dovecot-imapd and dovecot-lmtpd)")
	}
	if _, err := os.Stat(m.OpenDKIM); err != nil {
		return nil, domains.Invalid("OpenDKIM is not installed (package opendkim): " + m.OpenDKIM)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	old, err := m.loadSetup()
	if err != nil {
		return nil, err
	}
	ns := old
	ns.Enabled, ns.Hostname, ns.CertDomain, ns.SizeLimitMB = true, host, spec.CertDomain, spec.SizeLimitMB
	if spec.Spam != nil {
		sp := *spec.Spam
		if sp.Enabled {
			if sp, err = sp.normalize(); err != nil {
				return nil, err
			}
		}
		ns.Spam = sp
	}
	if spec.SRS != nil {
		ns.SRS = *spec.SRS
	}
	if spec.Webmail != nil {
		w := *spec.Webmail
		if w.Enabled {
			if w, err = w.normalize(); err != nil {
				return nil, err
			}
			if err := m.webmailAvailable(); err != nil {
				return nil, err
			}
		}
		ns.Webmail = w
	}
	if err := m.spamChecks(ns); err != nil {
		return nil, err
	}
	if err := m.srsChecks(ns); err != nil {
		return nil, err
	}
	first := !old.Enabled
	// a copy: the undo of "record the mail settings" writes the old one back
	ns.Original = map[string]*string{}
	for k, v := range old.Original {
		ns.Original[k] = v
	}
	if first {
		ns.Original, ns.MasterAdded = map[string]*string{}, nil
	}
	cert, key := m.certPaths(ns)
	if _, err := os.Stat(cert); err != nil && spec.CertDomain == "" {
		return nil, domains.Invalid("the self-signed certificate " + cert + " is missing (package ssl-cert); choose a site's certificate instead")
	}
	all, err := m.Domains()
	if err != nil {
		return nil, err
	}
	// Services restarted below run the new configuration; if a later step
	// fails, this first step's undo runs last (after every file is back)
	// and restarts them again on the old one.
	restarted := map[string]string{}
	steps := []mutate.Step{{Desc: "if a later step fails: restart the mail services again on the old configuration", Do: func() error { return nil }, Undo: func() error {
		var errs []string
		for _, unit := range []string{dkimService, "dovecot", "postfix"} {
			if action, ok := restarted[unit]; ok {
				if unit == dkimService && first {
					action = "stop" // its files are gone again
				}
				if err := m.systemctl(action, "--", unit+".service"); err != nil {
					errs = append(errs, unit+": "+err.Error())
				}
			}
		}
		if len(errs) > 0 {
			return errors.New("restoring running services: " + strings.Join(errs, "; "))
		}
		return nil
	}}}

	if b, err := os.ReadFile(m.mainDropIn()); err == nil && !strings.Contains(firstLine(string(b)), marker) {
		return nil, domains.Conflict(m.mainDropIn() + " exists and was not written by mycpanel; refusing to overwrite it")
	}
	// the host key first: the DKIM tables name it
	steps = append(steps, m.hostKeySteps(old, &ns)...)
	// shared files (empty tables on first setup), certificates per name and
	// Dovecot's main settings
	ss, err := m.syncStepsFor(ns, all)
	if err != nil {
		return nil, err
	}
	// reloads and the Dovecot check in syncSteps are not needed here:
	// everything is checked and restarted below
	for _, s := range ss {
		if !strings.HasPrefix(s.Desc, "reload") && !strings.HasPrefix(s.Desc, "check Dovecot") {
			steps = append(steps, s)
		}
	}
	auth, _ := m.renderDovecot(ns, nil)
	for _, f := range []struct{ path, content string }{{m.authDropIn(), auth}} {
		if b, err := os.ReadFile(f.path); err == nil && !strings.Contains(firstLine(string(b)), marker) {
			return nil, domains.Conflict(f.path + " exists and was not written by mycpanel; refusing to overwrite it")
		}
		if s, ok := fileStep("write Dovecot settings "+f.path, f.path, f.content, 0o644, nil); ok {
			steps = append(steps, s)
		}
	}
	conf, unit := m.renderDKIMConf()
	if s, ok := fileStep("write DKIM settings "+m.dkimConfPath(), m.dkimConfPath(), conf, 0o644, nil); ok {
		steps = append(steps, s)
	}
	if s, ok := fileStep("write TrustedHosts", filepath.Join(m.DKIMDir, "TrustedHosts"), "# "+marker+"\n127.0.0.1\n::1\nlocalhost\n", 0o644, nil); ok {
		steps = append(steps, s)
	}
	unitChanged := false
	if s, ok := fileStep("write the "+dkimService+" service unit", m.DKIMUnit, unit, 0o644, nil); ok {
		steps = append(steps, s, mutate.Step{Desc: "systemctl daemon-reload", Do: func() error { return m.systemctl("daemon-reload") }, Undo: func() error { return m.systemctl("daemon-reload") }})
		unitChanged = true
	}
	// main.cf: record what was there before the first setup
	params := m.mainParams(ns, cert, key)
	for _, p := range params {
		p := p
		cur, err := m.explicit(p[0])
		if err != nil {
			return nil, err
		}
		// settings managed since a later version are recorded when first set
		if _, known := ns.Original[p[0]]; first || !known {
			ns.Original[p[0]] = cur
		}
		if cur != nil && *cur == p[1] {
			continue
		}
		steps = append(steps, mutate.Step{
			Desc: "set " + p[0] + " = " + p[1] + " in Postfix's main.cf",
			Do:   func() error { _, err := m.postconf("-e", p[0]+"="+p[1]); return err },
			Undo: func() error { return m.restoreParam(p[0], cur) },
		})
	}
	restore, err := m.srsParamSteps(ns)
	if err != nil {
		return nil, err
	}
	steps = append(steps, restore...)
	added := map[string]bool{}
	for _, n := range old.MasterAdded {
		added[n] = true
	}
	for _, svc := range masterServices {
		svc := svc
		cur, err := m.postconf("-M", svc.Name)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(cur) != "" && !added[svc.Name] {
			return nil, domains.Conflict("Postfix's master.cf already defines " + svc.Name + "; remove it (mycpanel configures the submission ports itself)")
		}
		if strings.TrimSpace(cur) != "" {
			continue
		}
		ns.MasterAdded = append(ns.MasterAdded, svc.Name)
		steps = append(steps, mutate.Step{
			Desc: "add " + strings.Fields(svc.Entry)[0] + " (port " + map[string]string{"submission/inet": "587, STARTTLS", "submissions/inet": "465, TLS"}[svc.Name] + ") to master.cf: logins required, senders checked",
			Do: func() error {
				if _, err := m.postconf("-M", svc.Name+"="+svc.Entry); err != nil {
					return err
				}
				for _, p := range append(append([]string{}, svc.Params...), submissionParams...) {
					if _, err := m.postconf("-P", svc.Name+"/"+p); err != nil {
						return err
					}
				}
				return nil
			},
			Undo: func() error { _, err := m.postconf("-MX", svc.Name); return err },
		})
	}
	steps = append(steps, m.sieveSteps()...)
	steps = append(steps,
		m.test("check Postfix's configuration (postfix check)", m.PostfixCheck, "postfix"),
		m.test("check Dovecot's configuration (doveconf)", m.DovecotTest, "dovecot"),
		m.test("check the DKIM configuration (opendkim -n)", []string{m.OpenDKIM, "-n", "-x", m.dkimConfPath()}, "opendkim"),
	)
	// rspamd before Postfix's reload: the milter must answer when Postfix uses it
	ss2, err := m.spamSteps(old, ns)
	if err != nil {
		return nil, err
	}
	steps = append(steps, ss2...)
	// postsrsd before Postfix's reload: cleanup asks it for every message
	steps = append(steps, m.srsSteps(old, ns)...)
	wm, err := m.webmailSteps(old, ns)
	if err != nil {
		return nil, err
	}
	steps = append(steps, wm...)
	if ns.Webmail.Enabled && !(old.Enabled && old.Webmail.Enabled) {
		res.Notes = append(res.Notes, fmt.Sprintf("webmail will be at %s: open port %d in the firewall", WebmailURL(ns), ns.Webmail.Port))
	}
	steps = append(steps, mutate.Step{
		Desc: "record the mail settings",
		Do:   func() error { return writeJSON(m.setupPath(), ns) },
		Undo: func() error {
			if first && !old.Enabled && old.Hostname == "" {
				return removeIfExists(m.setupPath())
			}
			return writeJSON(m.setupPath(), old)
		},
	})
	dkimAction := "restart"
	if !unitChanged && m.active(dkimService) {
		dkimAction = "reload"
	}
	steps = append(steps,
		mutate.Step{Desc: "start DKIM signing (" + dkimService + ") and enable it at boot", Do: func() error {
			if err := m.systemctl("enable", "--", dkimService+".service"); err != nil {
				return err
			}
			restarted[dkimService] = "restart"
			return m.systemctl(dkimAction, "--", dkimService+".service")
		}},
		mutate.Step{Desc: "restart Dovecot (new listeners and logins)", Do: func() error {
			restarted["dovecot"] = "restart"
			return m.systemctl("restart", "--", "dovecot.service")
		}},
		mutate.Step{Desc: "reload Postfix (or start it)", Do: func() error {
			restarted["postfix"] = "reload"
			if m.active("postfix") {
				return m.systemctl("reload", "--", "postfix.service")
			}
			return m.systemctl("restart", "--", "postfix.service")
		}},
	)
	refreshed := map[string]bool{}
	for _, d := range all {
		steps = append(steps, m.dnsStep(d.Domain)...)
		refreshed[d.Domain] = true
	}
	// the host name's SPF and DKIM records
	for _, z := range []string{m.hostZone(host), m.hostZone(old.Hostname)} {
		if z != "" && !refreshed[z] && m.DNSRefresh != nil {
			z := z
			refreshed[z] = true
			steps = append(steps, mutate.Step{Desc: "publish the host name's mail records in the zone " + z, Do: func() error { return m.DNSRefresh(z) }})
		}
	}
	if first {
		res.Notes = append(res.Notes,
			"open these ports in the firewall: 25 (incoming mail), 465 and 587 (sending), 993 (IMAP), 995 (POP3); some providers block outgoing port 25 until asked",
			"set the reverse DNS (PTR) of the server's address to "+host+" at the hosting provider: many receivers reject mail otherwise",
			"PHP sites sending with mail() go through Postfix and are DKIM-signed: with a From of a mail domain by its key, otherwise (ACCOUNT@"+host+") by the host name's key, whose records are on the settings page")
	}
	return m.finish(res, steps, spec.DryRun, map[bool]string{true: "enabled", false: "updated"}[first])
}

func (m *Manager) restoreParam(name string, val *string) error {
	if val == nil {
		_, err := m.postconf("-X", name)
		return err
	}
	_, err := m.postconf("-e", name+"="+*val)
	return err
}

// Teardown turns the mail service off (only without mail domains): the
// original Postfix settings come back, Dovecot and OpenDKIM files go.
func (m *Manager) Teardown(dryRun bool) (*Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.loadSetup()
	if err != nil {
		return nil, err
	}
	res := &Result{Status: "planned"}
	if !s.Enabled {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	ds, err := m.Domains()
	if err != nil {
		return nil, err
	}
	if len(ds) > 0 {
		return nil, domains.Conflict(fmt.Sprintf("mail is still enabled for %d domain(s); turn it off there first", len(ds)))
	}
	cert, key := m.certPaths(s)
	cur := map[string]string{}
	for _, p := range m.mainParams(s, cert, key) {
		cur[p[0]] = p[1]
	}
	var steps []mutate.Step
	steps = append(steps, mutate.Step{Desc: "stop DKIM signing and disable it at boot", Do: func() error {
		return m.systemctl("disable", "--now", "--", dkimService+".service")
	}, Undo: func() error { return m.systemctl("enable", "--now", "--", dkimService+".service") }})
	for _, name := range s.MasterAdded {
		name := name
		steps = append(steps, mutate.Step{Desc: "remove " + name + " from master.cf", Do: func() error { _, err := m.postconf("-MX", name); return err }})
	}
	for name, orig := range s.Original {
		name, orig := name, orig
		was := "unset"
		if orig != nil {
			was = *orig
		}
		steps = append(steps, mutate.Step{
			Desc: "restore " + name + " in main.cf (" + was + ")",
			Do:   func() error { return m.restoreParam(name, orig) },
			Undo: func() error { _, err := m.postconf("-e", name+"="+cur[name]); return err },
		})
	}
	off := s
	off.Spam.Enabled = false
	spamOff, err := m.spamSteps(s, off)
	if err != nil {
		return nil, err
	}
	steps = append(steps, spamOff...)
	off.SRS = false
	steps = append(steps, m.srsSteps(s, off)...)
	off.Webmail.Enabled = false
	wm, err := m.webmailSteps(s, off)
	if err != nil {
		return nil, err
	}
	steps = append(steps, wm...)
	steps = append(steps, m.srsRemoveSteps()...)
	paths := []string{m.authDropIn(), m.mainDropIn(), m.DKIMUnit}
	if s.HostSelector != "" {
		paths = append(paths, m.dkimKeyPath(s.Hostname))
	}
	if m.SieveDir != "" {
		paths = append(paths, m.beforeScript(), strings.TrimSuffix(m.beforeScript(), ".sieve")+".svbin")
	}
	for _, p := range paths {
		p := p
		old, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(p, ".private") {
			mode = 0o600 // a DKIM key
		}
		steps = append(steps, mutate.Step{Desc: "remove " + p, Do: func() error { return removeIfExists(p) }, Undo: func() error { return writeAtomic(p, old, mode) }})
	}
	steps = append(steps,
		m.test("check Postfix's configuration (postfix check)", m.PostfixCheck, "postfix"),
		m.test("check Dovecot's configuration (doveconf)", m.DovecotTest, "dovecot"),
		mutate.Step{Desc: "forget the mail settings", Do: func() error {
			s2 := s
			s2.Enabled, s2.Original, s2.MasterAdded = false, nil, nil
			return writeJSON(m.setupPath(), s2)
		}, Undo: func() error { return writeJSON(m.setupPath(), s) }},
		mutate.Step{Desc: "systemctl daemon-reload, restart Dovecot, reload Postfix", Do: func() error {
			m.systemctl("daemon-reload")
			if err := m.systemctl("restart", "--", "dovecot.service"); err != nil {
				return err
			}
			return m.reloadIfActive("postfix")
		}},
	)
	return m.finish(res, steps, dryRun, "disabled")
}

// CertsRenewed reloads Postfix and Dovecot when a certificate they serve
// was renewed (they read certificates at start), after rebuilding the SNI
// table, which holds copies of the certificates.
func (m *Manager) CertsRenewed(renewed []string) error {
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
	used := map[string]bool{s.CertDomain: s.CertDomain != ""}
	for _, d := range ds {
		if _, ok := m.sniCert(d.Domain); ok {
			used[d.Domain] = true
		}
	}
	hit := false
	for _, d := range renewed {
		hit = hit || used[d]
	}
	if !hit {
		return nil
	}
	steps, err := m.syncSteps(ds)
	if err != nil {
		return err
	}
	steps = append(steps, mutate.Step{Desc: "reload Postfix and Dovecot", Do: m.reloadMail})
	return mutate.Apply(steps)
}

// CertInUse reports whether a site's certificate is the mail certificate
// (the site cannot be deleted or lose HTTPS while it is).
func (m *Manager) CertInUse(domain string) bool {
	s := m.setup()
	return s.Enabled && s.CertDomain == domain
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
