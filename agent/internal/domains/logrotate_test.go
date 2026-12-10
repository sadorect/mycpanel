package domains

import (
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLogRotationFollowsTheUsersSites(t *testing.T) {
	m, _, _ := newManager(t, "nginx")
	file := m.logrotateFile("shop")

	m.Create(CreateSpec{Domain: "one.com", User: "shop", PHP: "8.3"})
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal("logrotate config missing")
	}
	for _, want := range []string{"su shop shop", m.home("shop") + "/domains/*/logs/*.log", m.home("shop") + "/logs/*.log", "copytruncate", "maxsize 100M"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %q in\n%s", want, b)
		}
	}
	res, err := m.Create(CreateSpec{Domain: "two.com", User: "shop"})
	if err != nil || strings.Contains(strings.Join(res.Steps, "\n"), "rotate") {
		t.Fatalf("second site must reuse the config: %v %v", res, err)
	}
	m.Delete(DeleteSpec{Domain: "one.com"})
	if !exists(file) {
		t.Fatal("still needed by two.com")
	}
	m.Delete(DeleteSpec{Domain: "two.com"})
	if exists(file) {
		t.Error("must go with the last site")
	}
}

func TestLogRotationConfigNotOursIsAConflict(t *testing.T) {
	m, _, _ := newManager(t, "nginx")
	os.WriteFile(m.logrotateFile("shop"), []byte("/var/log/x { }"), 0o644)
	if _, err := m.Create(CreateSpec{Domain: "one.com", User: "shop"}); KindOf(err) != KindConflict {
		t.Fatalf("got %v", err)
	}
}

func TestFailedCreateRemovesLogRotationConfig(t *testing.T) {
	m, host, _ := newManager(t, "nginx")
	host.testFails = true
	m.Create(CreateSpec{Domain: "one.com", User: "shop"})
	if exists(m.logrotateFile("shop")) {
		t.Error("rolled back create left the logrotate config")
	}
}

func TestBackupsArePrunedPerDomain(t *testing.T) {
	m, _, _ := newManager(t, "nginx")
	clock := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	m.Now = func() time.Time { clock = clock.Add(time.Minute); return clock }
	os.MkdirAll(m.BackupDir, 0o700)
	other := filepath.Join(m.BackupDir, "keep.com-20200101-000000.conf")
	os.WriteFile(other, nil, 0o600)

	for i := 0; i < keepBackups+3; i++ {
		if _, err := m.Create(CreateSpec{Domain: "shop.com", User: "shop"}); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Delete(DeleteSpec{Domain: "shop.com", RemoveUser: true}); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := filepath.Glob(filepath.Join(m.BackupDir, "shop.com-*.conf"))
	if len(got) != keepBackups {
		t.Errorf("kept %d backups, want %d", len(got), keepBackups)
	}
	if !exists(other) {
		t.Error("another domain's backup was pruned")
	}
}

// logrotate -d parses the config without rotating anything.
func TestLogrotateTemplateIsValid(t *testing.T) {
	bin, err := exec.LookPath("logrotate")
	if err != nil {
		if _, e := os.Stat("/usr/sbin/logrotate"); e != nil {
			t.Skip("logrotate not installed")
		}
		bin = "/usr/sbin/logrotate"
	}
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	if g, err := user.LookupGroup(me.Username); err != nil || g.Gid != me.Gid {
		t.Skip("template uses group = user")
	}
	d := t.TempDir()
	m := &Manager{HomeBase: d, LogrotateDir: d}
	os.MkdirAll(filepath.Join(d, me.Username, "domains", "x.com", "logs"), 0o750)
	os.WriteFile(filepath.Join(d, me.Username, "domains", "x.com", "logs", "access.log"), []byte("line\n"), 0o640)
	cfg, _ := m.renderLogrotate(me.Username)
	os.WriteFile(filepath.Join(d, "conf"), []byte(cfg), 0o644)
	out, err := exec.Command(bin, "-d", "-s", filepath.Join(d, "state"), filepath.Join(d, "conf")).CombinedOutput()
	if err != nil || strings.Contains(strings.ToLower(string(out)), "error") {
		t.Fatalf("logrotate rejected the config: %v\n%s\n---\n%s", err, out, cfg)
	}
	if !strings.Contains(string(out), "access.log") {
		t.Errorf("logrotate did not consider the site log:\n%s", out)
	}
}
