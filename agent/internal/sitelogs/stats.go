package sitelogs

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/keylock"
)

// Stats are worked out from a site's access logs (the "combined" format
// both web servers write). Finished days are kept as small summaries in
// StateDir/DOMAIN/DATE.json, so history outlives log rotation; no IP
// address is kept, visitors are only counted.
type Stats struct {
	StateDir string
	Sites    Sites
	Now      func() time.Time
	// CacheFor: a report is reused this long (0 = always worked out).
	CacheFor time.Duration

	locks   keylock.Locks // one report per site at a time
	mu      sync.Mutex    // guards reports
	reports map[string]cached
}

type cached struct {
	at     time.Time
	report *Report
}

// scanning bounds how many sites' logs are read at the same time.
var scanning = make(chan struct{}, 2)

func (s *Stats) cachedReport(key string, now time.Time) *Report {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.reports[key]; ok && now.Sub(c.at) >= 0 && now.Sub(c.at) < s.CacheFor {
		return c.report
	}
	return nil
}

func (s *Stats) keep(key string, now time.Time, r *Report) {
	if s.CacheFor <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reports == nil {
		s.reports = map[string]cached{}
	}
	for k, c := range s.reports {
		if now.Sub(c.at) >= s.CacheFor {
			delete(s.reports, k)
		}
	}
	s.reports[key] = cached{now, r}
}

// Day is one day of a site.
type Day struct {
	Date     string `json:"date"`
	Requests int    `json:"requests"`
	// Visitors: different (address, browser) pairs that are not bots.
	Visitors int   `json:"visitors"`
	Pages    int   `json:"pages"` // pages seen by people (not files such as images)
	Bots     int   `json:"bots"`  // requests by crawlers and scripts
	Bytes    int64 `json:"bytes"`
	// Status: requests by class: "2xx", "3xx", "4xx", "5xx".
	Status    map[string]int `json:"status"`
	TopPages  map[string]int `json:"top_pages,omitempty"`
	Referrers map[string]int `json:"referrers,omitempty"`
	NotFound  map[string]int `json:"not_found,omitempty"`
}

// Count is one entry of a top list.
type Count struct {
	Key string `json:"key"`
	N   int    `json:"n"`
}

// Report covers the last Days days, today included.
type Report struct {
	Domain    string         `json:"domain"`
	From      string         `json:"from"`
	To        string         `json:"to"`
	Days      []Day          `json:"days"` // oldest first, without top lists
	Totals    Day            `json:"totals"`
	TopPages  []Count        `json:"top_pages"`
	Referrers []Count        `json:"referrers"`
	NotFound  []Count        `json:"not_found"`
	Status    map[string]int `json:"status"`
}

const (
	keepPerDay = 200 // entries of each top list kept per day
	showTop    = 20
	MaxDays    = 90
	maxRotated = 30
)

var assetExt = map[string]bool{
	".css": true, ".js": true, ".mjs": true, ".map": true, ".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".avif": true,
	".svg": true, ".ico": true, ".woff": true, ".woff2": true, ".ttf": true, ".otf": true, ".eot": true, ".mp4": true, ".webm": true, ".mp3": true,
	".json": true, ".xml": true, ".txt": true, ".pdf": true, ".zip": true,
}

var botWords = []string{"bot", "crawl", "spider", "slurp", "curl/", "wget/", "python-", "go-http-client", "headless", "httpclient", "java/", "libwww", "scrapy", "monitor", "uptime", "facebookexternalhit", "preview"}

func isBot(ua string) bool {
	if ua == "" || ua == "-" {
		return true
	}
	l := strings.ToLower(ua)
	for _, w := range botWords {
		if strings.Contains(l, w) {
			return true
		}
	}
	return false
}

var months = map[string]string{"Jan": "01", "Feb": "02", "Mar": "03", "Apr": "04", "May": "05", "Jun": "06", "Jul": "07", "Aug": "08", "Sep": "09", "Oct": "10", "Nov": "11", "Dec": "12"}

// entry is one parsed line.
type entry struct {
	date, ip, method, path, ref, ua string
	status                          int
	bytes                           int64
}

// quoted reads a "..." field (backslash escapes kept) at the start of s.
func quoted(s string) (string, string, bool) {
	if !strings.HasPrefix(s, `"`) {
		return "", s, false
	}
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return s[1:i], strings.TrimLeft(s[i+1:], " "), true
		}
	}
	return "", s, false
}

// parse reads a line of the combined log format:
// IP - USER [10/Dec/2026:13:55:36 +0000] "GET /p HTTP/1.1" 200 123 "REF" "UA"
func parse(l string) (entry, bool) {
	var e entry
	sp := strings.IndexByte(l, ' ')
	if sp <= 0 {
		return e, false
	}
	e.ip = l[:sp]
	lb := strings.IndexByte(l, '[')
	if lb < 0 || len(l) < lb+12 {
		return e, false
	}
	ts := l[lb+1:]
	// dd/Mon/yyyy
	if ts[2] != '/' || ts[6] != '/' {
		return e, false
	}
	mo, ok := months[ts[3:6]]
	if !ok {
		return e, false
	}
	e.date = ts[7:11] + "-" + mo + "-" + ts[0:2]
	rb := strings.IndexByte(ts, ']')
	if rb < 0 {
		return e, false
	}
	rest := strings.TrimLeft(ts[rb+1:], " ")
	req, rest, ok := quoted(rest)
	if !ok {
		return e, false
	}
	if f := strings.Fields(req); len(f) >= 2 {
		e.method, e.path = f[0], f[1]
	}
	f := strings.SplitN(rest, " ", 3)
	if len(f) < 2 {
		return e, false
	}
	e.status, _ = strconv.Atoi(f[0])
	e.bytes, _ = strconv.ParseInt(f[1], 10, 64)
	if len(f) == 3 {
		if ref, r2, ok := quoted(f[2]); ok {
			e.ref = ref
			e.ua, _, _ = quoted(r2)
		}
	}
	return e, e.status >= 100 && e.status < 600
}

// acc collects one day.
type acc struct {
	day      Day
	visitors map[uint64]bool
}

func newAcc(date string) *acc {
	return &acc{day: Day{Date: date, Status: map[string]int{}, TopPages: map[string]int{}, Referrers: map[string]int{}, NotFound: map[string]int{}}, visitors: map[uint64]bool{}}
}

func clip(s string) string {
	s = strings.ToValidUTF8(s, "?")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

func (a *acc) add(e entry, site string) {
	d := &a.day
	d.Requests++
	d.Bytes += e.bytes
	d.Status[strconv.Itoa(e.status/100)+"xx"]++
	path := e.path
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	if e.status == 404 {
		d.NotFound[clip(path)]++
	}
	if isBot(e.ua) {
		d.Bots++
		return
	}
	h := fnv.New64a()
	h.Write([]byte(e.ip + "|" + e.ua))
	a.visitors[h.Sum64()] = true
	if (e.method == "GET" || e.method == "HEAD") && (e.status/100 == 2 || e.status == 304) && !assetExt[strings.ToLower(filepath.Ext(path))] && path != "" {
		d.Pages++
		d.TopPages[clip(path)]++
		if e.ref != "" && e.ref != "-" {
			if u, err := url.Parse(e.ref); err == nil && u.Host != "" {
				host := strings.ToLower(u.Hostname())
				if host != site && !strings.HasSuffix(host, "."+site) {
					d.Referrers[clip(host)]++
				}
			}
		}
	}
}

func trimTop(m map[string]int, n int) map[string]int {
	if len(m) <= n {
		return m
	}
	top := sortCounts(m)[:n]
	out := make(map[string]int, n)
	for _, c := range top {
		out[c.Key] = c.N
	}
	return out
}

func sortCounts(m map[string]int) []Count {
	out := make([]Count, 0, len(m))
	for k, v := range m {
		out = append(out, Count{k, v})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].N != out[j].N {
			return out[i].N > out[j].N
		}
		return out[i].Key < out[j].Key
	})
	return out
}

func (a *acc) finish() Day {
	d := a.day
	d.Visitors = len(a.visitors)
	d.TopPages, d.Referrers, d.NotFound = trimTop(d.TopPages, keepPerDay), trimTop(d.Referrers, keepPerDay), trimTop(d.NotFound, keepPerDay)
	return d
}

func (s *Stats) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Stats) cachePath(domain, date string) string {
	return filepath.Join(s.StateDir, domain, date+".json")
}

// Report works out the last days days of a site (1 to MaxDays).
func (s *Stats) Report(domain string, days int) (*Report, error) {
	if days <= 0 {
		days = 30
	}
	if days > MaxDays {
		return nil, domains.Invalid("at most 90 days")
	}
	dir, err := s.Sites.LogDir(domain)
	if err != nil {
		return nil, err
	}
	unlock, err := s.locks.Lock(context.Background(), domain)
	if err != nil {
		return nil, err
	}
	defer unlock()
	now := s.now()
	key := domain + "|" + strconv.Itoa(days)
	if r := s.cachedReport(key, now); r != nil {
		return r, nil
	}
	today := now.Format("2006-01-02")
	dates := make([]string, days)
	for i := range dates {
		dates[days-1-i] = now.AddDate(0, 0, -i).Format("2006-01-02")
	}
	got := map[string]Day{}
	need := map[string]*acc{}
	earliest := ""
	for _, d := range dates {
		if d != today {
			if b, err := os.ReadFile(s.cachePath(domain, d)); err == nil {
				var day Day
				if json.Unmarshal(b, &day) == nil {
					got[d] = day
					continue
				}
			}
		}
		need[d] = newAcc(d)
		if earliest == "" {
			earliest = d
		}
	}
	if len(need) > 0 {
		start, _ := time.ParseInLocation("2006-01-02", earliest, now.Location())
		scanning <- struct{}{}
		err := s.scan(dir, domain, start, need)
		<-scanning
		if err != nil {
			return nil, err
		}
		for d, a := range need {
			day := a.finish()
			got[d] = day
			if d < today {
				_ = s.save(domain, day)
			}
		}
	}
	r := build(domain, dates, got)
	s.keep(key, now, r)
	return r, nil
}

// scan parses the logs that may hold lines of the needed days.
func (s *Stats) scan(dir, domain string, start time.Time, need map[string]*acc) error {
	names := []string{"access.log"}
	for i := 1; i <= maxRotated; i++ {
		names = append(names, "access.log."+strconv.Itoa(i), "access.log."+strconv.Itoa(i)+".gz")
	}
	for _, n := range names {
		p := filepath.Join(dir, n)
		st, err := os.Lstat(p)
		if err != nil {
			continue
		}
		// a file last written before the first needed day holds none of it
		if st.ModTime().Before(start) {
			continue
		}
		r, err := readLog(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		err = scanLines(r, func(l string) {
			e, ok := parse(l)
			if !ok {
				return
			}
			if a := need[e.date]; a != nil {
				a.add(e, domain)
			}
		})
		r.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// scanLines calls fn for each line, skipping lines longer than 64 KiB.
func scanLines(r io.Reader, fn func(string)) error {
	br := bufio.NewReaderSize(r, 64<<10)
	long := false
	for {
		line, err := br.ReadSlice('\n')
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			long = true
			continue
		case long:
			long = false
		case len(line) > 0:
			fn(strings.TrimRight(string(line), "\r\n"))
		}
		if err == io.EOF {
			return nil
		}
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return err
		}
	}
}

func (s *Stats) save(domain string, d Day) error {
	p := s.cachePath(domain, d.Date)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func build(domain string, dates []string, got map[string]Day) *Report {
	r := &Report{Domain: domain, From: dates[0], To: dates[len(dates)-1], Status: map[string]int{}}
	pages, refs, nf := map[string]int{}, map[string]int{}, map[string]int{}
	for _, d := range dates {
		day := got[d]
		day.Date = d
		r.Totals.Requests += day.Requests
		r.Totals.Visitors += day.Visitors
		r.Totals.Pages += day.Pages
		r.Totals.Bots += day.Bots
		r.Totals.Bytes += day.Bytes
		for k, v := range day.Status {
			r.Status[k] += v
		}
		for k, v := range day.TopPages {
			pages[k] += v
		}
		for k, v := range day.Referrers {
			refs[k] += v
		}
		for k, v := range day.NotFound {
			nf[k] += v
		}
		if day.Status == nil {
			day.Status = map[string]int{}
		}
		day.TopPages, day.Referrers, day.NotFound = nil, nil, nil
		r.Days = append(r.Days, day)
	}
	top := func(m map[string]int) []Count {
		c := sortCounts(m)
		if len(c) > showTop {
			c = c[:showTop]
		}
		return c
	}
	r.TopPages, r.Referrers, r.NotFound = top(pages), top(refs), top(nf)
	r.Totals.Date = ""
	r.Totals.Status = r.Status
	return r
}

// Forget removes a site's saved statistics (with the site).
func (s *Stats) Forget(domain string) error {
	if err := domains.ValidateDomain(domain); err != nil {
		return err
	}
	s.mu.Lock()
	for k := range s.reports {
		if strings.HasPrefix(k, domain+"|") {
			delete(s.reports, k)
		}
	}
	s.mu.Unlock()
	return os.RemoveAll(filepath.Join(s.StateDir, domain))
}
