package files

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

// The test binary is also the helper.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "file-helper" {
		os.Exit(RunHelper(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

type env struct {
	m       *Manager
	home    string
	outside string
	argv    [][]string
}

func newEnv(t *testing.T) *env {
	d := t.TempDir()
	e := &env{home: filepath.Join(d, "home", "shop"), outside: filepath.Join(d, "home")}
	os.MkdirAll(filepath.Join(e.home, "domains", "shop.com", "public_html"), 0o755)
	os.WriteFile(filepath.Join(d, "home", "secret.txt"), []byte("not yours"), 0o644)
	exe, _ := os.Executable()
	e.m = &Manager{HomeBase: filepath.Join(d, "home"), Exe: exe,
		AsUser:   func(_, _ string, argv []string) []string { e.argv = append(e.argv, argv); return argv },
		Accounts: func() ([]string, error) { return []string{"shop"}, nil }}
	return e
}

var ctx = context.Background()

func (e *env) write(t *testing.T, p, body string, overwrite bool, mtime int64) (*OpResult, error) {
	t.Helper()
	return e.m.Write(ctx, "shop", Request{Path: p, Overwrite: overwrite, ExpectMtime: mtime}, strings.NewReader(body))
}

func (e *env) read(p string, max int64) (string, error) {
	var b bytes.Buffer
	err := e.m.Read(ctx, "shop", p, max, func(*Entry) io.Writer { return &b })
	return b.String(), err
}

func TestWriteEditAndConflicts(t *testing.T) {
	e := newEnv(t)
	res, err := e.write(t, "/domains/shop.com/public_html/index.php", "<?php echo 1;", false, 0)
	if err != nil || res.Entry.Type != "file" || res.Entry.Mode != "0644" {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := e.write(t, "/domains/shop.com/public_html/index.php", "x", false, 0); domains.KindOf(err) != domains.KindConflict {
		t.Errorf("no overwrite: %v", err)
	}
	os.Chmod(filepath.Join(e.home, "domains/shop.com/public_html/index.php"), 0o600)
	if _, err := e.write(t, "/domains/shop.com/public_html/index.php", "x", true, 12345); domains.KindOf(err) != domains.KindConflict || !strings.Contains(err.Error(), "changed since you opened it") {
		t.Errorf("stale mtime: %v", err)
	}
	st, _ := e.m.Stat(ctx, "shop", "/domains/shop.com/public_html/index.php")
	res, err = e.write(t, "/domains/shop.com/public_html/index.php", "<?php echo 2;", true, st.Mtime)
	if err != nil || res.Entry.Mode != "0600" {
		t.Fatalf("edit must keep the mode: %+v %v", res, err)
	}
	if got, _ := e.read("/domains/shop.com/public_html/index.php", MaxEdit); got != "<?php echo 2;" {
		t.Errorf("read %q", got)
	}
	if _, err := e.read("/domains/shop.com/public_html/index.php", 3); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("max: %v", err)
	}
	ents, _ := os.ReadDir(filepath.Join(e.home, "domains/shop.com/public_html"))
	if len(ents) != 1 {
		t.Errorf("temporary files left: %v", ents)
	}
	// the request goes on stdin: no path in the argv
	for _, a := range e.argv {
		if strings.Contains(strings.Join(a, " "), "index.php") {
			t.Errorf("path in argv: %v", a)
		}
	}
}

func TestNothingOutsideTheHomeIsReachable(t *testing.T) {
	e := newEnv(t)
	os.Symlink("/etc", filepath.Join(e.home, "etc-link"))
	os.Symlink("../secret.txt", filepath.Join(e.home, "up"))
	os.Symlink("../../../../../../../../"+strings.TrimPrefix(e.outside, "/")+"/secret.txt", filepath.Join(e.home, "deep"))
	os.Symlink(e.outside, filepath.Join(e.home, "abs-outside"))
	for _, p := range []string{"/../secret.txt", "/up", "/deep", "/etc-link/passwd", "/abs-outside/secret.txt", "/domains/../../secret.txt"} {
		if got, err := e.read(p, 0); err == nil || strings.Contains(got, "not yours") || strings.Contains(got, "root:") {
			t.Errorf("%s escaped: %q %v", p, got, err)
		}
	}
	// writes through links stay inside too
	if _, err := e.write(t, "/abs-outside/new.txt", "x", false, 0); err == nil {
		t.Error("write through absolute link must not reach outside")
	}
	if _, err := os.Stat(filepath.Join(e.outside, "new.txt")); err == nil {
		t.Fatal("file written outside the home")
	}
	// a link to a path that does exist inside is followed (jail semantics)
	os.MkdirAll(filepath.Join(e.home, "etc"), 0o755)
	os.WriteFile(filepath.Join(e.home, "etc", "passwd"), []byte("jailed"), 0o644)
	if got, err := e.read("/etc-link/passwd", 0); err != nil || got != "jailed" {
		t.Errorf("absolute link resolves in the home: %q %v", got, err)
	}
	l, err := e.m.List(ctx, "shop", "/")
	if err != nil {
		t.Fatal(err)
	}
	types := map[string]string{}
	for _, en := range l.Entries {
		types[en.Name] = en.Type + "/" + en.LinkType
	}
	if types["up"] != "link/broken" || types["etc-link"] != "link/dir" || types["domains"] != "dir/" || l.Entries[0].Name != "domains" && l.Entries[0].Type != "dir" {
		t.Errorf("%v", types)
	}
	// the home itself cannot be removed or renamed; deleting a link keeps its target
	if _, err := e.m.Do(ctx, OpSpec{User: "shop", Request: Request{Op: "delete", Paths: []string{"/"}}}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("delete home: %v", err)
	}
	if _, err := e.m.Do(ctx, OpSpec{User: "shop", Request: Request{Op: "delete", Paths: []string{"/abs-outside"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.outside, "secret.txt")); err != nil {
		t.Error("deleting a link removed its target")
	}
}

func TestFolderOperations(t *testing.T) {
	e := newEnv(t)
	do := func(r Request) (*OpResult, error) { return e.m.Do(ctx, OpSpec{User: "shop", Request: r}) }
	if _, err := do(Request{Op: "mkdir", Path: "/a"}); err != nil {
		t.Fatal(err)
	}
	e.write(t, "/a/f.txt", "hello", false, 0)
	os.Symlink("f.txt", filepath.Join(e.home, "a", "l"))
	if res, err := do(Request{Op: "copy", Path: "/a", To: "/b"}); err != nil || res.Count != 3 {
		t.Fatalf("copy %+v %v", res, err)
	}
	if l, _ := os.Readlink(filepath.Join(e.home, "b", "l")); l != "f.txt" {
		t.Error("links copied as links")
	}
	if _, err := do(Request{Op: "copy", Path: "/a", To: "/a/inner"}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("copy into itself: %v", err)
	}
	if _, err := do(Request{Op: "rename", Path: "/b", To: "/a"}); domains.KindOf(err) != domains.KindConflict {
		t.Errorf("rename onto existing: %v", err)
	}
	if _, err := do(Request{Op: "rename", Path: "/b/f.txt", To: "/c.txt"}); err != nil {
		t.Fatal(err)
	}
	mode := uint32(0o640)
	if res, err := do(Request{Op: "chmod", Path: "/c.txt", Mode: &mode}); err != nil || res.Entry.Mode != "0640" {
		t.Errorf("chmod %+v %v", res, err)
	}
	suid := uint32(0o4755)
	if _, err := do(Request{Op: "chmod", Path: "/c.txt", Mode: &suid}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("setuid: %v", err)
	}
	if res, err := do(Request{Op: "delete", Paths: []string{"/a", "/b"}}); err != nil || res.Count != 2 {
		t.Errorf("delete %+v %v", res, err)
	}
	if _, err := do(Request{Op: "delete", Paths: []string{"/nope"}}); domains.KindOf(err) != domains.KindNotFound {
		t.Errorf("delete missing: %v", err)
	}
	if _, err := do(Request{Op: "list"}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("list is not an op here: %v", err)
	}
	if _, err := e.m.List(ctx, "ghost", "/"); domains.KindOf(err) != domains.KindNotFound {
		t.Errorf("unknown account: %v", err)
	}
	if _, err := e.m.List(ctx, "shop", "relative"); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("relative path: %v", err)
	}
}

// read-only folder: the kernel refuses as the account would be refused.
func TestPermissionsAreTheAccounts(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root bypasses permissions")
	}
	e := newEnv(t)
	os.Mkdir(filepath.Join(e.home, "ro"), 0o555)
	defer os.Chmod(filepath.Join(e.home, "ro"), 0o755)
	if _, err := e.write(t, "/ro/x", "x", false, 0); domains.KindOf(err) != domains.KindInvalid || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("%v", err)
	}
}

func TestExtractRefusesZipSlipAndOutsideLinks(t *testing.T) {
	e := newEnv(t)
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	add := func(name, body string, mode os.FileMode) {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetMode(mode)
		w, _ := zw.CreateHeader(h)
		io.WriteString(w, body)
	}
	add("wordpress/", "", os.ModeDir|0o755)
	add("wordpress/index.php", "<?php", 0o644)
	add("wordpress/wp-content/themes/a/style.css", "body{}", 0o644)
	add("../escape.txt", "x", 0o644)
	add("/abs.txt", "y", 0o644)
	add("wordpress/evil", "/etc/passwd", os.ModeSymlink|0o777)
	add("wordpress/up", "../../../secret.txt", os.ModeSymlink|0o777)
	add("wordpress/ok-link", "index.php", os.ModeSymlink|0o777)
	add("wordpress/run.sh", "#!/bin/sh", 0o4755)
	zw.Close()
	e.write(t, "/wp.zip", b.String(), false, 0)

	do := func(r Request) (*OpResult, error) { return e.m.Do(ctx, OpSpec{User: "shop", Request: r}) }
	res, err := do(Request{Op: "extract", Path: "/wp.zip", To: "/domains/shop.com/public_html"})
	if err != nil {
		t.Fatal(err)
	}
	pub := filepath.Join(e.home, "domains/shop.com/public_html")
	if b, _ := os.ReadFile(filepath.Join(pub, "wordpress/wp-content/themes/a/style.css")); string(b) != "body{}" {
		t.Error("nested file missing")
	}
	if _, err := os.Stat(filepath.Join(e.home, "domains/shop.com/escape.txt")); err == nil {
		t.Error("zip slip")
	}
	if b, err := os.ReadFile(filepath.Join(pub, "abs.txt")); err != nil || string(b) != "y" {
		t.Error("absolute names land inside the destination")
	}
	if _, err := os.Lstat(filepath.Join(pub, "wordpress/evil")); err == nil {
		t.Error("absolute symlink created")
	}
	if _, err := os.Lstat(filepath.Join(pub, "wordpress/up")); err == nil {
		t.Error("escaping symlink created")
	}
	if l, _ := os.Readlink(filepath.Join(pub, "wordpress/ok-link")); l != "index.php" {
		t.Error("safe link missing")
	}
	if fi, _ := os.Stat(filepath.Join(pub, "wordpress/run.sh")); fi.Mode()&os.ModeSetuid != 0 {
		t.Error("setuid bit kept")
	}
	if len(res.Skipped) != 3 {
		t.Errorf("skipped %v", res.Skipped)
	}
	// again: conflicts, nothing written; then overwrite
	os.WriteFile(filepath.Join(pub, "wordpress/index.php"), []byte("mine"), 0o644)
	if _, err := do(Request{Op: "extract", Path: "/wp.zip", To: "/domains/shop.com/public_html"}); domains.KindOf(err) != domains.KindConflict {
		t.Errorf("conflict: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(pub, "wordpress/index.php")); string(b) != "mine" {
		t.Error("conflicting extract wrote")
	}
	if _, err := do(Request{Op: "extract", Path: "/wp.zip", To: "/domains/shop.com/public_html", Overwrite: true}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(pub, "wordpress/index.php")); string(b) != "<?php" {
		t.Error("overwrite")
	}
}

func TestCompressRoundTrip(t *testing.T) {
	e := newEnv(t)
	do := func(r Request) (*OpResult, error) { return e.m.Do(ctx, OpSpec{User: "shop", Request: r}) }
	do(Request{Op: "mkdir", Path: "/site"})
	do(Request{Op: "mkdir", Path: "/site/css"})
	e.write(t, "/site/index.html", "hi", false, 0)
	e.write(t, "/site/css/a.css", "a{}", false, 0)
	os.Symlink("index.html", filepath.Join(e.home, "site", "home.html"))
	old := time.Now().Add(-48 * time.Hour).Truncate(2 * time.Second) // zip keeps 2-second precision
	os.Chtimes(filepath.Join(e.home, "site/css/a.css"), old, old)
	for _, name := range []string{"/out.zip", "/out.tar.gz"} {
		res, err := do(Request{Op: "compress", Paths: []string{"/site"}, To: name})
		if err != nil || res.Count != 5 {
			t.Fatalf("%s: %+v %v", name, res, err)
		}
		if _, err := do(Request{Op: "compress", Paths: []string{"/site"}, To: name}); domains.KindOf(err) != domains.KindConflict {
			t.Errorf("existing archive: %v", err)
		}
		dest := strings.TrimSuffix(strings.TrimSuffix(name, ".zip"), ".tar.gz") + "-" + name[len(name)-3:]
		do(Request{Op: "mkdir", Path: dest})
		if _, err := do(Request{Op: "extract", Path: name, To: dest}); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(filepath.Join(e.home, dest, "site/css/a.css")); string(b) != "a{}" {
			t.Errorf("%s round trip", name)
		}
		src, _ := os.Stat(filepath.Join(e.home, "site/css/a.css"))
		if got, _ := os.Stat(filepath.Join(e.home, dest, "site/css/a.css")); got.ModTime().Unix() != src.ModTime().Unix() {
			t.Errorf("%s: modification time not kept: %v vs %v", name, got.ModTime(), src.ModTime())
		}
		if l, _ := os.Readlink(filepath.Join(e.home, dest, "site/home.html")); l != "index.html" {
			t.Errorf("%s link", name)
		}
	}
	if _, err := do(Request{Op: "compress", Paths: []string{"/site"}, To: "/x.rar"}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("format: %v", err)
	}
}

func TestClean(t *testing.T) {
	for in, want := range map[string]string{"/": ".", "/a/../b": "b", "/../..": ".", "//a//b/": "a/b"} {
		if got, err := Clean(in); err != nil || got != want {
			t.Errorf("%s: %s %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "a", "/a\x00b", "/" + strings.Repeat("a", 5000)} {
		if _, err := Clean(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// A link is judged by where it really is: links reached through other links
// (from the archive, or already in the folder) are left out.
func TestExtractJudgesLinksWhereTheyAre(t *testing.T) {
	e := newEnv(t)
	pub := filepath.Join(e.home, "domains/shop.com/public_html")
	os.MkdirAll(filepath.Join(pub, "real/deep"), 0o755)
	os.Symlink("real/deep", filepath.Join(pub, "already"))
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	link := func(name, target string) {
		h := &zip.FileHeader{Name: name}
		h.SetMode(os.ModeSymlink | 0o777)
		w, _ := zw.CreateHeader(h)
		io.WriteString(w, target)
	}
	link("a/first", "../real")
	link("already/x", "../y")
	link("a/first/z", "../y")
	link("b/mixed", "c/../../d")
	zw.Close()
	e.write(t, "/l.zip", b.String(), false, 0)
	res, err := e.m.Do(ctx, OpSpec{User: "shop", Request: Request{Op: "extract", Path: "/l.zip", To: "/domains/shop.com/public_html"}})
	if err != nil {
		t.Fatal(err)
	}
	if l, _ := os.Readlink(filepath.Join(pub, "a/first")); l != "../real" {
		t.Error("ordinary link missing")
	}
	for _, p := range []string{"real/deep/x", "real/z", "b/mixed"} {
		if _, err := os.Lstat(filepath.Join(pub, p)); err == nil {
			t.Errorf("%s was created", p)
		}
	}
	if len(res.Skipped) != 3 {
		t.Errorf("skipped: %v", res.Skipped)
	}
}
