package cron

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

func TestValidateSchedule(t *testing.T) {
	for _, ok := range []string{"* * * * *", "*/5 * * * *", "0 3 * * 1-5", "15,45 8-18/2 1 jan-jun sun", "@daily", "@REBOOT", "0 0 * * 7", "0  0 *  * *"} {
		if err := ValidateSchedule(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "* * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8", "5/2 * * * *", "*/0 * * * *", "10-5 * * * *", "@sometimes", "* * * * * extra", "a b c d e"} {
		if err := ValidateSchedule(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

type fake struct {
	tabs  map[string]string
	calls []string
}

func (f *fake) run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if args[2] == "-l" {
		return []byte(f.tabs[args[1]]), nil
	}
	if args[2] == "-r" {
		delete(f.tabs, args[1])
	}
	return nil, nil
}

func (f *fake) runIn(_ context.Context, stdin, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	f.tabs[args[1]] = stdin
	return nil, nil
}

func newManager(t *testing.T) (*Manager, *fake) {
	f := &fake{tabs: map[string]string{}}
	d := t.TempDir()
	return &Manager{StateDir: filepath.Join(d, "cron"), HomeBase: filepath.Join(d, "home"), Run: f.run, RunIn: f.runIn,
		CronDir: filepath.Join(d, "etc", "cron.d"), ScriptDir: filepath.Join(d, "run"),
		Accounts: func() ([]string, error) { return []string{"shop"}, nil }}, f
}

func TestSetListForget(t *testing.T) {
	m, _ := newManager(t)
	var chgrped []string
	m.Chgrp = func(p, u string) error { chgrped = append(chgrped, p); return nil }
	jobs := []Job{
		{Schedule: "*/5  * * * *", Command: "php artisan schedule:run", Enabled: true},
		{Schedule: "@daily", Command: "date +%F >> backup.log", TimeoutMin: 120, AllowOverlap: true, Enabled: false},
	}
	dry, err := m.Set(SetSpec{User: "shop", Jobs: jobs, DryRun: true})
	if err != nil || exists(m.cronFile("shop")) {
		t.Fatalf("dry run: %+v %v", dry, err)
	}
	res, err := m.Set(SetSpec{User: "shop", Jobs: jobs})
	if err != nil {
		t.Fatal(err)
	}
	tab := read(t, m.cronFile("shop"))
	id0, id1 := res.Jobs[0].ID, res.Jobs[1].ID
	for _, want := range []string{marker, `MAILTO=""`, "*/5 * * * * root systemd-run ", "--uid=shop --gid=shop --slice=mycpanel-shop.slice",
		"RuntimeMaxSec=3600", "RuntimeMaxSec=7200", "#disabled# @daily root", "/bin/sh " + filepath.Join(m.ScriptDir, "shop", id0+".sh")} {
		if !strings.Contains(tab, want) {
			t.Errorf("cron file missing %q:\n%s", want, tab)
		}
	}
	if strings.Contains(tab, "artisan") || strings.Contains(tab, "backup.log") {
		t.Errorf("commands must not be in the root-run cron file:\n%s", tab)
	}
	s0, s1 := read(t, filepath.Join(m.ScriptDir, "shop", id0+".sh")), read(t, filepath.Join(m.ScriptDir, "shop", id1+".sh"))
	if !strings.Contains(s0, "flock -n ") || !strings.Contains(s0, "sh -c 'php artisan schedule:run'") || strings.Contains(s1, "flock") {
		t.Errorf("scripts:\n%s\n%s", s0, s1)
	}
	if fi, _ := os.Stat(filepath.Join(m.ScriptDir, "shop")); fi.Mode().Perm() != 0o750 {
		t.Errorf("script dir mode %v", fi.Mode())
	}
	if fi, _ := os.Stat(m.ScriptDir); fi.Mode().Perm() != 0o711 {
		t.Errorf("scripts root must be traversable: %v", fi.Mode())
	}
	if len(chgrped) != 3 || !strings.HasSuffix(chgrped[1], ".sh") {
		t.Errorf("the account's group must own its dir and scripts: %v", chgrped)
	}
	if len(res.Jobs[0].ID) != 8 || res.Jobs[0].Schedule != "*/5 * * * *" {
		t.Errorf("%+v", res.Jobs[0])
	}
	listed, _ := m.List("shop")
	if len(listed) != 2 || listed[0].ID != res.Jobs[0].ID {
		t.Errorf("list %+v", listed)
	}
	// editing keeps ids
	listed[0].Command = "php artisan queue:work --stop-when-empty"
	res2, _ := m.Set(SetSpec{User: "shop", Jobs: listed[:1]})
	if res2.Jobs[0].ID != res.Jobs[0].ID || exists(filepath.Join(m.ScriptDir, "shop", id1+".sh")) || strings.Contains(read(t, m.cronFile("shop")), id1) {
		t.Errorf("edit: %+v", res2.Jobs)
	}
	for _, bad := range [][]Job{
		{{Schedule: "* * *", Command: "x"}}, {{Schedule: "@daily", Command: "a\nb"}}, {{Schedule: "@daily", Command: ""}},
		{{Schedule: "@daily", Command: "x", TimeoutMin: 5000}}, {{ID: "zz", Schedule: "@daily", Command: "x"}},
	} {
		if _, err := m.Set(SetSpec{User: "shop", Jobs: bad}); domains.KindOf(err) != domains.KindInvalid {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if _, err := m.Set(SetSpec{User: "ghost"}); domains.KindOf(err) != domains.KindNotFound {
		t.Errorf("unknown account: %v", err)
	}
	if err := m.Forget("shop"); err != nil || exists(m.cronFile("shop")) || exists(filepath.Join(m.ScriptDir, "shop")) {
		t.Errorf("forget: %v", err)
	}
	if l, _ := m.List("shop"); len(l) != 0 {
		t.Error("record left")
	}
}

// The generated command line must survive cron's % handling and sh quoting
// unchanged: run it with the real sh, as cron would.
func TestRenderedCommandRunsAsWritten(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("flock not installed")
	}
	m, _ := newManager(t)
	home := filepath.Join(m.HomeBase, "shop")
	os.MkdirAll(filepath.Join(home, "tmp"), 0o700)
	os.MkdirAll(filepath.Join(home, "logs"), 0o750)
	cmd := `printf '%s|%s\n' "it's" "$(date +%Y)" > out.txt; echo "a;b && c" >> out.txt`
	jobs, _ := normalize([]Job{{Schedule: "@daily", Command: cmd, Enabled: true}})
	_, scripts := m.Render("shop", jobs)
	script := filepath.Join(t.TempDir(), "job.sh")
	os.WriteFile(script, []byte(scripts[jobs[0].ID+".sh"]), 0o640)
	if out, err := exec.Command("sh", script).CombinedOutput(); err != nil {
		t.Fatalf("%v %s\n%s", err, out, scripts[jobs[0].ID+".sh"])
	}
	b, _ := os.ReadFile(filepath.Join(home, "out.txt"))
	got := string(b)
	if !strings.HasPrefix(got, "it's|20") || !strings.HasSuffix(got, "a;b && c\n") {
		t.Errorf("command changed on the way: %q", got)
	}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMigrateFromCrontabs(t *testing.T) {
	m, f := newManager(t)
	res, _ := m.Set(SetSpec{User: "shop", Jobs: []Job{{Schedule: "@hourly", Command: "php artisan schedule:run", Enabled: true}}})
	os.Remove(m.cronFile("shop"))
	f.tabs["shop"] = marker + " old crontab\n@hourly cd /home/shop && ...\n"
	moved, err := m.Migrate()
	if err != nil || len(moved) != 1 || f.tabs["shop"] != "" || !strings.Contains(read(t, m.cronFile("shop")), res.Jobs[0].ID) {
		t.Fatalf("%v %v %q", moved, err, f.tabs["shop"])
	}
	// a hand-written crontab is left alone
	f.tabs["shop"] = "0 1 * * * my own thing\n"
	if moved, _ := m.Migrate(); len(moved) != 0 || f.tabs["shop"] == "" {
		t.Error("foreign crontab touched")
	}
}
