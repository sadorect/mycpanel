package domains

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/certs"
)

// fakeIssuer writes real self-signed certificates, so files, parsing and
// web server config tests behave as with a CA.
type fakeIssuer struct {
	dir, webroot string
	fail         error
	age          time.Duration // how long ago the next certificate was "issued"
	obtained     [][]string
	viaDNS       [][]string
}

func (f *fakeIssuer) WebrootDir() string { return f.webroot }
func (f *fakeIssuer) EnsureDirs() error {
	return os.MkdirAll(filepath.Join(f.webroot, ".well-known", "acme-challenge"), 0o755)
}
func (f *fakeIssuer) Paths(d string) (string, string) {
	return filepath.Join(f.dir, d, "fullchain.pem"), filepath.Join(f.dir, d, "privkey.pem")
}
func (f *fakeIssuer) Remove(d string) error { return os.RemoveAll(filepath.Join(f.dir, d)) }
func (f *fakeIssuer) Info(d string) (*certs.Info, error) {
	m := &certs.Manager{StateDir: filepath.Dir(f.dir)}
	return m.Info(d)
}
func (f *fakeIssuer) Obtain(_ context.Context, names []string) (*certs.Info, error) {
	f.obtained = append(f.obtained, names)
	if f.fail != nil {
		return nil, f.fail
	}
	from := time.Now().Add(-time.Hour - f.age)
	chain, key := f.Paths(names[0])
	if err := writeSelfSigned(chain, key, names, from, from.Add(90*24*time.Hour)); err != nil {
		return nil, err
	}
	return f.Info(names[0])
}

func (f *fakeIssuer) real() *certs.Manager { return &certs.Manager{StateDir: filepath.Dir(f.dir)} }

func (f *fakeIssuer) ObtainDNS(ctx context.Context, names []string, solver certs.DNSSolver) (*certs.Info, error) {
	if err := solver.PublishChallenges(ctx, map[string][]string{"_acme-challenge." + strings.TrimPrefix(names[0], "*."): {"v"}}); err != nil {
		return nil, err
	}
	defer solver.PublishChallenges(ctx, map[string][]string{})
	f.viaDNS = append(f.viaDNS, names)
	return f.Obtain(ctx, names)
}
func (f *fakeIssuer) Install(d string, up *certs.Upload) error { return f.real().Install(d, up) }
func (f *fakeIssuer) Backup(d string) ([]byte, []byte)         { return f.real().Backup(d) }
func (f *fakeIssuer) Restore(d string, c, k []byte) error      { return f.real().Restore(d, c, k) }

func writeSelfSigned(chain, keyPath string, names []string, from, to time.Time) error {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: names[0]},
		Issuer: pkix.Name{CommonName: "Fake CA"}, DNSNames: names, NotBefore: from, NotAfter: to}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		return err
	}
	kder, _ := x509.MarshalECPrivateKey(k)
	os.MkdirAll(filepath.Dir(chain), 0o700)
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), 0o600); err != nil {
		return err
	}
	return os.WriteFile(chain, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
}

func withTLS(t *testing.T, kind string) (*Manager, *fakeHost, *fakeIssuer) {
	m, host, root := newManager(t, kind)
	f := &fakeIssuer{dir: filepath.Join(root, "var/lib/mycpanel/certs/live"), webroot: filepath.Join(root, "var/lib/mycpanel/acme-webroot")}
	m.Certs = f
	m.Resolve = func(h string) ([]string, error) {
		if strings.HasPrefix(h, "nodns.") || h == "www.nowww.com" {
			return nil, errors.New("no such host")
		}
		return []string{"127.0.0.1"}, nil
	}
	return m, host, f
}

func TestEnableHTTPS(t *testing.T) {
	m, host, f := withTLS(t, "nginx")
	m.Create(CreateSpec{Domain: "shop.com", User: "shop", PHP: "8.3"})
	conf, _ := m.confPaths("shop.com")
	if b, _ := os.ReadFile(conf); !strings.Contains(string(b), "location ^~ /.well-known/acme-challenge/") {
		t.Fatal("new vhosts must serve ACME challenges")
	}

	dry, err := m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true, WWW: true, DryRun: true})
	if err != nil || len(f.obtained) != 0 {
		t.Fatalf("%v %v", err, f.obtained)
	}
	host.calls = nil
	res, err := m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true, WWW: true})
	if err != nil || res.Status != "updated" {
		t.Fatalf("%+v %v", res, err)
	}
	if strings.Join(f.obtained[0], ",") != "shop.com,www.shop.com" {
		t.Errorf("names %v", f.obtained)
	}
	b, _ := os.ReadFile(conf)
	cfg := string(b)
	for _, want := range []string{"listen 443 ssl;", "http2 on;", "return 301 https://$host$request_uri;", "ssl_protocols TLSv1.2 TLSv1.3;",
		"ssl_certificate " + filepath.Join(f.dir, "shop.com", "fullchain.pem"), "fastcgi_pass", "location ^~ /.well-known/acme-challenge/"} {
		if !strings.Contains(cfg, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(cfg, "Strict-Transport-Security") {
		t.Error("HSTS must be opt-in")
	}
	if !strings.Contains(strings.Join(dry.Steps, "\n"), "request a certificate") || dry.Config != cfg {
		t.Error("dry run must show the same plan and config")
	}
	recs, _ := m.ListWithCerts()
	if recs[0].HTTPS == nil || recs[0].Cert == nil || recs[0].Cert.NotAfter.Before(time.Now().Add(80*24*time.Hour)) {
		t.Errorf("record %+v", recs[0])
	}
	if raw, _ := os.ReadFile(m.recordPath("shop.com")); strings.Contains(string(raw), "not_after") {
		t.Error("certificate details must not be persisted in the record")
	}

	// HSTS on: no new certificate, HSTS also on static assets
	f.obtained = nil
	if _, err := m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true, WWW: true, HSTS: true}); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(conf)
	if len(f.obtained) != 0 || strings.Count(string(b), "Strict-Transport-Security") != 2 {
		t.Errorf("HSTS toggle: obtained=%v\n%s", f.obtained, b)
	}
	if res, _ := m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true, WWW: true, HSTS: true}); res.Status != "unchanged" {
		t.Errorf("repeat: %s", res.Status)
	}

	// PHP changes keep HTTPS
	if _, err := m.Update(UpdateSpec{Domain: "shop.com", PHP: "8.2"}); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(conf)
	if !strings.Contains(string(b), "listen 443 ssl;") || !strings.Contains(string(b), "php8.2") {
		t.Error("update dropped HTTPS")
	}

	// disable
	if _, err := m.SetHTTPS(HTTPSSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(conf)
	if strings.Contains(string(b), "443") || exists(filepath.Join(f.dir, "shop.com")) {
		t.Error("HTTPS not removed cleanly")
	}
}

func TestHTTPSPreflightAndRollback(t *testing.T) {
	m, host, f := withTLS(t, "nginx")
	m.Create(CreateSpec{Domain: "nodns.com", User: "nodns"})
	m.Create(CreateSpec{Domain: "nowww.com", User: "nowww"})
	m.Create(CreateSpec{Domain: "shop.com", User: "shop"})

	if _, err := m.SetHTTPS(HTTPSSpec{Domain: "nodns.com", Enable: true}); KindOf(err) != KindInvalid || len(f.obtained) != 0 {
		t.Errorf("no DNS: %v", err)
	}
	res, err := m.SetHTTPS(HTTPSSpec{Domain: "nowww.com", Enable: true, WWW: true})
	if err != nil || strings.Join(f.obtained[0], ",") != "nowww.com" || !strings.Contains(strings.Join(res.Notes, " "), "does not resolve") {
		t.Errorf("www fallback: %v %v %v", err, f.obtained, res)
	}

	conf, _ := m.confPaths("shop.com")
	orig, _ := os.ReadFile(conf)
	f.fail = errors.New("acme: urn:ietf:params:acme:error:connection: timeout during connect")
	if _, err := m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true}); err == nil || !strings.Contains(err.Error(), "timeout during connect") {
		t.Fatalf("CA failure: %v", err)
	}
	if b, _ := os.ReadFile(conf); string(b) != string(orig) {
		t.Error("config not restored after CA failure")
	}
	if recs, _ := m.List(); recs[2].HTTPS != nil {
		t.Error("record changed")
	}

	// the CA succeeds but the web server rejects the HTTPS config
	f.fail = nil
	host.testFails = true
	if _, err := m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true}); err == nil {
		t.Fatal("expected config test failure")
	}
	host.testFails = false
	if b, _ := os.ReadFile(conf); string(b) != string(orig) {
		t.Error("config not restored after rejected HTTPS config")
	}
	if exists(filepath.Join(f.dir, "shop.com")) {
		t.Error("certificate obtained for a failed change must be removed")
	}
}

func TestApacheHTTPSNeedsModules(t *testing.T) {
	m, host, _ := withTLS(t, "apache")
	m.Create(CreateSpec{Domain: "shop.com", User: "shop"})
	host.noSSL = true
	if _, err := m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true}); KindOf(err) != KindInvalid || !strings.Contains(err.Error(), "ssl_module") {
		t.Fatalf("got %v", err)
	}
	host.noSSL = false
	res, err := m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true, HSTS: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<VirtualHost *:443>", "SSLEngine on", "Protocols h2 http/1.1", `RedirectMatch 301 "^/(?!\.well-known/acme-challenge/)(.*)$" "https://shop.com/$1"`, "Header always set Strict-Transport-Security"} {
		if !strings.Contains(res.Config, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestDeleteRemovesTheCertificate(t *testing.T) {
	m, _, f := withTLS(t, "nginx")
	m.Create(CreateSpec{Domain: "shop.com", User: "shop"})
	m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true})
	if _, err := m.Delete(DeleteSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(f.dir, "shop.com")) {
		t.Error("certificate left behind; renewal would keep trying")
	}
}

func TestRenewDue(t *testing.T) {
	m, host, f := withTLS(t, "nginx")
	m.Create(CreateSpec{Domain: "fresh.com", User: "fresh"})
	m.Create(CreateSpec{Domain: "old.com", User: "old"})
	m.SetHTTPS(HTTPSSpec{Domain: "fresh.com", Enable: true})
	f.age = 70 * 24 * time.Hour // 20 of 90 days left: under a third, so due
	m.SetHTTPS(HTTPSSpec{Domain: "old.com", Enable: true})
	f.age = 0
	f.obtained, host.calls = nil, nil

	f.fail = errors.New("acme: rate limited")
	renewed, failed := m.RenewDue(time.Now())
	if len(renewed) != 0 || failed["old.com"] == nil || len(f.obtained) != 1 {
		t.Fatalf("renewed=%v failed=%v obtained=%v", renewed, failed, f.obtained)
	}
	recs, _ := m.ListWithCerts()
	if recs[1].HTTPS.RenewError == "" || recs[1].HTTPS.RenewFailed == nil {
		t.Errorf("failure not recorded: %+v", recs[1].HTTPS)
	}

	f.fail = nil
	renewed, failed = m.RenewDue(time.Now())
	if strings.Join(renewed, ",") != "old.com" || len(failed) != 0 {
		t.Fatalf("renewed=%v failed=%v", renewed, failed)
	}
	recs, _ = m.ListWithCerts()
	if recs[1].HTTPS.RenewError != "" || recs[1].Cert.NotAfter.Before(time.Now().Add(80*24*time.Hour)) {
		t.Errorf("after renewal: %+v %+v", recs[1].HTTPS, recs[1].Cert)
	}
	if callIndex(host.calls, "systemctl reload -- nginx") < 0 {
		t.Error("web server must be reloaded to pick up renewed certificates")
	}
}

func TestNginxHTTP2Detection(t *testing.T) {
	for out, want := range map[string]bool{"nginx version: nginx/1.24.0": false, "nginx version: nginx/1.25.1": true, "nginx version: nginx/1.26.3 (Ubuntu)": true, "nginx version: nginx/1.18.0": false} {
		if NginxHTTP2On(out) != want {
			t.Errorf("%s", out)
		}
	}
	m, _, _ := withTLS(t, "nginx")
	m.Web.HTTP2On = false
	m.Create(CreateSpec{Domain: "shop.com", User: "shop"})
	res, _ := m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true, DryRun: true})
	if !strings.Contains(res.Config, "listen 443 ssl http2;") || strings.Contains(res.Config, "http2 on;") {
		t.Errorf("old nginx form:\n%s", res.Config)
	}
}

type recordingSolver struct {
	published []map[string][]string
	fail      error
}

func (s *recordingSolver) PublishChallenges(_ context.Context, r map[string][]string) error {
	if s.fail != nil {
		return s.fail
	}
	s.published = append(s.published, r)
	return nil
}

func selfSignedPEM(t *testing.T, names []string, from, to time.Time) (string, string) {
	dir := t.TempDir()
	if err := writeSelfSigned(filepath.Join(dir, "c"), filepath.Join(dir, "k"), names, from, to); err != nil {
		t.Fatal(err)
	}
	c, _ := os.ReadFile(filepath.Join(dir, "c"))
	k, _ := os.ReadFile(filepath.Join(dir, "k"))
	return string(c), string(k)
}

func TestHTTPSOverDNS01AndUploads(t *testing.T) {
	m, host, f := withTLS(t, "nginx")
	m.Create(CreateSpec{Domain: "shop.com", User: "shop"})
	m.Create(CreateSpec{Domain: "nodns.org", User: "nodns"})
	var changed []string
	m.CertChanged = func(d string) error { changed = append(changed, d); return nil }

	if _, err := m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true, Method: "dns-01"}); KindOf(err) != KindInvalid || !strings.Contains(err.Error(), "--dns") {
		t.Errorf("without DNS hosting: %v", err)
	}
	if _, err := m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true, Wildcard: true}); KindOf(err) != KindInvalid {
		t.Errorf("wildcard over HTTP-01: %v", err)
	}
	solver := &recordingSolver{}
	m.DNSSolver = solver
	m.ZoneHosted = func(name string) bool { return name == "shop.com" || strings.HasSuffix(name, ".shop.com") }
	m.DelegationNote = func(d string) string { return "public NS records of " + d + " point elsewhere" }
	// a domain that does not even resolve works over DNS-01, as long as its zone is here
	if _, err := m.SetHTTPS(HTTPSSpec{Domain: "nodns.org", Enable: true, Method: "dns-01"}); KindOf(err) != KindInvalid || !strings.Contains(err.Error(), "not hosted") {
		t.Errorf("zone elsewhere: %v", err)
	}
	host.calls = nil
	res, err := m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true, Method: "dns-01", Wildcard: true, WWW: true, Mail: true, HSTS: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.viaDNS[0], ",") != "shop.com,*.shop.com" || !strings.Contains(strings.Join(res.Steps, "\n"), "DNS-01") ||
		!strings.Contains(strings.Join(res.Notes, "\n"), "point elsewhere") || len(solver.published) != 2 {
		t.Errorf("dns-01: %v %v %v %v", f.viaDNS, res.Steps, res.Notes, solver.published)
	}
	if strings.Join(changed, ",") != "shop.com" {
		t.Errorf("mail not told: %v", changed)
	}
	recs, _ := m.ListWithCerts()
	if recs[1].HTTPS.Method != "dns-01" || !certs.Covers(recs[1].Cert.Names, "mail.shop.com") {
		t.Errorf("record %+v %+v", recs[1].HTTPS, recs[1].Cert)
	}

	// renewal goes through DNS again
	f.obtained, f.viaDNS = nil, nil
	if renewed, failed := m.RenewDue(time.Now().Add(80 * 24 * time.Hour)); strings.Join(renewed, ",") != "shop.com" || len(failed) != 0 || len(f.viaDNS) != 1 {
		t.Errorf("renewal: %v %v %v", renewed, failed, f.viaDNS)
	}

	// a failed DNS-01 request keeps the previous certificate and config
	conf, _ := m.confPaths("shop.com")
	before, _ := os.ReadFile(conf)
	chainPath, _ := f.Paths("shop.com")
	oldChain, _ := os.ReadFile(chainPath)
	solver.fail = errors.New("zone reload failed")
	if _, err := m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true, Method: "dns-01"}); err == nil {
		t.Fatal("must fail")
	}
	if after, _ := os.ReadFile(conf); string(after) != string(before) {
		t.Error("vhost changed")
	}
	if c, _ := os.ReadFile(chainPath); string(c) != string(oldChain) {
		t.Error("previous certificate not restored")
	}
	solver.fail = nil

	// upload: checked, installed, never renewed by the agent
	if _, err := m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true, Method: "upload", Cert: "junk", Key: "junk"}); KindOf(err) != KindInvalid || !strings.Contains(err.Error(), "no certificate") {
		t.Errorf("junk upload: %v", err)
	}
	cert, key := selfSignedPEM(t, []string{"shop.com", "www.shop.com"}, time.Now().Add(-time.Hour), time.Now().Add(365*24*time.Hour))
	changed = nil
	res, err = m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true, Method: "upload", Cert: cert, Key: key, Mail: true})
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(res.Notes, "\n")
	if !strings.Contains(notes, "publicly trusted") || !strings.Contains(notes, "does not cover mail.shop.com") || !strings.Contains(strings.Join(res.Steps, "\n"), "install the uploaded certificate") {
		t.Errorf("upload result: %v %v", res.Steps, res.Notes)
	}
	if c, _ := os.ReadFile(chainPath); !strings.Contains(cert, strings.TrimSpace(strings.Split(string(c), "-----END")[0][30:60])) {
		t.Error("uploaded certificate not installed")
	}
	if len(changed) != 1 {
		t.Error("mail not told about the upload")
	}
	f.obtained, f.viaDNS = nil, nil
	if renewed, _ := m.RenewDue(time.Now().Add(360 * 24 * time.Hour)); len(renewed) != 0 || len(f.obtained) != 0 {
		t.Errorf("uploaded certificates must not be renewed: %v", renewed)
	}
	// moving back to Let's Encrypt with the same names requests a new certificate
	if _, err := m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true, Method: "dns-01", WWW: true}); err != nil || len(f.viaDNS) != 1 {
		t.Errorf("back to ACME: %v %v", err, f.viaDNS)
	}

	red := HTTPSSpec{Cert: cert, Key: key}.Redacted()
	if red.Key != "(redacted)" || strings.Contains(red.Cert, "BEGIN") {
		t.Errorf("redaction: %+v", red)
	}
}
