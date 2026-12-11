package main

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/dns"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
	"github.com/sadorect/mycpanel/agent/internal/mail"
	"github.com/sadorect/mycpanel/agent/internal/server"
	"github.com/sadorect/mycpanel/agent/internal/services"
)

// chownTo changes a path's owner: "user", "user:group" or ":group".
func chownTo(path, who string) error {
	uid, gid := -1, -1
	u, g, _ := strings.Cut(who, ":")
	if u != "" {
		pw, err := user.Lookup(u)
		if err != nil {
			return err
		}
		uid, _ = strconv.Atoi(pw.Uid)
		if g == "" {
			gid, _ = strconv.Atoi(pw.Gid)
		}
	}
	if g != "" {
		gr, err := user.LookupGroup(g)
		if err != nil {
			return err
		}
		gid, _ = strconv.Atoi(gr.Gid)
	}
	return os.Lchown(path, uid, gid)
}

func sandboxRoot(sandbox string) string {
	root, _ := filepath.Abs(sandbox)
	return root
}

func setupDNS(s *server.Server, stateDir, sandbox, service string) {
	etc, zones, state := "/etc/bind", "/var/lib/bind/mycpanel", filepath.Join(stateDir, "dns")
	var run execx.Runner = execx.Exec
	chgrp := func(p string) error { return chownTo(p, ":bind") }
	if sandbox != "" {
		root := sandboxRoot(sandbox)
		etc, zones, state = filepath.Join(root, "etc/bind"), filepath.Join(root, "var/lib/bind/mycpanel"), filepath.Join(root, "var/lib/mycpanel/dns")
		os.MkdirAll(etc, 0o755)
		if _, err := os.Stat(filepath.Join(etc, "named.conf")); err != nil {
			os.WriteFile(filepath.Join(etc, "named.conf"), []byte("include \""+etc+"/named.conf.local\";\n"), 0o644)
		}
		run, chgrp = simulated, nil
	} else {
		if _, err := os.Stat(etc); err != nil {
			log.Fatalf("--dns: %s: %v (install bind9)", etc, err)
		}
		for _, bin := range []string{"named-checkzone", "named-checkconf", "rndc"} {
			if _, err := exec.LookPath(bin); err != nil {
				log.Fatalf("--dns: %s not found (install bind9 and bind9-utils)", bin)
			}
		}
	}
	dm := s.Domains
	s.DNS = &dns.Manager{
		ZoneDir: zones, KeyDir: filepath.Join(zones, "keys"),
		ConfFile: filepath.Join(etc, "named.conf.mycpanel"), IncludeIn: filepath.Join(etc, "named.conf.local"), MainConf: filepath.Join(etc, "named.conf"),
		StateDir: state, Service: service,
		CheckZone: []string{"named-checkzone"}, CheckConf: []string{"named-checkconf"}, Rndc: []string{"rndc"},
		Run: run, Chgrp: chgrp, Sites: dm.List,
	}
	s.DNSService = service
	dm.DomainRemoveSteps = chainSteps(dm.DomainRemoveSteps, s.DNS.RemovalSteps)
	dm.NameInUse = func(name string) ([]string, error) {
		if s.DNS.Hosted(name) {
			return []string{"its DNS zone hosted here (stop hosting it on the DNS page)"}, nil
		}
		return nil, nil
	}
	// DNS-01 certificates (wildcards, servers without port 80)
	d := s.DNS
	dm.DNSSolver = d
	dm.ZoneHosted = func(name string) bool { return d.ZoneOf(name) != "" }
	dm.DelegationNote = d.DelegationNote
	if sandbox != "" {
		// nothing serves the sandbox's zones: the dev CA reads the zone files
		d.WaitServed = func(context.Context, string, string, []string) error { return nil }
	}
	log.Printf("DNS hosting enabled (zones in %s)", zones)
}

var dovecotVersionRe = regexp.MustCompile(`^(2\.[34])\.`)

func setupMail(s *server.Server, stateDir, sandbox string) {
	etc, state := "/etc", filepath.Join(stateDir, "mail")
	var run execx.Runner = execx.Exec
	own := chownTo
	uid := func(name string) (int, int, error) {
		u, err := user.Lookup(name)
		if err != nil {
			return 0, 0, err
		}
		a, _ := strconv.Atoi(u.Uid)
		b, _ := strconv.Atoi(u.Gid)
		return a, b, nil
	}
	opendkim, protocols := "/usr/sbin/opendkim", "/usr/share/dovecot/protocols.d"
	snakeCert, snakeKey := "/etc/ssl/certs/ssl-cert-snakeoil.pem", "/etc/ssl/private/ssl-cert-snakeoil.key"
	version := "2.4"
	doveadm := []string{"doveadm"}
	rspamd, sievePlugin, sievec := "/etc/rspamd", "/usr/lib/dovecot/modules/lib90_sieve_plugin.so", []string{"sievec"}
	postsrsd := "/usr/sbin/postsrsd"
	roundcube, roundcubeWeb, roundcubeConf := "/usr/share/roundcube", "/var/lib/roundcube/public_html", "/etc/roundcube"
	webmailState := "/var/lib/mycpanel/roundcube"
	var redisPing func() error
	if sandbox != "" {
		root := sandboxRoot(sandbox)
		etc, state = filepath.Join(root, "etc"), filepath.Join(root, "var/lib/mycpanel/mail")
		run, own, protocols, doveadm = simulated, nil, "", nil
		rspamd, sievePlugin, sievec = filepath.Join(root, "etc/rspamd"), filepath.Join(root, "usr/lib/dovecot/modules/lib90_sieve_plugin.so"), nil
		redisPing = func() error { return nil }
		postsrsd = filepath.Join(root, "usr/sbin/postsrsd")
		roundcube, roundcubeWeb, roundcubeConf = filepath.Join(root, "usr/share/roundcube"), filepath.Join(root, "var/lib/roundcube/public_html"), filepath.Join(root, "etc/roundcube")
		webmailState = filepath.Join(root, "var/lib/mycpanel/roundcube")
		uid = func(name string) (int, int, error) {
			n := 20000 + int(crc32.ChecksumIEEE([]byte(name))%10000)
			return n, n, nil
		}
		// stand-ins for the files setup checks for
		opendkim = filepath.Join(root, "usr/sbin/opendkim")
		snakeCert, snakeKey = filepath.Join(root, "etc/ssl/snakeoil.pem"), filepath.Join(root, "etc/ssl/snakeoil.key")
		for _, f := range []string{opendkim, snakeCert, snakeKey, filepath.Join(rspamd, "rspamd.conf"), sievePlugin, postsrsd, filepath.Join(roundcube, "index.php")} {
			os.MkdirAll(filepath.Dir(f), 0o755)
			if _, err := os.Stat(f); err != nil {
				os.WriteFile(f, []byte("sandbox stand-in\n"), 0o755)
			}
		}
		os.MkdirAll(filepath.Join(etc, "dovecot", "conf.d"), 0o755)
	} else {
		for _, bin := range []string{"postconf", "postfix", "doveconf", "dovecot"} {
			if _, err := exec.LookPath(bin); err != nil {
				log.Fatalf("--mail: %s not found (install postfix, dovecot-core, dovecot-imapd, dovecot-lmtpd, opendkim)", bin)
			}
		}
		out, _ := exec.Command("dovecot", "--version").Output()
		m := dovecotVersionRe.FindStringSubmatch(strings.TrimSpace(string(out)))
		if m == nil {
			log.Fatalf("--mail: Dovecot %q is not supported (2.3 or 2.4 needed)", strings.TrimSpace(string(out)))
		}
		version = m[1]
	}
	dm := s.Domains
	mm := &mail.Manager{
		Postconf: []string{"postconf"}, Postmap: []string{"postmap"}, PostfixCheck: []string{"postfix", "check"}, MapDir: filepath.Join(etc, "postfix", "mycpanel"),
		ConfD: filepath.Join(etc, "dovecot", "conf.d"), DovecotVersion: version, DovecotTest: []string{"doveconf", "-n"}, ProtocolsDir: protocols,
		PasswdFile: filepath.Join(etc, "dovecot", "mycpanel", "passwd"),
		DKIMDir:    filepath.Join(etc, "mycpanel", "opendkim"), DKIMUnit: filepath.Join(etc, "systemd", "system", "mycpanel-opendkim.service"),
		OpenDKIM: opendkim, Doveadm: doveadm, SnakeoilCert: snakeCert, SnakeoilKey: snakeKey,
		RspamdDir: rspamd, RspamdTest: []string{"rspamadm", "configtest"}, RedisPing: redisPing,
		SievePlugin: sievePlugin, Sievec: sievec, SieveDir: filepath.Join(etc, "mycpanel", "sieve"),
		// postsrsd's own socket inside Postfix's queue directory (cleanup may be chrooted there)
		PostSRSd: postsrsd, SRSDir: filepath.Join(etc, "mycpanel", "postsrsd"), SRSUnit: filepath.Join(etc, "systemd", "system", "mycpanel-postsrsd.service"),
		SRSSocket: "unix:/var/spool/postfix/mycpanel-srs", SRSMap: "socketmap:unix:mycpanel-srs", SRSUser: "postsrsd", SRSChroot: "/var/lib/postsrsd",
		Roundcube: roundcube, RoundcubeWeb: roundcubeWeb, RoundcubeConfDir: roundcubeConf,
		WebmailDir: filepath.Join(etc, "mycpanel", "roundcube"), WebmailState: webmailState, WebmailPHP: []string{"php"},
		StateDir: state, HomeBase: dm.HomeBase, Run: run, Users: dm.Users, UID: uid, Own: own, Sites: dm.List,
	}
	if dm.Certs != nil {
		certs := dm.Certs
		mm.Cert = func(domain string) (string, string, []string, bool) {
			info, err := certs.Info(domain)
			if err != nil || info == nil {
				return "", "", nil, false
			}
			c, k := certs.Paths(domain)
			return c, k, info.Names, true
		}
	}
	if s.DNS != nil {
		d := s.DNS
		mm.DNSRefresh, mm.ZoneHosted = d.Refresh, d.Hosted
		mm.ServerIPs = func() (string, string) {
			st, _ := d.GetSettings()
			return st.IPv4, st.IPv6
		}
		d.Contrib = mm.Contrib
	}
	mm.WebmailHost = func() (*mail.WebHost, error) { return webmailHost(dm, run) }
	s.Mail = mm
	services.DKIMConf = filepath.Join(mm.DKIMDir, "opendkim.conf")
	dm.DomainInUse = func(domain string) ([]string, error) {
		used, err := mm.InUse(domain)
		if mm.CertInUse(domain) {
			used = append(used, "its certificate serving mail (choose another one in the mail settings)")
		}
		return used, err
	}
	dm.CertInUse = mm.CertInUse
	dm.CertsRenewed = mm.CertsRenewed
	dm.CertChanged = mm.CertChanged
	log.Printf("mail enabled (Dovecot %s configuration)", version)
}

// webmailHost: webmail's site goes to the web server the sites use, its
// PHP into a pool of the newest distribution PHP-FPM, run as the web
// server's user.
func webmailHost(dm *domains.Manager, run execx.Runner) (*mail.WebHost, error) {
	if dm.Web == nil {
		return nil, errors.New("no web server is configured")
	}
	if dm.PHP == nil {
		return nil, errors.New("PHP-FPM is not installed")
	}
	v, ok := dm.PHP.Newest()
	if !ok || v.PoolDir == "" {
		return nil, errors.New("PHP-FPM is not installed (Roundcube needs it)")
	}
	w := dm.Web
	user := dm.PHP.WebGroup
	if user == "" {
		user = "www-data"
	}
	systemctl := func(args ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		if out, err := run(ctx, "systemctl", args...); err != nil {
			return fmt.Errorf("systemctl %s: %v %s", strings.Join(args, " "), err, out)
		}
		return nil
	}
	return &mail.WebHost{
		Kind: w.Kind, Conf: filepath.Join(w.AvailableDir, "mycpanel-webmail.conf"), Link: filepath.Join(w.EnabledDir, "mycpanel-webmail.conf"),
		HTTP2On: w.HTTP2On, Test: func() error { return w.Test(run) }, Reload: func() error { _, err := w.Reload(run); return err },
		Pool: filepath.Join(v.PoolDir, "mycpanel-webmail.conf"), Socket: filepath.Join(dm.PHP.SocketDir, "mycpanel-webmail.sock"),
		PoolTest: func() error { return domains.TestFPM(run, v) },
		// the distribution's master may be stopped (sites run their own): webmail needs it
		PoolReload: func() error {
			if err := systemctl("enable", "--now", "--", v.Service+".service"); err != nil {
				return err
			}
			return systemctl("reload", "--", v.Service+".service")
		},
		WebUser: user,
		Check: func() error {
			if err := w.CheckTLSSupport(run, false); err != nil {
				return err
			}
			return w.CheckPHPSupport(run)
		},
	}, nil
}
