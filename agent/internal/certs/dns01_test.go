package certs

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeZone stands in for the DNS manager: what it publishes is what the CA sees.
type fakeZone struct {
	mu        sync.Mutex
	records   map[string][]string
	published []map[string][]string
	fail      error
}

func (z *fakeZone) PublishChallenges(_ context.Context, r map[string][]string) error {
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.fail != nil {
		return z.fail
	}
	z.records = r
	z.published = append(z.published, r)
	return nil
}

func (z *fakeZone) lookup(name string) ([]string, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	return z.records[name], nil
}

func TestObtainWildcardOverDNS01(t *testing.T) {
	m, ca, _ := setup(t)
	ca.HTTPAddr = "127.0.0.1:1" // HTTP-01 would fail: DNS must carry it
	z := &fakeZone{}
	ca.LookupTXT = z.lookup
	info, err := m.ObtainDNS(context.Background(), []string{"shop.example", "*.shop.example"}, z)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(info.Names, ",") != "shop.example,*.shop.example" {
		t.Errorf("names %v", info.Names)
	}
	// both authorizations share one name: published together, then removed
	if len(z.published) != 2 || len(z.published[0]["_acme-challenge.shop.example"]) != 2 || len(z.published[1]) != 0 {
		t.Errorf("published %v", z.published)
	}
	if _, err := m.Obtain(context.Background(), []string{"*.other.example"}); err == nil || !strings.Contains(err.Error(), "no http-01 challenge") {
		t.Errorf("wildcards over HTTP-01 must fail: %v", err)
	}
}

func TestDNS01FailuresInstallNothing(t *testing.T) {
	m, ca, _ := setup(t)
	z := &fakeZone{}
	ca.LookupTXT = func(string) ([]string, error) { return []string{"wrong"}, nil }
	if _, err := m.ObtainDNS(context.Background(), []string{"shop.example"}, z); err == nil || !strings.Contains(err.Error(), "over DNS") {
		t.Fatalf("got %v", err)
	}
	if len(z.records) != 0 {
		t.Error("challenge record left in the zone")
	}
	z.fail = errors.New("zone not hosted")
	if _, err := m.ObtainDNS(context.Background(), []string{"shop.example"}, z); err == nil || !strings.Contains(err.Error(), "zone not hosted") {
		t.Fatalf("got %v", err)
	}
	if info, _ := m.Info("shop.example"); info != nil {
		t.Error("installed despite failures")
	}
}

type pki struct {
	rootKey, interKey *ecdsa.PrivateKey
	root, inter       *x509.Certificate
}

func newPKI(t *testing.T) *pki {
	p := &pki{}
	p.rootKey, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	p.interKey, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	now := time.Now()
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test Root"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour * 24 * 3650),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, &p.rootKey.PublicKey, p.rootKey)
	p.root, _ = x509.ParseCertificate(der)
	itpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{Organization: []string{"Test"}, CommonName: "Test Intermediate"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour * 24 * 365),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, _ = x509.CreateCertificate(rand.Reader, itpl, p.root, &p.interKey.PublicKey, p.rootKey)
	p.inter, _ = x509.ParseCertificate(der)
	return p
}

func (p *pki) leaf(t *testing.T, pub any, names []string, from, to time.Time) *x509.Certificate {
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: from, NotAfter: to, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tpl, p.inter, pub, p.interKey)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return c
}

func pemOf(certs ...*x509.Certificate) []byte {
	var b []byte
	for _, c := range certs {
		b = append(b, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
	}
	return b
}

func TestUploadedCertificates(t *testing.T) {
	p := newPKI(t)
	roots := x509.NewCertPool()
	roots.AddCert(p.root)
	now := time.Now()
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	rsaPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)})
	leaf := p.leaf(t, &rsaKey.PublicKey, []string{"shop.example", "*.shop.example"}, now.Add(-time.Hour), now.Add(200*24*time.Hour))

	// chain given out of order, with the root: put in order, root dropped
	up, err := ParseUpload(pemOf(p.root, p.inter, leaf), rsaPEM, "shop.example", now, roots)
	if err != nil {
		t.Fatal(err)
	}
	if string(up.Chain) != string(pemOf(leaf, p.inter)) || !strings.Contains(string(up.Key), "BEGIN PRIVATE KEY") || len(up.Notes) != 0 {
		t.Errorf("chain/key/notes: %s %v", up.Chain, up.Notes)
	}
	if up.Info.Issuer != "Test Test Intermediate" || !Covers(up.Info.Names, "mail.shop.example") || Covers(up.Info.Names, "a.b.shop.example") {
		t.Errorf("info %+v", up.Info)
	}
	m, _, _ := setup(t)
	if err := m.Install("shop.example", up); err != nil {
		t.Fatal(err)
	}
	if info, _ := m.Info("shop.example"); info == nil || info.NotAfter.Unix() != leaf.NotAfter.Unix() {
		t.Errorf("installed %+v", info)
	}
	if fi, _ := os.Stat(m.dir("shop.example") + "/privkey.pem"); fi.Mode().Perm() != 0o600 {
		t.Error("key mode")
	}
	chain, key := m.Backup("shop.example")
	m.Remove("shop.example")
	if err := m.Restore("shop.example", chain, key); err != nil || mustInfo(m) == nil {
		t.Errorf("restore: %v", err)
	}

	// missing intermediate: accepted with a warning
	if up, err := ParseUpload(pemOf(leaf), rsaPEM, "www.shop.example", now, roots); err != nil || len(up.Notes) != 1 || !strings.Contains(up.Notes[0], "publicly trusted") {
		t.Errorf("no intermediate: %v %v", err, up)
	}

	ecKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecDER, _ := x509.MarshalECPrivateKey(ecKey)
	ecPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: ecDER})
	small, _ := rsa.GenerateKey(rand.Reader, 1024)
	smallPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(small)})
	encrypted := pem.EncodeToMemory(&pem.Block{Type: "ENCRYPTED PRIVATE KEY", Bytes: []byte("x")})
	expired := p.leaf(t, &ecKey.PublicKey, []string{"shop.example"}, now.Add(-48*time.Hour), now.Add(-time.Hour))
	other := p.leaf(t, &ecKey.PublicKey, []string{"other.example"}, now.Add(-time.Hour), now.Add(24*time.Hour))
	short := p.leaf(t, &ecKey.PublicKey, []string{"shop.example"}, now.Add(-time.Hour), now.Add(10*24*time.Hour))
	for name, c := range map[string]struct {
		cert, key []byte
		want      string
	}{
		"wrong key":    {pemOf(leaf, p.inter), ecPEM, "does not belong"},
		"expired":      {pemOf(expired), ecPEM, "expired"},
		"other domain": {pemOf(other), ecPEM, "not for shop.example"},
		"encrypted":    {pemOf(leaf), encrypted, "passphrase"},
		"swapped":      {rsaPEM, pemOf(leaf), "holds a private key"},
		"no cert":      {[]byte("hello"), rsaPEM, "no certificate"},
		"small rsa":    {pemOf(p.leaf(t, &small.PublicKey, []string{"shop.example"}, now.Add(-time.Hour), now.Add(time.Hour))), smallPEM, "at least 2048"},
		"CA key":       {pemOf(p.inter), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: mustEC(p.interKey)}), "CA certificate"},
	} {
		_, err := ParseUpload(c.cert, c.key, "shop.example", now, roots)
		var ue *UploadError
		if !errors.As(err, &ue) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a self-signed certificate as openssl req -x509 makes it (CA:TRUE)
	stpl := &x509.Certificate{SerialNumber: big.NewInt(9), Subject: pkix.Name{CommonName: "shop.example"}, DNSNames: []string{"shop.example"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(365 * 24 * time.Hour), IsCA: true, BasicConstraintsValid: true}
	sder, _ := x509.CreateCertificate(rand.Reader, stpl, stpl, &ecKey.PublicKey, ecKey)
	if up, err := ParseUpload(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: sder}), ecPEM, "shop.example", now, roots); err != nil || len(up.Notes) != 1 {
		t.Errorf("self-signed: %v %v", err, up)
	}
	if up, err := ParseUpload(pemOf(short, p.inter), ecPEM, "shop.example", now, roots); err != nil || len(up.Notes) != 1 || !strings.Contains(up.Notes[0], "not renewed") {
		t.Errorf("expiring soon: %v %v", err, up)
	}
}

func mustEC(k *ecdsa.PrivateKey) []byte { b, _ := x509.MarshalECPrivateKey(k); return b }

func mustInfo(m *Manager) *Info { i, _ := m.Info("shop.example"); return i }
