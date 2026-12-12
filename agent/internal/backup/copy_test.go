package backup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/databases"
	"github.com/sadorect/mycpanel/agent/internal/domains"
)

// withStaging adds staging.shop.test (same account) and its database.
func withStaging(t *testing.T, e *env) string {
	t.Helper()
	b, _ := json.Marshal(domains.Record{Domain: "staging.shop.test", User: "shop", PHP: "8.3", WebDir: "public"})
	os.WriteFile(filepath.Join(e.m.Sites.StateDir, "staging.shop.test.json"), b, 0o600)
	dir := filepath.Join(e.root, "home", "shop", "domains", "staging.shop.test")
	for p, body := range map[string]string{
		"public_html/public/index.php": "<?php echo 'staging';",
		"public_html/.env":             "DB_DATABASE=shop_wp_stg\nDB_PASSWORD=staging-secret",
		"logs/access.log":              "staging log\n",
	} {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755)
		os.WriteFile(filepath.Join(dir, p), []byte(body), 0o640)
	}
	rb, _ := json.Marshal(databases.Record{Engine: "mysql", Name: "shop_wp_stg", Owner: "shop"})
	os.WriteFile(filepath.Join(e.m.DBs.StateDir, "mysql", "shop_wp_stg.json"), rb, 0o600)
	e.db.exists["shop_wp_stg"] = true
	e.db.content["shop_wp_stg"] = "old staging rows\n"
	e.db.content["shop_wp"] = "INSERT INTO `wp_options` VALUES (1,'siteurl','https://shop.test'),(2,'w','a:1:{s:1:\\\"u\\\";s:19:\\\"https://shop.test/x\\\";}');\n"
	return dir
}

func TestCopyToStagingAndBack(t *testing.T) {
	e := newEnv(t)
	stg := withStaging(t, e)
	spec := CopySpec{From: "shop.test", To: "staging.shop.test", Files: true,
		Databases: []DBCopy{{"mysql", "shop_wp", "shop_wp_stg"}}, Hosts: stagingHosts, DryRun: true}

	plan, err := e.m.Copy(spec)
	if err != nil || plan.Status != "planned" || len(plan.Databases) != 1 || !strings.Contains(strings.Join(plan.Steps, "\n"), "rewrite addresses") {
		t.Fatalf("%+v %v", plan, err)
	}
	if read(t, filepath.Join(stg, "public_html/public/index.php")) != "<?php echo 'staging';" || e.db.content["shop_wp_stg"] != "old staging rows\n" {
		t.Fatal("the dry run changed something")
	}

	spec.DryRun = false
	res, err := e.m.Copy(spec)
	if err != nil || res.Status != "copied" {
		t.Fatalf("%+v %v", res, err)
	}
	if got := read(t, filepath.Join(stg, "public_html/public/index.php")); got != "<?php echo 'v1';" {
		t.Errorf("files not copied: %q", got)
	}
	if got := read(t, filepath.Join(stg, "logs/access.log")); got != "staging log\n" {
		t.Errorf("staging's own logs replaced: %q", got)
	}
	if l, _ := os.Readlink(filepath.Join(stg, "public_html/link.php")); l != "public/index.php" {
		t.Errorf("link: %q", l)
	}
	if want := "INSERT INTO `wp_options` VALUES (1,'siteurl','https://staging.shop.test'),(2,'w','a:1:{s:1:\\\"u\\\";s:27:\\\"https://staging.shop.test/x\\\";}');\n"; e.db.content["shop_wp_stg"] != want {
		t.Errorf("database:\n%s", e.db.content["shop_wp_stg"])
	}
	if e.db.content["shop_wp"] == e.db.content["shop_wp_stg"] || !strings.Contains(e.db.content["shop_wp"], "'https://shop.test'") {
		t.Error("the live database changed")
	}
	if res.SafetyCopy == "" || read(t, filepath.Join(res.SafetyCopy, "public_html/public/index.php")) != "<?php echo 'staging';" {
		t.Errorf("no safety copy: %q", res.SafetyCopy)
	}
	safety, _ := filepath.Glob(filepath.Join(e.m.DBs.BackupDir, "mysql-shop_wp_stg-*"))
	if len(safety) != 1 {
		t.Errorf("safety dumps: %v", safety)
	}

	// work on staging, then push it back, keeping the live config
	os.WriteFile(filepath.Join(stg, "public_html/public/index.php"), []byte("<?php echo 'v2';"), 0o640)
	os.WriteFile(filepath.Join(stg, "public_html/.env"), []byte("DB_DATABASE=shop_wp_stg"), 0o640)
	os.WriteFile(filepath.Join(stg, "public_html/stg-only.php"), []byte("x"), 0o640)
	e.later(3600e9)
	back, err := e.m.Copy(CopySpec{From: "staging.shop.test", To: "shop.test", Files: true, KeepFiles: []string{"public_html/.env", "public_html/missing.ini"},
		Databases: []DBCopy{{"mysql", "shop_wp_stg", "shop_wp"}}, Hosts: []HostPair{{"staging.shop.test", "shop.test"}}})
	if err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(e.site, "public_html/public/index.php")) != "<?php echo 'v2';" || !exists(filepath.Join(e.site, "public_html/stg-only.php")) {
		t.Error("staging files not pushed")
	}
	if got := read(t, filepath.Join(e.site, "public_html/.env")); got != "APP_KEY=one" {
		t.Errorf("live config not kept: %q", got)
	}
	if !strings.Contains(e.db.content["shop_wp"], "'https://shop.test'") || !strings.Contains(e.db.content["shop_wp"], `s:19:\"https://shop.test/x\"`) {
		t.Errorf("pushed database:\n%s", e.db.content["shop_wp"])
	}
	if read(t, filepath.Join(e.site, "logs/access.log")) != "GET / 200\n" {
		t.Error("live logs replaced")
	}
	if back.SafetyCopy == "" || read(t, filepath.Join(back.SafetyCopy, "public_html/public/index.php")) != "<?php echo 'v1';" {
		t.Error("the live files before the push are not kept")
	}
}

func TestCopyRollsBackWhenLoadingFails(t *testing.T) {
	e := newEnv(t)
	stg := withStaging(t, e)
	e.db.failLoad = true
	_, err := e.m.Copy(CopySpec{From: "shop.test", To: "staging.shop.test", Files: true, Databases: []DBCopy{{"mysql", "shop_wp", "shop_wp_stg"}}})
	if err == nil {
		t.Fatal("a failed load went through")
	}
	if read(t, filepath.Join(stg, "public_html/public/index.php")) != "<?php echo 'staging';" {
		t.Error("the file swap was not undone")
	}
	if m, _ := filepath.Glob(filepath.Join(filepath.Dir(stg), ".staging.shop.test.*")); len(m) != 0 {
		t.Errorf("leftovers: %v", m)
	}
}

func TestCopyRefusals(t *testing.T) {
	e := newEnv(t)
	withStaging(t, e)
	b, _ := json.Marshal(domains.Record{Domain: "other.test", User: "other"})
	os.WriteFile(filepath.Join(e.m.Sites.StateDir, "other.test.json"), b, 0o600)
	rb, _ := json.Marshal(databases.Record{Engine: "mysql", Name: "other_db", Owner: "other"})
	os.WriteFile(filepath.Join(e.m.DBs.StateDir, "mysql", "other_db.json"), rb, 0o600)

	for name, spec := range map[string]CopySpec{
		"itself":        {From: "shop.test", To: "shop.test", Files: true},
		"other account": {From: "shop.test", To: "other.test", Files: true},
		"nothing":       {From: "shop.test", To: "staging.shop.test"},
		"same database": {From: "shop.test", To: "staging.shop.test", Databases: []DBCopy{{"mysql", "shop_wp", "shop_wp"}}},
		"foreign db":    {From: "shop.test", To: "staging.shop.test", Databases: []DBCopy{{"mysql", "shop_wp", "other_db"}}},
		"twice":         {From: "shop.test", To: "staging.shop.test", Databases: []DBCopy{{"mysql", "shop_wp", "shop_wp_stg"}, {"mysql", "shop_wp_stg", "shop_wp"}}},
		"bad host":      {From: "shop.test", To: "staging.shop.test", Files: true, Hosts: []HostPair{{"shop.test", "evil test"}}},
		"keep outside":  {From: "shop.test", To: "staging.shop.test", Files: true, KeepFiles: []string{"../../.ssh/authorized_keys"}},
		"keep logs":     {From: "shop.test", To: "staging.shop.test", Files: true, KeepFiles: []string{"logs/access.log"}},
		"keep absolute": {From: "shop.test", To: "staging.shop.test", Files: true, KeepFiles: []string{"/etc/passwd"}},
	} {
		spec.DryRun = true
		if _, err := e.m.Copy(spec); domains.KindOf(err) != domains.KindInvalid {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a site deployed from Git: databases only
	os.RemoveAll(filepath.Join(e.site, "public_html"))
	os.MkdirAll(filepath.Join(e.site, "deploy/releases/r1"), 0o755)
	os.Symlink("../deploy/releases/r1", filepath.Join(e.site, "public_html"))
	if _, err := e.m.Copy(CopySpec{From: "shop.test", To: "staging.shop.test", Files: true, DryRun: true}); err == nil || !strings.Contains(err.Error(), "Git") {
		t.Errorf("git site: %v", err)
	}
	if _, err := e.m.Copy(CopySpec{From: "shop.test", To: "staging.shop.test", Databases: []DBCopy{{"mysql", "shop_wp", "shop_wp_stg"}}, DryRun: true}); err != nil {
		t.Errorf("git site, databases: %v", err)
	}
}
