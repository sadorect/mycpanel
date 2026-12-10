// Package limits caps what each hosting account may use. CPU, memory and
// process count are enforced by systemd on the account's slice
// (mycpanel-USER.slice: its PHP-FPM master and cron jobs) and, with the
// same values, on its login slice (user-UID.slice: SSH/SFTP sessions).
// Disk space is a user quota when the filesystem holding the homes has
// quotas on; usage is read from the quota system, or measured by a
// periodic scan of the homes when quotas are off.
package limits

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
)

const marker = "# managed-by: mycpanel"

// Limits of one account; 0 means no limit.
type Limits struct {
	// CPUPercent: 100 is one full core, 200 two.
	CPUPercent int `json:"cpu_percent"`
	MemoryMB   int `json:"memory_mb"`
	Tasks      int `json:"tasks"`
	DiskMB     int `json:"disk_mb"`
}

func (l Limits) Validate() error {
	switch {
	case l.CPUPercent < 0 || l.CPUPercent > 6400:
		return domains.Invalid("CPU must be 0 (no limit) to 6400% (64 cores)")
	case l.MemoryMB != 0 && (l.MemoryMB < 64 || l.MemoryMB > 1<<20):
		return domains.Invalid("memory must be 0 (no limit) or 64 MB to 1 TB")
	case l.Tasks != 0 && (l.Tasks < 16 || l.Tasks > 1<<20):
		return domains.Invalid("processes must be 0 (no limit) or 16 to 1048576")
	case l.DiskMB < 0 || l.DiskMB > 1<<30:
		return domains.Invalid("disk must be 0 (no limit) to 1 PB")
	}
	return nil
}

// Usage of one account.
type Usage struct {
	DiskBytes int64 `json:"disk_bytes"`
	Files     int64 `json:"files"`
	// DiskSource is "quota" or "scan"; DiskMeasured when the scan ran.
	DiskSource   string     `json:"disk_source"`
	DiskMeasured *time.Time `json:"disk_measured,omitempty"`
	MemoryBytes  int64      `json:"memory_bytes"`
	CPUUsec      int64      `json:"cpu_usec"` // total CPU time since the slices started
	Tasks        int64      `json:"tasks"`
}

type Account struct {
	User string `json:"user"`
	// Custom is false when the account follows the defaults.
	Custom bool   `json:"custom"`
	Limits Limits `json:"limits"`
	Usage  Usage  `json:"usage"`
}

type record struct {
	Custom bool   `json:"custom"`
	Limits Limits `json:"limits"`
}

type Manager struct {
	StateDir   string // /var/lib/mycpanel/limits
	UnitDir    string // /etc/systemd/system
	CgroupRoot string // /sys/fs/cgroup
	HomeBase   string
	Run        execx.Runner
	Quota      *Quota // nil when quotas are off
	QuotaNote  string // why, when Quota is nil
	Accounts   func() ([]string, error)
	// UID resolves an account's uid (for its login slice).
	UID func(user string) (int, error)

	mu   sync.Mutex
	scan struct {
		sync.Mutex
		at   time.Time
		use  map[string]DiskUse
		busy bool
	}
}

// SystemUID looks the account up in the system user database.
func SystemUID(name string) (int, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(u.Uid)
}

func (m *Manager) path(name string) string { return filepath.Join(m.StateDir, name+".json") }

func (m *Manager) readJSON(name string, v any) (bool, error) {
	b, err := os.ReadFile(m.path(name))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(b, v)
}

func (m *Manager) writeJSON(name string, v any) error {
	if err := os.MkdirAll(m.StateDir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(v, "", "  ")
	tmp := m.path(name) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.path(name))
}

// Defaults are the limits of accounts without custom ones.
func (m *Manager) Defaults() (Limits, error) {
	var d Limits
	_, err := m.readJSON("_defaults", &d)
	return d, err
}

func (m *Manager) effective(user string) (record, error) {
	var r record
	ok, err := m.readJSON("user-"+user, &r)
	if err != nil {
		return r, err
	}
	if !ok || !r.Custom {
		d, err := m.Defaults()
		return record{Limits: d}, err
	}
	return r, nil
}

func (m *Manager) known(user string) error {
	if err := domains.ValidateUser(user); err != nil {
		return err
	}
	accs, err := m.Accounts()
	if err != nil {
		return err
	}
	for _, a := range accs {
		if a == user {
			return nil
		}
	}
	return domains.NotFound("no mycpanel site belongs to the account " + user)
}

// SetSpec sets one account's limits; Custom false returns it to the defaults.
type SetSpec struct {
	User   string `json:"user"`
	Custom bool   `json:"custom"`
	Limits Limits `json:"limits"`
	DryRun bool   `json:"dry_run"`
}

type Result struct {
	Status string   `json:"status"`
	Steps  []string `json:"steps"`
	Notes  []string `json:"notes,omitempty"`
}

func (m *Manager) Set(spec SetSpec) (*Result, error) {
	if err := m.known(spec.User); err != nil {
		return nil, err
	}
	if err := spec.Limits.Validate(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := record{Custom: spec.Custom, Limits: spec.Limits}
	if !spec.Custom {
		d, err := m.Defaults()
		if err != nil {
			return nil, err
		}
		rec.Limits = d
	}
	res := &Result{Status: "planned", Steps: m.describe(spec.User, rec.Limits)}
	res.Notes = m.notes(rec.Limits)
	if spec.DryRun {
		return res, nil
	}
	if err := m.apply(spec.User, rec.Limits); err != nil {
		return nil, err
	}
	if err := m.writeJSON("user-"+spec.User, rec); err != nil {
		return nil, err
	}
	res.Status = "updated"
	return res, nil
}

// SetDefaults changes the defaults and applies them to every account that
// follows them.
func (m *Manager) SetDefaults(l Limits, dryRun bool) (*Result, error) {
	if err := l.Validate(); err != nil {
		return nil, err
	}
	accs, err := m.Accounts()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	res := &Result{Status: "planned", Steps: []string{"save the default limits: " + Describe(l)}, Notes: m.notes(l)}
	var follow []string
	for _, a := range uniq(accs) {
		var r record
		if _, err := m.readJSON("user-"+a, &r); err != nil {
			return nil, err
		}
		if !r.Custom {
			follow = append(follow, a)
			res.Steps = append(res.Steps, m.describe(a, l)...)
		}
	}
	if dryRun {
		return res, nil
	}
	old, _ := m.Defaults()
	if err := m.writeJSON("_defaults", l); err != nil {
		return nil, err
	}
	for i, a := range follow {
		if err := m.apply(a, l); err != nil {
			// put the accounts done so far back
			for _, b := range follow[:i] {
				m.apply(b, old)
			}
			m.writeJSON("_defaults", old)
			return nil, err
		}
	}
	res.Status = "updated"
	return res, nil
}

func uniq(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// Describe is a one-line summary of l.
func Describe(l Limits) string {
	part := func(v int, unit, none string) string {
		if v == 0 {
			return none
		}
		return strconv.Itoa(v) + unit
	}
	return strings.Join([]string{
		"CPU " + part(l.CPUPercent, "%", "unlimited"),
		"memory " + part(l.MemoryMB, " MB", "unlimited"),
		"processes " + part(l.Tasks, "", "unlimited"),
		"disk " + part(l.DiskMB, " MB", "unlimited"),
	}, ", ")
}

func (m *Manager) describe(user string, l Limits) []string {
	steps := []string{
		"write " + m.sliceFile(user) + " (" + Describe(l) + ") for its PHP and cron jobs",
		"write the same limits for " + user + "'s SSH/SFTP sessions (user-UID.slice)",
		"apply them to the running slices",
	}
	if m.Quota != nil {
		steps = append(steps, "set "+user+"'s disk quota on "+m.Quota.Mount)
	}
	return steps
}

func (m *Manager) notes(l Limits) []string {
	if l.DiskMB > 0 && m.Quota == nil {
		return []string{"disk limit NOT enforced: " + m.QuotaNote}
	}
	return nil
}

func (m *Manager) sliceFile(user string) string {
	return filepath.Join(m.UnitDir, domains.Slice(user))
}
func (m *Manager) sessionDropIn(uid int) string {
	return filepath.Join(m.UnitDir, fmt.Sprintf("user-%d.slice.d", uid), "50-mycpanel.conf")
}

// properties are the slice settings for l (empty values reset a limit).
func properties(l Limits) []string {
	cpu, mem, high, tasks := "", "infinity", "infinity", "infinity"
	if l.CPUPercent > 0 {
		cpu = strconv.Itoa(l.CPUPercent) + "%"
	}
	if l.MemoryMB > 0 {
		mem = strconv.Itoa(l.MemoryMB) + "M"
		// reclaim and throttle before the hard limit kills anything
		high = strconv.Itoa(l.MemoryMB*9/10) + "M"
	}
	if l.Tasks > 0 {
		tasks = strconv.Itoa(l.Tasks)
	}
	return []string{"CPUQuota=" + cpu, "MemoryHigh=" + high, "MemoryMax=" + mem, "TasksMax=" + tasks}
}

func renderSlice(user string, l Limits, session bool) string {
	what := "PHP-FPM master and cron jobs"
	if session {
		what = "SSH/SFTP sessions"
	}
	var b strings.Builder
	b.WriteString(marker + " - do not edit, changes are overwritten; set limits in the panel\n")
	b.WriteString("# Resource limits of the hosting account " + user + " (" + what + "): " + Describe(l) + "\n")
	if !session {
		b.WriteString("[Unit]\nDescription=mycpanel account " + user + "\n\n")
	}
	b.WriteString("[Slice]\n")
	for _, p := range properties(l) {
		b.WriteString(p + "\n")
	}
	return b.String()
}

// apply writes both slices' settings, applies them live and sets the
// quota; on failure the earlier files come back.
func (m *Manager) apply(user string, l Limits) error {
	uid, err := m.UID(user)
	if err != nil {
		return fmt.Errorf("looking up %s: %w", user, err)
	}
	files := map[string]string{
		m.sliceFile(user):    renderSlice(user, l, false),
		m.sessionDropIn(uid): renderSlice(user, l, true),
	}
	old := map[string][]byte{}
	for f, body := range files {
		if b, err := os.ReadFile(f); err == nil {
			old[f] = b
		}
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			return err
		}
		if err := writeAtomic(f, body); err != nil {
			m.restore(old, files)
			return err
		}
	}
	if err := m.systemctl("daemon-reload"); err != nil {
		m.restore(old, files)
		return err
	}
	// running slices keep their old values until told
	for _, unit := range []string{domains.Slice(user), fmt.Sprintf("user-%d.slice", uid)} {
		if m.active(unit) {
			if err := m.systemctl(append([]string{"set-property", "--runtime", "--", unit}, properties(l)...)...); err != nil {
				m.restore(old, files)
				return err
			}
		}
	}
	if m.Quota != nil {
		if err := m.Quota.Set(user, l.DiskMB); err != nil {
			m.restore(old, files)
			return err
		}
	}
	return nil
}

func (m *Manager) restore(old map[string][]byte, files map[string]string) {
	for f := range files {
		if b, ok := old[f]; ok {
			writeAtomic(f, string(b))
		} else {
			os.Remove(f)
		}
	}
	m.systemctl("daemon-reload")
}

func writeAtomic(path, body string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (m *Manager) systemctl(args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := m.Run(ctx, "systemctl", args...)
	if err != nil {
		msg := strings.TrimSpace(string(out))
		var ee *execx.ExitError
		if errors.As(err, &ee) {
			msg = strings.TrimSpace(msg + " " + ee.Stderr)
		}
		return fmt.Errorf("systemctl %s: %v %s", strings.Join(args, " "), err, msg)
	}
	return nil
}

func (m *Manager) active(unit string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, _ := m.Run(ctx, "systemctl", "is-active", "--", unit)
	return strings.TrimSpace(string(out)) == "active"
}

// Created gives a new account the defaults.
func (m *Manager) Created(user string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, err := m.Defaults()
	if err != nil {
		return err
	}
	return m.apply(user, d)
}

// Forget removes an account's slice files, quota and record (before the
// account is deleted: the uid is still known).
func (m *Manager) Forget(user string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Quota != nil {
		m.Quota.Set(user, 0)
	}
	os.Remove(m.sliceFile(user))
	if uid, err := m.UID(user); err == nil {
		os.Remove(m.sessionDropIn(uid))
		os.Remove(filepath.Dir(m.sessionDropIn(uid)))
	}
	m.systemctl("daemon-reload")
	if err := os.Remove(m.path("user-" + user)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Ensure writes the slice files of accounts that have none (accounts made
// before limits existed, or after a reinstall), with their limits.
func (m *Manager) Ensure() ([]string, error) {
	accs, err := m.Accounts()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var done []string
	for _, a := range uniq(accs) {
		if _, err := os.Stat(m.sliceFile(a)); err == nil {
			continue
		}
		r, err := m.effective(a)
		if err != nil {
			return done, err
		}
		if err := m.apply(a, r.Limits); err != nil {
			return done, fmt.Errorf("%s: %w", a, err)
		}
		done = append(done, a)
	}
	return done, nil
}

// Report is every account's limits and usage.
type Report struct {
	Defaults  Limits    `json:"defaults"`
	Quota     bool      `json:"quota"`
	QuotaNote string    `json:"quota_note,omitempty"`
	Accounts  []Account `json:"accounts"`
}

func (m *Manager) Report(only string) (*Report, error) {
	accs, err := m.Accounts()
	if err != nil {
		return nil, err
	}
	d, err := m.Defaults()
	if err != nil {
		return nil, err
	}
	rep := &Report{Defaults: d, Quota: m.Quota != nil, QuotaNote: m.QuotaNote, Accounts: []Account{}}
	var disk map[string]DiskUse
	var measured *time.Time
	source := "scan"
	if m.Quota != nil {
		if disk, err = m.Quota.Report(); err != nil {
			return nil, err
		}
		source = "quota"
	} else {
		var at time.Time
		disk, at = m.scanned()
		if !at.IsZero() {
			measured = &at
		}
	}
	for _, a := range uniq(accs) {
		if only != "" && a != only {
			continue
		}
		r, err := m.effective(a)
		if err != nil {
			return nil, err
		}
		u := Usage{DiskSource: source, DiskMeasured: measured}
		if du, ok := disk[a]; ok {
			u.DiskBytes, u.Files = du.Bytes, du.Files
		}
		m.cgroupUsage(a, &u)
		rep.Accounts = append(rep.Accounts, Account{User: a, Custom: r.Custom, Limits: r.Limits, Usage: u})
	}
	return rep, nil
}

// cgroupUsage adds up the account's slice and its login slice.
func (m *Manager) cgroupUsage(user string, u *Usage) {
	dirs := []string{filepath.Join(m.CgroupRoot, "mycpanel.slice", domains.Slice(user))}
	if uid, err := m.UID(user); err == nil {
		dirs = append(dirs, filepath.Join(m.CgroupRoot, "user.slice", fmt.Sprintf("user-%d.slice", uid)))
	}
	for _, d := range dirs {
		u.MemoryBytes += readInt(filepath.Join(d, "memory.current"))
		u.Tasks += readInt(filepath.Join(d, "pids.current"))
		if b, err := os.ReadFile(filepath.Join(d, "cpu.stat")); err == nil {
			for _, l := range strings.Split(string(b), "\n") {
				if v, ok := strings.CutPrefix(l, "usage_usec "); ok {
					n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
					u.CPUUsec += n
				}
			}
		}
	}
}

func readInt(path string) int64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return n
}

func (m *Manager) scanned() (map[string]DiskUse, time.Time) {
	m.scan.Lock()
	defer m.scan.Unlock()
	return m.scan.use, m.scan.at
}

// Scan measures every account's home (allocated blocks, hard links
// counted once, symlinks not followed) when quotas are off. Run by
// RunScanner; safe to call directly.
func (m *Manager) Scan() error {
	m.scan.Lock()
	if m.scan.busy {
		m.scan.Unlock()
		return nil
	}
	m.scan.busy = true
	m.scan.Unlock()
	defer func() { m.scan.Lock(); m.scan.busy = false; m.scan.Unlock() }()

	accs, err := m.Accounts()
	if err != nil {
		return err
	}
	use := map[string]DiskUse{}
	for _, a := range uniq(accs) {
		use[a] = DirUsage(filepath.Join(m.HomeBase, a))
	}
	m.scan.Lock()
	m.scan.use, m.scan.at = use, time.Now()
	m.scan.Unlock()
	return nil
}

// DirUsage adds up the space allocated under dir.
func DirUsage(dir string) DiskUse {
	var du DiskUse
	seen := map[[2]uint64]bool{}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // vanished or unreadable: skip
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			du.Bytes += fi.Size()
			du.Files++
			return nil
		}
		if st.Nlink > 1 && !d.IsDir() {
			k := [2]uint64{uint64(st.Dev), st.Ino}
			if seen[k] {
				return nil
			}
			seen[k] = true
		}
		du.Bytes += st.Blocks * 512
		du.Files++
		return nil
	})
	return du
}

// RunScanner rescans every interval until ctx ends (only without quotas).
func (m *Manager) RunScanner(ctx context.Context, every time.Duration) {
	if m.Quota != nil {
		return
	}
	for {
		m.Scan()
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}
