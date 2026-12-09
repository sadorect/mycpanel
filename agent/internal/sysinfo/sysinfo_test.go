package sysinfo

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCollectFromFixtures(t *testing.T) {
	d := t.TempDir()
	w := func(name, body string) {
		p := filepath.Join(d, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w("proc/uptime", "12345.67 9999.00\n")
	w("proc/loadavg", "0.10 0.20 0.30 1/200 999\n")
	w("proc/meminfo", "MemTotal: 2000 kB\nMemAvailable: 1500 kB\nSwapTotal: 100 kB\nSwapFree: 50 kB\n")
	w("proc/sys/kernel/osrelease", "6.1.0-test\n")
	w("etc/os-release", "PRETTY_NAME=\"Test Linux 1\"\n")

	c := &Collector{Proc: filepath.Join(d, "proc"), Etc: filepath.Join(d, "etc"), Mounts: []string{d}}
	info, err := c.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if info.UptimeSeconds != 12345.67 || info.LoadAvg[2] != 0.30 {
		t.Errorf("bad uptime/load: %+v", info)
	}
	if info.Memory.TotalKB != 2000 || info.Memory.AvailableKB != 1500 {
		t.Errorf("bad mem: %+v", info.Memory)
	}
	if info.OS != "Test Linux 1" || info.Kernel != "6.1.0-test" {
		t.Errorf("bad os/kernel: %q %q", info.OS, info.Kernel)
	}
	if len(info.Disks) != 1 || info.Disks[0].TotalB == 0 {
		t.Errorf("bad disks: %+v", info.Disks)
	}
}

func TestMissingProc(t *testing.T) {
	c := &Collector{Proc: "/nonexistent", Etc: "/nonexistent"}
	if _, err := c.Collect(); err == nil {
		t.Fatal("expected error")
	}
}
