package certs

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/certs/acmetest"
)

func setup(t *testing.T) (*Manager, *acmetest.CA, *httptest.Server) {
	t.Helper()
	ca, err := acmetest.New()
	if err != nil {
		t.Fatal(err)
	}
	acmeSrv := httptest.NewTLSServer(ca.Handler())
	t.Cleanup(acmeSrv.Close)
	ca.BaseURL = acmeSrv.URL

	root := t.TempDir()
	m := &Manager{DirectoryURL: acmeSrv.URL + "/dir", Email: "admin@example.com", StateDir: filepath.Join(root, "certs"),
		Webroot: filepath.Join(root, "webroot"), HTTPClient: acmeSrv.Client(), Timeout: 30 * time.Second}
	// stands in for the vhost's /.well-known/acme-challenge/ alias
	site := httptest.NewServer(http.FileServer(http.Dir(m.Webroot)))
	t.Cleanup(site.Close)
	ca.HTTPAddr = strings.TrimPrefix(site.URL, "http://")
	if err := m.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	return m, ca, site
}

func TestObtainOverACME(t *testing.T) {
	m, ca, _ := setup(t)
	info, err := m.Obtain(context.Background(), []string{"shop.example", "www.shop.example"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(info.Names, ",") != "shop.example,www.shop.example" || !strings.Contains(info.Issuer, "acmetest") {
		t.Errorf("info %+v", info)
	}
	if got := info.RenewAt(); got.Before(time.Now().Add(55*24*time.Hour)) || got.After(time.Now().Add(61*24*time.Hour)) {
		t.Errorf("renew at %v, want ~60 days", got)
	}
	// the key and chain must pair up, and the chain must verify against the CA
	chain, key := m.Paths("shop.example")
	pair, err := tls.LoadX509KeyPair(chain, key)
	if err != nil {
		t.Fatalf("key/chain mismatch: %v", err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(ca.RootPEM())
	leaf, _ := x509.ParseCertificate(pair.Certificate[0])
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "www.shop.example"}); err != nil {
		t.Errorf("chain does not verify: %v", err)
	}
	if fi, _ := os.Stat(key); fi.Mode().Perm() != 0o600 {
		t.Errorf("key mode %v", fi.Mode().Perm())
	}
	if left, _ := os.ReadDir(filepath.Join(m.Webroot, ".well-known", "acme-challenge")); len(left) != 0 {
		t.Errorf("challenge tokens left behind: %d", len(left))
	}

	// renewal replaces the files and reuses the account
	before, _ := os.ReadFile(chain)
	if _, err := m.Obtain(context.Background(), []string{"shop.example", "www.shop.example"}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(chain)
	if string(before) == string(after) || len(ca.Issued) != 2 {
		t.Error("renewal did not install a new certificate")
	}
	if got, _ := m.Installed(); strings.Join(got, ",") != "shop.example" {
		t.Errorf("installed %v", got)
	}
	m.Remove("shop.example")
	if info, _ := m.Info("shop.example"); info != nil {
		t.Error("not removed")
	}
}

func TestFailedChallengeInstallsNothing(t *testing.T) {
	m, ca, _ := setup(t)
	ca.HTTPAddr = "127.0.0.1:1" // nothing listens: the CA cannot fetch the token
	_, err := m.Obtain(context.Background(), []string{"shop.example"})
	if err == nil || !strings.Contains(err.Error(), "could not verify shop.example") {
		t.Fatalf("got %v", err)
	}
	if info, _ := m.Info("shop.example"); info != nil {
		t.Error("certificate installed despite failure")
	}
	if left, _ := os.ReadDir(filepath.Join(m.Webroot, ".well-known", "acme-challenge")); len(left) != 0 {
		t.Error("challenge token left behind")
	}
}

func TestWebrootIsReadableByTheWebServer(t *testing.T) {
	m, _, _ := setup(t)
	for _, d := range []string{m.Webroot, filepath.Join(m.Webroot, ".well-known", "acme-challenge")} {
		if fi, _ := os.Stat(d); fi.Mode().Perm() != 0o755 {
			t.Errorf("%s mode %v", d, fi.Mode().Perm())
		}
	}
	if fi, _ := os.Stat(filepath.Join(m.StateDir, "live")); fi.Mode().Perm() != 0o700 {
		t.Error("certificate store must be root-only")
	}
}
