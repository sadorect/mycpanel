package databases

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// MySQL also works with MariaDB: only statements both understand are used.
type MySQL struct {
	CLI CLI
	// Socket is where the web UI's temporary logins connect.
	Socket string
}

func (m *MySQL) Kind() string    { return "mysql" }
func (m *MySQL) DumpExt() string { return ".sql" }

func mysqlIdent(s string) string { return "`" + s + "`" }

// In GRANT, _ and % in a database name are wildcards: "shop_wp" would also
// match "shopXwp". Escape them so the grant covers exactly one database.
func grantDB(s string) string {
	return "`" + strings.NewReplacer("_", `\_`, "%", `\%`).Replace(s) + "`"
}

func (m *MySQL) one(ctx context.Context, sql string) (string, error) {
	out, err := m.CLI.Run(ctx, sql)
	return strings.TrimSpace(out), err
}

func (m *MySQL) Version(ctx context.Context) (string, error) { return m.one(ctx, "SELECT VERSION();") }

func (m *MySQL) DatabaseExists(ctx context.Context, name string) (bool, error) {
	n, err := m.one(ctx, fmt.Sprintf("SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = '%s';", name))
	return n != "0", err
}

// Any host counts: an existing 'name'@'%' is still someone else's login.
func (m *MySQL) UserExists(ctx context.Context, name string) (bool, error) {
	n, err := m.one(ctx, fmt.Sprintf("SELECT COUNT(*) FROM mysql.user WHERE User = '%s';", name))
	return n != "0", err
}

func (m *MySQL) CreateUser(ctx context.Context, name, password string, maxConn int) error {
	_, err := m.CLI.Run(ctx, fmt.Sprintf("CREATE USER '%s'@'localhost' IDENTIFIED BY '%s' WITH MAX_USER_CONNECTIONS %d;", name, password, maxConn), password)
	return err
}

func (m *MySQL) CreateDatabase(ctx context.Context, name, owner string) error {
	_, err := m.CLI.Run(ctx, fmt.Sprintf("CREATE DATABASE %s CHARACTER SET utf8mb4;\nGRANT ALL PRIVILEGES ON %s.* TO '%s'@'localhost';",
		mysqlIdent(name), grantDB(name), owner))
	return err
}

func (m *MySQL) DropDatabase(ctx context.Context, name string) error {
	_, err := m.CLI.Run(ctx, "DROP DATABASE IF EXISTS "+mysqlIdent(name)+";")
	return err
}

// hosts lists every Host entry of a login (localhost plus remote ones).
func (m *MySQL) hosts(ctx context.Context, name string) ([]string, error) {
	out, err := m.CLI.Run(ctx, fmt.Sprintf("SELECT Host FROM mysql.user WHERE User = '%s';", name))
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

func (m *MySQL) DropUser(ctx context.Context, name string) error {
	hosts, err := m.hosts(ctx, name)
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, h := range append(hosts, "localhost") {
		fmt.Fprintf(&b, "DROP USER IF EXISTS '%s'@'%s';\n", name, h)
	}
	_, err = m.CLI.Run(ctx, b.String())
	return err
}

func (m *MySQL) SetPassword(ctx context.Context, name, password string) error {
	hosts, err := m.hosts(ctx, name)
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, h := range hosts {
		fmt.Fprintf(&b, "ALTER USER '%s'@'%s' IDENTIFIED BY '%s';\n", name, h, password)
	}
	_, err = m.CLI.Run(ctx, b.String(), password)
	return err
}

func mysqlPrivs(readOnly bool) string {
	if readOnly {
		return "SELECT, SHOW VIEW"
	}
	return "ALL PRIVILEGES"
}

func (m *MySQL) CreateLogin(ctx context.Context, db, login, password string, readOnly bool, maxConn int) error {
	_, err := m.CLI.Run(ctx, fmt.Sprintf("CREATE USER '%s'@'localhost' IDENTIFIED BY '%s' WITH MAX_USER_CONNECTIONS %d;\nGRANT %s ON %s.* TO '%s'@'localhost';",
		login, password, maxConn, mysqlPrivs(readOnly), grantDB(db), login), password)
	return err
}

func (m *MySQL) DropLogin(ctx context.Context, _ string, login string) error {
	return m.DropUser(ctx, login)
}

func (m *MySQL) RemoteNeedsPassword() bool { return true }

// SetRemote replaces the remote host entries; all entries, local included,
// get the new password so the login has one password everywhere.
func (m *MySQL) SetRemote(ctx context.Context, db, login string, readOnly bool, password string, hosts []string, maxConn int) error {
	cur, err := m.hosts(ctx, login)
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, h := range cur {
		if h != "localhost" {
			fmt.Fprintf(&b, "DROP USER IF EXISTS '%s'@'%s';\n", login, h)
		}
	}
	fmt.Fprintf(&b, "ALTER USER '%s'@'localhost' IDENTIFIED BY '%s';\n", login, password)
	for _, h := range hosts {
		mh := mysqlHost(h)
		fmt.Fprintf(&b, "CREATE USER '%s'@'%s' IDENTIFIED BY '%s' WITH MAX_USER_CONNECTIONS %d;\nGRANT %s ON %s.* TO '%s'@'%s';\n",
			login, mh, password, maxConn, mysqlPrivs(readOnly), grantDB(db), login, mh)
	}
	_, err = m.CLI.Run(ctx, b.String(), password)
	return err
}

func (m *MySQL) Listening(ctx context.Context) (bool, string) {
	out, err := m.one(ctx, "SELECT CONCAT(@@skip_networking, ' ', IFNULL(@@bind_address, ''), ' ', @@port);")
	if err != nil {
		return true, ""
	}
	f := strings.Fields(out)
	if len(f) < 3 || f[0] == "1" {
		return true, "networking is off (skip_networking)"
	}
	if f[1] == "127.0.0.1" || f[1] == "::1" || f[1] == "localhost" {
		return true, "listening on " + f[1] + " only (bind_address)"
	}
	return false, "listening on " + f[1] + " port " + f[2]
}

func (m *MySQL) Sizes(ctx context.Context) (map[string]int64, error) {
	// MySQL 8 caches table statistics for 24 h by default; ask for fresh ones.
	// MariaDB has no such cache (and no such variable).
	fresh := ""
	if v, err := m.Version(ctx); err == nil && !strings.Contains(strings.ToLower(v), "mariadb") {
		fresh = "SET SESSION information_schema_stats_expiry = 0;\n"
	}
	out, err := m.CLI.Run(ctx, fresh+"SELECT table_schema, COALESCE(SUM(data_length + index_length), 0) FROM information_schema.TABLES GROUP BY table_schema;")
	if err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	for _, r := range lines(out) {
		if len(r) == 2 {
			n, _ := strconv.ParseInt(r[1], 10, 64)
			sizes[r[0]] = n
		}
	}
	return sizes, nil
}

func (m *MySQL) Dump(ctx context.Context, name string, w io.Writer) error {
	return m.CLI.Dump(ctx, name, w)
}

func (m *MySQL) Load(ctx context.Context, name, _ string, r io.Reader) error {
	return m.CLI.Load(ctx, r, name)
}

// Regrant: MySQL keeps database-level grants across DROP/CREATE DATABASE.
func (m *MySQL) Regrant(context.Context, string, []Login) error { return nil }
