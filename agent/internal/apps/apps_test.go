package apps

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

// host simulates systemctl and journalctl; units it was told to start are
// "active/running" unless failing names them.
type host struct {
	mu      sync.Mutex
	calls   []string
	active  map[string]bool
	failing map[string]bool
}

func (h *host) run(_ context.Context, name string, args ...string) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	call := name + " " + strings.Join(args, " ")
	h.calls = append(h.calls, call)
	last := args[len(args)-1]
	switch {
	case name == "apache2ctl":
		return []byte("Loaded Modules:\n proxy_module (shared)\n proxy_fcgi_module (shared)\n proxy_http_module (shared)\n headers_module (shared)\n"), nil
	case name == "journalctl":
		return []byte("2026-12-11T10:00:00+0000 host app[1]: listening\n2026-12-11T10:00:01+0000 host app[1]: panic: no database\n"), nil
	case name == "systemctl" && args[0] == "is-active":
		if strings.HasPrefix(last, "mycpanel-app-") {
			if h.active[last] {
				return []byte("active\n"), nil
			}
			return []byte("inactive\n"), errors.New("exit 3")
		}
		return []byte("active\n"), nil
	case name == "systemctl" && args[0] == "show":
		var out []string
		for i, a := range args {
			if a != "--" {
				continue
			}
			for _, u := range args[i+1:] {
				st, sub, restarts := "inactive", "dead", "0"
				if h.active[u] {
					st, sub = "active", "running"
				}
				if h.failing[u] {
					st, sub, restarts = "activating", "auto-restart", "3"
				}
				out = append(out, "Id="+u+"\nActiveState="+st+"\nSubState="+sub+"\nMainPID=4242\nNRestarts="+restarts+"\nActiveEnterTimestamp=@1781172000\nMemoryCurrent=[not set]")
			}
		}
		return []byte(strings.Join(out, "\n\n") + "\n"), nil
	case name == "systemctl" && (args[0] == "restart" || args[0] == "start"):
		h.active[last] = true
	case name == "systemctl" && args[0] == "disable" && args[1] == "--now":
		delete(h.active, last)
	}
	return nil, nil
}

func (h *host) did(sub string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range h.calls {
		if strings.Contains(c, sub) {
			return true
		}
	}
	return false
}

type rig struct {
	m    *Manager
	dm   *domains.Manager
	h    *host
	root string
}

func newRig(t *testing.T, kind string) *rig {
	t.Helper()
	root := t.TempDir()
	web, err := domains.NewWebServer(kind, filepath.Join(root, "etc"))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{web.AvailableDir, web.EnabledDir, "home", "etc/logrotate.d", "etc/php/8.3/fpm/pool.d", "etc/systemd/system"} {
		if !filepath.IsAbs(d) {
			d = filepath.Join(root, d)
		}
		os.MkdirAll(d, 0o755)
	}
	h := &host{active: map[string]bool{}, failing: map[string]bool{}}
	dm := &domains.Manager{
		Web: web, HomeBase: filepath.Join(root, "home"), StateDir: filepath.Join(root, "state"), BackupDir: filepath.Join(root, "backups"),
		Users: &domains.SandboxUsers{File: filepath.Join(root, "passwd"), HomeBase: filepath.Join(root, "home")},
		Run:   h.run, LogrotateDir: filepath.Join(root, "etc", "logrotate.d"),
		Now: func() time.Time { return time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC) },
		PHP: &domains.PHP{Versions: domains.DetectPHP(filepath.Join(root, "etc")), SocketDir: "/run/php", WebGroup: "www-data", MaxChildren: 5,
			ConfDir: filepath.Join(root, "etc", "mycpanel", "php-fpm"), UnitDir: filepath.Join(root, "etc", "systemd", "system")},
	}
	if _, err := dm.Create(domains.CreateSpec{Domain: "shop.com", User: "shop", PHP: "8.3", WebDir: "public"}); err != nil {
		t.Fatal(err)
	}
	rec, _ := dm.Get("shop.com")
	os.MkdirAll(filepath.Join(dm.SiteDir(*rec), "app"), 0o755)
	m := &Manager{StateDir: filepath.Join(root, "state", "apps"), UnitDir: filepath.Join(root, "etc", "systemd", "system"),
		EnvDir: filepath.Join(root, "etc", "mycpanel", "apps"), Sites: dm, Run: h.run,
		PortFree: func(p int) bool { return p != PortMin }, // something else listens on the first port
		Now:      func() time.Time { return time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC) }}
	return &rig{m: m, dm: dm, h: h, root: root}
}

func (r *rig) vhost(t *testing.T) string {
	b, err := os.ReadFile(filepath.Join(r.dm.Web.AvailableDir, "shop.com.conf"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (r *rig) artisan(t *testing.T) {
	rec, _ := r.dm.Get("shop.com")
	os.WriteFile(filepath.Join(r.dm.SiteDir(*rec), "public_html", "artisan"), []byte("<?php"), 0o644)
}

func on(b bool) *bool { return &b }

func TestACustomAppServesTheWholeSite(t *testing.T) {
	for _, kind := range []string{"nginx", "apache"} {
		t.Run(kind, func(t *testing.T) {
			r := newRig(t, kind)
			before := r.vhost(t)
			spec := SetSpec{Domain: "shop.com", Name: "api", Command: `./target/release/api --greeting "100% $HOME"`, Dir: "app", Path: "/",
				Env: map[string]string{"DATABASE_URL": `postgres://shop:p"w@localhost/shop`}}

			dry := spec
			dry.DryRun = true
			res, err := r.m.Set(dry)
			if err != nil || res.Status != "planned" || len(res.Steps) < 4 {
				t.Fatalf("%+v %v", res, err)
			}
			if r.vhost(t) != before || len(r.h.calls) > 0 && r.h.did("restart") {
				t.Fatal("dry run changed something")
			}

			res, err = r.m.Set(spec)
			if err != nil || res.Status != "created" {
				t.Fatalf("%+v %v", res, err)
			}
			a := res.App
			if a.Port != PortMin+1 || a.Unit != "mycpanel-app-shop.com_api.service" {
				t.Fatalf("port %d unit %s", a.Port, a.Unit)
			}
			unit, _ := os.ReadFile(filepath.Join(r.m.UnitDir, a.Unit))
			for _, want := range []string{"User=shop\n", "Group=shop\n", "Slice=mycpanel-shop.slice\n", "Restart=always\n",
				`ExecStart="/bin/sh" "-c" "exec ./target/release/api --greeting \"100%% $$HOME\""`,
				"WorkingDirectory=" + r.root + "/home/shop/domains/shop.com/app\n", "NoNewPrivileges=yes"} {
				if !strings.Contains(string(unit), want) {
					t.Errorf("unit lacks %q:\n%s", want, unit)
				}
			}
			envPath := filepath.Join(r.m.EnvDir, "mycpanel-app-shop.com_api.env")
			env, _ := os.ReadFile(envPath)
			if fi, _ := os.Stat(envPath); fi == nil || fi.Mode().Perm() != 0o600 {
				t.Errorf("env file mode %v", fi)
			}
			if !strings.Contains(string(env), "PORT=20001\nHOST=127.0.0.1\n") || !strings.Contains(string(env), `DATABASE_URL="postgres://shop:p\"w@localhost/shop"`) {
				t.Errorf("env:\n%s", env)
			}
			if !r.h.did("systemctl enable -- mycpanel-app-shop.com_api.service") || !r.h.did("systemctl restart -- mycpanel-app-shop.com_api.service") {
				t.Errorf("not started: %v", r.h.calls)
			}
			v := r.vhost(t)
			want := "proxy_pass http://127.0.0.1:20001;"
			if kind == "apache" {
				want = `ProxyPass "/" "http://127.0.0.1:20001/" upgrade=websocket`
			}
			if !strings.Contains(v, want) {
				t.Errorf("vhost lacks %q:\n%s", want, v)
			}
			if rec, _ := r.dm.Get("shop.com"); len(rec.Proxies) != 1 || rec.Proxies[0].Port != 20001 || rec.Proxies[0].App != "api" {
				t.Errorf("site record %+v", rec.Proxies)
			}

			list, err := r.m.List(context.Background(), "shop.com", "")
			if err != nil || len(list) != 1 || list[0].Status == nil || list[0].Status.State != "active" || list[0].Status.PID != 4242 || list[0].Status.Since != 1781172000 {
				t.Fatalf("%+v %v", list, err)
			}
			if again, _ := r.m.Set(spec); again.Status != "unchanged" {
				t.Errorf("repeat: %s", again.Status)
			}

			// stopping an app that serves the site is refused; deleting it gives the site back
			if _, err := r.m.Action(ActionSpec{Domain: "shop.com", Name: "api", Action: "stop"}); domains.KindOf(err) != domains.KindConflict {
				t.Errorf("stop: %v", err)
			}
			if _, err := r.m.Delete(DeleteSpec{Domain: "shop.com", Name: "api"}); err != nil {
				t.Fatal(err)
			}
			if r.vhost(t) != before {
				t.Errorf("vhost not restored:\n%s", r.vhost(t))
			}
			if _, err := os.Stat(filepath.Join(r.m.UnitDir, a.Unit)); err == nil {
				t.Error("unit left behind")
			}
			if _, err := os.Stat(envPath); err == nil {
				t.Error("env file left behind")
			}
			if list, _ := r.m.List(context.Background(), "", ""); len(list) != 0 {
				t.Errorf("still listed: %+v", list)
			}
		})
	}
}

func TestLaravelProcesses(t *testing.T) {
	r := newRig(t, "nginx")
	if _, err := r.m.Set(SetSpec{Domain: "shop.com", Name: "queue", Kind: LaravelQueue}); err == nil || !strings.Contains(err.Error(), "no Laravel project") {
		t.Fatalf("without artisan: %v", err)
	}
	r.artisan(t)
	if _, err := r.m.Set(SetSpec{Domain: "shop.com", Name: "queue", Kind: LaravelQueue, Path: "/q"}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("a queue worker with a path: %v", err)
	}
	if _, err := r.m.Set(SetSpec{Domain: "shop.com", Name: "queue", Kind: LaravelQueue, Command: "--queue=high;rm"}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("bad argument: %v", err)
	}
	q, err := r.m.Set(SetSpec{Domain: "shop.com", Name: "queue", Kind: LaravelQueue, Command: " --queue=high,default  --timeout=90 "})
	if err != nil {
		t.Fatal(err)
	}
	if q.App.Port != 0 || q.App.Command != "--queue=high,default --timeout=90" {
		t.Errorf("%+v", q.App)
	}
	unit, _ := os.ReadFile(filepath.Join(r.m.UnitDir, q.App.Unit))
	if !strings.Contains(string(unit), `ExecStart="/usr/bin/php8.3" "artisan" "queue:work" "--sleep=3" "--tries=3" "--max-time=3600" "--queue=high,default" "--timeout=90"`) {
		t.Errorf("unit:\n%s", unit)
	}

	rv, err := r.m.Set(SetSpec{Domain: "shop.com", Name: "reverb", Kind: LaravelReverb, Path: "/app/"})
	if err != nil {
		t.Fatal(err)
	}
	oc, err := r.m.Set(SetSpec{Domain: "shop.com", Name: "octane", Kind: LaravelOctane, Command: "--server=frankenphp --workers=4", Path: "/", MemoryMB: 512})
	if err != nil {
		t.Fatal(err)
	}
	if rv.App.Path != "/app" || rv.App.Port != 20001 || oc.App.Port != 20002 {
		t.Errorf("reverb %+v octane %+v", rv.App, oc.App)
	}
	unit, _ = os.ReadFile(filepath.Join(r.m.UnitDir, oc.App.Unit))
	if !strings.Contains(string(unit), `"octane:start" "--host=127.0.0.1" "--port=20002" "--server=frankenphp" "--workers=4"`) || !strings.Contains(string(unit), "MemoryMax=512M") {
		t.Errorf("octane unit:\n%s", unit)
	}
	v := r.vhost(t)
	reverb, root := strings.Index(v, "location ^~ /app/ {"), strings.Index(v, "proxy_pass http://127.0.0.1:20002;")
	if reverb < 0 || root < 0 || !strings.Contains(v, "location = /app {") || !strings.Contains(v, "proxy_pass http://127.0.0.1:20001;") {
		t.Fatalf("vhost:\n%s", v)
	}
	if strings.Contains(v, "fastcgi_pass") {
		t.Error("with Octane serving the site, PHP-FPM is not used for it")
	}
	if _, err := r.m.Set(SetSpec{Domain: "shop.com", Name: "other", Command: "./x", Path: "/app"}); domains.KindOf(err) != domains.KindConflict {
		t.Errorf("same path twice: %v", err)
	}

	// stop and start the queue worker
	res, err := r.m.Action(ActionSpec{Domain: "shop.com", Name: "queue", Action: "stop"})
	if err != nil || res.Status != "stopped" || !r.h.did("systemctl disable --now -- mycpanel-app-shop.com_queue.service") {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := r.m.Action(ActionSpec{Domain: "shop.com", Name: "queue", Action: "restart"}); domains.KindOf(err) != domains.KindConflict {
		t.Errorf("restart of a stopped app: %v", err)
	}
	if res, err := r.m.Action(ActionSpec{Domain: "shop.com", Name: "queue", Action: "start"}); err != nil || res.Status != "started" {
		t.Fatalf("%+v %v", res, err)
	}
	logs, err := r.m.Logs(context.Background(), "shop.com", "queue", 50)
	if err != nil || len(logs) != 2 || !r.h.did("journalctl -u mycpanel-app-shop.com_queue.service -n 50") {
		t.Errorf("%v %v", logs, err)
	}

	// a new PHP version restarts the Laravel processes with it; PHP off is refused
	os.MkdirAll(filepath.Join(r.root, "etc/php/8.4/fpm/pool.d"), 0o755)
	r.dm.PHP.Versions = domains.DetectPHP(filepath.Join(r.root, "etc"))
	r.dm.SiteSteps = r.m.SiteSteps
	if _, err := r.dm.Update(domains.UpdateSpec{Domain: "shop.com", PHP: "", WebDir: "public"}); domains.KindOf(err) != domains.KindConflict || !strings.Contains(err.Error(), "octane, queue, reverb") {
		t.Errorf("PHP off: %v", err)
	}
	if _, err := r.dm.Update(domains.UpdateSpec{Domain: "shop.com", PHP: "8.4", WebDir: "public"}); err != nil {
		t.Fatal(err)
	}
	unit, _ = os.ReadFile(filepath.Join(r.m.UnitDir, q.App.Unit))
	if !strings.Contains(string(unit), `"/usr/bin/php8.4" "artisan" "queue:work"`) {
		t.Errorf("queue unit after PHP 8.4:\n%s", unit)
	}

	// deleting the site removes its apps
	r.dm.DomainRemoveSteps = r.m.RemovalSteps
	if _, err := r.dm.Delete(domains.DeleteSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	left, _ := filepath.Glob(filepath.Join(r.m.UnitDir, "mycpanel-app-*"))
	envs, _ := filepath.Glob(filepath.Join(r.m.EnvDir, "*"))
	if len(left)+len(envs) != 0 {
		t.Errorf("left behind: %v %v", left, envs)
	}
	if b, _ := os.ReadFile(r.m.statePath()); strings.Contains(string(b), "shop.com") {
		t.Errorf("state: %s", b)
	}
}

func TestAnAppThatDoesNotStayUpIsRolledBack(t *testing.T) {
	r := newRig(t, "nginx")
	before := r.vhost(t)
	r.m.StartCheck = time.Millisecond
	r.h.failing["mycpanel-app-shop.com_api.service"] = true
	_, err := r.m.Set(SetSpec{Domain: "shop.com", Name: "api", Command: "./api", Path: "/"})
	if err == nil || !strings.Contains(err.Error(), "did not stay running (activating/auto-restart)") || !strings.Contains(err.Error(), "panic: no database") {
		t.Fatalf("%v", err)
	}
	if r.vhost(t) != before {
		t.Error("vhost changed")
	}
	if left, _ := filepath.Glob(filepath.Join(r.m.UnitDir, "mycpanel-app-*")); len(left) != 0 {
		t.Errorf("unit left: %v", left)
	}
	if !r.h.did("systemctl disable --now -- mycpanel-app-shop.com_api.service") {
		t.Error("not stopped on rollback")
	}
	if rec, _ := r.dm.Get("shop.com"); len(rec.Proxies) != 0 {
		t.Error("proxy kept")
	}
	if list, _ := r.m.List(context.Background(), "", ""); len(list) != 0 {
		t.Errorf("recorded: %+v", list)
	}
}

func TestBadSpecs(t *testing.T) {
	r := newRig(t, "nginx")
	for name, spec := range map[string]SetSpec{
		"name":         {Name: "Api", Command: "./a"},
		"no command":   {Name: "api"},
		"newline":      {Name: "api", Command: "./a\nExecStartPre=/bin/evil"},
		"dir escape":   {Name: "api", Command: "./a", Dir: "../other"},
		"dir abs":      {Name: "api", Command: "./a", Dir: "/etc"},
		"dir space":    {Name: "api", Command: "./a", Dir: "my app"},
		"dir missing":  {Name: "api", Command: "./a", Dir: "nope"},
		"reserved env": {Name: "api", Command: "./a", Env: map[string]string{"PORT": "80"}},
		"env name":     {Name: "api", Command: "./a", Env: map[string]string{"A-B": "1"}},
		"env newline":  {Name: "api", Command: "./a", Env: map[string]string{"A": "1\nB=2"}},
		"path":         {Name: "api", Command: "./a", Path: "/../x"},
		"well-known":   {Name: "api", Command: "./a", Path: "/.well-known"},
		"memory":       {Name: "api", Command: "./a", MemoryMB: 5},
		"kind":         {Name: "api", Kind: "rails", Command: "./a"},
		"stopped path": {Name: "api", Command: "./a", Path: "/", Enabled: on(false)},
	} {
		spec.Domain = "shop.com"
		if _, err := r.m.Set(spec); domains.KindOf(err) != domains.KindInvalid {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := r.m.Set(SetSpec{Domain: "nope.com", Name: "api", Command: "./a"}); domains.KindOf(err) != domains.KindNotFound {
		t.Errorf("unknown site: %v", err)
	}
	if _, err := r.m.Set(SetSpec{Domain: "shop.com", Name: "q", Kind: LaravelQueue}); err == nil {
		t.Error("artisan check missing")
	}
	if len(r.h.calls) > 0 && r.h.did("restart") {
		t.Error("something was started")
	}
}

// A vhost written by an older agent is brought up to date by saving the app
// again, without touching the app itself.
func TestSavingAnAppAgainRefreshesAnOutdatedVhost(t *testing.T) {
	for _, kind := range []string{"nginx", "apache"} {
		t.Run(kind, func(t *testing.T) {
			r := newRig(t, kind)
			spec := SetSpec{Domain: "shop.com", Name: "api", Command: "./api", Dir: "app", Path: "/"}
			if _, err := r.m.Set(spec); err != nil {
				t.Fatal(err)
			}
			want := r.vhost(t)
			path := filepath.Join(r.dm.Web.AvailableDir, "shop.com.conf")
			old := strings.Replace(want, "X-Forwarded-Proto", "X-Old-Header", 1)
			os.WriteFile(path, []byte(old), 0o644)
			r.h.calls = nil

			dry := spec
			dry.DryRun = true
			if res, err := r.m.Set(dry); err != nil || res.Status != "planned" || len(res.Steps) == 0 || r.vhost(t) != old {
				t.Fatalf("dry run: %+v %v", res, err)
			}
			if res, err := r.m.Set(spec); err != nil || res.Status != "updated" {
				t.Fatalf("%+v %v", res, err)
			}
			if r.vhost(t) != want {
				t.Error("the vhost is still the old one")
			}
			if r.h.did("systemctl restart") {
				t.Errorf("the app was restarted: %v", r.h.calls)
			}
			if res, _ := r.m.Set(spec); res.Status != "unchanged" {
				t.Errorf("then: %s", res.Status)
			}
		})
	}
}
