package files

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

// MaxEdit is the largest file opened in the editor.
const MaxEdit = 2 << 20

// Manager runs the helper (this binary, "file-helper HOME") as the
// account: AsUser turns its argv into one that runs as the user, in
// production systemd-run --uid --slice --pipe, so the account's limits and
// quota apply.
type Manager struct {
	HomeBase string
	Exe      string
	AsUser   func(user, home string, argv []string) []string
	Accounts func() ([]string, error)
	// Timeout bounds one operation (default 2 h: big archives).
	Timeout time.Duration
}

func (m *Manager) home(user string) (string, error) {
	if err := domains.ValidateUser(user); err != nil {
		return "", err
	}
	accs, err := m.Accounts()
	if err != nil {
		return "", err
	}
	for _, a := range accs {
		if a == user {
			return filepath.Join(m.HomeBase, user), nil
		}
	}
	return "", domains.NotFound("no mycpanel site belongs to the account " + user)
}

// run executes req as user; stdin follows the request line, stdout gets
// the helper's output.
func (m *Manager) run(ctx context.Context, user string, req Request, stdin io.Reader, stdout io.Writer) error {
	home, err := m.home(user)
	if err != nil {
		return err
	}
	line, _ := json.Marshal(req)
	in := io.MultiReader(bytes.NewReader(append(line, '\n')))
	if stdin != nil {
		in = io.MultiReader(bytes.NewReader(append(line, '\n')), stdin)
	}
	timeout := m.Timeout
	if timeout == 0 {
		timeout = 2 * time.Hour
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	argv := m.AsUser(user, home, []string{m.Exe, "file-helper", home})
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, stdout, &stderr
	err = cmd.Run()
	if err == nil {
		return nil
	}
	var fe Error
	if line := lastLine(stderr.String()); json.Unmarshal([]byte(line), &fe) == nil && fe.Msg != "" {
		switch fe.Kind {
		case "not_found":
			return domains.NotFound(fe.Msg)
		case "conflict":
			return domains.Conflict(fe.Msg)
		case "invalid", "denied":
			return domains.Invalid(fe.Msg)
		}
		return errors.New(fe.Msg)
	}
	if ctx.Err() != nil {
		return fmt.Errorf("file operation timed out after %s", timeout)
	}
	return fmt.Errorf("file helper: %v %s", err, strings.TrimSpace(stderr.String()))
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}

func (m *Manager) runJSON(ctx context.Context, user string, req Request, stdin io.Reader, v any) error {
	var out bytes.Buffer
	if err := m.run(ctx, user, req, stdin, &out); err != nil {
		return err
	}
	return json.Unmarshal(out.Bytes(), v)
}

func (m *Manager) List(ctx context.Context, user, p string) (*Listing, error) {
	var l Listing
	return &l, m.runJSON(ctx, user, Request{Op: "list", Path: p}, nil, &l)
}

func (m *Manager) Stat(ctx context.Context, user, p string) (*Entry, error) {
	var e Entry
	return &e, m.runJSON(ctx, user, Request{Op: "stat", Path: p}, nil, &e)
}

// Read streams a file to w after before(entry) (to set headers); max > 0
// refuses larger files. A failure after before has been called means the
// stream broke off.
func (m *Manager) Read(ctx context.Context, user, p string, max int64, before func(*Entry) io.Writer) error {
	e, err := m.Stat(ctx, user, p)
	if err != nil {
		return err
	}
	if e.Type != "file" {
		return domains.Invalid(p + ": not a regular file")
	}
	if max > 0 && e.Size > max {
		return domains.Invalid(p + ": too large to open here; download it instead")
	}
	return m.run(ctx, user, Request{Op: "read", Path: p, Max: max}, nil, before(e))
}

// Write creates or replaces a file with r's content.
func (m *Manager) Write(ctx context.Context, user string, req Request, r io.Reader) (*OpResult, error) {
	req.Op = "write"
	var res OpResult
	return &res, m.runJSON(ctx, user, req, r, &res)
}

// OpSpec is one of the operations without data.
type OpSpec struct {
	User string `json:"user"`
	Request
}

var ops = map[string]bool{"mkdir": true, "rename": true, "copy": true, "delete": true, "chmod": true, "extract": true, "compress": true}

func (m *Manager) Do(ctx context.Context, spec OpSpec) (*OpResult, error) {
	if !ops[spec.Op] {
		return nil, domains.Invalid("operation must be one of mkdir, rename, copy, delete, chmod, extract, compress")
	}
	var res OpResult
	return &res, m.runJSON(ctx, spec.User, spec.Request, nil, &res)
}
