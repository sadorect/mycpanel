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
	calls     []string
	testFails bool
}

func (h *host) run(_ context.Context, name string, args ...string) ([]byte, error) {
	h.calls = append(h.calls, name+" "+strings.Join(args, " "))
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
	return &Site{Host: hostname, Port: 8443, Root: "/var/www/mycpanel/web/public", PHPSocket: "/run/php/php8.4-fpm.sock", ReverbPort: 8081,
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
			conf, link := s.paths()
			b, _ := os.ReadFile(conf)
			for _, want := range map[string][]string{
				"nginx":  {"listen 8443 ssl default_server;", "server_name panel.example.com;", "return 301 https://panel.example.com:8443$request_uri;", "proxy_pass http://127.0.0.1:8081;", "fastcgi_pass unix:/run/php/php8.4-fpm.sock;", s.SelfDir + "/fullchain.pem"},
				"apache": {"Listen 8443", "<VirtualHost *:8443>", `"https://panel.example.com:8443/$1"`, `"http://127.0.0.1:8081$1" upgrade=websocket`, "proxy:unix:/run/php/php8.4-fpm.sock|", s.SelfDir + "/fullchain.pem"},
			}[kind] {
				if !strings.Contains(string(b), want) {
					t.Errorf("config lacks %q:\n%s", want, b)
				}
			}
			if _, err := os.Lstat(link); err != nil {
				t.Error("not enabled")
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

func TestARefusedConfigIsPutBack(t *testing.T) {
	s, h := newSite(t, "nginx", "")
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
	h.testFails = false
	if err := s.Ensure(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(conf)
	if !strings.Contains(string(b), "server_name _;") || strings.Contains(string(b), "listen 80;") {
		t.Errorf("IP-only panel:\n%s", b)
	}
	if st := s.Status(); st.URL != "https://SERVER-IP:8443/" {
		t.Error(st.URL)
	}
	if _, err := s.ObtainCertificate(context.Background()); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("no hostname: %v", err)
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
	b, _ = os.ReadFile(conf)
	if st.SelfSigned || st.Cert == nil || !strings.Contains(string(b), "ssl_certificate "+chain+";") {
		t.Fatalf("%+v\n%s", st, b)
	}
	if tried, _ := s.RenewDue(context.Background()); tried {
		t.Error("renewed a fresh certificate")
	}
}

// The real web servers accept the panel's vhost.
func TestPanelVhostSyntax(t *testing.T) {
	if _, err := os.Stat("/usr/lib/apache2/modules/mod_ssl.so"); err == nil {
		s, _ := newSite(t, "apache", "panel.example.com")
		s.Root = t.TempDir()
		s.Ensure()
		conf, _ := s.paths()
		d := filepath.Dir(conf)
		mods := "/usr/lib/apache2/modules"
		var lm []string
		for _, m := range []string{"mpm_event", "authz_core", "dir", "proxy", "proxy_fcgi", "proxy_http", "alias", "ssl", "socache_shmcb", "headers", "mime", "http2"} {
			lm = append(lm, "LoadModule "+m+"_module "+mods+"/mod_"+m+".so")
		}
		main := "ServerRoot " + d + "\nPidFile " + d + "/p.pid\nServerName localhost\nListen 127.0.0.1:18081\nErrorLog " + d + "/e.log\nTypesConfig /etc/mime.types\n" + strings.Join(lm, "\n") + "\nInclude " + conf + "\n"
		os.WriteFile(d+"/main.conf", []byte(strings.ReplaceAll(main, "TypesConfig /etc/mime.types\n", "")), 0o644)
		out, err := exec.Command("apache2", "-t", "-f", d+"/main.conf").CombinedOutput()
		t.Logf("apache: %s", strings.TrimSpace(string(out)))
		if err != nil {
			b, _ := os.ReadFile(conf)
			t.Errorf("apache: %s\n%s", out, b)
		}
	}
	if _, err := exec.LookPath("nginx"); err == nil {
		s, _ := newSite(t, "nginx", "panel.example.com")
		s.Ensure()
		conf, _ := s.paths()
		d := filepath.Dir(conf)
		// as an ordinary user (CI): no default log under /var/log, no port 80
		rendered, _ := os.ReadFile(conf)
		check := strings.NewReplacer("listen 80;", "listen 18080;", "listen [::]:80;", "listen [::]:18080;").Replace(string(rendered))
		os.WriteFile(d+"/check.conf", []byte(check), 0o644)
		os.WriteFile(d+"/nginx.conf", []byte("pid "+d+"/n.pid;\nerror_log "+d+"/e.log;\nevents {}\nhttp {\n access_log off;\n client_body_temp_path "+d+"/tb;\n proxy_temp_path "+d+"/tp;\n fastcgi_temp_path "+d+"/tf;\n uwsgi_temp_path "+d+"/tu;\n scgi_temp_path "+d+"/ts;\n include "+d+"/check.conf;\n}\n"), 0o644)
		b, _ := os.ReadFile("/etc/nginx/fastcgi_params")
		os.WriteFile(d+"/fastcgi_params", b, 0o644)
		out, err := exec.Command("nginx", "-t", "-p", d, "-c", d+"/nginx.conf").CombinedOutput()
		t.Logf("nginx: %s", strings.TrimSpace(string(out)))
		if err != nil {
			b, _ := os.ReadFile(conf)
			t.Errorf("nginx: %s\n%s", out, b)
		}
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
	conf, _ := nginx.paths()
	b, _ := os.ReadFile(conf)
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

	apache, _ := newSite(t, "apache", "panel.example.com")
	if err := apache.Ensure(); err != nil {
		t.Fatal(err)
	}
	conf, _ = apache.paths()
	b, _ = os.ReadFile(conf)
	m := regexp.MustCompile(`ProxyPassMatch\s+"([^"]+)"`).FindStringSubmatch(string(b))
	if m == nil {
		t.Fatalf("no ProxyPassMatch for Reverb in the Apache vhost:\n%s", b)
	}
	re, err := regexp.Compile(m[1])
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ours {
		if re.MatchString(p) {
			t.Errorf("apache: %s also takes %s (the panel's own page)", m[1], p)
		}
	}
	for _, p := range reverbs {
		if !re.MatchString(strings.SplitN(p, "?", 2)[0]) {
			t.Errorf("apache: %s does not take %s (Reverb's WebSocket)", m[1], p)
		}
	}
}
