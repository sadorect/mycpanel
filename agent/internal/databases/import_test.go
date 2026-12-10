package databases

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFilterStatementsDropsForeignLinesOnly(t *testing.T) {
	long := "INSERT INTO t VALUES " + strings.Repeat("(1,'USE x'),", 300000) + "(2,'y');\n"
	in := "-- dump\nCREATE DATABASE /*!32312 IF NOT EXISTS*/ `old`;\nUSE `old`;\nCREATE TABLE t (n int, s text);\n" + long + "  use other;\nSELECT 1;\n"
	n := 0
	out, err := io.ReadAll(filterStatements(bufio.NewReaderSize(strings.NewReader(in), 4096), mysqlForeign, &n))
	if err != nil {
		t.Fatal(err)
	}
	want := "-- dump\nCREATE TABLE t (n int, s text);\n" + long + "SELECT 1;\n"
	if string(out) != want || n != 3 {
		t.Errorf("dropped %d, output differs (len %d vs %d)", n, len(out), len(want))
	}
	pg := "CREATE TABLE public.t (n int);\nALTER TABLE public.t OWNER TO olduser;\nGRANT ALL ON TABLE public.t TO olduser;\n\\connect old\nCOPY public.t (n) FROM stdin;\n1\n\\.\n"
	n = 0
	out, _ = io.ReadAll(filterStatements(bufio.NewReader(strings.NewReader(pg)), pgForeign, &n))
	if string(out) != "CREATE TABLE public.t (n int);\nCOPY public.t (n) FROM stdin;\n1\n\\.\n" || n != 3 {
		t.Errorf("%d %q", n, out)
	}
}

func gz(s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	io.WriteString(w, s)
	w.Close()
	return b.Bytes()
}

// A dump as another server makes it (mysqldump --databases, gzipped):
// it lands in our database, not in the one it names.
func TestMySQLImportForeignDumpForReal(t *testing.T) {
	e, sock := mysqlEngine(t)
	m := realManager(t, "mysql", e)
	ctx := context.Background()
	t.Cleanup(func() { e.DropDatabase(ctx, "itest_imp"); e.DropUser(ctx, "itest_imp"); e.DropDatabase(ctx, "oldsite") })
	main, err := m.Create(CreateSpec{Engine: "mysql", Owner: "itest", Name: "itest_imp"})
	if err != nil {
		t.Fatal(err)
	}
	dump := "CREATE DATABASE /*!32312 IF NOT EXISTS*/ `oldsite` /*!40100 DEFAULT CHARACTER SET utf8mb4 */;\nUSE `oldsite`;\nCREATE TABLE wp_posts (id int primary key, title text);\nINSERT INTO wp_posts VALUES (1,'hello'),(2,'world');\n"
	res, err := m.ImportDump(ctx, "mysql", "itest_imp", "itest", bytes.NewReader(gz(dump)))
	if err != nil || res.Dropped != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	if out, err := mysqlAs(sock, "itest_imp", main.Password, "itest_imp", "SELECT COUNT(*) FROM wp_posts;"); err != nil || out != "2" {
		t.Fatalf("%v %q", err, out)
	}
	if ok, _ := e.DatabaseExists(ctx, "oldsite"); ok {
		t.Error("the dump created its old database")
	}
	if _, err := m.ImportDump(ctx, "mysql", "itest_imp", "other", strings.NewReader("")); err == nil {
		t.Error("another owner's database")
	}
}

func TestPostgresImportForeignDumpsForReal(t *testing.T) {
	e, host := pgEngine(t)
	m := realManager(t, "postgresql", e)
	ctx := context.Background()
	t.Cleanup(func() {
		for _, n := range []string{"itest_pim", "itest_pic", "itest_pis"} {
			e.DropDatabase(ctx, n)
			e.DropUser(ctx, n)
		}
	})
	// plain SQL from another server: owner and grants name roles that do not exist here
	main, err := m.Create(CreateSpec{Engine: "postgresql", Owner: "itest", Name: "itest_pim"})
	if err != nil {
		t.Fatal(err)
	}
	plain := "SET statement_timeout = 0;\nCREATE TABLE public.posts (id integer, title text);\nALTER TABLE public.posts OWNER TO wpuser_on_old_server;\nCOPY public.posts (id, title) FROM stdin;\n1\thello\n2\tworld\n\\.\nGRANT ALL ON TABLE public.posts TO wpuser_on_old_server;\n"
	res, err := m.ImportDump(ctx, "postgresql", "itest_pim", "itest", strings.NewReader(plain))
	if err != nil || res.Dropped != 2 || res.Format != "sql" {
		t.Fatalf("%+v %v", res, err)
	}
	if out, err := pgAs(host, "itest_pim", main.Password, "itest_pim", "SELECT count(*) FROM posts; SELECT tableowner FROM pg_tables WHERE tablename='posts';"); err != nil || out != "2\nitest_pim" {
		t.Fatalf("%v %q", err, out)
	}
	// a failing statement leaves nothing half-loaded (one transaction)
	m.Create(CreateSpec{Engine: "postgresql", Owner: "itest", Name: "itest_pis"})
	if _, err := m.ImportDump(ctx, "postgresql", "itest_pis", "itest", strings.NewReader("CREATE TABLE a (n int);\nCREATE TABLE broken (;\n")); err == nil {
		t.Fatal("expected failure")
	}
	// custom format (pg_dump -Fc, as Virtualmin writes)
	src := filepath.Join(t.TempDir(), "src.dump")
	if err := m.DumpTo(ctx, "postgresql", "itest_pim", "itest", src); err != nil {
		t.Fatal(err)
	}
	c, err := m.Create(CreateSpec{Engine: "postgresql", Owner: "itest", Name: "itest_pic"})
	if err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(src)
	defer f.Close()
	if res, err := m.ImportDump(ctx, "postgresql", "itest_pic", "itest", f); err != nil || res.Format != "pg_custom" {
		t.Fatalf("%+v %v", res, err)
	}
	if out, err := pgAs(host, "itest_pic", c.Password, "itest_pic", "SELECT count(*) FROM posts;"); err != nil || out != "2" {
		t.Fatalf("%v %q", err, out)
	}
}
