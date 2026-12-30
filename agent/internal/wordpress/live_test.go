package wordpress

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/files"
)

// TestLive installs the real WordPress from wordpress.org into a real
// MariaDB with the real command-line PHP, then signs in with the password
// it returned. WP_LIVE=1 with WP_DB_NAME, WP_DB_USER, WP_DB_PASSWORD
// (see scripts/test/wordpress-test.sh).
func TestLive(t *testing.T) {
	if os.Getenv("WP_LIVE") == "" {
		t.Skip("set WP_LIVE=1 (needs MariaDB, php-cli and the internet)")
	}
	php, err := exec.LookPath("php")
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	os.Chmod(base, 0o755)
	site := &fakeSites{base: base, rec: domains.Record{Domain: "127.0.0.1:8099", User: "shop", PHP: "x"}}
	root := filepath.Join(base, "shop", "domains", site.rec.Domain, "public_html")
	os.MkdirAll(root, 0o755)
	os.WriteFile(filepath.Join(root, "index.php"), []byte("<!doctype html><title>x</title><p>Hosted by mycpanel</p>"), 0o644)
	exe, _ := os.Executable()
	fm := &files.Manager{HomeBase: base, Exe: exe, AsUser: func(_, _ string, argv []string) []string { return argv },
		Accounts: func() ([]string, error) { return []string{"shop"}, nil }}
	i := &Installer{Sites: site, Files: fm, StateDir: t.TempDir(), AsUser: func(_, _ string, argv []string) []string { return argv },
		PHP: func(string) (string, error) { return php, nil }}

	res, err := i.Install(context.Background(), Spec{Domain: site.rec.Domain, Title: "Live Test Shop", Admin: "ann", Email: "ann@example.net",
		DB: DB{Name: os.Getenv("WP_DB_NAME"), User: os.Getenv("WP_DB_USER"), Password: os.Getenv("WP_DB_PASSWORD")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("installed WordPress %s at %s", res.Version, res.URL)

	srv := exec.Command(php, "-S", "127.0.0.1:8099", "-t", root)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Process.Kill()
	time.Sleep(time.Second)

	resp, err := http.Get(res.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 1<<20)
	n, _ := resp.Body.Read(b)
	resp.Body.Close()
	if !strings.Contains(string(b[:n]), "Live Test Shop") {
		t.Fatalf("home page: %d %.500s", resp.StatusCode, b[:n])
	}
	// install.php must say it is already installed: nobody can take over
	resp, _ = http.Get(res.URL + "/wp-admin/install.php")
	n, _ = resp.Body.Read(b)
	resp.Body.Close()
	if !strings.Contains(string(b[:n]), "Already Installed") {
		t.Fatalf("install.php: %.500s", b[:n])
	}
	login := func(pw string) int {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		c.Get(res.URL + "/wp-login.php") // the test cookie
		r, err := c.PostForm(res.URL+"/wp-login.php", url.Values{"log": {"ann"}, "pwd": {pw}, "wp-submit": {"Log In"}, "testcookie": {"1"}})
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	if code := login(res.Password); code != http.StatusFound {
		t.Fatalf("login with the returned password: %d", code)
	}
	if code := login("wrong"); code == http.StatusFound {
		t.Fatal("a wrong password logged in")
	}
	st, _ := os.Stat(filepath.Join(root, "wp-config.php"))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("wp-config.php %v", st.Mode())
	}
}
