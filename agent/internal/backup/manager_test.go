package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/databases"
	"github.com/sadorect/mycpanel/agent/internal/domains"
)

// fakeDB implements just what backups and restores call.
type fakeDB struct {
	databases.Engine
	content  map[string]string
	exists   map[string]bool
	failLoad bool
}

func (f *fakeDB) Kind() string    { return "mysql" }
func (f *fakeDB) DumpExt() string { return ".sql" }
func (f *fakeDB) Sizes(context.Context) (map[string]int64, error) {
	return map[string]int64{"shop_wp": 2048}, nil
}
func (f *fakeDB) DatabaseExists(_ context.Context, n string) (bool, error) { return f.exists[n], nil }
func (f *fakeDB) DropDatabase(_ context.Context, n string) error {
	delete(f.exists, n)
	f.content[n] = ""
	return nil
}
func (f *fakeDB) CreateDatabase(_ context.Context, n, _ string) error      { f.exists[n] = true; return nil }
func (f *fakeDB) Regrant(context.Context, string, []databases.Login) error { return nil }
func (f *fakeDB) Dump(_ context.Context, n string, w io.Writer) error {
	_, err := io.WriteString(w, f.content[n])
	return err
}
func (f *fakeDB) Load(_ context.Context, n, _ string, r io.Reader) error {
	if f.failLoad {
		return &databases.SQLError{Msg: "ERROR 1064"}
	}
	b, _ := io.ReadAll(r)
	f.content[n] = string(b)
	return nil
}

type env struct {
	m     *Manager
	db    *fakeDB
	site  string
	root  string
	clock *time.Time
}

func newEnv(t *testing.T) *env {
	t.Helper()
	root := t.TempDir()
	sites := &domains.Manager{HomeBase: filepath.Join(root, "home"), StateDir: filepath.Join(root, "state", "domains"),
		Users: &domains.SandboxUsers{File: filepath.Join(root, "passwd"), HomeBase: filepath.Join(root, "home")}}
	os.MkdirAll(sites.StateDir, 0o700)
	b, _ := json.Marshal(domains.Record{Domain: "shop.test", User: "shop", PHP: "8.3", WebDir: "public"})
	os.WriteFile(filepath.Join(sites.StateDir, "shop.test.json"), b, 0o600)
	site := filepath.Join(root, "home", "shop", "domains", "shop.test")
	for p, body := range map[string]string{
		"public_html/public/index.php": "<?php echo 'v1';",
		"public_html/.env":             "APP_KEY=one",
		"logs/access.log":              "GET / 200\n",
	} {
		os.MkdirAll(filepath.Dir(filepath.Join(site, p)), 0o755)
		os.WriteFile(filepath.Join(site, p), []byte(body), 0o640)
	}
	os.Symlink("public/index.php", filepath.Join(site, "public_html", "link.php"))

	db := &fakeDB{content: map[string]string{"shop_wp": "rows v1\n"}, exists: map[string]bool{"shop_wp": true}}
	dbm := &databases.Manager{Engines: map[string]databases.Engine{"mysql": db}, StateDir: filepath.Join(root, "state", "databases"), BackupDir: filepath.Join(root, "dbsafety")}
	os.MkdirAll(filepath.Join(dbm.StateDir, "mysql"), 0o700)
	rb, _ := json.Marshal(databases.Record{Engine: "mysql", Name: "shop_wp", Owner: "shop"})
	os.WriteFile(filepath.Join(dbm.StateDir, "mysql", "shop_wp.json"), rb, 0o600)

	clock := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
	m := &Manager{Sites: sites, DBs: dbm, Dir: filepath.Join(root, "backups"), ConfigPath: filepath.Join(root, "state", "backup-s3.json"),
		AsUser: func(_ string, argv []string) []string { return argv }, Agent: "test",
		Now: func() time.Time { clock = clock.Add(time.Second); return clock }}
	return &env{m: m, db: db, site: site, root: root, clock: &clock}
}

func (e *env) later(d time.Duration) { *e.clock = e.clock.Add(d) }

func read(t *testing.T, p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestBackupAndRestoreLocal(t *testing.T) {
	e := newEnv(t)
	plan, err := e.m.Backup(BackupSpec{Domain: "shop.test", Destination: "local", DryRun: true})
	if err != nil || plan.Status != "planned" || plan.EstimatedBytes != int64(len("<?php echo 'v1';")+len("APP_KEY=one"))+2048 {
		t.Fatalf("%+v %v", plan, err)
	}
	if exists(e.m.Dir) {
		t.Fatal("dry run wrote something")
	}
	res, err := e.m.Backup(BackupSpec{Domain: "shop.test", Destination: "local", Keep: 3})
	if err != nil {
		t.Fatal(err)
	}
	mf := res.Manifest
	if mf.Files == nil || len(mf.Databases) != 1 || mf.Databases[0].File != "db-mysql-shop_wp.sql.gz" || len(mf.Files.SHA256) != 64 {
		t.Fatalf("manifest %+v", mf)
	}
	// logs are not in the archive
	names := tarNames(t, filepath.Join(e.m.Dir, "shop.test", res.ID, filesName))
	if strings.Contains(names, "logs") || !strings.Contains(names, "./public_html/public/index.php") || !strings.Contains(names, "./public_html/link.php") {
		t.Errorf("archive: %s", names)
	}

	// the site changes
	os.WriteFile(filepath.Join(e.site, "public_html/public/index.php"), []byte("<?php echo 'v2';"), 0o640)
	os.WriteFile(filepath.Join(e.site, "public_html/new.txt"), []byte("added later"), 0o640)
	os.WriteFile(filepath.Join(e.site, "logs/access.log"), []byte("GET / 200\nGET /x 404\n"), 0o640)
	e.db.content["shop_wp"] = "rows v2\n"

	dry, err := e.m.Restore(RestoreSpec{Domain: "shop.test", ID: res.ID, Destination: "local", Files: true, Databases: []DBRef{{"mysql", "shop_wp"}}, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if dry.Archive.Files != 2 || !dry.Archive.HasWebDir || len(dry.Databases) != 1 || len(dry.Warnings) != 0 {
		t.Errorf("dry run %+v %+v", dry, dry.Archive)
	}
	if read(t, filepath.Join(e.site, "public_html/public/index.php")) != "<?php echo 'v2';" {
		t.Fatal("dry run restored files")
	}
	done, err := e.m.Restore(RestoreSpec{Domain: "shop.test", ID: res.ID, Destination: "local", Files: true, Databases: []DBRef{{"mysql", "shop_wp"}}})
	if err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(e.site, "public_html/public/index.php")) != "<?php echo 'v1';" || exists(filepath.Join(e.site, "public_html/new.txt")) {
		t.Error("files not restored exactly")
	}
	if l, _ := os.Readlink(filepath.Join(e.site, "public_html/link.php")); l != "public/index.php" {
		t.Errorf("symlink %q", l)
	}
	if read(t, filepath.Join(e.site, "logs/access.log")) != "GET / 200\nGET /x 404\n" {
		t.Error("live logs must stay")
	}
	if read(t, filepath.Join(done.SafetyCopy, "public_html/new.txt")) != "added later" {
		t.Error("safety copy missing")
	}
	if e.db.content["shop_wp"] != "rows v1\n" {
		t.Errorf("database holds %q", e.db.content["shop_wp"])
	}

	// a second restore drops the older safety copy
	e.later(time.Minute)
	again, err := e.m.Restore(RestoreSpec{Domain: "shop.test", ID: res.ID, Destination: "local", Files: true})
	if err != nil {
		t.Fatal(err)
	}
	if exists(done.SafetyCopy) || !exists(again.SafetyCopy) {
		t.Error("only the newest safety copy is kept")
	}
}

func TestFailedDatabaseLoadUndoesTheFileSwap(t *testing.T) {
	e := newEnv(t)
	res, err := e.m.Backup(BackupSpec{Domain: "shop.test", Destination: "local"})
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(e.site, "public_html/public/index.php"), []byte("<?php echo 'v2';"), 0o640)
	e.db.content["shop_wp"] = "rows v2\n"
	e.db.failLoad = true
	if _, err := e.m.Restore(RestoreSpec{Domain: "shop.test", ID: res.ID, Destination: "local", Files: true, Databases: []DBRef{{"mysql", "shop_wp"}}}); err == nil {
		t.Fatal("expected failure")
	}
	if read(t, filepath.Join(e.site, "public_html/public/index.php")) != "<?php echo 'v2';" {
		t.Error("files must be back to what they were")
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(e.site), ".shop.test.*"))
	if len(left) != 0 {
		t.Errorf("leftovers: %v", left)
	}
}

func TestRetentionAndTampering(t *testing.T) {
	e := newEnv(t)
	var ids []string
	for i := 0; i < 4; i++ {
		e.later(time.Hour)
		res, err := e.m.Backup(BackupSpec{Domain: "shop.test", Destination: "local", Keep: 2})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, res.ID)
	}
	list, err := e.m.List("shop.test", "local")
	if err != nil || len(list) != 2 || list[0].ID != ids[3] || list[1].ID != ids[2] {
		t.Fatalf("kept %v (made %v) %v", list, ids, err)
	}
	// an interrupted backup (no manifest) is cleaned up by the next one
	os.MkdirAll(filepath.Join(e.m.Dir, "shop.test", "20261201-000000"), 0o700)
	os.WriteFile(filepath.Join(e.m.Dir, "shop.test", "20261201-000000", filesName), []byte("partial"), 0o600)
	e.later(time.Hour)
	e.m.Backup(BackupSpec{Domain: "shop.test", Destination: "local", Keep: 2})
	if exists(filepath.Join(e.m.Dir, "shop.test", "20261201-000000")) {
		t.Error("incomplete backup left behind")
	}

	// a damaged file is refused before anything changes
	f := filepath.Join(e.m.Dir, "shop.test", ids[3], filesName)
	b, _ := os.ReadFile(f)
	b[len(b)/2] ^= 0xff
	os.WriteFile(f, b, 0o600)
	if _, err := e.m.Restore(RestoreSpec{Domain: "shop.test", ID: ids[3], Destination: "local", Files: true, DryRun: true}); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Errorf("tampered backup: %v", err)
	}
	if _, err := e.m.Restore(RestoreSpec{Domain: "shop.test", ID: "../../etc", Destination: "local", Files: true}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("bad id: %v", err)
	}
	if err := e.m.Delete("shop.test", ids[3], "local"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Restore(RestoreSpec{Domain: "shop.test", ID: ids[3], Destination: "local", Files: true}); domains.KindOf(err) != domains.KindNotFound {
		t.Errorf("deleted backup: %v", err)
	}
}

func TestArchiveInspectionRefusesEscapes(t *testing.T) {
	dir := t.TempDir()
	for name, hdr := range map[string]*tar.Header{
		"abs":    {Name: "/etc/passwd", Typeflag: tar.TypeReg},
		"dotdot": {Name: "./a/../../x", Typeflag: tar.TypeReg},
		"link":   {Name: "./h", Linkname: "../../etc/shadow", Typeflag: tar.TypeLink},
		"device": {Name: "./dev", Typeflag: tar.TypeChar},
	} {
		p := filepath.Join(dir, name+".tar.gz")
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		hdr.Mode = 0o644
		tw.WriteHeader(hdr)
		tw.Close()
		gz.Close()
		os.WriteFile(p, buf.Bytes(), 0o600)
		if _, err := inspectArchive(p); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestBackupToS3AndRestoreFromIt(t *testing.T) {
	e := newEnv(t)
	f, srv := newFakeS3(t)
	f.pageSize = 1000
	e.m.newS3 = func(c S3Config) *S3 { s := NewS3(c); s.PartSize = 1 << 20; return s }
	cfg := testS3(srv).Cfg
	if _, err := e.m.SetDestination(DestinationSpec{S3: &cfg}); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(e.m.ConfigPath); fi.Mode().Perm() != 0o600 {
		t.Errorf("config mode %v", fi.Mode())
	}
	d, _ := e.m.Destinations()
	if d.S3.SecretKey != "" {
		t.Error("secret returned")
	}
	// keep the secret when only other fields change
	cfg2 := cfg
	cfg2.SecretKey, cfg2.Prefix = "", "srv1"
	if _, err := e.m.SetDestination(DestinationSpec{S3: &cfg2}); err != nil {
		t.Fatal(err)
	}
	bad := cfg
	bad.SecretKey = "wrong-wrong-wrong"
	if _, err := e.m.SetDestination(DestinationSpec{S3: &bad}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("bad credentials saved: %v", err)
	}

	res, err := e.m.Backup(BackupSpec{Domain: "shop.test", Destination: "s3"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := f.objects["srv1/shop.test/"+res.ID+"/"+manifestName]; !ok || res.Location != "s3://bkt/srv1/shop.test/"+res.ID+"/" {
		t.Fatalf("not uploaded: %v %s", keys(f.objects), res.Location)
	}
	if exists(filepath.Join(e.m.Dir, "shop.test")) {
		t.Error("an S3 backup must not stay on local disk")
	}
	os.WriteFile(filepath.Join(e.site, "public_html/public/index.php"), []byte("<?php echo 'v2';"), 0o640)
	if _, err := e.m.Restore(RestoreSpec{Domain: "shop.test", ID: res.ID, Destination: "s3", Files: true, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Restore(RestoreSpec{Domain: "shop.test", ID: res.ID, Destination: "s3", Files: true}); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(e.site, "public_html/public/index.php")) != "<?php echo 'v1';" {
		t.Error("not restored from S3")
	}
	var got bytes.Buffer
	if err := e.m.Open(context.Background(), "shop.test", res.ID, "s3", "db-mysql-shop_wp.sql.gz", func(int64) io.Writer { return &got }); err != nil || got.Len() == 0 {
		t.Errorf("download: %v", err)
	}
	if err := e.m.Open(context.Background(), "shop.test", res.ID, "s3", "../../x", func(int64) io.Writer { return &got }); domains.KindOf(err) != domains.KindNotFound {
		t.Errorf("file outside the manifest: %v", err)
	}
}

func TestOneOperationAtATime(t *testing.T) {
	e := newEnv(t)
	e.m.mu.Lock()
	defer e.m.mu.Unlock()
	_, err := e.m.Backup(BackupSpec{Domain: "shop.test", Destination: "local"})
	if domains.KindOf(err) != domains.KindConflict {
		t.Errorf("concurrent backup: %v", err)
	}
	if _, err := e.m.Backup(BackupSpec{Domain: "nope.test"}); domains.KindOf(err) != domains.KindNotFound {
		t.Errorf("unknown site: %v", err)
	}
	if _, err := e.m.Backup(BackupSpec{Domain: "shop.test", Destination: "s3", DryRun: true}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("s3 unconfigured: %v", err)
	}
	other := []DBRef{{"mysql", "other_db"}}
	if _, err := e.m.Backup(BackupSpec{Domain: "shop.test", Databases: &other, DryRun: true}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("someone else's database: %v", err)
	}
	_ = errors.New
}

func tarNames(t *testing.T, p string) string {
	f, _ := os.Open(p)
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, h.Name)
	}
	return strings.Join(names, "\n")
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestUnreadableFilesAreWarningsNotFailures(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	e := newEnv(t)
	secret := filepath.Join(e.site, "public_html", "root-only.txt")
	os.WriteFile(secret, []byte("x"), 0o000)
	res, err := e.m.Backup(BackupSpec{Domain: "shop.test", Destination: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) == 0 || !strings.Contains(strings.Join(res.Warnings, " "), "root-only.txt") {
		t.Errorf("warnings %v", res.Warnings)
	}
	if !strings.Contains(tarNames(t, filepath.Join(e.m.Dir, "shop.test", res.ID, filesName)), "index.php") {
		t.Error("the readable files must still be backed up")
	}
}
