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
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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
	// rspamd: its real configuration test when RSPAMD_TEST names a wrapper
	// running rspamadm with the packaged /etc/rspamd and $RSPAMD_LOCAL as local.d
	r.m.RspamdDir = filepath.Join(dir, "rspamd")
	os.MkdirAll(filepath.Join(r.m.RspamdDir, "local.d"), 0o755)
	os.WriteFile(filepath.Join(r.m.RspamdDir, "rspamd.conf"), []byte("# stand-in\n"), 0o644)
	r.m.RspamdTest = []string{"true"}
	if w := os.Getenv("RSPAMD_TEST"); w != "" {
		r.m.RspamdTest = []string{"env", "RSPAMD_LOCAL=" + filepath.Join(r.m.RspamdDir, "local.d"), w, "configtest"}
	}
	r.m.RedisPing = func() error { return nil }
	// Sieve: on when SIEVE_PLUGIN names the plugin (doveconf then checks the settings)
	if p := os.Getenv("SIEVE_PLUGIN"); p != "" {
		r.m.SievePlugin, r.m.SieveDir = p, filepath.Join(dir, "sieve")
		if have("sievec") && os.Getenv("DOVECOT_DIST") != "" {
			r.m.Sievec = []string{"sievec", "-c", filepath.Join(dove, "dovecot.conf")}
		}
	}
	// SRS: the real postsrsd when on PATH (it runs without chroot or user
	// switch here, on a TCP port), a stand-in otherwise
	r.m.PostSRSd = filepath.Join(dir, "fake-postsrsd")
	os.WriteFile(r.m.PostSRSd, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	if p, err := exec.LookPath("postsrsd"); err == nil {
		r.m.PostSRSd = p
	}
	port := freePort(t)
	r.m.SRSDir, r.m.SRSUnit = filepath.Join(dir, "srs"), filepath.Join(dir, "mycpanel-postsrsd.service")
	r.m.SRSSocket, r.m.SRSMap = "inet:127.0.0.1:"+port, "socketmap:inet:127.0.0.1:"+port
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

func freePort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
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
	if lookup(t, filepath.Join(maps, "domains"), "shop.com") != "" {
		t.Error("domain still served")
	}
	// only the mail host name's own records (mail.shop.com) stay in the zone
	for _, rec := range r.m.Contrib("shop.com") {
		if rec.Name != "mail" && !strings.HasSuffix(rec.Name, "._domainkey.mail") {
			t.Errorf("record left: %+v", rec)
		}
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

func TestSpamFilteringAndSieve(t *testing.T) {
	r := newRig(t)
	r.setup(t)
	if _, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com", Spam: &SpamSettings{Enabled: true, JunkScore: 9, RejectScore: 8}}); domains.KindOf(err) != domains.KindInvalid {
		t.Fatalf("scores: %v", err)
	}
	r.m.RedisPing = func() error { return errors.New("connection refused") }
	if _, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com", Spam: &SpamSettings{Enabled: true}}); err == nil || !strings.Contains(err.Error(), "Redis") {
		t.Fatalf("redis: %v", err)
	}
	r.m.RedisPing = func() error { return nil }
	if o, _ := r.m.Overview(); !o.SpamAvailable || o.Setup.Spam.Enabled {
		t.Errorf("overview %+v", o)
	}

	r.calls = nil
	res, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com", Spam: &SpamSettings{Enabled: true, Greylisting: true}})
	if err != nil {
		t.Fatal(err)
	}
	if got := r.postconf(t, "-h", "smtpd_milters"); got != "inet:127.0.0.1:11332, inet:127.0.0.1:8891" {
		t.Errorf("milters %q", got)
	}
	actions, _ := os.ReadFile(r.m.rspamdLocal("actions.conf"))
	if !strings.Contains(string(actions), "reject = 15;\nadd_header = 6;\ngreylist = 4;") {
		t.Errorf("actions:\n%s", actions)
	}
	if g, _ := os.ReadFile(r.m.rspamdLocal("greylist.conf")); !strings.Contains(string(g), "enabled = true;") {
		t.Errorf("greylist %s", g)
	}
	if !hasCall(r.calls, "systemctl restart -- rspamd.service") || !strings.Contains(strings.Join(res.Steps, "\n"), "rspamadm configtest") {
		t.Errorf("calls %v", r.calls)
	}
	// the restart comes before Postfix starts using the milter
	ri, pi := -1, -1
	for i, c := range r.calls {
		if c == "systemctl restart -- rspamd.service" {
			ri = i
		}
		if strings.HasPrefix(c, "systemctl reload -- postfix") {
			pi = i
		}
	}
	if ri < 0 || pi < ri {
		t.Errorf("order %v", r.calls)
	}
	if r.m.sieveOn() {
		main, _ := os.ReadFile(r.m.mainDropIn())
		if !strings.Contains(string(main), r.m.beforeScript()) {
			t.Errorf("dovecot settings lack Sieve:\n%s", main)
		}
		if b, _ := os.ReadFile(r.m.beforeScript()); !strings.Contains(string(b), `fileinto :create "Junk"`) {
			t.Error("before script")
		}
		if len(r.m.Sievec) > 0 {
			if _, err := os.Stat(strings.TrimSuffix(r.m.beforeScript(), ".sieve") + ".svbin"); err != nil {
				t.Errorf("not compiled: %v", err)
			}
		}
		if have("doveconf") && os.Getenv("DOVECOT_DIST") != "" {
			out, err := exec.Command(r.m.DovecotTest[0], r.m.DovecotTest[1:]...).CombinedOutput()
			if err != nil || !strings.Contains(string(out), "sieve") {
				t.Errorf("doveconf: %v\n%s", err, out)
			}
		}
	}
	// a file of rspamd's that is not ours is never overwritten
	os.WriteFile(r.m.rspamdLocal("redis.conf"), []byte("servers = \"10.0.0.5\";\n"), 0o644)
	if _, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com", Spam: &SpamSettings{Enabled: true, JunkScore: 5}}); domains.KindOf(err) != domains.KindConflict {
		t.Fatalf("foreign file: %v", err)
	}
	os.Remove(r.m.rspamdLocal("redis.conf"))

	// off again: our files go, the milter goes, rspamd stops
	r.calls = nil
	if _, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com", Spam: &SpamSettings{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.m.rspamdLocal("actions.conf")); err == nil {
		t.Error("actions.conf left")
	}
	if got := r.postconf(t, "-h", "smtpd_milters"); got != "inet:127.0.0.1:8891" {
		t.Errorf("milters %q", got)
	}
	if !hasCall(r.calls, "systemctl disable --now -- rspamd.service") {
		t.Errorf("calls %v", r.calls)
	}
	// settings left out keep what is there
	r.m.Setup(SetupSpec{Hostname: "mail.shop.com", Spam: &SpamSettings{Enabled: true}})
	r.m.Setup(SetupSpec{Hostname: "mail.shop.com"})
	if o, _ := r.m.Overview(); !o.Setup.Spam.Enabled || o.Setup.Spam.JunkScore != 6 {
		t.Errorf("kept %+v", o.Setup.Spam)
	}
	if _, err := r.m.Teardown(false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.m.rspamdLocal("actions.conf")); err == nil {
		t.Error("teardown left rspamd files")
	}
	if r.m.SieveDir != "" {
		if _, err := os.Stat(r.m.beforeScript()); err == nil {
			t.Error("teardown left the Sieve script")
		}
	}
}

func TestFiltersAndVacation(t *testing.T) {
	r := newRig(t)
	if !r.m.sieveOn() {
		t.Skip("set SIEVE_PLUGIN to Dovecot's Sieve plugin")
	}
	r.setup(t)
	if _, err := r.m.EnableDomain(DomainSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.CreateMailbox(MailboxSpec{Domain: "shop.com", Local: "info"}); err != nil {
		t.Fatal(err)
	}
	home := r.m.mailboxHome("shop", "shop.com", "info")
	script := filepath.Join(home, sieveFile)
	for _, bad := range []FiltersSpec{
		{Filters: []Filter{{Field: "body", Match: "is", Value: "x", Action: "discard"}}},
		{Filters: []Filter{{Field: "header", Header: "X Bad", Match: "is", Value: "x", Action: "discard"}}},
		{Filters: []Filter{{Field: "subject", Match: "is", Value: "x", Action: "move", Target: "../etc"}}},
		{Filters: []Filter{{Field: "subject", Match: "is", Value: "x", Action: "forward", Target: "info@shop.com"}}},
		{Filters: []Filter{{Field: "subject", Match: "is", Value: "a\nb", Action: "discard"}}},
		{Vacation: &Vacation{Enabled: true, Body: ""}},
		{Vacation: &Vacation{Enabled: true, Body: "away", Start: "2026-12-20", End: "2026-12-01"}},
		{Vacation: &Vacation{Enabled: true, Body: "away", Days: 90}},
	} {
		bad.Domain, bad.Local = "shop.com", "info"
		if _, err := r.m.SetFilters(bad); domains.KindOf(err) != domains.KindInvalid {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	spec := FiltersSpec{Domain: "shop.com", Local: "info", Filters: []Filter{
		{Field: "subject", Match: "contains", Value: `Invoice "Q4"`, Action: "move", Target: "Bills"},
		{Field: "from", Match: "is", Value: "boss@corp.com", Action: "copy", Target: "Me@Phone.net"},
		{Field: "header", Header: "List-Id", Match: "contains", Value: "noise", Action: "discard"},
	}, Vacation: &Vacation{Enabled: true, Subject: "Away", Body: "Back on Monday.\nRegards", Start: "2026-12-01", End: "2027-01-05", Days: 3}}
	plan, err := r.m.SetFilters(FiltersSpec{Domain: spec.Domain, Local: spec.Local, Filters: spec.Filters, Vacation: spec.Vacation, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(script); err == nil || !strings.Contains(strings.Join(plan.Steps, "\n"), "Sieve script") {
		t.Fatalf("dry run: %v %+v", err, plan)
	}
	if _, err := r.m.SetFilters(spec); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{`fileinto :create "Bills"`, `redirect :copy "me@phone.net"`, `header :contains "List-Id" "noise"`, `"Invoice \"Q4\""`,
		`currentdate :value "le" "date" "2027-01-05"`, `:addresses ["info@shop.com"]`, ":days 3"} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %s:\n%s", want, s)
		}
	}
	v, _ := r.m.View("shop.com")
	if len(v.Mailboxes[0].Filters) != 3 || v.Mailboxes[0].Vacation == nil {
		t.Errorf("view %+v", v.Mailboxes[0])
	}
	if res, _ := r.m.SetFilters(spec); res.Status != "unchanged" {
		t.Errorf("again: %s", res.Status)
	}
	// what Pigeonhole does with it
	if have("sieve-test") && os.Getenv("DOVECOT_DIST") != "" {
		msg := filepath.Join(r.dir, "msg.eml")
		os.WriteFile(msg, []byte("From: someone@else.org\r\nTo: info@shop.com\r\nSubject: Your Invoice \"Q4\" is ready\r\nMessage-ID: <1@else.org>\r\n\r\nhello\r\n"), 0o644)
		cf := filepath.Join(filepath.Dir(r.m.ConfD), "dovecot.conf")
		out, err := exec.Command("sieve-test", "-c", cf, "-a", "info@shop.com", "-r", "info@shop.com", "-f", "someone@else.org", script, msg).CombinedOutput()
		if err != nil || !strings.Contains(string(out), "store message in folder: Bills") {
			t.Errorf("sieve-test: %v\n%s", err, out)
		}
	}
	// an alias reaching the mailbox is answered too
	if _, err := r.m.SetAliases(AliasesSpec{Domain: "shop.com", Aliases: []Alias{{Local: "sales", To: []string{"info@shop.com"}}}}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(script); !strings.Contains(string(b), `:addresses ["info@shop.com", "sales@shop.com"]`) {
		t.Errorf("alias not answered:\n%s", b)
	}
	// none left: the script goes
	if _, err := r.m.SetFilters(FiltersSpec{Domain: "shop.com", Local: "info"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(script); err == nil {
		t.Error("script left")
	}
	// a link planted in the account's tree is not followed
	elsewhere := filepath.Join(r.dir, "elsewhere")
	os.MkdirAll(elsewhere, 0o755)
	os.RemoveAll(home)
	os.Symlink(elsewhere, home)
	if _, err := r.m.SetFilters(spec); err == nil {
		t.Error("followed a link")
	}
	if _, err := os.Stat(filepath.Join(elsewhere, sieveFile)); err == nil {
		t.Error("wrote through a link")
	}
	if v, _ := r.m.View("shop.com"); len(v.Mailboxes[0].Filters) != 0 {
		t.Error("state not rolled back")
	}
}

func TestSenderRewritingForForwardedMail(t *testing.T) {
	r := newRig(t)
	before := r.postconf(t, "-n")
	r.setup(t)
	on, off := true, false
	real := r.m.PostSRSd
	r.m.PostSRSd = filepath.Join(r.dir, "missing")
	if _, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com", SRS: &on}); domains.KindOf(err) != domains.KindInvalid {
		t.Fatalf("no postsrsd: %v", err)
	}
	r.m.PostSRSd = real
	if o, _ := r.m.Overview(); !o.SRSAvailable {
		t.Error("not available")
	}
	r.calls = nil
	if _, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com", SRS: &on}); err != nil {
		t.Fatal(err)
	}
	if got := r.postconf(t, "-h", "sender_canonical_maps"); got != r.m.SRSMap+":forward" {
		t.Errorf("sender_canonical_maps %q", got)
	}
	if got := r.postconf(t, "-h", "recipient_canonical_classes"); got != "envelope_recipient, header_recipient" {
		t.Errorf("classes %q", got)
	}
	if fi, err := os.Stat(r.m.srsSecret()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("secret %v %v", fi, err)
	}
	secret, _ := os.ReadFile(r.m.srsSecret())
	if !hasCall(r.calls, "systemctl restart -- mycpanel-postsrsd.service") {
		t.Errorf("calls %v", r.calls)
	}
	if _, err := r.m.EnableDomain(DomainSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(r.m.srsDomains()); string(b) != "mail.shop.com\nshop.com\n" {
		t.Errorf("domains %q", b)
	}
	// saving again keeps the secret (SRS addresses in flight stay valid)
	r.m.Setup(SetupSpec{Hostname: "mail.shop.com", SizeLimitMB: 30})
	if b, _ := os.ReadFile(r.m.srsSecret()); string(b) != string(secret) {
		t.Error("secret changed")
	}
	if o, _ := r.m.Overview(); !o.Setup.SRS {
		t.Error("left-out SRS turned it off")
	}

	if real != filepath.Join(r.dir, "fake-postsrsd") {
		// the real daemon with the generated configuration, asked by Postfix's postmap
		conf, _ := os.ReadFile(r.m.srsConf())
		test := strings.Replace(string(conf), "syslog = on", "syslog = off", 1)
		os.WriteFile(r.m.srsConf(), []byte(test), 0o644)
		cmd := exec.Command(real, "-C", r.m.srsConf())
		out := &strings.Builder{}
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer cmd.Process.Kill()
		addr := strings.TrimPrefix(r.m.SRSSocket, "inet:")
		for i := 0; i < 50; i++ {
			if c, err := net.Dial("tcp", addr); err == nil {
				c.Close()
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		q := func(key, how string) (string, error) {
			args := append(append([]string{}, r.m.Postmap[1:]...), "-q", key, r.m.SRSMap+":"+how)
			b, err := exec.Command(r.m.Postmap[0], args...).CombinedOutput()
			return strings.TrimSpace(string(b)), err
		}
		fwd, err := q("someone@external.org", "forward")
		if err != nil || !strings.HasPrefix(fwd, "SRS0=") || !strings.HasSuffix(fwd, "=external.org=someone@mail.shop.com") {
			t.Fatalf("forward: %q %v\n%s", fwd, err, out)
		}
		t.Logf("forward: %s", fwd)
		if back, err := q(fwd, "reverse"); err != nil || back != "someone@external.org" {
			t.Errorf("reverse: %q %v", back, err)
		}
		// our own domains are left alone
		if got, err := q("info@shop.com", "forward"); err == nil {
			t.Errorf("local sender rewritten: %q", got)
		}
	}

	r.calls = nil
	if _, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com", SRS: &off}); err != nil {
		t.Fatal(err)
	}
	if !hasCall(r.calls, "systemctl disable --now -- mycpanel-postsrsd.service") {
		t.Errorf("calls %v", r.calls)
	}
	if got := r.postconf(t, "-n"); strings.Contains(got, "canonical") {
		t.Errorf("SRS settings left:\n%s", got)
	}
	if _, err := r.m.DisableDomain(DomainSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	r.m.Setup(SetupSpec{Hostname: "mail.shop.com", SRS: &on})
	if _, err := r.m.Teardown(false); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{r.m.srsConf(), r.m.srsSecret(), r.m.SRSUnit} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("teardown left %s", p)
		}
	}
	if got := r.postconf(t, "-n"); got != before {
		t.Errorf("main.cf not restored:\n%s\nwant\n%s", got, before)
	}
}

func TestSendingLimits(t *testing.T) {
	r := newRig(t)
	r.setup(t)
	r.m.Now = time.Now
	if _, err := r.m.SetLimits(LimitsSpec{DefaultPerHour: 3}); domains.KindOf(err) != domains.KindInvalid {
		t.Fatalf("without spam filtering: %v", err)
	}
	// rspamd for real when RSPAMD_RUN names a wrapper (see rspamdRun), with its own Redis
	live := os.Getenv("RSPAMD_RUN") != "" && have("redis-server") && have("rspamc")
	if live {
		port := freePort(t)
		redis := exec.Command("redis-server", "--port", port, "--bind", "127.0.0.1", "--save", "", "--appendonly", "no")
		if err := redis.Start(); err != nil {
			t.Fatal(err)
		}
		defer redis.Process.Kill()
		r.m.RedisAddr = "127.0.0.1:" + port
	}
	if _, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com", Spam: &SpamSettings{Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.EnableDomain(DomainSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []LimitsSpec{{DefaultPerHour: -1}, {Accounts: map[string]int{"nobody": 5}}, {Accounts: map[string]int{"shop": maxPerHour + 1}}} {
		if _, err := r.m.SetLimits(bad); domains.KindOf(err) != domains.KindInvalid {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	r.calls = nil
	res, err := r.m.SetLimits(LimitsSpec{DefaultPerHour: 50, Accounts: map[string]int{"shop": 2}})
	if err != nil {
		t.Fatal(err)
	}
	lua, _ := os.ReadFile(r.m.limitScriptPath())
	for _, want := range []string{`["shop.com"] = 2001,`, "[2001] = 2, -- shop", "local default_limit = 50"} {
		if !strings.Contains(string(lua), want) {
			t.Errorf("script lacks %s:\n%s", want, lua)
		}
	}
	if !strings.Contains(strings.Join(res.Steps, "\n"), "rspamadm configtest") || !hasCall(r.calls, "systemctl reload -- rspamd.service") {
		t.Errorf("steps %v calls %v", res.Steps, r.calls)
	}
	if res, _ := r.m.SetLimits(LimitsSpec{DefaultPerHour: 50, Accounts: map[string]int{"shop": 2}}); res.Status != "unchanged" {
		t.Error(res.Status)
	}
	// a script of the admin's own is not overwritten
	os.WriteFile(r.m.limitScriptPath(), []byte("-- mine\n"), 0o644)
	if _, err := r.m.SetLimits(LimitsSpec{DefaultPerHour: 10}); domains.KindOf(err) != domains.KindConflict {
		t.Errorf("foreign script: %v", err)
	}
	os.WriteFile(r.m.limitScriptPath(), lua, 0o644)

	if live {
		rspamdRun(t, r)
	}
	if a, err := r.m.Sending(); err != nil || len(a) != 1 || a[0].User != "shop" || a[0].Limit != 2 || !a[0].Own {
		t.Errorf("sending %+v %v", a, err)
	} else if live && a[0].SentHour < 5 {
		t.Errorf("counted %d", a[0].SentHour)
	}

	// spam filtering off: the script goes
	if _, err := r.m.DisableDomain(DomainSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com", Spam: &SpamSettings{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.m.limitScriptPath()); err == nil {
		t.Error("script left")
	}
}

// rspamdRun starts rspamd with the rig's configuration and checks what it
// decides for mail from a mailbox and mail sent on the server.
func rspamdRun(t *testing.T, r *rig) {
	local := filepath.Join(r.m.RspamdDir, "local.d")
	port := freePort(t)
	for name, c := range map[string]string{
		"worker-normal.inc": `bind_socket = "127.0.0.1:` + port + `";`, "worker-controller.inc": `bind_socket = "127.0.0.1:` + freePort(t) + `";`,
		"worker-proxy.inc": `bind_socket = "127.0.0.1:` + freePort(t) + `";`, "logging.inc": "type = \"console\";\nlevel = \"info\";",
	} {
		os.WriteFile(filepath.Join(local, name), []byte(c+"\n"), 0o644)
	}
	logf := filepath.Join(r.dir, "rspamd.log")
	lf, _ := os.Create(logf)
	cmd := exec.Command(os.Getenv("RSPAMD_RUN"))
	cmd.Env = append(os.Environ(), "RSPAMD_LOCAL="+local, "RSPAMD_STATE="+filepath.Join(r.dir, "rspamd-state"))
	cmd.Stdout, cmd.Stderr = lf, lf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM); cmd.Wait() }()
	up := false
	for i := 0; i < 120 && !up; i++ {
		if c, err := net.Dial("tcp", "127.0.0.1:"+port); err == nil {
			c.Close()
			up = true
		} else {
			time.Sleep(time.Second)
		}
	}
	if !up {
		b, _ := os.ReadFile(logf)
		t.Fatalf("rspamd did not start:\n%s", tail(string(b), 3000))
	}
	msg := func(received string) string {
		p := filepath.Join(r.dir, "m.eml")
		os.WriteFile(p, []byte(received+"From: info@shop.com\r\nTo: a@example.org\r\nSubject: hello\r\nMessage-ID: <x@shop.com>\r\nDate: Thu, 10 Dec 2026 12:00:00 +0000\r\n\r\nhello there\r\n"), 0o644)
		return p
	}
	check := func(args ...string) string {
		out, err := exec.Command("rspamc", append([]string{"-h", "127.0.0.1:" + port}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("rspamc: %v\n%s", err, out)
		}
		for _, l := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(l, "Action:") {
				return strings.TrimSpace(strings.TrimPrefix(l, "Action:"))
			}
		}
		return string(out)
	}
	two := []string{"--rcpt", "a@example.org", "--rcpt", "b@example.org"}
	if a := check(append(append([]string{"--user", "info@shop.com", "--ip", "198.51.100.7"}, two...), msg(""))...); a == "soft reject" {
		t.Errorf("first two recipients: %s", a)
	}
	if a := check(append(append([]string{"--user", "info@shop.com", "--ip", "198.51.100.7"}, two...), msg(""))...); a != "soft reject" {
		b, _ := os.ReadFile(logf)
		t.Errorf("over the limit: %q\n%s", a, tail(string(b), 3000))
	}
	// sent on this server (no client address): known by its user id
	local1 := "Received: by mail.shop.com (Postfix, from userid 2001)\r\n\tid 4ABC; Thu, 10 Dec 2026 12:00:00 +0000 (UTC)\r\n"
	if a := check("--rcpt", "a@example.org", msg(local1)); a != "soft reject" {
		t.Errorf("local mail over the limit: %q", a)
	}
	system := strings.Replace(local1, "2001", "33", 1)
	if a := check("--rcpt", "a@example.org", msg(system)); a == "soft reject" || a == "reject" {
		t.Errorf("system user limited: %q", a)
	}
	// a suspended account cannot send at all
	if _, err := r.m.SetLimits(LimitsSpec{DefaultPerHour: 50, Accounts: map[string]int{"shop": 0}}); err != nil {
		t.Fatal(err)
	}
	syscall.Kill(-cmd.Process.Pid, syscall.SIGHUP) // what "systemctl reload" does
	a := ""
	for i := 0; i < 90 && a != "reject"; i++ {
		time.Sleep(time.Second)
		a = check("--rcpt", "a@example.org", msg(local1))
	}
	if a != "reject" {
		b, _ := os.ReadFile(logf)
		t.Errorf("suspended: %q\n%s", a, tail(string(b), 3000))
	}
	r.m.SetLimits(LimitsSpec{DefaultPerHour: 50, Accounts: map[string]int{"shop": 2}})
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

func TestHostKeySignsMailSentOnTheServer(t *testing.T) {
	r := newRig(t)
	r.m.ZoneHosted = func(z string) bool { return z == "shop.com" }
	r.setup(t)
	if got := r.postconf(t, "-h", "myorigin"); got != "$myhostname" {
		t.Errorf("myorigin %q", got)
	}
	o, _ := r.m.Overview()
	sel := o.Setup.HostSelector
	key := r.m.dkimKeyPath("mail.shop.com")
	if fi, err := os.Stat(key); err != nil || fi.Mode().Perm() != 0o600 || sel == "" {
		t.Fatalf("host key %v %v %q", fi, err, sel)
	}
	kt, _ := os.ReadFile(filepath.Join(r.m.DKIMDir, "KeyTable"))
	st, _ := os.ReadFile(filepath.Join(r.m.DKIMDir, "SigningTable"))
	if !strings.Contains(string(kt), sel+"._domainkey.mail.shop.com mail.shop.com:"+sel+":"+key) || !strings.Contains(string(st), "*@mail.shop.com "+sel+"._domainkey.mail.shop.com") {
		t.Errorf("tables:\n%s\n%s", kt, st)
	}
	if len(o.HostRecords) != 2 || o.HostZone != "shop.com" || !strings.Contains(o.HostRecords[1].Value, o.Setup.HostDKIMPublic) || o.Setup.HostDKIMPublic == "" {
		t.Errorf("records %+v zone %q", o.HostRecords, o.HostZone)
	}
	if !strings.Contains(strings.Join(r.refresh, " "), "shop.com") {
		t.Errorf("zone not refreshed: %v", r.refresh)
	}
	// the published key is the one OpenDKIM signs with
	pemBytes, _ := os.ReadFile(key)
	blk, _ := pem.Decode(pemBytes)
	priv, _ := x509.ParsePKCS1PrivateKey(blk.Bytes)
	pub, _ := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if base64.StdEncoding.EncodeToString(pub) != o.Setup.HostDKIMPublic {
		t.Error("published key differs")
	}
	got := map[string]string{}
	for _, rec := range r.m.Contrib("shop.com") {
		got[rec.Name+" "+rec.Type] = rec.Value
	}
	if got["mail TXT"] != "v=spf1 a mx ~all" || !strings.HasPrefix(got[sel+"._domainkey.mail TXT"], "v=DKIM1;") {
		t.Errorf("contrib %v", got)
	}
	// saving again keeps the key; a new host name gets a new one
	r.setup(t)
	if o2, _ := r.m.Overview(); o2.Setup.HostDKIMPublic != o.Setup.HostDKIMPublic {
		t.Error("key replaced without reason")
	}
	if _, err := r.m.Setup(SetupSpec{Hostname: "mx.shop.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(key); err == nil {
		t.Error("old host key left")
	}
	if _, err := os.Stat(r.m.dkimKeyPath("mx.shop.com")); err != nil {
		t.Error(err)
	}
	if _, err := r.m.Teardown(false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.m.dkimKeyPath("mx.shop.com")); err == nil {
		t.Error("teardown left the host key")
	}
}
