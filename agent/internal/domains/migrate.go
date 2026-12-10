package domains

import (
	"os"
	"strings"

	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// MigrateLegacyPools moves sites from the per-owner pools of agents before
// 0.8 to per-site pools: write each site's pool, point its vhost at the new
// socket, test FPM and the web server, reload, then remove the old pools.
// One plan for everything, so a failure restores the old layout. Returns
// nil when there is nothing to migrate.
func (m *Manager) MigrateLegacyPools() (*Result, error) {
	if m.PHP == nil || len(m.PHP.Versions) == 0 {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	recs, err := m.List()
	if err != nil {
		return nil, err
	}
	res := &Result{Domain: "(all sites)", Status: "planned"}
	var steps, removals []mutate.Step
	legacy := map[string]bool{}
	for _, r := range recs {
		v, ok := m.PHP.Versions[r.PHP]
		if r.PHP == "" || !ok || fileExists(m.PHP.poolFile(v, r.User, r.Domain)) || fileExists(m.PHP.distroPoolFile(v, r.Domain)) {
			continue
		}
		ps, err := m.poolSteps(r, res)
		if err != nil {
			return nil, err
		}
		steps = append(steps, ps...)
		conf, _ := m.confPaths(r.Domain)
		old, err := os.ReadFile(conf)
		if err != nil {
			return nil, err
		}
		config, err := m.renderRecord(r)
		if err != nil {
			return nil, err
		}
		steps = append(steps, mutate.Step{
			Desc: "point " + r.Domain + " at its own PHP pool",
			Do:   func() error { return writeAtomic(conf, []byte(config), 0o644) },
			Undo: func() error { return writeAtomic(conf, old, 0o644) },
		})
		file := m.PHP.legacyPoolFile(v, r.User)
		if b, err := os.ReadFile(file); err == nil && strings.HasPrefix(string(b), poolMarker) && !legacy[file] {
			legacy[file] = true
			v, b := v, b
			removals = append(removals,
				mutate.Step{
					Desc: "remove the old shared pool " + file,
					Do:   func() error { return removeIfExists(file) },
					Undo: func() error { return writeAtomic(file, b, 0o644) },
				},
				mutate.Step{
					Desc: "test the PHP " + v.Version + " FPM configuration",
					Do:   func() error { return testFPM(m.Run, v) },
				},
				mutate.Step{
					Desc: "reload " + v.Service,
					Do:   func() error { _, err := reloadFPM(m.Run, v); return err },
				})
		}
	}
	if len(steps) == 0 {
		return nil, nil
	}
	steps = append(steps, m.webTestStep(), m.webReloadStep(res))
	steps = append(steps, removals...)
	res.Steps = mutate.Descriptions(steps)
	if err := mutate.Apply(steps); err != nil {
		return nil, err
	}
	res.Status = "updated"
	return res, nil
}
