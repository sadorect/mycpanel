package databases

import (
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

func TestDumpAndRestore(t *testing.T) {
	m, f := newManager(t)
	if _, err := m.Create(CreateSpec{Engine: "mysql", Owner: "shop", Name: "shop_wp"}); err != nil {
		t.Fatal(err)
	}
	f.content = map[string]string{"shop_wp": "rows from monday\n"}
	path := filepath.Join(t.TempDir(), "db-mysql-shop_wp.sql.gz")
	if err := m.DumpTo(context.Background(), "mysql", "shop_wp", "shop", path); err != nil {
		t.Fatal(err)
	}
	if err := m.DumpTo(context.Background(), "mysql", "shop_wp", "alice", path); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("someone else's database: %v", err)
	}
	gzf, _ := os.Open(path)
	gz, err := gzip.NewReader(gzf)
	if err != nil {
		t.Fatal("dump must be gzipped:", err)
	}
	gz.Close()
	gzf.Close()

	f.content["shop_wp"] = "rows from tuesday\n"
	steps, err := m.RestoreSteps(context.Background(), RestoreSpec{Engine: "mysql", Name: "shop_wp", Owner: "shop", Source: path})
	if err != nil {
		t.Fatal(err)
	}
	if d := strings.Join(mutate.Descriptions(steps), "\n"); !strings.Contains(d, "dump the current shop_wp") || !strings.Contains(d, "load the backup") {
		t.Errorf("plan:\n%s", d)
	}
	if err := mutate.Apply(steps); err != nil {
		t.Fatal(err)
	}
	if f.content["shop_wp"] != "rows from monday\n" {
		t.Errorf("restored %q", f.content["shop_wp"])
	}
	safety, _ := filepath.Glob(filepath.Join(m.BackupDir, "mysql-shop_wp-*.sql.gz"))
	if len(safety) != 1 {
		t.Errorf("safety dump: %v", safety)
	}
}

func TestFailedLoadRebuildsFromTheSafetyDump(t *testing.T) {
	m, f := newManager(t)
	m.Create(CreateSpec{Engine: "mysql", Owner: "shop", Name: "shop_wp"})
	f.content = map[string]string{"shop_wp": "good data\n"}
	src := filepath.Join(t.TempDir(), "x.sql")
	os.WriteFile(src, []byte("-- dump\nbroken\n"), 0o600)
	steps, err := m.RestoreSteps(context.Background(), RestoreSpec{Engine: "mysql", Name: "shop_wp", Owner: "shop", Source: src})
	if err != nil {
		t.Fatal(err)
	}
	loads := 0
	real := steps[2].Do
	steps[2].Do = func() error { loads++; real(); return &SQLError{Msg: "ERROR 1064 at line 2"} }
	if err := mutate.Apply(steps); err == nil {
		t.Fatal("expected failure")
	}
	if f.content["shop_wp"] != "good data\n" {
		t.Errorf("after rollback the database holds %q", f.content["shop_wp"])
	}
	if _, err := m.RestoreSteps(context.Background(), RestoreSpec{Engine: "mysql", Name: "nope_db", Owner: "shop", Source: src}); domains.KindOf(err) != domains.KindNotFound {
		t.Errorf("unmanaged target: %v", err)
	}
}
