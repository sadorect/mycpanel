package vimport

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/cron"
	"github.com/sadorect/mycpanel/agent/internal/databases"
	"github.com/sadorect/mycpanel/agent/internal/domains"
)

// ---- building backups like Virtualmin's ----

type item struct {
	name, body, link string
	dir              bool
	mode             int64
}

func tarOf(items []item) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, it := range items {
		h := &tar.Header{Name: it.name, Mode: 0o644, ModTime: time.Date(2025, 5, 1, 12, 0, 0, 0, time.UTC)}
		if it.mode != 0 {
			h.Mode = it.mode
		}
		switch {
		case it.dir:
			h.Typeflag, h.Mode = tar.TypeDir, 0o755
		case it.link != "":
			h.Typeflag, h.Linkname = tar.TypeSymlink, it.link
		default:
			h.Typeflag, h.Size = tar.TypeReg, int64(len(it.body))
		}
		tw.WriteHeader(h)
		if h.Typeflag == tar.TypeReg {
			io.WriteString(tw, it.body)
		}
	}
	tw.Close()
	return b.Bytes()
}

func gzipped(b []byte) []byte {
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	w.Write(b)
	w.Close()
	return out.Bytes()
}

func selfSigned(t *testing.T, name string) string {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name, "www." + name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(30 * 24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

const wpConfig = `<?php
define( 'DB_NAME', 'example' );
define( 'DB_USER', "example" );
define( 'DB_PASSWORD', 'o"ld\'pw' );
define( 'DB_HOST', 'localhost' );
$table_prefix = 'wp_';
`

// homeFormat is a "one file per domain" backup of example.com: its home
// with .backup/ holding the feature files of it, a sub-server and an alias.
func homeFormat(t *testing.T) []byte {
	return gzipped(tarOf([]item{
		{name: "./", dir: true},
		{name: "./public_html/", dir: true},
		{name: "./public_html/index.php", body: "<?php require 'wp-blog-header.php';"},
		{name: "./public_html/wp-config.php", body: wpConfig},
		{name: "./public_html/sub/", dir: true},
		{name: "./public_html/sub/page.html", body: "legacy subdomain"},
		{name: "./public_html/evil", link: "/etc/passwd"},
		{name: "./public_html/ok", link: "index.php"},
		{name: "./public_html/run.cgi", body: "#!/bin/sh", mode: 0o4755},
		{name: "./private/secret.txt", body: "kept outside the web root"},
		{name: "./logs/access_log", body: "old logs"},
		{name: "./homes/info/Maildir/new/1", body: "mail"},
		{name: "./domains/blog.example.com/public_html/index.html", body: "the blog"},
		{name: "./domains/blog.example.com/logs/error_log", body: "x"},
		{name: "../escape.txt", body: "never"},
		{name: "./.backup/example.com_virtualmin", body: "id=100\ndom=example.com\nuser=example\nhome=/home/example\nweb=1\nphp_mode=fpm\ndb_mysql=example\nssl=1\n"},
		{name: "./.backup/example.com_dir", body: ""},
		{name: "./.backup/example.com_web", body: "<VirtualHost *:80>\nServerName example.com\nServerAlias www.example.com shop.example.net\nDocumentRoot /home/example/public_html\nRewriteEngine on\n</VirtualHost>\n"},
		{name: "./.backup/example.com_ssl_cert", body: selfSigned(t, "example.com")},
		{name: "./.backup/example.com_ssl_key", body: "-----BEGIN PRIVATE KEY-----\nx\n-----END PRIVATE KEY-----\n"},
		{name: "./.backup/example.com_mysql", body: "remote=localhost\n"},
		{name: "./.backup/example.com_mysql_example", body: "CREATE DATABASE `example`;\nUSE `example`;\nCREATE TABLE wp_posts (id int);\n"},
		{name: "./.backup/example.com_cron", body: "MAILTO=\"\"\n*/10 * * * * php /home/example/public_html/wp-cron.php\n0 3 * * * /home/example/bin/cleanup\nbad line\n"},
		{name: "./.backup/example.com_mail", body: "x"},
		{name: "./.backup/blog.example.com_virtualmin", body: "id=101\ndom=blog.example.com\nuser=example\nparent=100\nhome=/home/example/domains/blog.example.com\nweb=1\nphp_mode=fpm\n"},
		{name: "./.backup/sub.example.com_virtualmin", body: "id=102\ndom=sub.example.com\nuser=example\nsubdom=100\nhome=/home/example\nweb=1\n"},
		{name: "./.backup/alias.example.org_virtualmin", body: "id=103\ndom=alias.example.org\nalias=100\nuser=example\n"},
	}))
}

// ---- fakes for the agent's managers ----

type fakeSites struct {
	home    string
	sites   map[string]domains.Record
	users   map[string]bool
	fail    string
	https   []domains.HTTPSSpec
	aliases map[string][]string
}

func (f *fakeSites) SetAliases(s domains.AliasSpec) (*domains.Result, error) {
	if _, ok := f.sites[s.Domain]; !ok {
		return nil, domains.NotFound(s.Domain)
	}
	for _, a := range s.Aliases {
		if a == "taken.example.net" {
			return nil, domains.Conflict(a + " is already served by other.com")
		}
	}
	if f.aliases == nil {
		f.aliases = map[string][]string{}
	}
	f.aliases[s.Domain] = s.Aliases
	return &domains.Result{Domain: s.Domain, Status: "updated"}, nil
}

func (f *fakeSites) SetHTTPS(s domains.HTTPSSpec) (*domains.Result, error) {
	if _, ok := f.sites[s.Domain]; !ok {
		return nil, domains.NotFound(s.Domain)
	}
	f.https = append(f.https, s)
	return &domains.Result{Domain: s.Domain, Status: "updated"}, nil
}

func (f *fakeSites) Create(s domains.CreateSpec) (*domains.Result, error) {
	if s.Domain == f.fail {
		return nil, errors.New("boom")
	}
	created := !f.users[s.User]
	f.users[s.User] = true
	f.sites[s.Domain] = domains.Record{Domain: s.Domain, User: s.User, PHP: s.PHP, WebDir: s.WebDir, CreatedUser: created}
	pub := filepath.Join(f.home, s.User, "domains", s.Domain, "public_html")
	os.MkdirAll(pub, 0o755)
	os.WriteFile(filepath.Join(pub, "index.php"), []byte("<!doctype html><title>"+s.Domain+"</title><p>Hosted by mycpanel.</p>"), 0o644)
	return &domains.Result{Domain: s.Domain, Status: "created"}, nil
}
func (f *fakeSites) Delete(s domains.DeleteSpec) (*domains.Result, error) {
	r, ok := f.sites[s.Domain]
	if !ok {
		return nil, domains.NotFound(s.Domain)
	}
	delete(f.sites, s.Domain)
	os.RemoveAll(filepath.Join(f.home, r.User, "domains", s.Domain))
	if s.RemoveUser {
		delete(f.users, r.User)
		os.RemoveAll(filepath.Join(f.home, r.User))
	}
	return &domains.Result{Status: "deleted"}, nil
}
func (f *fakeSites) Get(d string) (*domains.Record, error) {
	if r, ok := f.sites[d]; ok {
		return &r, nil
	}
	return nil, domains.NotFound(d)
}
func (f *fakeSites) SiteDir(r domains.Record) string {
	return filepath.Join(f.home, r.User, "domains", r.Domain)
}

type fakeDBs struct {
	dbs    map[string]string // name -> loaded dump
	fail   bool
	loaded []string
}

func (f *fakeDBs) Create(s databases.CreateSpec) (*databases.Result, error) {
	f.dbs[s.Name] = ""
	return &databases.Result{Name: s.Name, Password: "N3w-p4ss.word!x"}, nil
}
func (f *fakeDBs) Delete(s databases.DeleteSpec) (*databases.Result, error) {
	delete(f.dbs, s.Name)
	return &databases.Result{}, nil
}
func (f *fakeDBs) ImportDump(_ context.Context, engine, name, owner string, r io.Reader) (*databases.ImportResult, error) {
	if f.fail {
		return nil, errors.New("SQL error")
	}
	b, _ := io.ReadAll(r)
	f.dbs[name] = string(b)
	return &databases.ImportResult{Format: "sql"}, nil
}

type fakeCron struct{ jobs map[string][]cron.Job }

func (f *fakeCron) List(u string) ([]cron.Job, error) { return f.jobs[u], nil }
func (f *fakeCron) Set(s cron.SetSpec) (*cron.Result, error) {
	f.jobs[s.User] = s.Jobs
	return &cron.Result{}, nil
}

type env struct {
	m     *Manager
	sites *fakeSites
	dbs   *fakeDBs
	cron  *fakeCron
	home  string
}

func newEnv(t *testing.T) *env {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar not installed")
	}
	d := t.TempDir()
	e := &env{home: filepath.Join(d, "home")}
	e.sites = &fakeSites{home: e.home, sites: map[string]domains.Record{}, users: map[string]bool{"taken": true}}
	e.dbs = &fakeDBs{dbs: map[string]string{"example_wp": ""}}
	e.cron = &fakeCron{jobs: map[string][]cron.Job{}}
	e.m = &Manager{Dir: filepath.Join(d, "imports"), Incoming: filepath.Join(d, "incoming"), Sites: e.sites, DBs: e.dbs, Cron: e.cron,
		UserTaken: func(u string) bool { return e.sites.users[u] },
		DBTaken:   func(_, n string) bool { _, ok := e.dbs.dbs[n]; return ok },
		PHP:       func() string { return "8.3" },
		AsUser:    func(_ string, argv []string) []string { return argv }}
	return e
}

var ctx = context.Background()

func (e *env) upload(t *testing.T, name string, b []byte) *Meta {
	t.Helper()
	meta, err := e.m.Upload(name, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	meta, err = e.m.Analyze(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	return meta
}

func dom(a *Analysis, name string) Domain {
	for _, d := range a.Domains {
		if d.Domain == name {
			return d
		}
	}
	return Domain{}
}

func TestAnalyzeHomeFormat(t *testing.T) {
	e := newEnv(t)
	a := e.upload(t, "example.com.tar.gz", homeFormat(t)).Analysis
	if len(a.Accounts) != 1 || a.Accounts[0].User != "example" || strings.Join(a.Accounts[0].Domains, ",") != "example.com,blog.example.com,sub.example.com" {
		t.Fatalf("accounts %+v", a.Accounts)
	}
	ex := dom(a, "example.com")
	if ex.Kind != "server" || !ex.PHP || ex.Cert == nil || len(ex.Cert.Names) != 2 || !ex.Cert.HasKey || ex.Cert.Expired || !ex.Mail {
		t.Errorf("example.com %+v", ex)
	}
	if len(ex.Databases) != 1 || ex.Databases[0].Name != "example_example" || ex.Databases[0].Source != "example" {
		t.Errorf("databases %+v", ex.Databases)
	}
	if len(ex.Cron) != 2 || ex.Files == 0 || strings.Join(ex.Aliases, ",") != "alias.example.org,shop.example.net" {
		t.Errorf("cron %v files %d aliases %v", ex.Cron, ex.Files, ex.Aliases)
	}
	notes := strings.Join(ex.Notes, " | ")
	for _, want := range []string{"custom directives", "SSL certificate", "mail", "shop.example.net"} {
		if !strings.Contains(notes, want) {
			t.Errorf("missing note %q: %s", want, notes)
		}
	}
	if b := dom(a, "blog.example.com"); b.Files != 1 || dom(a, "sub.example.com").Files != 1 {
		t.Errorf("files of sites inside the parent's home: %d %d", b.Files, dom(a, "sub.example.com").Files)
	}
	if b := dom(a, "blog.example.com"); b.Kind != "sub-server" || b.Parent != "example.com" || !strings.Contains(strings.Join(b.Notes, " "), "domains/blog.example.com") {
		t.Errorf("blog %+v", b)
	}
	if s := dom(a, "sub.example.com"); s.Kind != "subdomain" {
		t.Errorf("sub %+v", s)
	}
	if al := dom(a, "alias.example.org"); al.Kind != "alias" || al.Import || !strings.Contains(strings.Join(al.Notes, " "), "alias of example.com") {
		t.Errorf("alias %+v", al)
	}
}

func TestApplyAndRollback(t *testing.T) {
	e := newEnv(t)
	meta := e.upload(t, "example.com.tar.gz", homeFormat(t))
	spec := ApplySpec{ID: meta.ID, Accounts: []AccountChoice{{VirtualminUser: "example", User: "exmpl"}}}
	dry, err := e.m.Apply(ctx, ApplySpec{ID: meta.ID, DryRun: true})
	if err != nil || len(e.sites.sites) != 0 || !strings.Contains(strings.Join(dry.Steps, "\n"), "create the mysql database example_example") {
		t.Fatalf("dry run %+v %v", dry, err)
	}
	res, err := e.m.Apply(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Sites) != 3 || len(res.Databases) != 1 || res.Databases[0].Name != "exmpl_example" {
		t.Fatalf("%+v", res)
	}
	if got := strings.Join(e.sites.aliases["example.com"], ","); got != "alias.example.org,shop.example.net" || strings.Join(res.Sites[0].Aliases, ",") != got {
		t.Errorf("aliases %v %+v", e.sites.aliases, res.Sites[0])
	}
	if !strings.Contains(strings.Join(dry.Steps, "\n"), "serve alias.example.org, shop.example.net as aliases of example.com") {
		t.Errorf("steps %v", dry.Steps)
	}
	site := filepath.Join(e.home, "exmpl", "domains")
	read := func(p string) string { b, _ := os.ReadFile(filepath.Join(site, p)); return string(b) }
	if read("example.com/public_html/index.php") != "<?php require 'wp-blog-header.php';" {
		t.Error("index.php (the placeholder must be gone, the site's own file in place)")
	}
	if read("example.com/private/secret.txt") == "" {
		t.Error("files outside public_html are kept beside it")
	}
	if read("blog.example.com/public_html/index.html") != "the blog" {
		t.Error("sub-server files from domains/")
	}
	if read("sub.example.com/public_html/page.html") != "legacy subdomain" || read("example.com/public_html/sub/page.html") != "" {
		t.Error("subdomain files moved to its own site")
	}
	for _, p := range []string{"example.com/logs/access_log", "example.com/homes", "example.com/domains", "example.com/.backup", "example.com/public_html/evil", "../escape.txt"} {
		if _, err := os.Lstat(filepath.Join(site, p)); err == nil {
			t.Errorf("%s must not be imported", p)
		}
	}
	if l, _ := os.Readlink(filepath.Join(site, "example.com/public_html/ok")); l != "index.php" {
		t.Error("safe link")
	}
	if fi, _ := os.Stat(filepath.Join(site, "example.com/public_html/run.cgi")); fi.Mode()&os.ModeSetuid != 0 {
		t.Error("setuid kept")
	}
	wp := read("example.com/public_html/wp-config.php")
	if !strings.Contains(wp, "define( 'DB_NAME', 'exmpl_example' )") || !strings.Contains(wp, "define( 'DB_USER', 'exmpl_example' )") || !strings.Contains(wp, "define( 'DB_PASSWORD', 'N3w-p4ss.word!x' )") || !strings.Contains(wp, "$table_prefix") {
		t.Errorf("wp-config:\n%s", wp)
	}
	if len(res.Rewritten) != 1 {
		t.Errorf("rewritten %v", res.Rewritten)
	}
	if !strings.Contains(e.dbs.dbs["exmpl_example"], "CREATE TABLE wp_posts") {
		t.Error("dump loaded")
	}
	jobs := e.cron.jobs["exmpl"]
	if len(jobs) != 2 || jobs[0].Enabled || !strings.Contains(jobs[0].Command, filepath.Join(site, "example.com/public_html/wp-cron.php")) {
		t.Errorf("cron %+v", jobs)
	}
	if _, err := e.m.Apply(ctx, spec); domains.KindOf(err) != domains.KindConflict {
		t.Errorf("second apply: %v", err)
	}

	m, err := e.m.Rollback(meta.ID)
	if err != nil || m.Status != "rolled_back" {
		t.Fatalf("%+v %v", m, err)
	}
	if len(e.sites.sites) != 0 || e.sites.users["exmpl"] || len(e.cron.jobs["exmpl"]) != 0 {
		t.Errorf("left after rollback: %v %v", e.sites.sites, e.cron.jobs)
	}
	if _, ok := e.dbs.dbs["exmpl_example"]; ok {
		t.Error("database left")
	}
	if _, err := os.Stat(filepath.Join(e.home, "exmpl")); err == nil {
		t.Error("home left")
	}
}

func TestFailureUndoesEverything(t *testing.T) {
	e := newEnv(t)
	meta := e.upload(t, "example.com.tar.gz", homeFormat(t))
	e.dbs.fail = true
	if _, err := e.m.Apply(ctx, ApplySpec{ID: meta.ID}); err == nil || !strings.Contains(err.Error(), "everything done was undone") {
		t.Fatalf("%v", err)
	}
	if len(e.sites.sites) != 0 || len(e.dbs.dbs) != 1 {
		t.Errorf("left: %v %v", e.sites.sites, e.dbs.dbs)
	}
	got, _ := e.m.Get(meta.ID)
	if got.Status != "analyzed" || !strings.Contains(got.Error, "SQL error") || len(got.Journal) != 2 || !got.Journal[0].Undone || !got.Journal[1].Undone {
		t.Errorf("%+v", got)
	}
	// fixed: it can be applied again
	e.dbs.fail = false
	if _, err := e.m.Apply(ctx, ApplySpec{ID: meta.ID}); err != nil {
		t.Fatal(err)
	}
}

func TestChoicesAndConflicts(t *testing.T) {
	e := newEnv(t)
	meta := e.upload(t, "example.com.tar.gz", homeFormat(t))
	no := false
	_ = no
	if _, err := e.m.Apply(ctx, ApplySpec{ID: meta.ID, Accounts: []AccountChoice{{VirtualminUser: "example", User: "taken"}}}); domains.KindOf(err) != domains.KindConflict {
		t.Errorf("existing user: %v", err)
	}
	if _, err := e.m.Apply(ctx, ApplySpec{ID: meta.ID, Accounts: []AccountChoice{{VirtualminUser: "example", User: "Bad-Name"}}}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("bad user: %v", err)
	}
	static := ""
	res, err := e.m.Apply(ctx, ApplySpec{ID: meta.ID, Domains: []DomainChoice{
		{Domain: "example.com", Import: true, PHP: &static}, {Domain: "blog.example.com", Import: false}, {Domain: "sub.example.com", Import: false},
	}})
	if err != nil || len(res.Sites) != 1 || res.Sites[0].PHP != "" || res.Sites[0].User != "example" {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(e.home, "example/domains/example.com/domains")); err == nil {
		t.Error("a skipped sub-server's files must not land in the parent")
	}
	// re-analysis sees the site exists
	e2, _ := e.m.Upload("again.tar.gz", bytes.NewReader(homeFormat(t)))
	m2, _ := e.m.Analyze(ctx, e2.ID)
	if d := dom(m2.Analysis, "example.com"); !d.Exists || d.Import {
		t.Errorf("existing: %+v", d)
	}
	if a := m2.Analysis.Accounts[0].User; a != "example2" {
		t.Errorf("the user now exists: proposed %s", a)
	}
}

// the single-file format: features at the top level, homes as DOMAIN_dir.tar, bzip2/plain
func TestFlatFormatWithNestedHomes(t *testing.T) {
	e := newEnv(t)
	home := tarOf([]item{{name: "./public_html/index.html", body: "org site"}, {name: "./.env", body: "APP_NAME=x\nDB_CONNECTION=pgsql\nDB_DATABASE=orgdb\nDB_USERNAME=old\nDB_PASSWORD=\"secret\"\n"}})
	flat := tarOf([]item{
		{name: "example.org_virtualmin", body: "id=5\ndom=example.org\nuser=org\nhome=/home/org\nweb=1\ndb_postgres=orgdb\n"},
		{name: "example.org_dir.tar", body: string(home)},
		{name: "example.org_postgres_orgdb", body: "PGDMP fake"},
		{name: "virtualmin_templates", body: "x"},
		{name: "example.net_virtualmin", body: "id=6\ndom=example.net\nuser=net\nhome=/home/net\nweb=0\n"},
	})
	meta := e.upload(t, "all.tar", flat)
	if len(meta.Analysis.Accounts) != 2 || dom(meta.Analysis, "example.net").PHP {
		t.Fatalf("%+v", meta.Analysis)
	}
	res, err := e.m.Apply(ctx, ApplySpec{ID: meta.ID})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(e.home, "org/domains/example.org/.env"))
	if !strings.Contains(string(b), "DB_DATABASE=org_orgdb\n") || !strings.Contains(string(b), "DB_PASSWORD='N3w-p4ss.word!x'") || !strings.Contains(string(b), "APP_NAME=x") {
		t.Errorf(".env:\n%s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(e.home, "org/domains/example.org/public_html/index.html")); string(b) != "org site" {
		t.Error("nested home")
	}
	if !strings.Contains(strings.Join(dom(meta.Analysis, "example.net").Notes, " "), "files are not in this backup") || len(res.Sites) != 2 {
		t.Errorf("%+v", res)
	}
}

func TestRefusesWhatIsNotABackup(t *testing.T) {
	e := newEnv(t)
	for name, body := range map[string][]byte{
		"x.tar.gz.gpg": append([]byte{0x85, 0x01}, make([]byte, 600)...),
		"notes.txt":    []byte("hello world, this is not an archive"),
	} {
		meta, _ := e.m.Upload(name, bytes.NewReader(body))
		_, err := e.m.Analyze(ctx, meta.ID)
		if domains.KindOf(err) != domains.KindInvalid {
			t.Errorf("%s: %v", name, err)
		}
	}
	empty := e.upload(t, "empty.tar", tarOf([]item{{name: "readme", body: "x"}}))
	if len(empty.Analysis.Domains) != 0 || !strings.Contains(strings.Join(empty.Analysis.Notes, ""), "no Virtualmin domains") {
		t.Errorf("%+v", empty.Analysis)
	}
	if _, err := e.m.Upload("../x", strings.NewReader("")); domains.KindOf(err) != domains.KindInvalid {
		t.Error("bad name")
	}
}

func TestIncomingAdopt(t *testing.T) {
	e := newEnv(t)
	os.MkdirAll(e.m.Incoming, 0o755)
	os.WriteFile(filepath.Join(e.m.Incoming, "example.com.tar.gz"), homeFormat(t), 0o644)
	os.Symlink("/etc/passwd", filepath.Join(e.m.Incoming, "link.tar"))
	l, _ := e.m.ListIncoming()
	if len(l) != 1 || l[0].Name != "example.com.tar.gz" {
		t.Fatalf("%+v", l)
	}
	meta, err := e.m.Adopt("example.com.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.m.Incoming, "example.com.tar.gz")); err == nil {
		t.Error("moved, not copied")
	}
	if _, err := e.m.Adopt("link.tar"); domains.KindOf(err) != domains.KindNotFound {
		t.Errorf("symlinks are not adopted: %v", err)
	}
	if m, err := e.m.Analyze(ctx, meta.ID); err != nil || len(m.Analysis.Accounts) != 1 {
		t.Fatalf("%v", err)
	}
	if list, _ := e.m.List(); len(list) != 1 || list[0].Status != "analyzed" {
		t.Errorf("%+v", list)
	}
	if err := e.m.Delete(meta.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Get(meta.ID); domains.KindOf(err) != domains.KindNotFound {
		t.Errorf("%v", err)
	}
}

func TestRewriters(t *testing.T) {
	creds := map[string]Cred{"mysql:old": {Name: "u_old", Login: "u_old", Password: "pw"}}
	out, ok := rewriteWP("define('DB_NAME','other');define('DB_PASSWORD','x');", creds)
	if ok || !strings.Contains(out, "other") {
		t.Error("an unrelated database is left alone")
	}
	out, ok = rewriteWP(`define("DB_NAME", "old"); define('DB_USER','o\'ld'); define('DB_PASSWORD',"p'w\"x");`, creds)
	if !ok || out != `define("DB_NAME", 'u_old'); define('DB_USER','u_old'); define('DB_PASSWORD','pw');` {
		t.Errorf("%s", out)
	}
	out, ok = rewriteEnv("DB_CONNECTION=mysql\r\nDB_DATABASE=\"old\"\r\nDB_USERNAME=x\r\nDB_PASSWORD=\r\n", creds)
	if !ok || !strings.Contains(out, "DB_PASSWORD='pw'") || !strings.Contains(out, "DB_DATABASE=u_old") {
		t.Errorf("%q", out)
	}
	_ = fmt.Sprint
}

func TestProposals(t *testing.T) {
	none := func(string) bool { return false }
	for _, c := range [][3]string{{"example", "example.com", "example"}, {"Ex-Ample.Co", "x.com", "exampleco"}, {"", "123abc.com", "abc"}, {"a", "x.com", "asite"}, {"averyveryverylongusername", "x.com", "averyveryverylon"}} {
		if got := proposeUser(c[0], c[1], none); got != c[2] {
			t.Errorf("%v: %s", c, got)
		}
	}
	if got := proposeUser("shop", "x.com", func(u string) bool { return u == "shop" || u == "shop2" }); got != "shop3" {
		t.Error(got)
	}
	if got := ProposeDB("shop", "oldshop", "oldshop_wp", none); got != "shop_wp" {
		t.Error(got)
	}
	if got := ProposeDB("shop", "x", "My-DB.Name", func(n string) bool { return n == "shop_my_db_name" }); got != "shop_my_db_name_2" {
		t.Error(got)
	}
	if got := ProposeDB("abcdefghijklmnop", "x", strings.Repeat("z", 40), none); len(got) > 32 {
		t.Error(got)
	}
}

// issued makes a key and a certificate for name signed by a fresh CA
// (self-signed when ca is false); it returns the PEMs and the CA's pool.
func issued(t *testing.T, name string, ca bool) (certPEM, keyPEM, chainPEM string, roots *x509.CertPool) {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name, "www." + name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(90 * 24 * time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	parent, signer := tpl, k
	roots = x509.NewCertPool()
	if ca {
		ck, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		ctpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test CA"}, IsCA: true, BasicConstraintsValid: true,
			KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(365 * 24 * time.Hour)}
		cder, err := x509.CreateCertificate(rand.Reader, ctpl, ctpl, &ck.PublicKey, ck)
		if err != nil {
			t.Fatal(err)
		}
		cc, _ := x509.ParseCertificate(cder)
		roots.AddCert(cc)
		parent, signer = cc, ck
		chainPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cder}))
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, parent, &k.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	kd, _ := x509.MarshalPKCS8PrivateKey(k)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd})), chainPEM, roots
}

func certBackup(certPEM, keyPEM, chainPEM string) []byte {
	items := []item{
		{name: "./", dir: true},
		{name: "./public_html/index.html", body: "hello"},
		{name: "./.backup/shop.test_virtualmin", body: "id=1\ndom=shop.test\nuser=shop\nhome=/home/shop\nweb=1\nssl=1\n"},
		{name: "./.backup/shop.test_dir", body: ""},
		{name: "./.backup/shop.test_ssl_cert", body: certPEM},
	}
	if keyPEM != "" {
		items = append(items, item{name: "./.backup/shop.test_ssl_key", body: keyPEM})
	}
	if chainPEM != "" {
		items = append(items, item{name: "./.backup/shop.test_ssl_ca", body: chainPEM})
	}
	return gzipped(tarOf(items))
}

func TestExistingCertificates(t *testing.T) {
	defer func(r *x509.CertPool) { certRoots = r }(certRoots)

	t.Run("trusted: installed by default", func(t *testing.T) {
		e := newEnv(t)
		e.m.HTTPS = func() bool { return true }
		c, k, chain, roots := issued(t, "shop.test", true)
		certRoots = roots
		meta := e.upload(t, "shop.test.tar.gz", certBackup(c, k, chain))
		d := dom(meta.Analysis, "shop.test")
		if d.Cert == nil || !d.Cert.Installable || !d.Cert.Trusted || d.Cert.Issuer != "Test CA" {
			t.Fatalf("cert %+v", d.Cert)
		}
		dry, err := e.m.Apply(ctx, ApplySpec{ID: meta.ID, DryRun: true})
		if err != nil || !strings.Contains(strings.Join(dry.Steps, "\n"), "install the existing certificate for shop.test, www.shop.test (Test CA") {
			t.Fatalf("%v %v", dry, err)
		}
		res, err := e.m.Apply(ctx, ApplySpec{ID: meta.ID})
		if err != nil {
			t.Fatal(err)
		}
		if len(e.sites.https) != 1 {
			t.Fatalf("https %+v", e.sites.https)
		}
		h := e.sites.https[0]
		if h.Method != domains.MethodUpload || !h.Enable || !h.WWW || !strings.Contains(h.Cert, "BEGIN CERTIFICATE") || strings.Count(h.Cert, "BEGIN CERTIFICATE") != 2 || !strings.Contains(h.Key, "PRIVATE KEY") {
			t.Errorf("spec %+v", h)
		}
		if res.Sites[0].Cert == nil || res.Sites[0].Cert.Issuer != "Test CA" {
			t.Errorf("result %+v", res.Sites[0])
		}
	})

	t.Run("self-signed: only when chosen; key inside the cert file", func(t *testing.T) {
		e := newEnv(t)
		e.m.HTTPS = func() bool { return true }
		c, k, _, _ := issued(t, "shop.test", false)
		certRoots = x509.NewCertPool()
		meta := e.upload(t, "shop.test.tar.gz", certBackup(c+k, "", ""))
		d := dom(meta.Analysis, "shop.test")
		if d.Cert == nil || !d.Cert.Installable || d.Cert.Trusted {
			t.Fatalf("cert %+v", d.Cert)
		}
		if _, err := e.m.Apply(ctx, ApplySpec{ID: meta.ID, DryRun: true}); err != nil {
			t.Fatal(err)
		}
		yes := true
		if _, err := e.m.Apply(ctx, ApplySpec{ID: meta.ID, Domains: []DomainChoice{{Domain: "shop.test", Import: true, Cert: &yes}}}); err != nil {
			t.Fatal(err)
		}
		if len(e.sites.https) != 1 || strings.Contains(e.sites.https[0].Cert, "PRIVATE KEY") {
			t.Errorf("https %+v", e.sites.https)
		}
	})

	t.Run("not installable or HTTPS off: a note", func(t *testing.T) {
		e := newEnv(t)
		c, _, _, _ := issued(t, "shop.test", false)
		meta := e.upload(t, "shop.test.tar.gz", certBackup(c, "", ""))
		if d := dom(meta.Analysis, "shop.test"); d.Cert == nil || d.Cert.Installable || !strings.Contains(d.Cert.Problem, "no private key") {
			t.Fatalf("cert %+v", d.Cert)
		}
		e2 := newEnv(t)
		c, k, chain, roots := issued(t, "shop.test", true)
		certRoots = roots
		meta = e2.upload(t, "shop.test.tar.gz", certBackup(c, k, chain))
		res, err := e2.m.Apply(ctx, ApplySpec{ID: meta.ID})
		if err != nil || len(e2.sites.https) != 0 || !strings.Contains(strings.Join(res.Notes, " "), "HTTPS is not configured") {
			t.Errorf("%+v %v %v", res, err, e2.sites.https)
		}
	})
}

func TestAliasChoices(t *testing.T) {
	e := newEnv(t)
	meta := e.upload(t, "example.com.tar.gz", homeFormat(t))
	no := false
	if _, err := e.m.Apply(ctx, ApplySpec{ID: meta.ID, Domains: []DomainChoice{{Domain: "example.com", Import: true, Aliases: &no}}}); err != nil {
		t.Fatal(err)
	}
	if len(e.sites.aliases) != 0 {
		t.Errorf("aliases %v", e.sites.aliases)
	}
}
