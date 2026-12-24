package panelsite

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/certs"
	"github.com/sadorect/mycpanel/agent/internal/certs/acmetest"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
)

type host struct {
	calls      []string
	testFails  bool // the sites' server
	panelFails bool // the panel's own nginx
}

func (h *host) run(_ context.Context, name string, args ...string) ([]byte, error) {
	h.calls = append(h.calls, name+" "+strings.Join(args, " "))
	if name == "nginx" && len(args) > 1 && args[1] == "-c" {
		if h.panelFails {
			return nil, &execx.ExitError{Err: errors.New("exit 1"), Stderr: "bad panel config"}
		}
		return nil, nil
	}
	if (name == "nginx" || name == "apache2ctl") && h.testFails {
		return nil, &execx.ExitError{Err: errors.New("exit 1"), Stderr: "bad config"}
	}
	if name == "systemctl" && args[0] == "is-active" {
		return []byte("active\n"), nil
	}
	return nil, nil
}

func newSite(t *testing.T, kind, hostname string) (*Site, *host) {
	root := t.TempDir()
	web, _ := domains.NewWebServer(kind, filepath.Join(root, "etc"))
	os.MkdirAll(web.AvailableDir, 0o755)
	os.MkdirAll(web.EnabledDir, 0o755)
	h := &host{}
	return &Site{Host: hostname, Port: 8443, Root: "/var/www/mycpanel/web/public", PHPSocket: "/run/mycpanel-panel/php-fpm.sock", ReverbPort: 8081,
		User: "mycpanel", Dir: filepath.Join(root, "panel-web"), NginxEtc: "/etc/nginx", PIDFile: filepath.Join(root, "panel.pid"),
		Web: web, SelfDir: filepath.Join(root, "panel-cert"), Run: h.run}, h
}

func TestPanelStartsWithASelfSignedCertificate(t *testing.T) {
	for _, kind := range []string{"nginx", "apache"} {
		t.Run(kind, func(t *testing.T) {
			s, h := newSite(t, kind, "panel.example.com")
			if err := s.Validate(); err != nil {
				t.Fatal(err)
			}
			if err := s.Ensure(); err != nil {
				t.Fatal(err)
			}
			own, _ := os.ReadFile(s.ConfPath())
			for _, want := range []string{"user mycpanel mycpanel;", "listen 8443 ssl default_server;", "server_name panel.example.com;", "proxy_pass http://127.0.0.1:8081;",
				"fastcgi_pass unix:/run/mycpanel-panel/php-fpm.sock;", s.SelfDir + "/fullchain.pem", "gzip on;", "immutable"} {
				if !strings.Contains(string(own), want) {
					t.Errorf("the panel's nginx lacks %q:\n%s", want, own)
				}
			}
			// the sites' server redirects the hostname and can reach nothing of the panel's
			conf, link := s.paths()
			b, _ := os.ReadFile(conf)
			want := map[string]string{"nginx": "return 301 https://panel.example.com:8443$request_uri;", "apache": `"https://panel.example.com:8443/$1"`}[kind]
			if !strings.Contains(string(b), want) {
				t.Errorf("no redirect:\n%s", b)
			}
			for _, no := range []string{s.PHPSocket, s.Root, s.SelfDir, "8081", "listen 8443", "Listen 8443"} {
				if strings.Contains(string(b), no) {
					t.Errorf("the sites' web server is told about %s:\n%s", no, b)
				}
			}
			if _, err := os.Lstat(link); err != nil {
				t.Error("not enabled")
			}
			if !strings.Contains(strings.Join(h.calls, "\n"), "systemctl reload-or-restart "+Unit) {
				t.Errorf("the panel's nginx was not (re)started: %v", h.calls)
			}
			pemBytes, _ := os.ReadFile(filepath.Join(s.SelfDir, "fullchain.pem"))
			blk, _ := pem.Decode(pemBytes)
			c, err := x509.ParseCertificate(blk.Bytes)
			if err != nil || c.DNSNames[0] != "panel.example.com" {
				t.Fatalf("%v %v", c, err)
			}
			if fi, _ := os.Stat(filepath.Join(s.SelfDir, "privkey.pem")); fi.Mode().Perm() != 0o600 {
				t.Error("key readable")
			}
			if st := s.Status(); !st.SelfSigned || st.URL != "https://panel.example.com:8443/" {
				t.Errorf("%+v", st)
			}
			// unchanged: no reload
			n := len(h.calls)
			s.Ensure()
			if len(h.calls) != n {
				t.Errorf("rewrote an unchanged config: %v", h.calls[n:])
			}
		})
	}
}

func TestThePanelNeedsItsOwnAccount(t *testing.T) {
	for user, ok := range map[string]bool{"mycpanel": true, "root": false, "www-data": false, "": false, "a b": false, "x;y": false} {
		s, _ := newSite(t, "nginx", "")
		s.User = user
		if (s.Validate() == nil) != ok {
			t.Errorf("%q: %v", user, s.Validate())
		}
	}
}

func TestARefusedConfigIsPutBack(t *testing.T) {
	// the sites' server refuses the port-80 vhost
	s, h := newSite(t, "nginx", "panel.example.com")
	h.testFails = true
	if err := s.Ensure(); err == nil {
		t.Fatal("want error")
	}
	conf, link := s.paths()
	if _, err := os.Stat(conf); err == nil {
		t.Error("new config left behind")
	}
	if _, err := os.Lstat(link); err == nil {
		t.Error("link left behind")
	}
	// the panel's nginx refuses a change: the working one stays
	h.testFails = false
	if err := s.Ensure(); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(s.ConfPath())
	s.ReverbPort, h.panelFails = 8082, true
	if err := s.Ensure(); err == nil || !strings.Contains(err.Error(), "bad panel config") {
		t.Fatalf("want the panel's error, got %v", err)
	}
	if after, _ := os.ReadFile(s.ConfPath()); string(after) != string(before) {
		t.Error("the working config was not put back")
	}
}

// Agents before 0.3 served the panel from the sites' web server.
func TestThePanelLeavesTheSitesServer(t *testing.T) {
	for _, hostname := range []string{"", "panel.example.com"} {
		s, h := newSite(t, "nginx", hostname)
		conf, link := s.paths()
		os.WriteFile(conf, []byte("server { listen 8443 ssl; }"), 0o644)
		os.Symlink(conf, link)
		if err := s.Ensure(); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(conf); strings.Contains(string(b), "8443 ssl") {
			t.Errorf("still served there:\n%s", b)
		}
		_, err := os.Lstat(link)
		if (err == nil) != (hostname != "") {
			t.Errorf("host %q: link: %v", hostname, err)
		}
		// its port is free before the panel's nginx starts
		all := strings.Join(h.calls, "\n")
		if i, j := strings.Index(all, "systemctl reload -- nginx.service"), strings.Index(all, Unit); i < 0 || j < i {
			t.Errorf("order: %s", all)
		}
		if hostname == "" {
			own, _ := os.ReadFile(s.ConfPath())
			if !strings.Contains(string(own), "server_name _;") {
				t.Errorf("IP-only panel:\n%s", own)
			}
			if st := s.Status(); st.URL != "https://SERVER-IP:8443/" {
				t.Error(st.URL)
			}
			if _, err := s.ObtainCertificate(context.Background()); domains.KindOf(err) != domains.KindInvalid {
				t.Errorf("no hostname: %v", err)
			}
		}
	}
}

func TestLetsEncryptReplacesTheSelfSignedCertificate(t *testing.T) {
	ca, err := acmetest.New()
	if err != nil {
		t.Fatal(err)
	}
	acmeSrv := httptest.NewTLSServer(ca.Handler())
	defer acmeSrv.Close()
	ca.BaseURL = acmeSrv.URL
	s, _ := newSite(t, "nginx", "panel.example.com")
	root := filepath.Dir(s.SelfDir)
	cm := &certs.Manager{DirectoryURL: acmeSrv.URL + "/dir", Email: "admin@example.com", StateDir: filepath.Join(root, "certs"),
		Webroot: filepath.Join(root, "webroot"), HTTPClient: acmeSrv.Client(), Timeout: 30 * time.Second}
	cm.EnsureDirs()
	s.Certs = cm
	web := httptest.NewServer(http.FileServer(http.Dir(cm.Webroot)))
	defer web.Close()
	ca.HTTPAddr = strings.TrimPrefix(web.URL, "http://")

	if err := s.Ensure(); err != nil {
		t.Fatal(err)
	}
	conf, _ := s.paths()
	b, _ := os.ReadFile(conf)
	if !strings.Contains(string(b), "root "+cm.Webroot+";") {
		t.Errorf("port 80 does not answer the check:\n%s", b)
	}
	tried, err := s.RenewDue(context.Background())
	if !tried || err != nil {
		t.Fatalf("%v %v", tried, err)
	}
	st := s.Status()
	chain, _ := s.Certs.Paths("panel.example.com")
	b, _ = os.ReadFile(s.ConfPath())
	if st.SelfSigned || st.Cert == nil || !strings.Contains(string(b), "ssl_certificate "+chain+";") {
		t.Fatalf("%+v\n%s", st, b)
	}
	if tried, _ := s.RenewDue(context.Background()); tried {
		t.Error("renewed a fresh certificate")
	}
}

// A real nginx accepts the panel's configuration, and both servers the
// port-80 vhost.
func TestPanelSyntax(t *testing.T) {
	if _, err := exec.LookPath("nginx"); err != nil {
		t.Skip("nginx not installed")
	}
	s, _ := newSite(t, "nginx", "panel.example.com")
	if err := s.Ensure(); err != nil {
		t.Fatal(err)
	}
	own, _ := os.ReadFile(s.ConfPath())
	check := string(own)
	if os.Geteuid() != 0 {
		check = strings.Replace(check, "user mycpanel mycpanel;\n", "", 1)
	} else {
		check = strings.Replace(check, "user mycpanel mycpanel;\n", "user nobody nogroup;\n", 1)
	}
	if out, _ := exec.Command("nginx", "-v").CombinedOutput(); !domains.NginxHTTP2On(string(out)) {
		check = strings.Replace(check, "        http2 on;\n", "", 1) // supported systems have 1.26+
	}
	os.WriteFile(s.ConfPath(), []byte(check), 0o644)
	if out, err := exec.Command("nginx", "-t", "-p", s.Dir, "-c", s.ConfPath()).CombinedOutput(); err != nil {
		t.Errorf("nginx: %s\n%s", out, check)
	}
	vhost, _ := s.RenderPort80()
	vhost = strings.NewReplacer("listen 80;", "listen 18080;", "listen [::]:80;", "listen [::]:18080;").Replace(vhost)
	d := s.Dir
	os.WriteFile(d+"/vhost.conf", []byte("pid "+d+"/n.pid;\nerror_log "+d+"/e.log;\nevents {}\nhttp {\n access_log off;\n client_body_temp_path "+d+"/tb;\n proxy_temp_path "+d+"/tp;\n fastcgi_temp_path "+d+"/tf;\n uwsgi_temp_path "+d+"/tu;\n scgi_temp_path "+d+"/ts;\n"+vhost+"}\n"), 0o644)
	if out, err := exec.Command("nginx", "-t", "-p", d, "-c", d+"/vhost.conf").CombinedOutput(); err != nil {
		t.Errorf("nginx, port 80: %s\n%s", out, vhost)
	}
}

func TestPort80SyntaxOnApache(t *testing.T) {
	mods := "/usr/lib/apache2/modules"
	if _, err := os.Stat(mods + "/mod_alias.so"); err != nil {
		t.Skip("apache2 not installed")
	}
	s, _ := newSite(t, "apache", "panel.example.com")
	vhost, err := s.RenderPort80()
	if err != nil {
		t.Fatal(err)
	}
	d := t.TempDir()
	main := "ServerRoot " + d + "\nPidFile " + d + "/p.pid\nServerName localhost\nListen 127.0.0.1:18081\nErrorLog " + d + "/e.log\n"
	for _, m := range []string{"mpm_event", "authz_core", "alias"} {
		main += "LoadModule " + m + "_module " + mods + "/mod_" + m + ".so\n"
	}
	os.WriteFile(d+"/main.conf", []byte(main+vhost), 0o644)
	if out, err := exec.Command("/usr/sbin/apache2", "-t", "-f", d+"/main.conf").CombinedOutput(); err != nil {
		t.Errorf("apache: %s\n%s", out, vhost)
	}
}

// Reverb gets /app/KEY (its WebSocket), never the panel's own pages that merely
// start with "app": /apps (the Apps page) and /apple-touch-icon.png.
func TestOnlyReverbsPathIsProxied(t *testing.T) {
	ours := []string{"/apps", "/apps/", "/apple-touch-icon.png", "/app-icon.svg", "/application", "/appx/abc"}
	reverbs := []string{"/app/abc123", "/app/abc123?protocol=7&client=js", "/app/"}

	nginx, _ := newSite(t, "nginx", "panel.example.com")
	if err := nginx.Ensure(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(nginx.ConfPath())
	loc := regexp.MustCompile(`(?m)^\s*location\s+(\S+)\s*\{`).FindAllStringSubmatch(string(b), -1)
	var prefix string
	for _, m := range loc {
		if strings.HasPrefix(m[1], "/app") {
			prefix = m[1]
		}
	}
	if prefix == "" {
		t.Fatalf("no /app location for Reverb in the nginx vhost:\n%s", b)
	}
	// nginx: a plain "location /x" matches every path that starts with /x
	for _, p := range ours {
		if strings.HasPrefix(p, prefix) {
			t.Errorf("nginx: location %s also takes %s (the panel's own page)", prefix, p)
		}
	}
	for _, p := range reverbs {
		if !strings.HasPrefix(p, prefix) {
			t.Errorf("nginx: location %s does not take %s (Reverb's WebSocket)", prefix, p)
		}
	}
}
