// Package cron manages each site owner's scheduled jobs. The agent's record
// is the truth; the owner's crontab is generated from it and installed with
// `crontab -u USER -` (validated by crontab itself, read back to confirm).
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
	HomeBase string
	Run      execx.Runner
	RunIn    execx.RunnerIn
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
	Crontab string   `json:"crontab,omitempty"`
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

// Render builds the crontab. Each command runs from the home directory,
// under timeout, optionally under flock, with output appended to
// ~/logs/cron.log (rotated with the other logs). '%' is escaped because
// cron turns it into a newline.
func (m *Manager) Render(user string, jobs []Job) string {
	home := filepath.Join(m.HomeBase, user)
	var b strings.Builder
	b.WriteString(marker + " (do not edit: changes are overwritten; manage jobs in the panel)\n")
	b.WriteString("SHELL=/bin/sh\nPATH=/usr/local/bin:/usr/bin:/bin\nMAILTO=\"\"\nHOME=" + home + "\n")
	for _, j := range jobs {
		cmd := "timeout " + fmt.Sprint(j.TimeoutMin*60) + " sh -c " + shQuote(j.Command)
		if !j.AllowOverlap {
			cmd = "flock -n " + shQuote(filepath.Join(home, "tmp", "cron-"+j.ID+".lock")) + " " + cmd
		}
		line := j.Schedule + " cd " + shQuote(home) + " && " + cmd + " >> " + shQuote(filepath.Join(home, "logs", "cron.log")) + " 2>&1"
		line = strings.ReplaceAll(line, "%", `\%`)
		b.WriteString("# job " + j.ID + "\n")
		if !j.Enabled {
			line = "#disabled# " + line
		}
		b.WriteString(line + "\n")
	}
	return b.String()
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
	tab := m.Render(spec.User, jobs)
	res := &Result{User: spec.User, Status: "planned", Jobs: jobs, Crontab: tab}
	if b, err := os.ReadFile("/etc/cron.allow"); err == nil && !strings.Contains("\n"+string(b)+"\n", "\n"+spec.User+"\n") {
		res.Notes = append(res.Notes, "/etc/cron.allow exists and does not list "+spec.User+": crontab will refuse; add the user there")
	}
	if spec.DryRun {
		return res, nil
	}
	if err := m.install(spec.User, tab); err != nil {
		return nil, err
	}
	if err := m.save(spec.User, jobs); err != nil {
		// keep the crontab and the record in step
		m.install(spec.User, m.Render(spec.User, old))
		return nil, err
	}
	res.Status = "updated"
	return res, nil
}

func (m *Manager) install(user, tab string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := m.RunIn(ctx, tab, "crontab", "-u", user, "-"); err != nil {
		return fmt.Errorf("crontab rejected the jobs: %w", err)
	}
	out, err := m.Run(ctx, "crontab", "-u", user, "-l")
	if err != nil {
		return fmt.Errorf("reading the crontab back: %w", err)
	}
	if out != nil && strings.TrimSpace(string(out)) != strings.TrimSpace(tab) {
		return errors.New("the installed crontab does not match what was written")
	}
	return nil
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

// Forget removes the user's crontab and record; called before the account
// is deleted (crontab -u needs the account to exist).
func (m *Manager) Forget(user string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	jobs, err := m.load(user)
	if err != nil || len(jobs) == 0 {
		os.Remove(m.recordPath(user))
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := m.Run(ctx, "crontab", "-u", user, "-r"); err != nil {
		return fmt.Errorf("removing %s's crontab: %w", user, err)
	}
	return os.Remove(m.recordPath(user))
}
