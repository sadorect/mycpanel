package deploy

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

// The test binary is also the helper.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "deploy-helper" {
		os.Exit(RunHelper(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

type fakeSites struct{ home string }

func (f fakeSites) Paths(domain string) (*domains.SitePaths, error) {
	if domain != "example.com" {
		return nil, domains.NotFound("no site " + domain)
	}
	return &domains.SitePaths{Record: &domains.Record{Domain: domain, User: "ex"}, Home: f.home, SiteRel: "/domains/" + domain}, nil
}

type env struct {
	t        *testing.T
	m        *Manager
	mu       sync.Mutex
	site     string
	repo     string
	switched []string
	n        int
}

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.test", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.test", "GIT_CONFIG_NOSYSTEM=1", "HOME="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newEnv(t *testing.T) *env {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	home := filepath.Join(root, "home", "ex")
	site := filepath.Join(home, "domains", "example.com")
	os.MkdirAll(filepath.Join(site, "public_html"), 0o755)
	os.WriteFile(filepath.Join(site, "public_html", "index.html"), []byte("old site"), 0o644)
	repo := filepath.Join(root, "repo")
	os.MkdirAll(repo, 0o755)
	gitRun(t, repo, "init", "-q", "-b", "main")
	e := &env{t: t, site: site, repo: repo}
	e.commit("index.php", "v1", ".env", "FROM_REPO=1", "storage/app/.keep", "")
	e.m = &Manager{
		Sites: fakeSites{home: home}, Exe: os.Args[0], StateDir: filepath.Join(root, "state"), AllowFile: true,
		AsUser:      func(_, _ string, _ int, argv []string) []string { return argv },
		AfterSwitch: func(d string) []string { e.mu.Lock(); e.switched = append(e.switched, d); e.mu.Unlock(); return nil },
		RetryDelay:  10 * time.Millisecond,
	}
	return e
}

// commit writes name/content pairs and commits them.
func (e *env) commit(pairs ...string) string {
	for i := 0; i < len(pairs); i += 2 {
		p := filepath.Join(e.repo, pairs[i])
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(pairs[i+1]), 0o644)
	}
	gitRun(e.t, e.repo, "add", "-A")
	gitRun(e.t, e.repo, "commit", "-q", "-m", "change "+pairs[0])
	return gitRun(e.t, e.repo, "rev-parse", "HEAD")
}

func (e *env) spec(script string) StartSpec {
	e.n++
	return StartSpec{Domain: "example.com", ID: strings.Repeat("1", e.n), Repo: "file://" + e.repo, Branch: "main",
		Script: script, Shared: []string{".env", "storage/"}, Keep: 2}
}

func (e *env) deploy(spec StartSpec) *Run {
	e.t.Helper()
	if _, err := e.m.Start(spec); err != nil {
		e.t.Fatalf("start: %v", err)
	}
	e.m.Wait()
	run, log, _, err := e.m.Status("example.com", spec.ID, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	if testing.Verbose() {
		e.t.Logf("log of %s:\n%s", spec.ID, log)
	}
	return run
}

func (e *env) read(rel string) string {
	b, err := os.ReadFile(filepath.Join(e.site, rel))
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

func TestDeployBuildSharedAndRollback(t *testing.T) {
	e := newEnv(t)
	first := e.deploy(e.spec(`echo "built $COMMIT on $BRANCH for $DOMAIN" > build.txt; test -L .env`))
	if first.State != "succeeded" {
		t.Fatalf("first deploy: %+v", first)
	}
	if first.Previous != beforeName {
		t.Errorf("the old public_html should become %s, previous = %q", beforeName, first.Previous)
	}
	if got := e.read("public_html/index.php"); got != "v1" {
		t.Errorf("index.php = %q", got)
	}
	if got := e.read("public_html/build.txt"); !strings.Contains(got, "built "+first.Commit+" on main for example.com") {
		t.Errorf("build.txt = %q", got)
	}
	if got := e.read("deploy/shared/.env"); got != "FROM_REPO=1" {
		t.Errorf("the first deploy seeds shared/.env from the repository, got %q", got)
	}
	if got := e.read("deploy/releases/before-deploy/index.html"); got != "old site" {
		t.Errorf("the old site's files are kept: %q", got)
	}
	if _, err := os.Stat(filepath.Join(e.site, "public_html", ".git")); err == nil {
		t.Error("a release must not contain .git")
	}
	// the site edits its shared files; later deploys keep them
	os.WriteFile(filepath.Join(e.site, "deploy/shared/.env"), []byte("EDITED=1"), 0o640)
	os.WriteFile(filepath.Join(e.site, "deploy/shared/storage/app/upload.txt"), []byte("user file"), 0o640)

	e.commit("index.php", "v2", ".env", "FROM_REPO=2")
	second := e.deploy(e.spec(""))
	if second.State != "succeeded" || second.Previous != first.Release {
		t.Fatalf("second deploy: %+v (first %s)", second, first.Release)
	}
	if got := e.read("public_html/index.php"); got != "v2" {
		t.Errorf("index.php = %q", got)
	}
	if got := e.read("public_html/.env"); got != "EDITED=1" {
		t.Errorf("shared .env must survive deploys, got %q", got)
	}
	if got := e.read("public_html/storage/app/upload.txt"); got != "user file" {
		t.Errorf("shared storage must survive deploys, got %q", got)
	}
	if len(e.switched) != 2 {
		t.Errorf("AfterSwitch ran %d times", len(e.switched))
	}

	// a failing build leaves the live release alone
	e.commit("index.php", "v3")
	failed := e.deploy(e.spec("echo building; exit 7"))
	if failed.State != "failed" || !strings.Contains(failed.Error, "build commands failed") {
		t.Fatalf("failed build: %+v", failed)
	}
	if got := e.read("public_html/index.php"); got != "v2" {
		t.Errorf("a failed build must not change the site: %q", got)
	}
	entries, _ := os.ReadDir(filepath.Join(e.site, "deploy/releases"))
	for _, en := range entries {
		if strings.HasPrefix(en.Name(), ".new-") {
			t.Errorf("leftover %s", en.Name())
		}
	}

	// third deploy prunes (keep 2, plus live and previous)
	third := e.deploy(e.spec(""))
	if third.State != "succeeded" {
		t.Fatalf("third: %+v", third)
	}
	rels, err := e.m.Releases(context.Background(), "example.com")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range rels {
		names = append(names, r.Name)
	}
	if len(rels) != 2 || rels[0].Name != third.Release || !rels[0].Current || rels[1].Name != second.Release {
		t.Errorf("releases after prune = %v", names)
	}

	// rollback
	res, err := e.m.Activate(context.Background(), ActivateSpec{Domain: "example.com", Release: second.Release})
	if err != nil || res.Previous != third.Release {
		t.Fatalf("activate: %+v %v", res, err)
	}
	if got := e.read("public_html/index.php"); got != "v2" {
		t.Errorf("after rollback index.php = %q", got)
	}
	if _, err := e.m.Activate(context.Background(), ActivateSpec{Domain: "example.com", Release: "../x"}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("bad release name: %v", err)
	}

	// turning deploys off makes the live release a real folder again
	pre, err := e.m.Disable(context.Background(), DisableSpec{Domain: "example.com", DryRun: true})
	if err != nil || pre.Release != second.Release {
		t.Fatalf("disable preview: %+v %v", pre, err)
	}
	if _, err := e.m.Disable(context.Background(), DisableSpec{Domain: "example.com"}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(filepath.Join(e.site, "public_html"))
	if err != nil || !fi.IsDir() {
		t.Fatalf("public_html must be a folder again: %v %v", fi, err)
	}
	if got := e.read("public_html/.env"); got != "EDITED=1" {
		t.Errorf("shared .env must be moved back, got %q", got)
	}
	if fi, _ := os.Lstat(filepath.Join(e.site, "public_html/.env")); fi == nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Error(".env must be a real file after disable")
	}
	if _, err := os.Stat(filepath.Join(e.site, "deploy")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("deploy/ must be removed: %v", err)
	}
}

func TestHealthCheckRollsBack(t *testing.T) {
	e := newEnv(t)
	first := e.deploy(e.spec(""))
	if first.State != "succeeded" {
		t.Fatal(first)
	}
	calls := 0
	e.m.Health = func(ctx context.Context, rec *domains.Record, path string) error {
		calls++
		if path != "/up" {
			t.Errorf("path = %q", path)
		}
		return errors.New("example.com/up answered 500 Internal Server Error")
	}
	e.commit("index.php", "broken")
	spec := e.spec("")
	spec.HealthPath = "/up"
	run := e.deploy(spec)
	if run.State != "failed" || !run.RolledBack || !strings.Contains(run.Error, first.Release+" is live again") {
		t.Fatalf("run = %+v", run)
	}
	if got := e.read("public_html/index.php"); got != "v1" {
		t.Errorf("the previous release must be live again: %q", got)
	}
	if calls != 3 {
		t.Errorf("the check is tried 3 times, got %d", calls)
	}
}

func TestRedeployCommitAndBadInput(t *testing.T) {
	e := newEnv(t)
	c1 := gitRun(t, e.repo, "rev-parse", "HEAD")
	e.commit("index.php", "v2")
	spec := e.spec("")
	spec.Commit = c1
	run := e.deploy(spec)
	if run.State != "succeeded" || run.Commit != c1 {
		t.Fatalf("redeploy of an older commit: %+v", run)
	}
	if got := e.read("public_html/index.php"); got != "v1" {
		t.Errorf("index.php = %q", got)
	}
	spec = e.spec("")
	spec.Commit = "deadbeefdeadbeef"
	if run := e.deploy(spec); run.State != "failed" {
		t.Errorf("unknown commit: %+v", run)
	}
	spec = e.spec("")
	spec.Branch = "nope"
	if run := e.deploy(spec); run.State != "failed" {
		t.Errorf("missing branch: %+v", run)
	}

	bad := []func(*StartSpec){
		func(s *StartSpec) { s.ID = "x" },
		func(s *StartSpec) { s.Repo = "ext::sh -c touch% /tmp/pwned" },
		func(s *StartSpec) { s.Repo = "--upload-pack=touch /tmp/x" },
		func(s *StartSpec) { s.Branch = "-x" },
		func(s *StartSpec) { s.Shared = []string{"../etc"} },
		func(s *StartSpec) { s.Keep = 1 },
		func(s *StartSpec) { s.HealthPath = "up" },
		func(s *StartSpec) { s.Domain = "other.com" },
	}
	for i, f := range bad {
		s := e.spec("")
		f(&s)
		if _, err := e.m.Start(s); err == nil {
			t.Errorf("bad spec %d accepted", i)
		}
	}
	// file:// is refused outside tests
	e.m.AllowFile = false
	if _, err := e.m.Start(e.spec("")); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("file:// without AllowFile: %v", err)
	}
}

func TestOneDeployAtATime(t *testing.T) {
	e := newEnv(t)
	slow := e.spec("sleep 1")
	if _, err := e.m.Start(slow); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Start(e.spec("")); domains.KindOf(err) != domains.KindConflict {
		t.Errorf("second start while running: %v", err)
	}
	if _, err := e.m.Activate(context.Background(), ActivateSpec{Domain: "example.com", Release: beforeName}); domains.KindOf(err) != domains.KindConflict {
		t.Errorf("activate while running: %v", err)
	}
	e.m.Wait()
	if _, err := e.m.Start(slow); domains.KindOf(err) != domains.KindConflict {
		t.Errorf("a run id is used once: %v", err)
	}
}

func TestBuildTimeout(t *testing.T) {
	e := newEnv(t)
	// through the helper directly: the API's smallest limit is a minute
	req := Request{Op: "deploy", Repo: "file://" + e.repo, Branch: "main", Script: "sleep 30 & sleep 30", BuildTimeout: 2}
	start := time.Now()
	var res DeployResult
	err := e.m.helper(context.Background(), "example.com", req, 60, nil, &res)
	if err == nil || !strings.Contains(err.Error(), "took longer than 2s") {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Errorf("the build was not stopped in time (%s): its process group must be killed", d)
	}
	if got := e.read("public_html/index.html"); got != "old site" {
		t.Errorf("the site must be unchanged: %q", got)
	}
}

func TestRecover(t *testing.T) {
	e := newEnv(t)
	r := &Run{ID: "9", Domain: "example.com", State: "running", StartedAt: time.Now()}
	if err := e.m.save(r); err != nil {
		t.Fatal(err)
	}
	if n := e.m.Recover(); n != 1 {
		t.Errorf("recovered %d", n)
	}
	run, _, _, err := e.m.Status("example.com", "9", 0)
	if err != nil || run.State != "interrupted" {
		t.Errorf("run = %+v %v", run, err)
	}
}

func TestKey(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen not installed")
	}
	e := newEnv(t)
	k1, err := e.m.Key(context.Background(), "example.com", false)
	if err != nil || !strings.HasPrefix(k1.PublicKey, "ssh-ed25519 ") || !strings.Contains(k1.Fingerprint, "SHA256:") {
		t.Fatalf("key: %+v %v", k1, err)
	}
	k2, _ := e.m.Key(context.Background(), "example.com", false)
	if k2.PublicKey != k1.PublicKey {
		t.Error("the key must stay the same")
	}
	k3, _ := e.m.Key(context.Background(), "example.com", true)
	if k3.PublicKey == k1.PublicKey {
		t.Error("rotate must make a new key")
	}
	fi, err := os.Stat(filepath.Join(e.site, "deploy/.ssh/id_ed25519"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("private key mode: %v %v", fi, err)
	}
	// the branch check over file://
	res, err := e.m.Check(context.Background(), CheckSpec{Domain: "example.com", Repo: "file://" + e.repo, Branch: "main"})
	if err != nil || len(res.Commit) != 40 {
		t.Errorf("check: %+v %v", res, err)
	}
	if _, err := e.m.Check(context.Background(), CheckSpec{Domain: "example.com", Repo: "file://" + e.repo, Branch: "dev"}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("missing branch: %v", err)
	}
}

func TestParseRepo(t *testing.T) {
	good := map[string]string{
		"git@github.com:me/site.git":             "github.com",
		"ssh://git@git.example.com:2222/me/site": "git.example.com",
		"https://github.com/me/site.git":         "github.com",
		"https://oauth2:tok123@gitlab.com/me/s":  "gitlab.com",
	}
	for raw, host := range good {
		r, err := ParseRepo(raw, false)
		if err != nil || r.Host != host {
			t.Errorf("%s: %+v %v", raw, r, err)
		}
	}
	if r, _ := ParseRepo("https://oauth2:tok123@gitlab.com/me/s", false); strings.Contains(r.Display(), "tok123") {
		t.Errorf("Display leaks the token: %s", r.Display())
	}
	for _, raw := range []string{"", "-oProxyCommand=x", "ext::sh", "file:///tmp/x", "http://github.com/x", "git@github.com:me/../x",
		"ssh://u:pw@host/x", "https://host/x?y=1", "git@host:me/x;rm", "https://host/x y", "ssh://host:99999/x"} {
		if _, err := ParseRepo(raw, false); err == nil {
			t.Errorf("%q accepted", raw)
		}
	}
	for _, b := range []string{"main", "release/1.2", "feature-x"} {
		if validBranch(b) != nil {
			t.Errorf("branch %q refused", b)
		}
	}
	for _, b := range []string{"-x", "a..b", "x.lock", "/x", "x/", "a b", ""} {
		if validBranch(b) == nil {
			t.Errorf("branch %q accepted", b)
		}
	}
	if s, err := CleanShared([]string{" .env ", "storage/", "", ".env"}); err != nil || len(s) != 2 {
		t.Errorf("shared: %v %v", s, err)
	}
	for _, bad := range [][]string{{"../x"}, {"/abs"}, {"a/./b"}, {".git"}, {"storage/", "storage/app"}, {"a b"}} {
		if _, err := CleanShared(bad); err == nil {
			t.Errorf("shared %v accepted", bad)
		}
	}
}
