// Package sysinfo reads host metrics from /proc and statfs. Read-only.
package sysinfo

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

type Info struct {
	Hostname      string     `json:"hostname"`
	OS            string     `json:"os"`
	Kernel        string     `json:"kernel"`
	CPUCount      int        `json:"cpu_count"`
	UptimeSeconds float64    `json:"uptime_seconds"`
	LoadAvg       [3]float64 `json:"load_avg"`
	Memory        Memory     `json:"memory"`
	Disks         []Disk     `json:"disks"`
}

type Memory struct {
	TotalKB     uint64 `json:"total_kb"`
	AvailableKB uint64 `json:"available_kb"`
	SwapTotalKB uint64 `json:"swap_total_kb"`
	SwapFreeKB  uint64 `json:"swap_free_kb"`
}

type Disk struct {
	Mount  string `json:"mount"`
	TotalB uint64 `json:"total_bytes"`
	FreeB  uint64 `json:"free_bytes"`
}

// Collector reads from a configurable proc root so tests can use fixtures.
type Collector struct {
	Proc   string   // default /proc
	Etc    string   // default /etc
	Mounts []string // mount points to report; default ["/"]
}

// New reports the disk space of / and of each extra path on another
// filesystem.
func New(extra ...string) *Collector {
	return &Collector{Proc: "/proc", Etc: "/etc", Mounts: append([]string{"/"}, extra...)}
}

func (c *Collector) Collect() (*Info, error) {
	info := &Info{CPUCount: runtime.NumCPU()}
	info.Hostname, _ = os.Hostname()
	info.OS = osPrettyName(filepath.Join(c.Etc, "os-release"))
	if b, err := os.ReadFile(filepath.Join(c.Proc, "sys/kernel/osrelease")); err == nil {
		info.Kernel = strings.TrimSpace(string(b))
	}
	up, err := c.uptime()
	if err != nil {
		return nil, err
	}
	info.UptimeSeconds = up
	if info.LoadAvg, err = c.loadavg(); err != nil {
		return nil, err
	}
	if info.Memory, err = c.meminfo(); err != nil {
		return nil, err
	}
	seen := map[uint64]bool{} // one entry per filesystem
	for _, m := range c.Mounts {
		var st syscall.Statfs_t
		if err := syscall.Statfs(m, &st); err != nil {
			continue
		}
		var fi syscall.Stat_t
		if syscall.Stat(m, &fi) == nil {
			dev := uint64(fi.Dev)
			if seen[dev] {
				continue
			}
			seen[dev] = true
		}
		info.Disks = append(info.Disks, Disk{
			Mount:  m,
			TotalB: st.Blocks * uint64(st.Bsize),
			FreeB:  st.Bavail * uint64(st.Bsize),
		})
	}
	return info, nil
}

func (c *Collector) uptime() (float64, error) {
	b, err := os.ReadFile(filepath.Join(c.Proc, "uptime"))
	if err != nil {
		return 0, err
	}
	f := strings.Fields(string(b))
	if len(f) < 1 {
		return 0, fmt.Errorf("malformed uptime")
	}
	return strconv.ParseFloat(f[0], 64)
}

func (c *Collector) loadavg() ([3]float64, error) {
	var out [3]float64
	b, err := os.ReadFile(filepath.Join(c.Proc, "loadavg"))
	if err != nil {
		return out, err
	}
	f := strings.Fields(string(b))
	if len(f) < 3 {
		return out, fmt.Errorf("malformed loadavg")
	}
	for i := 0; i < 3; i++ {
		if out[i], err = strconv.ParseFloat(f[i], 64); err != nil {
			return out, err
		}
	}
	return out, nil
}

func (c *Collector) meminfo() (Memory, error) {
	var m Memory
	f, err := os.Open(filepath.Join(c.Proc, "meminfo"))
	if err != nil {
		return m, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := strings.Fields(sc.Text())
		if len(parts) < 2 {
			continue
		}
		v, err := strconv.ParseUint(parts[1], 10, 64)
		if err != nil {
			continue
		}
		switch parts[0] {
		case "MemTotal:":
			m.TotalKB = v
		case "MemAvailable:":
			m.AvailableKB = v
		case "SwapTotal:":
			m.SwapTotalKB = v
		case "SwapFree:":
			m.SwapFreeKB = v
		}
	}
	return m, sc.Err()
}

func numCPU() int { return runtime.NumCPU() }

func osPrettyName(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return runtime.GOOS
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "PRETTY_NAME="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return runtime.GOOS
}
