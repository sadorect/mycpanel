package server

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/databases"
)

// memEngine is a minimal in-memory engine for HTTP-level tests.
type memEngine struct{ dbs map[string]bool }

func (e *memEngine) Kind() string                                             { return "mysql" }
func (e *memEngine) DumpExt() string                                          { return ".sql" }
func (e *memEngine) Version(context.Context) (string, error)                  { return "8.4", nil }
func (e *memEngine) DatabaseExists(_ context.Context, n string) (bool, error) { return e.dbs[n], nil }
func (e *memEngine) UserExists(context.Context, string) (bool, error)         { return false, nil }
func (e *memEngine) CreateUser(context.Context, string, string, int) error    { return nil }
func (e *memEngine) CreateDatabase(_ context.Context, n, _ string) error      { e.dbs[n] = true; return nil }
func (e *memEngine) DropDatabase(_ context.Context, n string) error           { delete(e.dbs, n); return nil }
func (e *memEngine) DropUser(context.Context, string) error                   { return nil }
func (e *memEngine) SetPassword(context.Context, string, string) error {
	return &databases.SQLError{Msg: "ERROR 2002: Can't connect to local MySQL server"}
}
func (e *memEngine) Sizes(context.Context) (map[string]int64, error)          { return map[string]int64{}, nil }
func (e *memEngine) Load(context.Context, string, string, io.Reader) error    { return nil }
func (e *memEngine) Regrant(context.Context, string, []databases.Login) error { return nil }
func (e *memEngine) Dump(_ context.Context, n string, w io.Writer) error {
	_, err := io.WriteString(w, "-- "+n)
	return err
}

func TestDatabaseRoutesRedactPasswords(t *testing.T) {
	var buf bytes.Buffer
	s := newServer(&buf)
	root := t.TempDir()
	s.Databases = &databases.Manager{Engines: map[string]databases.Engine{"mysql": &memEngine{dbs: map[string]bool{}}},
		StateDir: filepath.Join(root, "s"), BackupDir: filepath.Join(root, "b"), MaxConnections: 30}
	me := os.Getuid()

	code, res := post(t, s, "/v1/databases", "application/json", `{"engine":"mysql","owner":"shop","name":"shop_wp","password":"Very-Secret-Pass-1"}`, me)
	if code != 200 || res["status"] != "created" || res["password"] != "Very-Secret-Pass-1" {
		t.Fatalf("%d %v", code, res)
	}
	code, res = post(t, s, "/v1/databases/password", "application/json", `{"engine":"mysql","name":"shop_wp","password":"Other-Secret-Pass-2"}`, me)
	if code != 502 || !strings.Contains(res["detail"].(string), "Can't connect") {
		t.Errorf("server down must be a 502 with the server's message: %d %v", code, res)
	}
	if strings.Contains(buf.String(), "Very-Secret") || strings.Contains(buf.String(), "Other-Secret") || !strings.Contains(buf.String(), "[redacted]") {
		t.Fatalf("password reached the audit log:\n%s", buf.String())
	}
	if code, _ := post(t, s, "/v1/databases", "application/json", `{"engine":"mysql","owner":"shop","name":"evil_db"}`, me); code != 400 {
		t.Errorf("foreign prefix: %d", code)
	}
	if code, _ := post(t, s, "/v1/databases/delete", "application/json", `{"engine":"mysql","name":"shop_nope"}`, me); code != 404 {
		t.Errorf("unknown: %d", code)
	}
	code, res = post(t, s, "/v1/databases/delete", "application/json", `{"engine":"mysql","name":"shop_wp"}`, me)
	if code != 200 || res["status"] != "deleted" {
		t.Errorf("delete: %d %v", code, res)
	}
}

func (e *memEngine) CreateLogin(context.Context, string, string, string, bool, int) error { return nil }
func (e *memEngine) DropLogin(context.Context, string, string) error                      { return nil }
func (e *memEngine) SetRemote(context.Context, string, string, bool, string, []string, int) error {
	return nil
}
func (e *memEngine) RemoteNeedsPassword() bool                { return true }
func (e *memEngine) Listening(context.Context) (bool, string) { return false, "" }
