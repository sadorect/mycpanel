// Package services reports systemd unit status for an allowlist of units.
// Phase 1 is read-only; start/stop/restart come later behind the same allowlist.
package services

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

var ErrNotAllowed = errors.New("service not in allowlist")

// Runner abstracts command execution so tests need no systemd.
type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

func ExecRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(ee.Stderr) > 0 {
		// Keep the tool's own explanation: it ends up in the audit log (never in the HTTP response).
		msg := strings.TrimSpace(string(ee.Stderr))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		err = fmt.Errorf("%w: %s", err, msg)
	}
	return out, err
}

type Manager struct {
	Allowed map[string]bool
	Run     Runner
	// JournalTimeout bounds one journalctl call; zero means DefaultJournalTimeout.
	JournalTimeout time.Duration
}

func NewManager(allowed []string) *Manager {
	m := &Manager{Allowed: map[string]bool{}, Run: ExecRunner}
	for _, a := range allowed {
		m.Allowed[a] = true
	}
	return m
}

type Status struct {
	Name   string `json:"name"`
	Active string `json:"active"` // active, inactive, failed, unknown...
}

// Status returns systemctl is-active output. A non-zero exit from systemctl
// is normal for inactive units, so only the text is used.
func (m *Manager) Status(name string) (*Status, error) {
	if !m.Allowed[name] {
		return nil, ErrNotAllowed
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Unit name is allowlisted, and passed as a single argv element (no shell).
	out, _ := m.Run(ctx, "systemctl", "is-active", "--", name+".service")
	state := strings.TrimSpace(string(out))
	if state == "" {
		state = "unknown"
	}
	return &Status{Name: name, Active: state}, nil
}
