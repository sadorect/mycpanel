package domains

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLogsLiveOutsideTheAccountsHome(t *testing.T) {
	m, _, _ := newManager(t, "nginx")
	if _, err := m.Create(CreateSpec{Domain: "shop.com", User: "shop", PHP: "8.3"}); err != nil {
		t.Fatal(err)
	}
	dir := m.logDir("shop.com", "shop")
	if strings.HasPrefix(dir, m.HomeBase) {
		t.Fatalf("logs in a home: %s", dir)
	}
	fi, err := os.Stat(dir)
	if err != nil || fi.Mode().Perm() != 0o750 {
		t.Fatalf("%v %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "php-error.log")); err != nil {
		t.Error(err) // PHP runs as the account and cannot create it
	}
	conf, _ := m.confPaths("shop.com")
	pool := m.PHP.poolFile(m.PHP.Versions["8.3"], "shop", "shop.com")
	for _, f := range []string{conf, pool} {
		b, _ := os.ReadFile(f)
		if !strings.Contains(string(b), dir+"/") || strings.Contains(string(b), "domains/shop.com/logs") {
			t.Errorf("%s:\n%s", f, b)
		}
	}
	// a later site of the same name does not get to see them
	os.WriteFile(filepath.Join(dir, "access.log"), []byte("visitor\n"), 0o640)
	if _, err := m.Delete(DeleteSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("logs kept after the site: %v", err)
	}
}

func TestRefreshSites(t *testing.T) {
	m, h, _ := newManager(t, "nginx")
	for _, d := range []string{"one.com", "two.com"} {
		if _, err := m.Create(CreateSpec{Domain: d, User: "shop", PHP: "8.3"}); err != nil {
			t.Fatal(err)
		}
	}
	if res, err := m.RefreshSites(); res != nil || err != nil {
		t.Fatalf("nothing to do: %+v %v", res, err)
	}
	// as an older agent wrote it
	conf, _ := m.confPaths("one.com")
	pool := m.PHP.poolFile(m.PHP.Versions["8.3"], "shop", "one.com")
	want, _ := os.ReadFile(conf)
	wantPool, _ := os.ReadFile(pool)
	age := func(b []byte) []byte {
		return []byte(strings.ReplaceAll(string(b), m.logDir("one.com", "shop"), "/home/shop/domains/one.com/logs"))
	}
	os.WriteFile(conf, age(want), 0o644)
	os.WriteFile(pool, age(wantPool), 0o644)
	os.RemoveAll(m.logDir("one.com", "shop"))

	h.testFails = true
	if _, err := m.RefreshSites(); err == nil {
		t.Fatal("want the config test's error")
	}
	if b, _ := os.ReadFile(conf); string(b) != string(age(want)) {
		t.Error("a refused refresh was not undone")
	}
	h.testFails = false
	res, err := m.RefreshSites()
	if err != nil || res == nil || res.Status != "updated" {
		t.Fatalf("%+v %v", res, err)
	}
	if b, _ := os.ReadFile(conf); string(b) != string(want) {
		t.Errorf("vhost:\n%s", b)
	}
	if b, _ := os.ReadFile(pool); string(b) != string(wantPool) {
		t.Errorf("pool:\n%s", b)
	}
	if _, err := os.Stat(m.logDir("one.com", "shop")); err != nil {
		t.Error(err)
	}
	if strings.Contains(strings.Join(res.Steps, "\n"), "two.com") {
		t.Errorf("touched a site that was up to date: %v", res.Steps)
	}
}

func TestSitesAreKeptApart(t *testing.T) {
	v := vhost{Domain: "a.com", DocRoot: "/home/a/domains/a.com/public_html", LogDir: "/var/log/mycpanel/sites/a.com", PHPSocket: "/run/php/a.sock"}
	ng, _ := NewWebServer("nginx", "/etc")
	conf, err := ng.Render(v)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(conf, "disable_symlinks if_not_owner;") {
		t.Error("nginx follows links to other accounts' files")
	}
	// nginx takes the first regex location that matches
	if dot, static := strings.Index(conf, `location ~ /\.(?!well-known)`), strings.Index(conf, "location ~* "); dot < 0 || dot > static {
		t.Error("a static file in a hidden folder would be served")
	}
	ap, _ := NewWebServer("apache", "/etc")
	conf, _ = ap.Render(v)
	if !strings.Contains(conf, "AllowOverride None") || strings.Contains(conf, "AllowOverride A") || !strings.Contains(conf, `(?:.*/)?\.(?!well-known)`) {
		t.Errorf("apache:\n%s", conf)
	}
	ap.Htaccess = true
	conf, _ = ap.Render(v)
	if strings.Contains(conf, "AllowOverride All") || !strings.Contains(conf, "Options=Indexes,MultiViews,SymLinksIfOwnerMatch Nonfatal=Override") {
		t.Errorf("apache with .htaccess:\n%s", conf)
	}
}
