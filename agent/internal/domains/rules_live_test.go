package domains

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRulesLive serves a site's rules from a real web server and checks
// the answers: RULES_LIVE=apache (the local apache2, unprivileged) or
// RULES_LIVE=nginx (nginx:1.27-alpine in Docker, host network).
func TestRulesLive(t *testing.T) {
	kind := os.Getenv("RULES_LIVE")
	if kind == "" {
		t.Skip("RULES_LIVE=apache|nginx runs this against a real web server")
	}
	d, err := os.MkdirTemp("", "mycpanel-rules-")
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("RULES_KEEP") == "" {
		defer os.RemoveAll(d)
	}
	_ = os.Chmod(d, 0o755)
	doc := filepath.Join(d, "site")
	for f, body := range map[string]string{"index.html": "home", "404.html": "custom 404", "admin/index.html": "admin area", "admin/inner/index.html": "inner area", "new/index.html": "new page"} {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(doc, f)), 0o755)
		_ = os.WriteFile(filepath.Join(doc, f), []byte(body), 0o644)
	}
	_ = os.MkdirAll(filepath.Join(d, "logs"), 0o777)
	_ = os.Chmod(filepath.Join(d, "logs"), 0o777)

	m := &Manager{AuthDir: filepath.Join(d, "auth")}
	rules, err := normalizeRules(Rules{
		Canonical: "bare",
		Redirects: []Redirect{{From: "/old", To: "/new/"}, {From: "/shop", To: "https://shop.example.net", Prefix: true, Code: 302}},
		Protected: []Protected{
			{Path: "/admin", Realm: "Staff", Users: []ProtectedUser{{Name: "ann", Password: "correct horse"}}},
			{Path: "/admin/inner", Users: []ProtectedUser{{Name: "bob", Password: "battery staple"}}},
		},
		ErrorPages: map[string]string{"404": "/404.html"},
	})
	if err != nil {
		t.Fatal(err)
	}
	steps, err := m.authSteps("example.com", nil, &rules)
	if err != nil || steps[0].Do() != nil {
		t.Fatalf("password files: %v", err)
	}
	_ = filepath.Walk(m.AuthDir, func(p string, _ os.FileInfo, _ error) error { return os.Chmod(p, 0o755) })
	rec := Record{Domain: "example.com", Rules: &rules}

	web, _ := NewWebServer(kind, d)
	conf, err := web.Render(vhost{Domain: "example.com", DocRoot: doc, LogDir: filepath.Join(d, "logs"), Rules: m.renderRules(rec)})
	if err != nil {
		t.Fatal(err)
	}
	port := "18091"
	switch kind {
	case "apache":
		port = "18091"
		startApache(t, d, strings.Replace(conf, "<VirtualHost *:80>", "<VirtualHost *:"+port+">", 1), port)
	case "nginx":
		port = "18092"
		conf = strings.Replace(conf, "listen 80;", "listen "+port+";", 1)
		conf = strings.Replace(conf, "listen [::]:80;", "", 1)
		startNginx(t, d, conf)
	default:
		t.Fatalf("RULES_LIVE=%s", kind)
	}

	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	type resp struct {
		code     int
		location string
		body     string
	}
	get := func(host, path, user, pass string) resp {
		req, _ := http.NewRequest("GET", "http://127.0.0.1:"+port+path, nil)
		req.Host = host
		if user != "" {
			req.SetBasicAuth(user, pass)
		}
		var r *http.Response
		for i := 0; i < 50; i++ {
			if r, err = client.Do(req); err == nil {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return resp{r.StatusCode, r.Header.Get("Location"), string(b)}
	}
	check := func(name string, got resp, code int, loc, body string) {
		t.Helper()
		if got.code != code || (loc != "" && !strings.HasSuffix(got.location, loc)) || (body != "" && !strings.Contains(got.body, body)) {
			t.Errorf("%s: got %d %q %q, want %d %q %q", name, got.code, got.location, firstLine(got.body), code, loc, body)
		}
	}
	check("home", get("example.com", "/", "", ""), 200, "", "home")
	check("www goes to the bare name", get("www.example.com", "/x?y=1", "", ""), 301, "://example.com/x?y=1", "")
	check("exact redirect keeps the query", get("example.com", "/old?ref=1", "", ""), 301, "/new/?ref=1", "")
	check("prefix redirect", get("example.com", "/shop/cart/1", "", ""), 302, "https://shop.example.net/cart/1", "")
	check("prefix redirect of the path itself", get("example.com", "/shop", "", ""), 302, "https://shop.example.net", "")
	check("not a prefix", get("example.com", "/shopping", "", ""), 404, "", "custom 404")
	check("custom 404", get("example.com", "/missing", "", ""), 404, "", "custom 404")
	check("protected without a password", get("example.com", "/admin/", "", ""), 401, "", "")
	check("protected, wrong password", get("example.com", "/admin/", "ann", "wrong"), 401, "", "")
	check("protected, right password", get("example.com", "/admin/", "ann", "correct horse"), 200, "", "admin area")
	check("inner folder: its own users", get("example.com", "/admin/inner/", "ann", "correct horse"), 401, "", "")
	check("inner folder: right user", get("example.com", "/admin/inner/", "bob", "battery staple"), 200, "", "inner area")
	check("a sibling path is not protected", get("example.com", "/administrator", "", ""), 404, "", "custom 404")
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 80 {
		s = s[:80]
	}
	return s
}

func startApache(t *testing.T, d, conf, port string) {
	bin := "/usr/sbin/apache2"
	mods := "/usr/lib/apache2/modules"
	if _, err := os.Stat(bin); err != nil {
		t.Skip("apache2 not installed")
	}
	_ = os.WriteFile(filepath.Join(d, "vhost.conf"), []byte(conf), 0o644)
	var lines []string
	for _, mod := range []string{"mpm_event", "authz_core", "authz_user", "authn_core", "authn_file", "auth_basic", "dir", "alias", "mime", "rewrite"} {
		lines = append(lines, fmt.Sprintf("LoadModule %s_module %s/mod_%s.so", mod, mods, mod))
	}
	main := strings.Join(append(lines,
		`ServerRoot "`+d+`"`, `PidFile "`+d+`/httpd.pid"`, `ServerName localhost`, `Listen 127.0.0.1:`+port,
		`ErrorLog "`+d+`/error.log"`, `TypesConfig /etc/mime.types`, `LogFormat "%h %l %u %t \"%r\" %>s %b" combined`, `Include "`+d+`/vhost.conf"`, ``), "\n")
	_ = os.WriteFile(filepath.Join(d, "httpd.conf"), []byte(main), 0o644)
	cmd := exec.Command(bin, "-f", filepath.Join(d, "httpd.conf"), "-DFOREGROUND")
	cmd.Env = append(os.Environ(), "APACHE_RUN_DIR="+d, "APACHE_LOCK_DIR="+d)
	out, _ := os.Create(filepath.Join(d, "apache.out"))
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			b, _ := os.ReadFile(filepath.Join(d, "apache.out"))
			e, _ := os.ReadFile(filepath.Join(d, "error.log"))
			t.Logf("apache:\n%s\n%s\n%s", b, e, conf)
		}
	})
}

func startNginx(t *testing.T, d, conf string) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not installed")
	}
	_ = os.WriteFile(filepath.Join(d, "site.conf"), []byte(conf), 0o644)
	name := fmt.Sprintf("mycpanel-rules-%d", time.Now().UnixNano())
	out, err := exec.Command("docker", "--context", "default", "run", "-d", "--rm", "--name", name, "--network", "host",
		"-v", d+":"+d, "-v", filepath.Join(d, "site.conf")+":/etc/nginx/conf.d/default.conf:ro", "nginx:1.27-alpine").CombinedOutput()
	if err != nil {
		t.Fatalf("docker: %v %s", err, out)
	}
	t.Cleanup(func() {
		if t.Failed() {
			logs, _ := exec.Command("docker", "--context", "default", "logs", name).CombinedOutput()
			t.Logf("nginx:\n%s\n%s", logs, conf)
		}
		_ = exec.Command("docker", "--context", "default", "rm", "-f", name).Run()
	})
}
