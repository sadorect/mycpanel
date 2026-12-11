package backup

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/dns"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mail"
)

// withMailAndDNS gives the env real mail and DNS managers (services and
// checks stood in) and the site an alias.
func withMailAndDNS(t *testing.T, e *env) {
	t.Helper()
	b, _ := json.Marshal(domains.Record{Domain: "shop.test", User: "shop", PHP: "8.3", WebDir: "public", Aliases: []string{"shop.example"}})
	os.WriteFile(filepath.Join(e.m.Sites.StateDir, "shop.test.json"), b, 0o600)
	sites := func() ([]domains.Record, error) { return e.m.Sites.List() }
	stub := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "systemctl" {
			return []byte("inactive\n"), nil
		}
		return nil, nil
	}
	r := e.root
	d := &dns.Manager{ZoneDir: filepath.Join(r, "zones"), KeyDir: filepath.Join(r, "zones", "keys"), ConfFile: filepath.Join(r, "bind", "named.conf.mycpanel"),
		IncludeIn: filepath.Join(r, "bind", "named.conf.local"), MainConf: filepath.Join(r, "bind", "named.conf"), StateDir: filepath.Join(r, "state", "dns"),
		Service: "named", CheckZone: []string{"true"}, CheckConf: []string{"true"}, Rndc: []string{"rndc"}, Run: stub, Sites: sites,
		Now: func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) }}
	os.MkdirAll(filepath.Join(r, "bind"), 0o755)
	os.WriteFile(d.IncludeIn, []byte("//\n"), 0o644)
	if _, err := d.SetSettings(dns.SettingsSpec{Settings: dns.Settings{Nameservers: []dns.NS{{Host: "ns1.host.example.net"}, {Host: "ns2.host.example.net"}}, IPv4: "203.0.113.5", Hostmaster: "hostmaster@host.example.net"}}); err != nil {
		t.Fatal(err)
	}
	m := &mail.Manager{Postconf: []string{"true"}, Postmap: []string{"true"}, PostfixCheck: []string{"true"}, MapDir: filepath.Join(r, "postfix"),
		ConfD: filepath.Join(r, "dovecot"), DovecotVersion: "2.4", DovecotTest: []string{"true"}, PasswdFile: filepath.Join(r, "dovecot-passwd"),
		DKIMDir: filepath.Join(r, "opendkim"), StateDir: filepath.Join(r, "state", "mail"), HomeBase: e.m.Sites.HomeBase, Run: stub,
		Users: e.m.Sites.Users, UID: func(string) (int, int, error) { return 2001, 2001, nil }, Sites: sites,
		ZoneHosted: d.Hosted, DNSRefresh: d.Refresh, Now: func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) }}
	m.SnakeoilCert, m.SnakeoilKey = selfSigned(t, r)
	d.Contrib = m.Contrib
	os.MkdirAll(m.StateDir, 0o700)
	os.WriteFile(filepath.Join(m.StateDir, "setup.json"), []byte(`{"enabled":true,"hostname":"mail.shop.test","size_limit_mb":25}`), 0o600)
	e.m.Mail, e.m.DNS = m, d
}

func TestMailAndZonesAreBackedUpAndRestored(t *testing.T) {
	e := newEnv(t)
	withMailAndDNS(t, e)
	m, d := e.m.Mail, e.m.DNS
	if _, err := m.EnableDomain(mail.DomainSpec{Domain: "shop.test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateMailbox(mail.MailboxSpec{Domain: "shop.test", Local: "info", Password: "first-password-123"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetAliases(mail.AliasesSpec{Domain: "shop.test", Aliases: []mail.Alias{{Local: "sales", To: []string{"info@shop.test"}}}}); err != nil {
		t.Fatal(err)
	}
	msg := filepath.Join(m.Folder("shop", "shop.test"), "info", "Maildir", "cur", "1.host:2,S")
	os.MkdirAll(filepath.Dir(msg), 0o700)
	os.WriteFile(msg, []byte("Subject: hello\n\nkept\n"), 0o600)
	if _, err := d.Create(dns.CreateSpec{Domain: "shop.test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetRecords(dns.RecordsSpec{Domain: "shop.test", Records: []dns.Record{{Name: "www", Type: "A", Value: "198.51.100.9"}}}); err != nil {
		t.Fatal(err)
	}
	before, _ := m.Export("shop.test")
	passwd := read(t, m.PasswdFile)

	plan, err := e.m.Backup(BackupSpec{Domain: "shop.test", Destination: "local", DryRun: true})
	steps := strings.Join(plan.Steps, "\n")
	if err != nil || !strings.Contains(steps, "mail settings of shop.test (1 mailbox(es)") || !strings.Contains(steps, "zone of shop.test (1 record") {
		t.Fatalf("%v\n%s", err, steps)
	}
	res, err := e.m.Backup(BackupSpec{Domain: "shop.test", Destination: "local"})
	if err != nil {
		t.Fatal(err)
	}
	mf := res.Manifest
	if mf.Mail == nil || mf.Mail.Mailboxes != 1 || mf.Mail.Folder == nil || len(mf.Zones) != 1 || mf.Zones[0].Domain != "shop.test" || mf.Zones[0].Records != 1 {
		t.Fatalf("manifest %+v", mf)
	}
	if fi, _ := os.Stat(filepath.Join(res.Location, "mail.json")); fi.Mode().Perm() != 0o600 {
		t.Error("mail settings (password hashes, DKIM key) readable by others")
	}
	if b, err := e.m.Backup(BackupSpec{Domain: "shop.test", Destination: "local", SkipMail: true, SkipDNS: true}); err != nil || b.Manifest.Mail != nil || b.Manifest.Zones != nil {
		t.Fatal("skipping mail and DNS", err)
	}

	// things change: another mailbox, a new password, a lost message, other records
	if _, err := m.CreateMailbox(mail.MailboxSpec{Domain: "shop.test", Local: "late"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetPassword(mail.MailboxSpec{Domain: "shop.test", Local: "info", Password: "second-password-456"}); err != nil {
		t.Fatal(err)
	}
	os.Remove(msg)
	if _, err := d.SetRecords(dns.RecordsSpec{Domain: "shop.test", Records: []dns.Record{}}); err != nil {
		t.Fatal(err)
	}

	if _, err := e.m.Restore(RestoreSpec{Domain: "shop.test", ID: mf.ID, Destination: "local", Files: false}); err == nil {
		t.Error("nothing chosen")
	}
	dry, err := e.m.Restore(RestoreSpec{Domain: "shop.test", ID: mf.ID, Destination: "local", Mail: true, DNS: true, DryRun: true})
	if err != nil || dry.MailArchive == nil || dry.MailArchive.Files != 1 || !slices.Equal(dry.Zones, []string{"shop.test"}) {
		t.Fatalf("%v %+v", err, dry)
	}
	if exists(msg) {
		t.Fatal("dry run restored")
	}
	if _, err := e.m.Restore(RestoreSpec{Domain: "shop.test", ID: mf.ID, Destination: "local", Mail: true, DNS: true}); err != nil {
		t.Fatal(err)
	}
	if read(t, msg) != "Subject: hello\n\nkept\n" {
		t.Error("message not restored")
	}
	after, _ := m.Export("shop.test")
	if len(after.Domain.Mailboxes) != 1 || after.Domain.Mailboxes[0].Hash != before.Domain.Mailboxes[0].Hash || after.DKIMKey != before.DKIMKey || len(after.Domain.Aliases) != 1 {
		t.Errorf("settings not restored: %+v", after.Domain)
	}
	if read(t, m.PasswdFile) != passwd {
		t.Error("Dovecot's mailbox list differs from before the backup")
	}
	if safety, _ := filepath.Glob(filepath.Join(m.MailboxesDir("shop"), ".shop.test.pre-restore-*", "late")); len(safety) != 1 {
		t.Error("the replaced mail was not kept as a safety copy")
	}
	if v, _ := d.View("shop.test"); len(v.Records) != 1 || v.Records[0].Value != "198.51.100.9" {
		t.Errorf("zone records %+v", v.Records)
	}

	// a server without the mail domain or the zone (a rebuilt one)
	if _, err := d.Delete(dns.DeleteSpec{Domain: "shop.test"}); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(m.StateDir, "domains", "shop.test.json"))
	os.RemoveAll(m.Folder("shop", "shop.test"))
	os.RemoveAll(filepath.Join(m.DKIMDir, "keys"))
	if _, err := e.m.Restore(RestoreSpec{Domain: "shop.test", ID: mf.ID, Destination: "local", Mail: true, DNS: true}); err != nil {
		t.Fatal(err)
	}
	if !d.Hosted("shop.test") || read(t, msg) == "" {
		t.Fatal("zone or mail not back")
	}
	again, _ := m.Export("shop.test")
	if again.DKIMKey != before.DKIMKey || again.Domain.Selector != before.Domain.Selector {
		t.Error("the DKIM key changed: the published record would no longer match")
	}
	found := false
	for _, r := range m.Contrib("shop.test") {
		found = found || r.Type == "MX"
	}
	if !found {
		t.Error("the restored zone lacks the mail records")
	}
}

func TestMailRestoreRefusesBadSettings(t *testing.T) {
	e := newEnv(t)
	withMailAndDNS(t, e)
	m := e.m.Mail
	if _, err := m.EnableDomain(mail.DomainSpec{Domain: "shop.test"}); err != nil {
		t.Fatal(err)
	}
	res, err := e.m.Backup(BackupSpec{Domain: "shop.test", Destination: "local", SkipFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	unlock := m.Lock()
	defer unlock()
	exp, _ := m.Export("shop.test")
	for name, bad := range map[string]func(x *mail.Export){
		"passwd line injection": func(x *mail.Export) {
			x.Domain.Mailboxes = []mail.Mailbox{{Local: "info", Hash: "$6$salt$abc:0:0::/root::\nroot@shop.test"}}
		},
		"bad local part": func(x *mail.Export) {
			x.Domain.Mailboxes = []mail.Mailbox{{Local: "../x", Hash: "$6$saltsalt$abcdefgh"}}
		},
		"not a key": func(x *mail.Export) {
			x.DKIMKey = "-----BEGIN RSA PRIVATE KEY-----\nAAAA\n-----END RSA PRIVATE KEY-----\n"
		},
		"selector":        func(x *mail.Export) { x.Domain.Selector = "a b" },
		"another account": func(x *mail.Export) { x.Domain.Domain = "blog.test" },
	} {
		x := *exp
		bad(&x)
		if _, _, err := m.RestoreSteps(&x, "shop"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, _, err := m.RestoreSteps(exp, "other"); err == nil {
		t.Error("restored for an account that does not own the site")
	}
	_ = res
}

func selfSigned(t *testing.T, dir string) (cert, key string) {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, DNSNames: []string{"localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kd, _ := x509.MarshalECPrivateKey(k)
	cert, key = filepath.Join(dir, "snakeoil.pem"), filepath.Join(dir, "snakeoil.key")
	os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
	os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd}), 0o600)
	return cert, key
}
