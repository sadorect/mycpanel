package domains

import (
	"os"
	"strings"

	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// RefreshSites brings the web server and PHP configuration of every site up
// to this version of the agent (after an update). Everything is written,
// tested and reloaded as one change: a failure puts all of it back. Returns
// nil when nothing is out of date.
func (m *Manager) RefreshSites() (*Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	recs, err := m.List()
	if err != nil {
		return nil, err
	}
	res := &Result{Domain: "(all sites)", Status: "planned"}
	var steps, reloads []mutate.Step
	reloading := map[string]bool{}
	web := false
	for _, r := range recs {
		conf, _ := m.confPaths(r.Domain)
		old, err := os.ReadFile(conf)
		if err != nil || !strings.HasPrefix(strings.TrimSpace(string(old)), managedMarker) {
			continue // not enabled here, or not ours
		}
		config, err := m.renderRecord(r)
		if err != nil {
			return nil, err
		}
		var ps []mutate.Step
		v, hasPHP := PHPVersion{}, false
		if r.PHP != "" && m.PHP != nil {
			v, hasPHP = m.PHP.Versions[r.PHP]
		}
		if hasPHP {
			if ps, err = m.poolFileSteps(r, res); err != nil {
				return nil, err
			}
		}
		if string(old) == config && len(ps) == 0 {
			continue
		}
		domain, user := r.Domain, r.User
		steps = append(steps, mutate.Step{
			Desc: "create the log folder " + m.logDir(domain, user),
			Do:   func() error { return m.makeLogDir(domain, user) },
		})
		steps = append(steps, ps...)
		if key := v.Version + "/" + user; len(ps) > 0 && !reloading[key] {
			reloading[key] = true
			reloads = append(reloads, mutate.Step{
				Desc: "test and reload " + FPMUnit(v.Version, user),
				Do: func() error {
					if err := m.testAccountFPM(v, user); err != nil {
						return err
					}
					return m.applyAccountFPM(v, user)
				},
			})
		}
		if string(old) != config {
			web = true
			steps = append(steps, mutate.Step{
				Desc: "rewrite " + m.Web.Kind + " config " + conf,
				Do:   func() error { return writeAtomic(conf, []byte(config), 0o644) },
				Undo: func() error { return writeAtomic(conf, old, 0o644) },
			})
		}
	}
	if len(steps) == 0 {
		return nil, nil
	}
	steps = append(steps, reloads...)
	if web {
		steps = append(steps, m.webTestStep(), m.webReloadStep(res))
	}
	return m.finish(res, steps, false, "updated")
}
