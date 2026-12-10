package databases

import (
	"context"
	"io"
)

// Engine is one database server. Names and passwords reaching it are
// already validated (identifier and password patterns exclude every quote
// character), and identifiers are still quoted in every statement.
type Engine interface {
	Kind() string
	Version(ctx context.Context) (string, error)
	DatabaseExists(ctx context.Context, name string) (bool, error)
	UserExists(ctx context.Context, name string) (bool, error)
	CreateUser(ctx context.Context, name, password string, maxConn int) error
	CreateDatabase(ctx context.Context, name, owner string) error
	DropDatabase(ctx context.Context, name string) error // IF EXISTS
	DropUser(ctx context.Context, name string) error     // IF EXISTS
	SetPassword(ctx context.Context, name, password string) error
	Sizes(ctx context.Context) (map[string]int64, error)
	Dump(ctx context.Context, name string, w io.Writer) error
	DumpExt() string
	// Load reads a dump made by Dump into the (empty, existing) database,
	// creating objects as owner.
	Load(ctx context.Context, name, owner string, r io.Reader) error
	// Regrant re-applies what a drop and re-create loses for extra logins
	// (PostgreSQL: CONNECT and the read-only grants; MySQL keeps grants).
	Regrant(ctx context.Context, db string, logins []Login) error

	// CreateLogin adds a local login for db: full access, or read-only.
	CreateLogin(ctx context.Context, db, login, password string, readOnly bool, maxConn int) error
	// DropLogin removes an extra login (and every host entry of it).
	DropLogin(ctx context.Context, db, login string) error
	// SetRemote makes login reachable from exactly hosts (besides local).
	// MySQL needs the password for new host entries (RemoteNeedsPassword);
	// PostgreSQL's access is the pg_hba file (SyncHBA) and ignores it.
	SetRemote(ctx context.Context, db, login string, readOnly bool, password string, hosts []string, maxConn int) error
	RemoteNeedsPassword() bool
	// Listening describes the server's network listener, for notes.
	Listening(ctx context.Context) (local bool, desc string)
}

// hbaSyncer is implemented by engines whose remote access is a file.
type hbaSyncer interface {
	SyncHBA(ctx context.Context, rules []HBARule) error
}
