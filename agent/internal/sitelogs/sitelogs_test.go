package sitelogs

import (
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

type fakeSites map[string]string

func (f fakeSites) LogDir(d string) (string, error) {
	if dir, ok := f[d]; ok {
		return dir, nil
	}
	return "", domains.NotFound(d + " is not managed by mycpanel")
}

func TestTail(t *testing.T) {
	dir := t.TempDir()
	sites := fakeSites{"shop.test": dir}
	var b strings.Builder
	for i := 1; i <= 300; i++ {
		fmt.Fprintf(&b, "line %d %s\n", i, map[bool]string{true: "ERROR boom", false: "ok"}[i%50 == 0])
	}
	_ = os.WriteFile(filepath.Join(dir, "error.log"), []byte(b.String()), 0o644)

	v, err := Tail(sites, "shop.test", "error", 10, "")
	if err != nil || len(v.Lines) != 10 || v.Lines[9] != "line 300 ERROR boom" || v.Lines[0] != "line 291 ok" {
		t.Fatalf("tail: %+v %v", v, err)
	}
	v, _ = Tail(sites, "shop.test", "error", 100, "error")
	if len(v.Lines) != 6 || v.Lines[0] != "line 50 ERROR boom" {
		t.Fatalf("grep: %v", v.Lines)
	}
	// a log that does not exist yet is empty, not an error
	if v, err := Tail(sites, "shop.test", "php-slow", 10, ""); err != nil || len(v.Lines) != 0 {
		t.Fatalf("missing: %+v %v", v, err)
	}
	if _, err := Tail(sites, "shop.test", "../../etc/passwd", 10, ""); domains.KindOf(err) != domains.KindInvalid {
		t.Fatalf("bad file: %v", err)
	}
	if _, err := Tail(sites, "nope.test", "access", 10, ""); domains.KindOf(err) != domains.KindNotFound {
		t.Fatalf("unknown site: %v", err)
	}
}

func TestTailRefusesLinks(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(t.TempDir(), "shadow")
	_ = os.WriteFile(secret, []byte("root:$6$secret\n"), 0o600)
	sites := fakeSites{"shop.test": dir}

	// the owner replaces a log with a link to another file
	_ = os.Symlink(secret, filepath.Join(dir, "access.log"))
	if v, err := Tail(sites, "shop.test", "access", 10, ""); err == nil || strings.Contains(fmt.Sprint(v), "secret") || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("symlink: %+v %v", v, err)
	}
	// ... or the log folder itself
	linked := t.TempDir()
	_ = os.WriteFile(filepath.Join(filepath.Dir(secret), "error.log"), []byte("secret\n"), 0o600)
	_ = os.Remove(linked)
	_ = os.Symlink(filepath.Dir(secret), linked)
	if _, err := Tail(fakeSites{"shop.test": linked}, "shop.test", "error", 10, ""); err == nil {
		t.Fatal("read through a linked folder")
	}
	// a hard link to a file of someone else
	if err := os.Link(secret, filepath.Join(dir, "error.log")); err == nil {
		if _, err := Tail(sites, "shop.test", "error", 10, ""); err == nil || !strings.Contains(err.Error(), "hard link") {
			t.Fatalf("hard link: %v", err)
		}
	}
	// a fifo would block a reader
	_ = os.Remove(filepath.Join(dir, "php-error.log"))
	if err := mkfifo(filepath.Join(dir, "php-error.log")); err == nil {
		if _, err := Tail(sites, "shop.test", "php-error", 10, ""); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("fifo: %v", err)
		}
	}
}

func TestParse(t *testing.T) {
	for _, c := range []struct {
		line string
		want entry
	}{
		{`203.0.113.9 - - [10/Dec/2026:13:55:36 +0000] "GET /blog/post?x=1 HTTP/1.1" 200 5120 "https://www.google.com/search?q=x" "Mozilla/5.0 (X11; Linux) Firefox/140.0"`,
			entry{date: "2026-12-10", ip: "203.0.113.9", method: "GET", path: "/blog/post?x=1", status: 200, bytes: 5120, ref: "https://www.google.com/search?q=x", ua: "Mozilla/5.0 (X11; Linux) Firefox/140.0"}},
		// Apache writes "-" for no body, escapes quotes with a backslash
		{`2001:db8::1 - ann [01/Jan/2027:00:00:01 +0100] "POST /login HTTP/2.0" 302 - "-" "say \"hi\""`,
			entry{date: "2027-01-01", ip: "2001:db8::1", method: "POST", path: "/login", status: 302, ref: "-", ua: `say \"hi\"`}},
		// nginx escapes as \x22; a junk request line
		{`198.51.100.7 - - [05/Feb/2026:23:59:59 +0000] "\x16\x03\x01" 400 157 "-" "-"`,
			entry{date: "2026-02-05", ip: "198.51.100.7", status: 400, bytes: 157, ref: "-", ua: "-"}},
	} {
		got, ok := parse(c.line)
		if !ok || got != c.want {
			t.Errorf("parse(%q)\n got %+v %v\nwant %+v", c.line, got, ok, c.want)
		}
	}
	for _, bad := range []string{"", "garbage", `1.2.3.4 - - [99/Foo/2026:00:00:00 +0000] "GET / HTTP/1.1" 200 1 "-" "-"`, `1.2.3.4 - - [10/Dec/2026:00:00:00 +0000] "GET / HTTP/1.1" abc`} {
		if _, ok := parse(bad); ok {
			t.Errorf("parsed %q", bad)
		}
	}
}

func line(day time.Time, ip, path string, status int, bytes int, ref, ua string) string {
	return fmt.Sprintf("%s - - [%s] \"GET %s HTTP/1.1\" %d %d %q %q\n", ip, day.Format("02/Jan/2006:15:04:05 -0700"), path, status, bytes, ref, ua)
}

const firefox = "Mozilla/5.0 (X11; Linux x86_64) Firefox/140.0"

func TestReport(t *testing.T) {
	dir, state := t.TempDir(), t.TempDir()
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	s := &Stats{StateDir: state, Sites: fakeSites{"shop.test": dir}, Now: func() time.Time { return now }}
	today, y1, y2 := now.Add(-time.Hour), now.AddDate(0, 0, -1), now.AddDate(0, 0, -2)

	// two days ago: in a compressed rotated log
	var old strings.Builder
	old.WriteString(line(y2, "10.0.0.1", "/", 200, 1000, "https://news.example.org/item", firefox))
	old.WriteString(line(y2, "10.0.0.1", "/style.css", 200, 500, "https://shop.test/", firefox))
	old.WriteString(line(y2, "10.0.0.2", "/about", 200, 800, "https://www.shop.test/", firefox))
	old.WriteString(line(y2, "66.249.66.1", "/", 200, 1000, "-", "Googlebot/2.1 (+http://www.google.com/bot.html)"))
	writeGz(t, filepath.Join(dir, "access.log.2.gz"), old.String())
	// yesterday: in access.log.1
	var mid strings.Builder
	for i := 0; i < 3; i++ {
		mid.WriteString(line(y1, "10.0.0.3", "/", 200, 1000, "https://news.example.org/x", firefox))
	}
	mid.WriteString(line(y1, "10.0.0.3", "/missing", 404, 100, "-", firefox))
	mid.WriteString(line(y1, "10.0.0.4", "/", 500, 100, "-", "curl/8.5.0"))
	mid.WriteString("a line that is not a log line\n")
	_ = os.WriteFile(filepath.Join(dir, "access.log.1"), []byte(mid.String()), 0o644)
	// today
	_ = os.WriteFile(filepath.Join(dir, "access.log"), []byte(line(today, "10.0.0.5", "/shop?id=1", 200, 2000, "https://duckduckgo.com/", firefox)), 0o644)

	r, err := s.Report("shop.test", 3)
	if err != nil {
		t.Fatal(err)
	}
	if r.From != "2026-12-09" || r.To != "2026-12-11" || len(r.Days) != 3 {
		t.Fatalf("range: %s..%s %d", r.From, r.To, len(r.Days))
	}
	d0, d1, d2 := r.Days[0], r.Days[1], r.Days[2]
	if d0.Requests != 4 || d0.Visitors != 2 || d0.Pages != 2 || d0.Bots != 1 || d0.Bytes != 3300 {
		t.Errorf("two days ago: %+v", d0)
	}
	if d1.Requests != 5 || d1.Visitors != 1 || d1.Pages != 3 || d1.Bots != 1 || d1.Status["4xx"] != 1 || d1.Status["5xx"] != 1 || d1.Status["2xx"] != 3 {
		t.Errorf("yesterday: %+v", d1)
	}
	if d2.Requests != 1 || d2.Pages != 1 {
		t.Errorf("today: %+v", d2)
	}
	if r.Totals.Requests != 10 || r.Totals.Pages != 6 || r.Status["2xx"] != 8 {
		t.Errorf("totals: %+v %v", r.Totals, r.Status)
	}
	if r.TopPages[0] != (Count{"/", 4}) || len(r.TopPages) != 3 {
		t.Errorf("top pages (assets and bots left out, query cut): %v", r.TopPages)
	}
	if len(r.Referrers) != 2 || r.Referrers[0] != (Count{"news.example.org", 4}) {
		t.Errorf("referrers (the site's own left out): %v", r.Referrers)
	}
	if len(r.NotFound) != 1 || r.NotFound[0] != (Count{"/missing", 1}) {
		t.Errorf("not found: %v", r.NotFound)
	}
	// finished days were saved without addresses; today was not
	b, err := os.ReadFile(filepath.Join(state, "shop.test", "2026-12-10.json"))
	if err != nil || strings.Contains(string(b), "10.0.0.3") {
		t.Fatalf("saved day: %s %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(state, "shop.test", "2026-12-11.json")); err == nil {
		t.Fatal("today was saved")
	}
	// history outlives the logs
	_ = os.Remove(filepath.Join(dir, "access.log.2.gz"))
	_ = os.Remove(filepath.Join(dir, "access.log.1"))
	r, _ = s.Report("shop.test", 3)
	if r.Days[0].Requests != 4 || r.Days[1].Requests != 5 {
		t.Fatalf("from saved days: %+v", r.Days)
	}
	if _, err := s.Report("shop.test", 91); domains.KindOf(err) != domains.KindInvalid {
		t.Fatalf("too many days: %v", err)
	}
	if err := s.Forget("shop.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(state, "shop.test")); !os.IsNotExist(err) {
		t.Fatal("statistics kept after Forget")
	}
}

func TestReportRefusesALinkedLog(t *testing.T) {
	dir, secret := t.TempDir(), filepath.Join(t.TempDir(), "secret.log")
	_ = os.WriteFile(secret, []byte(line(time.Now(), "1.2.3.4", "/secret-path", 200, 1, "-", firefox)), 0o600)
	_ = os.Symlink(secret, filepath.Join(dir, "access.log"))
	s := &Stats{StateDir: t.TempDir(), Sites: fakeSites{"shop.test": dir}}
	if r, err := s.Report("shop.test", 1); err == nil {
		t.Fatalf("read a linked log: %+v", r)
	}
}

func TestLongLinesAreSkipped(t *testing.T) {
	var got []string
	in := "short\n" + strings.Repeat("x", 200<<10) + "\nafter\nlast"
	if err := scanLines(strings.NewReader(in), func(l string) { got = append(got, l) }); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "short,after,last" {
		t.Fatalf("lines: %v", got)
	}
}

func writeGz(t *testing.T, p, s string) {
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	z := gzip.NewWriter(f)
	_, _ = z.Write([]byte(s))
	_ = z.Close()
	_ = f.Close()
}

func TestReportIsReusedForAWhile(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	s := &Stats{StateDir: t.TempDir(), Sites: fakeSites{"shop.test": dir}, Now: func() time.Time { return now }, CacheFor: time.Minute}
	log := filepath.Join(dir, "access.log")
	add := func() {
		f, _ := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		f.WriteString(line(now, "203.0.113.9", "/", 200, 10, "-", firefox))
		f.Close()
		os.Chtimes(log, now, now)
	}
	count := func() int {
		r, err := s.Report("shop.test", 7)
		if err != nil {
			t.Fatal(err)
		}
		return r.Totals.Requests
	}
	add()
	if n := count(); n != 1 {
		t.Fatal(n)
	}
	add()
	if n := count(); n != 1 {
		t.Errorf("worked out again within a minute: %d", n)
	}
	now = now.Add(61 * time.Second)
	if n := count(); n != 2 {
		t.Errorf("stale after a minute: %d", n)
	}
	add()
	if err := s.Forget("shop.test"); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 3 {
		t.Errorf("a removed site's report was reused: %d", n)
	}
}
