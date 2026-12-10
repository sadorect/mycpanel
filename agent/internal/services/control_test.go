package services

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/execx"
)

type fakeSystemd struct {
	state       map[string]string
	canReload   map[string]bool
	testFails   bool
	failStartOf string
	calls       []string
}

func (f *fakeSystemd) run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	u := strings.TrimSuffix(args[len(args)-1], ".service")
	switch {
	case name == "journalctl":
		return []byte("Dec 10 nginx[1]: [emerg] bind() to 0.0.0.0:80 failed (98: Address already in use)\n"), nil
	case name != "systemctl":
		if f.testFails {
			return []byte("nginx: [emerg] unknown directive \"servr\""), &execx.ExitError{Err: errors.New("exit 1"), Stderr: "configuration file test failed"}
		}
		return nil, nil
	case args[0] == "show":
		st := f.state[u]
		if st == "" {
			return []byte("LoadState=not-found\nActiveState=inactive\n"), nil
		}
		cr := "no"
		if f.canReload[u] {
			cr = "yes"
		}
		return []byte("ActiveState=" + st + "\nSubState=running\nUnitFileState=enabled\nMainPID=42\nMemoryCurrent=1048576\nCanReload=" + cr + "\nLoadState=loaded\nActiveEnterTimestamp=Wed 2026-12-09 10:00:00 UTC\n"), nil
	case args[0] == "is-active":
		return []byte(f.state[u] + "\n"), nil
	case args[0] == "stop":
		f.state[u] = "inactive"
	case args[0] == "start" || args[0] == "restart":
		if u == f.failStartOf {
			f.state[u] = "failed"
		} else {
			f.state[u] = "active"
		}
	}
	return nil, nil
}

func newControl() (*Manager, *fakeSystemd) {
	f := &fakeSystemd{state: map[string]string{"nginx": "active", "ssh": "active", "mysql": "active", "php8.3-fpm": "active"},
		canReload: map[string]bool{"nginx": true, "ssh": true, "php8.3-fpm": true}}
	m := NewManager([]string{"nginx", "ssh", "mysql", "php8.3-fpm", "mycpanel-agent", "redis-server"})
	m.Run = f.run
	m.Impact = func(unit, action string) []string { return []string{"all 3 site(s) will go offline"} }
	return m, f
}

func kind(err error) int {
	var ae *ActionError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

func TestPolicies(t *testing.T) {
	m, f := newControl()
	if m.Allowed["mycpanel-agent"] {
		t.Error("the agent must never be on the allowlist")
	}
	for _, a := range []string{"stop", "restart", "start"} {
		if _, err := m.Act(ActionSpec{Name: "ssh", Action: a}); kind(err) != 400 {
			t.Errorf("ssh %s must be refused: %v", a, err)
		}
	}
	if res, err := m.Act(ActionSpec{Name: "ssh", Action: "reload"}); err != nil || res.Status != "done" {
		t.Errorf("ssh reload: %v", err)
	}
	if i := strings.Index(strings.Join(f.calls, "\n"), "sshd -t"); i < 0 || i > strings.Index(strings.Join(f.calls, "\n"), "systemctl reload -- ssh") {
		t.Errorf("sshd -t must run before the reload:\n%s", strings.Join(f.calls, "\n"))
	}
	if _, err := m.Act(ActionSpec{Name: "mysql", Action: "reload"}); kind(err) != 400 || !strings.Contains(err.Error(), "use restart") {
		t.Errorf("mysql cannot reload: %v", err)
	}
	if _, err := m.Act(ActionSpec{Name: "nginx", Action: "kill"}); kind(err) != 400 {
		t.Errorf("unknown action: %v", err)
	}
	if _, err := m.Act(ActionSpec{Name: "cron", Action: "stop"}); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("unlisted unit: %v", err)
	}
	if _, err := m.Act(ActionSpec{Name: "redis-server", Action: "stop"}); kind(err) != 400 {
		t.Errorf("not installed: %v", err)
	}
	if !PolicyFor("postgresql@18-main").Critical {
		t.Error("PostgreSQL clusters are critical")
	}
	if p := PolicyFor("php8.3-fpm"); strings.Join(p.Test, " ") != "php-fpm8.3 -t" || !p.Critical {
		t.Errorf("php policy %+v", p)
	}
	if p := PolicyFor("mycpanel-php8.3@shop"); strings.Join(p.Test, " ") != "php-fpm8.3 -t -y /etc/mycpanel/php-fpm/8.3/shop.conf" || !p.Critical {
		t.Errorf("account php policy %+v", p)
	}
	if p := PolicyFor("mycpanel-php8.3@../x"); p.Test != nil || p.Critical {
		t.Errorf("bad name matched %+v", p)
	}
	// units that come and go are allowed through Extra
	m.Extra = func() []string { return []string{"mycpanel-php8.3@shop", "mycpanel-agent"} }
	if !m.allowed("mycpanel-php8.3@shop") || m.allowed("mycpanel-agent") || m.allowed("mycpanel-php8.3@blog") {
		t.Error("Extra allowlist")
	}
	if names := strings.Join(m.Names(), " "); !strings.Contains(names, "mycpanel-php8.3@shop") || strings.Contains(names, "mycpanel-agent") {
		t.Errorf("names %s", names)
	}
}

func TestDryRunShowsStepsAndImpact(t *testing.T) {
	m, f := newControl()
	res, err := m.Act(ActionSpec{Name: "nginx", Action: "restart", DryRun: true})
	if err != nil || res.Status != "planned" || f.state["nginx"] != "active" {
		t.Fatalf("%+v %v", res, err)
	}
	steps := strings.Join(res.Steps, "\n")
	if !strings.Contains(steps, "nginx -t") || !strings.Contains(steps, "systemctl restart nginx.service") || len(res.Impact) != 1 {
		t.Errorf("%+v", res)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "systemctl restart") || strings.HasPrefix(c, "nginx") {
			t.Errorf("dry run executed %q", c)
		}
	}
}

func TestBrokenConfigBlocksRestart(t *testing.T) {
	m, f := newControl()
	f.testFails = true
	_, err := m.Act(ActionSpec{Name: "nginx", Action: "restart"})
	var ae *ActionError
	if !errors.As(err, &ae) || ae.Status != 422 || !strings.Contains(ae.Output, "unknown directive") {
		t.Fatalf("got %v", err)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "systemctl restart") {
			t.Fatal("restarted despite a failed config test")
		}
	}
	// stopping needs no config test
	if _, err := m.Act(ActionSpec{Name: "nginx", Action: "stop"}); err != nil || f.state["nginx"] != "inactive" {
		t.Errorf("stop: %v", err)
	}
}

func TestFailedStartReportsTheJournal(t *testing.T) {
	m, f := newControl()
	f.failStartOf = "nginx"
	_, err := m.Act(ActionSpec{Name: "nginx", Action: "restart"})
	var ae *ActionError
	if !errors.As(err, &ae) || ae.Status != 500 || len(ae.Journal) == 0 || !strings.Contains(ae.Journal[0], "Address already in use") {
		t.Fatalf("got %#v", err)
	}
}

func TestDetails(t *testing.T) {
	m, _ := newControl()
	ds, err := m.Details()
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, d := range ds {
		names = append(names, d.Name)
	}
	if strings.Join(names, ",") != "mysql,nginx,php8.3-fpm,ssh" {
		t.Errorf("only installed units: %v", names)
	}
	for _, d := range ds {
		if d.Name == "mysql" && strings.Contains(strings.Join(d.Policy.Actions, ","), "reload") {
			t.Error("mysql cannot reload: the action must not be offered")
		}
		if d.Name == "nginx" && (d.MainPID != 42 || d.MemoryBytes != 1<<20 || d.Since.IsZero()) {
			t.Errorf("nginx %+v", d)
		}
	}
}
