package domains

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"strings"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/certs"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// HTTPSSpec is the desired TLS state of a site.
type HTTPSSpec struct {
	Domain string `json:"domain"`
	Enable bool   `json:"enable"`
	HSTS   bool   `json:"hsts"`
	WWW    bool   `json:"www"` // also cover www.<domain> (HTTP-01: only if it resolves)
	// Method: "" or "http-01", "dns-01" (zone hosted here; allows
	// Wildcard), "upload" (Cert and Key in PEM).
	Method   string `json:"method"`
	Wildcard bool   `json:"wildcard"` // dns-01: also *.<domain>
	Mail     bool   `json:"mail"`     // also cover mail.<domain>, so mail clients can use it
	Cert     string `json:"cert,omitempty"`
	Key      string `json:"key,omitempty"`
	DryRun   bool   `json:"dry_run"`
}

// Redacted is the spec as audited: never the private key.
func (s HTTPSSpec) Redacted() HTTPSSpec {
	if s.Key != "" {
		s.Key = "(redacted)"
	}
	if s.Cert != "" {
		s.Cert = fmt.Sprintf("(%d bytes)", len(s.Cert))
	}
	return s
}

const (
	MethodHTTP   = ""
	MethodDNS    = "dns-01"
	MethodUpload = "upload"
)

func (m *Manager) resolve(host string) ([]string, error) {
	if m.Resolve != nil {
		return m.Resolve(host)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupHost(ctx, host)
}

// certNames works out which names to request, checking DNS first so an
// obviously failing request never reaches the CA (failures are rate-limited).
func (m *Manager) certNames(spec HTTPSSpec, rec *Record, res *Result) ([]string, error) {
	addrs, err := m.resolve(spec.Domain)
	if err != nil || len(addrs) == 0 {
		return nil, invalid(spec.Domain + " does not resolve in DNS yet; point its A/AAAA record at this server, then try again")
	}
	names := []string{spec.Domain}
	for _, extra := range []struct {
		want   bool
		prefix string
	}{{spec.WWW, "www."}, {spec.Mail, "mail."}} {
		if !extra.want {
			continue
		}
		if a, err := m.resolve(extra.prefix + spec.Domain); err == nil && len(a) > 0 {
			names = append(names, extra.prefix+spec.Domain)
			addrs = append(addrs, a...)
		} else {
			res.Notes = append(res.Notes, extra.prefix+spec.Domain+" does not resolve, so the certificate does not cover it")
		}
	}
	names = append(names, m.aliasCertNames(MethodHTTP, rec.Aliases, spec.WWW, res)...)
	if !pointsHere(addrs) {
		res.Notes = append(res.Notes, "DNS for "+strings.Join(names, ", ")+" points at "+strings.Join(addrs, ", ")+
			", which is not an address of this machine; that is fine behind NAT or a proxy that forwards port 80, otherwise the CA cannot reach the site")
	}
	return names, nil
}

func pointsHere(addrs []string) bool {
	local, err := net.InterfaceAddrs()
	if err != nil {
		return true // cannot tell; do not warn
	}
	for _, a := range addrs {
		ip := net.ParseIP(a)
		for _, l := range local {
			if n, ok := l.(*net.IPNet); ok && n.IP.Equal(ip) {
				return true
			}
		}
	}
	return false
}

func sameNames(a, b []string) bool { return strings.Join(a, ",") == strings.Join(b, ",") }

// dnsNames is what a DNS-01 certificate covers. Nothing needs to resolve
// yet, but the zone must be hosted here.
func (m *Manager) dnsNames(spec HTTPSSpec, rec *Record, res *Result) ([]string, error) {
	if m.DNSSolver == nil || (m.ZoneHosted == nil && m.DNSRoute == nil) {
		return nil, invalid("DNS validation needs DNS hosting on this agent (start it with --dns) or a DNS provider account")
	}
	if m.DNSRoute != nil {
		how, err := m.DNSRoute(spec.Domain)
		if err != nil {
			return nil, invalid(err.Error())
		}
		res.Notes = append(res.Notes, "DNS validation of "+spec.Domain+" through "+how)
	} else if !m.ZoneHosted(spec.Domain) {
		return nil, invalid("the DNS of " + spec.Domain + " is not hosted on this server: host it on the DNS page (and point the domain's name servers here at the registrar) to use DNS validation")
	}
	names := []string{spec.Domain}
	if spec.Wildcard {
		names = append(names, "*."+spec.Domain) // covers www. and mail. too
	} else {
		if spec.WWW {
			names = append(names, "www."+spec.Domain)
		}
		if spec.Mail {
			names = append(names, "mail."+spec.Domain)
		}
	}
	names = append(names, m.aliasCertNames(MethodDNS, rec.Aliases, spec.WWW || spec.Wildcard, res)...)
	if m.DelegationNote != nil && m.ZoneHosted != nil && m.ZoneHosted(spec.Domain) {
		if n := m.DelegationNote(spec.Domain); n != "" {
			res.Notes = append(res.Notes, n)
		}
	}
	return names, nil
}

// obtainFor obtains (or renews) a certificate the way its site's record says.
func (m *Manager) obtainFor(method string, names []string) error {
	ctx := context.Background()
	if method == MethodDNS {
		_, err := m.Certs.ObtainDNS(ctx, names, m.DNSSolver)
		return err
	}
	_, err := m.Certs.Obtain(ctx, names)
	return err
}

// SetHTTPS enables, changes or disables HTTPS for a site.
func (m *Manager) SetHTTPS(spec HTTPSSpec) (*Result, error) {
	if err := ValidateDomain(spec.Domain); err != nil {
		return nil, err
	}
	if m.Certs == nil {
		return nil, invalid("HTTPS is not configured on this agent (start it with --acme-email)")
	}
	if spec.Enable {
		if err := m.Web.CheckTLSSupport(m.Run, spec.HSTS); err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, err := m.load(spec.Domain)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, notFound(spec.Domain + " is not managed by mycpanel")
	}
	res := &Result{Domain: rec.Domain, User: rec.User, PHP: rec.PHP, DocRoot: rec.DocRoot, Status: "planned"}
	conf, _ := m.confPaths(rec.Domain)
	oldConfig, err := os.ReadFile(conf)
	if err != nil {
		return nil, fmt.Errorf("reading current config: %w", err)
	}
	updated := *rec

	if !spec.Enable {
		if rec.HTTPS == nil {
			res.Status, res.Steps = "unchanged", []string{}
			return res, nil
		}
		if m.CertInUse != nil && m.CertInUse(rec.Domain) {
			return nil, conflict("the certificate of " + rec.Domain + " is used for mail (Postfix and Dovecot); choose another one in the mail settings first")
		}
		updated.HTTPS = nil
		config, err := m.renderRecord(updated)
		if err != nil {
			return nil, err
		}
		res.Config = config
		steps := append(m.rewriteSteps(conf, config, oldConfig, res), m.recordStep(updated, *rec),
			mutate.Step{Desc: "remove the TLS certificate", Do: func() error { return m.Certs.Remove(rec.Domain) }})
		out, err := m.finish(res, steps, spec.DryRun, "updated")
		if err == nil && !spec.DryRun {
			m.certChanged(rec.Domain, out)
		}
		return out, err
	}

	var names []string
	var upload *certs.Upload
	switch spec.Method {
	case MethodHTTP, "http-01":
		spec.Method = MethodHTTP
		if spec.Wildcard {
			return nil, invalid("wildcard certificates need DNS validation")
		}
		names, err = m.certNames(spec, rec, res)
	case MethodDNS:
		names, err = m.dnsNames(spec, rec, res)
	case MethodUpload:
		upload, err = certs.ParseUpload([]byte(spec.Cert), []byte(spec.Key), rec.Domain, time.Now(), nil)
		var ue *certs.UploadError
		if errors.As(err, &ue) {
			err = invalid(ue.Msg)
		}
		if err == nil {
			names = upload.Info.Names
			res.Notes = append(res.Notes, upload.Notes...)
			for _, h := range []string{"www." + rec.Domain, "mail." + rec.Domain} {
				if !certs.Covers(names, h) && (h[0] == 'w' && spec.WWW || h[0] == 'm' && spec.Mail) {
					res.Notes = append(res.Notes, "the uploaded certificate does not cover "+h)
				}
			}
			if u := uncovered(names, rec.Aliases); len(u) > 0 {
				res.Notes = append(res.Notes, "the uploaded certificate does not cover the aliases "+strings.Join(u, ", ")+": over HTTP they redirect to https://"+rec.Domain)
			}
		}
	default:
		return nil, invalid("method must be http-01, dns-01 or upload")
	}
	if err != nil {
		return nil, err
	}
	updated.HTTPS = &HTTPS{Names: names, HSTS: spec.HSTS, Method: spec.Method}
	info, _ := m.Certs.Info(rec.Domain)
	oldMethod := ""
	if rec.HTTPS != nil {
		oldMethod = rec.HTTPS.Method
	}
	needCert := upload != nil || rec.HTTPS == nil || !sameNames(rec.HTTPS.Names, names) || info == nil || oldMethod == MethodUpload
	if !needCert && rec.HTTPS.HSTS == spec.HSTS && oldMethod == spec.Method {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	config, err := m.renderRecord(updated)
	if err != nil {
		return nil, err
	}
	res.Config = config

	var steps []mutate.Step
	if needCert {
		// 1. serve the challenge path over plain HTTP (older vhosts lack it)
		httpOnly := *rec
		httpOnly.HTTPS = nil
		challengeConfig, err := m.renderRecord(httpOnly)
		if err != nil {
			return nil, err
		}
		steps = append(steps, mutate.Step{Desc: "prepare the ACME challenge directory " + m.Certs.WebrootDir(), Do: m.Certs.EnsureDirs})
		if spec.Method == MethodHTTP && challengeConfig != string(oldConfig) {
			steps = append(steps, m.rewriteSteps(conf, challengeConfig, oldConfig, nil)...)
			oldConfig = []byte(challengeConfig)
		}
		// 2. obtain or install the certificate (the previous one is restored on failure)
		var oldChain, oldKey []byte
		desc := "request a certificate for " + strings.Join(names, ", ") + " (HTTP-01 challenge)"
		switch {
		case upload != nil:
			desc = fmt.Sprintf("install the uploaded certificate for %s (%s, expires %s)", strings.Join(names, ", "), upload.Info.Issuer, upload.Info.NotAfter.UTC().Format("2006-01-02"))
		case spec.Method == MethodDNS:
			desc = "request a certificate for " + strings.Join(names, ", ") + " (DNS-01: a TXT record in the zone, removed afterwards)"
		}
		steps = append(steps, mutate.Step{
			Desc: desc,
			Do: func() error {
				oldChain, oldKey = m.Certs.Backup(rec.Domain)
				if upload != nil {
					return m.Certs.Install(rec.Domain, upload)
				}
				return m.obtainFor(spec.Method, names)
			},
			Undo: func() error { return m.Certs.Restore(rec.Domain, oldChain, oldKey) },
		})
	}
	// 3. switch the vhost to HTTPS
	prev := oldConfig
	steps = append(steps, m.rewriteSteps(conf, config, prev, res)...)
	steps = append(steps, m.recordStep(updated, *rec))
	out, err := m.finish(res, steps, spec.DryRun, "updated")
	if err == nil && !spec.DryRun && needCert {
		m.certChanged(rec.Domain, out)
	}
	return out, err
}

func (m *Manager) certChanged(domain string, res *Result) {
	if m.CertChanged == nil {
		return
	}
	if err := m.CertChanged(domain); err != nil {
		res.Notes = append(res.Notes, "the certificate is installed, but updating the mail server with it failed: "+err.Error())
	}
}

// rewriteSteps replaces the vhost, tests and reloads, restoring old on failure.
func (m *Manager) rewriteSteps(conf, config string, old []byte, res *Result) []mutate.Step {
	return []mutate.Step{
		{
			Desc: "rewrite " + m.Web.Kind + " config " + conf,
			Do:   func() error { return writeAtomic(conf, []byte(config), 0o644) },
			Undo: func() error { return writeAtomic(conf, old, 0o644) },
		},
		m.webTestStep(),
		m.webReloadStep(res),
	}
}

func (m *Manager) recordStep(updated, old Record) mutate.Step {
	return mutate.Step{
		Desc: "update ownership record",
		Do:   func() error { return m.saveRecord(updated) },
		Undo: func() error { return m.saveRecord(old) },
	}
}

func (m *Manager) finish(res *Result, steps []mutate.Step, dryRun bool, status string) (*Result, error) {
	res.Steps = mutate.Descriptions(steps)
	if dryRun {
		return res, nil
	}
	if err := mutate.Apply(steps); err != nil {
		return nil, err
	}
	res.Status = status
	return res, nil
}

// ListWithCerts is List plus each site's installed certificate.
func (m *Manager) ListWithCerts() ([]Record, error) {
	recs, err := m.List()
	if err != nil || m.Certs == nil {
		return recs, err
	}
	for i := range recs {
		if recs[i].HTTPS != nil {
			recs[i].Cert, _ = m.Certs.Info(recs[i].Domain)
		}
	}
	return recs, nil
}

// RenewDue renews every certificate whose renewal time has come, reloading
// the web server once afterwards. Failures are recorded on the site (shown
// in the panel) and retried on the next run.
func (m *Manager) RenewDue(now time.Time) (renewed []string, failed map[string]error) {
	failed = map[string]error{}
	if m.Certs == nil {
		return nil, failed
	}
	recs, err := m.List()
	if err != nil {
		failed["*"] = err
		return nil, failed
	}
	for _, r := range recs {
		if r.HTTPS == nil || r.HTTPS.Method == MethodUpload {
			continue // uploaded certificates are renewed by their owner
		}
		info, err := m.Certs.Info(r.Domain)
		if err == nil && info != nil && now.Before(info.RenewAt()) {
			continue
		}
		err = m.obtainFor(r.HTTPS.Method, r.HTTPS.Names)
		// an alias whose DNS moved away must not cost the site its
		// certificate: renew for the site's own names and say so
		var dropped error
		if base := withoutAliases(r.HTTPS.Names, r.Aliases); err != nil && len(base) < len(r.HTTPS.Names) {
			if err2 := m.obtainFor(r.HTTPS.Method, base); err2 == nil {
				dropped, err = err, nil
			}
		}
		m.mu.Lock()
		cur, lerr := m.load(r.Domain)
		if lerr == nil && cur != nil && cur.HTTPS != nil {
			switch {
			case err != nil:
				t := now.UTC()
				cur.HTTPS.RenewError, cur.HTTPS.RenewFailed = err.Error(), &t
			case dropped != nil:
				// renewed, but the aliases are no longer covered: shown in
				// the panel until HTTPS is set up again
				cur.HTTPS.Names = withoutAliases(cur.HTTPS.Names, cur.Aliases)
				cur.HTTPS.RenewError, cur.HTTPS.RenewFailed = "renewed without the aliases, which failed validation: "+dropped.Error(), nil
				// the TLS server must stop claiming them (tested; reloaded below)
				conf, _ := m.confPaths(cur.Domain)
				if old, rerr := os.ReadFile(conf); rerr == nil {
					if cfg, rerr := m.renderRecord(*cur); rerr == nil && writeAtomic(conf, []byte(cfg), 0o644) == nil {
						if terr := m.Web.Test(m.Run); terr != nil {
							writeAtomic(conf, old, 0o644)
							log.Printf("renew %s: config without the aliases failed its test, kept the old one: %v", cur.Domain, terr)
						}
					}
				}
			default:
				cur.HTTPS.RenewError, cur.HTTPS.RenewFailed = "", nil
			}
			if serr := m.saveRecord(*cur); serr != nil {
				log.Printf("renew %s: saving record: %v", r.Domain, serr)
			}
		}
		m.mu.Unlock()
		if err != nil {
			failed[r.Domain] = err
			continue
		}
		renewed = append(renewed, r.Domain)
	}
	if len(renewed) > 0 {
		if _, err := m.Web.Reload(m.Run); err != nil {
			failed["reload"] = errors.New("certificates renewed but reloading " + m.Web.Service + " failed: " + err.Error())
		}
		if m.CertsRenewed != nil {
			if err := m.CertsRenewed(renewed); err != nil {
				failed["reload-other"] = errors.New("certificates renewed but reloading the services using them failed: " + err.Error())
			}
		}
	}
	return renewed, failed
}

// CertIssuer is what the domains manager needs from certs.Manager.
type CertIssuer interface {
	Obtain(ctx context.Context, names []string) (*certs.Info, error)
	ObtainDNS(ctx context.Context, names []string, solver certs.DNSSolver) (*certs.Info, error)
	Install(domain string, up *certs.Upload) error
	Backup(domain string) (chain, key []byte)
	Restore(domain string, chain, key []byte) error
	Info(domain string) (*certs.Info, error)
	Remove(domain string) error
	Paths(domain string) (fullchain, key string)
	EnsureDirs() error
	WebrootDir() string
}
