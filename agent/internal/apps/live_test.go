package apps

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestLiveProxy sends real traffic through a real web server configured
// by the generated vhost: APPS_LIVE=apache runs the local apache2 as the
// current user; APPS_LIVE=nginx runs nginx:1.27-alpine with Docker (host
// network). The site listens on 127.0.0.1:18080 instead of 80.
func TestLiveProxy(t *testing.T) {
	kind := os.Getenv("APPS_LIVE")
	if kind == "" {
		t.Skip("set APPS_LIVE=apache or nginx")
	}
	r := newRig(t, kind)
	r.m.PortFree = nil // real ports
	rec, _ := r.dm.Get("shop.com")
	docroot := rec.DocRoot
	os.WriteFile(filepath.Join(docroot, "index.html"), []byte("static page\n"), 0o644)
	os.WriteFile(filepath.Join(docroot, "apix"), []byte("static apix\n"), 0o644)

	api, err := r.m.Set(SetSpec{Domain: "shop.com", Name: "api", Command: "./api", Path: "/api"})
	if err != nil {
		t.Fatal(err)
	}
	backend(t, api.App.Port, "api")

	conf := strings.NewReplacer("*:80>", "*:18080>", "listen 80;", "listen 127.0.0.1:18080;", "listen [::]:80;", "", "include fastcgi_params;", "include /etc/nginx/fastcgi_params;").Replace(r.vhost(t))
	confPath := filepath.Join(r.root, "live-vhost.conf")
	os.WriteFile(confPath, []byte(conf), 0o644)
	start(t, kind, r.root, confPath)

	check := func(path, want string) {
		t.Helper()
		body, err := fetch(path)
		if err != nil || !strings.Contains(body, want) {
			t.Errorf("GET %s: %q %v (want %q)", path, body, err, want)
		}
	}
	check("/api/hello?x=1", "api saw /api/hello?x=1 host=shop.com proto=http")
	check("/api", "api saw /api host=shop.com")
	check("/index.html", "static page")
	check("/apix", "static apix") // a path that only starts like the app's stays with the site
	websocket(t, "/api/socket")

	// an app for the whole site: the static file now comes from the app
	if _, err := r.m.Set(SetSpec{Domain: "shop.com", Name: "web", Command: "./web", Path: "/"}); err != nil {
		t.Fatal(err)
	}
	list, _ := r.m.List(context.Background(), "shop.com", "")
	for _, a := range list {
		if a.Name == "web" {
			backend(t, a.Port, "web")
		}
	}
	conf = strings.NewReplacer("*:80>", "*:18080>", "listen 80;", "listen 127.0.0.1:18080;", "listen [::]:80;", "", "include fastcgi_params;", "include /etc/nginx/fastcgi_params;").Replace(r.vhost(t))
	os.WriteFile(confPath, []byte(conf), 0o644)
	reload(t, kind, r.root, confPath)
	check("/index.html", "web saw /index.html host=shop.com")
	check("/api/x", "api saw /api/x")
	websocket(t, "/")
}

func fetch(path string) (string, error) {
	req, _ := http.NewRequest("GET", "http://127.0.0.1:18080"+path, nil)
	req.Host = "shop.com"
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return fmt.Sprintf("%d %s", res.StatusCode, b), nil
}

// backend answers with what it saw, and echoes over a raw WebSocket upgrade.
func backend(t *testing.T, port int, name string) {
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			h := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
			c, rw, _ := w.(http.Hijacker).Hijack()
			defer c.Close()
			fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(h[:]))
			rw.Flush()
			buf := make([]byte, 64)
			n, _ := rw.Read(buf)
			c.Write(append([]byte(name+" echo:"), buf[:n]...))
			return
		}
		fmt.Fprintf(w, "%s saw %s host=%s proto=%s for=%s\n", name, r.URL.RequestURI(), r.Host, r.Header.Get("X-Forwarded-Proto"), r.Header.Get("X-Forwarded-For"))
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
}

func websocket(t *testing.T, path string) {
	t.Helper()
	c, err := net.DialTimeout("tcp", "127.0.0.1:18080", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: shop.com\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", path)
	br := bufio.NewReader(c)
	status, _ := br.ReadString('\n')
	if !strings.Contains(status, "101") {
		t.Errorf("websocket %s: %q", path, status)
		return
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil || line == "\r\n" {
			break
		}
	}
	c.Write([]byte("ping"))
	buf := make([]byte, 64)
	n, _ := br.Read(buf)
	if !strings.Contains(string(buf[:n]), "echo:ping") {
		t.Errorf("websocket %s echo: %q", path, buf[:n])
	}
}

func start(t *testing.T, kind, root, vhost string) {
	t.Helper()
	switch kind {
	case "apache":
		mods := "/usr/lib/apache2/modules"
		var b strings.Builder
		fmt.Fprintf(&b, "ServerRoot %q\nPidFile %q\nServerName localhost\nListen 127.0.0.1:18080\nErrorLog %q\nLogFormat \"%%h %%r %%>s\" combined\n", root, root+"/httpd.pid", root+"/error.log")
		for _, m := range []string{"mpm_event", "authz_core", "dir", "proxy", "proxy_fcgi", "proxy_http", "alias", "headers", "log_config", "unixd"} {
			if _, err := os.Stat(mods + "/mod_" + m + ".so"); err == nil {
				fmt.Fprintf(&b, "LoadModule %s_module %s/mod_%s.so\n", m, mods, m)
			}
		}
		fmt.Fprintf(&b, "Include %q\n", vhost)
		os.WriteFile(root+"/httpd.conf", []byte(b.String()), 0o644)
		if out, err := exec.Command("apache2", "-f", root+"/httpd.conf", "-k", "start").CombinedOutput(); err != nil {
			b, _ := os.ReadFile(root + "/error.log")
			t.Fatalf("apache: %v %s %s", err, out, b)
		}
		t.Cleanup(func() { exec.Command("apache2", "-f", root+"/httpd.conf", "-k", "stop").Run(); time.Sleep(time.Second) })
	case "nginx":
		main := fmt.Sprintf("user root;\npid /tmp/nginx.pid;\nerror_log stderr;\nevents {}\nhttp {\n  access_log off;\n  include %s;\n}\n", vhost)
		os.WriteFile(root+"/nginx.conf", []byte(main), 0o644)
		name := "mycpanel-apps-live"
		exec.Command("docker", "--context", "default", "rm", "-f", name).Run()
		out, err := exec.Command("docker", "--context", "default", "run", "-d", "--name", name, "--network", "host", "-v", root+":"+root,
			"nginx:1.27-alpine", "nginx", "-p", "/etc/nginx/", "-g", "daemon off;", "-c", root+"/nginx.conf").CombinedOutput()
		if err != nil {
			t.Fatalf("nginx: %v %s", err, out)
		}
		t.Cleanup(func() { exec.Command("docker", "--context", "default", "rm", "-f", name).Run() })
	}
	waitUp(t)
}

func reload(t *testing.T, kind, root, vhost string) {
	t.Helper()
	var cmd *exec.Cmd
	if kind == "apache" {
		cmd = exec.Command("apache2", "-f", root+"/httpd.conf", "-k", "graceful")
	} else {
		cmd = exec.Command("docker", "--context", "default", "exec", "mycpanel-apps-live", "nginx", "-p", "/etc/nginx/", "-s", "reload", "-c", root+"/nginx.conf")
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("reload: %v %s", err, out)
	}
	time.Sleep(1500 * time.Millisecond)
	waitUp(t)
}

func waitUp(t *testing.T) {
	for i := 0; i < 50; i++ {
		if c, err := net.Dial("tcp", "127.0.0.1:18080"); err == nil {
			c.Close()
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	out, _ := exec.Command("docker", "--context", "default", "logs", "mycpanel-apps-live").CombinedOutput()
	t.Fatalf("web server did not come up\n%s", out)
}

// TestUnitVerifies has systemd parse a generated unit (systemd-analyze
// verify), run as the current user's account so User= resolves.
func TestUnitVerifies(t *testing.T) {
	if _, err := exec.LookPath("systemd-analyze"); err != nil {
		t.Skip("systemd-analyze not installed")
	}
	me := os.Getenv("USER")
	if me == "" {
		t.Skip("USER not set")
	}
	r := newRig(t, "nginx")
	rec, _ := r.dm.Get("shop.com")
	rec.User = me
	os.MkdirAll(filepath.Join(r.dm.SiteDir(*rec), "app"), 0o755)
	a := App{Domain: "shop.com", Name: "api", User: me, Kind: Custom, Command: `./api --name "100% $HOME" 'quoted'`, Dir: "app", Port: 20005,
		MemoryMB: 256, Unit: UnitName("shop.com", "api")}
	unit, env := r.m.render(a, rec)
	dir := t.TempDir()
	os.MkdirAll(r.m.EnvDir, 0o700)
	os.WriteFile(r.m.envPath(a), []byte(env), 0o600)
	path := filepath.Join(dir, a.Unit)
	os.WriteFile(path, []byte(unit), 0o644)
	out, err := exec.Command("systemd-analyze", "verify", "--man=no", path).CombinedOutput()
	if err != nil || strings.Contains(string(out), a.Unit) {
		t.Fatalf("systemd-analyze: %v\n%s\n---\n%s", err, out, unit)
	}
}
