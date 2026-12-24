package domains

import (
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// These tests feed the rendered vhosts to the real web server's parser when
// it is installed, so a template typo fails here instead of on a server.

func TestApacheTemplateIsValidApacheSyntax(t *testing.T) {
	for _, php := range []string{"", "/run/php/php8.3-fpm-mycpanel-shop.sock"} {
		for _, tls := range []bool{false, true} {
			for _, apps := range []bool{false, true} {
				apacheSyntax(t, php, tls, apps, false)
				apacheSyntax(t, php, tls, apps, true)
			}
		}
	}
}

func apacheSyntax(t *testing.T, phpSocket string, tls, apps, htaccess bool) {
	bin, err := exec.LookPath("apache2")
	if err != nil {
		if _, e := os.Stat("/usr/sbin/apache2"); e != nil {
			t.Skip("apache2 not installed")
		}
		bin = "/usr/sbin/apache2"
	}
	mods := "/usr/lib/apache2/modules"
	if _, err := os.Stat(filepath.Join(mods, "mod_mpm_event.so")); err != nil {
		t.Skip("apache2 modules not found")
	}
	d := t.TempDir()
	web, _ := NewWebServer("apache", d)
	web.Htaccess = htaccess
	v := vhost{Domain: "example.com", DocRoot: d + "/site/public_html", LogDir: d + "/site/logs", PHPSocket: phpSocket, ACMEWebroot: d + "/acme",
		Aliases: []string{"example.net", "shop.example.org"}}
	if tls {
		v.Uncovered = []string{"old.example.info"}
	}
	if apps {
		v.RootProxy, v.PathProxies, v.Rules = 8001, testProxies, testRules("bare")
	} else {
		v.Rules = testRules("www")
	}
	os.MkdirAll(d+"/acme/.well-known/acme-challenge", 0o755)
	if tls {
		// mod_ssl checks the files exist at config-test time
		v.CertFile, v.KeyFile, v.HSTS = d+"/fullchain.pem", d+"/privkey.pem", true
		if err := writeSelfSigned(v.CertFile, v.KeyFile, []string{"example.com"}, time.Now(), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	conf, err := web.Render(v)
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(d+"/site/public_html", 0o755)
	os.MkdirAll(d+"/site/logs", 0o755)
	os.WriteFile(d+"/vhost.conf", []byte(unprivilegedPorts(conf)), 0o644)
	main := strings.Join([]string{
		`ServerRoot "` + d + `"`, `PidFile "` + d + `/httpd.pid"`, `ServerName localhost`,
		`Listen 127.0.0.1:18080`, `ErrorLog "` + d + `/error.log"`,
		`LoadModule mpm_event_module ` + mods + `/mod_mpm_event.so`,
		`LoadModule authz_core_module ` + mods + `/mod_authz_core.so`,
		`LoadModule dir_module ` + mods + `/mod_dir.so`,
		`LoadModule proxy_module ` + mods + `/mod_proxy.so`,
		`LoadModule proxy_fcgi_module ` + mods + `/mod_proxy_fcgi.so`,
		`LoadModule proxy_http_module ` + mods + `/mod_proxy_http.so`,
		`LoadModule alias_module ` + mods + `/mod_alias.so`,
		`LoadModule mime_module ` + mods + `/mod_mime.so`,
		`LoadModule socache_shmcb_module ` + mods + `/mod_socache_shmcb.so`,
		`LoadModule ssl_module ` + mods + `/mod_ssl.so`,
		`LoadModule headers_module ` + mods + `/mod_headers.so`,
		`LoadModule http2_module ` + mods + `/mod_http2.so`,
		`LoadModule rewrite_module ` + mods + `/mod_rewrite.so`,
		`LoadModule auth_basic_module ` + mods + `/mod_auth_basic.so`,
		`LoadModule authn_core_module ` + mods + `/mod_authn_core.so`,
		`LoadModule authn_file_module ` + mods + `/mod_authn_file.so`,
		`LoadModule authz_user_module ` + mods + `/mod_authz_user.so`,
		`Listen 127.0.0.1:18443`,
		`LogFormat "%h %l %u %t \"%r\" %>s %b" combined`,
		`Include "` + d + `/vhost.conf"`, ``,
	}, "\n")
	os.WriteFile(d+"/main.conf", []byte(main), 0o644)

	out, err := exec.Command(bin, "-t", "-f", d+"/main.conf").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "Syntax OK") {
		t.Fatalf("apache rejected the generated vhost:\n%s\n---\n%s", out, conf)
	}
}

func TestNginxTemplateIsValidNginxSyntax(t *testing.T) {
	bin, err := exec.LookPath("nginx")
	if err != nil {
		t.Skip("nginx not installed")
	}
	d := t.TempDir()
	web, _ := NewWebServer("nginx", d)
	conf, _ := web.Render(vhost{Domain: "example.com", DocRoot: d + "/site/public_html", LogDir: d + "/site/logs", PHPSocket: "/run/php/x.sock",
		ACMEWebroot: d + "/acme", CertFile: d + "/fullchain.pem", KeyFile: d + "/privkey.pem", HSTS: true,
		Aliases: []string{"example.net"}, Uncovered: []string{"old.example.info", "other.example.org"}, PathProxies: testProxies, Rules: testRules("www")})
	writeSelfSigned(d+"/fullchain.pem", d+"/privkey.pem", []string{"example.com"}, time.Now(), time.Now().Add(time.Hour))
	os.MkdirAll(d+"/site/logs", 0o755)
	os.MkdirAll(d+"/logs", 0o755)
	copyFastCGIParams(d)
	os.WriteFile(d+"/vhost.conf", []byte(unprivilegedPorts(conf)), 0o644)
	main := "pid " + d + "/nginx.pid;\nerror_log " + d + "/error.log;\nevents {}\nhttp {\n  access_log off;\n" + nginxTempPaths(d) + "  include " + d + "/vhost.conf;\n}\n"
	os.WriteFile(d+"/nginx.conf", []byte(main), 0o644)

	out, err := exec.Command(bin, "-t", "-p", d, "-c", d+"/nginx.conf").CombinedOutput()
	if err != nil {
		t.Fatalf("nginx rejected the generated vhost:\n%s\n---\n%s", out, conf)
	}
}

// The pool is rendered for the current user: php-fpm -t insists the pool's
// user exists, and every other directive is exercised unchanged.
func TestPoolTemplateIsValidFPMSyntax(t *testing.T) {
	bins, _ := filepath.Glob("/usr/sbin/php-fpm*")
	if len(bins) == 0 {
		t.Skip("php-fpm not installed")
	}
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	if g, err := user.LookupGroup(me.Username); err != nil || g.Gid != me.Gid {
		t.Skip("pool template uses group = user; this account's primary group has another name")
	}
	d := t.TempDir()
	os.Mkdir(d+"/logs", 0o750) // created by the plan before the pool is written
	p := &PHP{SocketDir: d, WebGroup: me.Username, MaxChildren: 5}
	cfg, err := p.renderPool(PHPVersion{Version: "8.3"}, "shop.example.com", me.Username, d, d+"/logs", PHPSettings{MemoryMB: 512, UploadMB: 100, MaxExecSec: 120, MaxChildren: 3})
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(d+"/pool.conf", []byte(cfg), 0o644)
	os.WriteFile(d+"/main.conf", []byte("[global]\npid = "+d+"/fpm.pid\nerror_log = "+d+"/fpm.log\ninclude = "+d+"/pool.conf\n"), 0o644)
	for _, bin := range bins {
		out, err := exec.Command(bin, "-t", "-y", d+"/main.conf").CombinedOutput()
		if err != nil || !strings.Contains(string(out), "test is successful") {
			t.Errorf("%s rejected the generated pool:\n%s\n---\n%s", bin, out, cfg)
		}
	}
}

// testRules: every kind of rule, protecting the whole site and a folder.
func testRules(canonical string) vhostRules {
	m := &Manager{AuthDir: "/var/lib/mycpanel/htpasswd"}
	r, err := normalizeRules(Rules{Canonical: canonical,
		Redirects:  []Redirect{{From: "/old", To: "/new"}, {From: "/blog", To: "https://blog.example.net/?from=site", Code: 302}, {From: "/shop", To: "https://shop.example.net/", Prefix: true}},
		Protected:  []Protected{{Path: "/", Users: []ProtectedUser{{Name: "ann", Password: "longenough"}}}, {Path: "/admin.v2", Realm: "Staff only", Users: []ProtectedUser{{Name: "bob", Password: "longenough"}}}},
		ErrorPages: map[string]string{"404": "/errors/404.html", "503": "/maintenance.html"}})
	if err != nil {
		panic(err)
	}
	return m.renderRules(Record{Domain: "example.com", Rules: &r})
}

var testProxies = []Proxy{{Path: "/api/v2", Port: 8003, App: "api"}, {Path: "/app", Port: 8080, App: "reverb"}}

// A site whose whole root is an app (with an extra path app).
func TestNginxRootProxyIsValidNginxSyntax(t *testing.T) {
	bin, err := exec.LookPath("nginx")
	if err != nil {
		t.Skip("nginx not installed")
	}
	d := t.TempDir()
	web, _ := NewWebServer("nginx", d)
	conf, _ := web.Render(vhost{Domain: "example.com", DocRoot: d + "/site/public_html", LogDir: d + "/site/logs", PHPSocket: "/run/php/x.sock",
		ACMEWebroot: d + "/acme", RootProxy: 8001, PathProxies: testProxies, Rules: testRules("bare")})
	os.MkdirAll(d+"/site/logs", 0o755)
	os.MkdirAll(d+"/logs", 0o755)
	copyFastCGIParams(d)
	os.WriteFile(d+"/vhost.conf", []byte(unprivilegedPorts(conf)), 0o644)
	main := "pid " + d + "/nginx.pid;\nerror_log " + d + "/error.log;\nevents {}\nhttp {\n  access_log off;\n" + nginxTempPaths(d) + "  include " + d + "/vhost.conf;\n}\n"
	os.WriteFile(d+"/nginx.conf", []byte(main), 0o644)
	out, err := exec.Command(bin, "-t", "-p", d, "-c", d+"/nginx.conf").CombinedOutput()
	if err != nil {
		t.Fatalf("nginx rejected the generated vhost:\n%s\n---\n%s", out, conf)
	}
}

// copyFastCGIParams puts the distribution's fastcgi_params next to the test
// config: the vhost includes it by a path relative to the config prefix.
func copyFastCGIParams(d string) {
	if b, err := os.ReadFile("/etc/nginx/fastcgi_params"); err == nil {
		os.WriteFile(d+"/fastcgi_params", b, 0o644)
	}
}

// unprivilegedPorts lets nginx -t run as an ordinary user (as on CI
// runners): it binds the listen addresses, and ports below 1024 need root.
// Only the port numbers change; every directive is checked as rendered.
func unprivilegedPorts(conf string) string {
	if os.Geteuid() == 0 {
		return conf
	}
	return listenPort.ReplaceAllStringFunc(conf, func(m string) string {
		sub := listenPort.FindStringSubmatch(m)
		return "listen " + sub[1] + map[string]string{"80": "18080", "443": "18443"}[sub[2]] + sub[3]
	})
}

var listenPort = regexp.MustCompile(`listen (\[::\]:)?(80|443)(\b)`)

// nginxTempPaths keeps nginx -t from creating its default temp folders
// under /var/lib/nginx, which only root may do.
func nginxTempPaths(d string) string {
	var b strings.Builder
	for _, k := range []string{"client_body", "proxy", "fastcgi", "uwsgi", "scgi"} {
		b.WriteString("  " + k + "_temp_path " + d + "/tmp-" + k + ";\n")
	}
	return b.String()
}
