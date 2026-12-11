package vimport

import (
	"context"
	"crypto/rsa"
	"crypto/x509/pkix"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"

	"github.com/sadorect/mycpanel/agent/internal/dns"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mail"
)

// mailBackup is example.com with mail (an owner mailbox, a user with
// forwarding, one whose hash is locked but whose plain password was kept,
// a web-only login), forwarders, its own DKIM key and its zone.
func mailBackup(t *testing.T) (backup []byte, dkimPEM string) {
	k, _ := rsa.GenerateKey(rand.Reader, 1024)
	dkimPEM = string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
	pubDER, _ := x509.MarshalPKIXPublicKey(&k.PublicKey)
	pub := base64.StdEncoding.EncodeToString(pubDER)
	hash := "$6$saltsalt$" + strings.Repeat("A", 86)
	users := strings.Join([]string{
		"example:" + hash + ":1001:1001:Owner:/home/example:/bin/sh:example@example.com:-:-:-:-:-:-:-", "",
		"info.example:" + hash + ":1002:1001:Info:/home/example/homes/info:/bin/false:info@example.com:-:-:-:-:-:-:-", "\\info.example,boss@gmail.com",
		"sales.example:!" + hash + ":1003:1001:Sales:/home/example/homes/sales:/bin/false:sales@example.com:-:-:-:-:-:-:-", "",
		"web.example:" + hash + ":1004:1001:Web:/home/example/homes/web:/bin/false::-:-:-:-:-:-:-", "",
	}, "\n") + "\n"
	aliases := "team@example.com: \\info.example,sales@example.com\n@example.com: info@example.com\nauto@example.com: |/usr/libexec/autoreply.pl /home/example/autoreply.txt\nlost@example.com: gone@example.com\n"
	zone := `$ttl 38400
example.com.	IN	SOA	vm.old-host.net. root.vm.old-host.net. ( 1 10800 3600 604800 38400 )
example.com.	IN	NS	vm.old-host.net.
example.com.	IN	A	192.0.2.10
www.example.com.	IN	A	192.0.2.10
ftp.example.com.	IN	CNAME	example.com.
elsewhere.example.com.	IN	A	198.51.100.77
mail.example.com.	IN	A	192.0.2.10
example.com.	IN	MX	5 mail.example.com.
example.com.	IN	TXT	"v=spf1 a mx ip4:192.0.2.10 ?all"
202301._domainkey.example.com.	IN	TXT	"v=DKIM1; k=rsa; t=s; p=` + pub + `"
_dmarc.example.com.	IN	TXT	"v=DMARC1; p=none"
`
	return gzipped(tarOf([]item{
		{name: "./", dir: true},
		{name: "./public_html/index.php", body: "<?php echo 1;"},
		{name: "./Maildir/new/2.host", body: "Subject: to the owner\n\nhi\n"},
		{name: "./homes/info/Maildir/cur/1.host:2,S", body: "Subject: to info\n\nhello\n"},
		{name: "./homes/info/Maildir/.Sent/cur/3.host:2,S", body: "Subject: sent\n\nx\n"},
		{name: "./homes/info/Maildir/evil", link: "/etc/shadow"},
		{name: "./homes/info/notes.txt", body: "not mail"},
		{name: "./.backup/example.com_virtualmin", body: "id=100\ndom=example.com\nuser=example\nhome=/home/example\nweb=1\nphp_mode=fpm\nip=192.0.2.10\nmail=1\ndns=1\n"},
		{name: "./.backup/example.com_dir", body: ""},
		{name: "./.backup/example.com_mail", body: ""},
		{name: "./.backup/example.com_mail_users", body: users},
		{name: "./.backup/example.com_mail_aliases", body: aliases},
		{name: "./.backup/example.com_mail_plainpass", body: "sales.example=Sales-Plain-1\n"},
		{name: "./.backup/example.com_mail_domdkim", body: dkimPEM},
		{name: "./.backup/example.com_dns", body: zone},
	})), dkimPEM
}

func withMailAndZones(t *testing.T, e *env) (*mail.Manager, *dns.Manager) {
	t.Helper()
	root := t.TempDir()
	sites := func() ([]domains.Record, error) {
		var out []domains.Record
		for _, r := range e.sites.sites {
			r.Aliases = e.sites.aliases[r.Domain]
			out = append(out, r)
		}
		return out, nil
	}
	stub := func(_ context.Context, name string, _ ...string) ([]byte, error) {
		if name == "systemctl" {
			return []byte("inactive\n"), nil
		}
		return nil, nil
	}
	d := &dns.Manager{ZoneDir: filepath.Join(root, "zones"), KeyDir: filepath.Join(root, "keys"), ConfFile: filepath.Join(root, "bind", "named.conf.mycpanel"),
		IncludeIn: filepath.Join(root, "bind", "named.conf.local"), MainConf: filepath.Join(root, "bind", "named.conf"), StateDir: filepath.Join(root, "dns"),
		Service: "named", CheckZone: []string{"true"}, CheckConf: []string{"true"}, Rndc: []string{"rndc"}, Run: stub, Sites: sites}
	os.MkdirAll(filepath.Join(root, "bind"), 0o755)
	os.WriteFile(d.IncludeIn, []byte("//\n"), 0o644)
	if _, err := d.SetSettings(dns.SettingsSpec{Settings: dns.Settings{Nameservers: []dns.NS{{Host: "ns1.host.example.net"}, {Host: "ns2.host.example.net"}},
		IPv4: "203.0.113.5", Hostmaster: "hostmaster@host.example.net"}}); err != nil {
		t.Fatal(err)
	}
	cert, key := snakeoil(t, root)
	m := &mail.Manager{Postconf: []string{"true"}, Postmap: []string{"true"}, PostfixCheck: []string{"true"}, MapDir: filepath.Join(root, "postfix"),
		ConfD: filepath.Join(root, "dovecot"), DovecotVersion: "2.4", DovecotTest: []string{"true"}, PasswdFile: filepath.Join(root, "passwd"),
		DKIMDir: filepath.Join(root, "opendkim"), StateDir: filepath.Join(root, "mail"), HomeBase: e.home, Run: stub, SnakeoilCert: cert, SnakeoilKey: key,
		Users: &domains.SandboxUsers{File: filepath.Join(root, "users"), HomeBase: e.home}, UID: func(string) (int, int, error) { return 2001, 2001, nil },
		Sites: sites, ZoneHosted: d.Hosted, DNSRefresh: d.Refresh}
	d.Contrib = m.Contrib
	os.MkdirAll(m.StateDir, 0o700)
	os.WriteFile(filepath.Join(m.StateDir, "setup.json"), []byte(`{"enabled":true,"hostname":"mail.host.example.net","size_limit_mb":25}`), 0o600)
	e.m.Mail, e.m.Zones = m, d
	return m, d
}

func snakeoil(t *testing.T, dir string) (string, string) {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	kd, _ := x509.MarshalECPrivateKey(k)
	c, kp := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	os.WriteFile(c, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
	os.WriteFile(kp, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd}), 0o600)
	return c, kp
}

func TestImportBringsMailAndZone(t *testing.T) {
	e := newEnv(t)
	m, z := withMailAndZones(t, e)
	b, dkim := mailBackup(t)
	meta := e.upload(t, "example.com.tar.gz", b)
	d := dom(meta.Analysis, "example.com")
	if !slices.Equal(d.Mailboxes, []string{"example@example.com", "info@example.com", "sales@example.com"}) || d.Forwarders != 3 || d.ZoneRecords != 9 {
		t.Fatalf("analysis: %v %d %d", d.Mailboxes, d.Forwarders, d.ZoneRecords)
	}
	dry, err := e.m.Apply(ctx, ApplySpec{ID: meta.ID, DryRun: true})
	steps := strings.Join(dry.Steps, "\n")
	if err != nil || !strings.Contains(steps, "3 mailbox(es) with their mail and passwords, 3 forwarder(s)") || !strings.Contains(steps, "host the DNS zone of example.com with its 9") {
		t.Fatalf("%v\n%s", err, steps)
	}
	res, err := e.m.Apply(ctx, ApplySpec{ID: meta.ID, Accounts: []AccountChoice{{VirtualminUser: "example", User: "exmpl"}}})
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(res.Notes, "\n")
	if res.Mailboxes != 3 || res.Messages != 3 || !slices.Equal(res.Zones, []string{"example.com"}) {
		t.Fatalf("%+v\n%s", res, notes)
	}
	exp, _ := m.Export("example.com")
	hashes := map[string]string{}
	for _, b := range exp.Domain.Mailboxes {
		hashes[b.Local] = b.Hash
	}
	if hashes["info"] != "$6$saltsalt$"+strings.Repeat("A", 86) || !mail.UsableHash(hashes["sales"]) || strings.HasPrefix(hashes["sales"], "!") {
		t.Errorf("hashes %v", hashes)
	}
	al := map[string]string{}
	for _, a := range exp.Domain.Aliases {
		al[a.Local] = strings.Join(a.To, ",")
	}
	if al["info"] != "info@example.com,boss@gmail.com" || al["team"] != "info@example.com,sales@example.com" || al["*"] != "info@example.com" || al["auto"] != "" || al["lost"] != "" {
		t.Errorf("forwarders %v", al)
	}
	if exp.DKIMKey != dkim || exp.Domain.Selector != "202301" {
		t.Error("the domain's DKIM key and selector were not kept")
	}
	box := filepath.Join(e.home, "exmpl", "mailboxes", "example.com")
	for _, p := range []string{"info/Maildir/cur/1.host:2,S", "info/Maildir/.Sent/cur/3.host:2,S", "example/Maildir/new/2.host"} {
		if _, err := os.Stat(filepath.Join(box, p)); err != nil {
			t.Errorf("mail %s not copied", p)
		}
	}
	for _, p := range []string{"info/Maildir/evil", "info/notes.txt", "info/Maildir/../notes.txt"} {
		if _, err := os.Lstat(filepath.Join(box, p)); err == nil {
			t.Errorf("%s copied", p)
		}
	}
	if !strings.Contains(notes, "programs, files or bounces") || !strings.Contains(notes, "no longer forwards to gone@example.com") {
		t.Errorf("notes:\n%s", notes)
	}
	v, err := z.View("example.com")
	if err != nil {
		t.Fatal(err)
	}
	recs := map[string]string{}
	for _, r := range v.Records {
		recs[r.Name+" "+r.Type] = r.Value
	}
	if recs["www A"] != "203.0.113.5" || recs["@ A"] != "203.0.113.5" || recs["elsewhere A"] != "198.51.100.77" || recs["ftp CNAME"] != "example.com" {
		t.Errorf("records %v", recs)
	}
	for _, k := range []string{"@ MX", "@ TXT", "_dmarc TXT", "202301._domainkey TXT"} {
		if _, ok := recs[k]; ok {
			t.Errorf("%s kept: the panel publishes its own", k)
		}
	}
	mx := ""
	for _, r := range v.Managed {
		if r.Type == "MX" {
			mx = r.Value
		}
	}
	if mx != "mail.host.example.net" {
		t.Errorf("managed MX %q", mx)
	}

	if _, err := e.m.Rollback(meta.ID); err != nil {
		t.Fatal(err)
	}
	if exp, _ := m.Export("example.com"); exp != nil {
		t.Error("mail domain left behind by the rollback")
	}
	if _, err := os.Stat(box); err == nil {
		t.Error("imported mail left behind")
	}
}

func TestImportWithoutMailKeepsTheOldMailHost(t *testing.T) {
	e := newEnv(t)
	_, z := withMailAndZones(t, e)
	e.m.Mail = nil // mail not enabled here
	b, _ := mailBackup(t)
	meta := e.upload(t, "example.com.tar.gz", b)
	res, err := e.m.Apply(ctx, ApplySpec{ID: meta.ID})
	if err != nil || res.Mailboxes != 0 {
		t.Fatal(err, res)
	}
	v, _ := z.View("example.com")
	recs := map[string]string{}
	for _, r := range v.Records {
		recs[r.Name+" "+r.Type] = r.Value
	}
	if recs["mail A"] != "192.0.2.10" || recs["@ MX"] != "mail.example.com" || recs["www A"] != "203.0.113.5" {
		t.Errorf("mail stays on the old server, the site moves: %v", recs)
	}
}
