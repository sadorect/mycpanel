package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/apps"
	"github.com/sadorect/mycpanel/agent/internal/execx"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
	"github.com/sadorect/mycpanel/agent/internal/server"
	"github.com/sadorect/mycpanel/agent/internal/sitelogs"
)

// setupApps runs sites' long-running processes as systemd services.
func setupApps(s *server.Server, stateDir, sandbox string) {
	etc := "/etc"
	var run execx.Runner = execx.Exec
	check := 3 * time.Second
	if sandbox != "" {
		root, _ := filepath.Abs(sandbox)
		etc = filepath.Join(root, "etc")
		run = (&sandboxApps{active: map[string]time.Time{}}).run
		check = 0
	} else {
		for _, bin := range []string{"systemctl", "journalctl"} {
			if _, err := exec.LookPath(bin); err != nil {
				log.Fatalf("--apps: %s not found (apps run as systemd services)", bin)
			}
		}
	}
	unitDir := filepath.Join(etc, "systemd", "system")
	os.MkdirAll(unitDir, 0o755)
	dm := s.Domains
	s.Apps = &apps.Manager{StateDir: filepath.Join(stateDir, "apps"), UnitDir: unitDir, EnvDir: filepath.Join(etc, "mycpanel", "apps"),
		Sites: dm, Run: run, StartCheck: check}
	dm.DomainRemoveSteps = chainSteps(dm.DomainRemoveSteps, s.Apps.RemovalSteps)
	dm.SiteSteps = s.Apps.SiteSteps
	log.Printf("apps enabled (long-running processes on 127.0.0.1:%d-%d, proxied from their sites)", apps.PortMin, apps.PortMax)
}

// chainSteps joins two sources of extra steps (either may be nil).
func chainSteps(a, b func(string) ([]mutate.Step, error)) func(string) ([]mutate.Step, error) {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return func(domain string) ([]mutate.Step, error) {
		x, err := a(domain)
		if err != nil {
			return nil, err
		}
		y, err := b(domain)
		if err != nil {
			return nil, err
		}
		return append(x, y...), nil
	}
}

// sandboxApps simulates systemd for apps: started units are running.
type sandboxApps struct {
	mu     sync.Mutex
	active map[string]time.Time
}

func (f *sandboxApps) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	log.Printf("sandbox: simulated %s %s", name, strings.Join(args, " "))
	last := args[len(args)-1]
	switch {
	case name == "journalctl":
		return []byte(time.Now().UTC().Format("2006-01-02T15:04:05-0700") + " sandbox " + args[1] + ": (sandbox mode: no real output)\n"), nil
	case args[0] == "is-active":
		if _, ok := f.active[last]; ok {
			return []byte("active\n"), nil
		}
		return []byte("inactive\n"), fmt.Errorf("exit 3")
	case args[0] == "restart" || args[0] == "start":
		f.active[last] = time.Now()
	case args[0] == "disable" && args[1] == "--now":
		delete(f.active, last)
	case args[0] == "show":
		var out []string
		for i, a := range args {
			if a != "--" {
				continue
			}
			for _, u := range args[i+1:] {
				if t, ok := f.active[u]; ok {
					out = append(out, fmt.Sprintf("Id=%s\nActiveState=active\nSubState=running\nMainPID=%d\nNRestarts=0\nActiveEnterTimestamp=@%d\nMemoryCurrent=%d", u, 10000+len(u), t.Unix(), 48<<20))
				} else {
					out = append(out, "Id="+u+"\nActiveState=inactive\nSubState=dead\nMainPID=0\nNRestarts=0\nActiveEnterTimestamp=\nMemoryCurrent=[not set]")
				}
			}
		}
		return []byte(strings.Join(out, "\n\n") + "\n"), nil
	}
	return nil, nil
}

// statsRemoval forgets a deleted site's statistics.
func statsRemoval(st *sitelogs.Stats) func(string) ([]mutate.Step, error) {
	return func(domain string) ([]mutate.Step, error) {
		return []mutate.Step{{Desc: "forget the visitor statistics of " + domain, Do: func() error { return st.Forget(domain) }}}, nil
	}
}
