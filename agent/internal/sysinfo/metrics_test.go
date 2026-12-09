package sysinfo

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func fixture(t *testing.T, files map[string]string) *Collector {
	t.Helper()
	d := t.TempDir()
	for name, body := range files {
		p := filepath.Join(d, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return &Collector{Proc: d, Etc: d}
}

func TestCPUPercentMath(t *testing.T) {
	// 100 ticks elapsed, 25 of them idle (idle+iowait) => 75% busy
	got := cpuPercent(cpuTimes{total: 1000, idle: 500}, cpuTimes{total: 1100, idle: 525})
	if got != 75 {
		t.Errorf("got %v want 75", got)
	}
	if cpuPercent(cpuTimes{total: 10, idle: 5}, cpuTimes{total: 10, idle: 5}) != 0 {
		t.Error("zero interval must be 0")
	}
	if cpuPercent(cpuTimes{total: 100, idle: 5}, cpuTimes{total: 50, idle: 5}) != 0 {
		t.Error("counter going backwards must be 0, not a huge number")
	}
}

func TestMetricsFromFixtures(t *testing.T) {
	c := fixture(t, map[string]string{
		"stat":    "cpu  100 0 50 800 50 0 0 0 0 0\ncpu0 1 1 1 1 1 0 0 0 0 0\n",
		"uptime":  "100.5 50.0\n",
		"loadavg": "1.00 2.00 3.00 1/100 5\n",
		"meminfo": "MemTotal: 1000 kB\nMemAvailable: 400 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n",
		"net/dev": "Inter-|   Receive                                                |  Transmit\n face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n    lo: 999 1 0 0 0 0 0 0 999 1 0 0 0 0 0 0\n  eth0: 1234 10 0 0 0 0 0 0 5678 20 0 0 0 0 0 0\n",
	})
	m, err := c.Metrics(time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Network) != 1 || m.Network[0].Name != "eth0" || m.Network[0].RxBytes != 1234 || m.Network[0].TxBytes != 5678 {
		t.Errorf("network (lo must be skipped): %+v", m.Network)
	}
	if m.LoadAvg[1] != 2 || m.Memory.AvailableKB != 400 {
		t.Errorf("bad metrics: %+v", m)
	}
}

func TestMalformedStat(t *testing.T) {
	c := fixture(t, map[string]string{"stat": "cpu  a b c d e\n"})
	if _, err := c.CPUPercent(time.Millisecond); err == nil {
		t.Fatal("expected error for malformed /proc/stat")
	}
}
