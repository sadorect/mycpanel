package domains

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Apps are told https when a tunnel on this machine says so, and never
// because a visitor from elsewhere does. Real requests through a real nginx.
func TestAppsSeeTheVisitorsSchemeThroughATunnel(t *testing.T) {
	bin, err := exec.LookPath("nginx")
	if err != nil {
		t.Skip("nginx not installed")
	}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, strings.Join(r.Header.Values("X-Forwarded-Proto"), ","))
	}))
	defer app.Close()
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()

	d := t.TempDir()
	os.Chmod(d, 0o755)
	os.MkdirAll(d+"/site/logs", 0o755)
	copyFastCGIParams(d)
	web, _ := NewWebServer("nginx", d)
	conf, err := web.Render(vhost{Domain: "example.com", DocRoot: d + "/site", LogDir: d + "/site/logs", RootProxy: app.Listener.Addr().(*net.TCPAddr).Port})
	if err != nil {
		t.Fatal(err)
	}
	conf = strings.Replace(strings.Replace(conf, "listen 80;", fmt.Sprintf("listen %d;", port), 1), "listen [::]:80;", "", 1)
	// real_ip: the usual setup behind cloudflared, where $remote_addr is the visitor
	os.WriteFile(d+"/nginx.conf", []byte("daemon off;\npid "+d+"/nginx.pid;\nerror_log "+d+"/error.log;\nevents {}\nhttp {\n  access_log off;\n"+nginxTempPaths(d)+
		"  set_real_ip_from 127.0.0.1;\n  real_ip_header CF-Connecting-IP;\n"+conf+"\n}\n"), 0o644)
	cmd := exec.Command(bin, "-p", d, "-c", d+"/nginx.conf", "-e", d+"/error.log")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Signal(os.Interrupt); cmd.Wait() }()

	get := func(ip, proto string) string {
		t.Helper()
		var last error
		for i := 0; i < 50; i++ {
			req, _ := http.NewRequest("GET", fmt.Sprintf("http://%s/", net.JoinHostPort(ip, fmt.Sprint(port))), nil)
			req.Host = "example.com"
			req.Header.Set("CF-Connecting-IP", "203.0.113.9")
			if proto != "" {
				req.Header.Set("X-Forwarded-Proto", proto)
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				last = err
				time.Sleep(100 * time.Millisecond)
				continue
			}
			defer res.Body.Close()
			b, _ := io.ReadAll(res.Body)
			return string(b)
		}
		log, _ := os.ReadFile(d + "/error.log")
		t.Fatalf("nginx does not answer: %v\n%s", last, log)
		return ""
	}
	for proto, want := range map[string]string{"https": "https", "http": "http", "": "http", "https,http": "http", "ftp": "http"} {
		if got := get("127.0.0.1", proto); got != want {
			t.Errorf("tunnel says %q: app saw %q, want %q", proto, got, want)
		}
	}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
			if got := get(n.IP.String(), "https"); got != "http" {
				t.Errorf("a visitor from %s claimed https and the app saw %q", n.IP, got)
			}
			return
		}
	}
	t.Log("no other address on this machine: the spoofing check did not run")
}
