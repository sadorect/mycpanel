package wordpress

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/files"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "file-helper" {
		os.Exit(files.RunHelper(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

type fakeSites struct {
	base string
	rec  domains.Record
}

func (f *fakeSites) Paths(d string) (*domains.SitePaths, error) {
	if d != f.rec.Domain {
		return nil, domains.NotFound(d + " is not managed by mycpanel")
	}
	home := filepath.Join(f.base, f.rec.User)
	return &domains.SitePaths{Record: &f.rec, Home: home, DocRoot: filepath.Join(home, "domains", d, "public_html"),
		DocRootRel: "/domains/" + d + "/public_html", SiteRel: "/domains/" + d}, nil
}

func wpZip(t *testing.T) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, body := range map[string]string{
		"wordpress/index.php": "<?php require 'wp-blog-header.php';", "wordpress/wp-load.php": "<?php // load",
		"wordpress/wp-admin/install.php": "<?php", "wordpress/wp-includes/version.php": "<?php $wp_version = '7.2';",
	} {
		w, _ := z.Create(name)
		w.Write([]byte(body))
	}
	z.Close()
	return b.Bytes()
}

type env struct {
	i      *Installer
	site   *fakeSites
	root   string
	phpIn  string
	zip    []byte
	badSum bool
	hits   map[string]int
}

func newEnv(t *testing.T) *env {
	base := t.TempDir()
	e := &env{zip: wpZip(t), hits: map[string]int{}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.hits[r.URL.Path]++
		switch r.URL.Path {
		case "/api":
			fmt.Fprintf(w, `{"offers":[{"response":"upgrade","version":"7.2","download":"https://%s/release/wordpress-7.2.zip"}]}`, r.Host)
		case "/release/wordpress-7.2.zip":
			w.Write(e.zip)
		case "/release/wordpress-7.2.zip.sha1":
			s := sha1.Sum(e.zip)
			if e.badSum {
				s[0] ^= 1
			}
			fmt.Fprint(w, hex.EncodeToString(s[:]))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)

	e.site = &fakeSites{base: base, rec: domains.Record{Domain: "shop.test", User: "shop", PHP: "8.4"}}
	e.root = filepath.Join(base, "shop", "domains", "shop.test", "public_html")
	os.MkdirAll(e.root, 0o755)
	os.WriteFile(filepath.Join(e.root, "index.php"), []byte("<!doctype html><title>shop.test</title><h1>shop.test</h1>\n<p>Hosted by mycpanel, running PHP 8.4.</p>\n"), 0o644)

	// a stand-in for PHP: keeps its input, answers like the installer
	e.phpIn = filepath.Join(t.TempDir(), "php-input.json")
	php := filepath.Join(t.TempDir(), "php")
	os.WriteFile(php, []byte("#!/bin/sh\ncat > \"$FAKE_PHP_IN\"\n[ -n \"$FAKE_PHP_FAIL\" ] && { echo 'Error establishing a database connection' >&2; exit 1; }\necho '{\"user_id\":1}'\n"), 0o755)
	t.Setenv("FAKE_PHP_IN", e.phpIn)

	exe, _ := os.Executable()
	fm := &files.Manager{HomeBase: base, Exe: exe, AsUser: func(_, _ string, argv []string) []string { return argv },
		Accounts: func() ([]string, error) { return []string{"shop"}, nil }}
	e.i = &Installer{Sites: e.site, Files: fm, StateDir: t.TempDir(), API: srv.URL + "/api", HTTP: srv.Client(), Hosts: []string{u.Hostname()},
		AsUser: func(_, _ string, argv []string) []string { return argv },
		PHP: func(v string) (string, error) {
			if v != "8.4" {
				return "", exec.ErrNotFound
			}
			return php, nil
		}}
	return e
}

func spec() Spec {
	return Spec{Domain: "shop.test", Title: "Ann's shop", Admin: "ann", Email: "ann@example.net",
		DB: DB{Name: "shop_wp", User: "shop_wp", Password: `pa'ss\word`}}
}

func names(t *testing.T, dir string) string {
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var n []string
	for _, e := range es {
		n = append(n, e.Name())
	}
	return strings.Join(n, ",")
}

func TestInstall(t *testing.T) {
	e := newEnv(t)
	res, err := e.i.Install(context.Background(), spec())
	if err != nil {
		t.Fatal(err)
	}
	if res.Version != "7.2" || res.URL != "http://shop.test" || res.AdminURL != "http://shop.test/wp-admin/" || len(res.Password) != 20 {
		t.Fatalf("result: %+v", res)
	}
	if got := names(t, e.root); got != "index.php,wp-admin,wp-config.php,wp-includes,wp-load.php" {
		t.Fatalf("web folder: %s", got)
	}
	if b, _ := os.ReadFile(filepath.Join(e.root, "index.php")); !strings.Contains(string(b), "wp-blog-header") {
		t.Fatalf("the placeholder was not replaced: %s", b)
	}
	// nothing left behind next to the site
	if got := names(t, filepath.Dir(e.root)); got != "public_html" {
		t.Fatalf("site folder: %s", got)
	}
	st, _ := os.Stat(filepath.Join(e.root, "wp-config.php"))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("wp-config.php mode %v", st.Mode().Perm())
	}
	cfg, _ := os.ReadFile(filepath.Join(e.root, "wp-config.php"))
	if !strings.Contains(string(cfg), `define('DB_PASSWORD', 'pa\'ss\\word');`) || strings.Count(string(cfg), "_KEY'") != 4 {
		t.Fatalf("config:\n%s", cfg)
	}
	var in map[string]string
	b, _ := os.ReadFile(e.phpIn)
	if json.Unmarshal(b, &in) != nil || in["password"] != res.Password || in["root"] != e.root || in["url"] != "http://shop.test" || in["title"] != "Ann's shop" {
		t.Fatalf("installer input: %s", b)
	}

	// a second site reuses the download; a site with files is refused
	os.WriteFile(filepath.Join(e.root, "notes.txt"), nil, 0o644)
	if _, err := e.i.Install(context.Background(), spec()); domains.KindOf(err) != domains.KindConflict {
		t.Fatalf("non-empty: %v", err)
	}
	if e.hits["/release/wordpress-7.2.zip"] != 1 {
		t.Fatalf("downloads: %v", e.hits)
	}
}

func TestInstallRollsBack(t *testing.T) {
	e := newEnv(t)
	t.Setenv("FAKE_PHP_FAIL", "1")
	_, err := e.i.Install(context.Background(), spec())
	if err == nil || !strings.Contains(err.Error(), "Error establishing a database connection") {
		t.Fatalf("err: %v", err)
	}
	if got := names(t, e.root); got != "index.php" {
		t.Fatalf("web folder after failure: %s", got)
	}
	if b, _ := os.ReadFile(filepath.Join(e.root, "index.php")); !strings.Contains(string(b), "Hosted by mycpanel") {
		t.Fatalf("placeholder not restored: %s", b)
	}
	if got := names(t, filepath.Dir(e.root)); got != "public_html" {
		t.Fatalf("site folder: %s", got)
	}
}

func TestInstallRefuses(t *testing.T) {
	e := newEnv(t)
	e.badSum = true
	if _, err := e.i.Install(context.Background(), spec()); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("bad checksum: %v", err)
	}
	if got := names(t, e.root); got != "index.php" {
		t.Fatalf("web folder: %s", got)
	}
	e.badSum = false

	e.i.Hosts = []string{"wordpress.org"}
	if _, err := e.i.Install(context.Background(), spec()); err == nil || !strings.Contains(err.Error(), "refusing to download") {
		t.Fatalf("other host: %v", err)
	}
	e.i.Hosts = nil

	for _, bad := range []func(*Spec){
		func(s *Spec) { s.Title = "line\nbreak" },
		func(s *Spec) { s.Admin = "ann smith" },
		func(s *Spec) { s.Email = "not-an-email" },
		func(s *Spec) { s.DB.Name = "shop-wp'" },
		func(s *Spec) { s.DB.Password = "a\nb" },
		func(s *Spec) { s.DB.Host = "db;rm" },
	} {
		s := spec()
		bad(&s)
		if _, err := e.i.Install(context.Background(), s); domains.KindOf(err) != domains.KindInvalid {
			t.Errorf("%+v: %v", s, err)
		}
	}
	e.site.rec.PHP = ""
	if _, err := e.i.Install(context.Background(), spec()); err == nil || !strings.Contains(err.Error(), "does not run PHP") {
		t.Fatalf("static site: %v", err)
	}
	e.site.rec.PHP = "7.4"
	if _, err := e.i.Install(context.Background(), spec()); err == nil || !strings.Contains(err.Error(), "php7.4-cli") {
		t.Fatalf("no cli: %v", err)
	}
}

// The generated wp-config.php is valid PHP whatever the password holds.
func TestConfigIsValidPHP(t *testing.T) {
	php, err := exec.LookPath("php")
	if err != nil {
		t.Skip("no php")
	}
	pw := `it's a \'tricky\\ "one" $HOME {$x} ?>`
	cfg, _ := wpConfig(DB{Name: "n", User: "u", Password: pw, Host: "localhost"})
	cfg = strings.Replace(cfg, "require_once ABSPATH . 'wp-settings.php';", "echo DB_PASSWORD;", 1)
	f := filepath.Join(t.TempDir(), "wp-config.php")
	os.WriteFile(f, []byte(cfg), 0o600)
	out, err := exec.Command(php, f).CombinedOutput()
	if err != nil || string(out) != pw {
		t.Fatalf("php printed %q (%v), want %q", out, err, pw)
	}
}

func TestURL(t *testing.T) {
	r := domains.Record{Domain: "shop.test"}
	if r.URL() != "http://shop.test" {
		t.Fatal(r.URL())
	}
	r.HTTPS = &domains.HTTPS{Names: []string{"shop.test"}}
	r.Rules = &domains.Rules{Canonical: "www"}
	if r.URL() != "https://www.shop.test" {
		t.Fatal(r.URL())
	}
}
