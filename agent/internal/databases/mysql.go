package databases

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// MySQL also works with MariaDB: only statements both understand are used.
type MySQL struct{ CLI CLI }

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

func (m *MySQL) DropUser(ctx context.Context, name string) error {
	_, err := m.CLI.Run(ctx, fmt.Sprintf("DROP USER IF EXISTS '%s'@'localhost';", name))
	return err
}

func (m *MySQL) SetPassword(ctx context.Context, name, password string) error {
	_, err := m.CLI.Run(ctx, fmt.Sprintf("ALTER USER '%s'@'localhost' IDENTIFIED BY '%s';", name, password), password)
	return err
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
