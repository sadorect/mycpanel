package domains

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// Proxy sends a path of a site to an app process listening on
// 127.0.0.1:Port (see the apps package). Path "/" hands the whole site to
// the app; another path ("/app" for Laravel Reverb) only that path and
// what is below it, while the site's files and PHP serve the rest.
// WebSocket upgrades pass through.
type Proxy struct {
	Path string `json:"path"`
	Port int    `json:"port"`
	App  string `json:"app"`
}

var proxyPathRe = regexp.MustCompile(`^/([a-z0-9._-]+(/[a-z0-9._-]+)*)?$`)

// NormalizeProxies checks and sorts a site's proxies (longest path first).
func NormalizeProxies(ps []Proxy) ([]Proxy, error) {
	seen := map[string]bool{}
	var out []Proxy
	for _, p := range ps {
		p.Path = strings.TrimRight(strings.ToLower(strings.TrimSpace(p.Path)), "/")
		if p.Path == "" {
			p.Path = "/"
		}
		if !proxyPathRe.MatchString(p.Path) || len(p.Path) > 100 || strings.Contains(p.Path, "..") {
			return nil, invalid(fmt.Sprintf("%q is not a path for an app (/ or something like /app or /api/v2)", p.Path))
		}
		if p.Path == "/.well-known" || strings.HasPrefix(p.Path, "/.well-known/") {
			return nil, invalid("/.well-known is kept for certificate checks")
		}
		if p.Port < 1024 || p.Port > 65535 {
			return nil, invalid(fmt.Sprintf("an app's port is 1024-65535, not %d", p.Port))
		}
		if seen[p.Path] {
			return nil, conflict("two apps want " + p.Path)
		}
		seen[p.Path] = true
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i].Path) != len(out[j].Path) {
			return len(out[i].Path) > len(out[j].Path)
		}
		return out[i].Path < out[j].Path
	})
	return out, nil
}

// CheckProxySupport makes sure Apache can proxy to apps (nginx always can).
func (w *WebServer) CheckProxySupport(run func(ctx context.Context, name string, args ...string) ([]byte, error)) error {
	if w.Kind != "apache" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := run(ctx, "apache2ctl", "-M")
	if err != nil && len(out) == 0 {
		return fmt.Errorf("could not list Apache modules: %w", err)
	}
	var missing []string
	for _, mod := range []string{"proxy_module", "proxy_http_module", "headers_module"} {
		if !strings.Contains(string(out), mod) {
			missing = append(missing, mod)
		}
	}
	if len(missing) > 0 {
		return invalid("Apache cannot pass requests to apps until these modules are enabled: " + strings.Join(missing, ", ") +
			" (run: a2enmod proxy proxy_http headers && systemctl restart apache2)")
	}
	return nil
}

// ProxyChange sets the paths of a site that go to apps. Before and After
// are the caller's own steps (an app's unit), applied with the vhost
// rewrite as one change: under the site's lock, rolled back together.
type ProxyChange struct {
	Domain        string
	Proxies       []Proxy
	DryRun        bool
	Before, After []mutate.Step
}

// SetProxies replaces the paths of a site that go to apps.
func (m *Manager) SetProxies(c ProxyChange) (*Result, error) {
	ps, err := NormalizeProxies(c.Proxies)
	if err != nil {
		return nil, err
	}
	if len(ps) > 0 {
		if err := m.Web.CheckProxySupport(m.Run); err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, err := m.load(c.Domain)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, notFound(c.Domain + " is not managed by mycpanel")
	}
	if rec.Rules != nil {
		if err := rulesConflict(rec.Rules.Redirects, ps); err != nil {
			return nil, err
		}
	}
	res := &Result{Domain: rec.Domain, User: rec.User, PHP: rec.PHP, DocRoot: rec.DocRoot, Status: "planned"}
	var steps []mutate.Step
	changed := fmt.Sprint(ps) != fmt.Sprint(rec.Proxies)
	if changed || len(ps) > 0 {
		updated := *rec
		updated.Proxies = ps
		conf, _ := m.confPaths(rec.Domain)
		oldConfig, err := os.ReadFile(conf)
		if err != nil {
			return nil, fmt.Errorf("reading current config: %w", err)
		}
		config, err := m.renderRecord(updated)
		if err != nil {
			return nil, err
		}
		// also when only the config is out of date: written by an older agent
		if changed || string(oldConfig) != config {
			steps = m.rewriteSteps(conf, config, oldConfig, res)
		}
		if changed {
			steps = append(steps, m.recordStep(updated, *rec))
		}
	}
	steps = append(append(append([]mutate.Step{}, c.Before...), steps...), c.After...)
	if len(steps) == 0 {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	return m.finish(res, steps, c.DryRun, "updated")
}
