package backup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

func (f *fakeDB) CreateScratch(_ context.Context, n, _ string) error { f.exists[n] = true; return nil }
func (f *fakeDB) CountTables(_ context.Context, n string) (int, error) {
	return strings.Count(f.content[n], "\n"), nil
}

func TestVerify(t *testing.T) {
	e := newEnv(t)
	if _, err := e.m.Verify(VerifySpec{Domain: "shop.test", Destination: "local"}); domains.KindOf(err) != domains.KindNotFound {
		t.Fatalf("no backup: %v", err)
	}
	old, err := e.m.Backup(BackupSpec{Domain: "shop.test", Destination: "local"})
	if err != nil {
		t.Fatal(err)
	}
	e.later(3600e9)
	e.db.content["shop_wp"] = "a\nb\nc\n"
	newest, err := e.m.Backup(BackupSpec{Domain: "shop.test", Destination: "local"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.m.Verify(VerifySpec{Domain: "shop.test", Destination: "local"})
	if err != nil || res.Status != "passed" || res.ID != newest.ID {
		t.Fatalf("%+v %v", res, err)
	}
	want := map[string]string{"checksums": "2 file(s)", "files": "unpacked as shop", "mysql database shop_wp": "3 table(s)"}
	for _, c := range res.Checks {
		if !c.OK || !strings.Contains(c.Detail, want[c.Item]) {
			t.Errorf("%+v", c)
		}
		delete(want, c.Item)
	}
	if len(want) != 0 {
		t.Errorf("missing checks: %v", want)
	}
	// nothing left behind, the site untouched
	if m, _ := filepath.Glob(filepath.Join(filepath.Dir(e.site), ".shop.test.verify-*")); len(m) != 0 {
		t.Errorf("scratch folder left: %v", m)
	}
	for n := range e.db.exists {
		if strings.HasPrefix(n, "mcv_") {
			t.Errorf("scratch database left: %s", n)
		}
	}
	if read(t, filepath.Join(e.site, "public_html/public/index.php")) != "<?php echo 'v1';" || e.db.content["shop_wp"] != "a\nb\nc\n" {
		t.Error("the site changed")
	}

	// a load that fails, and a damaged archive: failed checks, not errors
	e.db.failLoad = true
	res, err = e.m.Verify(VerifySpec{Domain: "shop.test", Destination: "local", ID: old.ID})
	if err != nil || res.Status != "failed" || res.ID != old.ID {
		t.Fatalf("%+v %v", res, err)
	}
	if c := res.Checks[len(res.Checks)-1]; c.OK || !strings.Contains(c.Detail, "ERROR 1064") {
		t.Errorf("%+v", c)
	}
	e.db.failLoad = false
	os.WriteFile(filepath.Join(e.m.Dir, "shop.test", newest.ID, filesName), []byte("broken"), 0o600)
	res, err = e.m.Verify(VerifySpec{Domain: "shop.test", Destination: "local"})
	if err != nil || res.Status != "failed" || len(res.Checks) != 1 || !strings.Contains(res.Checks[0].Detail, "does not match its checksum") {
		t.Fatalf("%+v %v", res, err)
	}
}
