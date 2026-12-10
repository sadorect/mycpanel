package databases

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// CLI runs a database client with SQL on stdin, so statements (and the
// passwords in them) never appear in the process list.
type CLI struct {
	Cmd     []string // e.g. mysql --no-defaults -u root -N -B
	DumpCmd []string // the database name is appended
	// LoadCmd reads a dump on stdin into a database; the engine appends
	// its own arguments (the database name, and the role for pg_restore).
	LoadCmd []string
}

// SQLError is a statement the server rejected. Msg has secrets removed.
type SQLError struct{ Msg string }

func (e *SQLError) Error() string { return e.Msg }

func scrub(s string, secrets []string) string {
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[redacted]")
		}
	}
	return s
}

// Run executes sql and returns stdout. secrets are removed from any error.
func (c CLI) Run(ctx context.Context, sql string, secrets ...string) (string, error) {
	cmd := exec.CommandContext(ctx, c.Cmd[0], c.Cmd[1:]...)
	cmd.Stdin = strings.NewReader(sql)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		if len(msg) > 2000 {
			msg = msg[:2000]
		}
		return "", &SQLError{Msg: scrub(msg, secrets)}
	}
	return out.String(), nil
}

// Dump streams a dump of db to w.
func (c CLI) Dump(ctx context.Context, db string, w io.Writer) error {
	args := append(append([]string{}, c.DumpCmd[1:]...), db)
	cmd := exec.CommandContext(ctx, c.DumpCmd[0], args...)
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = w, &stderr
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return &SQLError{Msg: fmt.Sprintf("%s failed: %s", c.DumpCmd[0], strings.TrimSpace(stderr.String()))}
		}
		return err
	}
	return nil
}

// Load streams r into LoadCmd with extra appended.
func (c CLI) Load(ctx context.Context, r io.Reader, extra ...string) error {
	if len(c.LoadCmd) == 0 {
		return errors.New("no restore command configured")
	}
	args := append(append([]string{}, c.LoadCmd[1:]...), extra...)
	cmd := exec.CommandContext(ctx, c.LoadCmd[0], args...)
	var stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = r, io.Discard, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 2000 {
			msg = msg[len(msg)-2000:]
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return &SQLError{Msg: fmt.Sprintf("%s failed: %s", c.LoadCmd[0], msg)}
		}
		return err
	}
	return nil
}

// lines splits tab-separated client output into rows.
func lines(out string) [][]string {
	var rows [][]string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l != "" {
			rows = append(rows, strings.Split(l, "\t"))
		}
	}
	return rows
}

// RunDB is Run connected to database db (psql: a later -d wins).
func (c CLI) RunDB(ctx context.Context, db, sql string, secrets ...string) (string, error) {
	c.Cmd = append(append([]string{}, c.Cmd...), "-d", db)
	return c.Run(ctx, sql, secrets...)
}
