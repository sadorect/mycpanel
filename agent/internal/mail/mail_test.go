package mail

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// Postfix is exercised through the real postconf/postmap on a copy of this
// machine's main.cf and master.cf; Dovecot through the real doveconf on a
// copy of the distribution's configuration (DOVECOT_DIST: its directory);
// OpenDKIM through the real "opendkim -n". Tests skip what is not installed.

type rig struct {
	m        *Manager
	dir      string
	pf       string
	calls    []string
	refresh  []string
	failCall string
}

type fakeUsers struct{ domains.Users }

func (fakeUsers) Chown(string, string) error { return nil }

func have(name string) bool { _, err := exec.LookPath(name); return err == nil }

func newRig(t *testing.T) *rig {
	t.Helper()
	if !have("postconf") || !have("postmap") {
		t.Skip("postfix not installed")
	}
	dir := t.TempDir()
	r := &rig{dir: dir, pf: filepath.Join(dir, "postfix")}
	os.MkdirAll(r.pf, 0o755)
	for _, f := range []string{"main.cf", "master.cf"} {
		b, err := os.ReadFile("/etc/postfix/" + f)
		if err != nil {
			t.Skip("no /etc/postfix to copy")
		}
		os.WriteFile(filepath.Join(r.pf, f), b, 0o644)
	}
	dove := filepath.Join(dir, "dovecot")
	dovecotTest := []string{"true"}
	version := "2.4"
	if dist := os.Getenv("DOVECOT_DIST"); dist != "" && have("doveconf") {
		if out, err := exec.Command("cp", "-r", dist, dove).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		// this machine has no dovecot/dovenull users: run as ourselves (test copy only)
		me, _ := user.Current()
		os.WriteFile(filepath.Join(dove, "local.conf"), []byte("default_login_user = "+me.Username+"\ndefault_internal_user = "+me.Username+"\ndefault_internal_group = "+me.Username+"\n"), 0o644)
		dovecotTest = []string{"doveconf", "-c", filepath.Join(dove, "dovecot.conf"), "-n"}
		if out, _ := exec.Command("doveconf", "-c", filepath.Join(dove, "dovecot.conf"), "-n").CombinedOutput(); strings.Contains(string(out), "# 2.3") {
			version = "2.3"
		}
	}
	os.MkdirAll(filepath.Join(dove, "conf.d"), 0o755)
	cert, key := selfSigned(t, dir)
	opendkim := filepath.Join(dir, "fake-opendkim")
	os.WriteFile(opendkim, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	if p, err := exec.LookPath("opendkim"); err == nil {
		opendkim = p
	}
	// postmap reads a main.cf first: a neutral one (this machine's names
	// "loopback", which postmap cannot resolve)
	neutral := filepath.Join(dir, "postmap-cf")
	os.MkdirAll(neutral, 0o755)
	os.WriteFile(filepath.Join(neutral, "main.cf"), []byte("compatibility_level = 3.6\n"), 0o644)
	r.m = &Manager{
		Postconf: []string{"postconf", "-c", r.pf}, PostfixCheck: []string{"postconf", "-c", r.pf, "-n"}, Postmap: []string{"postmap", "-c", neutral},
		MapDir: filepath.Join(dir, "postfix", "mycpanel"), ConfD: filepath.Join(dove, "conf.d"), DovecotVersion: version,
		DovecotTest: dovecotTest, PasswdFile: filepath.Join(dir, "dovecot-passwd"),
		DKIMDir: filepath.Join(dir, "opendkim"), DKIMUnit: filepath.Join(dir, "mycpanel-opendkim.service"), OpenDKIM: opendkim,
		SnakeoilCert: cert, SnakeoilKey: key, StateDir: filepath.Join(dir, "state"), HomeBase: filepath.Join(dir, "home"),
		Users: fakeUsers{}, UID: func(string) (int, int, error) { return 2001, 2001, nil },
		Sites: func() ([]domains.Record, error) {
			return []domains.Record{{Domain: "shop.com", User: "shop"}, {Domain: "blog.org", User: "shop"}}, nil
		},
		DNSRefresh: func(d string) error { r.refresh = append(r.refresh, d); return nil },
		Now:        func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) },
	}
	os.MkdirAll(filepath.Join(r.m.HomeBase, "shop"), 0o755)
	r.m.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		call := name + " " + strings.Join(args, " ")
		r.calls = append(r.calls, call)
		if r.failCall != "" && strings.Contains(call, r.failCall) {
			r.failCall = "" // fails once
			return nil, &execx.ExitError{Err: errors.New("exit status 1"), Stderr: "simulated failure"}
		}
		if name == "systemctl" {
			if len(args) > 0 && args[0] == "is-active" {
				return []byte("active\n"), nil
			}
			return nil, nil
		}
		return execx.Exec(ctx, name, args...)
	}
	return r
}

func selfSigned(t *testing.T, dir string) (string, string) {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mail.shop.com"}, DNSNames: []string{"mail.shop.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kd, _ := x509.MarshalECPrivateKey(k)
	cert, key := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
	os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd}), 0o600)
	return cert, key
}

func (r *rig) postconf(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("postconf", append([]string{"-c", r.pf}, args...)...).Output()
	if err != nil {
		t.Fatalf("postconf %v: %v %s", args, err, out)
	}
	// postconf -c shows config_directory = DIR at times; it is not in main.cf
	var keep []string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if !strings.HasPrefix(l, "config_directory =") {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n")
}

func (r *rig) setup(t *testing.T) {
	t.Helper()
	if _, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com"}); err != nil {
		t.Fatal(err)
	}
}

func TestSetupConfiguresPostfixDovecotAndDKIMAndTeardownRestores(t *testing.T) {
	r := newRig(t)
	before := r.postconf(t, "-n")
	masterBefore := r.postconf(t, "-M")
	mainBytes, _ := os.ReadFile(filepath.Join(r.pf, "main.cf"))
	if _, err := r.m.EnableDomain(DomainSpec{Domain: "shop.com"}); err == nil || !strings.Contains(err.Error(), "not set up") {
		t.Fatalf("domain before setup: %v", err)
	}
	plan, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(r.pf, "main.cf")); string(got) != string(mainBytes) {
		t.Fatalf("dry run changed main.cf")
	}
	if len(plan.Notes) < 2 || !strings.Contains(strings.Join(plan.Steps, "\n"), "port 587") {
		t.Errorf("plan: %+v", plan)
	}
	res, err := r.m.Setup(SetupSpec{Hostname: "Mail.Shop.com."})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "enabled" {
		t.Fatal(res.Status)
	}
	for k, want := range map[string]string{
		"myhostname": "mail.shop.com", "virtual_transport": "lmtp:unix:private/dovecot-lmtp",
		"virtual_mailbox_domains": "texthash:" + r.m.mapPath("domains"), "smtpd_milters": "inet:127.0.0.1:8891",
		"smtpd_tls_cert_file": r.m.SnakeoilCert, "message_size_limit": "26214400", "recipient_delimiter": "+",
	} {
		if got := r.postconf(t, "-h", k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	for _, p := range []string{"submission/inet/smtpd_sasl_auth_enable = yes", "submission/inet/smtpd_sender_restrictions = reject_sender_login_mismatch",
		"submissions/inet/smtpd_tls_wrappermode = yes", "submission/inet/smtpd_tls_security_level = encrypt"} {
		if !strings.Contains(r.postconf(t, "-P"), p) {
			t.Errorf("master.cf lacks %s", p)
		}
	}
	auth, _ := os.ReadFile(r.m.authDropIn())
	if !strings.Contains(string(auth), r.m.PasswdFile) {
		t.Errorf("auth drop-in:\n%s", auth)
	}
	if !hasCall(r.calls, "systemctl enable -- mycpanel-opendkim.service") || !hasCall(r.calls, "systemctl restart -- dovecot.service") || !hasCall(r.calls, "systemctl reload -- postfix.service") {
		t.Errorf("services: %v", r.calls)
	}
	// a second identical setup changes nothing in main.cf
	after := r.postconf(t, "-n")
	if _, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com"}); err != nil {
		t.Fatal(err)
	}
	if r.postconf(t, "-n") != after {
		t.Error("repeated setup changed main.cf")
	}
	// a hand-made submission service is not taken over
	if _, err := r.m.Teardown(false); err != nil {
		t.Fatal(err)
	}
	if got := r.postconf(t, "-n"); got != before {
		t.Errorf("teardown did not restore main.cf:\n%s\n---\n%s", got, before)
	}
	if got := r.postconf(t, "-M"); got != masterBefore {
		t.Errorf("teardown did not restore master.cf")
	}
	if _, err := os.Stat(r.m.authDropIn()); err == nil {
		t.Error("dovecot drop-in left behind")
	}
	r.postconf(t, "-M", "submission/inet=submission inet n - y - - smtpd")
	if _, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com"}); domains.KindOf(err) != domains.KindConflict {
		t.Errorf("existing submission service: %v", err)
	}
}

func TestFailedSetupRollsBackMainCf(t *testing.T) {
	r := newRig(t)
	before := r.postconf(t, "-n")
	r.failCall = "reload -- postfix.service"
	_, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com"})
	if err == nil || mutate.IsIncomplete(err) {
		t.Fatalf("postfix failure must fail setup and roll back completely: %v", err)
	}
	// Dovecot restarted on the new files must be restarted again once they
	// are gone, and the new DKIM unit stopped: those are the last calls
	n := len(r.calls)
	if n < 2 || r.calls[n-2] != "systemctl restart -- dovecot.service" || r.calls[n-3] != "systemctl stop -- mycpanel-opendkim.service" {
		t.Errorf("services not restored on the old configuration: %q", r.calls[max(0, n-4):])
	}
	if got := r.postconf(t, "-n"); got != before {
		t.Errorf("main.cf not restored:\n%s", got)
	}
	if r.postconf(t, "-M", "submission/inet") != "" {
		t.Error("master.cf entry not removed")
	}
	if r.m.setup().Enabled {
		t.Error("setup recorded")
	}
}

func lookup(t *testing.T, table, key string) string {
	t.Helper()
	// a neutral main.cf: postmap reads its configuration first
	cf := filepath.Join(filepath.Dir(table), "lookup-cf")
	os.MkdirAll(cf, 0o755)
	os.WriteFile(filepath.Join(cf, "main.cf"), []byte("compatibility_level = 3.6\n"), 0o644)
	out, err := exec.Command("postmap", "-c", cf, "-q", key, "texthash:"+table).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func TestDomainsMailboxesAndAliasesBecomeTablesPostfixReads(t *testing.T) {
	r := newRig(t)
	r.setup(t)
	r.postconf(t, "-e", "mydestination=$myhostname, blog.org, localhost")
	if _, err := r.m.EnableDomain(DomainSpec{Domain: "blog.org"}); domains.KindOf(err) != domains.KindConflict {
		t.Errorf("domain in mydestination: %v", err)
	}
	if _, err := r.m.EnableDomain(DomainSpec{Domain: "nosite.com"}); domains.KindOf(err) != domains.KindNotFound {
		t.Errorf("not a site: %v", err)
	}
	res, err := r.m.EnableDomain(DomainSpec{Domain: "shop.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.refresh) != 1 || r.refresh[0] != "shop.com" {
		t.Errorf("zone refresh: %v", r.refresh)
	}
	if len(res.Records) < 4 {
		t.Errorf("records: %+v", res.Records)
	}
	// DKIM: the key file is private and matches the published record
	fi, err := os.Stat(r.m.dkimKeyPath("shop.com"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v %v", fi, err)
	}
	keyPEM, _ := os.ReadFile(r.m.dkimKeyPath("shop.com"))
	blk, _ := pem.Decode(keyPEM)
	priv, err := x509.ParsePKCS1PrivateKey(blk.Bytes)
	if err != nil || priv.N.BitLen() != 2048 {
		t.Fatal("not an RSA-2048 key", err)
	}
	var txt string
	for _, rec := range r.m.Contrib("shop.com") {
		if strings.HasSuffix(rec.Name, "._domainkey") {
			txt = rec.Value
			if rec.Name != "mc202612._domainkey" {
				t.Error(rec.Name)
			}
		}
	}
	pubDER, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(txt, "v=DKIM1; k=rsa; p="))
	pub, err := x509.ParsePKIXPublicKey(pubDER)
	if err != nil || pub.(*rsa.PublicKey).N.Cmp(priv.N) != 0 {
		t.Fatal("published DKIM key does not match the signing key")
	}
	kt, _ := os.ReadFile(filepath.Join(r.m.DKIMDir, "KeyTable"))
	if !strings.Contains(string(kt), "mc202612._domainkey.shop.com shop.com:mc202612:"+r.m.dkimKeyPath("shop.com")) {
		t.Errorf("KeyTable:\n%s", kt)
	}

	pw := map[string]string{}
	for _, l := range []string{"info", "sales"} {
		res, err := r.m.CreateMailbox(MailboxSpec{Domain: "shop.com", Local: l, QuotaMB: 500})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Password) != 24 {
			t.Error("password returned once")
		}
		pw[l] = res.Password
	}
	if _, err := os.Stat(r.m.mailboxHome("shop", "shop.com", "info")); err != nil {
		t.Error("mailbox folder not created")
	}
	if _, err := r.m.SetAliases(AliasesSpec{Domain: "shop.com", Aliases: []Alias{
		{Local: "*", To: []string{"info@shop.com"}},
		{Local: "team", To: []string{"info@shop.com", "Sales@Shop.com", "boss@gmail.com"}},
		{Local: "sales", To: []string{"sales@shop.com", "boss@gmail.com"}},
	}}); err != nil {
		t.Fatal(err)
	}
	maps := r.m.MapDir
	for _, c := range []struct{ table, key, want string }{
		{"domains", "shop.com", "OK"},
		{"mailboxes", "info@shop.com", "OK"},
		{"aliases", "info@shop.com", "info@shop.com"}, // a real mailbox is not swallowed by the catch-all
		{"aliases", "@shop.com", "info@shop.com"},
		{"aliases", "team@shop.com", "info@shop.com,sales@shop.com,boss@gmail.com"},
		{"aliases", "sales@shop.com", "sales@shop.com,boss@gmail.com"}, // keep a copy and forward
		{"senders", "info@shop.com", "info@shop.com"},
		{"senders", "team@shop.com", "info@shop.com,sales@shop.com"},
		{"senders", "boss@gmail.com", ""},
	} {
		if got := lookup(t, filepath.Join(maps, c.table), c.key); got != c.want {
			t.Errorf("%s[%s] = %q, want %q", c.table, c.key, got, c.want)
		}
	}
	passwd, _ := os.ReadFile(r.m.PasswdFile)
	line := ""
	for _, l := range strings.Split(string(passwd), "\n") {
		if strings.HasPrefix(l, "info@shop.com:") {
			line = l
		}
	}
	f := strings.Split(line, ":")
	if len(f) != 8 || f[2] != "2001" || f[3] != "2001" || f[5] != r.m.mailboxHome("shop", "shop.com", "info") || !strings.Contains(f[7], "500M") {
		t.Fatalf("passwd line %q", line)
	}
	salt := strings.Split(f[1], "$")
	if !strings.HasPrefix(f[1], "{SHA512-CRYPT}$6$rounds=100000$") || sha512Crypt(pw["info"], salt[3], 100000) != strings.TrimPrefix(f[1], "{SHA512-CRYPT}") {
		t.Error("stored hash does not verify the issued password")
	}
	fi, _ = os.Stat(r.m.PasswdFile)
	if fi.Mode().Perm() != 0o640 {
		t.Error("passwd file mode", fi.Mode())
	}

	// password reset changes the hash; quota change rewrites the line
	if res, err := r.m.SetPassword(MailboxSpec{Domain: "shop.com", Local: "info"}); err != nil || res.Password == pw["info"] {
		t.Fatal(err)
	}
	if _, err := r.m.UpdateMailbox(MailboxSpec{Domain: "shop.com", Local: "info", QuotaMB: 0}); err != nil {
		t.Fatal(err)
	}
	passwd, _ = os.ReadFile(r.m.PasswdFile)
	if strings.Contains(string(passwd), "info@shop.com:") && strings.Contains(strings.Split(string(passwd), "info@shop.com:")[1], "storage") && strings.Index(strings.Split(string(passwd), "info@shop.com:")[1], "storage") < strings.Index(strings.Split(string(passwd), "info@shop.com:")[1], "\n") {
		t.Error("unlimited mailbox still has a quota")
	}

	// guards: mailbox in use by an alias, domain with mailboxes, site deletion
	if _, err := r.m.DeleteMailbox(MailboxSpec{Domain: "shop.com", Local: "info"}); domains.KindOf(err) != domains.KindConflict {
		t.Errorf("mailbox an alias forwards to: %v", err)
	}
	if _, err := r.m.DisableDomain(DomainSpec{Domain: "shop.com"}); domains.KindOf(err) != domains.KindConflict {
		t.Errorf("disable with mailboxes: %v", err)
	}
	if used, _ := r.m.InUse("shop.com"); len(used) != 1 {
		t.Errorf("in use: %v", used)
	}
	os.WriteFile(filepath.Join(r.m.mailboxHome("shop", "shop.com", "sales"), "msg"), []byte("hello"), 0o600)
	if v, err := r.m.View("shop.com"); err != nil || len(v.Mailboxes) != 2 || v.Mailboxes[1].UsedBytes == nil || *v.Mailboxes[1].UsedBytes != 5 || v.Mailboxes[1].Hash != "" {
		t.Errorf("view: %+v %v", v, err)
	}
	if _, err := r.m.SetAliases(AliasesSpec{Domain: "shop.com", Aliases: []Alias{}}); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"info", "sales"} {
		if _, err := r.m.DeleteMailbox(MailboxSpec{Domain: "shop.com", Local: l}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(r.m.mailboxHome("shop", "shop.com", "sales")); err == nil {
		t.Error("mail folder kept")
	}
	if _, err := r.m.DisableDomain(DomainSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	if lookup(t, filepath.Join(maps, "domains"), "shop.com") != "" || r.m.Contrib("shop.com") != nil {
		t.Error("domain still served")
	}
	if _, err := os.Stat(r.m.dkimKeyPath("shop.com")); err == nil {
		t.Error("DKIM key kept")
	}
}

func TestValidation(t *testing.T) {
	r := newRig(t)
	r.setup(t)
	if _, err := r.m.EnableDomain(DomainSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"", "a+b", "Info", ".x", "x.", "a..b", strings.Repeat("a", 65), "a b", "ü"} {
		if _, err := r.m.CreateMailbox(MailboxSpec{Domain: "shop.com", Local: l}); domains.KindOf(err) != domains.KindInvalid {
			t.Errorf("local %q: %v", l, err)
		}
	}
	if _, err := r.m.CreateMailbox(MailboxSpec{Domain: "shop.com", Local: "x", QuotaMB: -1}); domains.KindOf(err) != domains.KindInvalid {
		t.Error("negative quota")
	}
	if _, err := r.m.CreateMailbox(MailboxSpec{Domain: "shop.com", Local: "x", Password: "short"}); domains.KindOf(err) != domains.KindInvalid {
		t.Error("weak password")
	}
	if _, err := r.m.CreateMailbox(MailboxSpec{Domain: "shop.com", Local: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.CreateMailbox(MailboxSpec{Domain: "shop.com", Local: "x"}); domains.KindOf(err) != domains.KindConflict {
		t.Error("duplicate mailbox")
	}
	for _, a := range [][]Alias{
		{{Local: "a", To: []string{"not an address"}}},
		{{Local: "a", To: []string{"x@y.com,z@w.com"}}},
		{{Local: "a", To: []string{}}},
		{{Local: "a", To: []string{"x@y.com"}}, {Local: "a", To: []string{"x@y.com"}}},
		{{Local: "a", To: []string{"ghost@shop.com"}}},
		{{Local: "a+b", To: []string{"x@y.com"}}},
	} {
		if _, err := r.m.SetAliases(AliasesSpec{Domain: "shop.com", Aliases: a}); domains.KindOf(err) != domains.KindInvalid {
			t.Errorf("%+v: %v", a, err)
		}
	}
	if _, err := r.m.Setup(SetupSpec{Hostname: "mail", DryRun: true}); domains.KindOf(err) != domains.KindInvalid {
		t.Error("short host name")
	}
	r.m.Cert = func(d string) (string, string, []string, bool) {
		return "c", "k", []string{"shop.com", "www.shop.com"}, true
	}
	if _, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com", CertDomain: "shop.com", DryRun: true}); err == nil || !strings.Contains(err.Error(), "covers shop.com, www.shop.com") {
		t.Errorf("certificate not covering the host name: %v", err)
	}
	r.m.Cert = func(d string) (string, string, []string, bool) {
		return r.m.SnakeoilCert, r.m.SnakeoilKey, []string{"*.shop.com"}, true
	}
	if _, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com", CertDomain: "shop.com"}); err != nil {
		t.Fatalf("wildcard certificate: %v", err)
	}
	r.calls = nil
	if err := r.m.CertsRenewed([]string{"other.com", "shop.com"}); err != nil || !hasCall(r.calls, "systemctl reload -- postfix.service") || !hasCall(r.calls, "systemctl reload -- dovecot.service") {
		t.Errorf("renewal reload: %v %v", err, r.calls)
	}
}

func TestDovecotAcceptsTheDropIns(t *testing.T) {
	if os.Getenv("DOVECOT_DIST") == "" || !have("doveconf") {
		t.Skip("set DOVECOT_DIST to the distribution's Dovecot configuration directory and put doveconf on PATH")
	}
	r := newRig(t)
	r.setup(t)
	out, err := exec.Command(r.m.DovecotTest[0], r.m.DovecotTest[1:]...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"passwd-file", r.m.PasswdFile, "dovecot-lmtp", "/var/spool/postfix/private/auth", "imap_quota"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("doveconf output lacks %q", want)
		}
	}
	// our passdb is asked before PAM
	s := string(out)
	if r.m.DovecotVersion == "2.4" && strings.Index(s, "passdb mycpanel") > strings.Index(s, "passdb pam") {
		t.Errorf("passdb order:\n%s", s)
	}
}

func hasCall(calls []string, prefix string) bool {
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}
