package domains

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/execx"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

type fakeHost struct {
	calls      []string
	testFails  bool
	reloadFail bool
	stopped    bool
	fpmFails   bool
	fpmStopped bool
	noFcgi     bool // apache without mod_proxy_fcgi
	noSSL      bool // apache without mod_ssl
	noRewrite  bool // apache without mod_rewrite
}

func (f *fakeHost) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	call := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, call)
	switch {
	case call == "apache2ctl -M":
		if f.noFcgi {
			return []byte("Loaded Modules:\n core_module (static)\n mpm_event_module (shared)\n"), nil
		}
		mods := "Loaded Modules:\n proxy_module (shared)\n proxy_fcgi_module (shared)\n headers_module (shared)\n"
		if !f.noSSL {
			mods += " ssl_module (shared)\n"
		}
		if !f.noRewrite {
			mods += " rewrite_module (shared)\n"
		}
		return []byte(mods), nil
	case strings.HasPrefix(name, "php-fpm") && f.fpmFails:
		return nil, &execx.ExitError{Err: errors.New("exit 78"), Stderr: "ERROR: [pool shop] pm.max_children must be a positive value"}
	case strings.HasPrefix(call, "systemctl is-active") && (strings.Contains(call, "-fpm") || strings.Contains(call, "mycpanel-php")) && f.fpmStopped:
		return []byte("inactive\n"), errors.New("exit 3")
	case strings.HasPrefix(call, "systemctl is-active"):
		if f.stopped {
			return []byte("inactive\n"), errors.New("exit 3")
		}
		return []byte("active\n"), nil
	case strings.HasPrefix(call, "systemctl reload") && f.reloadFail:
		return nil, errors.New("reload failed")
	case (name == "nginx" || name == "apache2ctl") && f.testFails:
		return nil, &execx.ExitError{Err: errors.New("exit 1"), Stderr: "nginx: [emerg] unexpected \"}\""}
	}
	return nil, nil
}

func newManager(t *testing.T, kind string) (*Manager, *fakeHost, string) {
	t.Helper()
	root := t.TempDir()
	web, err := NewWebServer(kind, filepath.Join(root, "etc"))
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(web.AvailableDir, 0o755)
	os.MkdirAll(web.EnabledDir, 0o755)
	os.MkdirAll(filepath.Join(root, "home"), 0o755) // exists on every real host
	os.MkdirAll(filepath.Join(root, "etc", "logrotate.d"), 0o755)
	os.MkdirAll(filepath.Join(root, "var", "log", "mycpanel", "sites"), 0o711) // EnsureLogs, at the agent's start
	for _, v := range []string{"8.2", "8.3"} {
		os.MkdirAll(filepath.Join(root, "etc", "php", v, "fpm", "pool.d"), 0o755)
	}
	host := &fakeHost{}
	m := &Manager{
		Web:          web,
		HomeBase:     filepath.Join(root, "home"),
		StateDir:     filepath.Join(root, "state"),
		BackupDir:    filepath.Join(root, "backups"),
		Users:        &SandboxUsers{File: filepath.Join(root, "passwd"), HomeBase: filepath.Join(root, "home")},
		Run:          host.run,
		Now:          func() time.Time { return time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC) },
		LogrotateDir: filepath.Join(root, "etc", "logrotate.d"),
		PHP: &PHP{Versions: DetectPHP(filepath.Join(root, "etc")), SocketDir: "/run/php", WebGroup: "www-data", MaxChildren: 5,
			ConfDir: filepath.Join(root, "etc", "mycpanel", "php-fpm"), UnitDir: filepath.Join(root, "etc", "systemd", "system")},
	}
	return m, host, root
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func snapshot(t *testing.T, root string) []string {
	var out []string
	filepath.Walk(root, func(p string, _ os.FileInfo, _ error) error {
		out = append(out, strings.TrimPrefix(p, root))
		return nil
	})
	return out
}

func TestDryRunChangesNothing(t *testing.T) {
	m, host, root := newManager(t, "nginx")
	before := snapshot(t, root)

	res, err := m.Create(CreateSpec{Domain: "example.com", User: "examp", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "planned" || len(res.Steps) < 5 || !strings.Contains(res.Config, "server_name example.com www.example.com;") {
		t.Fatalf("bad plan: %+v", res)
	}
	if strings.Join(snapshot(t, root), ",") != strings.Join(before, ",") || len(host.calls) != 0 {
		t.Fatal("dry run must not touch the filesystem or run commands")
	}
}

func TestCreateBuildsTheSite(t *testing.T) {
	m, host, _ := newManager(t, "nginx")

	res, err := m.Create(CreateSpec{Domain: "example.com", User: "examp"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "created" {
		t.Fatalf("status %s", res.Status)
	}
	_, _, docRoot, logDir, conf, link := m.paths("example.com", "examp")
	for _, p := range []string{filepath.Join(docRoot, "index.html"), logDir, conf, link, m.recordPath("example.com")} {
		if !exists(p) {
			t.Errorf("missing %s", p)
		}
	}
	if target, _ := os.Readlink(link); target != conf {
		t.Errorf("symlink points to %q", target)
	}
	if fi, _ := os.Stat(filepath.Join(m.HomeBase, "examp")); fi.Mode().Perm() != 0o711 {
		t.Errorf("home mode %v want 0711", fi.Mode().Perm())
	}
	if ok, _ := m.Users.Exists("examp"); !ok {
		t.Error("user not created")
	}
	got := strings.Join(host.calls, "\n")
	for _, want := range []string{"nginx -t", "systemctl is-active -- nginx.service", "systemctl reload -- nginx.service"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing call %q in:\n%s", want, got)
		}
	}
	if strings.Index(got, "nginx -t") > strings.Index(got, "systemctl reload") {
		t.Error("config must be tested before reload")
	}
	recs, _ := m.List()
	if len(recs) != 1 || !recs[0].CreatedUser || recs[0].WebServer != "nginx" {
		t.Errorf("records %+v", recs)
	}
}

func TestCreateIsIdempotentAndDetectsConflicts(t *testing.T) {
	m, _, _ := newManager(t, "nginx")
	if _, err := m.Create(CreateSpec{Domain: "example.com", User: "examp"}); err != nil {
		t.Fatal(err)
	}
	res, err := m.Create(CreateSpec{Domain: "example.com", User: "examp"})
	if err != nil || res.Status != "unchanged" {
		t.Fatalf("repeat: %+v %v", res, err)
	}
	if _, err := m.Create(CreateSpec{Domain: "example.com", User: "other"}); KindOf(err) != KindConflict {
		t.Fatalf("different owner: %v", err)
	}
}

func TestRefusesToTouchThingsItDidNotCreate(t *testing.T) {
	m, _, _ := newManager(t, "nginx")

	os.WriteFile(filepath.Join(m.Web.AvailableDir, "handmade.com.conf"), []byte("# hand written"), 0o644)
	if _, err := m.Create(CreateSpec{Domain: "handmade.com", User: "handm"}); KindOf(err) != KindConflict {
		t.Errorf("existing config: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(m.Web.AvailableDir, "handmade.com.conf")); string(b) != "# hand written" {
		t.Error("hand-written config was modified")
	}

	m.Users.Create("alice", filepath.Join(m.HomeBase, "alice"))
	if _, err := m.Create(CreateSpec{Domain: "alice.com", User: "alice"}); KindOf(err) != KindConflict {
		t.Errorf("unmanaged existing user: %v", err)
	}

	if _, err := m.Delete(DeleteSpec{Domain: "handmade.com"}); KindOf(err) != KindNotFound {
		t.Errorf("deleting an unmanaged site: %v", err)
	}
}

func TestInvalidInputIsRejectedBeforeAnything(t *testing.T) {
	m, host, root := newManager(t, "nginx")
	before := snapshot(t, root)
	for _, s := range []CreateSpec{
		{Domain: "Example.com", User: "examp"}, {Domain: "example", User: "examp"}, {Domain: "exa_mple.com", User: "examp"},
		{Domain: "-bad.com", User: "examp"}, {Domain: "example.com;", User: "examp"}, {Domain: "example.com\nserver{", User: "examp"},
		{Domain: "127.0.0.1", User: "examp"}, {Domain: "www.example.com", User: "examp"}, {Domain: "../../etc.com", User: "examp"},
		{Domain: strings.Repeat("a", 64) + ".com", User: "examp"},
		{Domain: "example.com", User: "root"}, {Domain: "example.com", User: "ab"}, {Domain: "example.com", User: "1abc"},
		{Domain: "example.com", User: "Exam"}, {Domain: "example.com", User: "a-b-c"}, {Domain: "example.com", User: "../x"},
	} {
		if _, err := m.Create(s); KindOf(err) != KindInvalid {
			t.Errorf("%q/%q: got %v want invalid", s.Domain, s.User, err)
		}
	}
	if len(host.calls) != 0 || strings.Join(snapshot(t, root), ",") != strings.Join(before, ",") {
		t.Fatal("invalid input must not cause any change")
	}
}

func TestFailedConfigTestRollsEverythingBack(t *testing.T) {
	m, host, root := newManager(t, "nginx")
	host.testFails = true
	before := snapshot(t, root)

	_, err := m.Create(CreateSpec{Domain: "example.com", User: "examp"})

	var cte *ConfigTestError
	if !errors.As(err, &cte) || !strings.Contains(cte.Output, "emerg") {
		t.Fatalf("want ConfigTestError, got %v", err)
	}
	if mutate.IsIncomplete(err) {
		t.Fatalf("rollback incomplete: %v", err)
	}
	if ok, _ := m.Users.Exists("examp"); ok {
		t.Error("user must be removed on rollback")
	}
	if strings.Contains(strings.Join(host.calls, "\n"), "systemctl reload") {
		t.Error("must never reload a config that failed its test")
	}
	after := snapshot(t, root)
	// the only allowed leftover is the sandbox's passwd file
	for _, p := range after {
		if !contains(before, p) && !strings.HasSuffix(p, "/passwd") {
			t.Errorf("left behind after rollback: %s", p)
		}
	}
}

func TestFailedReloadRollsBack(t *testing.T) {
	m, host, _ := newManager(t, "nginx")
	host.reloadFail = true

	if _, err := m.Create(CreateSpec{Domain: "example.com", User: "examp"}); err == nil {
		t.Fatal("expected error")
	}
	_, _, _, _, conf, link := m.paths("example.com", "examp")
	if exists(conf) || exists(link) || exists(m.recordPath("example.com")) {
		t.Error("config, link and record must be rolled back")
	}
}

func TestStoppedServerIsNotStartedButReported(t *testing.T) {
	m, host, _ := newManager(t, "apache")
	host.stopped = true

	res, err := m.Create(CreateSpec{Domain: "example.com", User: "examp"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(host.calls, "\n"), "systemctl reload") {
		t.Error("must not reload (or start) a stopped server")
	}
	if len(res.Notes) == 0 || !strings.Contains(res.Notes[0], "not running") {
		t.Errorf("notes %v", res.Notes)
	}
	if !strings.Contains(res.Config, "<VirtualHost *:80>") || !strings.Contains(strings.Join(host.calls, "\n"), "apache2ctl configtest") {
		t.Error("apache config and test command expected")
	}
}

func TestSharedUserAndDelete(t *testing.T) {
	m, _, _ := newManager(t, "nginx")
	if _, err := m.Create(CreateSpec{Domain: "one.com", User: "shared"}); err != nil {
		t.Fatal(err)
	}
	res, err := m.Create(CreateSpec{Domain: "two.com", User: "shared"})
	if err != nil || len(res.Notes) == 0 || !strings.Contains(res.Notes[0], "reusing") {
		t.Fatalf("reuse: %+v %v", res, err)
	}

	// remove_user is refused while another site still uses the account
	res, err = m.Delete(DeleteSpec{Domain: "one.com", RemoveUser: true})
	if err != nil || res.Status != "deleted" || !strings.Contains(strings.Join(res.Notes, " "), "still used by two.com") {
		t.Fatalf("delete one: %+v %v", res, err)
	}
	if ok, _ := m.Users.Exists("shared"); !ok {
		t.Fatal("shared user must survive")
	}
	_, siteOne, _, _, confOne, _ := m.paths("one.com", "shared")
	if exists(confOne) || !exists(siteOne) {
		t.Error("config removed, files kept")
	}
	if entries, _ := os.ReadDir(m.BackupDir); len(entries) != 1 {
		t.Error("config must be backed up before removal")
	}

	// last site: the user and home go too, and that step is last
	res, err = m.Delete(DeleteSpec{Domain: "two.com", RemoveUser: true, DryRun: true})
	if err != nil || !strings.Contains(res.Steps[len(res.Steps)-1], "irreversible") {
		t.Fatalf("plan: %+v %v", res, err)
	}
	if _, err := m.Delete(DeleteSpec{Domain: "two.com", RemoveUser: true}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := m.Users.Exists("shared"); ok || exists(filepath.Join(m.HomeBase, "shared")) {
		t.Error("user and home should be removed")
	}
	if recs, _ := m.List(); len(recs) != 0 {
		t.Errorf("records left: %+v", recs)
	}
}

func TestFailedDeleteRestoresTheSite(t *testing.T) {
	m, host, _ := newManager(t, "nginx")
	if _, err := m.Create(CreateSpec{Domain: "example.com", User: "examp"}); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, conf, link := m.paths("example.com", "examp")
	orig, _ := os.ReadFile(conf)
	host.testFails = true

	if _, err := m.Delete(DeleteSpec{Domain: "example.com", RemoveUser: true}); err == nil {
		t.Fatal("expected error")
	}
	if b, _ := os.ReadFile(conf); string(b) != string(orig) || !exists(link) || !exists(m.recordPath("example.com")) {
		t.Error("config, link and record must be restored")
	}
	if ok, _ := m.Users.Exists("examp"); !ok {
		t.Error("the irreversible step must not run when an earlier step failed")
	}
}

func TestConcurrentCreatesAreSerialised(t *testing.T) {
	m, _, _ := newManager(t, "nginx")
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { _, err := m.Create(CreateSpec{Domain: "race.com", User: "racer"}); errs <- err }()
	}
	e1, e2 := <-errs, <-errs
	if e1 != nil || e2 != nil {
		t.Fatalf("both should succeed (one creates, one is unchanged): %v / %v", e1, e2)
	}
	if recs, _ := m.List(); len(recs) != 1 {
		t.Fatalf("records %+v", recs)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestReusedUserIsRemovedWhicheverSiteIsDeletedLast(t *testing.T) {
	m, _, _ := newManager(t, "nginx")
	m.Create(CreateSpec{Domain: "one.com", User: "shared"})
	m.Create(CreateSpec{Domain: "two.com", User: "shared"})

	// delete the FIRST site last this time
	m.Delete(DeleteSpec{Domain: "two.com", RemoveUser: true})
	if _, err := m.Delete(DeleteSpec{Domain: "one.com", RemoveUser: true}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := m.Users.Exists("shared"); ok {
		t.Fatal("mycpanel-created user must be removed with the last site, in either order")
	}
}

func TestAccountOwningDatabasesIsKept(t *testing.T) {
	m, _, _ := newManager(t, "nginx")
	m.UserInUse = func(u string) ([]string, error) { return []string{"mysql:" + u + "_wp"}, nil }
	m.Create(CreateSpec{Domain: "shop.com", User: "shop"})
	res, err := m.Delete(DeleteSpec{Domain: "shop.com", RemoveUser: true})
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := m.Users.Exists("shop"); !ok {
		t.Fatal("account deleted while it still owns databases")
	}
	if !strings.Contains(strings.Join(res.Notes, " "), "still owns mysql:shop_wp") {
		t.Errorf("notes %v", res.Notes)
	}
}
