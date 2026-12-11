package databases

import (
	"context"
	"strings"
	"testing"
)

func str(p *string) string {
	if p == nil {
		return "NULL"
	}
	return *p
}

func flat(rs ResultSet) string {
	var rows []string
	for _, r := range rs.Rows {
		var c []string
		for _, v := range r {
			c = append(c, str(v))
		}
		rows = append(rows, strings.Join(c, "|"))
	}
	return strings.Join(rs.Columns, ",") + ":" + strings.Join(rows, ";")
}

// queryChecks are the same for both engines: the temporary login can do
// what the site's login can, and nothing more.
func queryChecks(t *testing.T, m *Manager, kind string, escapes []string) {
	ctx := context.Background()
	q := func(sql string, max int) (*QueryResult, error) {
		return m.Query(ctx, QuerySpec{Engine: kind, Name: "itest_q", SQL: sql, MaxRows: max})
	}
	res, err := q("CREATE TABLE t (id INT PRIMARY KEY, name VARCHAR(20), note TEXT); INSERT INTO t VALUES (1, 'héllo ✓', NULL), (2, 'b', 'x'); SELECT * FROM t ORDER BY id; SELECT 42 AS answer;", 0)
	if err != nil {
		t.Fatal(err)
	}
	var sets []string
	for _, r := range res.Results {
		if len(r.Columns) > 0 {
			sets = append(sets, flat(r))
		}
	}
	if strings.Join(sets, " / ") != "id,name,note:1|héllo ✓|NULL;2|b|x / answer:42" {
		t.Fatalf("results: %q (%+v)", sets, res.Results)
	}
	res, err = q("SELECT * FROM t ORDER BY id", 1)
	if err != nil || len(res.Results) != 1 || len(res.Results[0].Rows) != 1 || !res.Results[0].Truncated {
		t.Fatalf("max rows: %+v %v", res, err)
	}
	if _, err := q("SELECT * FROM no_such_table", 0); err == nil {
		t.Fatal("a bad statement passed")
	} else if _, ok := err.(*SQLError); !ok {
		t.Fatalf("error type %T: %v", err, err)
	}
	for _, sql := range escapes {
		if res, err := q(sql, 0); err == nil {
			t.Errorf("the temporary login could run %q: %+v", sql, res)
		}
	}
}

func TestMySQLQueryForReal(t *testing.T) {
	e, sock := mysqlEngine(t)
	e.Socket = sock
	m := realManager(t, "mysql", e)
	ctx := context.Background()
	t.Cleanup(func() {
		e.CLI.Run(ctx, "DROP DATABASE IF EXISTS `itest_q`; DROP DATABASE IF EXISTS `other_q`; DROP USER IF EXISTS 'itest_q'@'localhost'; DROP USER IF EXISTS 'other_q'@'localhost';")
	})
	res, err := m.Create(CreateSpec{Engine: "mysql", Owner: "itest", Name: "itest_q"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(CreateSpec{Engine: "mysql", Owner: "other", Name: "other_q"}); err != nil {
		t.Fatal(err)
	}
	e.CLI.Run(ctx, "CREATE TABLE other_q.secret (s TEXT); INSERT INTO other_q.secret VALUES ('nope');")
	queryChecks(t, m, "mysql", []string{
		"SELECT * FROM other_q.secret",
		"SELECT User, authentication_string FROM mysql.user",
		"CREATE DATABASE itest_evil",
		"SELECT 1 INTO OUTFILE '/tmp/x.txt'",
		"CREATE USER 'evil'@'%' IDENTIFIED BY 'x'",
	})
	// no FILE privilege: the server reads nothing for it
	if r, err := m.Query(ctx, QuerySpec{Engine: "mysql", Name: "itest_q", SQL: "SELECT LOAD_FILE('/etc/passwd') AS f"}); err != nil || r.Results[0].Rows[0][0] != nil {
		t.Fatalf("LOAD_FILE: %+v %v", r, err)
	}
	// the site's own login sees what the web UI made
	if out, err := mysqlAs(sock, "itest_q", res.Password, "itest_q", "SELECT COUNT(*) FROM t;"); err != nil || out != "2" {
		t.Fatalf("site login: %v %s", err, out)
	}
	if n, _ := e.one(ctx, `SELECT COUNT(*) FROM mysql.user WHERE User LIKE 'mcq\_%';`); n != "0" {
		t.Fatalf("temporary logins left: %s", n)
	}
}

func TestPostgresQueryForReal(t *testing.T) {
	e, host := pgEngine(t)
	e.Addr = host
	m := realManager(t, "postgresql", e)
	ctx := context.Background()
	t.Cleanup(func() {
		e.CLI.Run(ctx, `DROP DATABASE IF EXISTS "itest_q" WITH (FORCE); DROP DATABASE IF EXISTS "other_q" WITH (FORCE); DROP ROLE IF EXISTS "itest_q"; DROP ROLE IF EXISTS "other_q";`)
	})
	res, err := m.Create(CreateSpec{Engine: "postgresql", Owner: "itest", Name: "itest_q"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(CreateSpec{Engine: "postgresql", Owner: "other", Name: "other_q"}); err != nil {
		t.Fatal(err)
	}
	queryChecks(t, m, "postgresql", []string{
		"SELECT pg_read_file('/etc/passwd')",
		"COPY (SELECT 1) TO '/tmp/x.txt'",
		"CREATE ROLE evil LOGIN",
		"CREATE DATABASE itest_evil",
		"ALTER ROLE itest_q SUPERUSER",
		"SELECT rolpassword FROM pg_authid",
		"RESET ROLE; SET ROLE postgres; SELECT 1",
	})
	// a table made after RESET ROLE still ends up the site's
	if _, err := m.Query(ctx, QuerySpec{Engine: "postgresql", Name: "itest_q", SQL: "RESET ROLE; CREATE TABLE made_as_temp (i INT)"}); err != nil {
		t.Fatal(err)
	}
	if owner, _ := e.CLI.RunDB(ctx, "itest_q", "SELECT tableowner FROM pg_tables WHERE tablename IN ('t', 'made_as_temp') ORDER BY tablename;"); strings.Join(strings.Fields(owner), ",") != "itest_q,itest_q" {
		t.Fatalf("table owners: %q", owner)
	}
	if out, err := pgAs(host, "itest_q", res.Password, "itest_q", "SELECT COUNT(*) FROM t;"); err != nil || out != "2" {
		t.Fatalf("site login: %v %s", err, out)
	}
	if n, _ := e.one(ctx, `SELECT COUNT(*) FROM pg_roles WHERE rolname LIKE 'mcq\_%';`); n != "0" {
		t.Fatalf("temporary roles left: %s", n)
	}
	// another site's database is out of reach
	if _, err := m.Query(ctx, QuerySpec{Engine: "postgresql", Name: "itest_q", SQL: "SELECT * FROM dblink('dbname=other_q', 'select 1') AS x(i int)"}); err == nil {
		t.Fatal("reached another database")
	}
}
