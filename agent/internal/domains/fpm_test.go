package domains

import (
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

func TestLastSiteStopsTheAccountMaster(t *testing.T) {
	m, host, _ := newManager(t, "nginx")
	m.Create(CreateSpec{Domain: "one.com", User: "shop", PHP: "8.3"})
	m.Create(CreateSpec{Domain: "two.com", User: "shop", PHP: "8.3"})
	v := m.PHP.Versions["8.3"]
	if b, _ := os.ReadFile(m.PHP.masterFile(v, "shop")); !strings.Contains(string(b), "include = "+m.PHP.poolDir(v, "shop")+"/*.conf") {
		t.Fatalf("master: %s", b)
	}
	if b, _ := os.ReadFile(m.PHP.templateFile(v)); !strings.Contains(string(b), "Slice=mycpanel-%i.slice") {
		t.Fatalf("template: %s", b)
	}
	host.calls = nil
	m.Delete(DeleteSpec{Domain: "one.com"})
	if callIndex(host.calls, "systemctl disable") >= 0 || callIndex(host.calls, "systemctl reload -- mycpanel-php8.3@shop.service") < 0 {
		t.Errorf("another site remains: reload only: %v", host.calls)
	}
	host.calls = nil
	m.Delete(DeleteSpec{Domain: "two.com"})
	if callIndex(host.calls, "systemctl disable --now -- mycpanel-php8.3@shop.service") < 0 || exists(m.PHP.masterFile(v, "shop")) {
		t.Errorf("last site: master stopped and removed: %v", host.calls)
	}
}

func TestMigrateFromTheSharedMaster(t *testing.T) {
	m, host, _ := newManager(t, "nginx")
	m.Create(CreateSpec{Domain: "one.com", User: "shop", PHP: "8.3"})
	v := m.PHP.Versions["8.3"]
	// simulate the 0.8-0.10 layout: the pool inside the distribution's pool.d
	newPool := pool(m, "one.com", "8.3")
	b, _ := os.ReadFile(newPool)
	os.Remove(newPool)
	os.Remove(m.PHP.masterFile(v, "shop"))
	old := m.PHP.distroPoolFile(v, "one.com")
	os.WriteFile(old, b, 0o644)

	if res, err := m.MigrateLegacyPools(); res != nil || err != nil {
		t.Fatalf("the pre-0.8 migration must leave this layout alone: %+v %v", res, err)
	}
	host.calls = nil
	res, err := m.MigrateToAccountMasters()
	if err != nil || res == nil {
		t.Fatalf("%+v %v", res, err)
	}
	if exists(old) || !exists(newPool) || !exists(m.PHP.masterFile(v, "shop")) {
		t.Error("pool not moved")
	}
	shared, start := callIndex(host.calls, "systemctl reload -- php8.3-fpm"), callIndex(host.calls, "systemctl reload -- mycpanel-php8.3@shop")
	if shared < 0 || start < 0 || shared > start {
		t.Errorf("the shared master must let go of the socket before the account's starts:\n%s", strings.Join(host.calls, "\n"))
	}
	if again, err := m.MigrateToAccountMasters(); again != nil || err != nil {
		t.Errorf("second run: %+v %v", again, err)
	}

	// a failing start puts the old pool back
	os.Remove(newPool)
	os.WriteFile(old, b, 0o644)
	host.fpmFails = true
	if _, err := m.MigrateToAccountMasters(); err == nil {
		t.Fatal("expected failure")
	}
	if !exists(old) || exists(newPool) {
		t.Error("old pool must be restored")
	}
}

// The generated master and pool, checked by the real php-fpm; the template
// unit by systemd-analyze.
func TestRealFPMAcceptsTheAccountMaster(t *testing.T) {
	bins, _ := filepath.Glob("/usr/sbin/php-fpm*")
	if len(bins) == 0 {
		t.Skip("php-fpm not installed")
	}
	me, _ := user.Current()
	if g, err := user.LookupGroup(me.Username); err != nil || g.Gid != me.Gid {
		t.Skip("pool template uses group = user")
	}
	d := t.TempDir()
	os.Mkdir(d+"/logs", 0o750)
	p := &PHP{SocketDir: d, WebGroup: me.Username, MaxChildren: 5, ConfDir: d + "/conf"}
	v := PHPVersion{Version: "8.3"}
	os.MkdirAll(p.poolDir(v, me.Username), 0o755)
	cfg, _ := p.renderPool(v, "shop.example.com", me.Username, d, d+"/logs", PHPSettings{})
	os.WriteFile(p.poolFile(v, me.Username, "shop.example.com"), []byte(cfg), 0o644)
	os.WriteFile(p.masterFile(v, me.Username), []byte(p.renderMaster(v, me.Username)), 0o644)
	for _, bin := range bins {
		out, err := exec.Command(bin, "-t", "-y", p.masterFile(v, me.Username)).CombinedOutput()
		if err != nil || !strings.Contains(string(out), "test is successful") {
			t.Errorf("%s: %v\n%s", bin, err, out)
		}
	}

	if _, err := exec.LookPath("systemd-analyze"); err != nil {
		return
	}
	p.BinDir = filepath.Dir(bins[0])
	v.Version = strings.TrimPrefix(filepath.Base(bins[0]), "php-fpm")
	unitDir := t.TempDir()
	unit := filepath.Join(unitDir, "mycpanel-php"+v.Version+"@.service")
	os.WriteFile(unit, []byte(p.renderUnit(v)), 0o644)
	// verify an instance of the template
	inst := filepath.Join(unitDir, "mycpanel-php"+v.Version+"@shop.service")
	os.Symlink(unit, inst)
	out, err := exec.Command("systemd-analyze", "verify", "--man=no", inst).CombinedOutput()
	if err != nil || strings.Contains(string(out), "mycpanel-php") {
		t.Errorf("systemd-analyze: %v\n%s", err, out)
	}
}
