package sysinfo

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type NetIface struct {
	Name    string `json:"name"`
	RxBytes uint64 `json:"rx_bytes"`
	TxBytes uint64 `json:"tx_bytes"`
}

// Metrics is the cheap, frequently polled subset of host state.
type Metrics struct {
	Time          time.Time  `json:"time"`
	CPUPercent    float64    `json:"cpu_percent"`
	CPUCount      int        `json:"cpu_count"`
	UptimeSeconds float64    `json:"uptime_seconds"`
	LoadAvg       [3]float64 `json:"load_avg"`
	Memory        Memory     `json:"memory"`
	Network       []NetIface `json:"network"`
}

type cpuTimes struct{ total, idle uint64 }

func (c *Collector) cpuTimes() (cpuTimes, error) {
	f, err := os.Open(filepath.Join(c.Proc, "stat"))
	if err != nil {
		return cpuTimes{}, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 5 || fields[0] != "cpu" {
			continue
		}
		var t cpuTimes
		// user nice system idle iowait irq softirq steal
		for i := 1; i < len(fields) && i <= 8; i++ {
			v, err := strconv.ParseUint(fields[i], 10, 64)
			if err != nil {
				return cpuTimes{}, fmt.Errorf("malformed cpu line")
			}
			t.total += v
			if i == 4 || i == 5 { // idle, iowait
				t.idle += v
			}
		}
		return t, nil
	}
	return cpuTimes{}, fmt.Errorf("no cpu line in /proc/stat")
}

// CPUPercent measures overall CPU busy percentage over the sample window.
func (c *Collector) CPUPercent(sample time.Duration) (float64, error) {
	a, err := c.cpuTimes()
	if err != nil {
		return 0, err
	}
	time.Sleep(sample)
	b, err := c.cpuTimes()
	if err != nil {
		return 0, err
	}
	return cpuPercent(a, b), nil
}

func cpuPercent(a, b cpuTimes) float64 {
	dt := float64(b.total - a.total)
	if dt <= 0 || b.total < a.total {
		return 0
	}
	busy := dt - float64(b.idle-a.idle)
	if busy < 0 {
		busy = 0
	}
	return round1(busy / dt * 100)
}

func round1(f float64) float64 { return float64(int(f*10+0.5)) / 10 }

// Network returns cumulative byte counters for every non-loopback interface.
func (c *Collector) Network() ([]NetIface, error) {
	f, err := os.Open(filepath.Join(c.Proc, "net/dev"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []NetIface
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok { // header lines
			continue
		}
		name = strings.TrimSpace(name)
		if name == "lo" {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) < 9 {
			continue
		}
		rx, err1 := strconv.ParseUint(fields[0], 10, 64)
		tx, err2 := strconv.ParseUint(fields[8], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		out = append(out, NetIface{Name: name, RxBytes: rx, TxBytes: tx})
	}
	return out, sc.Err()
}

func (c *Collector) Metrics(sample time.Duration) (*Metrics, error) {
	m := &Metrics{Time: time.Now().UTC(), CPUCount: numCPU()}
	var err error
	if m.CPUPercent, err = c.CPUPercent(sample); err != nil {
		return nil, err
	}
	if m.UptimeSeconds, err = c.uptime(); err != nil {
		return nil, err
	}
	if m.LoadAvg, err = c.loadavg(); err != nil {
		return nil, err
	}
	if m.Memory, err = c.meminfo(); err != nil {
		return nil, err
	}
	if m.Network, err = c.Network(); err != nil {
		return nil, err
	}
	return m, nil
}
