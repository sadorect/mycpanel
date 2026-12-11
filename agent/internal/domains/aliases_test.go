package domains

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/certs"
)

func TestNormalizeAliases(t *testing.T) {
	got, err := NormalizeAliases("shop.com", []string{" Shop.NET. ", "shop.net", "", "old-shop.org"})
	if err != nil || strings.Join(got, ",") != "old-shop.org,shop.net" {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range [][]string{{"shop.com"}, {"www.shop.net"}, {"bad_name.com"}, {"1.2.3.4"}, {"x"}} {
		if _, err := NormalizeAliases("shop.com", bad); KindOf(err) != KindInvalid {
			t.Errorf("%v: %v", bad, err)
		}
	}
	many := make([]string, MaxAliases+1)
	for i := range many {
		many[i] = "a" + strings.Repeat("b", i) + ".com"
	}
	if _, err := NormalizeAliases("shop.com", many); err == nil {
		t.Error("too many aliases")
	}
}

func TestAliasesWithoutHTTPS(t *testing.T) {
	for _, kind := range []string{"nginx", "apache"} {
		t.Run(kind, func(t *testing.T) {
			m, _, _ := newManager(t, kind)
			if _, err := m.Create(CreateSpec{Domain: "shop.com", User: "shop"}); err != nil {
				t.Fatal(err)
			}
			m.Create(CreateSpec{Domain: "other.com", User: "other"})
			conf, _ := m.confPaths("shop.com")
			before, _ := os.ReadFile(conf)

			dry, err := m.SetAliases(AliasSpec{Domain: "shop.com", Aliases: []string{"shop.net", "shop.org"}, DryRun: true})
			if err != nil || !strings.Contains(dry.Config, "shop.net www.shop.net shop.org www.shop.org") {
				t.Fatalf("%+v %v", dry, err)
			}
			if after, _ := os.ReadFile(conf); string(after) != string(before) {
				t.Fatal("dry run changed the config")
			}
			res, err := m.SetAliases(AliasSpec{Domain: "shop.com", Aliases: []string{"shop.org", "shop.net"}})
			if err != nil || res.Status != "updated" {
				t.Fatalf("%+v %v", res, err)
			}
			b, _ := os.ReadFile(conf)
			if !strings.Contains(string(b), "www.shop.com shop.net www.shop.net shop.org www.shop.org") {
				t.Errorf("config:\n%s", b)
			}
			if r, _ := m.Get("shop.com"); strings.Join(r.Aliases, ",") != "shop.net,shop.org" {
				t.Errorf("record %v", r.Aliases)
			}
			if res, _ := m.SetAliases(AliasSpec{Domain: "shop.com", Aliases: []string{"shop.net", "shop.org"}}); res.Status != "unchanged" {
				t.Errorf("repeat %s", res.Status)
			}
			// a name another site serves, as its domain or an alias
			if _, err := m.SetAliases(AliasSpec{Domain: "other.com", Aliases: []string{"shop.net"}}); KindOf(err) != KindConflict {
				t.Errorf("taken alias: %v", err)
			}
			if _, err := m.SetAliases(AliasSpec{Domain: "other.com", Aliases: []string{"shop.com"}}); KindOf(err) != KindConflict {
				t.Errorf("site domain as alias: %v", err)
			}
			if _, err := m.Create(CreateSpec{Domain: "shop.net", User: "shopnet"}); KindOf(err) != KindConflict {
				t.Errorf("site for an alias: %v", err)
			}
			// a zone (or anything else) blocks removing an alias
			m.NameInUse = func(n string) ([]string, error) {
				if n == "shop.org" {
					return []string{"its DNS zone"}, nil
				}
				return nil, nil
			}
			if _, err := m.SetAliases(AliasSpec{Domain: "shop.com", Aliases: []string{"shop.net"}}); KindOf(err) != KindConflict || !strings.Contains(err.Error(), "its DNS zone") {
				t.Errorf("in use: %v", err)
			}
			if _, err := m.SetAliases(AliasSpec{Domain: "shop.com", Aliases: []string{"shop.org"}}); err != nil {
				t.Fatal(err)
			}
			// PHP changes keep the aliases
			if _, err := m.Update(UpdateSpec{Domain: "shop.com", PHP: "8.3"}); err != nil {
				t.Fatal(err)
			}
			if b, _ := os.ReadFile(conf); !strings.Contains(string(b), "shop.org www.shop.org") || strings.Contains(string(b), "shop.net") {
				t.Errorf("after update:\n%s", b)
			}
		})
	}
}

func TestAliasesFailedTestRollsBack(t *testing.T) {
	m, host, _ := newManager(t, "nginx")
	m.Create(CreateSpec{Domain: "shop.com", User: "shop"})
	conf, _ := m.confPaths("shop.com")
	before, _ := os.ReadFile(conf)
	host.testFails = true
	if _, err := m.SetAliases(AliasSpec{Domain: "shop.com", Aliases: []string{"shop.net"}}); err == nil {
		t.Fatal("want error")
	}
	after, _ := os.ReadFile(conf)
	if r, _ := m.Get("shop.com"); string(after) != string(before) || len(r.Aliases) != 0 {
		t.Error("not rolled back")
	}
}

func TestAliasesAndCertificates(t *testing.T) {
	m, _, f := withTLS(t, "nginx")
	m.Create(CreateSpec{Domain: "shop.com", User: "shop"})
	conf, _ := m.confPaths("shop.com")
	if _, err := m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true, WWW: true}); err != nil {
		t.Fatal(err)
	}
	// resolvable aliases are added to the certificate; nodns.* is not
	f.obtained = nil
	res, err := m.SetAliases(AliasSpec{Domain: "shop.com", Aliases: []string{"shop.net", "nodns.shop.org"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.obtained) != 1 || strings.Join(f.obtained[0], ",") != "shop.com,www.shop.com,shop.net,www.shop.net" {
		t.Fatalf("obtained %v", f.obtained)
	}
	if !strings.Contains(strings.Join(res.Notes, " "), "nodns.shop.org does not resolve") {
		t.Errorf("notes %v", res.Notes)
	}
	b, _ := os.ReadFile(conf)
	cfg := string(b)
	// the TLS server serves covered aliases; the uncovered one redirects to the site's name
	if !strings.Contains(cfg, "server_name shop.com www.shop.com shop.net www.shop.net;\n\n    ssl_certificate") {
		t.Errorf("TLS names:\n%s", cfg)
	}
	if !strings.Contains(cfg, "server_name nodns.shop.org www.nodns.shop.org;") || !strings.Contains(cfg, "return 301 https://shop.com$request_uri;") {
		t.Errorf("uncovered alias:\n%s", cfg)
	}
	if r, _ := m.Get("shop.com"); strings.Join(r.HTTPS.Names, ",") != "shop.com,www.shop.com,shop.net,www.shop.net" {
		t.Errorf("names %v", r.HTTPS.Names)
	}

	// the CA refuses: aliases still change, the certificate and its names stay
	f.obtained, f.fail = nil, errors.New("rate limited")
	res, err = m.SetAliases(AliasSpec{Domain: "shop.com", Aliases: []string{"shop.net", "shop.io"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(res.Notes, " "), "was not extended to the aliases: rate limited") {
		t.Errorf("notes %v", res.Notes)
	}
	r, _ := m.Get("shop.com")
	if strings.Join(r.Aliases, ",") != "shop.io,shop.net" || strings.Join(r.HTTPS.Names, ",") != "shop.com,www.shop.com,shop.net,www.shop.net" {
		t.Errorf("record %+v %v", r.Aliases, r.HTTPS.Names)
	}
	if info, _ := f.Info("shop.com"); info == nil || strings.Join(info.Names, ",") != "shop.com,www.shop.com,shop.net,www.shop.net" {
		t.Errorf("certificate %+v", info)
	}
	if b, _ := os.ReadFile(conf); !strings.Contains(string(b), "server_name shop.io www.shop.io;") {
		t.Errorf("shop.io must redirect:\n%s", b)
	}

	// removing aliases shrinks the certificate again
	f.fail, f.obtained = nil, nil
	if _, err := m.SetAliases(AliasSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	if len(f.obtained) != 1 || strings.Join(f.obtained[0], ",") != "shop.com,www.shop.com" {
		t.Errorf("obtained %v", f.obtained)
	}
	// re-enabling HTTPS covers the aliases there are
	m.SetAliases(AliasSpec{Domain: "shop.com", Aliases: []string{"shop.net"}})
	f.obtained = nil
	if _, err := m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true, WWW: false, HSTS: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.obtained[0], ",") != "shop.com,shop.net" {
		t.Errorf("obtained %v", f.obtained)
	}
}

func TestRenewalDropsAliasesThatFail(t *testing.T) {
	m, _, f := withTLS(t, "nginx")
	m.Create(CreateSpec{Domain: "shop.com", User: "shop"})
	m.SetAliases(AliasSpec{Domain: "shop.com", Aliases: []string{"shop.net"}})
	if _, err := m.SetHTTPS(HTTPSSpec{Domain: "shop.com", Enable: true, WWW: true}); err != nil {
		t.Fatal(err)
	}
	// the CA refuses shop.net now (its DNS moved away); the site's own names still pass
	f.fail = nil
	issuer := &aliasFailIssuer{fakeIssuer: f}
	m.Certs = issuer
	renewed, failed := m.RenewDue(time.Now().Add(80 * 24 * time.Hour))
	if len(renewed) != 1 || len(failed) != 0 {
		t.Fatalf("renewed %v failed %v", renewed, failed)
	}
	r, _ := m.Get("shop.com")
	if strings.Join(r.HTTPS.Names, ",") != "shop.com,www.shop.com" || !strings.Contains(r.HTTPS.RenewError, "renewed without the aliases") {
		t.Errorf("record %+v", r.HTTPS)
	}
	conf, _ := m.confPaths("shop.com")
	if b, _ := os.ReadFile(conf); !strings.Contains(string(b), "server_name shop.net www.shop.net;") {
		t.Errorf("shop.net must now redirect:\n%s", b)
	}
}

type aliasFailIssuer struct{ *fakeIssuer }

func (a *aliasFailIssuer) Obtain(ctx context.Context, names []string) (*certs.Info, error) {
	for _, n := range names {
		if n == "shop.net" {
			a.obtained = append(a.obtained, names)
			return nil, errors.New("shop.net: connection refused")
		}
	}
	return a.fakeIssuer.Obtain(ctx, names)
}
