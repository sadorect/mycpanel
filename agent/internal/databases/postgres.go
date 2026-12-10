package databases

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
)

type Postgres struct{ CLI CLI }

func (p *Postgres) Kind() string    { return "postgresql" }
func (p *Postgres) DumpExt() string { return ".dump" } // pg_dump -Fc: compressed, restore with pg_restore

func pgIdent(s string) string { return `"` + s + `"` }

func (p *Postgres) one(ctx context.Context, sql string) (string, error) {
	out, err := p.CLI.Run(ctx, sql)
	return strings.TrimSpace(out), err
}

func (p *Postgres) Version(ctx context.Context) (string, error) {
	return p.one(ctx, "SHOW server_version;")
}

func (p *Postgres) DatabaseExists(ctx context.Context, name string) (bool, error) {
	n, err := p.one(ctx, fmt.Sprintf("SELECT COUNT(*) FROM pg_database WHERE datname = '%s';", name))
	return n != "0", err
}

func (p *Postgres) UserExists(ctx context.Context, name string) (bool, error) {
	n, err := p.one(ctx, fmt.Sprintf("SELECT COUNT(*) FROM pg_roles WHERE rolname = '%s';", name))
	return n != "0", err
}

// The password is sent as a SCRAM-SHA-256 verifier computed here, so the
// plaintext never reaches the server (or its statement log).
func (p *Postgres) CreateUser(ctx context.Context, name, password string, maxConn int) error {
	v, err := scramVerifier(password)
	if err != nil {
		return err
	}
	_, err = p.CLI.Run(ctx, fmt.Sprintf("CREATE ROLE %s LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION CONNECTION LIMIT %d PASSWORD '%s';",
		pgIdent(name), maxConn, v), password)
	return err
}

// The login owns its database; other logins may not even connect to it.
func (p *Postgres) CreateDatabase(ctx context.Context, name, owner string) error {
	_, err := p.CLI.Run(ctx, fmt.Sprintf("CREATE DATABASE %s OWNER %s ENCODING 'UTF8' TEMPLATE template0;\nREVOKE ALL ON DATABASE %s FROM PUBLIC;",
		pgIdent(name), pgIdent(owner), pgIdent(name)))
	return err
}

// WITH (FORCE) (PostgreSQL 13+) disconnects the site's open connections,
// which would otherwise block the drop.
func (p *Postgres) DropDatabase(ctx context.Context, name string) error {
	_, err := p.CLI.Run(ctx, "DROP DATABASE IF EXISTS "+pgIdent(name)+" WITH (FORCE);")
	return err
}

func (p *Postgres) DropUser(ctx context.Context, name string) error {
	_, err := p.CLI.Run(ctx, "DROP ROLE IF EXISTS "+pgIdent(name)+";")
	return err
}

func (p *Postgres) SetPassword(ctx context.Context, name, password string) error {
	v, err := scramVerifier(password)
	if err != nil {
		return err
	}
	_, err = p.CLI.Run(ctx, fmt.Sprintf("ALTER ROLE %s PASSWORD '%s';", pgIdent(name), v), password)
	return err
}

func (p *Postgres) Sizes(ctx context.Context) (map[string]int64, error) {
	out, err := p.CLI.Run(ctx, "SELECT datname, pg_database_size(datname) FROM pg_database WHERE NOT datistemplate;")
	if err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	for _, r := range lines(out) {
		// psql -A -t separates with | unless -F is given; we pass -F tab
		if len(r) == 2 {
			n, _ := strconv.ParseInt(r[1], 10, 64)
			sizes[r[0]] = n
		}
	}
	return sizes, nil
}

func (p *Postgres) Dump(ctx context.Context, name string, w io.Writer) error {
	return p.CLI.Dump(ctx, name, w)
}
