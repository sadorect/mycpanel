// Package execx runs external tools without a shell.
package execx

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// Runner abstracts command execution so tests and sandbox mode need no root.
type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

// Exec runs the command and, on failure, appends the tool's stderr to the
// error (it ends up in the audit log, never in an HTTP response body).
func Exec(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(ee.Stderr) > 0 {
		msg := strings.TrimSpace(string(ee.Stderr))
		if len(msg) > 2000 {
			msg = msg[:2000]
		}
		err = &ExitError{Err: err, Stderr: msg}
	}
	return out, err
}

// ExitError carries the tool's stderr, e.g. the output of a failed config test.
type ExitError struct {
	Err    error
	Stderr string
}

func (e *ExitError) Error() string { return fmt.Sprintf("%v: %s", e.Err, e.Stderr) }
func (e *ExitError) Unwrap() error { return e.Err }

// RunnerIn is a Runner that feeds stdin (for secrets: never in arguments).
type RunnerIn func(ctx context.Context, stdin, name string, args ...string) ([]byte, error)

// ExecIn runs the command with stdin; stderr is attached to failures.
func ExecIn(ctx context.Context, stdin, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(ee.Stderr) > 0 {
		msg := strings.TrimSpace(string(ee.Stderr))
		if len(msg) > 2000 {
			msg = msg[:2000]
		}
		err = &ExitError{Err: err, Stderr: msg}
	}
	return out, err
}
