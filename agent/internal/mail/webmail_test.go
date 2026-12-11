package mail

import (
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

func newJar() http.CookieJar {
	j, _ := cookiejar.New(nil)
	return j
}

// Webmail runs for real when ROUNDCUBE_ROOT names an unpacked roundcube-core
// (with its PHP libraries) and Apache and php-fpm8.2 are installed: Apache
// and PHP-FPM serve it from the generated files inside bwrap (the package's
// links point into /usr/share/roundcube and /etc/roundcube).

func webmailRig(t *testing.T, r *rig) (live bool, root string) {
	root = os.Getenv("ROUNDCUBE_ROOT")
	live = root != "" && have("bwrap") && have("php8.2") && have("php-fpm8.2") && have("apache2")
	web := filepath.Join(r.dir, "var-lib-roundcube")
	r.m.Roundcube, r.m.RoundcubeConfDir = filepath.Join(r.dir, "rc-stand-in"), filepath.Join(r.dir, "rc-etc")
	os.MkdirAll(r.m.Roundcube, 0o755)
	os.WriteFile(filepath.Join(r.m.Roundcube, "index.php"), []byte("<?php\n"), 0o644)
	if live {
		r.m.Roundcube, r.m.RoundcubeConfDir = filepath.Join(root, "usr/share/roundcube"), filepath.Join(root, "etc/roundcube")
		if out, err := exec.Command("cp", "-a", filepath.Join(root, "var/lib/roundcube"), web).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	r.m.RoundcubeWeb = filepath.Join(web, "public_html")
	r.m.WebmailDir, r.m.WebmailState = filepath.Join(r.dir, "webmail-conf"), filepath.Join(r.dir, "webmail-state")
	r.m.WebmailPHP = []string{"true"} // the database is not created without Roundcube
	if live {
		r.m.WebmailPHP = []string{"php8.2", "-d", "include_path=.:" + filepath.Join(root, "usr/share/php")}
	}
	me, _ := user.Current()
	apacheDir := filepath.Join(r.dir, "apache")
	os.MkdirAll(filepath.Join(apacheDir, "logs"), 0o755)
	h := &WebHost{Kind: "apache", Conf: filepath.Join(apacheDir, "webmail.conf"), HTTP2On: true,
		Pool: filepath.Join(r.dir, "fpm-pool.conf"), Socket: filepath.Join(r.dir, "webmail.sock"), WebUser: me.Username}
	h.Test = func() error {
		if !have("apache2") {
			return nil
		}
		writeApacheMain(t, apacheDir, h.Conf)
		out, err := exec.Command("apache2", "-t", "-f", filepath.Join(apacheDir, "main.conf")).CombinedOutput()
		if err != nil {
			return &domains.ConfigTestError{Output: string(out)}
		}
		return nil
	}
	h.PoolTest = func() error {
		if !have("php-fpm8.2") {
			return nil
		}
		writeFPMMain(r.dir, h.Pool)
		out, err := exec.Command("php-fpm8.2", "-t", "-y", filepath.Join(r.dir, "fpm.conf")).CombinedOutput()
		if err != nil {
			return &domains.ConfigTestError{Output: string(out)}
		}
		return nil
	}
	h.Reload = func() error { r.calls = append(r.calls, "reload web server"); return nil }
	h.PoolReload = func() error { r.calls = append(r.calls, "reload php-fpm"); return nil }
	r.m.WebmailHost = func() (*WebHost, error) { return h, nil }
	return live, root
}

func writeApacheMain(t *testing.T, d, vhost string) {
	mods := "/usr/lib/apache2/modules"
	var lines []string
	for _, m := range []string{"mpm_event", "authz_core", "dir", "proxy", "proxy_fcgi", "mime", "socache_shmcb", "ssl", "http2", "alias"} {
		lines = append(lines, "LoadModule "+m+"_module "+mods+"/mod_"+m+".so")
	}
	main := strings.Join(append([]string{
		`ServerRoot "` + d + `"`, `PidFile "` + d + `/httpd.pid"`, `ServerName localhost`, `ErrorLog "` + d + `/logs/error.log"`,
		`Define APACHE_LOG_DIR ` + d + `/logs`, `TypesConfig /etc/mime.types`,
		`LogFormat "%h %l %u %t \"%r\" %>s %b" combined`,
	}, append(lines, "<Directory />", "  AllowOverride None", "  Require all denied", "</Directory>")...), "\n")
	main = strings.Join(append([]string{main}, append([]string{}, `IncludeOptional "`+vhost+`"`, "")...), "\n")
	os.WriteFile(filepath.Join(d, "main.conf"), []byte(main), 0o644)
}

func writeFPMMain(dir, pool string) {
	os.WriteFile(filepath.Join(dir, "fpm.conf"), []byte("[global]\npid = "+dir+"/fpm.pid\nerror_log = "+dir+"/fpm.log\ninclude = "+pool+"\n"), 0o644)
}

func TestWebmail(t *testing.T) {
	r := newRig(t)
	r.setup(t)
	live, root := webmailRig(t, r)
	on := &WebmailSettings{Enabled: true}
	if _, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com", Webmail: &WebmailSettings{Enabled: true, Port: 80}}); domains.KindOf(err) != domains.KindInvalid {
		t.Fatalf("port: %v", err)
	}
	saved := r.m.Roundcube
	r.m.Roundcube = filepath.Join(r.dir, "none")
	if o, _ := r.m.Overview(); o.WebmailAvailable || !strings.Contains(o.WebmailProblem, "roundcube-core") {
		t.Errorf("overview %+v", o)
	}
	if _, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com", Webmail: on}); domains.KindOf(err) != domains.KindInvalid {
		t.Fatalf("not installed: %v", err)
	}
	r.m.Roundcube = saved
	res, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com", Webmail: on})
	if err != nil {
		t.Fatal(err)
	}
	h, _ := r.m.WebmailHost()
	vh, _ := os.ReadFile(h.Conf)
	conf, _ := os.ReadFile(r.m.webmailConf())
	pool, _ := os.ReadFile(h.Pool)
	if !strings.Contains(string(vh), "Listen 2096") || !strings.Contains(string(vh), "SSLCertificateFile "+r.m.SnakeoilCert) || !strings.Contains(string(pool), "env[RCUBE_CONFIG_PATH] = "+r.m.RoundcubeConfDir+":"+r.m.WebmailDir) {
		t.Errorf("vhost:\n%s\npool:\n%s", vh, pool)
	}
	key, _ := os.ReadFile(r.m.webmailKey())
	if fi, err := os.Stat(r.m.webmailKey()); err != nil || fi.Mode().Perm() != 0o600 || !strings.Contains(string(conf), strings.TrimSpace(string(key))) || len(strings.TrimSpace(string(key))) != 24 {
		t.Errorf("key %v %v", fi, err)
	}
	if o, _ := r.m.Overview(); o.WebmailURL != "https://mail.shop.com:2096/" || !strings.Contains(strings.Join(res.Steps, "\n"), "port 2096") {
		t.Errorf("url %q steps %v", o.WebmailURL, res.Steps)
	}
	// saving again keeps the key; a new size limit reaches the settings
	r.m.Setup(SetupSpec{Hostname: "mail.shop.com", SizeLimitMB: 40})
	if k2, _ := os.ReadFile(r.m.webmailKey()); string(k2) != string(key) {
		t.Error("key changed")
	}
	if c, _ := os.ReadFile(r.m.webmailConf()); !strings.Contains(string(c), "'40M'") {
		t.Error("size limit not applied")
	}
	if live {
		if _, err := os.Stat(r.m.webmailDB()); err != nil {
			t.Fatalf("database: %v", err)
		}
		serveWebmail(t, r, root, h)
	}
	// off: the site and pool go, the database and key stay
	r.calls = nil
	if _, err := r.m.Setup(SetupSpec{Hostname: "mail.shop.com", Webmail: &WebmailSettings{}}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{h.Conf, h.Pool} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s left", p)
		}
	}
	if _, err := os.Stat(r.m.webmailKey()); err != nil {
		t.Error("key removed")
	}
	if !hasCall(r.calls, "reload web server") {
		t.Errorf("calls %v", r.calls)
	}
}

// serveWebmail runs Apache and PHP-FPM on the generated files and asks for
// the login page, then tries to log in (no IMAP server here: Roundcube says
// it could not reach it, which shows the whole path works).
func serveWebmail(t *testing.T, r *rig, root string, h *WebHost) {
	port := freePort(t)
	vh, _ := os.ReadFile(h.Conf)
	os.WriteFile(h.Conf, []byte(strings.ReplaceAll(string(vh), "2096", port)), 0o644)
	apacheDir := filepath.Dir(h.Conf)
	writeApacheMain(t, apacheDir, h.Conf)
	writeFPMMain(r.dir, h.Pool)
	box := []string{"--bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--overlay-src", "/usr", "--overlay-src", filepath.Join(root, "usr"), "--ro-overlay", "/usr",
		"--overlay-src", "/etc", "--overlay-src", filepath.Join(root, "etc"), "--tmp-overlay", "/etc", "--die-with-parent"}
	start := func(name string, args ...string) *exec.Cmd {
		cmd := exec.Command("bwrap", append(append(append([]string{}, box...), name), args...)...)
		lf, _ := os.Create(filepath.Join(r.dir, filepath.Base(name)+".out"))
		cmd.Stdout, cmd.Stderr = lf, lf
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM); cmd.Wait() })
		return cmd
	}
	start("/usr/sbin/php-fpm8.2", "-F", "-y", filepath.Join(r.dir, "fpm.conf"))
	start("/usr/sbin/apache2", "-DFOREGROUND", "-f", filepath.Join(apacheDir, "main.conf"))
	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	jar := newJar()
	c := &http.Client{Transport: tr, Jar: jar, Timeout: 30 * time.Second}
	base := "https://127.0.0.1:" + port + "/"
	var body string
	for i := 0; i < 40; i++ {
		if conn, err := net.Dial("tcp", "127.0.0.1:"+port); err == nil {
			conn.Close()
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	resp, err := c.Get(base)
	if err == nil {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		body = string(b)
	}
	if err != nil || resp.StatusCode != 200 || !strings.Contains(body, `name="_user"`) {
		logs := ""
		for _, f := range []string{filepath.Join(apacheDir, "logs", "error.log"), filepath.Join(apacheDir, "logs", "mycpanel-webmail.error.log"), filepath.Join(r.dir, "fpm.log"), filepath.Join(r.m.WebmailState, "logs", "errors.log")} {
			b, _ := os.ReadFile(f)
			logs += "--- " + f + "\n" + tail(string(b), 1500)
		}
		t.Fatalf("login page: %v %v\n%s\n%s", err, resp, tail(body, 2000), logs)
	}
	t.Logf("login page served (%d bytes)", len(body))
	// other PHP files and Roundcube's internals are not served
	for _, p := range []string{"program/include/iniset.php", "plugins/archive/archive.php", "config/defaults.inc.php"} {
		if resp, err := c.Get(base + p); err == nil {
			if resp.StatusCode == 200 {
				t.Errorf("%s served", p)
			}
			resp.Body.Close()
		}
	}
	// a static asset of the skin is served
	if resp, err := c.Get(base + "skins/elastic/images/logo.svg"); err != nil || resp.StatusCode != 200 {
		t.Errorf("skin asset: %v %v", err, resp)
	} else {
		resp.Body.Close()
	}
	// log in: the token from the form, then Roundcube asks IMAP on localhost:143
	tok := ""
	if i := strings.Index(body, `name="_token" value="`); i >= 0 {
		rest := body[i+len(`name="_token" value="`):]
		tok = rest[:strings.IndexByte(rest, '"')]
	}
	form := url.Values{"_token": {tok}, "_task": {"login"}, "_action": {"login"}, "_timezone": {"UTC"}, "_user": {"info@shop.com"}, "_pass": {"secret"}}
	resp, err = c.PostForm(base+"?_task=login", form)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	errs, _ := os.ReadFile(filepath.Join(r.m.WebmailState, "logs", "errors.log"))
	if !strings.Contains(string(errs), "localhost:143") && !strings.Contains(string(b), "storage server") {
		t.Errorf("login did not reach IMAP:\n%s\n%s", tail(string(b), 1500), errs)
	}
}
