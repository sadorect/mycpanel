package domains

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func pool(m *Manager, user, v string) string { return m.PHP.poolFile(m.PHP.Versions[v], user) }

func callIndex(calls []string, prefix string) int {
	for i, c := range calls {
		if strings.HasPrefix(c, prefix) {
			return i
		}
	}
	return -1
}

func TestDetectPHP(t *testing.T) {
	m, _, _ := newManager(t, "nginx")
	if got := m.PHPVersions(); !reflect.DeepEqual(got, []string{"8.2", "8.3"}) {
		t.Fatalf("versions %v", got)
	}
	if !versionLess("8.9", "8.10") || versionLess("8.10", "8.9") {
		t.Error("8.10 must sort after 8.9")
	}
}

func TestPHPSiteCreatesAnIsolatedPool(t *testing.T) {
	m, host, _ := newManager(t, "nginx")

	res, err := m.Create(CreateSpec{Domain: "shop.com", User: "shop", PHP: "8.3", WebDir: "public"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(pool(m, "shop", "8.3"))
	if err != nil {
		t.Fatal("pool file missing")
	}
	cfg := string(b)
	for _, want := range []string{"[shop]", "user = shop", "group = shop", "listen.group = www-data", "listen.mode = 0660",
		"pm = ondemand", "pm.max_children = 5", "open_basedir] = " + m.home("shop") + ":/usr/share/php", "opcache.enable] = on",
		"/run/php/php8.3-fpm-mycpanel-shop.sock"} {
		if !strings.Contains(cfg, want) {
			t.Errorf("pool config missing %q", want)
		}
	}
	if !strings.Contains(res.Config, "fastcgi_pass unix:/run/php/php8.3-fpm-mycpanel-shop.sock;") ||
		!strings.Contains(res.Config, "root "+m.home("shop")+"/domains/shop.com/public_html/public;") ||
		!strings.Contains(res.Config, "/index.php?$query_string") {
		t.Errorf("vhost not wired to PHP / web dir:\n%s", res.Config)
	}
	if !exists(filepath.Join(m.docRoot("shop.com", "shop", "public"), "index.php")) {
		t.Error("PHP placeholder missing")
	}
	if fi, err := os.Stat(filepath.Join(m.home("shop"), "tmp")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("private tmp dir: %v %v", fi, err)
	}
	fpmTest, fpmReload, webReload := callIndex(host.calls, "php-fpm8.3 -t"), callIndex(host.calls, "systemctl reload -- php8.3-fpm"), callIndex(host.calls, "systemctl reload -- nginx")
	if !(fpmTest >= 0 && fpmTest < fpmReload && fpmReload < webReload) {
		t.Errorf("order must be: fpm test, fpm reload (socket exists), web reload:\n%s", strings.Join(host.calls, "\n"))
	}
	if recs, _ := m.List(); recs[0].PHP != "8.3" || recs[0].WebDir != "public" {
		t.Errorf("record %+v", recs[0])
	}
}

func TestStaticSitesNeverServePHPSource(t *testing.T) {
	for _, kind := range []string{"nginx", "apache"} {
		m, _, _ := newManager(t, kind)
		res, err := m.Create(CreateSpec{Domain: "static.com", User: "stat", DryRun: true})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res.Config, "PHP is off for this site") || strings.Contains(res.Config, "fastcgi_pass") || strings.Contains(res.Config, "SetHandler") {
			t.Errorf("%s static config must deny .php:\n%s", kind, res.Config)
		}
	}
}

func TestPHPValidation(t *testing.T) {
	m, host, _ := newManager(t, "nginx")
	if _, err := m.Create(CreateSpec{Domain: "a.com", User: "aaa", PHP: "7.4"}); KindOf(err) != KindInvalid || !strings.Contains(err.Error(), "8.2, 8.3") {
		t.Errorf("uninstalled version: %v", err)
	}
	if _, err := m.Create(CreateSpec{Domain: "a.com", User: "aaa", PHP: "8.3; rm"}); KindOf(err) != KindInvalid {
		t.Errorf("garbage version: %v", err)
	}
	for _, d := range []string{"../etc", "/abs", "Public", "a/b/c/d/e", "a//b", "a/"} {
		if _, err := m.Create(CreateSpec{Domain: "a.com", User: "aaa", WebDir: d}); KindOf(err) != KindInvalid {
			t.Errorf("web dir %q: %v", d, err)
		}
	}
	m.PHP = nil
	if _, err := m.Create(CreateSpec{Domain: "a.com", User: "aaa", PHP: "8.3"}); KindOf(err) != KindInvalid {
		t.Errorf("no PHP configured: %v", err)
	}
	if len(host.calls) != 0 {
		t.Errorf("nothing may run for invalid input: %v", host.calls)
	}
}

func TestApacheRefusesPHPWithoutTheFastCGIModule(t *testing.T) {
	m, host, root := newManager(t, "apache")
	host.noFcgi = true
	before := snapshot(t, root)

	_, err := m.Create(CreateSpec{Domain: "a.com", User: "aaa", PHP: "8.3", DryRun: true})
	if KindOf(err) != KindInvalid || !strings.Contains(err.Error(), "proxy_fcgi_module") {
		t.Fatalf("got %v", err)
	}
	if strings.Join(snapshot(t, root), ",") != strings.Join(before, ",") {
		t.Fatal("nothing may change")
	}

	host.noFcgi = false
	res, err := m.Create(CreateSpec{Domain: "a.com", User: "aaa", PHP: "8.3"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Config, "DEFLATE text/html") {
		t.Error("HTML (PHP output) must be compressed")
	}
	if !strings.Contains(res.Config, `SetHandler "proxy:unix:/run/php/php8.3-fpm-mycpanel-aaa.sock|fcgi://localhost"`) ||
		!strings.Contains(res.Config, "<IfModule !mod_proxy_fcgi.c>") {
		t.Errorf("apache PHP config:\n%s", res.Config)
	}
}

func TestFailedFPMTestRollsBackIncludingThePool(t *testing.T) {
	m, host, _ := newManager(t, "nginx")
	host.fpmFails = true

	_, err := m.Create(CreateSpec{Domain: "shop.com", User: "shop", PHP: "8.3"})
	if err == nil || !strings.Contains(err.Error(), "pm.max_children") {
		t.Fatalf("got %v", err)
	}
	if exists(pool(m, "shop", "8.3")) || exists(m.recordPath("shop.com")) {
		t.Error("pool and record must be rolled back")
	}
	if ok, _ := m.Users.Exists("shop"); ok {
		t.Error("user must be rolled back")
	}
	if callIndex(host.calls, "systemctl reload -- nginx") >= 0 {
		t.Error("web server must not be reloaded")
	}
}

func TestStoppedFPMIsAWarningNotSilence(t *testing.T) {
	m, host, _ := newManager(t, "nginx")
	host.fpmStopped = true
	res, err := m.Create(CreateSpec{Domain: "shop.com", User: "shop", PHP: "8.3"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(res.Notes, " "), "WARNING: php8.3-fpm is not running") {
		t.Errorf("notes %v", res.Notes)
	}
}

func TestPoolIsSharedPerUserAndVersionAndCleanedUpWithTheLastSite(t *testing.T) {
	m, host, _ := newManager(t, "nginx")
	m.Create(CreateSpec{Domain: "one.com", User: "shop", PHP: "8.3"})
	res, err := m.Create(CreateSpec{Domain: "two.com", User: "shop", PHP: "8.3"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(res.Steps, "\n"), "FPM pool") {
		t.Errorf("second site must reuse the pool:\n%s", strings.Join(res.Steps, "\n"))
	}

	m.Delete(DeleteSpec{Domain: "one.com"})
	if !exists(pool(m, "shop", "8.3")) {
		t.Fatal("pool still needed by two.com")
	}

	host.calls = nil
	res, err = m.Delete(DeleteSpec{Domain: "two.com", RemoveUser: true})
	if err != nil {
		t.Fatal(err)
	}
	if exists(pool(m, "shop", "8.3")) {
		t.Error("pool must go with the last site")
	}
	steps := strings.Join(res.Steps, "\n")
	if strings.Index(steps, "remove PHP 8.3 FPM pool") > strings.Index(steps, "delete system user") {
		t.Errorf("pool must be removed before the account (userdel refuses while workers run):\n%s", steps)
	}
}

func TestPoolFileNotOursIsAConflict(t *testing.T) {
	m, _, _ := newManager(t, "nginx")
	os.WriteFile(pool(m, "shop", "8.3"), []byte("; hand made"), 0o644)
	if _, err := m.Create(CreateSpec{Domain: "shop.com", User: "shop", PHP: "8.3"}); KindOf(err) != KindConflict {
		t.Fatalf("got %v", err)
	}
	if b, _ := os.ReadFile(pool(m, "shop", "8.3")); string(b) != "; hand made" {
		t.Error("hand-made pool modified")
	}
}

func TestUpdateSwitchesPHPAndWebDir(t *testing.T) {
	m, _, _ := newManager(t, "nginx")
	conf, _ := m.confPaths("shop.com")
	if _, err := m.Create(CreateSpec{Domain: "shop.com", User: "shop"}); err != nil {
		t.Fatal(err)
	}

	// static -> PHP 8.3 with a Laravel-style web dir
	res, err := m.Update(UpdateSpec{Domain: "shop.com", PHP: "8.3", WebDir: "public"})
	if err != nil || res.Status != "updated" {
		t.Fatalf("%+v %v", res, err)
	}
	b, _ := os.ReadFile(conf)
	if !strings.Contains(string(b), "fastcgi_pass") || !exists(pool(m, "shop", "8.3")) || !exists(m.docRoot("shop.com", "shop", "public")) {
		t.Fatal("PHP not enabled / web dir not created")
	}

	// unchanged
	if res, _ := m.Update(UpdateSpec{Domain: "shop.com", PHP: "8.3", WebDir: "public"}); res.Status != "unchanged" {
		t.Errorf("status %s", res.Status)
	}

	// 8.3 -> 8.2: new pool, old pool removed (unused)
	if _, err := m.Update(UpdateSpec{Domain: "shop.com", PHP: "8.2", WebDir: "public"}); err != nil {
		t.Fatal(err)
	}
	if !exists(pool(m, "shop", "8.2")) || exists(pool(m, "shop", "8.3")) {
		t.Error("pools not switched")
	}

	// PHP off
	if _, err := m.Update(UpdateSpec{Domain: "shop.com", PHP: "", WebDir: ""}); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(conf)
	if strings.Contains(string(b), "fastcgi_pass") || exists(pool(m, "shop", "8.2")) {
		t.Error("PHP not turned off cleanly")
	}
	if recs, _ := m.List(); recs[0].PHP != "" || recs[0].WebDir != "" {
		t.Errorf("record %+v", recs[0])
	}
	if _, err := m.Update(UpdateSpec{Domain: "nope.com"}); KindOf(err) != KindNotFound {
		t.Errorf("unknown site: %v", err)
	}
}

func TestFailedUpdateRestoresEverything(t *testing.T) {
	m, host, _ := newManager(t, "nginx")
	m.Create(CreateSpec{Domain: "shop.com", User: "shop", PHP: "8.3"})
	conf, _ := m.confPaths("shop.com")
	orig, _ := os.ReadFile(conf)
	host.testFails = true // the web server rejects the new config

	if _, err := m.Update(UpdateSpec{Domain: "shop.com", PHP: "8.2", WebDir: "public"}); err == nil {
		t.Fatal("expected error")
	}
	b, _ := os.ReadFile(conf)
	if string(b) != string(orig) {
		t.Error("config not restored")
	}
	if exists(pool(m, "shop", "8.2")) || !exists(pool(m, "shop", "8.3")) {
		t.Error("new pool must be removed and the old one kept")
	}
	if exists(m.docRoot("shop.com", "shop", "public")) {
		t.Error("web dir created by the failed update must be removed")
	}
	if recs, _ := m.List(); recs[0].PHP != "8.3" {
		t.Errorf("record must be restored: %+v", recs[0])
	}
}
