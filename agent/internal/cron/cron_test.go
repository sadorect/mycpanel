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
		Accounts: func() ([]string, error) { return []string{"shop"}, nil }}, f
}

func TestSetListForget(t *testing.T) {
	m, f := newManager(t)
	jobs := []Job{
		{Schedule: "*/5  * * * *", Command: "php artisan schedule:run", Enabled: true},
		{Schedule: "@daily", Command: "date +%F >> backup.log", TimeoutMin: 120, AllowOverlap: true, Enabled: false},
	}
	dry, err := m.Set(SetSpec{User: "shop", Jobs: jobs, DryRun: true})
	if err != nil || len(f.tabs) != 0 {
		t.Fatalf("dry run: %+v %v", dry, err)
	}
	res, err := m.Set(SetSpec{User: "shop", Jobs: jobs})
	if err != nil {
		t.Fatal(err)
	}
	tab := f.tabs["shop"]
	for _, want := range []string{marker, `MAILTO=""`, "*/5 * * * * cd ", "flock -n ", "timeout 3600 sh -c 'php artisan schedule:run'", "timeout 7200", `+\%F`, "#disabled# @daily", "/logs/cron.log' 2>&1"} {
		if !strings.Contains(tab, want) {
			t.Errorf("crontab missing %q:\n%s", want, tab)
		}
	}
	if strings.Count(tab, "flock") != 1 {
		t.Error("AllowOverlap job must not use flock")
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
	if res2.Jobs[0].ID != res.Jobs[0].ID || strings.Contains(f.tabs["shop"], "backup.log") {
		t.Errorf("edit: %+v\n%s", res2.Jobs, f.tabs["shop"])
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
	if err := m.Forget("shop"); err != nil || f.tabs["shop"] != "" {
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
	tab := m.Render("shop", jobs)
	line := strings.Split(strings.TrimSpace(tab), "\n")
	cronLine := line[len(line)-1]
	shell := strings.TrimPrefix(cronLine, "@daily ")
	shell = strings.ReplaceAll(shell, `\%`, "%") // what cron does before running it
	if out, err := exec.Command("sh", "-c", shell).CombinedOutput(); err != nil {
		t.Fatalf("%v %s\n%s", err, out, cronLine)
	}
	b, _ := os.ReadFile(filepath.Join(home, "out.txt"))
	got := string(b)
	if !strings.HasPrefix(got, "it's|20") || !strings.HasSuffix(got, "a;b && c\n") {
		t.Errorf("command changed on the way: %q", got)
	}
}
