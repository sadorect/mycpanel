// mycpanel-agent is the privileged host agent. The Laravel control plane
// talks to it over a Unix socket; it exposes a closed set of typed operations.
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/sadorect/mycpanel/agent/internal/audit"
	"github.com/sadorect/mycpanel/agent/internal/processes"
	"github.com/sadorect/mycpanel/agent/internal/server"
	"github.com/sadorect/mycpanel/agent/internal/services"
	"github.com/sadorect/mycpanel/agent/internal/sysinfo"
)

func main() {
	sock := flag.String("socket", "/run/mycpanel/agent.sock", "unix socket path")
	gid := flag.Int("socket-gid", -1, "group id owning the socket (the web app's group); -1 = unchanged")
	uids := flag.String("allowed-uids", "0", "comma-separated peer uids allowed to call the agent")
	svcs := flag.String("services", "nginx,apache2,mysql,mariadb,postgresql,redis-server,ssh", "comma-separated allowlist of systemd units")
	auditPath := flag.String("audit-log", "/var/log/mycpanel/agent-audit.log", "audit log file ('-' for stderr)")
	flag.Parse()

	allowed, err := server.ParseUIDs(*uids)
	if err != nil {
		log.Fatal(err)
	}
	var aw *os.File = os.Stderr
	if *auditPath != "-" {
		aw, err = os.OpenFile(*auditPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o640)
		if err != nil {
			log.Fatalf("audit log: %v", err)
		}
		defer aw.Close()
	}

	s := &server.Server{
		Sys:         sysinfo.New(),
		Procs:       processes.New(),
		Services:    services.NewManager(strings.Split(*svcs, ",")),
		Audit:       audit.New(aw),
		AllowedUIDs: allowed,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Printf("mycpanel-agent %s listening on %s", server.Version, *sock)
	if err := s.Serve(ctx, *sock, 0o660, *gid); err != nil {
		log.Fatal(err)
	}
}
