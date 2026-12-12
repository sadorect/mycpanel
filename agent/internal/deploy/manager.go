// Package deploy publishes a site from a Git repository.
//
// Everything in the site's folder is done by a helper process (this
// binary, "deploy-helper") running as the site's account in its slice:
// the deploy key, the bare repository cache, the releases, the build
// commands and the switch of public_html. The agent itself only writes
// its own state (run status and logs), reloads PHP-FPM, restarts the
// site's apps and checks the site answers.
//
// Layout in ~/domains/DOMAIN:
//
//	public_html -> deploy/releases/20261212-150405-abc1234   (one rename switches it)
//	deploy/releases/NAME     one folder per deploy (git archive, no .git)
//	deploy/shared/...        files kept across releases (.env, storage/), linked in
//	deploy/repo.git          bare cache of the branch
//	deploy/.ssh/             the site's deploy key and pinned host keys
//	deploy/meta/NAME.json    commit and message of each release
package deploy

import (
	"bytes"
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
	"sync"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// Sites finds a site and its folders.
type Sites interface {
	Paths(domain string) (*domains.SitePaths, error)
}

type Manager struct {
	Sites Sites
	// Exe is this binary (it is also the helper).
	Exe string
	// AsUser turns argv into one that runs as user in its slice for at
	// most maxSec seconds (systemd-run in production).
	AsUser func(user, home string, maxSec int, argv []string) []string
	// StateDir keeps each run's status and log.
	StateDir string
	// PHPBin finds the command-line PHP of a version for the build.
	PHPBin func(version string) (string, error)
	// AfterSwitch runs when another release went live (reload PHP-FPM,
	// restart the site's apps); what fails is a warning.
	AfterSwitch func(domain string) []string
	// Health asks the site for path after a switch (nil: no check); an
	// error rolls the deploy back.
	Health func(ctx context.Context, rec *domains.Record, path string) error
	// AllowFile lets tests deploy from file:// repositories.
	AllowFile bool
	// RetryDelay is the first pause between health checks (default 2 s).
	RetryDelay time.Duration
	Now        func() time.Time

	mu      sync.Mutex
	running map[string]string // domain -> run id
	wg      sync.WaitGroup
}

// Run is one deploy as the panel follows it.
type Run struct {
	ID         string     `json:"id"`
	Domain     string     `json:"domain"`
	State      string     `json:"state"` // running, succeeded, failed, interrupted
	Commit     string     `json:"commit,omitempty"`
	Message    string     `json:"message,omitempty"`
	Release    string     `json:"release,omitempty"`
	Previous   string     `json:"previous,omitempty"`
	RolledBack bool       `json:"rolled_back,omitempty"`
	Error      string     `json:"error,omitempty"`
	Warnings   []string   `json:"warnings,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// StartSpec is one deploy request.
type StartSpec struct {
	Domain string `json:"domain"`
	// ID names the run (the panel's deployment id).
	ID     string   `json:"id"`
	Repo   string   `json:"repo"`
	Branch string   `json:"branch"`
	Commit string   `json:"commit,omitempty"`
	Script string   `json:"script"`
	Shared []string `json:"shared"`
	Keep   int      `json:"keep"`
	// BuildTimeout in minutes (default 20, at most 120).
	BuildTimeout int `json:"build_timeout"`
	// HealthPath is requested after the switch ("" = no check).
	HealthPath string `json:"health_path"`
}

// MaxLog bounds a run's log.
const MaxLog = 4 << 20

var (
	idRe     = regexp.MustCompile(`^[0-9]{1,18}$`)
	healthRe = regexp.MustCompile(`^/[A-Za-z0-9._~/?&=%+-]{0,200}$`)
)

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) site(domain string) (*domains.SitePaths, string, error) {
	sp, err := m.Sites.Paths(domain)
	if err != nil {
		return nil, "", err
	}
	return sp, filepath.Join(sp.Home, filepath.FromSlash(strings.TrimPrefix(sp.SiteRel, "/"))), nil
}

// helper runs one operation as the site's account. log receives the
// progress (and build output); the result is decoded into v.
func (m *Manager) helper(ctx context.Context, domain string, req Request, maxSec int, log io.Writer, v any) error {
	sp, dir, err := m.site(domain)
	if err != nil {
		return err
	}
	req.Domain = sp.Record.Domain
	req.AllowFile = m.AllowFile
	line, _ := json.Marshal(req)
	argv := m.AsUser(sp.Record.User, sp.Home, maxSec, []string{m.Exe, "deploy-helper", sp.Home, dir})
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin = bytes.NewReader(append(line, '\n'))
	if log == nil {
		log = io.Discard
	}
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = log, &stderr
	runErr := cmd.Run()
	last := lastLine(stderr.String())
	if runErr == nil {
		if v == nil {
			return nil
		}
		if err := json.Unmarshal([]byte(last), v); err != nil {
			return fmt.Errorf("deploy helper: unreadable result %q", last)
		}
		return nil
	}
	var he helperError
	if json.Unmarshal([]byte(last), &he) == nil && he.Msg != "" {
		switch he.Kind {
		case "invalid":
			return domains.Invalid(he.Msg)
		case "conflict":
			return domains.Conflict(he.Msg)
		case "not_found":
			return domains.NotFound(he.Msg)
		}
		return errors.New(he.Msg)
	}
	if ctx.Err() != nil {
		return fmt.Errorf("the deploy helper was stopped: %v", ctx.Err())
	}
	return fmt.Errorf("deploy helper: %v %s", runErr, strings.TrimSpace(stderr.String()))
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}

// Key returns the site's deploy key, creating it (or a new one) first.
func (m *Manager) Key(ctx context.Context, domain string, rotate bool) (*KeyInfo, error) {
	var k KeyInfo
	return &k, m.helper(ctx, domain, Request{Op: "key", Rotate: rotate}, 120, nil, &k)
}

// CheckSpec: can the site read the branch?
type CheckSpec struct {
	Domain string `json:"domain"`
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
}

func (m *Manager) Check(ctx context.Context, spec CheckSpec) (*CheckResult, error) {
	if _, err := ParseRepo(spec.Repo, m.AllowFile); err != nil {
		return nil, toDomainErr(err)
	}
	if err := validBranch(spec.Branch); err != nil {
		return nil, toDomainErr(err)
	}
	var r CheckResult
	return &r, m.helper(ctx, spec.Domain, Request{Op: "check", Repo: spec.Repo, Branch: spec.Branch}, 180, nil, &r)
}

// ForgetHost removes a repository host's pinned keys (after the host
// changed them on purpose); the next connection pins the new ones.
func (m *Manager) ForgetHost(ctx context.Context, domain, repo string) error {
	r, err := ParseRepo(repo, m.AllowFile)
	if err != nil {
		return toDomainErr(err)
	}
	if r.Scheme != "ssh" {
		return nil
	}
	return m.helper(ctx, domain, Request{Op: "forget-host", Repo: repo}, 60, nil, nil)
}

func toDomainErr(err error) error {
	var he *helperError
	if errors.As(err, &he) {
		switch he.Kind {
		case "conflict":
			return domains.Conflict(he.Msg)
		case "not_found":
			return domains.NotFound(he.Msg)
		}
		return domains.Invalid(he.Msg)
	}
	return err
}

func (m *Manager) runDir(domain string) string { return filepath.Join(m.StateDir, domain) }

func (m *Manager) save(r *Run) error {
	if err := os.MkdirAll(m.runDir(r.Domain), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(r, "", "  ")
	p := filepath.Join(m.runDir(r.Domain), r.ID+".json")
	if err := os.WriteFile(p+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

// Start checks the request and runs the deploy in the background; follow
// it with Status. One deploy per site at a time.
func (m *Manager) Start(spec StartSpec) (*Run, error) {
	if !idRe.MatchString(spec.ID) {
		return nil, domains.Invalid("the run id must be digits")
	}
	if _, err := ParseRepo(spec.Repo, m.AllowFile); err != nil {
		return nil, toDomainErr(err)
	}
	if err := validBranch(spec.Branch); err != nil {
		return nil, toDomainErr(err)
	}
	if spec.Commit != "" && !commitRe.MatchString(spec.Commit) {
		return nil, domains.Invalid("not a commit id: " + spec.Commit)
	}
	shared, err := CleanShared(spec.Shared)
	if err != nil {
		return nil, toDomainErr(err)
	}
	spec.Shared = shared
	if len(spec.Script) > 20000 || strings.ContainsRune(spec.Script, 0) {
		return nil, domains.Invalid("the build commands are too long")
	}
	if spec.Keep == 0 {
		spec.Keep = 5
	}
	if spec.Keep < 2 || spec.Keep > 30 {
		return nil, domains.Invalid("keep between 2 and 30 releases")
	}
	if spec.BuildTimeout == 0 {
		spec.BuildTimeout = 20
	}
	if spec.BuildTimeout < 1 || spec.BuildTimeout > 120 {
		return nil, domains.Invalid("the build time limit must be 1-120 minutes")
	}
	if spec.HealthPath != "" && !healthRe.MatchString(spec.HealthPath) {
		return nil, domains.Invalid("the health check path must start with / (like /up)")
	}
	sp, _, err := m.site(spec.Domain)
	if err != nil {
		return nil, err
	}
	domain := sp.Record.Domain
	php := ""
	if sp.Record.PHP != "" && m.PHPBin != nil {
		php, _ = m.PHPBin(sp.Record.PHP)
	}

	m.mu.Lock()
	if m.running == nil {
		m.running = map[string]string{}
	}
	if id, busy := m.running[domain]; busy {
		m.mu.Unlock()
		return nil, domains.Conflict("deploy " + id + " of " + domain + " is still running")
	}
	if _, err := os.Stat(filepath.Join(m.runDir(domain), spec.ID+".json")); err == nil {
		m.mu.Unlock()
		return nil, domains.Conflict("run " + spec.ID + " already exists")
	}
	run := &Run{ID: spec.ID, Domain: domain, State: "running", StartedAt: m.now().UTC()}
	if err := m.save(run); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	m.running[domain] = spec.ID
	m.mu.Unlock()
	cp := *run

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.execute(run, spec, php)
		m.mu.Lock()
		delete(m.running, domain)
		m.mu.Unlock()
		m.pruneRuns(domain)
	}()
	return &cp, nil
}

// Wait blocks until background deploys finish (tests, shutdown).
func (m *Manager) Wait() { m.wg.Wait() }

func (m *Manager) execute(run *Run, spec StartSpec, php string) {
	logPath := filepath.Join(m.runDir(run.Domain), run.ID+".log")
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	finish := func(err error) {
		t := m.now().UTC()
		run.FinishedAt = &t
		if err != nil {
			run.State, run.Error = "failed", err.Error()
		} else {
			run.State = "succeeded"
		}
		m.save(run)
	}
	if err != nil {
		finish(err)
		return
	}
	defer f.Close()
	log := &capped{w: f, max: MaxLog}
	logf := func(format string, a ...any) { fmt.Fprintf(log, "==> "+format+"\n", a...) }

	req := Request{Op: "deploy", Repo: spec.Repo, Branch: spec.Branch, Commit: spec.Commit, Script: spec.Script,
		Shared: spec.Shared, Keep: spec.Keep, PHP: php, BuildTimeout: spec.BuildTimeout * 60, Now: m.now().Unix()}
	// fetch and unpack get 30 minutes on top of the build's limit
	maxSec := spec.BuildTimeout*60 + 1800
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(maxSec+60)*time.Second)
	defer cancel()
	var res DeployResult
	if err := m.helper(ctx, run.Domain, req, maxSec, log, &res); err != nil {
		logf("Failed: %v", err)
		finish(err)
		return
	}
	run.Commit, run.Message, run.Release, run.Previous = res.Commit, res.Message, res.Release, res.Previous
	m.save(run)
	run.Warnings = m.afterSwitch(run.Domain, logf)

	if spec.HealthPath != "" && m.Health != nil {
		sp, _, err := m.site(run.Domain)
		if err == nil {
			logf("Checking %s answers", spec.HealthPath)
			err = m.checkWithRetry(sp.Record, spec.HealthPath)
		}
		if err != nil {
			logf("Health check failed: %v", err)
			if res.Previous == "" {
				finish(fmt.Errorf("the site failed its health check (%v) and there is no earlier release to go back to", err))
				return
			}
			var back DeployResult
			if rerr := m.helper(context.Background(), run.Domain, Request{Op: "activate", Release: res.Previous}, 120, log, &back); rerr != nil {
				logf("Going back to %s failed: %v", res.Previous, rerr)
				finish(fmt.Errorf("the site failed its health check (%v), and going back to %s failed too: %v", err, res.Previous, rerr))
				return
			}
			run.RolledBack = true
			run.Warnings = append(run.Warnings, m.afterSwitch(run.Domain, logf)...)
			finish(fmt.Errorf("the site failed its health check (%v); %s is live again", err, res.Previous))
			return
		}
		logf("The site answers")
	}
	logf("Done")
	finish(nil)
}

// checkWithRetry gives a restarted site a few seconds to come up.
func (m *Manager) checkWithRetry(rec *domains.Record, path string) error {
	var err error
	for i := 0; i < 3; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		err = m.Health(ctx, rec, path)
		cancel()
		if err == nil {
			return nil
		}
		if i < 2 {
			d := m.RetryDelay
			if d == 0 {
				d = 2 * time.Second
			}
			time.Sleep(time.Duration(i+1) * d)
		}
	}
	return err
}

func (m *Manager) afterSwitch(domain string, logf func(string, ...any)) []string {
	if m.AfterSwitch == nil {
		return nil
	}
	w := m.AfterSwitch(domain)
	for _, s := range w {
		logf("Warning: %s", s)
	}
	return w
}

// Status returns a run and its log from offset (at most 256 KiB).
func (m *Manager) Status(domain, id string, offset int64) (*Run, string, int64, error) {
	if !idRe.MatchString(id) {
		return nil, "", 0, domains.Invalid("the run id must be digits")
	}
	sp, _, err := m.site(domain)
	if err != nil {
		return nil, "", 0, err
	}
	domain = sp.Record.Domain
	b, err := os.ReadFile(filepath.Join(m.runDir(domain), id+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", 0, domains.NotFound("no deploy run " + id + " of " + domain)
	}
	if err != nil {
		return nil, "", 0, err
	}
	var r Run
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, "", 0, err
	}
	f, err := os.Open(filepath.Join(m.runDir(domain), id+".log"))
	if err != nil {
		return &r, "", offset, nil
	}
	defer f.Close()
	if offset < 0 {
		offset = 0
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return &r, "", offset, nil
	}
	buf, _ := io.ReadAll(io.LimitReader(f, 256<<10))
	return &r, string(buf), offset + int64(len(buf)), nil
}

// Releases lists the site's releases, newest first.
func (m *Manager) Releases(ctx context.Context, domain string) ([]Release, error) {
	var rels []Release
	return rels, m.helper(ctx, domain, Request{Op: "releases"}, 60, nil, &rels)
}

// ActivateSpec makes an earlier release live (a rollback).
type ActivateSpec struct {
	Domain  string `json:"domain"`
	Release string `json:"release"`
}

type ActivateResult struct {
	Release  string   `json:"release"`
	Previous string   `json:"previous"`
	Warnings []string `json:"warnings,omitempty"`
}

func (m *Manager) Activate(ctx context.Context, spec ActivateSpec) (*ActivateResult, error) {
	if !releaseRe.MatchString(spec.Release) {
		return nil, domains.Invalid("not a release name: " + spec.Release)
	}
	sp, _, err := m.site(spec.Domain)
	if err != nil {
		return nil, err
	}
	if err := m.busy(sp.Record.Domain); err != nil {
		return nil, err
	}
	var res DeployResult
	if err := m.helper(ctx, spec.Domain, Request{Op: "activate", Release: spec.Release}, 120, nil, &res); err != nil {
		return nil, err
	}
	out := &ActivateResult{Release: res.Release, Previous: res.Previous}
	if res.Previous != res.Release {
		out.Warnings = m.afterSwitch(sp.Record.Domain, func(string, ...any) {})
	}
	return out, nil
}

func (m *Manager) busy(domain string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id, ok := m.running[domain]; ok {
		return domains.Conflict("deploy " + id + " of " + domain + " is running: wait for it to finish")
	}
	return nil
}

// DisableSpec turns deploys off for a site.
type DisableSpec struct {
	Domain string `json:"domain"`
	DryRun bool   `json:"dry_run"`
}

// Disable makes the live release the site's real public_html again and
// removes the other releases, the key and the cache.
func (m *Manager) Disable(ctx context.Context, spec DisableSpec) (*DisableResult, error) {
	sp, _, err := m.site(spec.Domain)
	if err != nil {
		return nil, err
	}
	if err := m.busy(sp.Record.Domain); err != nil {
		return nil, err
	}
	var res DisableResult
	if err := m.helper(ctx, spec.Domain, Request{Op: "disable", DryRun: spec.DryRun}, 1800, nil, &res); err != nil {
		return nil, err
	}
	if !spec.DryRun {
		os.RemoveAll(m.runDir(sp.Record.Domain))
		if res.Release != "" {
			m.afterSwitch(sp.Record.Domain, func(string, ...any) {})
		}
	}
	return &res, nil
}

// Recover marks runs that were running when the agent stopped.
func (m *Manager) Recover() int {
	n := 0
	files, _ := filepath.Glob(filepath.Join(m.StateDir, "*", "*.json"))
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var r Run
		if json.Unmarshal(b, &r) != nil || r.State != "running" {
			continue
		}
		t := m.now().UTC()
		r.State, r.FinishedAt = "interrupted", &t
		r.Error = "the agent stopped while this deploy ran; the live site is unchanged unless the log says the new release went live"
		if m.save(&r) == nil {
			n++
		}
	}
	return n
}

// pruneRuns keeps the newest 50 runs of a site.
func (m *Manager) pruneRuns(domain string) {
	files, _ := filepath.Glob(filepath.Join(m.runDir(domain), "*.json"))
	if len(files) <= 50 {
		return
	}
	type f struct {
		p string
		t time.Time
	}
	var list []f
	for _, p := range files {
		if fi, err := os.Stat(p); err == nil {
			list = append(list, f{p, fi.ModTime()})
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].t.After(list[j].t) })
	for _, x := range list[50:] {
		os.Remove(x.p)
		os.Remove(strings.TrimSuffix(x.p, ".json") + ".log")
	}
}

// RemovalSteps forget a deleted site's run logs (its files go with the
// site's folder).
func (m *Manager) RemovalSteps(domain string) ([]mutate.Step, error) {
	if err := m.busy(domain); err != nil {
		return nil, err
	}
	dir := m.runDir(domain)
	if _, err := os.Stat(dir); err != nil {
		return nil, nil
	}
	return []mutate.Step{{
		Desc: "remove the deploy logs of " + domain,
		Do:   func() error { return os.RemoveAll(dir) },
	}}, nil
}

// capped stops writing after max bytes (the build keeps running).
type capped struct {
	w    io.Writer
	max  int64
	n    int64
	done bool
}

func (c *capped) Write(p []byte) (int, error) {
	if c.done {
		return len(p), nil
	}
	if c.n+int64(len(p)) > c.max {
		k := c.max - c.n
		c.w.Write(p[:k])
		c.w.Write([]byte("\n==> The log is too long; the rest is not kept\n"))
		c.done = true
		return len(p), nil
	}
	c.n += int64(len(p))
	return c.w.Write(p)
}
