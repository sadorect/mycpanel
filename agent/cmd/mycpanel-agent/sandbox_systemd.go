package main

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/execx"
)

// sandboxSystemd lets service control be tried in --sandbox mode without
// touching the real system: start/stop/restart/reload are simulated, while
// status (state, PID, memory, uptime, whether a unit can reload) is read
// from the real systemd, read-only, until a simulated action changes the
// state. Journals of units with simulated actions are simulated too.
type sandboxSystemd struct {
	real  func(ctx context.Context, name string, args ...string) ([]byte, error)
	mu    sync.Mutex
	state map[string]string
	since map[string]time.Time
	log   map[string][]string
}

func newSandboxSystemd() *sandboxSystemd {
	return &sandboxSystemd{real: execx.Exec, state: map[string]string{}, since: map[string]time.Time{}, log: map[string][]string{}}
}

func (s *sandboxSystemd) unit(arg string) string { return strings.TrimSuffix(arg, ".service") }

// simulated reports the state a simulated action left u in, if any.
func (s *sandboxSystemd) simulated(u string) (string, bool) {
	st, ok := s.state[u]
	return st, ok
}

// realShow reads u's properties from the real systemd (read-only).
func (s *sandboxSystemd) realShow(ctx context.Context, args []string) map[string]string {
	props := map[string]string{}
	out, err := s.real(ctx, "systemctl", args...)
	if err != nil {
		return props
	}
	for _, l := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			props[k] = v
		}
	}
	return props
}

func (s *sandboxSystemd) note(u, msg string) {
	s.log[u] = append(s.log[u], time.Now().Format("Jan 02 15:04:05")+" sandbox systemd[1]: "+msg)
	if len(s.log[u]) > 200 {
		s.log[u] = s.log[u][len(s.log[u])-200:]
	}
}

func (s *sandboxSystemd) run(_ context.Context, name string, args ...string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if name == "journalctl" {
		u := ""
		for i, a := range args {
			if a == "-u" && i+1 < len(args) {
				u = s.unit(args[i+1])
			} else if strings.HasPrefix(a, "--unit=") {
				u = s.unit(strings.TrimPrefix(a, "--unit="))
			}
		}
		lines := s.log[u]
		if len(lines) == 0 {
			if out, err := s.real(context.Background(), name, args...); err == nil && len(out) > 0 {
				return out, nil // read-only: the real journal
			}
			lines = []string{time.Now().Format("Jan 02 15:04:05") + " sandbox: (simulated journal for " + u + ")"}
		}
		return []byte(strings.Join(lines, "\n") + "\n"), nil
	}
	if name != "systemctl" || len(args) == 0 {
		log.Printf("sandbox: simulated %s %s", name, strings.Join(args, " ")) // config tests pass
		return nil, nil
	}
	u := s.unit(args[len(args)-1])
	switch args[0] {
	case "is-active":
		if st, ok := s.simulated(u); ok {
			return []byte(st + "\n"), nil
		}
		out, _ := s.real(context.Background(), "systemctl", args...) // non-zero exit for inactive units
		return out, nil
	case "show":
		props := s.realShow(context.Background(), args)
		if props["LoadState"] == "" {
			props["LoadState"] = "not-found"
		}
		if st, ok := s.simulated(u); ok {
			props["ActiveState"] = st
			props["ActiveEnterTimestamp"] = s.since[u].UTC().Format("Mon 2006-01-02 15:04:05 MST")
			if st == "active" {
				props["SubState"] = "running"
			} else {
				// a simulated stop: the real process is still running, but report what a stop would leave
				props["SubState"], props["MainPID"], props["MemoryCurrent"] = "dead", "0", "[not set]"
			}
		}
		keys := make([]string, 0, len(props))
		for k := range props {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		for _, k := range keys {
			fmt.Fprintf(&b, "%s=%s\n", k, props[k])
		}
		return []byte(b.String()), nil
	case "start", "restart":
		log.Printf("sandbox: simulated systemctl %s %s", args[0], u)
		s.state[u], s.since[u] = "active", time.Now()
		s.note(u, args[0]+"ed "+u+".service (simulated)")
	case "stop":
		log.Printf("sandbox: simulated systemctl stop %s", u)
		s.state[u] = "inactive"
		s.note(u, "Stopped "+u+".service (simulated)")
	case "reload":
		log.Printf("sandbox: simulated systemctl reload %s", u)
		s.note(u, "Reloaded "+u+".service (simulated)")
	}
	return nil, nil
}
