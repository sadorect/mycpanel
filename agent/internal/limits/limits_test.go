package limits

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

type host struct {
	calls  []string
	fail   string
	active bool
}

func (h *host) run(_ context.Context, name string, args ...string) ([]byte, error) {
	c := name + " " + strings.Join(args, " ")
	h.calls = append(h.calls, c)
	if h.fail != "" && strings.HasPrefix(c, h.fail) {
		return []byte("boom"), errors.New("exit status 1")
	}
	if len(args) > 0 && args[0] == "is-active" {
		if h.active {
			return []byte("active\n"), nil
		}
		return []byte("inactive\n"), errors.New("exit status 3")
	}
	return nil, nil
}

func newManager(t *testing.T) (*Manager, *host) {
	d := t.TempDir()
	h := &host{}
	return &Manager{
		StateDir: filepath.Join(d, "state"), UnitDir: filepath.Join(d, "units"), CgroupRoot: filepath.Join(d, "cg"),
		HomeBase: filepath.Join(d, "home"), Run: h.run, QuotaNote: "quotas off",
		Accounts: func() ([]string, error) { return []string{"shop", "blog", "shop"}, nil },
		UID:      func(u string) (int, error) { return map[string]int{"shop": 1001, "blog": 1002}[u], nil },
	}, h
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSetWritesBothSlicesAndAppliesLive(t *testing.T) {
	m, h := newManager(t)
	h.active = true
	l := Limits{CPUPercent: 150, MemoryMB: 1000, Tasks: 200, DiskMB: 5000}
	res, err := m.Set(SetSpec{User: "shop", Custom: true, Limits: l, DryRun: true})
	if err != nil || len(h.calls) != 0 || !strings.Contains(strings.Join(res.Notes, ""), "NOT enforced") {
		t.Fatalf("dry run: %+v %v %v", res, err, h.calls)
	}
	if _, err := m.Set(SetSpec{User: "shop", Custom: true, Limits: l}); err != nil {
		t.Fatal(err)
	}
	slice := read(t, filepath.Join(m.UnitDir, "mycpanel-shop.slice"))
	session := read(t, filepath.Join(m.UnitDir, "user-1001.slice.d", "50-mycpanel.conf"))
	for _, want := range []string{"[Slice]", "CPUQuota=150%", "MemoryHigh=900M", "MemoryMax=1000M", "TasksMax=200"} {
		if !strings.Contains(slice, want) || !strings.Contains(session, want) {
			t.Errorf("missing %q:\n%s\n%s", want, slice, session)
		}
	}
	joined := strings.Join(h.calls, "\n")
	for _, want := range []string{"systemctl daemon-reload", "systemctl set-property --runtime -- mycpanel-shop.slice CPUQuota=150%", "systemctl set-property --runtime -- user-1001.slice"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing call %q:\n%s", want, joined)
		}
	}
	rep, _ := m.Report("shop")
	if len(rep.Accounts) != 1 || !rep.Accounts[0].Custom || rep.Accounts[0].Limits != l {
		t.Errorf("%+v", rep.Accounts)
	}

	// back to the defaults (unlimited)
	m.Set(SetSpec{User: "shop", Custom: false})
	if s := read(t, filepath.Join(m.UnitDir, "mycpanel-shop.slice")); !strings.Contains(s, "CPUQuota=\n") || !strings.Contains(s, "MemoryMax=infinity") {
		t.Errorf("reset: %s", s)
	}
	for _, bad := range []SetSpec{{User: "ghost", Custom: true}, {User: "shop", Custom: true, Limits: Limits{MemoryMB: 10}}, {User: "shop", Custom: true, Limits: Limits{CPUPercent: -1}}, {User: "../x"}} {
		if _, err := m.Set(bad); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

func TestDefaultsApplyToFollowersOnly(t *testing.T) {
	m, h := newManager(t)
	m.Set(SetSpec{User: "blog", Custom: true, Limits: Limits{CPUPercent: 50}})
	if _, err := m.SetDefaults(Limits{MemoryMB: 512}, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, filepath.Join(m.UnitDir, "mycpanel-shop.slice")), "MemoryMax=512M") {
		t.Error("follower not updated")
	}
	if !strings.Contains(read(t, filepath.Join(m.UnitDir, "mycpanel-blog.slice")), "CPUQuota=50%") {
		t.Error("custom account changed")
	}
	// a failure restores the defaults and the accounts done so far
	h.fail = "systemctl daemon-reload"
	if _, err := m.SetDefaults(Limits{MemoryMB: 256}, false); err == nil {
		t.Fatal("expected failure")
	}
	h.fail = ""
	if d, _ := m.Defaults(); d.MemoryMB != 512 {
		t.Errorf("defaults %+v", d)
	}
	if !strings.Contains(read(t, filepath.Join(m.UnitDir, "mycpanel-shop.slice")), "MemoryMax=512M") {
		t.Error("slice not restored")
	}
}

func TestQuotaIsSetAndRead(t *testing.T) {
	m, h := newManager(t)
	m.Quota = &Quota{Mount: "/home", Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		h.run(ctx, name, args...)
		if name == "repquota" {
			return []byte(repquotaOut), nil
		}
		return nil, nil
	}}
	m.Set(SetSpec{User: "shop", Custom: true, Limits: Limits{DiskMB: 1000}})
	if !strings.Contains(strings.Join(h.calls, "\n"), "setquota -u shop 972800 1024000 0 0 /home") {
		t.Errorf("%v", h.calls)
	}
	rep, _ := m.Report("")
	for _, a := range rep.Accounts {
		if a.User == "shop" && (a.Usage.DiskBytes != 1000000*1024 || a.Usage.Files != 312 || a.Usage.DiskSource != "quota") {
			t.Errorf("%+v", a.Usage)
		}
	}
}

// repquota 4.06 output (`repquota -u -p /home`).
const repquotaOut = `*** Report for user quotas on device /dev/sda2
Block grace time: 7days; Inode grace time: 7days
                        Block limits                File limits
User            used    soft    hard  grace    used  soft  hard  grace
----------------------------------------------------------------------
root      --      20       0       0      0       2     0     0      0
shop      +-  1000000  972800 1024000 604800     312     0     0      0
#1005     --       8       0       0      0       1     0     0      0
`

func TestParseRepquota(t *testing.T) {
	got := ParseRepquota(repquotaOut)
	if got["shop"].HardMB != 1000 || got["root"].Bytes != 20*1024 || got["1005"].Files != 1 || len(got) != 3 {
		t.Errorf("%+v", got)
	}
}

func TestDirUsageCountsHardLinksOnce(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(d+"/a", make([]byte, 100000), 0o644)
	os.Link(d+"/a", d+"/b")
	os.Symlink("/usr", d+"/c")
	du := DirUsage(d)
	if du.Bytes < 100000 || du.Bytes > 200000 || du.Files != 3 {
		t.Errorf("%+v", du)
	}
}

func TestScanAndCgroupUsage(t *testing.T) {
	m, _ := newManager(t)
	os.MkdirAll(filepath.Join(m.HomeBase, "shop"), 0o755)
	os.WriteFile(filepath.Join(m.HomeBase, "shop", "f"), make([]byte, 50000), 0o644)
	cg := filepath.Join(m.CgroupRoot, "mycpanel.slice", "mycpanel-shop.slice")
	sess := filepath.Join(m.CgroupRoot, "user.slice", "user-1001.slice")
	for _, d := range []string{cg, sess} {
		os.MkdirAll(d, 0o755)
		os.WriteFile(d+"/memory.current", []byte("1000\n"), 0o644)
		os.WriteFile(d+"/pids.current", []byte("3\n"), 0o644)
		os.WriteFile(d+"/cpu.stat", []byte("usage_usec 500\nuser_usec 400\n"), 0o644)
	}
	if err := m.Scan(); err != nil {
		t.Fatal(err)
	}
	rep, _ := m.Report("shop")
	u := rep.Accounts[0].Usage
	if u.DiskBytes < 50000 || u.DiskSource != "scan" || u.DiskMeasured == nil || u.MemoryBytes != 2000 || u.Tasks != 6 || u.CPUUsec != 1000 {
		t.Errorf("%+v", u)
	}
}

func TestEnsureAndForget(t *testing.T) {
	m, _ := newManager(t)
	m.SetDefaults(Limits{Tasks: 100}, false)
	os.Remove(filepath.Join(m.UnitDir, "mycpanel-blog.slice"))
	done, err := m.Ensure()
	if err != nil || len(done) != 1 || done[0] != "blog" {
		t.Fatalf("%v %v", done, err)
	}
	if again, _ := m.Ensure(); len(again) != 0 {
		t.Error("second run must do nothing")
	}
	m.Forget("blog")
	if _, err := os.Stat(filepath.Join(m.UnitDir, "mycpanel-blog.slice")); err == nil {
		t.Error("slice left")
	}
	if _, err := os.Stat(filepath.Join(m.UnitDir, "user-1002.slice.d")); err == nil {
		t.Error("session drop-in left")
	}
}

func TestMountOf(t *testing.T) {
	d := t.TempDir()
	mi := d + "/mountinfo"
	os.WriteFile(mi, []byte("22 1 8:2 / / rw - ext4 /dev/sda2 rw\n30 22 8:3 / /home rw - ext4 /dev/sda3 rw,usrquota\n31 22 8:4 / /home\\040x rw - ext4 /dev/sda4 rw\n"), 0o644)
	for path, want := range map[string]string{"/home/shop": "/home", "/homes": "/", "/home x/a": "/home x", "/": "/"} {
		if got, _ := MountOf(mi, path); got != want {
			t.Errorf("%s: %s, want %s", path, got, want)
		}
	}
	if _, err := MountOf("/proc/self/mountinfo", "/"); err != nil {
		t.Error(err)
	}
}

func TestDetectQuotaNotes(t *testing.T) {
	off := func(context.Context, string, ...string) ([]byte, error) {
		return []byte("user quota on / (/dev/sda2) is off\n"), errors.New("exit 1")
	}
	if q, note := DetectQuota(off, "/proc/self/mountinfo", "/"); q != nil || !strings.Contains(note, "usrquota") {
		t.Errorf("%v %s", q, note)
	}
	on := func(context.Context, string, ...string) ([]byte, error) {
		return []byte("user quota on / (/dev/sda2) is on\n"), nil
	}
	if q, _ := DetectQuota(on, "/proc/self/mountinfo", "/"); q == nil || q.Mount != "/" {
		t.Errorf("%v", q)
	}
	missing := func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("not found") }
	if _, note := DetectQuota(missing, "/proc/self/mountinfo", "/"); !strings.Contains(note, "apt install quota") {
		t.Error(note)
	}
}

// The generated slice units, checked by the real systemd-analyze.
func TestRealSystemdAcceptsTheSlices(t *testing.T) {
	if _, err := exec.LookPath("systemd-analyze"); err != nil {
		t.Skip("systemd-analyze not installed")
	}
	d := t.TempDir()
	for name, l := range map[string]Limits{"mycpanel-shop.slice": {CPUPercent: 150, MemoryMB: 1000, Tasks: 200}, "mycpanel-blog.slice": {}} {
		os.WriteFile(filepath.Join(d, name), []byte(renderSlice("shop", l, false)), 0o644)
		out, err := exec.Command("systemd-analyze", "verify", "--man=no", filepath.Join(d, name)).CombinedOutput()
		if err != nil || strings.Contains(string(out), name) {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
	}
	_ = domains.Slice
}
