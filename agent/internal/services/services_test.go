package services

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func fake(out string, err error, got *[]string) Runner {
	return func(ctx context.Context, name string, args ...string) ([]byte, error) {
		*got = append([]string{name}, args...)
		return []byte(out), err
	}
}

func TestStatusAllowlistAndArgv(t *testing.T) {
	var argv []string
	m := NewManager([]string{"nginx"})
	m.Run = fake("active\n", nil, &argv)

	st, err := m.Status("nginx")
	if err != nil || st.Active != "active" {
		t.Fatalf("%+v %v", st, err)
	}
	want := []string{"systemctl", "is-active", "--", "nginx.service"}
	if !reflect.DeepEqual(argv, want) {
		t.Errorf("argv %v want %v", argv, want)
	}
	argv = nil
	if _, err := m.Status("nginx; reboot"); err != ErrNotAllowed || argv != nil {
		t.Errorf("non-allowlisted name must be rejected before exec: %v %v", err, argv)
	}
}

func TestLogsArgvFilterAndCaps(t *testing.T) {
	var argv []string
	m := NewManager([]string{"nginx"})
	long := strings.Repeat("x", 5000)
	m.Run = fake("2026-01-01 error: boom\n2026-01-01 info: fine\n"+long+" ERROR\n", nil, &argv)

	lines, err := m.Logs("nginx", 50, 3, "ERROR")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"journalctl", "-u", "nginx.service", "-n", "50", "--no-pager", "-o", "short-iso", "-p", "3"}
	if !reflect.DeepEqual(argv, want) {
		t.Errorf("argv %v want %v", argv, want)
	}
	if len(lines) != 2 || !strings.Contains(lines[0], "boom") {
		t.Errorf("case-insensitive filter failed: %v", lines)
	}
	if len(lines[1]) > maxLineLen+4 {
		t.Errorf("long line not truncated: %d", len(lines[1]))
	}
	for _, a := range argv {
		if strings.Contains(a, "ERROR") {
			t.Error("grep text must never reach the command line")
		}
	}
}

func TestLogsRejectsBadInput(t *testing.T) {
	var argv []string
	m := NewManager([]string{"nginx"})
	m.Run = fake("", nil, &argv)

	cases := []struct {
		name        string
		lines, prio int
		grep        string
		want        error
	}{
		{"sshd", 10, -1, "", ErrNotAllowed},
		{"nginx", 0, -1, "", ErrBadLogQuery},
		{"nginx", MaxLogLines + 1, -1, "", ErrBadLogQuery},
		{"nginx", 10, 8, "", ErrBadLogQuery},
		{"nginx", 10, -1, strings.Repeat("a", 101), ErrBadLogQuery},
	}
	for _, c := range cases {
		if _, err := m.Logs(c.name, c.lines, c.prio, c.grep); err != c.want {
			t.Errorf("%+v: got %v", c, err)
		}
	}
	if argv != nil {
		t.Error("nothing may be executed for rejected input")
	}
}

func TestLogsJournalFailure(t *testing.T) {
	var argv []string
	m := NewManager([]string{"nginx"})
	m.Run = fake("", errors.New("exit 1"), &argv)
	if _, err := m.Logs("nginx", 10, -1, ""); err == nil {
		t.Fatal("expected error when journalctl fails with no output")
	}
}

func TestListIsSorted(t *testing.T) {
	var argv []string
	m := NewManager([]string{"redis", "nginx"})
	m.Run = fake("inactive\n", errors.New("exit 3"), &argv)
	l, err := m.List()
	if err != nil || len(l) != 2 || l[0].Name != "nginx" || l[1].Active != "inactive" {
		t.Fatalf("%+v %v", l, err)
	}
}

func TestLogsTimeoutIsDistinct(t *testing.T) {
	m := NewManager([]string{"nginx"})
	m.JournalTimeout = 20 * time.Millisecond
	m.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		<-ctx.Done() // a stuck journalctl, killed when the deadline passes
		return nil, errors.New("signal: killed")
	}
	if _, err := m.Logs("nginx", 10, -1, ""); err != ErrTimeout {
		t.Fatalf("got %v want ErrTimeout", err)
	}
}
