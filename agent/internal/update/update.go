// Package update keeps the agent and the panel up to date from signed
// releases. The agent finds releases (GitHub's API), downloads one, checks
// that the release key signed its checksums and that every file matches,
// then starts the release's own installer in upgrade mode (install.sh
// --update) as a transient systemd unit, outside the agent's sandbox and
// independent of it: the installer backs up, switches the panel and the
// agent, migrates, checks health and rolls everything back on failure. It
// reports its progress in a small state file that Status reads.
package update

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
)

// Unit is the transient unit the installer runs in.
const Unit = "mycpanel-update"

// MaxFile caps each downloaded file.
const MaxFile = 512 << 20

// Settings are the administrator's choices.
type Settings struct {
	Auto    bool   `json:"auto"`
	Channel string `json:"channel"` // stable | beta
}

// Release is one published version.
type Release struct {
	Version    string            `json:"version"`
	Prerelease bool              `json:"prerelease"`
	Published  time.Time         `json:"published"`
	Notes      string            `json:"notes,omitempty"`
	URL        string            `json:"url,omitempty"`
	Assets     map[string]string `json:"-"`
}

// Run is the last update, as the installer reports it.
type Run struct {
	State    string     `json:"state"` // started, running, done, failed, rolled-back
	From     string     `json:"from"`
	To       string     `json:"to"`
	Started  time.Time  `json:"started"`
	Finished *time.Time `json:"finished,omitempty"`
	Message  string     `json:"message,omitempty"`
}

// Running is whether the update has not finished.
func (r *Run) Running() bool { return r != nil && (r.State == "started" || r.State == "running") }

// Status is what the panel shows.
type Status struct {
	Current    string     `json:"current"`
	Latest     *Release   `json:"latest,omitempty"`
	Available  bool       `json:"available"`
	Settings   Settings   `json:"settings"`
	CheckedAt  *time.Time `json:"checked_at,omitempty"`
	CheckError string     `json:"check_error,omitempty"`
	Last       *Run       `json:"last,omitempty"`
	Log        string     `json:"log"`
}

type checkCache struct {
	CheckedAt time.Time `json:"checked_at"`
	Latest    *Release  `json:"latest,omitempty"`
	Error     string    `json:"error,omitempty"`
}

// Manager finds and applies updates.
type Manager struct {
	StateDir string            // settings, the last check, downloads, the installer's state file
	API      string            // https://api.github.com/repos/OWNER/REPO
	PubKey   ed25519.PublicKey // the release key, built into the agent
	Current  string            // this agent's version
	Arch     string            // amd64, arm64
	HTTP     *http.Client
	Run      execx.Runner // systemd-run, systemctl
	Now      func() time.Time
	// StartGrace: a run whose unit is gone this long after it started has died.
	StartGrace time.Duration

	mu sync.Mutex
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) settingsPath() string { return filepath.Join(m.StateDir, "update.json") }
func (m *Manager) checkPath() string    { return filepath.Join(m.StateDir, "update-check.json") }

// RunPath is the state file the installer writes (key=value lines).
func (m *Manager) RunPath() string { return filepath.Join(m.StateDir, "update-run") }

// ParsePublicKey reads a PEM (SPKI) Ed25519 public key.
func ParsePublicKey(b []byte) (ed25519.PublicKey, error) {
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, errors.New("no PEM public key")
	}
	k, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	pk, ok := k.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("the release key is not an Ed25519 key")
	}
	return pk, nil
}

func (m *Manager) pubPEM() ([]byte, error) {
	der, err := x509.MarshalPKIXPublicKey(m.PubKey)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
}

// ---- versions ---------------------------------------------------------

var versionRe = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?$`)

// Compare orders semantic versions (a pre-release sorts before its release).
// ok is false when either is not a version.
func Compare(a, b string) (int, bool) {
	ma, mb := versionRe.FindStringSubmatch(a), versionRe.FindStringSubmatch(b)
	if ma == nil || mb == nil {
		return 0, false
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(ma[i])
		y, _ := strconv.Atoi(mb[i])
		if x != y {
			return cmpInt(x, y), true
		}
	}
	switch {
	case ma[4] == mb[4]:
		return 0, true
	case ma[4] == "":
		return 1, true
	case mb[4] == "":
		return -1, true
	}
	pa, pb := strings.Split(ma[4], "."), strings.Split(mb[4], ".")
	for i := 0; i < len(pa) && i < len(pb); i++ {
		if pa[i] == pb[i] {
			continue
		}
		x, ex := strconv.Atoi(pa[i])
		y, ey := strconv.Atoi(pb[i])
		switch {
		case ex == nil && ey == nil:
			return cmpInt(x, y), true
		case ex == nil:
			return -1, true
		case ey == nil:
			return 1, true
		}
		return strings.Compare(pa[i], pb[i]), true
	}
	return cmpInt(len(pa), len(pb)), true
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// ---- settings ---------------------------------------------------------

// Settings returns the saved choices (stable, manual by default).
func (m *Manager) Settings() Settings {
	s := Settings{Channel: "stable"}
	if b, err := os.ReadFile(m.settingsPath()); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	if s.Channel != "beta" {
		s.Channel = "stable"
	}
	return s
}

// SetSettings saves the choices.
func (m *Manager) SetSettings(s Settings) (*Settings, error) {
	if s.Channel != "stable" && s.Channel != "beta" {
		return nil, domains.Invalid("channel must be stable or beta")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := writeJSON(m.settingsPath(), s); err != nil {
		return nil, err
	}
	// another channel may have another latest release
	_ = os.Remove(m.checkPath())
	return &s, nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ---- releases ---------------------------------------------------------

type ghRelease struct {
	Tag        string    `json:"tag_name"`
	Draft      bool      `json:"draft"`
	Prerelease bool      `json:"prerelease"`
	Published  time.Time `json:"published_at"`
	Body       string    `json:"body"`
	HTML       string    `json:"html_url"`
	Assets     []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

func (m *Manager) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "mycpanel-agent/"+m.Current)
	req.Header.Set("Accept", "application/vnd.github+json, application/octet-stream")
	c := m.HTTP
	if c == nil {
		c = &http.Client{Timeout: 10 * time.Minute}
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", url, limit)
	}
	return b, nil
}

// Releases lists the published releases of the channel, newest first.
func (m *Manager) Releases(ctx context.Context, channel string) ([]Release, error) {
	b, err := m.get(ctx, strings.TrimRight(m.API, "/")+"/releases?per_page=30", 8<<20)
	if err != nil {
		return nil, fmt.Errorf("listing releases: %w", err)
	}
	var gh []ghRelease
	if err := json.Unmarshal(b, &gh); err != nil {
		return nil, fmt.Errorf("listing releases: %w", err)
	}
	var out []Release
	for _, g := range gh {
		v := strings.TrimPrefix(g.Tag, "v")
		if g.Draft || !versionRe.MatchString(v) {
			continue
		}
		pre := g.Prerelease || strings.Contains(v, "-")
		if pre && channel != "beta" {
			continue
		}
		r := Release{Version: v, Prerelease: pre, Published: g.Published, Notes: trim(g.Body, 4000), URL: g.HTML, Assets: map[string]string{}}
		for _, a := range g.Assets {
			r.Assets[a.Name] = a.URL
		}
		out = append(out, r)
	}
	// newest version first
	for i := 1; i < len(out); i++ {
		for j := i; j > 0; j-- {
			if c, _ := Compare(out[j].Version, out[j-1].Version); c <= 0 {
				break
			}
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, nil
}

func trim(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// Check looks for a newer release and remembers the answer.
func (m *Manager) Check(ctx context.Context) (*Status, error) {
	rels, err := m.Releases(ctx, m.Settings().Channel)
	c := checkCache{CheckedAt: m.now()}
	if err != nil {
		c.Error = err.Error()
	} else if len(rels) > 0 {
		c.Latest = &rels[0]
	}
	m.mu.Lock()
	werr := writeJSON(m.checkPath(), c)
	m.mu.Unlock()
	if werr != nil {
		return nil, werr
	}
	return m.Status(ctx), nil
}

// ---- status -----------------------------------------------------------

// ReadRun parses the installer's state file.
func ReadRun(path string) *Run {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	r := &Run{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), "=")
		if !ok {
			continue
		}
		switch k {
		case "state":
			r.State = v
		case "from":
			r.From = v
		case "to":
			r.To = v
		case "message":
			r.Message = v
		case "started":
			r.Started, _ = time.Parse(time.RFC3339, v)
		case "finished":
			if t, err := time.Parse(time.RFC3339, v); err == nil {
				r.Finished = &t
			}
		}
	}
	if r.State == "" {
		return nil
	}
	return r
}

func writeRun(path string, r Run) error {
	var b strings.Builder
	line := func(k, v string) { fmt.Fprintf(&b, "%s=%s\n", k, strings.ReplaceAll(v, "\n", " ")) }
	line("state", r.State)
	line("from", r.From)
	line("to", r.To)
	line("started", r.Started.UTC().Format(time.RFC3339))
	if r.Finished != nil {
		line("finished", r.Finished.UTC().Format(time.RFC3339))
	}
	line("message", r.Message)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// unitActive asks systemd whether the installer is still running.
func (m *Manager) unitActive(ctx context.Context) bool {
	out, _ := m.Run(ctx, "systemctl", "is-active", Unit)
	s := strings.TrimSpace(string(out))
	return s == "active" || s == "activating"
}

// last is the last run; one whose installer has gone without saying how it
// ended is reported as failed.
func (m *Manager) last(ctx context.Context) *Run {
	r := ReadRun(m.RunPath())
	grace := m.StartGrace
	if grace == 0 {
		grace = time.Minute
	}
	if r.Running() && m.now().Sub(r.Started) > grace && !m.unitActive(ctx) {
		r.State = "failed"
		r.Message = "the installer stopped without finishing: see /var/log/mycpanel/install.log"
	}
	return r
}

// Status is the current state, from the last check (it does not go online).
func (m *Manager) Status(ctx context.Context) *Status {
	s := &Status{Current: m.Current, Settings: m.Settings(), Log: "/var/log/mycpanel/install.log"}
	var c checkCache
	if b, err := os.ReadFile(m.checkPath()); err == nil && json.Unmarshal(b, &c) == nil {
		s.CheckedAt, s.CheckError, s.Latest = &c.CheckedAt, c.Error, c.Latest
		if c.Latest != nil {
			if cmp, ok := Compare(c.Latest.Version, m.Current); ok && cmp > 0 {
				s.Available = true
			}
		}
	}
	s.Last = m.last(ctx)
	return s
}

// ---- applying ---------------------------------------------------------

// Apply downloads and checks VERSION (the channel's latest when empty) and
// starts the installer. It returns once the installer runs; Status follows it.
func (m *Manager) Apply(ctx context.Context, version string) (*Run, error) {
	if len(m.PubKey) != ed25519.PublicKeySize {
		return nil, domains.Invalid("this agent has no release key: it cannot check releases")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.last(ctx); r.Running() {
		return nil, domains.Conflict(fmt.Sprintf("an update to %s is already running", r.To))
	}
	rels, err := m.Releases(ctx, "beta") // an explicit version may be a pre-release
	if err != nil {
		return nil, err
	}
	var rel *Release
	for i := range rels {
		if version == "" && (m.Settings().Channel == "beta" || !rels[i].Prerelease) {
			rel = &rels[i]
			break
		}
		if rels[i].Version == version {
			rel = &rels[i]
			break
		}
	}
	if rel == nil {
		if version == "" {
			return nil, domains.NotFound("no release found")
		}
		return nil, domains.NotFound("no release " + version)
	}
	if c, ok := Compare(rel.Version, m.Current); !ok || c <= 0 {
		return nil, domains.Invalid(fmt.Sprintf("%s is not newer than the installed %s", rel.Version, m.Current))
	}
	dir := filepath.Join(m.StateDir, "update", rel.Version)
	if err := m.download(ctx, rel, dir); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	run := Run{State: "started", From: m.Current, To: rel.Version, Started: m.now()}
	if err := writeRun(m.RunPath(), run); err != nil {
		return nil, err
	}
	_, err = m.Run(ctx, "systemd-run", "--unit="+Unit, "--description=mycpanel update to "+rel.Version, "--collect",
		"--setenv=MYCPANEL_UPDATE_STATE="+m.RunPath(),
		"/bin/bash", filepath.Join(dir, "install.sh"), "--update", "--yes",
		"--from-dir", dir, "--pubkey", filepath.Join(dir, "release-pubkey.pem"))
	if err != nil {
		fin := m.now()
		run.State, run.Finished, run.Message = "failed", &fin, "starting the installer failed: "+err.Error()
		_ = writeRun(m.RunPath(), run)
		return nil, fmt.Errorf("starting the installer: %w", err)
	}
	// keep only this download
	if ents, err := os.ReadDir(filepath.Dir(dir)); err == nil {
		for _, e := range ents {
			if e.Name() != rel.Version {
				_ = os.RemoveAll(filepath.Join(filepath.Dir(dir), e.Name()))
			}
		}
	}
	return &run, nil
}

// download fetches the release's files into dir and checks them: the
// release key must have signed SHA256SUMS, and each file must match it.
func (m *Manager) download(ctx context.Context, rel *Release, dir string) error {
	asset := func(name string) ([]byte, error) {
		u, ok := rel.Assets[name]
		if !ok {
			return nil, fmt.Errorf("release %s has no %s", rel.Version, name)
		}
		return m.get(ctx, u, MaxFile)
	}
	sums, err := asset("SHA256SUMS")
	if err != nil {
		return err
	}
	sig, err := asset("SHA256SUMS.sig")
	if err != nil {
		return err
	}
	if !ed25519.Verify(m.PubKey, sums, sig) {
		return domains.Invalid(fmt.Sprintf("release %s is not signed by the release key: refusing it", rel.Version))
	}
	want := map[string]string{}
	for _, l := range strings.Split(string(sums), "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			want[strings.TrimPrefix(f[1], "*")] = f[0]
		}
	}
	files := []string{"install.sh", "mycpanel-agent-linux-" + m.Arch, "mycpanel-web-" + rel.Version + ".tar.gz"}
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, name := range files {
		sum, ok := want[name]
		if !ok {
			return fmt.Errorf("release %s: SHA256SUMS does not list %s", rel.Version, name)
		}
		b, err := asset(name)
		if err != nil {
			return err
		}
		h := sha256.Sum256(b)
		if hex.EncodeToString(h[:]) != sum {
			return domains.Invalid(fmt.Sprintf("release %s: %s does not match its checksum", rel.Version, name))
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), sums, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS.sig"), sig, 0o600); err != nil {
		return err
	}
	pub, err := m.pubPEM()
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "release-pubkey.pem"), pub, 0o600)
}

// ---- automatic updates ------------------------------------------------

// RunDaily checks for releases after first and then every interval, and
// installs the newest when automatic updates are on. A version whose update
// failed is not retried automatically.
func (m *Manager) RunDaily(ctx context.Context, first, every time.Duration, logf func(string, ...any)) {
	t := time.NewTimer(first)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m.Tick(ctx, logf)
		t.Reset(every)
	}
}

// Tick is one round of RunDaily.
func (m *Manager) Tick(ctx context.Context, logf func(string, ...any)) {
	st, err := m.Check(ctx)
	if err != nil {
		logf("update check: %v", err)
		return
	}
	if st.CheckError != "" {
		logf("update check: %s", st.CheckError)
		return
	}
	if !st.Available || !st.Settings.Auto || st.Last.Running() {
		return
	}
	if st.Last != nil && st.Last.To == st.Latest.Version && st.Last.State != "done" {
		logf("automatic update: %s failed before (%s); install it from the panel", st.Latest.Version, st.Last.Message)
		return
	}
	if _, err := m.Apply(ctx, st.Latest.Version); err != nil {
		logf("automatic update to %s: %v", st.Latest.Version, err)
		return
	}
	logf("automatic update to %s started", st.Latest.Version)
}
