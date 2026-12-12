package databases

// Integration tests against real servers. They never touch a system
// server: point them at throwaway instances, e.g.
//   MYCPANEL_TEST_MYSQL_SOCKET=/tmp/x/mysql.sock (root without password)
//   MYCPANEL_TEST_PG_HOST=/tmp/x/pg (superuser postgres trusted, everyone
//   else scram-sha-256 in pg_hba.conf)

import (
	"github.com/sadorect/mycpanel/agent/internal/mutate"

	"compress/gzip"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mysqlEngine(t *testing.T) (*MySQL, string) {
	sock := os.Getenv("MYCPANEL_TEST_MYSQL_SOCKET")
	if sock == "" {
		t.Skip("MYCPANEL_TEST_MYSQL_SOCKET not set")
	}
	return &MySQL{CLI: CLI{
		Cmd:     []string{"mysql", "--no-defaults", "-S", sock, "-u", "root", "-N", "-B"},
		DumpCmd: []string{"mysqldump", "--no-defaults", "-S", sock, "-u", "root", "--single-transaction", "--quick", "--routines", "--triggers", "--events"},
		LoadCmd: []string{"mysql", "--no-defaults", "-S", sock, "-u", "root"},
	}}, sock
}

func pgEngine(t *testing.T) (*Postgres, string) {
	host := os.Getenv("MYCPANEL_TEST_PG_HOST")
	if host == "" {
		t.Skip("MYCPANEL_TEST_PG_HOST not set")
	}
	return &Postgres{CLI: CLI{
		Cmd:     []string{"psql", "-X", "-q", "-t", "-A", "-F", "\t", "-v", "ON_ERROR_STOP=1", "-h", host, "-p", os.Getenv("MYCPANEL_TEST_PG_PORT"), "-U", "postgres", "-d", "postgres"},
		DumpCmd: []string{"pg_dump", "-Fc", "-h", host, "-p", os.Getenv("MYCPANEL_TEST_PG_PORT"), "-U", "postgres"},
		LoadCmd: []string{"pg_restore", "--no-owner", "--exit-on-error", "-h", host, "-p", os.Getenv("MYCPANEL_TEST_PG_PORT"), "-U", "postgres"},
	}}, host
}

func realManager(t *testing.T, kind string, e Engine) *Manager {
	root := t.TempDir()
	return &Manager{Engines: map[string]Engine{kind: e}, StateDir: filepath.Join(root, "state"), BackupDir: filepath.Join(root, "bak"),
		MaxConnections: 7, OwnerKnown: func(string) (bool, error) { return true, nil }}
}

// asUser runs SQL as a site's login, the way the site would connect.
func mysqlAs(sock, user, pw, db, sql string) (string, error) {
	args := []string{"--no-defaults", "-S", sock, "-u", user, "-N", "-B"}
	if db != "" {
		args = append(args, db)
	}
	cmd := exec.Command("mysql", args...)
	cmd.Env = append(os.Environ(), "MYSQL_PWD="+pw)
	cmd.Stdin = strings.NewReader(sql)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func pgAs(host, user, pw, db, sql string) (string, error) {
	cmd := exec.Command("psql", "-X", "-q", "-t", "-A", "-v", "ON_ERROR_STOP=1", "-h", host, "-p", os.Getenv("MYCPANEL_TEST_PG_PORT"), "-U", user, "-d", db, "-c", sql)
	cmd.Env = append(os.Environ(), "PGPASSWORD="+pw)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func TestMySQLForReal(t *testing.T) {
	e, sock := mysqlEngine(t)
	m := realManager(t, "mysql", e)
	ctx := context.Background()
	t.Cleanup(func() {
		e.CLI.Run(ctx, "DROP DATABASE IF EXISTS `itestXwp`; DROP DATABASE IF EXISTS `itest_wp`; DROP DATABASE IF EXISTS `other_db`; DROP USER IF EXISTS 'itest_wp'@'localhost'; DROP USER IF EXISTS 'other_db'@'localhost';")
	})

	res, err := m.Create(CreateSpec{Engine: "mysql", Owner: "itest", Name: "itest_wp"})
	if err != nil {
		t.Fatal(err)
	}
	pw := res.Password
	if out, err := mysqlAs(sock, "itest_wp", pw, "itest_wp", "CREATE TABLE posts (id INT PRIMARY KEY, title VARCHAR(50)); INSERT INTO posts VALUES (1, 'héllo ✓'); SELECT title FROM posts;"); err != nil || out != "héllo ✓" {
		t.Fatalf("site cannot use its database (utf8mb4): %v %s", err, out)
	}
	// _ is a GRANT wildcard: the grant must not cover itestXwp
	e.CLI.Run(ctx, "CREATE DATABASE `itestXwp`;")
	if out, err := mysqlAs(sock, "itest_wp", pw, "", "USE itestXwp;"); err == nil {
		t.Fatalf("grant leaked to itestXwp: %s", out)
	}
	m.Create(CreateSpec{Engine: "mysql", Owner: "other", Name: "other_db"})
	if _, err := mysqlAs(sock, "itest_wp", pw, "", "USE other_db;"); err == nil {
		t.Fatal("login reached another owner's database")
	}
	if n, _ := e.one(ctx, "SELECT max_user_connections FROM mysql.user WHERE User='itest_wp';"); n != "7" {
		t.Errorf("connection cap %q", n)
	}
	if _, err := mysqlAs(sock, "itest_wp", "wrong-password-123", "itest_wp", "SELECT 1;"); err == nil {
		t.Fatal("wrong password accepted")
	}

	r2, err := m.SetPassword(PasswordSpec{Engine: "mysql", Name: "itest_wp"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mysqlAs(sock, "itest_wp", pw, "itest_wp", "SELECT 1;"); err == nil {
		t.Error("old password still works")
	}
	if _, err := mysqlAs(sock, "itest_wp", r2.Password, "itest_wp", "SELECT 1;"); err != nil {
		t.Error("new password rejected")
	}
	e.CLI.Run(ctx, "INSERT INTO itest_wp.posts SELECT seq, REPEAT('x', 50) FROM (WITH RECURSIVE s(seq) AS (SELECT 2 UNION ALL SELECT seq+1 FROM s WHERE seq < 900) SELECT seq FROM s) q;")
	if list, _ := m.List(); len(list) != 2 || list[0].Name != "itest_wp" || list[0].SizeBytes == nil || *list[0].SizeBytes < 16384 {
		t.Errorf("sizes: %+v", list)
	}

	del, err := m.Delete(DeleteSpec{Engine: "mysql", Name: "itest_wp"})
	if err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(del.Backup)
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	dump, _ := io.ReadAll(gz)
	if !strings.Contains(string(dump), "CREATE TABLE `posts`") || !strings.Contains(string(dump), "héllo ✓") {
		t.Errorf("dump incomplete")
	}
	if ok, _ := e.DatabaseExists(ctx, "itest_wp"); ok {
		t.Error("database not dropped")
	}
	if ok, _ := e.UserExists(ctx, "itest_wp"); ok {
		t.Error("login not dropped")
	}
	m.Delete(DeleteSpec{Engine: "mysql", Name: "other_db"})
}

func TestPostgresForReal(t *testing.T) {
	e, host := pgEngine(t)
	m := realManager(t, "postgresql", e)
	ctx := context.Background()
	t.Cleanup(func() {
		for _, n := range []string{"itest_app", "other_db"} {
			e.DropDatabase(ctx, n)
			e.DropUser(ctx, n)
		}
	})

	res, err := m.Create(CreateSpec{Engine: "postgresql", Owner: "itest", Name: "itest_app", Password: "Chosen-Pass-2026!"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Password != "Chosen-Pass-2026!" {
		t.Fatal("chosen password not returned")
	}
	// The verifier computed in Go must let the real server authenticate the password.
	if out, err := pgAs(host, "itest_app", res.Password, "itest_app", "CREATE TABLE t (s text); INSERT INTO t VALUES ('héllo ✓'); SELECT s FROM t;"); err != nil || out != "héllo ✓" {
		t.Fatalf("site cannot log in / use its database: %v %s", err, out)
	}
	if _, err := pgAs(host, "itest_app", "wrong-password-1", "itest_app", "SELECT 1"); err == nil {
		t.Fatal("wrong password accepted")
	}
	m.Create(CreateSpec{Engine: "postgresql", Owner: "other", Name: "other_db", Password: "Other-Pass-2026!"})
	if _, err := pgAs(host, "itest_app", res.Password, "other_db", "SELECT 1"); err == nil {
		t.Fatal("login connected to another owner's database")
	}
	if n, _ := e.one(ctx, "SELECT rolconnlimit FROM pg_roles WHERE rolname='itest_app';"); n != "7" {
		t.Errorf("connection cap %q", n)
	}
	if v, _ := e.one(ctx, "SELECT rolpassword LIKE 'SCRAM-SHA-256$%' FROM pg_authid WHERE rolname='itest_app';"); v != "t" {
		t.Errorf("not stored as SCRAM: %q", v)
	}

	r2, _ := m.SetPassword(PasswordSpec{Engine: "postgresql", Name: "itest_app"})
	if _, err := pgAs(host, "itest_app", r2.Password, "itest_app", "SELECT 1"); err != nil {
		t.Errorf("new password rejected: %v", err)
	}

	// An open connection from the site must not block deletion.
	hold := exec.Command("psql", "-X", "-h", host, "-p", os.Getenv("MYCPANEL_TEST_PG_PORT"), "-U", "itest_app", "-d", "itest_app", "-c", "SELECT pg_sleep(60)")
	hold.Env = append(os.Environ(), "PGPASSWORD="+r2.Password)
	hold.Start()
	defer hold.Process.Kill()
	time.Sleep(500 * time.Millisecond)

	del, err := m.Delete(DeleteSpec{Engine: "postgresql", Name: "itest_app"})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("pg_restore", "--list", del.Backup).CombinedOutput(); err != nil || !strings.Contains(string(out), "TABLE public t") {
		t.Errorf("dump not restorable: %v %s", err, out)
	}
	if ok, _ := e.DatabaseExists(ctx, "itest_app"); ok {
		t.Error("database not dropped")
	}
	if ok, _ := e.UserExists(ctx, "itest_app"); ok {
		t.Error("login not dropped")
	}
	m.Delete(DeleteSpec{Engine: "postgresql", Name: "other_db"})
}

// mysqlTCP connects over TCP from 127.0.0.1, like a remote client would.
func mysqlTCP(user, pw, db, sql string) (string, error) {
	cmd := exec.Command("mysql", "--no-defaults", "--protocol=TCP", "-h", "127.0.0.1", "-P", os.Getenv("MYCPANEL_TEST_MYSQL_PORT"), "-u", user, "-N", "-B", db)
	cmd.Env = append(os.Environ(), "MYSQL_PWD="+pw)
	cmd.Stdin = strings.NewReader(sql)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func pgTCP(user, pw, db, sql string) (string, error) {
	cmd := exec.Command("psql", "-X", "-q", "-t", "-A", "-v", "ON_ERROR_STOP=1", "-h", "127.0.0.1", "-p", os.Getenv("MYCPANEL_TEST_PG_PORT"), "-U", user, "-d", db, "-c", sql)
	cmd.Env = append(os.Environ(), "PGPASSWORD="+pw)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func TestMySQLLoginsAndRemoteForReal(t *testing.T) {
	e, sock := mysqlEngine(t)
	if os.Getenv("MYCPANEL_TEST_MYSQL_PORT") == "" {
		t.Skip("MYCPANEL_TEST_MYSQL_PORT not set")
	}
	m := realManager(t, "mysql", e)
	ctx := context.Background()
	t.Cleanup(func() {
		e.DropDatabase(ctx, "itest_shop")
		for _, u := range []string{"itest_shop", "itest_ro", "itest_rw"} {
			e.DropUser(ctx, u)
		}
	})
	main, err := m.Create(CreateSpec{Engine: "mysql", Owner: "itest", Name: "itest_shop"})
	if err != nil {
		t.Fatal(err)
	}
	mysqlAs(sock, "itest_shop", main.Password, "itest_shop", "CREATE TABLE t (n INT); INSERT INTO t VALUES (1);")

	ro, err := m.CreateLogin(LoginSpec{Engine: "mysql", Name: "itest_shop", Login: "itest_ro", ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := mysqlAs(sock, "itest_ro", ro.Password, "itest_shop", "SELECT n FROM t;"); err != nil || out != "1" {
		t.Fatalf("read-only login cannot read: %v %s", err, out)
	}
	if _, err := mysqlAs(sock, "itest_ro", ro.Password, "itest_shop", "INSERT INTO t VALUES (2);"); err == nil {
		t.Fatal("read-only login could write")
	}
	rw, _ := m.CreateLogin(LoginSpec{Engine: "mysql", Name: "itest_shop", Login: "itest_rw"})
	if _, err := mysqlAs(sock, "itest_rw", rw.Password, "itest_shop", "INSERT INTO t VALUES (3); CREATE TABLE u (x INT);"); err != nil {
		t.Fatalf("read-write login: %v", err)
	}

	// remote: TCP from 127.0.0.1 is "remote" (localhost entries are socket only)
	if _, err := mysqlTCP("itest_ro", ro.Password, "itest_shop", "SELECT 1"); err == nil {
		t.Fatal("TCP login allowed before any remote host was added")
	}
	h, err := m.SetHosts(HostsSpec{Engine: "mysql", Name: "itest_shop", Login: "itest_ro", Hosts: []string{"127.0.0.0/8"}})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := mysqlTCP("itest_ro", h.Password, "itest_shop", "SELECT COUNT(*) FROM t;"); err != nil || out != "2" {
		t.Fatalf("allowed network rejected: %v %s", err, out)
	}
	if _, err := mysqlTCP("itest_ro", h.Password, "itest_shop", "DELETE FROM t;"); err == nil {
		t.Fatal("remote read-only entry could write")
	}
	if _, err := mysqlAs(sock, "itest_ro", h.Password, "itest_shop", "SELECT 1"); err != nil {
		t.Errorf("local entry must share the new password: %v", err)
	}
	if _, err := m.SetPassword(PasswordSpec{Engine: "mysql", Name: "itest_shop", Login: "itest_ro", Password: "Fresh-Pass-2026!x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := mysqlTCP("itest_ro", "Fresh-Pass-2026!x", "itest_shop", "SELECT 1"); err != nil {
		t.Errorf("password reset must cover remote entries: %v", err)
	}
	m.SetHosts(HostsSpec{Engine: "mysql", Name: "itest_shop", Login: "itest_ro", Hosts: nil})
	if _, err := mysqlTCP("itest_ro", "Fresh-Pass-2026!x", "itest_shop", "SELECT 1"); err == nil {
		t.Error("remote access not removed")
	}
	if n, _ := e.one(ctx, "SELECT COUNT(*) FROM mysql.user WHERE User='itest_ro';"); n != "1" {
		t.Errorf("stale host entries: %s", n)
	}

	m.SetHosts(HostsSpec{Engine: "mysql", Name: "itest_shop", Login: "itest_rw", Hosts: []string{"127.0.0.1"}})
	if _, err := m.Delete(DeleteSpec{Engine: "mysql", Name: "itest_shop"}); err != nil {
		t.Fatal(err)
	}
	if n, _ := e.one(ctx, "SELECT COUNT(*) FROM mysql.user WHERE User LIKE 'itest\\_%';"); n != "0" {
		t.Errorf("logins left after deleting the database: %s", n)
	}
}

func TestPostgresLoginsAndRemoteForReal(t *testing.T) {
	e, host := pgEngine(t)
	if os.Getenv("MYCPANEL_TEST_PG_PORT") == "" {
		t.Skip("MYCPANEL_TEST_PG_PORT not set")
	}
	m := realManager(t, "postgresql", e)
	ctx := context.Background()
	t.Cleanup(func() {
		e.DropDatabase(ctx, "itest_pg")
		for _, u := range []string{"itest_pg", "itest_pro", "itest_prw"} {
			e.DropUser(ctx, u)
		}
		m.syncHBA(ctx, e, "postgresql")
	})
	main, err := m.Create(CreateSpec{Engine: "postgresql", Owner: "itest", Name: "itest_pg"})
	if err != nil {
		t.Fatal(err)
	}
	pgAs(host, "itest_pg", main.Password, "itest_pg", "CREATE TABLE t (n int); INSERT INTO t VALUES (1);")
	ro, err := m.CreateLogin(LoginSpec{Engine: "postgresql", Name: "itest_pg", Login: "itest_pro", ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	// a table created after the grant must be readable too (default privileges)
	pgAs(host, "itest_pg", main.Password, "itest_pg", "CREATE TABLE later (s text); INSERT INTO later VALUES ('x');")
	if out, err := pgAs(host, "itest_pro", ro.Password, "itest_pg", "SELECT (SELECT n FROM t) || (SELECT s FROM later);"); err != nil || out != "1x" {
		t.Fatalf("read-only login: %v %s", err, out)
	}
	if _, err := pgAs(host, "itest_pro", ro.Password, "itest_pg", "INSERT INTO t VALUES (2);"); err == nil {
		t.Fatal("read-only login could write")
	}
	rw, _ := m.CreateLogin(LoginSpec{Engine: "postgresql", Name: "itest_pg", Login: "itest_prw"})
	if _, err := pgAs(host, "itest_prw", rw.Password, "itest_pg", "INSERT INTO t VALUES (3); CREATE TABLE mine (x int);"); err != nil {
		t.Fatalf("read-write login: %v", err)
	}

	if _, err := pgTCP("itest_pro", ro.Password, "itest_pg", "SELECT 1"); err == nil {
		t.Fatal("TCP allowed before any rule")
	}
	h, err := m.SetHosts(HostsSpec{Engine: "postgresql", Name: "itest_pg", Login: "itest_pro", Hosts: []string{"127.0.0.1"}})
	if err != nil {
		t.Fatal(err)
	}
	if h.Password != "" {
		t.Error("PostgreSQL keeps the password when hosts change")
	}
	if out, err := pgTCP("itest_pro", ro.Password, "itest_pg", "SELECT count(*) FROM t;"); err != nil || out != "2" {
		t.Fatalf("allowed address rejected: %v %s", err, out)
	}
	if _, err := pgTCP("itest_prw", rw.Password, "itest_pg", "SELECT 1"); err == nil {
		t.Fatal("rule leaked to another login")
	}
	if _, err := pgTCP("itest_pro", ro.Password, "postgres", "SELECT 1"); err == nil {
		t.Fatal("rule leaked to another database")
	}

	// deleting the read-write login keeps the table it created (now the main login's)
	if _, err := m.DeleteLogin(LoginDeleteSpec{Engine: "postgresql", Name: "itest_pg", Login: "itest_prw"}); err != nil {
		t.Fatal(err)
	}
	if out, _ := pgAs(host, "itest_pg", main.Password, "itest_pg", "SELECT tableowner FROM pg_tables WHERE tablename='mine';"); out != "itest_pg" {
		t.Errorf("table of the deleted login: owner %q", out)
	}
	if _, err := m.Delete(DeleteSpec{Engine: "postgresql", Name: "itest_pg"}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := e.UserExists(ctx, "itest_pro"); ok {
		t.Error("extra login left after deleting the database")
	}
	hba, _ := e.one(ctx, "SHOW hba_file;")
	if b, _ := os.ReadFile(filepath.Join(filepath.Dir(hba), hbaFile)); strings.Contains(string(b), "itest_pg") {
		t.Errorf("remote rule left behind:\n%s", b)
	}
}

func TestMySQLRestoreForReal(t *testing.T) {
	e, sock := mysqlEngine(t)
	m := realManager(t, "mysql", e)
	ctx := context.Background()
	t.Cleanup(func() {
		e.DropDatabase(ctx, "itest_rs")
		e.DropUser(ctx, "itest_rs")
		e.DropUser(ctx, "itest_rsro")
	})
	main, err := m.Create(CreateSpec{Engine: "mysql", Owner: "itest", Name: "itest_rs"})
	if err != nil {
		t.Fatal(err)
	}
	ro, err := m.CreateLogin(LoginSpec{Engine: "mysql", Name: "itest_rs", Login: "itest_rsro", ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := mysqlAs(sock, "itest_rs", main.Password, "itest_rs", "CREATE TABLE t (n int); INSERT INTO t VALUES (1),(2);"); err != nil {
		t.Fatal(out)
	}
	dump := filepath.Join(t.TempDir(), "db.sql.gz")
	if err := m.DumpTo(ctx, "mysql", "itest_rs", "itest", dump); err != nil {
		t.Fatal(err)
	}
	// a restore test: loaded into a scratch database the site cannot reach, then dropped
	if n, err := m.CheckDump(ctx, "mysql", "itest_rs", "itest", dump); err != nil || n != 1 {
		t.Fatalf("check dump: %d %v", n, err)
	}
	if out, _ := e.CLI.Run(ctx, "SHOW DATABASES LIKE 'mcv\\_%';"); strings.TrimSpace(out) != "" {
		t.Fatalf("scratch database left: %q", out)
	}
	if out, _ := e.CLI.Run(ctx, "SELECT COUNT(*) FROM mysql.db WHERE Db LIKE 'mcv%';"); strings.TrimSpace(out) != "0" {
		t.Fatalf("grants on scratch databases: %q", out)
	}
	bad0 := filepath.Join(t.TempDir(), "bad0.sql")
	os.WriteFile(bad0, []byte("CREATE TABLE x (;\n"), 0o600)
	if _, err := m.CheckDump(ctx, "mysql", "itest_rs", "itest", bad0); err == nil {
		t.Fatal("a broken dump passed the check")
	}
	mysqlAs(sock, "itest_rs", main.Password, "itest_rs", "DELETE FROM t; CREATE TABLE added_later (x int);")

	steps, err := m.RestoreSteps(ctx, RestoreSpec{Engine: "mysql", Name: "itest_rs", Owner: "itest", Source: dump})
	if err != nil {
		t.Fatal(err)
	}
	if err := mutate.Apply(steps); err != nil {
		t.Fatal(err)
	}
	if out, err := mysqlAs(sock, "itest_rs", main.Password, "itest_rs", "SELECT GROUP_CONCAT(n ORDER BY n) FROM t; SHOW TABLES LIKE 'added_later';"); err != nil || out != "1,2" {
		t.Fatalf("after restore (tables made later must be gone): %v %q", err, out)
	}
	if out, err := mysqlAs(sock, "itest_rsro", ro.Password, "itest_rs", "SELECT COUNT(*) FROM t;"); err != nil || out != "2" {
		t.Fatalf("read-only login after restore: %v %s", err, out)
	}
	if _, err := mysqlAs(sock, "itest_rsro", ro.Password, "itest_rs", "INSERT INTO t VALUES (9);"); err == nil {
		t.Fatal("read-only login can write after restore")
	}

	// a broken dump: the load fails and the database is rebuilt from the safety dump
	bad := filepath.Join(t.TempDir(), "bad.sql")
	os.WriteFile(bad, []byte("CREATE TABLE x (;\n"), 0o600)
	steps, _ = m.RestoreSteps(ctx, RestoreSpec{Engine: "mysql", Name: "itest_rs", Owner: "itest", Source: bad})
	if err := mutate.Apply(steps); err == nil || mutate.IsIncomplete(err) {
		t.Fatalf("broken dump: %v", err)
	}
	if out, err := mysqlAs(sock, "itest_rs", main.Password, "itest_rs", "SELECT GROUP_CONCAT(n ORDER BY n) FROM t;"); err != nil || out != "1,2" {
		t.Fatalf("after rollback: %v %q", err, out)
	}
}

func TestPostgresRestoreForReal(t *testing.T) {
	e, host := pgEngine(t)
	m := realManager(t, "postgresql", e)
	ctx := context.Background()
	t.Cleanup(func() {
		e.DropDatabase(ctx, "itest_prs")
		for _, u := range []string{"itest_prs", "itest_prsro", "itest_prsrw"} {
			e.DropUser(ctx, u)
		}
	})
	main, err := m.Create(CreateSpec{Engine: "postgresql", Owner: "itest", Name: "itest_prs"})
	if err != nil {
		t.Fatal(err)
	}
	ro, _ := m.CreateLogin(LoginSpec{Engine: "postgresql", Name: "itest_prs", Login: "itest_prsro", ReadOnly: true})
	rw, _ := m.CreateLogin(LoginSpec{Engine: "postgresql", Name: "itest_prs", Login: "itest_prsrw"})
	if out, err := pgAs(host, "itest_prs", main.Password, "itest_prs", "CREATE TABLE t (n int); INSERT INTO t VALUES (1),(2);"); err != nil {
		t.Fatal(out)
	}
	if out, err := pgAs(host, "itest_prsrw", rw.Password, "itest_prs", "CREATE TABLE by_rw (x int);"); err != nil {
		t.Fatal(out)
	}
	dump := filepath.Join(t.TempDir(), "db.dump")
	if err := m.DumpTo(ctx, "postgresql", "itest_prs", "itest", dump); err != nil {
		t.Fatal(err)
	}
	if n, err := m.CheckDump(ctx, "postgresql", "itest_prs", "itest", dump); err != nil || n != 2 {
		t.Fatalf("check dump: %d %v", n, err)
	}
	if out, _ := e.CLI.Run(ctx, "SELECT count(*) FROM pg_database WHERE datname LIKE 'mcv\\_%';"); strings.TrimSpace(out) != "0" {
		t.Fatalf("scratch database left: %q", out)
	}
	pgAs(host, "itest_prs", main.Password, "itest_prs", "DELETE FROM t; CREATE TABLE added_later (x int);")

	steps, err := m.RestoreSteps(ctx, RestoreSpec{Engine: "postgresql", Name: "itest_prs", Owner: "itest", Source: dump})
	if err != nil {
		t.Fatal(err)
	}
	if err := mutate.Apply(steps); err != nil {
		t.Fatal(err)
	}
	if out, err := pgAs(host, "itest_prs", main.Password, "itest_prs", "SELECT string_agg(n::text, ',' ORDER BY n) FROM t; SELECT count(*) FROM pg_tables WHERE tablename = 'added_later';"); err != nil || out != "1,2\n0" {
		t.Fatalf("after restore: %v %q", err, out)
	}
	if out, err := pgAs(host, "itest_prs", main.Password, "itest_prs", "SELECT tableowner FROM pg_tables WHERE tablename = 'by_rw';"); err != nil || out != "itest_prs" {
		t.Fatalf("objects must belong to the database's login: %v %q", err, out)
	}
	if out, err := pgAs(host, "itest_prsro", ro.Password, "itest_prs", "SELECT count(*) FROM t;"); err != nil || out != "2" {
		t.Fatalf("read-only login after restore: %v %s", err, out)
	}
	if _, err := pgAs(host, "itest_prsro", ro.Password, "itest_prs", "INSERT INTO t VALUES (9);"); err == nil {
		t.Fatal("read-only login can write after restore")
	}
	if out, err := pgAs(host, "itest_prsrw", rw.Password, "itest_prs", "INSERT INTO t VALUES (3); SELECT count(*) FROM t;"); err != nil || out != "3" {
		t.Fatalf("read-write login after restore: %v %s", err, out)
	}
}
