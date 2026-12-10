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
	"text/template"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/execx"
)

var phpVersionRe = regexp.MustCompile(`^[0-9]\.[0-9]{1,2}$`)

// PHPVersion is one installed PHP-FPM (Debian/Ubuntu layout: /etc/php/X.Y/fpm).
type PHPVersion struct {
	Version string
	PoolDir string
	Service string   // php8.3-fpm
	TestCmd []string // php-fpm8.3 -t
}

// PHP holds the detected versions and pool settings.
type PHP struct {
	Versions    map[string]PHPVersion
	SocketDir   string // /run/php
	WebGroup    string // group the web server runs as (www-data): it must reach the socket
	MaxChildren int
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

// Pool file names carry a prefix so mycpanel never touches www.conf or hand-made pools.
func (p *PHP) poolFile(v PHPVersion, user string) string {
	return filepath.Join(v.PoolDir, "mycpanel-"+user+".conf")
}

func (p *PHP) socket(v PHPVersion, user string) string {
	return filepath.Join(p.SocketDir, "php"+v.Version+"-fpm-mycpanel-"+user+".sock")
}

var poolTmpl = template.Must(template.New("pool").Parse(`; managed-by: mycpanel - do not edit, changes are overwritten
; PHP ini syntax: only semicolons start comments here
; One pool per site owner: PHP runs as that user, isolated from other owners.
[{{.User}}]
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

request_terminate_timeout = 300s
request_slowlog_timeout = 5s
slowlog = {{.Home}}/logs/php{{.Version}}-slow.log
catch_workers_output = yes

php_admin_value[error_log] = {{.Home}}/logs/php{{.Version}}-error.log
php_admin_flag[log_errors] = on
php_admin_flag[display_errors] = off
; confine scripts to the owner's home and PHP's shared libraries
php_admin_value[open_basedir] = {{.Home}}:/usr/share/php
php_admin_value[upload_tmp_dir] = {{.Home}}/tmp
php_admin_value[sys_temp_dir] = {{.Home}}/tmp
php_admin_value[session.save_path] = {{.Home}}/tmp
php_admin_flag[opcache.enable] = on
php_admin_value[realpath_cache_size] = 4096K
php_admin_value[realpath_cache_ttl] = 600
`))

func (p *PHP) renderPool(v PHPVersion, user, home string) (string, error) {
	var b bytes.Buffer
	err := poolTmpl.Execute(&b, map[string]any{
		"User": user, "Socket": p.socket(v, user), "WebGroup": p.WebGroup, "MaxChildren": p.MaxChildren,
		"Home": home, "Version": v.Version,
	})
	return b.String(), err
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
