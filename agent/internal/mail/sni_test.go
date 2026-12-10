package mail

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMailServesSiteCertificatesBySNI(t *testing.T) {
	if !have("postmap") {
		t.Skip("postmap not installed")
	}
	r := newRig(t)
	// shop.com's site certificate covers mail.shop.com (selfSigned is for exactly that name)
	siteDir := t.TempDir()
	siteCert, siteKey := selfSigned(t, siteDir)
	haveCert := true
	r.m.Cert = func(d string) (string, string, []string, bool) {
		if d == "shop.com" && haveCert {
			return siteCert, siteKey, []string{"shop.com", "mail.shop.com"}, true
		}
		return "", "", nil, false
	}
	r.m.ServerIPs = func() (string, string) { return "203.0.113.5", "" }
	if _, err := r.m.Setup(SetupSpec{Hostname: "mx.host.net"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.EnableDomain(DomainSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.EnableDomain(DomainSpec{Domain: "blog.org"}); err != nil {
		t.Fatal(err)
	}
	if got := r.postconf(t, "-h", "tls_server_sni_maps"); !strings.HasSuffix(got, ":"+r.m.mapPath("sni")) {
		t.Errorf("tls_server_sni_maps = %q", got)
	}
	// postmap -F stored the key and chain themselves, as Postfix will read them
	out, err := exec.Command(r.m.Postmap[0], append(r.m.Postmap[1:], "-q", "mail.shop.com", r.m.sniMap())...).Output()
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	blob, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(out)))
	k, _ := os.ReadFile(siteKey)
	c, _ := os.ReadFile(siteCert)
	if err != nil || !strings.HasPrefix(string(blob), string(k)) || !strings.Contains(string(blob), string(c)) {
		t.Errorf("SNI entry must be the key followed by the chain: %v %q", err, blob)
	}
	if out, _ := exec.Command(r.m.Postmap[0], append(r.m.Postmap[1:], "-q", "mail.blog.org", r.m.sniMap())...).Output(); len(out) != 0 {
		t.Error("blog.org has no certificate for mail.blog.org")
	}
	if fi, _ := os.Stat(r.m.mapPath("sni") + ".db"); fi == nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the index holds private keys: %v", fi)
	}
	drop, _ := os.ReadFile(r.m.mainDropIn())
	if !strings.Contains(string(drop), "local_name mail.shop.com {") || strings.Contains(string(drop), "mail.blog.org") {
		t.Errorf("dovecot drop-in:\n%s", drop)
	}
	if os.Getenv("DOVECOT_DIST") != "" && have("doveconf") {
		out, err := exec.Command(r.m.DovecotTest[0], r.m.DovecotTest[1:]...).CombinedOutput()
		if err != nil || !strings.Contains(string(out), "local_name mail.shop.com") {
			t.Errorf("doveconf: %v\n%s", err, out)
		}
	}
	v, _ := r.m.View("shop.com")
	b, _ := r.m.View("blog.org")
	if v.Hostname != "mail.shop.com" || b.Hostname != "mx.host.net" || v.ServerHost != "mx.host.net" {
		t.Errorf("client hosts %q %q", v.Hostname, b.Hostname)
	}
	recs := strings.Builder{}
	for _, x := range b.Records {
		recs.WriteString(x.Name + " " + x.Type + "\n")
	}
	if !strings.Contains(recs.String(), "mail A") {
		t.Errorf("mail.DOMAIN needs an address record:\n%s", recs.String())
	}

	// renewal: the table holds copies, so it is rebuilt and both servers reload
	selfSigned(t, siteDir) // new key and certificate in the same files
	r.calls = nil
	if err := r.m.CertsRenewed([]string{"shop.com"}); err != nil {
		t.Fatal(err)
	}
	out, _ = exec.Command(r.m.Postmap[0], append(r.m.Postmap[1:], "-q", "mail.shop.com", r.m.sniMap())...).Output()
	blob, _ = base64.StdEncoding.DecodeString(strings.TrimSpace(string(out)))
	k2, _ := os.ReadFile(siteKey)
	if !strings.HasPrefix(string(blob), string(k2)) || string(k2) == string(k) {
		t.Error("SNI table not rebuilt after renewal")
	}
	if !hasCall(r.calls, "systemctl reload -- postfix") || !hasCall(r.calls, "systemctl reload -- dovecot") {
		t.Errorf("no reloads: %v", r.calls)
	}
	r.calls = nil
	if err := r.m.CertsRenewed([]string{"unrelated.net"}); err != nil || len(r.calls) != 0 {
		t.Errorf("unrelated renewals touch nothing: %v %v", err, r.calls)
	}

	// the site loses HTTPS: its SNI entry goes
	haveCert = false
	if err := r.m.CertChanged("shop.com"); err != nil {
		t.Fatal(err)
	}
	if files, _ := filepath.Glob(filepath.Join(r.m.sniDir(), "mail.shop.com.pem")); len(files) != 0 {
		t.Error("chain file left behind")
	}
	if out, _ := exec.Command(r.m.Postmap[0], append(r.m.Postmap[1:], "-q", "mail.shop.com", r.m.sniMap())...).Output(); len(out) != 0 {
		t.Error("SNI entry left in the index")
	}
	if drop, _ := os.ReadFile(r.m.mainDropIn()); strings.Contains(string(drop), "local_name") {
		t.Error("dovecot still serves it")
	}
	if v, _ := r.m.View("shop.com"); v.Hostname != r.m.setup().Hostname {
		t.Errorf("client host %q", v.Hostname)
	}
}
