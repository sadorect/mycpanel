// Package processes lists running processes from /proc. Read-only.
//
// Command lines are deliberately NOT exposed: they routinely contain
// credentials (e.g. "mysql -pSECRET"). Only the short process name is returned.
package processes

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const clockTicks = 100 // USER_HZ is 100 on all mainstream Linux builds

type Proc struct {
	PID        int     `json:"pid"`
	Name       string  `json:"name"`
	UID        int     `json:"uid"`
	State      string  `json:"state"`
	Threads    int     `json:"threads"`
	RSSKB      uint64  `json:"rss_kb"`
	CPUPercent float64 `json:"cpu_percent"` // per-core, like top: may exceed 100
}

type Lister struct {
	Proc     string
	PageSize int
}

func New() *Lister { return &Lister{Proc: "/proc", PageSize: os.Getpagesize()} }

type raw struct {
	Proc
	ticks uint64
}

func (l *Lister) snapshot() (map[int]raw, error) {
	entries, err := os.ReadDir(l.Proc)
	if err != nil {
		return nil, err
	}
	out := map[int]raw{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || !e.IsDir() {
			continue
		}
		if r, ok := l.readOne(pid); ok { // processes can vanish mid-scan: skip, don't fail
			out[pid] = r
		}
	}
	return out, nil
}

func (l *Lister) readOne(pid int) (raw, bool) {
	dir := filepath.Join(l.Proc, strconv.Itoa(pid))
	b, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return raw{}, false
	}
	s := string(b)
	// "pid (comm) state ..." — comm may contain spaces and parentheses, so split on the LAST ')'.
	open, closeIdx := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if open < 0 || closeIdx < open {
		return raw{}, false
	}
	f := strings.Fields(s[closeIdx+1:])
	if len(f) < 22 {
		return raw{}, false
	}
	u := atou(f[11])
	st := atou(f[12])
	r := raw{ticks: u + st}
	r.PID = pid
	r.Name = s[open+1 : closeIdx]
	r.State = f[0]
	r.Threads = int(atou(f[17]))
	r.RSSKB = atou(f[21]) * uint64(l.PageSize) / 1024
	if fi, err := os.Stat(dir); err == nil {
		if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
			r.UID = int(sys.Uid)
		}
	}
	return r, true
}

func atou(s string) uint64 { v, _ := strconv.ParseUint(s, 10, 64); return v }

// List samples twice, sample apart, to compute CPU percentages.
func (l *Lister) List(sample time.Duration, sortBy string, limit int) ([]Proc, error) {
	a, err := l.snapshot()
	if err != nil {
		return nil, err
	}
	start := time.Now()
	time.Sleep(sample)
	b, err := l.snapshot()
	if err != nil {
		return nil, err
	}
	dt := time.Since(start).Seconds()

	procs := make([]Proc, 0, len(b))
	for pid, now := range b {
		p := now.Proc
		if before, ok := a[pid]; ok && now.ticks >= before.ticks && dt > 0 {
			p.CPUPercent = float64(int(float64(now.ticks-before.ticks)/clockTicks/dt*1000+0.5)) / 10
		}
		procs = append(procs, p)
	}
	if err := sortProcs(procs, sortBy); err != nil {
		return nil, err
	}
	if limit > 0 && len(procs) > limit {
		procs = procs[:limit]
	}
	return procs, nil
}

var ErrBadSort = fmt.Errorf("sort must be one of: cpu, mem, pid, name")

func sortProcs(p []Proc, by string) error {
	var less func(i, j int) bool
	switch by {
	case "", "cpu":
		less = func(i, j int) bool {
			if p[i].CPUPercent != p[j].CPUPercent {
				return p[i].CPUPercent > p[j].CPUPercent
			}
			return p[i].PID < p[j].PID
		}
	case "mem":
		less = func(i, j int) bool {
			if p[i].RSSKB != p[j].RSSKB {
				return p[i].RSSKB > p[j].RSSKB
			}
			return p[i].PID < p[j].PID
		}
	case "pid":
		less = func(i, j int) bool { return p[i].PID < p[j].PID }
	case "name":
		less = func(i, j int) bool {
			if p[i].Name != p[j].Name {
				return p[i].Name < p[j].Name
			}
			return p[i].PID < p[j].PID
		}
	default:
		return ErrBadSort
	}
	sort.Slice(p, less)
	return nil
}
