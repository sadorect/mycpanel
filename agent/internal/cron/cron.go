// Package cron manages each site owner's scheduled jobs. The agent's record
// is the truth; from it the agent writes /etc/cron.d/mycpanel-USER, whose
// lines start each job with systemd-run as the owner inside the account's
// slice (so jobs count against its CPU, memory and process limits). The
// job's command is in a root-owned script readable by the owner's group
// only; cron's root shell never sees anything the owner typed.
package cron

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
)

const marker = "# managed-by: mycpanel"

const MaxJobs = 50

type Job struct {
	ID       string `json:"id"`
	Schedule string `json:"schedule"`
	Command  string `json:"command"`
	// TimeoutMin kills a run that takes longer (default 60, max 1440).
	TimeoutMin int `json:"timeout_min"`
	// AllowOverlap: by default a run is skipped while the previous one is
	// still going, so a slow job cannot pile up copies of itself.
	AllowOverlap bool `json:"allow_overlap"`
	Enabled      bool `json:"enabled"`
}

type Manager struct {
	StateDir string // /var/lib/mycpanel/cron
	// CronDir is /etc/cron.d; ScriptDir holds the jobs' scripts
	// (ScriptDir/USER/ID.sh, directory root:USER 0750).
	CronDir   string
	ScriptDir string
	HomeBase  string
	Run       execx.Runner
	RunIn     execx.RunnerIn
	// Chgrp gives the account's group read access to its scripts directory.
	Chgrp    func(path, user string) error
	Accounts func() ([]string, error)
	mu       sync.Mutex
}

type SetSpec struct {
	User   string `json:"user"`
	Jobs   []Job  `json:"jobs"`
	DryRun bool   `json:"dry_run"`
}

type Result struct {
	User    string   `json:"user"`
	Status  string   `json:"status"`
	Jobs    []Job    `json:"jobs"`
	Crontab string   `json:"crontab,omitempty"` // the cron.d file
	Notes   []string `json:"notes,omitempty"`
}

func (m *Manager) checkAccount(user string) error {
	if err := domains.ValidateUser(user); err != nil {
		return err
	}
	accts, err := m.Accounts()
	if err != nil {
		return err
	}
	for _, a := range accts {
		if a == user {
			return nil
		}
	}
	return domains.NotFound(fmt.Sprintf("system user %q has no mycpanel site", user))
}

func (m *Manager) recordPath(user string) string { return filepath.Join(m.StateDir, user+".json") }

func (m *Manager) load(user string) ([]Job, error) {
	b, err := os.ReadFile(m.recordPath(user))
	if errors.Is(err, os.ErrNotExist) {
		return []Job{}, nil
	}
	if err != nil {
		return nil, err
	}
	var jobs []Job
	if err := json.Unmarshal(b, &jobs); err != nil {
		return nil, err
	}
	return jobs, nil
}

// List returns the user's jobs.
func (m *Manager) List(user string) ([]Job, error) {
	if err := m.checkAccount(user); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.load(user)
}

func normalize(jobs []Job) ([]Job, error) {
	if len(jobs) > MaxJobs {
		return nil, domains.Invalid(fmt.Sprintf("at most %d cron jobs per account", MaxJobs))
	}
	out := make([]Job, 0, len(jobs))
	seen := map[string]bool{}
	for i, j := range jobs {
		j.Schedule = strings.Join(strings.Fields(j.Schedule), " ")
		j.Command = strings.TrimSpace(j.Command)
		if err := ValidateSchedule(j.Schedule); err != nil {
			return nil, domains.Invalid(fmt.Sprintf("job %d: %v", i+1, err))
		}
		if j.Command == "" || len(j.Command) > 1000 {
			return nil, domains.Invalid(fmt.Sprintf("job %d: the command must be 1-1000 characters", i+1))
		}
		if strings.IndexFunc(j.Command, func(r rune) bool { return r == '\n' || r == '\r' || r == 0 || (unicode.IsControl(r) && r != '\t') }) >= 0 {
			return nil, domains.Invalid(fmt.Sprintf("job %d: the command must be a single line", i+1))
		}
		if j.TimeoutMin == 0 {
			j.TimeoutMin = 60
		}
		if j.TimeoutMin < 1 || j.TimeoutMin > 1440 {
			return nil, domains.Invalid(fmt.Sprintf("job %d: timeout must be 1-1440 minutes", i+1))
		}
		if j.ID == "" {
			b := make([]byte, 4)
			rand.Read(b)
			j.ID = hex.EncodeToString(b)
		}
		if len(j.ID) != 8 || strings.Trim(j.ID, "0123456789abcdef") != "" || seen[j.ID] {
			return nil, domains.Invalid(fmt.Sprintf("job %d: bad or duplicate id", i+1))
		}
		seen[j.ID] = true
		out = append(out, j)
	}
	return out, nil
}

// shQuote wraps s in single quotes for sh.
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (m *Manager) cronFile(user string) string  { return filepath.Join(m.CronDir, "mycpanel-"+user) }
func (m *Manager) scriptDir(user string) string { return filepath.Join(m.ScriptDir, user) }

// Render builds the cron.d file and each job's script. Cron only sees
// fixed text: the validated schedule, the account name and paths.
func (m *Manager) Render(user string, jobs []Job) (string, map[string]string) {
	home := filepath.Join(m.HomeBase, user)
	var b strings.Builder
	b.WriteString(marker + " (do not edit: changes are overwritten; manage jobs in the panel)\n")
	b.WriteString("SHELL=/bin/sh\nPATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\nMAILTO=\"\"\n")
	scripts := map[string]string{}
	for _, j := range jobs {
		script := filepath.Join(m.scriptDir(user), j.ID+".sh")
		line := j.Schedule + " root systemd-run --quiet --collect --no-ask-password" +
			" --uid=" + user + " --gid=" + user + " --slice=" + domains.Slice(user) +
			" --working-directory=" + home + " --property=RuntimeMaxSec=" + fmt.Sprint(j.TimeoutMin*60) +
			" --description=" + shQuote("mycpanel cron job "+j.ID+" of "+user) +
			" -- /bin/sh " + script
		b.WriteString("# job " + j.ID + "\n")
		if !j.Enabled {
			line = "#disabled# " + line
		}
		b.WriteString(line + "\n")

		run := "sh -c " + shQuote(j.Command)
		if !j.AllowOverlap {
			run = "flock -n " + shQuote(filepath.Join(home, "tmp", "cron-"+j.ID+".lock")) + " " + run
		}
		scripts[j.ID+".sh"] = "#!/bin/sh\n" + marker + ": job " + j.ID + " of " + user + " (do not edit)\n" +
			"export HOME=" + shQuote(home) + " USER=" + user + " LOGNAME=" + user + " SHELL=/bin/sh PATH=/usr/local/bin:/usr/bin:/bin\n" +
			"cd \"$HOME\" || exit 1\n" +
			"exec >> \"$HOME/logs/cron.log\" 2>&1\n" +
			"exec " + run + "\n"
	}
	return b.String(), scripts
}

// Set replaces the user's jobs with spec.Jobs (new jobs get an id).
func (m *Manager) Set(spec SetSpec) (*Result, error) {
	if err := m.checkAccount(spec.User); err != nil {
		return nil, err
	}
	jobs, err := normalize(spec.Jobs)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	old, err := m.load(spec.User)
	if err != nil {
		return nil, err
	}
	tab, scripts := m.Render(spec.User, jobs)
	res := &Result{User: spec.User, Status: "planned", Jobs: jobs, Crontab: tab}
	if spec.DryRun {
		return res, nil
	}
	if err := m.install(spec.User, tab, scripts); err != nil {
		return nil, err
	}
	if err := m.save(spec.User, jobs); err != nil {
		// keep the cron file and the record in step
		otab, oscripts := m.Render(spec.User, old)
		m.install(spec.User, otab, oscripts)
		return nil, err
	}
	res.Status = "updated"
	return res, nil
}

// install writes the scripts first, then the cron file, then removes
// scripts of jobs that are gone: cron never points at a missing script.
func (m *Manager) install(user, tab string, scripts map[string]string) error {
	// ScriptDir is traversable (0711); USER/ and its scripts are root-owned
	// with the account's group, readable by it only.
	if err := os.MkdirAll(m.ScriptDir, 0o711); err != nil {
		return err
	}
	os.Chmod(m.ScriptDir, 0o711)
	dir := m.scriptDir(user)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	os.Chmod(dir, 0o750)
	if m.Chgrp != nil {
		if err := m.Chgrp(dir, user); err != nil {
			return err
		}
	}
	for name, body := range scripts {
		f := filepath.Join(dir, name)
		if err := writeFile(f, body, 0o640); err != nil {
			return err
		}
		if m.Chgrp != nil {
			if err := m.Chgrp(f, user); err != nil {
				return err
			}
		}
	}
	if err := os.MkdirAll(m.CronDir, 0o755); err != nil {
		return err
	}
	if len(scripts) == 0 {
		if err := os.Remove(m.cronFile(user)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else if err := writeFile(m.cronFile(user), tab, 0o644); err != nil {
		return err
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if _, ok := scripts[e.Name()]; !ok {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	return nil
}

func writeFile(path, body string, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), mode); err != nil {
		return err
	}
	os.Chmod(tmp, mode)
	return os.Rename(tmp, path)
}

// Migrate moves jobs of agents before 0.11 from the owners' crontabs to
// cron.d (so they run in the accounts' slices). Safe to repeat.
func (m *Manager) Migrate() ([]string, error) {
	accounts, err := m.Accounts()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var moved []string
	for _, user := range accounts {
		jobs, err := m.load(user)
		if err != nil {
			return moved, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		out, lerr := m.Run(ctx, "crontab", "-u", user, "-l")
		cancel()
		legacy := lerr == nil && strings.HasPrefix(strings.TrimSpace(string(out)), marker)
		if len(jobs) == 0 && !legacy {
			continue
		}
		tab, scripts := m.Render(user, jobs)
		if err := m.install(user, tab, scripts); err != nil {
			return moved, err
		}
		if legacy {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			_, err := m.Run(ctx, "crontab", "-u", user, "-r")
			cancel()
			if err != nil {
				return moved, fmt.Errorf("removing %s's old crontab: %w", user, err)
			}
			moved = append(moved, user)
		}
	}
	return moved, nil
}

func (m *Manager) save(user string, jobs []Job) error {
	if err := os.MkdirAll(m.StateDir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(jobs, "", "  ")
	tmp := m.recordPath(user) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.recordPath(user))
}

// Forget removes the user's cron file, scripts and record (before the
// account is deleted).
func (m *Manager) Forget(user string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := os.Remove(m.cronFile(user)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.RemoveAll(m.scriptDir(user)); err != nil {
		return err
	}
	if err := os.Remove(m.recordPath(user)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
