package server

import (
	"fmt"
	"net/http"

	"github.com/sadorect/mycpanel/agent/internal/dns"
	"github.com/sadorect/mycpanel/agent/internal/dnsprov"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mail"
)

var (
	errDNSOff  = fmt.Errorf("DNS hosting is not enabled on this agent (--dns)")
	errMailOff = fmt.Errorf("mail is not enabled on this agent (--mail)")
)

// postOp registers a JSON POST operation whose spec is decoded into a new T.
func postOp[T any](s *Server, mux *http.ServeMux, path, name string, off func() error, audit func(T) any, fn func(T) (any, error)) {
	mux.HandleFunc(path, s.opFor(http.MethodPost, name, func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec T
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		args := any(spec)
		if audit != nil {
			args = audit(spec)
		}
		if err := off(); err != nil {
			return args, nil, err
		}
		res, err := fn(spec)
		return args, res, err
	}))
}

var errProvidersOff = fmt.Errorf("DNS provider accounts need --webserver")

// dnsProviderRoutes manages the DNS provider accounts DNS-01 uses for
// domains whose DNS is elsewhere. Secrets go in, never out.
func (s *Server) dnsProviderRoutes(mux *http.ServeMux) {
	off := func() error {
		if s.DNSProviders == nil {
			return errProvidersOff
		}
		return nil
	}
	mux.HandleFunc("/v1/dns/providers", s.op("dns.providers", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		if err := off(); err != nil {
			return nil, nil, err
		}
		list, err := s.DNSProviders.List()
		return nil, map[string]any{"accounts": list}, err
	}))
	postOp(s, mux, "/v1/dns/providers/add", "dns.provider_add", off, func(a dnsprov.AddSpec) any { return a.Redacted() }, func(a dnsprov.AddSpec) (any, error) {
		acct, err := s.DNSProviders.Add(a)
		return map[string]any{"status": "added", "account": acct}, err
	})
	type idSpec struct {
		ID string `json:"id"`
	}
	postOp(s, mux, "/v1/dns/providers/remove", "dns.provider_remove", off, nil, func(spec idSpec) (any, error) {
		return map[string]any{"status": "removed"}, s.DNSProviders.Remove(spec.ID)
	})
	mux.HandleFunc("/v1/dns/route", s.op("dns.route", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		d := r.URL.Query().Get("domain")
		if err := off(); err != nil {
			return d, nil, err
		}
		if err := domains.ValidateDomain(d); err != nil {
			return d, nil, err
		}
		how, err := s.DNSProviders.Route(d)
		if err != nil {
			return d, map[string]any{"domain": d, "ok": false, "error": err.Error()}, nil
		}
		return d, map[string]any{"domain": d, "ok": true, "via": how}, nil
	}))
}

func (s *Server) dnsRoutes(mux *http.ServeMux) {
	off := func() error {
		if s.DNS == nil {
			return errDNSOff
		}
		return nil
	}
	mux.HandleFunc("/v1/dns", s.op("dns.list", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		if err := off(); err != nil {
			return nil, nil, err
		}
		set, err := s.DNS.GetSettings()
		if err != nil {
			return nil, nil, err
		}
		zones, err := s.DNS.Zones()
		type zoneLine struct {
			Domain  string `json:"domain"`
			User    string `json:"user"`
			DNSSEC  bool   `json:"dnssec"`
			Serial  uint32 `json:"serial"`
			Records int    `json:"records"`
		}
		lines := []zoneLine{}
		for _, z := range zones {
			lines = append(lines, zoneLine{z.Domain, z.User, z.DNSSEC, z.Serial, len(z.Records)})
		}
		return nil, map[string]any{"settings": set, "configured": len(set.Nameservers) > 0, "zones": lines, "types": dns.Types}, err
	}))
	mux.HandleFunc("/v1/dns/zone", s.op("dns.zone", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		if err := off(); err != nil {
			return nil, nil, err
		}
		v, err := s.DNS.View(r.URL.Query().Get("domain"))
		return nil, v, err
	}))
	postOp(s, mux, "/v1/dns/zones", "dns.zone_create", off, nil, func(sp dns.CreateSpec) (any, error) { return s.DNS.Create(sp) })
	postOp(s, mux, "/v1/dns/zones/delete", "dns.zone_delete", off, nil, func(sp dns.DeleteSpec) (any, error) { return s.DNS.Delete(sp) })
	postOp(s, mux, "/v1/dns/records", "dns.records", off, func(sp dns.RecordsSpec) any {
		return map[string]any{"domain": sp.Domain, "records": len(sp.Records), "dry_run": sp.DryRun}
	}, func(sp dns.RecordsSpec) (any, error) { return s.DNS.SetRecords(sp) })
	postOp(s, mux, "/v1/dns/dnssec", "dns.dnssec", off, nil, func(sp dns.DNSSECSpec) (any, error) { return s.DNS.SetDNSSEC(sp) })
	postOp(s, mux, "/v1/dns/settings", "dns.settings", off, nil, func(sp dns.SettingsSpec) (any, error) { return s.DNS.SetSettings(sp) })
}

func (s *Server) mailRoutes(mux *http.ServeMux) {
	off := func() error {
		if s.Mail == nil {
			return errMailOff
		}
		return nil
	}
	mux.HandleFunc("/v1/mail", s.op("mail.overview", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		if err := off(); err != nil {
			return nil, nil, err
		}
		o, err := s.Mail.Overview()
		return nil, o, err
	}))
	mux.HandleFunc("/v1/mail/domain", s.op("mail.domain", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		if err := off(); err != nil {
			return nil, nil, err
		}
		v, err := s.Mail.View(r.URL.Query().Get("domain"))
		return nil, v, err
	}))
	mux.HandleFunc("/v1/mail/check", s.op("mail.check", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		if err := off(); err != nil {
			return nil, nil, err
		}
		d := r.URL.Query().Get("domain")
		c, err := s.Mail.CheckDNS(d)
		return map[string]string{"domain": d}, map[string]any{"checks": c}, err
	}))
	postOp(s, mux, "/v1/mail/setup", "mail.setup", off, nil, func(sp mail.SetupSpec) (any, error) { return s.Mail.Setup(sp) })
	postOp(s, mux, "/v1/mail/teardown", "mail.teardown", off, nil, func(sp struct {
		DryRun bool `json:"dry_run"`
	}) (any, error) {
		return s.Mail.Teardown(sp.DryRun)
	})
	postOp(s, mux, "/v1/mail/domains", "mail.domain_enable", off, nil, func(sp mail.DomainSpec) (any, error) { return s.Mail.EnableDomain(sp) })
	postOp(s, mux, "/v1/mail/domains/delete", "mail.domain_disable", off, nil, func(sp mail.DomainSpec) (any, error) { return s.Mail.DisableDomain(sp) })
	red := func(sp mail.MailboxSpec) any { return sp.Redacted() }
	postOp(s, mux, "/v1/mail/mailboxes", "mail.mailbox_create", off, red, func(sp mail.MailboxSpec) (any, error) { return s.Mail.CreateMailbox(sp) })
	postOp(s, mux, "/v1/mail/mailboxes/update", "mail.mailbox_update", off, red, func(sp mail.MailboxSpec) (any, error) { return s.Mail.UpdateMailbox(sp) })
	postOp(s, mux, "/v1/mail/mailboxes/password", "mail.mailbox_password", off, red, func(sp mail.MailboxSpec) (any, error) { return s.Mail.SetPassword(sp) })
	postOp(s, mux, "/v1/mail/mailboxes/delete", "mail.mailbox_delete", off, red, func(sp mail.MailboxSpec) (any, error) { return s.Mail.DeleteMailbox(sp) })
	postOp(s, mux, "/v1/mail/alias-domains", "mail.alias_domains", off, nil, func(sp mail.AliasMailSpec) (any, error) { return s.Mail.SetAliasMail(sp) })
	postOp(s, mux, "/v1/mail/aliases", "mail.aliases", off, nil, func(sp mail.AliasesSpec) (any, error) { return s.Mail.SetAliases(sp) })
	postOp(s, mux, "/v1/mail/filters", "mail.filters", off, nil, func(sp mail.FiltersSpec) (any, error) { return s.Mail.SetFilters(sp) })
	postOp(s, mux, "/v1/mail/limits", "mail.limits", off, nil, func(sp mail.LimitsSpec) (any, error) { return s.Mail.SetLimits(sp) })
	mux.HandleFunc("/v1/mail/sending", s.op("mail.sending", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		if err := off(); err != nil {
			return nil, nil, err
		}
		a, err := s.Mail.Sending()
		return nil, map[string]any{"accounts": a}, err
	}))
}
