// Package services reports and controls systemd units on an allowlist; what
// may be done to each unit is its Policy (control.go).
package services

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/execx"
)

var ErrNotAllowed = errors.New("service not in allowlist")

// Runner is kept as an alias so existing callers keep compiling.
type Runner = execx.Runner

// ExecRunner runs real commands.
var ExecRunner Runner = execx.Exec

type Manager struct {
	Allowed map[string]bool
	// Extra lists units allowed besides Allowed, looked up on each call
	// (units that come and go while the agent runs).
	Extra func() []string
	Run   Runner
	// JournalTimeout bounds one journalctl call; zero means DefaultJournalTimeout.
	JournalTimeout time.Duration
	// Impact describes what stopping/restarting a unit affects (sites,
	// databases), shown in the preview.
	Impact func(unit, action string) []string
}

func NewManager(allowed []string) *Manager {
	m := &Manager{Allowed: map[string]bool{}, Run: ExecRunner}
	for _, a := range allowed {
		m.Allow(a)
	}
	return m
}

// Allow adds a unit to the allowlist (the agent itself is never added).
func (m *Manager) Allow(name string) {
	if name != "" && name != "mycpanel-agent" {
		m.Allowed[name] = true
	}
}

// allowed reports whether name may be queried or controlled.
func (m *Manager) allowed(name string) bool {
	if m.Allowed[name] {
		return true
	}
	if m.Extra != nil && name != "mycpanel-agent" {
		for _, e := range m.Extra() {
			if e == name {
				return true
			}
		}
	}
	return false
}

type Status struct {
	Name   string `json:"name"`
	Active string `json:"active"` // active, inactive, failed, unknown...
}

// Status returns systemctl is-active output. A non-zero exit from systemctl
// is normal for inactive units, so only the text is used.
func (m *Manager) Status(name string) (*Status, error) {
	if !m.allowed(name) {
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
