package processes

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// statLine builds a /proc/PID/stat line: fields after ')' start at "state".
func statLine(pid int, comm, state string, utime, stime, threads, rssPages int) string {
	// after ')': state ppid pgrp session tty tpgid flags minflt cminflt majflt cmajflt utime stime cutime cstime priority nice threads itrealvalue starttime vsize rss
	return itoa(pid) + " (" + comm + ") " + state + " 1 1 1 0 -1 0 0 0 0 0 " + itoa(utime) + " " + itoa(stime) +
		" 0 0 20 0 " + itoa(threads) + " 0 100 4096 " + itoa(rssPages) + " 0\n"
}

func itoa(n int) string {
	return string([]byte(func() []byte {
		b := []byte{}
		if n == 0 {
			return []byte("0")
		}
		for ; n > 0; n /= 10 {
			b = append([]byte{byte('0' + n%10)}, b...)
		}
		return b
	}()))
}

func write(t *testing.T, root string, pid int, body string) {
	d := filepath.Join(root, itoa(pid))
	os.MkdirAll(d, 0o755)
	if err := os.WriteFile(filepath.Join(d, "stat"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestListParsesTrickyNamesAndSorts(t *testing.T) {
	root := t.TempDir()
	write(t, root, 10, statLine(10, "bash", "S", 5, 5, 1, 100))
	write(t, root, 11, statLine(11, "weird) (name", "R", 1, 1, 3, 500)) // comm with spaces and parens
	os.MkdirAll(filepath.Join(root, "self"), 0o755)                     // non-numeric dir ignored
	os.WriteFile(filepath.Join(root, "uptime"), []byte("1 1"), 0o644)   // file ignored

	l := &Lister{Proc: root, PageSize: 4096}
	got, err := l.List(time.Millisecond, "mem", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 procs, got %+v", got)
	}
	if got[0].PID != 11 || got[0].Name != "weird) (name" || got[0].Threads != 3 || got[0].RSSKB != 500*4 {
		t.Errorf("bad first proc: %+v", got[0])
	}
	if got[0].UID != os.Getuid() {
		t.Errorf("uid %d want %d", got[0].UID, os.Getuid())
	}
}

func TestLimitAndBadSort(t *testing.T) {
	root := t.TempDir()
	for i := 1; i <= 5; i++ {
		write(t, root, i, statLine(i, "p", "S", 0, 0, 1, i))
	}
	l := &Lister{Proc: root, PageSize: 4096}
	got, _ := l.List(time.Millisecond, "pid", 3)
	if len(got) != 3 || got[0].PID != 1 {
		t.Errorf("limit/sort: %+v", got)
	}
	if _, err := l.List(time.Millisecond, "bogus", 0); err != ErrBadSort {
		t.Errorf("want ErrBadSort, got %v", err)
	}
}

func TestCorruptEntriesAreSkipped(t *testing.T) {
	root := t.TempDir()
	write(t, root, 1, "garbage with no parens\n")
	write(t, root, 2, "2 (short) S 1\n")
	write(t, root, 3, statLine(3, "ok", "S", 0, 0, 1, 1))
	got, err := (&Lister{Proc: root, PageSize: 4096}).List(time.Millisecond, "pid", 0)
	if err != nil || len(got) != 1 || got[0].PID != 3 {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestMissingProcRoot(t *testing.T) {
	if _, err := (&Lister{Proc: "/nonexistent"}).List(time.Millisecond, "", 0); err == nil {
		t.Fatal("expected error")
	}
}
