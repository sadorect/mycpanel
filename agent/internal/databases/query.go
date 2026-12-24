package databases

import (
	"context"
	"crypto/rand"
	dbsql "database/sql"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"sync"
)

// The database web UI runs SQL the panel sends (a customer's own, or the
// panel's browsing queries) never with the agent's administrative login:
// each request gets a temporary login with exactly the rights of the
// database's own login, which is dropped afterwards. A statement can
// therefore do nothing the site itself could not.

// QuerySpec is SQL to run in one database.
type QuerySpec struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
	SQL    string `json:"sql"`
	// MaxRows per result (default 500, at most 5000).
	MaxRows int `json:"max_rows"`
}

// Audit is what the audit log keeps of a query.
func (s QuerySpec) Audit() map[string]string {
	q := s.SQL
	if len(q) > 200 {
		q = q[:200] + "…"
	}
	return map[string]string{"engine": s.Engine, "name": s.Name, "sql": q}
}

// ResultSet is one statement's rows. A nil cell is NULL.
type ResultSet struct {
	Columns   []string    `json:"columns"`
	Rows      [][]*string `json:"rows"`
	Truncated bool        `json:"truncated"`
	// Command is what PostgreSQL reports (e.g. "UPDATE 3").
	Command string `json:"command,omitempty"`
}

type QueryResult struct {
	Results    []ResultSet `json:"results"`
	DurationMS int64       `json:"duration_ms"`
}

const (
	maxQueryLen  = 1 << 20
	maxCellBytes = 4096
	queryTimeout = 60 * time.Second
	tempPrefix   = "mcq_"
)

var tempRe = regexp.MustCompile(`^mcq_[0-9a-f]{12}$`)

// queryEngine is implemented by engines the web UI can use.
type queryEngine interface {
	query(ctx context.Context, rec *Record, sql string, max int) ([]ResultSet, error)
}

func cell(b []byte) *string {
	if b == nil {
		return nil
	}
	if len(b) > maxCellBytes {
		b = b[:maxCellBytes]
	}
	var s string
	if utf8.Valid(b) {
		s = string(b)
	} else {
		n := len(b)
		if n > 64 {
			n = 64
		}
		s = "0x" + hex.EncodeToString(b[:n])
		if n < len(b) {
			s += "…"
		}
	}
	return &s
}

// liveLogins are the temporary logins of statements running now: clearing
// what an interrupted request left behind must not touch them.
var liveLogins sync.Map

// querySlots bounds the statements running at the same time.
var querySlots = make(chan struct{}, 8)

func leftover(name string) bool {
	_, live := liveLogins.Load(name)
	return !live && tempRe.MatchString(name)
}

func tempName() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return tempPrefix + hex.EncodeToString(b)
}

// Query runs sql in a database as a temporary login with its owner's rights.
func (m *Manager) Query(ctx context.Context, spec QuerySpec) (*QueryResult, error) {
	e, err := m.engine(spec.Engine)
	if err != nil {
		return nil, err
	}
	qe, ok := e.(queryEngine)
	if !ok {
		return nil, domains.Invalid(spec.Engine + " databases cannot be opened in the panel")
	}
	if strings.TrimSpace(spec.SQL) == "" || len(spec.SQL) > maxQueryLen {
		return nil, domains.Invalid("enter SQL (at most 1 MB)")
	}
	if spec.MaxRows <= 0 {
		spec.MaxRows = 500
	}
	if spec.MaxRows > 5000 {
		spec.MaxRows = 5000
	}
	// one at a time per database (a slow statement never holds up another
	// customer's), and a few at a time in all
	unlock, err := m.queries.Lock(ctx, spec.Engine+"/"+spec.Name)
	if err != nil {
		return nil, err
	}
	defer unlock()
	select {
	case querySlots <- struct{}{}:
		defer func() { <-querySlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	m.mu.Lock()
	rec, err := m.loadOwned(spec.Engine, spec.Name)
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	start := time.Now()
	res, err := qe.query(ctx, rec, spec.SQL, spec.MaxRows)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, &SQLError{Msg: "the statement took longer than 60 seconds and was stopped"}
		}
		return nil, err
	}
	if res == nil {
		res = []ResultSet{}
	}
	return &QueryResult{Results: res, DurationMS: time.Since(start).Milliseconds()}, nil
}

// ---- MySQL / MariaDB

func (m *MySQL) dropTempLogins(ctx context.Context) {
	out, err := m.CLI.Run(ctx, `SELECT User FROM mysql.user WHERE User LIKE 'mcq\_%';`)
	if err != nil {
		return
	}
	for _, r := range lines(out) {
		if leftover(r[0]) {
			m.CLI.Run(ctx, fmt.Sprintf("DROP USER IF EXISTS '%s'@'localhost';", r[0]))
		}
	}
}

func (m *MySQL) query(ctx context.Context, rec *Record, sql string, max int) ([]ResultSet, error) {
	m.dropTempLogins(ctx)
	user := tempName()
	liveLogins.Store(user, true)
	defer liveLogins.Delete(user)
	pw, err := GeneratePassword()
	if err != nil {
		return nil, err
	}
	// the same grant the database's own login has (CreateDatabase)
	if _, err := m.CLI.Run(ctx, fmt.Sprintf("CREATE USER '%s'@'localhost' IDENTIFIED BY '%s' WITH MAX_USER_CONNECTIONS 1;\nGRANT ALL PRIVILEGES ON %s.* TO '%s'@'localhost';",
		user, pw, grantDB(rec.Name), user), pw); err != nil {
		return nil, err
	}
	defer m.CLI.Run(context.WithoutCancel(ctx), fmt.Sprintf("DROP USER IF EXISTS '%s'@'localhost';", user))

	cfg := mysql.NewConfig()
	cfg.User, cfg.Passwd, cfg.DBName = user, pw, rec.Name
	cfg.Net, cfg.Addr = "unix", m.Socket
	if cfg.Addr == "" {
		cfg.Addr = "/run/mysqld/mysqld.sock"
	}
	cfg.MultiStatements = true
	cfg.AllowAllFiles = false // no LOAD DATA LOCAL from the agent's files
	cfg.Timeout = 10 * time.Second
	if err := cfg.Apply(mysql.Charset("utf8mb4", "")); err != nil {
		return nil, err
	}
	conn, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, err
	}
	db := dbsql.OpenDB(conn)
	defer db.Close()
	db.SetMaxOpenConns(1)
	rows, err := db.QueryContext(ctx, sql)
	if err != nil {
		return nil, &SQLError{Msg: err.Error()}
	}
	defer rows.Close()
	var out []ResultSet
	for {
		cols, err := rows.Columns()
		if err != nil {
			return nil, &SQLError{Msg: err.Error()}
		}
		if len(cols) > 0 {
			rs := ResultSet{Columns: cols, Rows: [][]*string{}}
			vals := make([]dbsql.RawBytes, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			for rows.Next() {
				if len(rs.Rows) >= max {
					rs.Truncated = true
					continue // drain: the next result follows
				}
				if err := rows.Scan(ptrs...); err != nil {
					return nil, &SQLError{Msg: err.Error()}
				}
				row := make([]*string, len(cols))
				for i, v := range vals {
					row[i] = cell(v)
				}
				rs.Rows = append(rs.Rows, row)
			}
			out = append(out, rs)
		}
		if !rows.NextResultSet() {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, &SQLError{Msg: err.Error()}
	}
	return out, nil
}

// ---- PostgreSQL

func (p *Postgres) dropTempLogins(ctx context.Context) {
	out, err := p.CLI.Run(ctx, `SELECT rolname FROM pg_roles WHERE rolname LIKE 'mcq\_%';`)
	if err != nil {
		return
	}
	for _, r := range lines(out) {
		if leftover(r[0]) {
			p.CLI.Run(ctx, "DROP ROLE IF EXISTS "+pgIdent(r[0])+";")
		}
	}
}

func (p *Postgres) query(ctx context.Context, rec *Record, sql string, max int) ([]ResultSet, error) {
	p.dropTempLogins(ctx)
	role := tempName()
	liveLogins.Store(role, true)
	defer liveLogins.Delete(role)
	pw, err := GeneratePassword()
	if err != nil {
		return nil, err
	}
	v, err := scramVerifier(pw)
	if err != nil {
		return nil, err
	}
	// a member of the database's own login: its rights, nothing more
	if _, err := p.CLI.Run(ctx, fmt.Sprintf("CREATE ROLE %s LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION CONNECTION LIMIT 1 PASSWORD '%s' IN ROLE %s;",
		pgIdent(role), v, pgIdent(rec.Name)), pw); err != nil {
		return nil, err
	}
	defer func() {
		bg := context.WithoutCancel(ctx)
		// anything it came to own (after RESET ROLE) goes to the database's login
		p.CLI.RunDB(bg, rec.Name, fmt.Sprintf("REASSIGN OWNED BY %s TO %s;\nDROP OWNED BY %s;", pgIdent(role), pgIdent(rec.Name), pgIdent(role)))
		p.CLI.Run(bg, "DROP ROLE IF EXISTS "+pgIdent(role)+";")
	}()

	addr := p.Addr
	if addr == "" {
		addr = "127.0.0.1:5432"
	}
	// a socket directory, or host:port
	host, port := addr, "5432"
	if !strings.HasPrefix(addr, "/") {
		if h, p, ok := strings.Cut(addr, ":"); ok {
			host, port = h, p
		}
	}
	cfg, err := pgconn.ParseConfig(fmt.Sprintf("host=%s port=%s dbname=%s sslmode=disable connect_timeout=10", host, port, rec.Name))
	if err != nil {
		return nil, err
	}
	cfg.User, cfg.Password = role, pw
	cfg.RuntimeParams["statement_timeout"] = "60000"
	cfg.RuntimeParams["application_name"] = "mycpanel web UI"
	conn, err := pgconn.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, &SQLError{Msg: "connecting as a temporary login: " + err.Error()}
	}
	defer conn.Close(context.WithoutCancel(ctx))
	// new tables belong to the database's login, as when the site makes them
	if _, err := conn.Exec(ctx, "SET ROLE "+pgIdent(rec.Name)).ReadAll(); err != nil {
		return nil, &SQLError{Msg: err.Error()}
	}
	mrr := conn.Exec(ctx, sql)
	var out []ResultSet
	for mrr.NextResult() {
		rr := mrr.ResultReader()
		fields := rr.FieldDescriptions()
		rs := ResultSet{Rows: [][]*string{}}
		for _, f := range fields {
			rs.Columns = append(rs.Columns, f.Name)
		}
		for rr.NextRow() {
			if len(rs.Rows) >= max {
				rs.Truncated = true
				continue
			}
			vals := rr.Values()
			row := make([]*string, len(vals))
			for i, v := range vals {
				row[i] = cell(v)
			}
			rs.Rows = append(rs.Rows, row)
		}
		tag, err := rr.Close()
		if err != nil {
			mrr.Close()
			return nil, &SQLError{Msg: err.Error()}
		}
		rs.Command = tag.String()
		if len(fields) == 0 {
			rs.Columns, rs.Rows = []string{}, [][]*string{}
		}
		out = append(out, rs)
	}
	if err := mrr.Close(); err != nil {
		return nil, &SQLError{Msg: err.Error()}
	}
	return out, nil
}
