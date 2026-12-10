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
	WWW    bool   `json:"www"` // also cover www.<domain> (only if it resolves)
	DryRun bool   `json:"dry_run"`
}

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
func (m *Manager) certNames(spec HTTPSSpec, res *Result) ([]string, error) {
	addrs, err := m.resolve(spec.Domain)
	if err != nil || len(addrs) == 0 {
		return nil, invalid(spec.Domain + " does not resolve in DNS yet; point its A/AAAA record at this server, then try again")
	}
	names := []string{spec.Domain}
	if spec.WWW {
		if a, err := m.resolve("www." + spec.Domain); err == nil && len(a) > 0 {
			names = append(names, "www."+spec.Domain)
			addrs = append(addrs, a...)
		} else {
			res.Notes = append(res.Notes, "www."+spec.Domain+" does not resolve, so the certificate covers "+spec.Domain+" only")
		}
	}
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
		return m.finish(res, steps, spec.DryRun, "updated")
	}

	names, err := m.certNames(spec, res)
	if err != nil {
		return nil, err
	}
	updated.HTTPS = &HTTPS{Names: names, HSTS: spec.HSTS}
	info, _ := m.Certs.Info(rec.Domain)
	needCert := rec.HTTPS == nil || !sameNames(rec.HTTPS.Names, names) || info == nil
	if !needCert && rec.HTTPS.HSTS == spec.HSTS {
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
		if challengeConfig != string(oldConfig) {
			steps = append(steps, m.rewriteSteps(conf, challengeConfig, oldConfig, nil)...)
			oldConfig = []byte(challengeConfig)
		}
		// 2. obtain the certificate
		hadCert := info != nil
		steps = append(steps, mutate.Step{
			Desc: "request a certificate for " + strings.Join(names, ", ") + " (HTTP-01 challenge)",
			Do: func() error {
				_, err := m.Certs.Obtain(context.Background(), names)
				return err
			},
			Undo: func() error {
				if hadCert {
					return nil // an existing (still valid) certificate was replaced; keeping the new one is harmless
				}
				return m.Certs.Remove(rec.Domain)
			},
		})
	}
	// 3. switch the vhost to HTTPS
	prev := oldConfig
	steps = append(steps, m.rewriteSteps(conf, config, prev, res)...)
	steps = append(steps, m.recordStep(updated, *rec))
	return m.finish(res, steps, spec.DryRun, "updated")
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
		if r.HTTPS == nil {
			continue
		}
		info, err := m.Certs.Info(r.Domain)
		if err == nil && info != nil && now.Before(info.RenewAt()) {
			continue
		}
		_, err = m.Certs.Obtain(context.Background(), r.HTTPS.Names)
		m.mu.Lock()
		cur, lerr := m.load(r.Domain)
		if lerr == nil && cur != nil && cur.HTTPS != nil {
			if err != nil {
				t := now.UTC()
				cur.HTTPS.RenewError, cur.HTTPS.RenewFailed = err.Error(), &t
			} else {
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
	Info(domain string) (*certs.Info, error)
	Remove(domain string) error
	Paths(domain string) (fullchain, key string)
	EnsureDirs() error
	WebrootDir() string
}
