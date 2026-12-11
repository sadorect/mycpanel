package domains

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/execx"
)

var phpVersionRe = regexp.MustCompile(`^[0-9]\.[0-9]{1,2}$`)

// PHPVersion is one installed PHP-FPM (Debian/Ubuntu layout: /etc/php/X.Y/fpm).
type PHPVersion struct {
	Version string
	PoolDir string   // the distribution's pool.d (only for migrating old pools)
	Service string   // php8.3-fpm (the distribution's master)
	TestCmd []string // php-fpm8.3 -t
}

// PHP holds the detected versions and pool settings.
type PHP struct {
	Versions    map[string]PHPVersion
	SocketDir   string // /run/php
	WebGroup    string // group the web server runs as (www-data): it must reach the socket
	MaxChildren int
	// ConfDir holds each account's own FPM master and pools:
	// ConfDir/VERSION/USER.conf and ConfDir/VERSION/USER.d/DOMAIN.conf
	// (normally /etc/mycpanel/php-fpm).
	ConfDir string
	// UnitDir is where the per-version template units go (/etc/systemd/system).
	UnitDir string
	// BinDir holds php-fpmX.Y (/usr/sbin).
	BinDir string

	extMu    sync.Mutex
	extCache map[string]extEntry
}

type extEntry struct {
	list []string
	at   time.Time
}

// Extensions lists the modules each installed PHP-FPM loads (php-fpmX.Y -m:
// FPM's own ini, which can differ from the CLI's). Read-only, so it runs for
// real even in sandbox mode; cached for 10 minutes.
func (p *PHP) Extensions(run execx.Runner) map[string][]string {
	out := map[string][]string{}
	if p == nil {
		return out
	}
	p.extMu.Lock()
	defer p.extMu.Unlock()
	if p.extCache == nil {
		p.extCache = map[string]extEntry{}
	}
	for v, pv := range p.Versions {
		if e, ok := p.extCache[v]; ok && time.Since(e.at) < 10*time.Minute {
			out[v] = e.list
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		b, err := run(ctx, pv.TestCmd[0], "-m")
		cancel()
		if err != nil {
			out[v] = []string{}
			continue
		}
		list := ParseModules(string(b))
		p.extCache[v] = extEntry{list, time.Now()}
		out[v] = list
	}
	return out
}

// ParseModules turns `php -m` output into a sorted, de-duplicated list.
func ParseModules(s string) []string {
	seen := map[string]bool{}
	list := []string{}
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "[") {
			continue
		}
		k := strings.ToLower(l)
		if !seen[k] {
			seen[k] = true
			list = append(list, k)
		}
	}
	sort.Strings(list)
	return list
}

// DetectPHP finds every installed PHP-FPM version under etc/php.
func DetectPHP(etc string) map[string]PHPVersion {
	out := map[string]PHPVersion{}
	dirs, _ := filepath.Glob(filepath.Join(etc, "php", "*", "fpm", "pool.d"))
	for _, d := range dirs {
		v := filepath.Base(filepath.Dir(filepath.Dir(d)))
		if phpVersionRe.MatchString(v) {
			out[v] = PHPVersion{Version: v, PoolDir: d, Service: "php" + v + "-fpm", TestCmd: []string{"php-fpm" + v, "-t"}}
		}
	}
	return out
}

func (p *PHP) List() []string {
	if p == nil {
		return []string{}
	}
	out := make([]string, 0, len(p.Versions))
	for v := range p.Versions {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return versionLess(out[i], out[j]) })
	return out
}

func versionLess(a, b string) bool {
	pa, pb := strings.SplitN(a, ".", 2), strings.SplitN(b, ".", 2)
	if pa[0] != pb[0] {
		return pa[0] < pb[0]
	}
	return len(pa[1]) < len(pb[1]) || (len(pa[1]) == len(pb[1]) && pa[1] < pb[1])
}

func (p *PHP) validate(version string) (PHPVersion, error) {
	if p == nil || len(p.Versions) == 0 {
		return PHPVersion{}, invalid("PHP is not available on this server (no PHP-FPM installed)")
	}
	v, ok := p.Versions[version]
	if !ok {
		return PHPVersion{}, invalid("PHP " + quote(version) + " is not installed; available: " + strings.Join(p.List(), ", "))
	}
	return v, nil
}

// PHPSettings are a site's PHP limits. Zero values mean the defaults.
type PHPSettings struct {
	MemoryMB    int `json:"memory_mb"`         // memory_limit (hard: php_admin_value)
	UploadMB    int `json:"upload_mb"`         // upload_max_filesize; post_max_size and the web server's body limit follow
	MaxExecSec  int `json:"max_execution_sec"` // max_execution_time; FPM and proxy timeouts follow
	MaxChildren int `json:"max_children"`      // 0 = the server's --php-max-children
}

var DefaultPHPSettings = PHPSettings{MemoryMB: 256, UploadMB: 64, MaxExecSec: 60}

func (s PHPSettings) WithDefaults() PHPSettings {
	if s.MemoryMB == 0 {
		s.MemoryMB = DefaultPHPSettings.MemoryMB
	}
	if s.UploadMB == 0 {
		s.UploadMB = DefaultPHPSettings.UploadMB
	}
	if s.MaxExecSec == 0 {
		s.MaxExecSec = DefaultPHPSettings.MaxExecSec
	}
	return s
}

func (s PHPSettings) Validate() error {
	switch {
	case s.MemoryMB != 0 && (s.MemoryMB < 32 || s.MemoryMB > 4096):
		return invalid("memory limit must be 32-4096 MB")
	case s.UploadMB != 0 && (s.UploadMB < 1 || s.UploadMB > 2048):
		return invalid("upload size must be 1-2048 MB")
	case s.MaxExecSec != 0 && (s.MaxExecSec < 5 || s.MaxExecSec > 3600):
		return invalid("max execution time must be 5-3600 seconds")
	case s.MaxChildren < 0 || s.MaxChildren > 200:
		return invalid("max PHP workers must be 1-200 (0 = server default)")
	}
	return nil
}

// PostMB leaves room for the multipart overhead around an upload of UploadMB.
func (s PHPSettings) PostMB() int { return s.UploadMB + 8 }

// TimeoutSec: FPM and the web server wait a little longer than PHP itself,
// so a script hitting max_execution_time gets PHP's error, not a 504.
func (s PHPSettings) TimeoutSec() int { return s.MaxExecSec + 30 }

// Pool file names carry a prefix so mycpanel never touches www.conf or
// hand-made pools. One pool per site, so each site has its own limits.
// distroPoolFile is where agents 0.8-0.10 put a site's pool, inside the
// distribution's shared master.
func (p *PHP) distroPoolFile(v PHPVersion, domain string) string {
	return filepath.Join(v.PoolDir, "mycpanel-"+domain+".conf")
}

func (p *PHP) socket(v PHPVersion, domain string) string {
	return filepath.Join(p.SocketDir, "php"+v.Version+"-fpm-mycpanel-"+domain+".sock")
}

// legacyPoolFile is the per-owner pool of agents before 0.8 (user names
// never contain dots, domains always do, so the names cannot collide).
func (p *PHP) legacyPoolFile(v PHPVersion, user string) string {
	return filepath.Join(v.PoolDir, "mycpanel-"+user+".conf")
}

var poolTmpl = template.Must(template.New("pool").Parse(`; managed-by: mycpanel - do not edit, changes are overwritten
; PHP ini syntax: only semicolons start comments here
; One pool per site, running as the site owner: isolated from other owners,
; with this site's own limits.
[{{.Domain}}]
user = {{.User}}
group = {{.User}}
listen = {{.Socket}}
listen.owner = {{.User}}
listen.group = {{.WebGroup}}
listen.mode = 0660

; ondemand: no idle workers, so many small sites cost almost no memory.
pm = ondemand
pm.max_children = {{.MaxChildren}}
pm.process_idle_timeout = 10s
; recycle workers to contain memory leaks in long-running apps
pm.max_requests = 500

; hard stop a little after max_execution_time (which ignores time spent
; waiting on the database or network)
request_terminate_timeout = {{.S.TimeoutSec}}s
request_slowlog_timeout = 5s
slowlog = {{.LogDir}}/php-slow.log
catch_workers_output = yes

php_admin_value[memory_limit] = {{.S.MemoryMB}}M
php_admin_value[upload_max_filesize] = {{.S.UploadMB}}M
php_admin_value[post_max_size] = {{.S.PostMB}}M
; php_value: the app may lower or raise it; request_terminate_timeout caps it
php_value[max_execution_time] = {{.S.MaxExecSec}}
php_admin_value[error_log] = {{.LogDir}}/php-error.log
php_admin_flag[log_errors] = on
php_admin_flag[display_errors] = off
; mail sent with mail() names the script that sent it (to trace abuse)
php_admin_flag[mail.add_x_header] = on
; confine scripts to the owner's home and PHP's shared libraries
php_admin_value[open_basedir] = {{.Home}}:/usr/share/php
php_admin_value[upload_tmp_dir] = {{.Home}}/tmp
php_admin_value[sys_temp_dir] = {{.Home}}/tmp
php_admin_value[session.save_path] = {{.Home}}/tmp
php_admin_flag[opcache.enable] = on
php_admin_value[realpath_cache_size] = 4096K
php_admin_value[realpath_cache_ttl] = 600
`))

func (p *PHP) renderPool(v PHPVersion, domain, user, home, logDir string, s PHPSettings) (string, error) {
	s = s.WithDefaults()
	children := p.MaxChildren
	if s.MaxChildren > 0 {
		children = s.MaxChildren
	}
	var b bytes.Buffer
	err := poolTmpl.Execute(&b, map[string]any{
		"Domain": domain, "User": user, "Socket": p.socket(v, domain), "WebGroup": p.WebGroup, "MaxChildren": children,
		"Home": home, "LogDir": logDir, "Version": v.Version, "S": s,
	})
	return b.String(), err
}

// TestFPM checks a PHP-FPM version's configuration (for pools of others,
// such as webmail's).
func TestFPM(run execx.Runner, v PHPVersion) error { return testFPM(run, v) }

// Newest is the newest installed PHP-FPM.
func (p *PHP) Newest() (PHPVersion, bool) {
	l := p.List()
	if len(l) == 0 {
		return PHPVersion{}, false
	}
	return p.Versions[l[len(l)-1]], true
}

func testFPM(run execx.Runner, v PHPVersion) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := run(ctx, v.TestCmd[0], v.TestCmd[1:]...)
	if err != nil {
		msg := strings.TrimSpace(string(out))
		var ee *execx.ExitError
		if errors.As(err, &ee) {
			msg = strings.TrimSpace(msg + "\n" + ee.Stderr)
		}
		return &ConfigTestError{Output: "php-fpm " + v.Version + ": " + msg}
	}
	return nil
}

// reloadFPM reloads a running PHP-FPM. If it is stopped, PHP sites on it
// cannot work, so that is reported rather than silently ignored.
func reloadFPM(run execx.Runner, v PHPVersion) (running bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	state, _ := run(ctx, "systemctl", "is-active", "--", v.Service+".service")
	if strings.TrimSpace(string(state)) != "active" {
		return false, nil
	}
	_, err = run(ctx, "systemctl", "reload", "--", v.Service+".service")
	return err == nil, err
}

func fileExists(p string) bool { _, err := os.Lstat(p); return err == nil }
