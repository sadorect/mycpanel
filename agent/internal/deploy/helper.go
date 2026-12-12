package deploy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Request is one helper operation, sent as the first line of its stdin.
type Request struct {
	Op     string `json:"op"` // key, check, deploy, activate, releases, disable
	Rotate bool   `json:"rotate,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
	// Commit (deploy): deploy this commit of the branch instead of its tip.
	Commit       string   `json:"commit,omitempty"`
	Script       string   `json:"script,omitempty"`
	Shared       []string `json:"shared,omitempty"`
	Keep         int      `json:"keep,omitempty"`
	PHP          string   `json:"php,omitempty"`
	BuildTimeout int      `json:"build_timeout,omitempty"` // seconds
	Release      string   `json:"release,omitempty"`       // activate
	AllowFile    bool     `json:"allow_file,omitempty"`    // tests only
	DryRun       bool     `json:"dry_run,omitempty"`
	Domain       string   `json:"domain,omitempty"`
	Now          int64    `json:"now,omitempty"` // unix seconds, names the release
}

// KeyInfo is a site's deploy key.
type KeyInfo struct {
	PublicKey   string `json:"public_key"`
	Fingerprint string `json:"fingerprint"`
}

// CheckResult: the branch's newest commit and the pinned host keys.
type CheckResult struct {
	Commit   string   `json:"commit"`
	HostKeys []string `json:"host_keys,omitempty"`
}

// Release is one deployed version of the site.
type Release struct {
	Name    string    `json:"name"`
	Commit  string    `json:"commit,omitempty"`
	Branch  string    `json:"branch,omitempty"`
	Message string    `json:"message,omitempty"`
	Created time.Time `json:"created"`
	Current bool      `json:"current"`
}

// DeployResult is what a finished build switched.
type DeployResult struct {
	Release  string   `json:"release"`
	Commit   string   `json:"commit"`
	Message  string   `json:"message"`
	Previous string   `json:"previous,omitempty"`
	Pruned   []string `json:"pruned,omitempty"`
}

// DisableResult says what turning deploys off does or did.
type DisableResult struct {
	Release string   `json:"release,omitempty"`
	Removed []string `json:"removed"`
}

type helperError struct {
	Kind string `json:"kind"`
	Msg  string `json:"error"`
}

func (e *helperError) Error() string { return e.Msg }

func hInvalid(format string, a ...any) error {
	return &helperError{Kind: "invalid", Msg: fmt.Sprintf(format, a...)}
}
func hConflict(format string, a ...any) error {
	return &helperError{Kind: "conflict", Msg: fmt.Sprintf(format, a...)}
}

// layout inside the site's folder (~/domains/DOMAIN)
const (
	deployDir  = "deploy"
	webDir     = "public_html"
	beforeName = "before-deploy"
)

var releaseRe = regexp.MustCompile(`^(\d{8}-\d{6}-[0-9a-f]{7,12}(-\d+)?|before-deploy)$`)

type helper struct {
	home, site string
	out        io.Writer // log: progress and build output
}

func (h *helper) p(parts ...string) string {
	return filepath.Join(append([]string{h.site, deployDir}, parts...)...)
}

func (h *helper) logf(format string, a ...any) {
	fmt.Fprintf(h.out, "==> "+format+"\n", a...)
}

// RunHelper is the helper process, run as the site's account: args =
// [HOME, SITE_DIR]. Exit 0 with the result as JSON on stderr's last line
// (stdout is the log, where build commands write too), or 3 with an error.
func RunHelper(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		var he *helperError
		if !errors.As(err, &he) {
			he = &helperError{Kind: "error", Msg: err.Error()}
		}
		json.NewEncoder(stderr).Encode(he)
		return 3
	}
	if len(args) != 2 || !filepath.IsAbs(args[0]) || !filepath.IsAbs(args[1]) {
		return fail(errors.New("usage: deploy-helper HOME SITE_DIR"))
	}
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && line == "" {
		return fail(fmt.Errorf("reading the request: %v", err))
	}
	var req Request
	if err := json.Unmarshal([]byte(line), &req); err != nil {
		return fail(fmt.Errorf("bad request: %v", err))
	}
	os.Setenv("HOME", args[0])
	h := &helper{home: args[0], site: args[1], out: stdout}
	if fi, err := os.Stat(h.site); err != nil || !fi.IsDir() {
		return fail(fmt.Errorf("the site's folder %s is missing", h.site))
	}
	var res any
	switch req.Op {
	case "key":
		res, err = h.key(req.Rotate)
	case "check":
		res, err = h.check(req)
	case "deploy":
		res, err = h.deploy(req)
	case "activate":
		res, err = h.activate(req.Release)
	case "releases":
		res, err = h.releases()
	case "disable":
		res, err = h.disable(req.DryRun)
	case "forget-host":
		res, err = h.forgetHost(req)
	default:
		err = hInvalid("unknown operation %q", req.Op)
	}
	if err != nil {
		return fail(err)
	}
	b, _ := json.Marshal(res)
	fmt.Fprintf(stderr, "%s\n", b)
	return 0
}

// lock allows one deploy operation per site at a time.
func (h *helper) lock() (func(), error) {
	if err := os.MkdirAll(h.p(), 0o750); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(h.p(".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, hConflict("another deploy of this site is running")
	}
	return func() { f.Close() }, nil
}

// ---- deploy key

func (h *helper) keyPath() string { return h.p(".ssh", "id_ed25519") }

func (h *helper) key(rotate bool) (*KeyInfo, error) {
	unlock, err := h.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := os.MkdirAll(h.p(".ssh"), 0o700); err != nil {
		return nil, err
	}
	if rotate {
		os.Remove(h.keyPath())
		os.Remove(h.keyPath() + ".pub")
	}
	if _, err := os.Stat(h.keyPath()); err != nil {
		os.Remove(h.keyPath() + ".pub")
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if out, err := exec.CommandContext(ctx, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "mycpanel deploy "+filepath.Base(h.site), "-f", h.keyPath()).CombinedOutput(); err != nil {
			return nil, fmt.Errorf("ssh-keygen: %v %s", err, strings.TrimSpace(string(out)))
		}
	}
	pub, err := os.ReadFile(h.keyPath() + ".pub")
	if err != nil {
		return nil, err
	}
	fp, _ := exec.Command("ssh-keygen", "-l", "-f", h.keyPath()+".pub").Output()
	return &KeyInfo{PublicKey: strings.TrimSpace(string(pub)), Fingerprint: strings.TrimSpace(string(fp))}, nil
}

// ---- repository access

func (h *helper) knownHosts() string { return h.p(".ssh", "known_hosts") }

// pin adds the repository host's keys to known_hosts the first time it is
// seen (trust on first use); the fingerprints are shown in the panel.
func (h *helper) pin(r *Repo) ([]string, error) {
	if r.Scheme != "ssh" {
		return nil, nil
	}
	entry := hostEntry(r)
	kh := h.knownHosts()
	if _, err := os.Stat(kh); err == nil {
		if out, err := exec.Command("ssh-keygen", "-F", entry, "-f", kh).Output(); err == nil && len(out) > 0 {
			return h.fingerprints(entry)
		}
	}
	h.logf("Fetching the host keys of %s (first connection: they are pinned)", entry)
	if err := os.MkdirAll(h.p(".ssh"), 0o700); err != nil {
		return nil, err
	}
	args := []string{"-T", "15", "-t", "ed25519,ecdsa,rsa"}
	if r.Port != "" {
		args = append(args, "-p", r.Port)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ssh-keyscan", append(args, "--", r.Host)...).Output()
	if err != nil || len(strings.TrimSpace(string(out))) == 0 {
		return nil, hInvalid("could not get the SSH host keys of %s: is the address right and port %s reachable?", r.Host, firstNonEmpty(r.Port, "22"))
	}
	f, err := os.OpenFile(kh, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = f.Write(out)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	return h.fingerprints(entry)
}

func hostEntry(r *Repo) string {
	if r.Port != "" && r.Port != "22" {
		return "[" + r.Host + "]:" + r.Port
	}
	return r.Host
}

func (h *helper) forgetHost(req Request) (map[string]string, error) {
	r, err := ParseRepo(req.Repo, req.AllowFile)
	if err != nil {
		return nil, err
	}
	if r.Scheme == "ssh" && exists(h.knownHosts()) {
		if out, err := exec.Command("ssh-keygen", "-R", hostEntry(r), "-f", h.knownHosts()).CombinedOutput(); err != nil {
			return nil, fmt.Errorf("ssh-keygen -R: %v %s", err, strings.TrimSpace(string(out)))
		}
		os.Remove(h.knownHosts() + ".old")
	}
	return map[string]string{"status": "forgotten"}, nil
}

func (h *helper) fingerprints(entry string) ([]string, error) {
	out, err := exec.Command("ssh-keygen", "-F", entry, "-f", h.knownHosts()).Output()
	if err != nil {
		return nil, nil
	}
	var lines []string
	for _, l := range strings.Split(string(out), "\n") {
		if l != "" && !strings.HasPrefix(l, "#") {
			lines = append(lines, l)
		}
	}
	tmp, err := os.CreateTemp(h.p(".ssh"), "fp-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	tmp.WriteString(strings.Join(lines, "\n") + "\n")
	tmp.Close()
	fp, err := exec.Command("ssh-keygen", "-l", "-f", tmp.Name()).Output()
	if err != nil {
		return nil, nil
	}
	var res []string
	for _, l := range strings.Split(strings.TrimSpace(string(fp)), "\n") {
		if f := strings.Fields(l); len(f) >= 2 {
			// "256 SHA256:... host (ED25519)" -> "ED25519 SHA256:..."
			res = append(res, strings.Trim(f[len(f)-1], "()")+" "+f[1])
		}
	}
	return res, nil
}

// git runs git with the deploy key, pinned host keys and only the
// repository's transport allowed; output goes to the log.
func (h *helper) git(ctx context.Context, r *Repo, allowFile bool, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = h.site
	proto := "https:ssh"
	if allowFile {
		proto += ":file"
	}
	ssh := fmt.Sprintf("ssh -i '%s' -o IdentitiesOnly=yes -o UserKnownHostsFile='%s' -o StrictHostKeyChecking=yes -o BatchMode=yes -o ConnectTimeout=20",
		h.keyPath(), h.knownHosts())
	cmd.Env = append(baseEnv(h.home),
		"GIT_SSH_COMMAND="+ssh,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=/bin/true",
		"GIT_ALLOW_PROTOCOL="+proto,
		"GIT_CONFIG_NOSYSTEM=1",
	)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if ctx.Err() != nil {
			msg = "timed out"
		}
		return out, fmt.Errorf("git %s: %s", args[0], firstNonEmpty(msg, err.Error()))
	}
	if s := strings.TrimSpace(stderr.String()); s != "" {
		fmt.Fprintln(h.out, s)
	}
	return out, nil
}

func baseEnv(home string) []string {
	return []string{"HOME=" + home, "PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8"}
}

func (h *helper) check(req Request) (*CheckResult, error) {
	r, err := ParseRepo(req.Repo, req.AllowFile)
	if err != nil {
		return nil, err
	}
	if err := validBranch(req.Branch); err != nil {
		return nil, err
	}
	if _, err := os.Stat(h.keyPath()); err != nil && r.Scheme == "ssh" {
		return nil, hConflict("the site has no deploy key yet")
	}
	keys, err := h.pin(r)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := h.git(ctx, r, req.AllowFile, "ls-remote", "--heads", "--", r.URL, "refs/heads/"+req.Branch)
	if err != nil {
		return nil, hInvalid("%s", accessHint(err.Error()))
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return nil, hInvalid("the repository has no branch %q", req.Branch)
	}
	return &CheckResult{Commit: f[0], HostKeys: keys}, nil
}

func accessHint(msg string) string {
	if strings.Contains(msg, "Permission denied") || strings.Contains(msg, "Could not read from remote") || strings.Contains(msg, "not found") || strings.Contains(msg, "Authentication failed") {
		return msg + " (add the site's deploy key to the repository, with read access)"
	}
	if strings.Contains(msg, "Host key verification failed") || strings.Contains(msg, "REMOTE HOST IDENTIFICATION HAS CHANGED") {
		return msg + " (the host's key differs from the one pinned at the first connection; forget the host key in the panel if the change is expected)"
	}
	return msg
}

// ---- deploy

type meta struct {
	Commit  string    `json:"commit,omitempty"`
	Branch  string    `json:"branch,omitempty"`
	Message string    `json:"message,omitempty"`
	Created time.Time `json:"created"`
}

type state struct {
	Shared []string `json:"shared"`
}

func (h *helper) deploy(req Request) (*DeployResult, error) {
	r, err := ParseRepo(req.Repo, req.AllowFile)
	if err != nil {
		return nil, err
	}
	if err := validBranch(req.Branch); err != nil {
		return nil, err
	}
	if req.Commit != "" && !commitRe.MatchString(req.Commit) {
		return nil, hInvalid("not a commit id: %q", req.Commit)
	}
	shared, err := CleanShared(req.Shared)
	if err != nil {
		return nil, err
	}
	unlock, err := h.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	for _, d := range []string{"releases", "shared", "meta", "bin"} {
		if err := os.MkdirAll(h.p(d), 0o750); err != nil {
			return nil, err
		}
	}
	h.cleanLeftovers()
	if _, err := h.pin(r); err != nil {
		return nil, err
	}

	// fetch into a bare cache, so later deploys only download what changed
	ctx := context.Background()
	repo := h.p("repo.git")
	if _, err := os.Stat(filepath.Join(repo, "HEAD")); err != nil {
		os.RemoveAll(repo)
		if _, err := h.git(ctx, r, req.AllowFile, "init", "--quiet", "--bare", repo); err != nil {
			return nil, err
		}
	}
	h.logf("Fetching %s from %s", req.Branch, r.Display())
	fctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	_, err = h.git(fctx, r, req.AllowFile, "--git-dir="+repo, "fetch", "--quiet", "--prune", "--no-tags", "--force", "--", r.URL, "+refs/heads/"+req.Branch+":refs/heads/"+req.Branch)
	cancel()
	if err != nil {
		return nil, hInvalid("%s", accessHint(err.Error()))
	}
	want := "refs/heads/" + req.Branch
	if req.Commit != "" {
		// a redeploy: the commit must be on the branch
		if _, err := h.git(ctx, r, req.AllowFile, "--git-dir="+repo, "merge-base", "--is-ancestor", req.Commit, want); err != nil {
			return nil, hInvalid("commit %s is not on branch %s", req.Commit, req.Branch)
		}
		want = req.Commit
	}
	out, err := h.git(ctx, r, req.AllowFile, "--git-dir="+repo, "log", "-1", "--format=%H%n%s", want, "--")
	if err != nil {
		return nil, err
	}
	commit, msg, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if len(msg) > 200 {
		msg = msg[:200]
	}
	h.logf("Commit %s: %s", commit[:12], msg)

	now := time.Now().UTC()
	if req.Now > 0 {
		now = time.Unix(req.Now, 0).UTC()
	}
	name := now.Format("20060102-150405") + "-" + commit[:7]
	for i := 2; exists(h.p("releases", name)); i++ {
		name = fmt.Sprintf("%s-%s-%d", now.Format("20060102-150405"), commit[:7], i)
	}
	tmp := h.p("releases", ".new-"+name)
	if err := os.MkdirAll(tmp, 0o750); err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			os.RemoveAll(tmp)
		}
	}()
	h.logf("Unpacking into releases/%s", name)
	if err := h.unpack(ctx, r, req.AllowFile, repo, commit, tmp); err != nil {
		return nil, err
	}
	if err := h.linkShared(tmp, shared); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Script) != "" {
		if err := h.build(req, tmp, commit, name); err != nil {
			return nil, err
		}
	} else {
		h.logf("No build commands")
	}
	if err := os.Rename(tmp, h.p("releases", name)); err != nil {
		return nil, err
	}
	ok = true
	writeJSON(h.p("meta", name+".json"), meta{Commit: commit, Branch: req.Branch, Message: msg, Created: time.Now().UTC()})
	writeJSON(h.p("state.json"), state{Shared: shared})

	prev, err := h.switchTo(name)
	if err != nil {
		os.RemoveAll(h.p("releases", name))
		os.Remove(h.p("meta", name+".json"))
		return nil, err
	}
	h.logf("releases/%s is live", name)
	res := &DeployResult{Release: name, Commit: commit, Message: msg, Previous: prev}
	res.Pruned = h.prune(req.Keep, name, prev)
	return res, nil
}

func (h *helper) cleanLeftovers() {
	entries, _ := os.ReadDir(h.p("releases"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".new-") {
			os.RemoveAll(h.p("releases", e.Name()))
		}
	}
	os.Remove(filepath.Join(h.site, webDir+".mycpanel-new"))
}

// unpack writes the commit's files (no .git) with git archive | tar.
func (h *helper) unpack(ctx context.Context, r *Repo, allowFile bool, repo, commit, dir string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	archive := exec.CommandContext(ctx, "git", "--git-dir="+repo, "archive", "--format=tar", commit)
	archive.Env = baseEnv(h.home)
	tar := exec.CommandContext(ctx, "tar", "--extract", "--no-same-owner", "--directory="+dir)
	tar.Env = baseEnv(h.home)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		return err
	}
	var aerr, terr strings.Builder
	archive.Stderr, tar.Stderr, tar.Stdin = &aerr, &terr, pipe
	if err := archive.Start(); err != nil {
		return err
	}
	if err := tar.Run(); err != nil {
		archive.Process.Kill()
		archive.Wait()
		return fmt.Errorf("unpacking: %v %s", err, strings.TrimSpace(terr.String()))
	}
	if err := archive.Wait(); err != nil {
		return fmt.Errorf("git archive: %v %s", err, strings.TrimSpace(aerr.String()))
	}
	return nil
}

// linkShared replaces the shared paths in the release with links to
// deploy/shared, seeding shared/ from the release the first time.
func (h *helper) linkShared(rel string, shared []string) error {
	for _, s := range shared {
		dir := strings.HasSuffix(s, "/")
		p := strings.TrimSuffix(s, "/")
		in, keep := filepath.Join(rel, p), h.p("shared", p)
		if err := os.MkdirAll(filepath.Dir(keep), 0o750); err != nil {
			return err
		}
		if !exists(keep) {
			if exists(in) {
				h.logf("Shared %s: first deploy, kept from the repository", s)
				if err := os.Rename(in, keep); err != nil {
					return err
				}
			} else if dir {
				h.logf("Shared %s: created (empty folder)", s)
				if err := os.MkdirAll(keep, 0o750); err != nil {
					return err
				}
			} else {
				h.logf("Shared %s: created (empty file: edit deploy/shared/%s)", s, p)
				if err := os.WriteFile(keep, nil, 0o640); err != nil {
					return err
				}
			}
		}
		if err := os.RemoveAll(in); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(in), 0o750); err != nil {
			return err
		}
		target, err := filepath.Rel(filepath.Dir(in), keep)
		if err != nil {
			return err
		}
		if err := os.Symlink(target, in); err != nil {
			return err
		}
	}
	return nil
}

// build runs the build commands with sh -e in the new release.
func (h *helper) build(req Request, rel, commit, name string) error {
	bin := h.p("bin")
	os.Remove(filepath.Join(bin, "php"))
	if req.PHP != "" {
		if err := os.Symlink(req.PHP, filepath.Join(bin, "php")); err != nil {
			return err
		}
	}
	script := h.p(".build.sh")
	if err := os.WriteFile(script, []byte(req.Script+"\n"), 0o600); err != nil {
		return err
	}
	defer os.Remove(script)
	timeout := time.Duration(req.BuildTimeout) * time.Second
	if timeout <= 0 {
		timeout = 20 * time.Minute
	}
	h.logf("Running the build commands (at most %s)", timeout)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.Command("/bin/sh", "-e", "-x", script)
	cmd.Dir = rel
	cmd.Env = []string{
		"HOME=" + h.home, "LANG=C.UTF-8",
		"PATH=" + bin + ":" + filepath.Join(h.home, ".local/bin") + ":/usr/local/bin:/usr/bin:/bin",
		"RELEASE_DIR=" + rel, "SHARED_DIR=" + h.p("shared"), "RELEASE=" + name,
		"COMMIT=" + commit, "BRANCH=" + req.Branch, "DOMAIN=" + req.Domain,
		"CI=1", "COMPOSER_NO_INTERACTION=1",
	}
	cmd.Stdout, cmd.Stderr = h.out, h.out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			return hInvalid("the build commands failed (%v): see the log; the live site was not changed", err)
		}
		return nil
	case <-ctx.Done():
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
		return hInvalid("the build commands took longer than %s and were stopped; the live site was not changed", timeout)
	}
}

// switchTo points public_html at the release in one rename. A real
// public_html (the site before its first deploy) becomes the release
// "before-deploy". Returns the release that was live.
func (h *helper) switchTo(name string) (string, error) {
	web := filepath.Join(h.site, webDir)
	prev := ""
	fi, err := os.Lstat(web)
	switch {
	case err == nil && fi.Mode()&os.ModeSymlink != 0:
		prev = h.currentName()
	case err == nil && fi.IsDir():
		if exists(h.p("releases", beforeName)) {
			return "", hConflict("%s is a folder again and releases/%s exists: move one of them away first", webDir, beforeName)
		}
		h.logf("Keeping the site's previous files as releases/%s", beforeName)
		if err := os.Rename(web, h.p("releases", beforeName)); err != nil {
			return "", err
		}
		writeJSON(h.p("meta", beforeName+".json"), meta{Message: "Files from before the first deploy", Created: fi.ModTime().UTC()})
		prev = beforeName
	case err == nil:
		return "", hConflict("%s is neither a folder nor a link", webDir)
	case !errors.Is(err, os.ErrNotExist):
		return "", err
	}
	tmp := web + ".mycpanel-new"
	os.Remove(tmp)
	if err := os.Symlink(filepath.Join(deployDir, "releases", name), tmp); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, web); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return prev, nil
}

// currentName is the release public_html points at ("" if none).
func (h *helper) currentName() string {
	t, err := os.Readlink(filepath.Join(h.site, webDir))
	if err != nil {
		return ""
	}
	prefix := filepath.Join(deployDir, "releases") + "/"
	if !strings.HasPrefix(t, prefix) || !releaseRe.MatchString(strings.TrimPrefix(t, prefix)) {
		return ""
	}
	return strings.TrimPrefix(t, prefix)
}

// prune keeps the newest keep releases plus the live and previous ones.
func (h *helper) prune(keep int, current, prev string) []string {
	if keep < 2 {
		keep = 5
	}
	rels, _ := h.releases()
	var pruned []string
	n := 0
	for _, r := range rels { // newest first
		n++
		if n <= keep || r.Name == current || r.Name == prev {
			continue
		}
		chmodWritable(h.p("releases", r.Name))
		if err := os.RemoveAll(h.p("releases", r.Name)); err != nil {
			h.logf("Could not remove releases/%s: %v", r.Name, err)
			continue
		}
		os.Remove(h.p("meta", r.Name+".json"))
		pruned = append(pruned, r.Name)
	}
	if len(pruned) > 0 {
		h.logf("Removed old releases: %s", strings.Join(pruned, ", "))
	}
	return pruned
}

// chmodWritable lets RemoveAll delete read-only folders (Go's module cache
// and some package managers leave them).
func chmodWritable(dir string) {
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			if fi, err := d.Info(); err == nil && fi.Mode().Perm()&0o200 == 0 {
				os.Chmod(p, fi.Mode().Perm()|0o700)
			}
		}
		return nil
	})
}

func (h *helper) releases() ([]Release, error) {
	entries, err := os.ReadDir(h.p("releases"))
	if errors.Is(err, os.ErrNotExist) {
		return []Release{}, nil
	}
	if err != nil {
		return nil, err
	}
	cur := h.currentName()
	out := []Release{}
	for _, e := range entries {
		if !e.IsDir() || !releaseRe.MatchString(e.Name()) {
			continue
		}
		r := Release{Name: e.Name(), Current: e.Name() == cur}
		var m meta
		if b, err := os.ReadFile(h.p("meta", e.Name()+".json")); err == nil && json.Unmarshal(b, &m) == nil {
			r.Commit, r.Branch, r.Message, r.Created = m.Commit, m.Branch, m.Message, m.Created
		} else if fi, err := e.Info(); err == nil {
			r.Created = fi.ModTime().UTC()
		}
		out = append(out, r)
	}
	// newest first; the site's files from before the first deploy are the oldest
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Name == beforeName) != (b.Name == beforeName) {
			return b.Name == beforeName
		}
		if !a.Created.Equal(b.Created) {
			return a.Created.After(b.Created)
		}
		return a.Name > b.Name
	})
	return out, nil
}

func (h *helper) activate(name string) (*DeployResult, error) {
	if !releaseRe.MatchString(name) {
		return nil, hInvalid("not a release name: %q", name)
	}
	unlock, err := h.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	if fi, err := os.Stat(h.p("releases", name)); err != nil || !fi.IsDir() {
		return nil, &helperError{Kind: "not_found", Msg: "no release " + name}
	}
	if h.currentName() == name {
		return &DeployResult{Release: name, Previous: name}, nil
	}
	if fi, err := os.Lstat(filepath.Join(h.site, webDir)); err == nil && fi.Mode()&os.ModeSymlink == 0 {
		return nil, hConflict("%s is a folder, not a deployed release: deploy first", webDir)
	}
	prev, err := h.switchTo(name)
	if err != nil {
		return nil, err
	}
	var m meta
	if b, err := os.ReadFile(h.p("meta", name+".json")); err == nil {
		json.Unmarshal(b, &m)
	}
	h.logf("releases/%s is live (was %s)", name, prev)
	return &DeployResult{Release: name, Commit: m.Commit, Message: m.Message, Previous: prev}, nil
}

// disable makes the live release the site's real public_html again (with
// its shared files moved back in) and removes deploy/.
func (h *helper) disable(dryRun bool) (*DisableResult, error) {
	unlock, err := h.lock()
	if err != nil {
		return nil, err
	}
	cur := h.currentName()
	res := &DisableResult{Release: cur, Removed: []string{}}
	rels, _ := h.releases()
	for _, r := range rels {
		if r.Name != cur {
			res.Removed = append(res.Removed, "releases/"+r.Name)
		}
	}
	res.Removed = append(res.Removed, "the deploy key and the repository cache")
	if dryRun {
		unlock()
		return res, nil
	}
	web := filepath.Join(h.site, webDir)
	if cur != "" {
		var st state
		if b, err := os.ReadFile(h.p("state.json")); err == nil {
			json.Unmarshal(b, &st)
		}
		rel := h.p("releases", cur)
		for _, s := range st.Shared {
			p := strings.TrimSuffix(s, "/")
			in, keep := filepath.Join(rel, p), h.p("shared", p)
			if fi, err := os.Lstat(in); err == nil && fi.Mode()&os.ModeSymlink != 0 && exists(keep) {
				os.Remove(in)
				if err := os.Rename(keep, in); err != nil {
					unlock()
					return nil, err
				}
			}
		}
		if err := os.Remove(web); err != nil {
			unlock()
			return nil, err
		}
		if err := os.Rename(rel, web); err != nil {
			os.Symlink(filepath.Join(deployDir, "releases", cur), web)
			unlock()
			return nil, err
		}
	} else if fi, err := os.Lstat(web); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		unlock()
		return nil, hConflict("%s links somewhere outside deploy/releases: fix it first", webDir)
	}
	unlock()
	chmodWritable(h.p())
	if err := os.RemoveAll(h.p()); err != nil {
		return nil, err
	}
	return res, nil
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func writeJSON(p string, v any) error {
	b, _ := json.MarshalIndent(v, "", "  ")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func firstNonEmpty(a ...string) string {
	for _, s := range a {
		if s != "" {
			return s
		}
	}
	return ""
}
