package domains

import (
	"fmt"
	"os"
)

// HtaccessSpec turns a site's .htaccess files on or off.
type HtaccessSpec struct {
	Domain string `json:"domain"`
	On     bool   `json:"on"`
	DryRun bool   `json:"dry_run"`
}

// SetHtaccess lets Apache read a site's .htaccess files, or stops it. The
// new configuration is tested before it is used and put back if refused.
func (m *Manager) SetHtaccess(spec HtaccessSpec) (*Result, error) {
	if spec.On && m.Web.Kind != "apache" {
		return nil, invalid(m.Web.Kind + " does not use .htaccess files: only Apache does")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, err := m.load(spec.Domain)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, notFound(spec.Domain + " is not managed by mycpanel")
	}
	res := &Result{Domain: rec.Domain, User: rec.User, PHP: rec.PHP, DocRoot: rec.DocRoot, Status: "planned"}
	if rec.Htaccess == spec.On {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	updated := *rec
	updated.Htaccess = spec.On
	conf, _ := m.confPaths(rec.Domain)
	oldConfig, err := os.ReadFile(conf)
	if err != nil {
		return nil, fmt.Errorf("reading current config: %w", err)
	}
	config, err := m.renderRecord(updated)
	if err != nil {
		return nil, err
	}
	steps := append(m.rewriteSteps(conf, config, oldConfig, res), m.recordStep(updated, *rec))
	return m.finish(res, steps, spec.DryRun, "updated")
}
