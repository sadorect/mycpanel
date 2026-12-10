package databases

import (
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"regexp"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

// PlainLoader loads plain SQL dumps (PostgreSQL: psql, as the owner role).
type PlainLoader interface {
	LoadPlain(ctx context.Context, name, owner string, r io.Reader) error
}

// LoadPlain runs a plain pg_dump script with psql inside one transaction,
// as owner, stopping at the first error.
func (p *Postgres) LoadPlain(ctx context.Context, name, owner string, r io.Reader) error {
	argv := append(append([]string{}, p.CLI.Cmd...), "-v", "ON_ERROR_STOP=1", "--single-transaction", "-d", name)
	in := io.MultiReader(bytes.NewReader([]byte("SET ROLE "+pgIdent(owner)+";\n")), r)
	return CLI{LoadCmd: argv}.Load(ctx, in)
}

// Statements of dumps from another server that must not run here: they
// would switch to or create another database, or refer to roles that
// only exist there (objects belong to the database's own login instead).
var (
	mysqlForeign = regexp.MustCompile(`(?i)^\s*(CREATE\s+DATABASE|USE\s)`)
	pgForeign    = regexp.MustCompile(`(?i)^\s*(CREATE\s+DATABASE|\\connect|\\c\s|CREATE\s+ROLE|ALTER\s+ROLE|ALTER\s.*\sOWNER\s+TO\s|GRANT\s|REVOKE\s|COMMENT\s+ON\s+EXTENSION|SET\s+ROLE|SET\s+SESSION\s+AUTHORIZATION)`)
)

// ImportResult says what loading a foreign dump changed on the way.
type ImportResult struct {
	Format  string `json:"format"` // sql, pg_custom
	Dropped int    `json:"dropped_statements"`
}

// ImportDump loads a dump made on another server (gzip or bzip2
// compressed, or not) into a database managed here: MySQL SQL dumps;
// PostgreSQL custom-format (pg_restore --no-owner) or plain SQL dumps.
// Statements that would leave the database or need foreign roles are
// dropped and counted.
func (m *Manager) ImportDump(ctx context.Context, engine, name, owner string, r io.Reader) (*ImportResult, error) {
	e, err := m.engine(engine)
	if err != nil {
		return nil, err
	}
	rec, err := m.loadFor(engine, name, owner)
	if err != nil {
		return nil, err
	}
	br := bufio.NewReaderSize(r, 1<<20)
	if magic, _ := br.Peek(3); len(magic) >= 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return nil, domains.Invalid("damaged gzip dump: " + err.Error())
		}
		defer gz.Close()
		br = bufio.NewReaderSize(gz, 1<<20)
	} else if string(magic) == "BZh" {
		br = bufio.NewReaderSize(bzip2.NewReader(br), 1<<20)
	}
	res := &ImportResult{Format: "sql"}
	if magic, _ := br.Peek(5); string(magic) == "PGDMP" {
		if engine != "postgresql" {
			return nil, domains.Invalid("this is a PostgreSQL custom-format dump, not a " + engine + " one")
		}
		res.Format = "pg_custom"
		if err := e.Load(ctx, rec.Name, rec.Name, br); err != nil {
			return nil, err
		}
		return res, e.Regrant(ctx, rec.Name, rec.Logins)
	}
	pattern := mysqlForeign
	if engine == "postgresql" {
		pattern = pgForeign
	}
	filtered := filterStatements(br, pattern, &res.Dropped)
	if engine == "postgresql" {
		pl, ok := e.(PlainLoader)
		if !ok {
			return nil, domains.Invalid("plain SQL dumps cannot be loaded into " + engine + " here")
		}
		err = pl.LoadPlain(ctx, rec.Name, rec.Name, filtered)
	} else {
		err = e.Load(ctx, rec.Name, rec.Name, filtered)
	}
	if err != nil {
		return nil, err
	}
	return res, e.Regrant(ctx, rec.Name, rec.Logins)
}

// filterStatements copies r, leaving out lines that start with pattern.
// Lines of any length pass through without being held in memory whole;
// only their start is inspected.
func filterStatements(r *bufio.Reader, pattern *regexp.Regexp, dropped *int) io.Reader {
	pr, pw := io.Pipe()
	go func() {
		atStart, skipping := true, false
		for {
			chunk, err := r.ReadSlice('\n')
			if len(chunk) > 0 {
				if atStart {
					head := chunk
					if len(head) > 200 {
						head = head[:200]
					}
					skipping = pattern.Match(head)
					if skipping {
						*dropped++
					}
				}
				if !skipping {
					if _, werr := pw.Write(chunk); werr != nil {
						pw.CloseWithError(werr)
						return
					}
				}
				atStart = chunk[len(chunk)-1] == '\n'
			}
			if err == bufio.ErrBufferFull {
				continue
			}
			if err == io.EOF {
				pw.Close()
				return
			}
			if err != nil {
				pw.CloseWithError(fmt.Errorf("reading the dump: %w", err))
				return
			}
		}
	}()
	return pr
}
