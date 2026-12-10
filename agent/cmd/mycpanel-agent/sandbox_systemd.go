package main

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

// sandboxSystemd simulates systemctl and journalctl for the allowlisted
// units in --sandbox mode, so service control can be tried in the dev
// preview without touching the real system. Units start "active"; mysql is
// simulated as unable to reload, like the real unit.
type sandboxSystemd struct {
	mu    sync.Mutex
	state map[string]string
	since map[string]time.Time
	log   map[string][]string
}

func newSandboxSystemd() *sandboxSystemd {
	return &sandboxSystemd{state: map[string]string{}, since: map[string]time.Time{}, log: map[string][]string{}}
}

func (s *sandboxSystemd) unit(arg string) string { return strings.TrimSuffix(arg, ".service") }

func (s *sandboxSystemd) get(u string) string {
	if st, ok := s.state[u]; ok {
		return st
	}
	s.state[u], s.since[u] = "active", time.Now().Add(-26*time.Hour)
	return "active"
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
		return []byte(s.get(u) + "\n"), nil
	case "show":
		st := s.get(u)
		sub, pid := "running", 4000+len(u)*7
		if st != "active" {
			sub, pid = "dead", 0
		}
		canReload := "yes"
		if u == "mysql" || u == "mariadb" || u == "redis-server" {
			canReload = "no"
		}
		return []byte(fmt.Sprintf("ActiveState=%s\nSubState=%s\nUnitFileState=enabled\nActiveEnterTimestamp=%s\nMainPID=%d\nMemoryCurrent=%d\nCanReload=%s\nLoadState=loaded\n",
			st, sub, s.since[u].UTC().Format("Mon 2006-01-02 15:04:05 MST"), pid, int64(pid)*9000, canReload)), nil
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
		s.get(u)
		s.note(u, "Reloaded "+u+".service (simulated)")
	}
	return nil, nil
}
