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
}
