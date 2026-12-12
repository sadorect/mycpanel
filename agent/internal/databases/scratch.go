package databases

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

// scratchPrefix names throwaway databases that restore tests load dumps
// into; leftovers of an interrupted test are dropped by the next one.
const scratchPrefix = "mcv_"

// scratcher is implemented by engines that can load a dump into a
// throwaway database and count what arrived.
type scratcher interface {
	// CreateScratch makes an empty database nobody but the server's
	// administrator can use (owner: the login the dump's objects go to).
	CreateScratch(ctx context.Context, name, owner string) error
	CountTables(ctx context.Context, name string) (int, error)
}

// CreateScratch: no grants; the dump is loaded as root.
func (m *MySQL) CreateScratch(ctx context.Context, name, _ string) error {
	_, err := m.CLI.Run(ctx, "CREATE DATABASE "+mysqlIdent(name)+" CHARACTER SET utf8mb4;")
	return err
}

func (m *MySQL) CountTables(ctx context.Context, name string) (int, error) {
	out, err := m.CLI.Run(ctx, "SELECT COUNT(*) FROM information_schema.TABLES WHERE table_schema = '"+name+"';")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

// CreateScratch: owned by the site's login, so pg_restore --role works;
// the database goes again with the test.
func (p *Postgres) CreateScratch(ctx context.Context, name, owner string) error {
	return p.CreateDatabase(ctx, name, owner)
}

func (p *Postgres) CountTables(ctx context.Context, name string) (int, error) {
	out, err := p.CLI.Run(ctx, `\connect `+pgIdent(name)+"\nSELECT count(*) FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema');")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

// CheckDump loads a dump written by DumpTo into a throwaway database,
// counts its tables and drops it again. engine/name/owner are the database
// the dump was made of (its login owns the objects on PostgreSQL).
func (m *Manager) CheckDump(ctx context.Context, engine, name, owner, path string) (tables int, err error) {
	e, err := m.engine(engine)
	if err != nil {
		return 0, err
	}
	sc, ok := e.(scratcher)
	if !ok {
		return 0, domains.Invalid(engine + " cannot load dumps into a scratch database")
	}
	m.dropScratch(ctx, e)
	if engine == "postgresql" {
		if ok, err := e.UserExists(ctx, name); err != nil {
			return 0, err
		} else if !ok {
			return 0, domains.Invalid("the login " + name + " no longer exists, so its dump cannot be loaded for a test")
		}
	}
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return 0, err
	}
	scratch := scratchPrefix + hex.EncodeToString(b)
	if err := sc.CreateScratch(ctx, scratch, name); err != nil {
		return 0, err
	}
	defer e.DropDatabase(context.WithoutCancel(ctx), scratch)
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", path, err)
		}
		defer gz.Close()
		r = gz
	}
	if err := e.Load(ctx, scratch, name, r); err != nil {
		return 0, err
	}
	return sc.CountTables(ctx, scratch)
}

// dropScratch removes scratch databases an interrupted test left.
func (m *Manager) dropScratch(ctx context.Context, e Engine) {
	sizes, err := e.Sizes(ctx)
	if err != nil {
		return
	}
	for db := range sizes {
		if strings.HasPrefix(db, scratchPrefix) && len(db) == len(scratchPrefix)+12 {
			e.DropDatabase(ctx, db)
		}
	}
}
