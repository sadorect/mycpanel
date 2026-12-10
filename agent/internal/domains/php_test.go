package domains

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/execx"
)

// pool finds a site's pool file in whichever account it belongs to.
func pool(m *Manager, domain, v string) string {
	if found, _ := filepath.Glob(filepath.Join(m.PHP.ConfDir, v, "*.d", domain+".conf")); len(found) > 0 {
		return found[0]
	}
	return m.PHP.poolFile(m.PHP.Versions[v], "shop", domain)
}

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
	b, err := os.ReadFile(pool(m, "shop.com", "8.3"))
	if err != nil {
		t.Fatal("pool file missing")
	}
	cfg := string(b)
	for _, want := range []string{"[shop.com]", "user = shop", "group = shop", "listen.group = www-data", "listen.mode = 0660",
		"pm = ondemand", "pm.max_children = 5", "open_basedir] = " + m.home("shop") + ":/usr/share/php", "opcache.enable] = on",
		"/run/php/php8.3-fpm-mycpanel-shop.com.sock", "memory_limit] = 256M", "upload_max_filesize] = 64M", "post_max_size] = 72M", "max_execution_time] = 60", "request_terminate_timeout = 90s", "slowlog = " + m.logDir("shop.com", "shop") + "/php-slow.log"} {
		if !strings.Contains(cfg, want) {
			t.Errorf("pool config missing %q", want)
		}
	}
	if !strings.Contains(res.Config, "fastcgi_pass unix:/run/php/php8.3-fpm-mycpanel-shop.com.sock;") ||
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
	fpmTest, fpmReload, webReload := callIndex(host.calls, "php-fpm8.3 -t"), callIndex(host.calls, "systemctl reload -- mycpanel-php8.3@"), callIndex(host.calls, "systemctl reload -- nginx")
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
	if !strings.Contains(res.Config, `SetHandler "proxy:unix:/run/php/php8.3-fpm-mycpanel-a.com.sock|fcgi://localhost"`) ||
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
	if exists(pool(m, "shop.com", "8.3")) || exists(m.recordPath("shop.com")) {
		t.Error("pool and record must be rolled back")
	}
	if ok, _ := m.Users.Exists("shop"); ok {
		t.Error("user must be rolled back")
	}
	if callIndex(host.calls, "systemctl reload -- nginx") >= 0 {
		t.Error("web server must not be reloaded")
	}
}

func TestAccountMasterIsStartedWhenNotRunning(t *testing.T) {
	m, host, _ := newManager(t, "nginx")
	host.fpmStopped = true
	if _, err := m.Create(CreateSpec{Domain: "shop.com", User: "shop", PHP: "8.3"}); err != nil {
		t.Fatal(err)
	}
	if callIndex(host.calls, "systemctl enable --now -- mycpanel-php8.3@shop.service") < 0 {
		t.Errorf("the account's master must be started: %v", host.calls)
	}
}

func TestEachSiteHasItsOwnPoolRemovedWithIt(t *testing.T) {
	m, host, _ := newManager(t, "nginx")
	m.Create(CreateSpec{Domain: "one.com", User: "shop", PHP: "8.3"})
	if _, err := m.Create(CreateSpec{Domain: "two.com", User: "shop", PHP: "8.3", PHPSettings: &PHPSettings{MemoryMB: 512}}); err != nil {
		t.Fatal(err)
	}
	one, _ := os.ReadFile(pool(m, "one.com", "8.3"))
	two, _ := os.ReadFile(pool(m, "two.com", "8.3"))
	if !strings.Contains(string(one), "memory_limit] = 256M") || !strings.Contains(string(two), "memory_limit] = 512M") || !strings.Contains(string(two), "user = shop") {
		t.Fatalf("sites of one owner need separate pools with their own limits:\n%s\n%s", one, two)
	}

	m.Delete(DeleteSpec{Domain: "one.com"})
	if exists(pool(m, "one.com", "8.3")) || !exists(pool(m, "two.com", "8.3")) {
		t.Fatal("deleting one.com must remove only its pool")
	}

	host.calls = nil
	res, err := m.Delete(DeleteSpec{Domain: "two.com", RemoveUser: true})
	if err != nil {
		t.Fatal(err)
	}
	steps := strings.Join(res.Steps, "\n")
	if exists(pool(m, "two.com", "8.3")) || strings.Index(steps, "remove PHP 8.3 FPM pool") > strings.Index(steps, "delete system user") {
		t.Errorf("pool must be removed before the account (userdel refuses while workers run):\n%s", steps)
	}
}

func TestPHPSettingsFlowIntoPoolAndVhost(t *testing.T) {
	for _, kind := range []string{"nginx", "apache"} {
		m, host, _ := newManager(t, kind)
		m.Create(CreateSpec{Domain: "shop.com", User: "shop", PHP: "8.3"})
		host.calls = nil
		set := &PHPSettings{MemoryMB: 1024, UploadMB: 512, MaxExecSec: 600, MaxChildren: 12}
		_, err := m.Update(UpdateSpec{Domain: "shop.com", PHP: "8.3", PHPSettings: set})
		if err != nil {
			t.Fatal(err)
		}
		p, _ := os.ReadFile(pool(m, "shop.com", "8.3"))
		for _, want := range []string{"memory_limit] = 1024M", "upload_max_filesize] = 512M", "post_max_size] = 520M", "max_execution_time] = 600", "request_terminate_timeout = 630s", "pm.max_children = 12"} {
			if !strings.Contains(string(p), want) {
				t.Errorf("%s pool missing %q", kind, want)
			}
		}
		conf, _ := m.confPaths("shop.com")
		v, _ := os.ReadFile(conf)
		wants := map[string][]string{"nginx": {"client_max_body_size 520m;", "fastcgi_read_timeout 630s;"}, "apache": {"LimitRequestBody 545259520", "ProxyTimeout 630"}}[kind]
		for _, want := range wants {
			if !strings.Contains(string(v), want) {
				t.Errorf("%s vhost missing %q (body limit and timeout must follow PHP)", kind, want)
			}
		}
		if callIndex(host.calls, "php-fpm8.3 -t") < 0 || callIndex(host.calls, "systemctl reload -- mycpanel-php8.3@") < 0 {
			t.Errorf("FPM must be tested and reloaded: %v", host.calls)
		}
		recs, _ := m.List()
		if recs[0].PHPSettings == nil || *recs[0].PHPSettings != *set {
			t.Errorf("record %+v", recs[0].PHPSettings)
		}
		if again, _ := m.Update(UpdateSpec{Domain: "shop.com", PHP: "8.3", PHPSettings: set}); again.Status != "unchanged" {
			t.Errorf("repeat: %s %v", again.Status, again.Steps)
		}
		// nil keeps the settings (e.g. a PHP version switch from an older client)
		m.Update(UpdateSpec{Domain: "shop.com", PHP: "8.2"})
		p, _ = os.ReadFile(pool(m, "shop.com", "8.2"))
		if !strings.Contains(string(p), "memory_limit] = 1024M") || exists(pool(m, "shop.com", "8.3")) {
			t.Errorf("version switch must carry the settings and drop the old pool")
		}
		// all zero = back to defaults
		m.Update(UpdateSpec{Domain: "shop.com", PHP: "8.2", PHPSettings: &PHPSettings{}})
		if recs, _ := m.List(); recs[0].PHPSettings != nil {
			t.Errorf("reset to defaults: %+v", recs[0].PHPSettings)
		}
	}
}

func TestPHPSettingsValidationAndRollback(t *testing.T) {
	m, host, _ := newManager(t, "nginx")
	m.Create(CreateSpec{Domain: "shop.com", User: "shop", PHP: "8.3"})
	for _, bad := range []PHPSettings{{MemoryMB: 8}, {UploadMB: 5000}, {MaxExecSec: 2}, {MaxChildren: 500}, {MaxChildren: -1}} {
		if _, err := m.Update(UpdateSpec{Domain: "shop.com", PHP: "8.3", PHPSettings: &bad}); KindOf(err) != KindInvalid {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	before, _ := os.ReadFile(pool(m, "shop.com", "8.3"))
	host.fpmFails = true
	if _, err := m.Update(UpdateSpec{Domain: "shop.com", PHP: "8.3", PHPSettings: &PHPSettings{MemoryMB: 512}}); err == nil {
		t.Fatal("expected the FPM test failure")
	}
	if after, _ := os.ReadFile(pool(m, "shop.com", "8.3")); string(after) != string(before) {
		t.Error("a failed FPM test must restore the previous pool")
	}
	if recs, _ := m.List(); recs[0].PHPSettings != nil {
		t.Error("record must keep the old settings")
	}
}

func TestPoolFileNotOursIsAConflict(t *testing.T) {
	m, _, _ := newManager(t, "nginx")
	os.MkdirAll(filepath.Dir(pool(m, "shop.com", "8.3")), 0o755)
	os.WriteFile(pool(m, "shop.com", "8.3"), []byte("; hand made"), 0o644)
	if _, err := m.Create(CreateSpec{Domain: "shop.com", User: "shop", PHP: "8.3"}); KindOf(err) != KindConflict {
		t.Fatalf("got %v", err)
	}
	if b, _ := os.ReadFile(pool(m, "shop.com", "8.3")); string(b) != "; hand made" {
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
	if !strings.Contains(string(b), "fastcgi_pass") || !exists(pool(m, "shop.com", "8.3")) || !exists(m.docRoot("shop.com", "shop", "public")) {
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
	if !exists(pool(m, "shop.com", "8.2")) || exists(pool(m, "shop.com", "8.3")) {
		t.Error("pools not switched")
	}

	// PHP off
	if _, err := m.Update(UpdateSpec{Domain: "shop.com", PHP: "", WebDir: ""}); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(conf)
	if strings.Contains(string(b), "fastcgi_pass") || exists(pool(m, "shop.com", "8.2")) {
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
	if exists(pool(m, "shop.com", "8.2")) || !exists(pool(m, "shop.com", "8.3")) {
		t.Error("new pool must be removed and the old one kept")
	}
	if exists(m.docRoot("shop.com", "shop", "public")) {
		t.Error("web dir created by the failed update must be removed")
	}
	if recs, _ := m.List(); recs[0].PHP != "8.3" {
		t.Errorf("record must be restored: %+v", recs[0])
	}
}

func TestMigrateLegacyPerOwnerPools(t *testing.T) {
	m, host, _ := newManager(t, "nginx")
	m.Create(CreateSpec{Domain: "one.com", User: "shop", PHP: "8.3"})
	m.Create(CreateSpec{Domain: "two.com", User: "shop", PHP: "8.3"})
	m.Create(CreateSpec{Domain: "static.com", User: "shop"})
	// simulate a pre-0.8 layout: one shared pool, vhosts on its socket
	v := m.PHP.Versions["8.3"]
	legacy := m.PHP.legacyPoolFile(v, "shop")
	os.WriteFile(legacy, []byte(poolMarker+" - old shared pool\n[shop]\n"), 0o644)
	for _, d := range []string{"one.com", "two.com"} {
		os.Remove(pool(m, d, "8.3"))
		conf, _ := m.confPaths(d)
		b, _ := os.ReadFile(conf)
		os.WriteFile(conf, []byte(strings.ReplaceAll(string(b), "mycpanel-"+d+".sock", "mycpanel-shop.sock")), 0o644)
	}

	host.calls = nil
	res, err := m.MigrateLegacyPools()
	if err != nil || res == nil {
		t.Fatalf("%+v %v", res, err)
	}
	for _, d := range []string{"one.com", "two.com"} {
		conf, _ := m.confPaths(d)
		b, _ := os.ReadFile(conf)
		if !exists(pool(m, d, "8.3")) || !strings.Contains(string(b), "mycpanel-"+d+".sock") {
			t.Errorf("%s not migrated", d)
		}
	}
	if exists(legacy) {
		t.Error("old shared pool left behind")
	}
	if callIndex(host.calls, "systemctl reload -- mycpanel-php8.3@") < 0 || callIndex(host.calls, "systemctl reload -- nginx") < 0 {
		t.Errorf("calls %v", host.calls)
	}
	if again, err := m.MigrateLegacyPools(); again != nil || err != nil {
		t.Errorf("second run must be a no-op: %+v %v", again, err)
	}
}

func TestParseModulesFromRealPHPFPM(t *testing.T) {
	got := ParseModules("[PHP Modules]\nCore\ndate\nPDO\nZend OPcache\n\n[Zend Modules]\nZend OPcache\n")
	if !reflect.DeepEqual(got, []string{"core", "date", "pdo", "zend opcache"}) {
		t.Errorf("%v", got)
	}
	bins, _ := filepath.Glob("/usr/sbin/php-fpm*")
	if len(bins) == 0 {
		t.Skip("php-fpm not installed")
	}
	p := &PHP{Versions: map[string]PHPVersion{"x": {TestCmd: []string{bins[0], "-t"}}}}
	ext := p.Extensions(execx.Exec)["x"]
	if len(ext) < 5 || !contains(ext, "core") {
		t.Errorf("%s -m gave %v", bins[0], ext)
	}
}
