package databases

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type Postgres struct {
	CLI CLI
	// Addr is where the web UI's temporary logins connect with a password:
	// host:port (default 127.0.0.1:5432) or a socket directory.
	Addr string
}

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

// Load restores a pg_dump -Fc archive; --no-owner with --role makes the
// database's own login own every object, whoever owned them before.
func (p *Postgres) Load(ctx context.Context, name, owner string, r io.Reader) error {
	return p.CLI.Load(ctx, r, "--role="+owner, "-d", name)
}

// Regrant: database-level CONNECT is not part of a pg_dump archive.
func (p *Postgres) Regrant(ctx context.Context, db string, logins []Login) error {
	for _, l := range logins {
		if _, err := p.CLI.Run(ctx, fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s;", pgIdent(db), pgIdent(l.Name))); err != nil {
			return err
		}
		sql := fmt.Sprintf("GRANT %s TO %s;", pgIdent(db), pgIdent(l.Name))
		if l.ReadOnly {
			sql = fmt.Sprintf(`GRANT USAGE ON SCHEMA public TO %[2]s;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO %[2]s;
GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO %[2]s;
ALTER DEFAULT PRIVILEGES FOR ROLE %[1]s IN SCHEMA public GRANT SELECT ON TABLES TO %[2]s;
ALTER DEFAULT PRIVILEGES FOR ROLE %[1]s IN SCHEMA public GRANT SELECT ON SEQUENCES TO %[2]s;`, pgIdent(db), pgIdent(l.Name))
		}
		if _, err := p.CLI.RunDB(ctx, db, sql); err != nil {
			return err
		}
	}
	return nil
}

// CreateLogin: read-write logins become members of the database's main
// login (its privileges, now and later); read-only ones get SELECT on the
// public schema, including tables the main login creates later.
func (p *Postgres) CreateLogin(ctx context.Context, db, login, password string, readOnly bool, maxConn int) error {
	if err := p.CreateUser(ctx, login, password, maxConn); err != nil {
		return err
	}
	if _, err := p.CLI.Run(ctx, fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s;", pgIdent(db), pgIdent(login))); err != nil {
		return err
	}
	var sql string
	if readOnly {
		sql = fmt.Sprintf(`GRANT USAGE ON SCHEMA public TO %[2]s;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO %[2]s;
GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO %[2]s;
ALTER DEFAULT PRIVILEGES FOR ROLE %[1]s IN SCHEMA public GRANT SELECT ON TABLES TO %[2]s;
ALTER DEFAULT PRIVILEGES FOR ROLE %[1]s IN SCHEMA public GRANT SELECT ON SEQUENCES TO %[2]s;`, pgIdent(db), pgIdent(login))
	} else {
		sql = fmt.Sprintf("GRANT %s TO %s;", pgIdent(db), pgIdent(login))
	}
	_, err := p.CLI.RunDB(ctx, db, sql)
	return err
}

// DropLogin hands anything the login created to the main login, removes its
// privileges, then the role. Safe to repeat.
func (p *Postgres) DropLogin(ctx context.Context, db, login string) error {
	ok, err := p.UserExists(ctx, login)
	if err != nil || !ok {
		return err
	}
	if exists, err := p.DatabaseExists(ctx, db); err != nil {
		return err
	} else if exists {
		if _, err := p.CLI.RunDB(ctx, db, fmt.Sprintf("REASSIGN OWNED BY %[1]s TO %[2]s;\nDROP OWNED BY %[1]s;", pgIdent(login), pgIdent(db))); err != nil {
			return err
		}
		if _, err := p.CLI.Run(ctx, fmt.Sprintf("REVOKE ALL ON DATABASE %s FROM %s;", pgIdent(db), pgIdent(login))); err != nil {
			return err
		}
	}
	_, err = p.CLI.Run(ctx, "DROP ROLE IF EXISTS "+pgIdent(login)+";")
	return err
}

func (p *Postgres) RemoteNeedsPassword() bool { return false }

func (p *Postgres) SetRemote(context.Context, string, string, bool, string, []string, int) error {
	return nil
}

func (p *Postgres) Listening(ctx context.Context) (bool, string) {
	out, err := p.one(ctx, "SHOW listen_addresses;")
	if err != nil {
		return true, ""
	}
	switch strings.TrimSpace(out) {
	case "", "localhost", "127.0.0.1", "::1", "localhost,127.0.0.1", "127.0.0.1,::1":
		return true, "listen_addresses = '" + out + "'"
	}
	return false, "listen_addresses = '" + out + "'"
}

const hbaFile = "mycpanel_hba.conf"

// SyncHBA writes every remote rule to mycpanel_hba.conf next to pg_hba.conf
// (included from its top, PostgreSQL 16+), has the server parse the files
// (pg_hba_file_rules) before reloading, and restores both files if it
// reports an error. The lines only match their own database, login and
// address, so their position cannot widen anyone else's access.
func (p *Postgres) SyncHBA(ctx context.Context, rules []HBARule) error {
	num, err := p.one(ctx, "SHOW server_version_num;")
	if err != nil {
		return err
	}
	if n, _ := strconv.Atoi(num); n < 160000 {
		if len(rules) == 0 {
			return nil
		}
		return &SQLError{Msg: "remote access needs PostgreSQL 16 or newer (pg_hba include files)"}
	}
	main, err := p.one(ctx, "SHOW hba_file;")
	if err != nil {
		return err
	}
	inc := filepath.Join(filepath.Dir(main), hbaFile)
	oldMain, err := os.ReadFile(main)
	if err != nil {
		return err
	}
	oldInc, incErr := os.ReadFile(inc)
	var b strings.Builder
	b.WriteString("# managed-by: mycpanel (do not edit: changes are overwritten)\n")
	for _, r := range rules {
		fmt.Fprintf(&b, "host %s %s %s scram-sha-256\n", pgIdent(r.DB), pgIdent(r.Login), r.CIDR)
	}
	includeLine := "include_if_exists " + hbaFile
	newMain := string(oldMain)
	if !strings.Contains(newMain, "\n"+includeLine+"\n") && !strings.HasPrefix(newMain, includeLine+"\n") && !strings.Contains(newMain, "# mycpanel\n"+includeLine) {
		newMain = "# mycpanel: remote database access rules (one line per allowed address)\n" + includeLine + "\n\n" + newMain
	}
	fi, _ := os.Stat(main)
	restore := func() {
		os.WriteFile(main, oldMain, fi.Mode().Perm())
		if incErr == nil {
			os.WriteFile(inc, oldInc, 0o640)
		} else {
			os.Remove(inc)
		}
	}
	if err := writeOwnedLike(inc, []byte(b.String()), main, 0o640); err != nil {
		return err
	}
	if newMain != string(oldMain) {
		if err := writeOwnedLike(main, []byte(newMain), main, fi.Mode().Perm()); err != nil {
			restore()
			return err
		}
	}
	bad, err := p.one(ctx, "SELECT string_agg(file_name || ':' || line_number || ': ' || error, '; ') FROM pg_hba_file_rules WHERE error IS NOT NULL;")
	if err == nil && bad != "" {
		err = &SQLError{Msg: "pg_hba rejected the rules: " + bad}
	}
	if err == nil {
		_, err = p.one(ctx, "SELECT pg_reload_conf();")
	}
	if err != nil {
		restore()
		p.one(ctx, "SELECT pg_reload_conf();")
		return err
	}
	return nil
}

// writeOwnedLike writes path atomically with the owner and group of ref
// (the server must be able to read its configuration).
func writeOwnedLike(path string, data []byte, ref string, perm os.FileMode) error {
	tmp := path + ".mycpanel-tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if st, err := os.Stat(ref); err == nil {
		if uid, gid, ok := ownerOf(st); ok {
			if err := os.Chown(tmp, uid, gid); err != nil && !errors.Is(err, os.ErrPermission) {
				os.Remove(tmp)
				return err
			}
		}
	}
	return os.Rename(tmp, path)
}
