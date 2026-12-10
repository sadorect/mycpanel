package mail

import (
	"context"
	"net"
	"strings"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

// Resolver is the part of net.Resolver the DNS check uses.
type Resolver interface {
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
	LookupTXT(ctx context.Context, name string) ([]string, error)
	LookupHost(ctx context.Context, host string) ([]string, error)
	LookupAddr(ctx context.Context, addr string) ([]string, error)
}

// Check is one finding of the mail DNS check.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// CheckDNS looks the domain's mail records up in public DNS, as other mail
// servers will: MX, SPF, DKIM, DMARC, and the host name's reverse DNS.
func (m *Manager) CheckDNS(domain string) ([]Check, error) {
	if err := domains.ValidateDomain(domain); err != nil {
		return nil, err
	}
	d, err := m.loadDomain(domain)
	if err != nil {
		return nil, err
	}
	if d == nil {
		return nil, domains.NotFound("mail is not enabled for " + domain)
	}
	s := m.setup()
	r := m.Lookup
	if r == nil {
		r = net.DefaultResolver
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out []Check

	mx, err := r.LookupMX(ctx, domain)
	c := Check{Name: "MX"}
	var hosts []string
	for _, x := range mx {
		hosts = append(hosts, strings.TrimSuffix(strings.ToLower(x.Host), "."))
	}
	switch {
	case err != nil:
		c.Detail = "no MX record found: " + short(err)
	case contains(hosts, s.Hostname):
		c.OK, c.Detail = true, "mail for "+domain+" goes to "+s.Hostname
	default:
		c.Detail = "MX points to " + strings.Join(hosts, ", ") + ", not " + s.Hostname + ": mail goes elsewhere"
	}
	out = append(out, c)

	txt, err := r.LookupTXT(ctx, domain)
	c = Check{Name: "SPF"}
	spf := pick(txt, "v=spf1")
	switch {
	case len(spf) == 0:
		c.Detail = "no SPF record: receivers may treat the domain's mail as spam"
	case len(spf) > 1:
		c.Detail = "more than one SPF record (receivers then ignore SPF): keep one"
	case strings.Contains(spf[0], " mx") || strings.Contains(spf[0], "a:"+s.Hostname) || strings.Contains(spf[0], "include:"):
		c.OK, c.Detail = true, spf[0]
	default:
		c.Detail = spf[0] + " (does it allow this server? the panel publishes \"v=spf1 mx ~all\")"
	}
	out = append(out, c)

	dk, err := r.LookupTXT(ctx, d.Selector+"._domainkey."+domain)
	c = Check{Name: "DKIM"}
	joined := strings.ReplaceAll(strings.Join(dk, ""), " ", "")
	switch {
	case err != nil || len(dk) == 0:
		c.Detail = "no DKIM key published at " + d.Selector + "._domainkey." + domain
	case strings.Contains(joined, "p="+d.DKIMPublic):
		c.OK, c.Detail = true, "the published key matches the signing key (selector "+d.Selector+")"
	default:
		c.Detail = "the key at " + d.Selector + "._domainkey." + domain + " is not the signing key: signatures will fail"
	}
	out = append(out, c)

	dm, _ := r.LookupTXT(ctx, "_dmarc."+domain)
	c = Check{Name: "DMARC"}
	if p := pick(dm, "v=dmarc1"); len(p) > 0 {
		c.OK, c.Detail = true, p[0]
	} else {
		c.Detail = "no DMARC record: large providers expect one"
	}
	out = append(out, c)

	c = Check{Name: "Reverse DNS"}
	addrs, err := r.LookupHost(ctx, s.Hostname)
	if err != nil || len(addrs) == 0 {
		c.Detail = s.Hostname + " does not resolve: create its A record"
	} else {
		c.OK = true
		var bad []string
		for _, a := range addrs {
			names, _ := r.LookupAddr(ctx, a)
			match := false
			for _, n := range names {
				if strings.TrimSuffix(strings.ToLower(n), ".") == s.Hostname {
					match = true
				}
			}
			if !match {
				c.OK = false
				bad = append(bad, a)
			}
		}
		if c.OK {
			c.Detail = "the addresses of " + s.Hostname + " point back to it"
		} else {
			c.Detail = "the reverse DNS (PTR) of " + strings.Join(bad, ", ") + " is not " + s.Hostname + ": set it at the hosting provider"
		}
	}
	out = append(out, c)
	return out, nil
}

func short(err error) string {
	var de *net.DNSError
	if e, ok := err.(*net.DNSError); ok {
		de = e
		if de.IsNotFound {
			return "the name does not exist or has no such record"
		}
	}
	return err.Error()
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func pick(txt []string, prefix string) []string {
	var out []string
	for _, t := range txt {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(t)), prefix) {
			out = append(out, t)
		}
	}
	return out
}
