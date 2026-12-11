package update

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

// fakeGitHub serves a release list and the releases' files.
type fakeGitHub struct {
	srv   *httptest.Server
	key   ed25519.PrivateKey
	mu    sync.Mutex
	rels  []ghRelease
	files map[string][]byte // path -> body
}

func newFakeGitHub(t *testing.T) (*fakeGitHub, ed25519.PublicKey) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	g := &fakeGitHub{key: priv, files: map[string][]byte{}}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if r.URL.Path == "/repos/o/r/releases" {
			_ = json.NewEncoder(w).Encode(g.rels)
			return
		}
		b, ok := g.files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(g.srv.Close)
	return g, pub
}

// publish adds a signed release; tamper changes a file after signing.
func (g *fakeGitHub) publish(version string, prerelease bool, tamper func(files map[string][]byte, sig *[]byte)) {
	files := map[string]string{
		"install.sh":                          "#!/bin/bash\necho installing " + version + "\n",
		"mycpanel-agent-linux-amd64":          "agent " + version,
		"mycpanel-web-" + version + ".tar.gz": "panel " + version,
	}
	bs := map[string][]byte{}
	var sums strings.Builder
	for _, n := range []string{"install.sh", "mycpanel-agent-linux-amd64", "mycpanel-web-" + version + ".tar.gz"} {
		bs[n] = []byte(files[n])
		h := sha256.Sum256(bs[n])
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(h[:]), n)
	}
	bs["SHA256SUMS"] = []byte(sums.String())
	sig := ed25519.Sign(g.key, bs["SHA256SUMS"])
	if tamper != nil {
		tamper(bs, &sig)
	}
	bs["SHA256SUMS.sig"] = sig
	g.mu.Lock()
	defer g.mu.Unlock()
	rel := ghRelease{Tag: "v" + version, Prerelease: prerelease, Published: time.Now(), Body: "notes for " + version, HTML: g.srv.URL + "/rel/" + version}
	for n, b := range bs {
		p := "/dl/v" + version + "/" + n
		g.files[p] = b
		rel.Assets = append(rel.Assets, struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		}{n, g.srv.URL + p})
	}
	g.rels = append(g.rels, rel)
}

type rig struct {
	m      *Manager
	gh     *fakeGitHub
	mu     sync.Mutex
	calls  []string
	active bool
	now    time.Time
}

func newRig(t *testing.T) *rig {
	gh, pub := newFakeGitHub(t)
	r := &rig{gh: gh, now: time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)}
	r.m = &Manager{StateDir: t.TempDir(), API: gh.srv.URL + "/repos/o/r", PubKey: pub, Current: "0.22.0", Arch: "amd64",
		Now: func() time.Time { return r.now },
		Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.calls = append(r.calls, name+" "+strings.Join(args, " "))
			if name == "systemctl" {
				if r.active {
					return []byte("active\n"), nil
				}
				return []byte("inactive\n"), fmt.Errorf("exit status 3")
			}
			if name == "systemd-run" {
				r.active = true
			}
			return nil, nil
		}}
	return r
}

func TestCompare(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"0.23.0", "0.22.0", 1}, {"0.22.0", "0.22.0", 0}, {"0.22.10", "0.22.9", 1}, {"1.0.0", "0.99.99", 1},
		{"0.23.0-beta.1", "0.23.0", -1}, {"0.23.0-beta.2", "0.23.0-beta.10", -1}, {"0.23.0-beta.1", "0.22.0", 1},
		{"0.23.0-alpha", "0.23.0-beta", -1}, {"0.23.0-beta", "0.23.0-beta.1", -1},
	} {
		if got, ok := Compare(c.a, c.b); !ok || got != c.want {
			t.Errorf("Compare(%s, %s) = %d, %v; want %d", c.a, c.b, got, ok, c.want)
		}
	}
	if _, ok := Compare("latest", "0.1.0"); ok {
		t.Error("a non-version compared")
	}
}

func TestCheckFollowsTheChannel(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.gh.publish("0.21.0", false, nil)
	st, err := r.m.Check(ctx)
	if err != nil || st.Available || st.Latest.Version != "0.21.0" {
		t.Fatalf("older release: %+v %v", st, err)
	}
	r.gh.publish("0.23.0", false, nil)
	r.gh.publish("0.24.0-beta.1", true, nil)
	st, _ = r.m.Check(ctx)
	if !st.Available || st.Latest.Version != "0.23.0" || st.Latest.Notes != "notes for 0.23.0" || st.Settings.Channel != "stable" {
		t.Fatalf("stable: %+v", st)
	}
	if _, err := r.m.SetSettings(Settings{Channel: "nightly"}); domains.KindOf(err) != domains.KindInvalid {
		t.Fatalf("bad channel: %v", err)
	}
	if _, err := r.m.SetSettings(Settings{Channel: "beta", Auto: true}); err != nil {
		t.Fatal(err)
	}
	if st := r.m.Status(ctx); st.Latest != nil {
		t.Fatal("the other channel's check was kept")
	}
	st, _ = r.m.Check(ctx)
	if st.Latest.Version != "0.24.0-beta.1" || !st.Settings.Auto {
		t.Fatalf("beta: %+v", st)
	}
	// offline: the error is reported, not fatal
	r.gh.srv.Close()
	st, err = r.m.Check(ctx)
	if err != nil || st.CheckError == "" || st.Latest != nil {
		t.Fatalf("offline: %+v %v", st, err)
	}
}

func TestApplyChecksAndStartsTheInstaller(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.gh.publish("0.23.0", false, nil)
	run, err := r.m.Apply(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if run.State != "started" || run.From != "0.22.0" || run.To != "0.23.0" {
		t.Fatalf("run: %+v", run)
	}
	dir := filepath.Join(r.m.StateDir, "update", "0.23.0")
	for _, f := range []string{"install.sh", "mycpanel-agent-linux-amd64", "mycpanel-web-0.23.0.tar.gz", "SHA256SUMS", "SHA256SUMS.sig", "release-pubkey.pem"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s not downloaded", f)
		}
	}
	pem, _ := os.ReadFile(filepath.Join(dir, "release-pubkey.pem"))
	if k, err := ParsePublicKey(pem); err != nil || !k.Equal(r.m.PubKey) {
		t.Fatalf("written key: %v", err)
	}
	last := r.calls[len(r.calls)-1]
	for _, want := range []string{"systemd-run --unit=mycpanel-update", "--collect", "MYCPANEL_UPDATE_STATE=" + r.m.RunPath(), dir + "/install.sh --update --yes --from-dir " + dir + " --pubkey " + dir + "/release-pubkey.pem"} {
		if !strings.Contains(last, want) {
			t.Errorf("installer command %q lacks %q", last, want)
		}
	}
	// while it runs: no second update
	if _, err := r.m.Apply(ctx, ""); domains.KindOf(err) != domains.KindConflict {
		t.Fatalf("second update: %v", err)
	}
	// the installer reports its progress
	if err := os.WriteFile(r.m.RunPath(), []byte("state=done\nfrom=0.22.0\nto=0.23.0\nstarted=2026-12-11T12:00:00Z\nfinished=2026-12-11T12:03:00Z\nmessage=mycpanel 0.23.0 is running\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st := r.m.Status(ctx)
	if st.Last.State != "done" || st.Last.Finished == nil || st.Last.Message != "mycpanel 0.23.0 is running" {
		t.Fatalf("last: %+v", st.Last)
	}
}

func TestApplyRefusesBadReleases(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.gh.publish("0.22.0", false, nil)
	if _, err := r.m.Apply(ctx, "0.22.0"); domains.KindOf(err) != domains.KindInvalid {
		t.Fatalf("same version: %v", err)
	}
	if _, err := r.m.Apply(ctx, "9.9.9"); domains.KindOf(err) != domains.KindNotFound {
		t.Fatalf("missing version: %v", err)
	}
	r.gh.publish("0.23.0", false, func(f map[string][]byte, sig *[]byte) { f["SHA256SUMS"] = append(f["SHA256SUMS"], '\n') })
	if _, err := r.m.Apply(ctx, "0.23.0"); err == nil || !strings.Contains(err.Error(), "not signed by the release key") {
		t.Fatalf("bad signature: %v", err)
	}
	r.gh.publish("0.23.1", false, func(f map[string][]byte, sig *[]byte) {
		f["mycpanel-agent-linux-amd64"] = []byte("evil agent")
	})
	if _, err := r.m.Apply(ctx, "0.23.1"); err == nil || !strings.Contains(err.Error(), "mycpanel-agent-linux-amd64 does not match its checksum") {
		t.Fatalf("bad file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.m.StateDir, "update", "0.23.1")); !os.IsNotExist(err) {
		t.Fatal("a refused download was kept")
	}
	for _, c := range r.calls {
		if strings.HasPrefix(c, "systemd-run") {
			t.Fatalf("the installer ran: %s", c)
		}
	}
	// an agent without a release key does nothing
	r.m.PubKey = nil
	if _, err := r.m.Apply(ctx, ""); err == nil || !strings.Contains(err.Error(), "no release key") {
		t.Fatalf("no key: %v", err)
	}
}

func TestADeadInstallerIsReportedAsFailed(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.gh.publish("0.23.0", false, nil)
	if _, err := r.m.Apply(ctx, ""); err != nil {
		t.Fatal(err)
	}
	r.active = false
	if st := r.m.Status(ctx); st.Last.State != "started" {
		t.Fatalf("just started: %+v", st.Last)
	}
	r.now = r.now.Add(2 * time.Minute)
	st := r.m.Status(ctx)
	if st.Last.State != "failed" || !strings.Contains(st.Last.Message, "install.log") {
		t.Fatalf("dead installer: %+v", st.Last)
	}
	// and a new update may start
	if _, err := r.m.Apply(ctx, ""); err != nil {
		t.Fatal(err)
	}
}

func TestAutomaticUpdates(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	var logs []string
	logf := func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	r.gh.publish("0.23.0", false, nil)
	r.m.Tick(ctx, logf)
	if len(r.calls) != 0 && strings.Contains(strings.Join(r.calls, ";"), "systemd-run") {
		t.Fatal("updated with automatic updates off")
	}
	if !r.m.Status(ctx).Available {
		t.Fatal("the check was not saved")
	}
	if _, err := r.m.SetSettings(Settings{Channel: "stable", Auto: true}); err != nil {
		t.Fatal(err)
	}
	r.m.Tick(ctx, logf)
	if !strings.Contains(strings.Join(r.calls, ";"), "systemd-run") || !strings.Contains(strings.Join(logs, ";"), "automatic update to 0.23.0 started") {
		t.Fatalf("auto update did not start: %v %v", r.calls, logs)
	}
	// it failed and rolled back: not retried by itself
	_ = os.WriteFile(r.m.RunPath(), []byte("state=rolled-back\nfrom=0.22.0\nto=0.23.0\nstarted=2026-12-11T12:00:00Z\nmessage=the panel did not answer\n"), 0o600)
	r.active = false
	r.calls = nil
	r.m.Tick(ctx, logf)
	if strings.Contains(strings.Join(r.calls, ";"), "systemd-run") || !strings.Contains(logs[len(logs)-1], "failed before") {
		t.Fatalf("retried a failed version: %v %v", r.calls, logs)
	}
	// a newer release is tried
	r.gh.publish("0.23.1", false, nil)
	r.m.Tick(ctx, logf)
	if !strings.Contains(logs[len(logs)-1], "automatic update to 0.23.1 started") {
		t.Fatalf("newer release: %v", logs)
	}
}
