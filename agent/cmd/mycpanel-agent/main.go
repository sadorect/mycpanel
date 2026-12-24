// mycpanel-agent is the privileged host agent. The Laravel control plane
// talks to it over a Unix socket; it exposes a closed set of typed operations.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"flag"
	"fmt"
	"github.com/sadorect/mycpanel/agent/internal/backup"
	"github.com/sadorect/mycpanel/agent/internal/certs"
	"hash/crc32"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/audit"
	"github.com/sadorect/mycpanel/agent/internal/cron"
	"github.com/sadorect/mycpanel/agent/internal/databases"
	"github.com/sadorect/mycpanel/agent/internal/deploy"
	"github.com/sadorect/mycpanel/agent/internal/dnsprov"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
	"github.com/sadorect/mycpanel/agent/internal/files"
	"github.com/sadorect/mycpanel/agent/internal/limits"
	"github.com/sadorect/mycpanel/agent/internal/processes"
	"github.com/sadorect/mycpanel/agent/internal/server"
	"github.com/sadorect/mycpanel/agent/internal/services"
	"github.com/sadorect/mycpanel/agent/internal/sftp"
	"github.com/sadorect/mycpanel/agent/internal/sitelogs"
	"github.com/sadorect/mycpanel/agent/internal/sysinfo"
	"github.com/sadorect/mycpanel/agent/internal/vimport"
	"github.com/sadorect/mycpanel/agent/internal/wordpress"
)

func main() {
	// the file manager's helper: runs as a hosting account (see internal/files)
	if len(os.Args) > 1 && os.Args[1] == "file-helper" {
		os.Exit(files.RunHelper(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	// the Git deploy's helper: runs as a hosting account (see internal/deploy)
	if len(os.Args) > 1 && os.Args[1] == "deploy-helper" {
		os.Exit(deploy.RunHelper(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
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
	acmeEmail := flag.String("acme-email", "", "enable HTTPS (Let's Encrypt) for sites; contact address for the CA's expiry notices")
	acmeDir := flag.String("acme-directory", certs.LetsEncrypt, "ACME directory URL (use Let's Encrypt staging for trials)")
	acmeRoots := flag.String("acme-ca-roots", "", "TESTING: PEM file of extra roots trusted for the ACME server (e.g. a local Pebble)")
	dbEngines := flag.String("databases", "", "enable database management for these servers: mysql, postgresql or both comma-separated (needs --webserver)")
	mysqlSocket := flag.String("mysql-socket", "", "MySQL/MariaDB socket (default: the client's built-in default); the agent connects as root via socket auth")
	pgHost := flag.String("pg-host", "", "PostgreSQL socket directory (default: the client's built-in default)")
	pgAddr := flag.String("pg-addr", "127.0.0.1:5432", "where the database web UI's temporary PostgreSQL logins connect with a password (host:port or a socket directory)")
	pgSuper := flag.String("pg-superuser", "postgres", "PostgreSQL superuser role the agent acts as")
	pgRunAs := flag.String("pg-runas", "postgres", "OS user to run psql/pg_dump as for peer authentication (empty: run as the agent's own user)")
	dbMaxConn := flag.Int("db-max-connections", 30, "per-database-login cap on concurrent connections")
	sftpOn := flag.Bool("sftp", false, "enable SFTP access for site owners (chrooted to their home; needs --webserver)")
	sftpGroup := flag.String("sftp-group", "mycpanel-sftp", "system group whose members get jailed SFTP access")
	sftpPasswords := flag.Bool("sftp-passwords", true, "allow password logins for SFTP users (keys always work)")
	sshService := flag.String("ssh-service", "ssh", "systemd unit of the SSH server (ssh on Debian/Ubuntu, sshd elsewhere)")
	cronOn := flag.Bool("cron", false, "enable per-owner cron jobs (needs --webserver)")
	filesOn := flag.Bool("files", false, "enable the web file manager for site owners (needs --webserver)")
	limitsOn := flag.Bool("limits", false, "enable per-account CPU, memory, process and disk limits (needs --webserver)")
	backupsOn := flag.Bool("backups", false, "enable site backups and restores, locally and to S3 (needs --webserver)")
	importsOn := flag.Bool("imports", false, "enable importing Virtualmin backups (needs --webserver)")
	importDir := flag.String("import-dir", "", "folder admins copy Virtualmin backups to for import (default: STATE/imports/incoming; same filesystem as the state directory)")
	dnsOn := flag.Bool("dns", false, "enable DNS hosting: BIND primary zones for site domains (needs --webserver)")
	dnsService := flag.String("dns-service", "named", "systemd unit of BIND (named on current Debian/Ubuntu, bind9 on older ones)")
	mailOn := flag.Bool("mail", false, "enable e-mail for site domains: Postfix, Dovecot and OpenDKIM (needs --webserver)")
	deployOn := flag.Bool("deploy", false, "enable Git deploys for sites: fetch a branch, run build commands as the account, switch releases (needs --webserver)")
	appsOn := flag.Bool("apps", false, "enable app processes for sites: Laravel queue workers, Horizon, Reverb, Octane, and Go/Rust/Node… apps behind the site (needs --webserver)")
	firewallOn := flag.Bool("firewall", false, "manage the firewall (nftables) and fail2ban: only the ports the enabled features need, plus the administrator's rules")
	panelPort := flag.Int("panel-port", 0, "TCP port the panel is served on (default 8443 with --panel-root; opened by --firewall)")
	panelRoot := flag.String("panel-root", "", "serve the panel: its public/ folder (e.g. /var/www/mycpanel/web/public); the agent writes the configuration of its nginx (mycpanel-web.service) and gets its certificate (needs --webserver)")
	panelHost := flag.String("panel-host", "", "the panel's hostname (Let's Encrypt certificate with --acme-email); empty: reached by IP address with a self-signed certificate")
	panelPHP := flag.String("panel-php-socket", "", "PHP-FPM socket the panel runs on (default /run/mycpanel-panel/php-fpm.sock)")
	htaccess := flag.Bool("apache-htaccess", false, "let Apache sites use .htaccess files; Apache applies them as the user that serves every account, so only for servers whose accounts all trust each other")
	panelUser := flag.String("panel-user", "mycpanel", "the panel's own account: its nginx and PHP run as it (never the sites' web server's)")
	updatesOn := flag.Bool("updates", false, "let the panel install new signed releases (and install them automatically when that is turned on)")
	updateAPI := flag.String("update-api", "https://api.github.com/repos/sadorect/mycpanel", "where releases are listed (GitHub's releases API)")
	updatePub := flag.String("update-pubkey", "", "PEM Ed25519 key releases must be signed with (default: the key built into this agent)")
	panelReverb := flag.Int("panel-reverb-port", 8081, "127.0.0.1 port of the panel's Reverb, passed through at /app (0: none)")
	panelAuthLog := flag.String("panel-auth-log", "", "the panel's failed-login log (storage/logs/auth-failures.log) for fail2ban's panel jail")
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
		Sys:         sysinfo.New(*homeBase, *stateDir), // disk space of /, the homes and the state (backups) where on other filesystems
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
		if !filepath.IsAbs(home) || filepath.Clean(home) != home || strings.ContainsAny(home, "%'\" \t\n\\") {
			// it appears in generated cron lines, where % means newline
			log.Fatalf("--home-base must be a clean absolute path without spaces, quotes or %%, got %q", home)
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
		php := &domains.PHP{Versions: domains.DetectPHP(etc), SocketDir: filepath.Join(run_, "php"), WebGroup: *webGroup, MaxChildren: *phpChildren,
			ConfDir: filepath.Join(etc, "mycpanel", "php-fpm"), UnitDir: filepath.Join(etc, "systemd", "system"), BinDir: "/usr/sbin"}
		if len(php.Versions) == 0 {
			log.Printf("no PHP-FPM found under %s/php: PHP sites are unavailable until it is installed (and the agent restarted)", etc)
		} else {
			log.Printf("PHP-FPM versions: %s", strings.Join(php.List(), ", "))
		}
		if *webKind == "nginx" && *sandbox == "" {
			out, _ := exec.Command("nginx", "-v").CombinedOutput()
			web.HTTP2On = domains.NginxHTTP2On(string(out))
		}
		web.Htaccess = *htaccess
		siteLogs := "/var/log/mycpanel/sites"
		if *sandbox != "" {
			siteLogs = "" // below the sandbox
		}
		s.Domains = &domains.Manager{
			Web: web, PHP: php, HomeBase: home, Users: users, Run: run,
			LogBase:  siteLogs,
			StateDir: filepath.Join(state, "domains"), BackupDir: filepath.Join(state, "backups"),
			LogrotateDir: filepath.Join(etc, "logrotate.d"),
			// protected folders' password files: the web server's group reads them
			AuthDir: filepath.Join(state, "htpasswd"), AuthGID: -1,
		}
		if g, err := user.LookupGroup(*webGroup); err == nil && *sandbox == "" {
			s.Domains.AuthGID, _ = strconv.Atoi(g.Gid)
		}
		if err := s.Domains.EnsureLogs(); err != nil {
			log.Printf("preparing the sites' log folder: %v", err)
		}
		// visitor statistics from the access logs; finished days are kept
		s.Stats = &sitelogs.Stats{StateDir: filepath.Join(state, "stats"), Sites: s.Domains, CacheFor: time.Minute}
		s.Domains.DomainRemoveSteps = chainSteps(s.Domains.DomainRemoveSteps, statsRemoval(s.Stats))
		if res, err := s.Domains.MigrateLegacyPools(); err != nil {
			log.Printf("moving sites to per-site PHP pools FAILED (old layout restored, sites keep working): %v", err)
		} else if res != nil {
			log.Printf("moved PHP sites to per-site pools: %s", strings.Join(res.Steps, "; "))
		}
		if res, err := s.Domains.MigrateToAccountMasters(); err != nil {
			log.Printf("moving PHP pools to per-account masters FAILED (old layout restored, sites keep working): %v", err)
		} else if res != nil {
			log.Printf("moved PHP pools to per-account masters: %s", strings.Join(res.Steps, "; "))
		}
	}

	if *acmeEmail != "" {
		if s.Domains == nil {
			log.Fatal("--acme-email needs --webserver")
		}
		state := *stateDir
		if *sandbox != "" {
			root, _ := filepath.Abs(*sandbox)
			state = filepath.Join(root, "var/lib/mycpanel")
		}
		cm := &certs.Manager{
			DirectoryURL: *acmeDir, Email: *acmeEmail, Timeout: 3 * time.Minute,
			StateDir: filepath.Join(state, "certs"),
			// /var/lib/mycpanel is 0711: the web server may traverse it to this
			// world-readable webroot but cannot list anything else.
			Webroot: filepath.Join(state, "acme-webroot"),
		}
		if *acmeRoots != "" {
			pemBytes, err := os.ReadFile(*acmeRoots)
			if err != nil {
				log.Fatal(err)
			}
			pool, _ := x509.SystemCertPool()
			if pool == nil {
				pool = x509.NewCertPool()
			}
			if !pool.AppendCertsFromPEM(pemBytes) {
				log.Fatalf("%s: no certificates", *acmeRoots)
			}
			cm.HTTPClient = &http.Client{Timeout: time.Minute, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
		}
		if err := os.MkdirAll(state, 0o711); err != nil {
			log.Fatal(err)
		}
		os.Chmod(state, 0o711)
		if err := cm.EnsureDirs(); err != nil {
			log.Fatal(err)
		}
		s.Domains.Certs = cm
		if *sandbox != "" {
			// development: every domain "points here", so no DNS is needed
			s.Domains.Resolve = func(string) ([]string, error) { return []string{"127.0.0.1"}, nil }
		}
		log.Printf("HTTPS enabled via %s", *acmeDir)
	}

	if *dbEngines != "" {
		if s.Domains == nil {
			log.Fatal("--databases needs --webserver: databases belong to the system users of mycpanel sites")
		}
		if *dbMaxConn < 1 || *dbMaxConn > 1000 {
			log.Fatalf("--db-max-connections must be 1-1000, got %d", *dbMaxConn)
		}
		state := *stateDir
		if *sandbox != "" {
			root, _ := filepath.Abs(*sandbox)
			state = filepath.Join(root, "var/lib/mycpanel")
			log.Printf("SANDBOX MODE: database statements run for real against the servers given by --mysql-socket/--pg-host; point them at throwaway instances")
		}
		engines := map[string]databases.Engine{}
		for _, kind := range strings.Split(*dbEngines, ",") {
			switch strings.TrimSpace(kind) {
			case "mysql":
				base := []string{"--no-defaults", "-u", "root"}
				if *mysqlSocket != "" {
					base = append(base, "-S", *mysqlSocket)
				}
				engines["mysql"] = &databases.MySQL{CLI: databases.CLI{
					Cmd:     append([]string{"mysql"}, append(append([]string{}, base...), "-N", "-B")...),
					DumpCmd: append([]string{"mysqldump"}, append(append([]string{}, base...), "--single-transaction", "--quick", "--routines", "--triggers", "--events")...),
					LoadCmd: append([]string{"mysql"}, base...),
				}, Socket: *mysqlSocket}
			case "postgresql":
				conn := []string{"-U", *pgSuper}
				if *pgHost != "" {
					conn = append(conn, "-h", *pgHost)
				}
				wrap := func(cmd ...string) []string {
					if *pgRunAs == "" {
						return cmd
					}
					return append([]string{"runuser", "-u", *pgRunAs, "--"}, cmd...)
				}
				engines["postgresql"] = &databases.Postgres{CLI: databases.CLI{
					Cmd:     wrap(append([]string{"psql", "-X", "-q", "-t", "-A", "-F", "\t", "-v", "ON_ERROR_STOP=1", "-d", "postgres"}, conn...)...),
					DumpCmd: wrap(append([]string{"pg_dump", "-Fc"}, conn...)...),
					LoadCmd: wrap(append([]string{"pg_restore", "--no-owner", "--exit-on-error"}, conn...)...),
				}, Addr: *pgAddr}
			default:
				log.Fatalf("--databases: unknown engine %q (use mysql, postgresql)", kind)
			}
		}
		dm := &databases.Manager{
			Engines: engines, MaxConnections: *dbMaxConn,
			StateDir: filepath.Join(state, "databases"), BackupDir: filepath.Join(state, "backups", "databases"),
			OwnerKnown: func(user string) (bool, error) {
				recs, err := s.Domains.List()
				for _, r := range recs {
					if r.User == user {
						return true, err
					}
				}
				return false, err
			},
		}
		for _, info := range dm.EngineInfo() {
			if info.Error != "" {
				log.Printf("database %s: NOT reachable yet: %s", info.Engine, info.Error)
			} else {
				log.Printf("database %s %s", info.Engine, info.Version)
			}
		}
		s.Databases = dm
		s.Domains.UserInUse = dm.OwnedBy
	}

	if *sftpOn {
		if s.Domains == nil {
			log.Fatal("--sftp needs --webserver: SFTP accounts are the system users of mycpanel sites")
		}
		etc := "/etc"
		var run execx.Runner = execx.Exec
		var runIn execx.RunnerIn = execx.ExecIn
		testCmd := []string{"sshd", "-t"}
		if *sandbox != "" {
			root, _ := filepath.Abs(*sandbox)
			etc = filepath.Join(root, "etc")
			acc := &sandboxAccounts{file: filepath.Join(root, "accounts.json")}
			testCmd = sandboxSSHD(etc)
			run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
				if name == testCmd[0] {
					return execx.Exec(ctx, name, args...)
				}
				if out, ok, err := acc.handle(name, args); ok {
					log.Printf("sandbox: simulated %s %s", name, strings.Join(args, " "))
					return out, err
				}
				return simulated(ctx, name, args...)
			}
			runIn = sandboxRunIn(acc)
		} else if _, err := os.Stat("/etc/ssh/sshd_config.d"); err != nil {
			log.Fatalf("--sftp: /etc/ssh/sshd_config.d: %v (needs OpenSSH 8.2+ with an Include of sshd_config.d)", err)
		}
		dm := s.Domains
		s.SFTP = &sftp.Manager{
			Group: *sftpGroup, Service: *sshService, TestCmd: testCmd, Passwords: *sftpPasswords,
			DropIn:  filepath.Join(etc, "ssh", "sshd_config.d", "mycpanel-sftp.conf"),
			KeysDir: filepath.Join(etc, "ssh", "mycpanel-keys"), HomeBase: dm.HomeBase,
			Run: run, RunIn: runIn, Users: dm.Users,
			Accounts: func() ([]string, error) {
				recs, err := dm.List()
				seen := map[string]bool{}
				var out []string
				for _, r := range recs {
					if !seen[r.User] {
						seen[r.User] = true
						out = append(out, r.User)
					}
				}
				return out, err
			},
		}
		dm.UserRemoved = chain(dm.UserRemoved, s.SFTP.Forget)
		log.Printf("SFTP enabled for members of %s", *sftpGroup)
	}

	if *cronOn {
		if s.Domains == nil {
			log.Fatal("--cron needs --webserver: cron jobs belong to the system users of mycpanel sites")
		}
		state, etc, lib := *stateDir, "/etc", "/var/lib/mycpanel"
		var run execx.Runner = execx.Exec
		var runIn execx.RunnerIn = execx.ExecIn
		chgrp := func(path, name string) error {
			g, err := user.LookupGroup(name)
			if err != nil {
				return err
			}
			gid, _ := strconv.Atoi(g.Gid)
			return os.Chown(path, 0, gid)
		}
		if *sandbox != "" {
			root, _ := filepath.Abs(*sandbox)
			state, etc, lib = filepath.Join(root, "var/lib/mycpanel"), filepath.Join(root, "etc"), filepath.Join(root, "var/lib/mycpanel")
			run = simulated
			runIn = func(ctx context.Context, _ string, name string, args ...string) ([]byte, error) {
				return simulated(ctx, name, args...)
			}
			chgrp = nil
		} else {
			for _, bin := range []string{"crontab", "systemd-run"} {
				if _, err := exec.LookPath(bin); err != nil {
					log.Fatalf("--cron: %s not found (install cron and systemd)", bin)
				}
			}
		}
		dm := s.Domains
		s.Cron = &cron.Manager{StateDir: filepath.Join(state, "cron"), HomeBase: dm.HomeBase, Run: run, RunIn: runIn,
			CronDir: filepath.Join(etc, "cron.d"), ScriptDir: filepath.Join(lib, "cron-jobs"), Chgrp: chgrp,
			Accounts: func() ([]string, error) {
				recs, err := dm.List()
				var out []string
				for _, r := range recs {
					out = append(out, r.User)
				}
				return out, err
			}}
		dm.BeforeUserRemove = chain(dm.BeforeUserRemove, s.Cron.Forget)
		if moved, err := s.Cron.Migrate(); err != nil {
			log.Printf("moving cron jobs to /etc/cron.d FAILED (will retry at the next start): %v", err)
		} else if len(moved) > 0 {
			log.Printf("moved the cron jobs of %s from crontabs to /etc/cron.d (they now run in the accounts' slices)", strings.Join(moved, ", "))
		}
		log.Printf("cron jobs enabled")
	}

	if *limitsOn {
		if s.Domains == nil {
			log.Fatal("--limits needs --webserver: limits are per account of mycpanel sites")
		}
		state, etc, cg := *stateDir, "/etc", "/sys/fs/cgroup"
		var run execx.Runner = execx.Exec
		uid := limits.SystemUID
		var quota *limits.Quota
		var note string
		if *sandbox != "" {
			root, _ := filepath.Abs(*sandbox)
			state, etc, cg = filepath.Join(root, "var/lib/mycpanel"), filepath.Join(root, "etc"), filepath.Join(root, "sys/fs/cgroup")
			run = simulated
			uid = func(name string) (int, error) { return 20000 + int(crc32.ChecksumIEEE([]byte(name))%10000), nil }
			note = "sandbox: quotas are not used; usage is measured by scanning"
		} else {
			quota, note = limits.DetectQuota(run, "/proc/self/mountinfo", s.Domains.HomeBase)
		}
		dm := s.Domains
		s.Limits = &limits.Manager{StateDir: filepath.Join(state, "limits"), UnitDir: filepath.Join(etc, "systemd", "system"),
			CgroupRoot: cg, HomeBase: dm.HomeBase, Run: run, Quota: quota, QuotaNote: note, UID: uid,
			Accounts: func() ([]string, error) {
				recs, err := dm.List()
				var out []string
				for _, r := range recs {
					out = append(out, r.User)
				}
				return out, err
			}}
		dm.UserCreated = s.Limits.Created
		dm.BeforeUserRemove = chain(dm.BeforeUserRemove, s.Limits.Forget)
		if done, err := s.Limits.Ensure(); err != nil {
			log.Printf("writing account slices FAILED (will retry at the next start): %v", err)
		} else if len(done) > 0 {
			log.Printf("wrote the resource limits of %s", strings.Join(done, ", "))
		}
		if quota != nil {
			log.Printf("resource limits enabled; disk quotas on %s", quota.Mount)
		} else {
			log.Printf("resource limits enabled; disk limits NOT enforced: %s", note)
		}
	}

	if *filesOn {
		if s.Domains == nil {
			log.Fatal("--files needs --webserver: files belong to the accounts of mycpanel sites")
		}
		exe, err := os.Executable()
		if err != nil {
			log.Fatal(err)
		}
		// each operation runs as the account, in its slice (limits apply),
		// with stdin/stdout piped
		asUser := func(user, home string, argv []string) []string {
			return append([]string{"systemd-run", "--quiet", "--pipe", "--wait", "--collect", "--no-ask-password",
				"--uid=" + user, "--gid=" + user, "--slice=" + domains.Slice(user), "--working-directory=" + home,
				"--property=RuntimeMaxSec=7200", "--description=mycpanel file manager for " + user, "--"}, argv...)
		}
		if *sandbox != "" {
			// sandbox accounts are not real users: the helper runs as the agent's user
			asUser = func(_, _ string, argv []string) []string { return argv }
		} else if _, err := exec.LookPath("systemd-run"); err != nil {
			log.Fatal("--files: systemd-run not found")
		}
		dm := s.Domains
		s.Files = &files.Manager{HomeBase: dm.HomeBase, Exe: exe, AsUser: asUser,
			Accounts: func() ([]string, error) {
				recs, err := dm.List()
				var out []string
				for _, r := range recs {
					out = append(out, r.User)
				}
				return out, err
			}}
		log.Printf("file manager enabled")

		// WordPress, installed as the account with the site's command-line PHP
		phpAsUser := func(user, home string, argv []string) []string {
			return append([]string{"systemd-run", "--quiet", "--pipe", "--wait", "--collect", "--no-ask-password",
				"--uid=" + user, "--gid=" + user, "--slice=" + domains.Slice(user), "--working-directory=" + home,
				"--property=RuntimeMaxSec=600", "--description=mycpanel WordPress installer for " + user, "--"}, argv...)
		}
		phpBin := func(v string) (string, error) { return exec.LookPath("php" + v) }
		if *sandbox != "" {
			phpAsUser = func(_, _ string, argv []string) []string { return argv }
			phpBin = func(v string) (string, error) {
				if p, err := exec.LookPath("php" + v); err == nil {
					return p, nil
				}
				return exec.LookPath("php")
			}
		}
		s.WordPress = &wordpress.Installer{Sites: dm, Files: s.Files, StateDir: *stateDir, AsUser: phpAsUser, PHP: phpBin}
	}

	if *backupsOn {
		if s.Domains == nil {
			log.Fatal("--backups needs --webserver: backups are of mycpanel sites")
		}
		state := *stateDir
		asUser := func(user string, argv []string) []string {
			return append([]string{"runuser", "-u", user, "--"}, argv...)
		}
		if *sandbox != "" {
			root, _ := filepath.Abs(*sandbox)
			state = filepath.Join(root, "var/lib/mycpanel")
			// sandbox accounts are not real users: tar runs as the agent's user
			asUser = func(_ string, argv []string) []string { return argv }
		} else if _, err := exec.LookPath("runuser"); err != nil {
			log.Fatal("--backups: runuser not found (util-linux)")
		}
		s.Backups = &backup.Manager{Sites: s.Domains, DBs: s.Databases, AsUser: asUser, Agent: server.Version,
			Dir: filepath.Join(state, "backups", "sites"), ConfigPath: filepath.Join(state, "backup-s3.json")}
		log.Printf("backups enabled (local: %s)", s.Backups.Dir)
	}

	if *importsOn {
		if s.Domains == nil {
			log.Fatal("--imports needs --webserver: an import creates mycpanel sites")
		}
		state := *stateDir
		asUser := func(user string, argv []string) []string {
			return append([]string{"runuser", "-u", user, "--"}, argv...)
		}
		dm := s.Domains
		siteUser := func(u string) bool {
			recs, _ := dm.List()
			for _, r := range recs {
				if r.User == u {
					return true
				}
			}
			return false
		}
		userTaken := func(u string) bool {
			if _, err := user.Lookup(u); err == nil {
				return true
			}
			return siteUser(u)
		}
		if *sandbox != "" {
			root, _ := filepath.Abs(*sandbox)
			state = filepath.Join(root, "var/lib/mycpanel")
			asUser = func(_ string, argv []string) []string { return argv }
			userTaken = siteUser // sandbox accounts are not real users
		} else if _, err := exec.LookPath("runuser"); err != nil {
			log.Fatal("--imports: runuser not found (util-linux)")
		}
		im := &vimport.Manager{Dir: filepath.Join(state, "imports"), Incoming: *importDir, Sites: dm, UserTaken: userTaken,
			PHP: func() string {
				l := dm.PHP.List()
				if len(l) == 0 {
					return ""
				}
				return l[len(l)-1]
			},
			HTTPS:  func() bool { return dm.Certs != nil },
			AsUser: asUser}
		if im.Incoming == "" {
			im.Incoming = filepath.Join(im.Dir, "incoming")
		}
		if err := os.MkdirAll(im.Incoming, 0o700); err != nil {
			log.Fatalf("--imports: %v", err)
		}
		// interfaces must stay nil when a feature is off
		if s.Databases != nil {
			db := s.Databases
			im.DBs = db
			im.DBTaken = func(engine, name string) bool {
				recs, _ := db.List()
				for _, r := range recs {
					if r.Engine == engine && r.Name == name {
						return true
					}
				}
				return false
			}
		}
		if s.Cron != nil {
			im.Cron = s.Cron
		}
		s.Imports = im
		log.Printf("Virtualmin import enabled (incoming folder: %s)", im.Incoming)
	}

	if *dnsOn {
		if s.Domains == nil {
			log.Fatal("--dns needs --webserver: zones exist for the domains of mycpanel sites")
		}
		setupDNS(s, *stateDir, *sandbox, *dnsService)
	}
	if s.Domains != nil {
		// DNS-01 for domains hosted here, CNAMEd here or at a provider account
		prov := &dnsprov.Manager{Path: filepath.Join(*stateDir, "dns-providers.json")}
		if s.DNS != nil {
			prov.Local = s.DNS
		}
		s.Domains.DNSSolver, s.Domains.DNSRoute = prov, prov.Route
		s.DNSProviders = prov
	}
	if *mailOn {
		if s.Domains == nil {
			log.Fatal("--mail needs --webserver: mail exists for the domains of mycpanel sites")
		}
		setupMail(s, *stateDir, *sandbox)
	}
	if s.Domains != nil {
		// after certificates are set up: the vhosts name them
		if res, err := s.Domains.RefreshSites(); err != nil {
			log.Printf("updating the sites' configuration FAILED (the old one was put back, sites keep working): %v", err)
		} else if res != nil {
			log.Printf("updated the sites' configuration: %s", strings.Join(res.Steps, "; "))
		}
	}
	if *panelRoot != "" {
		if s.Domains == nil {
			log.Fatal("--panel-root needs --webserver: that web server answers for its hostname on port 80")
		}
		if *panelPort == 0 {
			*panelPort = 8443
		}
		setupPanel(s, *stateDir, *sandbox, *panelHost, *panelPort, *panelRoot, *panelPHP, *panelUser, *panelReverb)
	}
	if *appsOn {
		if s.Domains == nil {
			log.Fatal("--apps needs --webserver: apps belong to mycpanel sites")
		}
		setupApps(s, *stateDir, *sandbox)
	}
	if *deployOn {
		if s.Domains == nil {
			log.Fatal("--deploy needs --webserver: deploys publish mycpanel sites")
		}
		setupDeploy(s, *stateDir, *sandbox)
	}
	if *firewallOn {
		setupFirewall(s, *stateDir, *sandbox, *panelPort, *panelAuthLog)
	}
	if s.Backups != nil {
		// site backups include the site's mail and zones
		s.Backups.Mail, s.Backups.DNS = s.Mail, s.DNS
	}
	if s.Imports != nil {
		// imports bring the domains' mail and zones (a nil pointer must not become a non-nil interface)
		if s.Mail != nil {
			s.Imports.Mail = s.Mail
		}
		if s.DNS != nil {
			s.Imports.Zones = s.DNS
		}
	}

	// Service control: the web server and installed PHP-FPMs are always
	// listed; the impact preview counts what a stop or restart affects.
	if *sandbox != "" {
		s.Services.Run = newSandboxSystemd().run
		log.Printf("SANDBOX MODE: systemctl/journalctl are simulated for services")
	}
	if s.Domains != nil {
		s.Services.Allow(s.Domains.Web.Service)
		if s.DNS != nil {
			s.Services.Allow(s.DNSService)
		}
		if s.Mail != nil {
			for _, u := range []string{"postfix", "dovecot", "mycpanel-opendkim"} {
				s.Services.Allow(u)
			}
		}
		for _, v := range s.Domains.PHP.List() {
			s.Services.Allow("php" + v + "-fpm")
		}
		// each account's PHP-FPM master, for as long as it has PHP sites
		services.AccountFPMConfDir = s.Domains.PHP.ConfDir
		dm := s.Domains
		s.Services.Extra = func() []string {
			recs, _ := dm.List()
			seen := map[string]bool{}
			var out []string
			for _, r := range recs {
				if u := strings.TrimSuffix(domains.FPMUnit(r.PHP, r.User), ".service"); r.PHP != "" && !seen[u] {
					seen[u] = true
					out = append(out, u)
				}
			}
			return out
		}
	}
	// Debian/Ubuntu: "postgresql" is an umbrella unit with no process; each
	// cluster runs as postgresql@VERSION-NAME, which has the real state and
	// memory. List those too (read-only query, also in sandbox mode).
	if s.Services.Allowed["postgresql"] {
		out, _ := execx.Exec(context.Background(), "systemctl", "list-units", "--all", "--plain", "--no-legend", "--type=service", "postgresql@*")
		for _, l := range strings.Split(string(out), "\n") {
			if f := strings.Fields(l); len(f) > 0 && strings.HasPrefix(f[0], "postgresql@") {
				s.Services.Allow(strings.TrimSuffix(f[0], ".service"))
			}
		}
	}
	s.Services.Impact = func(unit, action string) []string { return impact(s, unit, action) }

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if s.Domains != nil && s.Domains.Certs != nil {
		go s.RenewCertificates(ctx, time.Minute, 12*time.Hour)
	}
	if s.Limits != nil {
		go s.Limits.RunScanner(ctx, 15*time.Minute)
	}
	if *updatesOn {
		u := setupUpdates(s, *stateDir, *sandbox, *updateAPI, *updatePub)
		// the first check 10 minutes after starting, then daily
		go u.RunDaily(ctx, 10*time.Minute, 24*time.Hour, log.Printf)
	}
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
		return []byte("Loaded Modules:\n proxy_module (shared)\n proxy_fcgi_module (shared)\n proxy_http_module (shared)\n ssl_module (shared)\n headers_module (shared)\n http2_module (shared)\n rewrite_module (shared)\n"), nil
	}
	return nil, nil
}

// impact lists what a stop/restart of unit affects, for the preview.
func impact(s *server.Server, unit, action string) []string {
	verb := "go offline"
	if action == "restart" {
		verb = "be briefly unavailable (open connections are dropped)"
	}
	var out []string
	if s.Domains != nil {
		recs, _ := s.Domains.List()
		n, php := 0, 0
		for _, r := range recs {
			n++
			if r.PHP != "" && unit+".service" == domains.FPMUnit(r.PHP, r.User) {
				php++
			}
		}
		if unit == s.Domains.Web.Service && n > 0 {
			out = append(out, fmt.Sprintf("all %d site(s) will %s", n, verb))
		}
		if php > 0 {
			out = append(out, fmt.Sprintf("%d PHP site(s) on %s will %s", php, unit, verb))
		}
	}
	if s.Mail != nil && (unit == "postfix" || unit == "dovecot") {
		if o, err := s.Mail.Overview(); err == nil && len(o.Domains) > 0 {
			what := map[string]string{"postfix": "receive or send mail", "dovecot": "get mail delivered or read it"}[unit]
			out = append(out, fmt.Sprintf("%d mail domain(s) cannot %s", len(o.Domains), what))
		}
	}
	if s.DNS != nil && unit == s.DNSService {
		if zs, err := s.DNS.Zones(); err == nil && len(zs) > 0 {
			out = append(out, fmt.Sprintf("%d DNS zone(s) will %s (secondary servers keep answering for a while)", len(zs), verb))
		}
	}
	if s.Databases != nil {
		recs, _ := s.Databases.List()
		n := 0
		for _, r := range recs {
			if ((unit == "postgresql" || strings.HasPrefix(unit, "postgresql@")) && r.Engine == "postgresql") || ((unit == "mysql" || unit == "mariadb") && r.Engine == "mysql") {
				n++
			}
		}
		if n > 0 {
			out = append(out, fmt.Sprintf("%d database(s) on %s will %s", n, unit, verb))
		}
	}
	return out
}

// chain runs a, then b (either may be nil).
func chain(a, b func(string) error) func(string) error {
	if a == nil {
		return b
	}
	return func(user string) error {
		if err := a(user); err != nil {
			return err
		}
		return b(user)
	}
}
