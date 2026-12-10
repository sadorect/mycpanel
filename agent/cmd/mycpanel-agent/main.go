// mycpanel-agent is the privileged host agent. The Laravel control plane
// talks to it over a Unix socket; it exposes a closed set of typed operations.
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/sadorect/mycpanel/agent/internal/audit"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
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
	webKind := flag.String("webserver", "", "enable domain management for this web server: nginx or apache (empty = disabled)")
	homeBase := flag.String("home-base", "/home", "parent directory of site owners' home directories")
	stateDir := flag.String("state-dir", "/var/lib/mycpanel", "where the agent records what it created")
	webGroup := flag.String("web-group", "www-data", "group the web server runs as; it is given access to each site's PHP-FPM socket")
	phpChildren := flag.Int("php-max-children", 5, "per-owner cap on concurrent PHP workers (pm.max_children)")
	sandbox := flag.String("sandbox", "", "DEVELOPMENT: root every path under this directory and simulate useradd, config tests and reloads")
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
	if *webKind != "" {
		etc, home, state, run_ := "/etc", *homeBase, *stateDir, "/run"
		var users domains.Users = domains.SystemUsers{Run: execx.Exec}
		run := execx.Exec
		if *sandbox != "" {
			root, err := filepath.Abs(*sandbox)
			if err != nil {
				log.Fatal(err)
			}
			etc, home, state, run_ = filepath.Join(root, "etc"), filepath.Join(root, "home"), filepath.Join(root, "var/lib/mycpanel"), filepath.Join(root, "run")
			// mirror the PHP versions really installed here, with empty pool dirs
			for v := range domains.DetectPHP("/etc") {
				os.MkdirAll(filepath.Join(etc, "php", v, "fpm", "pool.d"), 0o755)
			}
			users = &domains.SandboxUsers{File: filepath.Join(root, "passwd"), HomeBase: home}
			run = simulated
			log.Printf("SANDBOX MODE: nothing outside %s is changed; privileged commands are simulated", root)
		}
		if !filepath.IsAbs(home) || filepath.Clean(home) != home {
			log.Fatalf("--home-base must be a clean absolute path, got %q", home)
		}
		web, err := domains.NewWebServer(*webKind, etc)
		if err != nil {
			log.Fatal(err)
		}
		for _, d := range []string{web.AvailableDir, web.EnabledDir, home, filepath.Join(etc, "logrotate.d")} {
			if *sandbox != "" {
				os.MkdirAll(d, 0o755)
			} else if _, err := os.Stat(d); err != nil {
				log.Fatalf("%s: %v (is %s installed?)", d, err, *webKind)
			}
		}
		if *phpChildren < 1 || *phpChildren > 200 {
			log.Fatalf("--php-max-children must be 1-200, got %d", *phpChildren)
		}
		php := &domains.PHP{Versions: domains.DetectPHP(etc), SocketDir: filepath.Join(run_, "php"), WebGroup: *webGroup, MaxChildren: *phpChildren}
		if len(php.Versions) == 0 {
			log.Printf("no PHP-FPM found under %s/php: PHP sites are unavailable until it is installed (and the agent restarted)", etc)
		} else {
			log.Printf("PHP-FPM versions: %s", strings.Join(php.List(), ", "))
		}
		s.Domains = &domains.Manager{
			Web: web, PHP: php, HomeBase: home, Users: users, Run: run,
			StateDir: filepath.Join(state, "domains"), BackupDir: filepath.Join(state, "backups"),
			LogrotateDir: filepath.Join(etc, "logrotate.d"),
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Printf("mycpanel-agent %s listening on %s", server.Version, *sock)
	if err := s.Serve(ctx, *sock, 0o660, *gid); err != nil {
		log.Fatal(err)
	}
}

// simulated stands in for privileged commands in --sandbox mode: every call
// is logged and succeeds, and the web server reports itself as running.
func simulated(ctx context.Context, name string, args ...string) ([]byte, error) {
	log.Printf("sandbox: simulated %s %s", name, strings.Join(args, " "))
	if name == "systemctl" && len(args) > 0 && args[0] == "is-active" {
		return []byte("active\n"), nil
	}
	if name == "apache2ctl" && len(args) == 1 && args[0] == "-M" {
		return []byte("Loaded Modules:\n proxy_module (shared)\n proxy_fcgi_module (shared)\n"), nil
	}
	return nil, nil
}
