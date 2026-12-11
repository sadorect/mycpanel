package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/dns"
	"github.com/sadorect/mycpanel/agent/internal/dnsprov"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mail"
)

type noChown struct{ domains.Users }

func (noChown) Chown(string, string) error { return nil }

// Every host command is simulated here; the packages' own tests run the
// real BIND, Postfix and Dovecot tools.
func mailDNSServer(t *testing.T) (*Server, func() string) {
	s, buf := domainServer(t, nil)
	root := t.TempDir()
	ok := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "systemctl" && len(args) > 0 && args[0] == "is-active" {
			return []byte("active\n"), nil
		}
		return nil, nil
	}
	s.DNS = &dns.Manager{ZoneDir: filepath.Join(root, "zones"), KeyDir: filepath.Join(root, "zones/keys"), ConfFile: filepath.Join(root, "named.conf.mycpanel"),
		IncludeIn: filepath.Join(root, "named.conf.local"), MainConf: filepath.Join(root, "named.conf"), StateDir: filepath.Join(root, "dns"),
		Service: "named", CheckZone: []string{"named-checkzone"}, CheckConf: []string{"named-checkconf"}, Rndc: []string{"rndc"}, Run: ok, Sites: s.Domains.List}
	cert := filepath.Join(root, "cert.pem")
	os.WriteFile(cert, []byte("x"), 0o644)
	s.Mail = &mail.Manager{Postconf: []string{"postconf"}, Postmap: []string{"postmap"}, PostfixCheck: []string{"postfix", "check"}, MapDir: filepath.Join(root, "maps"),
		ConfD: filepath.Join(root, "conf.d"), DovecotVersion: "2.4", DovecotTest: []string{"doveconf", "-n"}, PasswdFile: filepath.Join(root, "passwd"),
		DKIMDir: filepath.Join(root, "dkim"), DKIMUnit: filepath.Join(root, "dkim.service"), OpenDKIM: "/bin/true", SnakeoilCert: cert, SnakeoilKey: cert,
		StateDir: filepath.Join(root, "mail"), HomeBase: s.Domains.HomeBase, Run: ok, Users: noChown{},
		UID:   func(string) (int, int, error) { return 2000, 2000, nil },
		Sites: s.Domains.List, DNSRefresh: s.DNS.Refresh, ZoneHosted: s.DNS.Hosted}
	s.Mail.ServerIPs = func() (string, string) { st, _ := s.DNS.GetSettings(); return st.IPv4, st.IPv6 }
	s.DNS.Contrib = s.Mail.Contrib
	s.Domains.DomainInUse = s.Mail.InUse
	s.Domains.DomainRemoveSteps = s.DNS.RemovalSteps
	return s, buf.String
}

func TestMailAndDNSRoutes(t *testing.T) {
	me := os.Getuid()
	s, audit := mailDNSServer(t)
	saved := s.DNS
	s.DNS = nil
	if code, _ := get(t, s, "/v1/dns", me); code != 503 {
		t.Errorf("dns off: %d", code)
	}
	s.DNS = saved
	if code, b := post(t, s, "/v1/domains", "application/json", `{"domain":"shop.com","user":"shop"}`, me); code != 200 {
		t.Fatalf("site: %d %v", code, b)
	}
	if code, b := post(t, s, "/v1/dns/zones", "application/json", `{"domain":"shop.com"}`, me); code != 400 || !strings.Contains(b["error"].(string), "name servers") {
		t.Errorf("zone before settings: %d %v", code, b)
	}
	if code, b := post(t, s, "/v1/dns/settings", "application/json", `{"settings":{"nameservers":[{"host":"ns1.host.net"},{"host":"ns2.host.net"}],"ipv4":"203.0.113.5","hostmaster":"h@host.net"}}`, me); code != 200 {
		t.Fatalf("settings: %d %v", code, b)
	}
	if code, b := post(t, s, "/v1/dns/zones", "application/json", `{"domain":"shop.com"}`, me); code != 200 || b["status"] != "created" {
		t.Fatalf("zone: %d %v", code, b)
	}
	if code, b := post(t, s, "/v1/dns/records", "application/json", `{"domain":"shop.com","records":[{"name":"@","type":"CNAME","value":"x.org"}]}`, me); code != 400 {
		t.Errorf("bad record: %d %v", code, b)
	}
	if code, b := post(t, s, "/v1/mail/domains", "application/json", `{"domain":"shop.com"}`, me); code != 400 || !strings.Contains(b["error"].(string), "not set up") {
		t.Errorf("mail before setup: %d %v", code, b)
	}
	if code, b := post(t, s, "/v1/mail/setup", "application/json", `{"hostname":"mail.shop.com"}`, me); code != 200 {
		t.Fatalf("setup: %d %v", code, b)
	}
	if code, b := post(t, s, "/v1/mail/domains", "application/json", `{"domain":"shop.com"}`, me); code != 200 {
		t.Fatalf("mail domain: %d %v", code, b)
	}
	// the hosted zone now carries the mail records
	code, z := get(t, s, "/v1/dns/zone?domain=shop.com", me)
	if code != 200 || !strings.Contains(jsonString(z["managed"]), "v=DKIM1") || !strings.Contains(jsonString(z["managed"]), `"name":"mail"`) {
		t.Errorf("zone view: %d %v", code, z)
	}
	code, b := post(t, s, "/v1/mail/mailboxes", "application/json", `{"domain":"shop.com","local":"info","password":"a-Very-long-pass-1"}`, me)
	if code != 200 || b["password"] != "a-Very-long-pass-1" {
		t.Fatalf("mailbox: %d %v", code, b)
	}
	if strings.Contains(audit(), "a-Very-long-pass-1") || !strings.Contains(audit(), `"mail.mailbox_create"`) {
		t.Error("password in the audit log, or not audited")
	}
	if code, v := get(t, s, "/v1/mail/domain?domain=shop.com", me); code != 200 || strings.Contains(jsonString(v), "$6$") {
		t.Errorf("view: %d (hashes must not leave the agent) %v", code, v)
	}
	// a site with mail cannot be deleted; without mail its zone goes with it
	if code, b := post(t, s, "/v1/domains/delete", "application/json", `{"domain":"shop.com"}`, me); code != 409 || !strings.Contains(b["error"].(string), "mail (1 mailbox") {
		t.Errorf("delete with mail: %d %v", code, b)
	}
	post(t, s, "/v1/mail/mailboxes/delete", "application/json", `{"domain":"shop.com","local":"info"}`, me)
	if code, b := post(t, s, "/v1/mail/domains/delete", "application/json", `{"domain":"shop.com"}`, me); code != 200 {
		t.Fatalf("mail off: %d %v", code, b)
	}
	code, b = post(t, s, "/v1/domains/delete", "application/json", `{"domain":"shop.com","dry_run":true}`, me)
	if code != 200 || !strings.Contains(jsonString(b["steps"]), "zone") {
		t.Errorf("site deletion plan includes the zone: %d %v", code, b)
	}
	if code, b := post(t, s, "/v1/domains/delete", "application/json", `{"domain":"shop.com"}`, me); code != 200 {
		t.Fatalf("delete: %d %v", code, b)
	}
	if s.DNS.Hosted("shop.com") {
		t.Error("zone survived its site")
	}
}

func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestDNSProviderRoutes(t *testing.T) {
	me := os.Getuid()
	s, audit := mailDNSServer(t)
	if code, _ := get(t, s, "/v1/dns/providers", me); code != 503 {
		t.Errorf("providers off: %d", code)
	}
	s.DNSProviders = &dnsprov.Manager{Path: filepath.Join(t.TempDir(), "p.json"), Local: s.DNS}
	if code, b := get(t, s, "/v1/dns/providers", me); code != 200 || len(b["accounts"].([]any)) != 0 {
		t.Fatalf("list: %d %v", code, b)
	}
	if code, b := post(t, s, "/v1/dns/providers/add", "application/json", `{"kind":"cloudflare","name":"CF","token":"short-secret-x"}`, me); code != 400 {
		t.Errorf("bad token: %d %v", code, b)
	}
	if strings.Contains(audit(), "short-secret-x") {
		t.Error("the token reached the audit log")
	}
	if code, b := post(t, s, "/v1/dns/providers/remove", "application/json", `{"id":"nope"}`, me); code != 404 {
		t.Errorf("remove unknown: %d %v", code, b)
	}
	if code, b := get(t, s, "/v1/dns/route?domain=elsewhere.example", me); code != 200 || b["ok"] != false || !strings.Contains(b["error"].(string), "CNAME") {
		t.Errorf("route: %d %v", code, b)
	}
}
