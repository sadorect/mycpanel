package services

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	MaxLogLines = 500
	maxLineLen  = 2000
	maxGrepLen  = 100
	// Cold reads of a multi-GB journal can take many seconds.
	DefaultJournalTimeout = 20 * time.Second
)

var (
	ErrBadLogQuery = errors.New("invalid log query")
	ErrTimeout     = errors.New("log read timed out")
)

// Names returns the allowlisted unit names, sorted.
func (m *Manager) Names() []string {
	out := make([]string, 0, len(m.Allowed))
	for n := range m.Allowed {
		out = append(out, n)
	}
	if m.Extra != nil {
		for _, n := range m.Extra() {
			if !m.Allowed[n] && n != "mycpanel-agent" {
				out = append(out, n)
			}
		}
	}
	sort.Strings(out)
	return out
}

// List returns the status of every allowlisted unit.
func (m *Manager) List() ([]Status, error) {
	var out []Status
	for _, n := range m.Names() {
		st, err := m.Status(n)
		if err != nil {
			return nil, err
		}
		out = append(out, *st)
	}
	return out, nil
}

// Logs returns the last `lines` journal lines of an allowlisted unit.
// priority < 0 means "any"; otherwise 0..7 (journalctl -p).
// grep is a case-insensitive substring filter applied here, never passed to
// journalctl, so it cannot influence the command line.
func (m *Manager) Logs(name string, lines, priority int, grep string) ([]string, error) {
	if !m.allowed(name) {
		return nil, ErrNotAllowed
	}
	if lines < 1 || lines > MaxLogLines || priority > 7 || len(grep) > maxGrepLen {
		return nil, ErrBadLogQuery
	}
	args := []string{"-u", name + ".service", "-n", strconv.Itoa(lines), "--no-pager", "-o", "short-iso"}
	if priority >= 0 {
		args = append(args, "-p", strconv.Itoa(priority))
	}
	timeout := m.JournalTimeout
	if timeout <= 0 {
		timeout = DefaultJournalTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := m.Run(ctx, "journalctl", args...)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, ErrTimeout
	}
	if err != nil && len(out) == 0 {
		return nil, fmt.Errorf("journalctl failed: %w", err)
	}

	needle := strings.ToLower(grep)
	res := []string{}
	for _, l := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if l == "" {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(l), needle) {
			continue
		}
		if len(l) > maxLineLen {
			l = l[:maxLineLen] + "…"
		}
		res = append(res, l)
	}
	return res, nil
}
