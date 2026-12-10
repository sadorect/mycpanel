package databases

// Integration tests against real servers. They never touch a system
// server: point them at throwaway instances, e.g.
//   MYCPANEL_TEST_MYSQL_SOCKET=/tmp/x/mysql.sock (root without password)
//   MYCPANEL_TEST_PG_HOST=/tmp/x/pg (superuser postgres trusted, everyone
//   else scram-sha-256 in pg_hba.conf)

import (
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
	}}, sock
}

func pgEngine(t *testing.T) (*Postgres, string) {
	host := os.Getenv("MYCPANEL_TEST_PG_HOST")
	if host == "" {
		t.Skip("MYCPANEL_TEST_PG_HOST not set")
	}
	return &Postgres{CLI: CLI{
		Cmd:     []string{"psql", "-X", "-q", "-t", "-A", "-F", "\t", "-v", "ON_ERROR_STOP=1", "-h", host, "-U", "postgres", "-d", "postgres"},
		DumpCmd: []string{"pg_dump", "-Fc", "-h", host, "-U", "postgres"},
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
	cmd := exec.Command("psql", "-X", "-q", "-t", "-A", "-v", "ON_ERROR_STOP=1", "-h", host, "-U", user, "-d", db, "-c", sql)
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
	hold := exec.Command("psql", "-X", "-h", host, "-U", "itest_app", "-d", "itest_app", "-c", "SELECT pg_sleep(60)")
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
