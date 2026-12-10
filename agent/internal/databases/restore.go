package databases

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// BackupExt is the file extension of a dump of an engine's database:
// gzipped SQL for MySQL, pg_dump's compressed custom format for PostgreSQL.
func (m *Manager) BackupExt(engine string) (string, error) {
	e, err := m.engine(engine)
	if err != nil {
		return "", err
	}
	if ext := e.DumpExt(); ext != ".sql" {
		return ext, nil
	}
	return ".sql.gz", nil
}

// Owned returns the records of owner's databases.
func (m *Manager) Owned(owner string) ([]Record, error) {
	recs, err := m.List()
	var out []Record
	for _, r := range recs {
		if r.Owner == owner {
			out = append(out, r)
		}
	}
	return out, err
}

// DumpTo dumps a database owner owns to path (site backups). The file is
// only created once the dump completed.
func (m *Manager) DumpTo(ctx context.Context, engine, name, owner, path string) error {
	e, err := m.engine(engine)
	if err != nil {
		return err
	}
	rec, err := m.loadFor(engine, name, owner)
	if err != nil {
		return err
	}
	return writeDump(ctx, e, rec.Name, path)
}

func (m *Manager) loadFor(engine, name, owner string) (*Record, error) {
	rec, err := m.load(engine, name)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, domains.NotFound(engine + " database " + name + " is not managed by mycpanel (re-create it before restoring into it)")
	}
	if rec.Owner != owner {
		return nil, domains.Invalid(engine + " database " + name + " belongs to " + rec.Owner + ", not " + owner)
	}
	return rec, nil
}

type RestoreSpec struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
	Owner  string `json:"owner"`
	// Source is a dump file written by DumpTo (verified by the caller).
	Source string `json:"source"`
	DryRun bool   `json:"dry_run"`
}

// RestoreSteps plans replacing a database's contents with a dump: a safety
// dump of the current contents first, then drop, re-create empty and load.
// If loading fails, the database is rebuilt from the safety dump. Logins,
// passwords and remote access are untouched; what a re-create loses for
// extra logins is granted again.
func (m *Manager) RestoreSteps(ctx context.Context, spec RestoreSpec) ([]mutate.Step, error) {
	e, err := m.engine(spec.Engine)
	if err != nil {
		return nil, err
	}
	rec, err := m.loadFor(spec.Engine, spec.Name, spec.Owner)
	if err != nil {
		return nil, err
	}
	if fi, err := os.Stat(spec.Source); err != nil || !fi.Mode().IsRegular() {
		return nil, domains.Invalid("dump file " + spec.Source + " is missing")
	}
	ext, _ := m.BackupExt(spec.Engine)
	safety := filepath.Join(m.BackupDir, fmt.Sprintf("%s-%s-%s%s", rec.Engine, rec.Name, m.now().UTC().Format("20060102-150405"), ext))
	load := func(path string) error {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		var r io.Reader = f
		if strings.HasSuffix(path, ".gz") {
			gz, err := gzip.NewReader(f)
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			defer gz.Close()
			r = gz
		}
		if err := e.Load(ctx, rec.Name, rec.Name, r); err != nil {
			return err
		}
		return e.Regrant(ctx, rec.Name, rec.Logins)
	}
	recreate := func() error {
		if err := e.DropDatabase(ctx, rec.Name); err != nil {
			return err
		}
		return e.CreateDatabase(ctx, rec.Name, rec.Name)
	}
	exists, err := e.DatabaseExists(ctx, rec.Name)
	if err != nil {
		return nil, err
	}
	var steps []mutate.Step
	if exists {
		steps = append(steps, mutate.Step{
			Desc: "dump the current " + rec.Name + " to " + safety + " (the way back)",
			Do: func() error {
				if err := os.MkdirAll(m.BackupDir, 0o700); err != nil {
					return err
				}
				return writeDump(ctx, e, rec.Name, safety)
			},
		})
	}
	steps = append(steps,
		mutate.Step{
			Desc: "drop and re-create " + rec.Name + " empty (disconnects open sessions)",
			Do:   recreate,
			Undo: func() error {
				if err := recreate(); err != nil || !exists {
					return err
				}
				return load(safety)
			},
		},
		mutate.Step{
			Desc: "load the backup into " + rec.Name,
			Do:   func() error { return load(spec.Source) },
		},
	)
	if exists {
		steps = append(steps, mutate.Step{
			Desc: "keep the newest " + fmt.Sprint(keepDumps) + " safety dumps of " + rec.Name,
			Do:   func() error { return m.prune(rec) },
		})
	}
	return steps, nil
}

// Lock serialises database changes with the caller's own (a restore holds
// it across its steps).
func (m *Manager) Lock() func() {
	m.mu.Lock()
	return m.mu.Unlock
}

// RestoreTimeout bounds one restore's statements and loads.
func (m *Manager) RestoreContext() (context.Context, context.CancelFunc) {
	return m.ctx(m.DumpTimeout, 2*time.Hour)
}
