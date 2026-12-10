package databases

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

type fakeEngine struct {
	dbs, users map[string]bool
	passwords  map[string]string
	failOn     string // method name that fails
	remote     map[string][]string
	calls      []string
	content    map[string]string // what each database holds (dump/load)
}

func newFake() *fakeEngine {
	return &fakeEngine{dbs: map[string]bool{}, users: map[string]bool{}, passwords: map[string]string{}}
}

func (f *fakeEngine) call(name string) error {
	f.calls = append(f.calls, name)
	if f.failOn == name {
		return &SQLError{Msg: "ERROR: simulated " + name + " failure"}
	}
	return nil
}
func (f *fakeEngine) Kind() string                                             { return "mysql" }
func (f *fakeEngine) DumpExt() string                                          { return ".sql" }
func (f *fakeEngine) Version(context.Context) (string, error)                  { return "8.4-fake", nil }
func (f *fakeEngine) DatabaseExists(_ context.Context, n string) (bool, error) { return f.dbs[n], nil }
func (f *fakeEngine) UserExists(_ context.Context, n string) (bool, error)     { return f.users[n], nil }
func (f *fakeEngine) CreateUser(_ context.Context, n, p string, _ int) error {
	if err := f.call("CreateUser"); err != nil {
		return err
	}
	f.users[n], f.passwords[n] = true, p
	return nil
}
func (f *fakeEngine) CreateDatabase(_ context.Context, n, _ string) error {
	if err := f.call("CreateDatabase"); err != nil {
		return err
	}
	f.dbs[n] = true
	if f.content != nil {
		f.content[n] = ""
	}
	return nil
}
func (f *fakeEngine) DropDatabase(_ context.Context, n string) error {
	if err := f.call("DropDatabase"); err != nil {
		return err
	}
	delete(f.dbs, n)
	return nil
}
func (f *fakeEngine) DropUser(_ context.Context, n string) error {
	if err := f.call("DropUser"); err != nil {
		return err
	}
	delete(f.users, n)
	return nil
}
func (f *fakeEngine) SetPassword(_ context.Context, n, p string) error {
	if err := f.call("SetPassword"); err != nil {
		return err
	}
	f.passwords[n] = p
	return nil
}
func (f *fakeEngine) Sizes(context.Context) (map[string]int64, error) {
	s := map[string]int64{}
	for n := range f.dbs {
		s[n] = 4096
	}
	return s, nil
}
func (f *fakeEngine) CreateLogin(_ context.Context, db, l, p string, ro bool, _ int) error {
	if err := f.call("CreateLogin"); err != nil {
		return err
	}
	f.users[l], f.passwords[l] = true, p
	return nil
}
func (f *fakeEngine) DropLogin(_ context.Context, db, l string) error {
	if err := f.call("DropLogin"); err != nil {
		return err
	}
	delete(f.users, l)
	return nil
}
func (f *fakeEngine) SetRemote(_ context.Context, db, l string, ro bool, p string, hosts []string, _ int) error {
	if err := f.call("SetRemote"); err != nil {
		return err
	}
	f.passwords[l] = p
	f.remote = map[string][]string{l: hosts}
	return nil
}
func (f *fakeEngine) RemoteNeedsPassword() bool                { return true }
func (f *fakeEngine) Listening(context.Context) (bool, string) { return true, "bind_address 127.0.0.1" }
func (f *fakeEngine) Dump(_ context.Context, n string, w io.Writer) error {
	if err := f.call("Dump"); err != nil {
		return err
	}
	_, err := io.WriteString(w, "-- dump of "+n+"\n"+f.content[n])
	return err
}
func (f *fakeEngine) Load(_ context.Context, n, _ string, r io.Reader) error {
	if err := f.call("Load"); err != nil {
		return err
	}
	b, _ := io.ReadAll(r)
	if f.content == nil {
		f.content = map[string]string{}
	}
	f.content[n] = strings.SplitN(string(b), "\n", 2)[1]
	return nil
}
func (f *fakeEngine) Regrant(context.Context, string, []Login) error { return f.call("Regrant") }

func newManager(t *testing.T) (*Manager, *fakeEngine) {
	t.Helper()
	root := t.TempDir()
	f := newFake()
	clock := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	return &Manager{
		Engines: map[string]Engine{"mysql": f}, StateDir: filepath.Join(root, "state"), BackupDir: filepath.Join(root, "bak"),
		MaxConnections: 30, OwnerKnown: func(u string) (bool, error) { return u == "shop" || u == "alice", nil },
		Now: func() time.Time { clock = clock.Add(time.Second); return clock },
	}, f
}

func TestValidation(t *testing.T) {
	for _, c := range []struct{ owner, name string }{
		{"shop", "shop"}, {"shop", "shop_"}, {"shop", "shop__wp"}, {"shop", "other_wp"}, {"shop", "shop_WP"},
		{"shop", "shop_wp;drop"}, {"shop", "shop_wp`"}, {"shop", "shop_" + strings.Repeat("a", 28)}, {"root", "root_db"}, {"Shop", "Shop_db"},
	} {
		if ValidateName(c.owner, c.name) == nil {
			t.Errorf("accepted %q for %q", c.name, c.owner)
		}
	}
	if err := ValidateName("shop", "shop_wp_2"); err != nil {
		t.Error(err)
	}
	for _, p := range []string{"short", "has space in it", "quote'quote'quote", `back\slash\here`, "dq\"dq\"dq\"dq", "tick`tick`tick", strings.Repeat("a", 129)} {
		if ValidatePassword(p) == nil {
			t.Errorf("accepted password %q", p)
		}
	}
	p, _ := GeneratePassword()
	if ValidatePassword(p) != nil || len(p) != 24 {
		t.Errorf("generated %q", p)
	}
}

func TestCreateDryRunThenCreate(t *testing.T) {
	m, f := newManager(t)
	res, err := m.Create(CreateSpec{Engine: "mysql", Owner: "shop", Name: "shop_wp", DryRun: true})
	if err != nil || res.Status != "planned" || res.Password != "" || len(f.calls) != 0 {
		t.Fatalf("%+v %v %v", res, err, f.calls)
	}
	res, err = m.Create(CreateSpec{Engine: "mysql", Owner: "shop", Name: "shop_wp"})
	if err != nil || res.Status != "created" || len(res.Password) != 24 || f.passwords["shop_wp"] != res.Password {
		t.Fatalf("%+v %v", res, err)
	}
	if !strings.Contains(res.Steps[0], "at most 30") {
		t.Errorf("connection cap missing from plan: %v", res.Steps)
	}
	again, err := m.Create(CreateSpec{Engine: "mysql", Owner: "shop", Name: "shop_wp"})
	if err != nil || again.Status != "unchanged" || again.Password != "" {
		t.Errorf("repeat: %+v %v", again, err)
	}
	if _, err := m.Create(CreateSpec{Engine: "mysql", Owner: "alice", Name: "shop_wp"}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("prefix of another owner: %v", err)
	}
	list, _ := m.List()
	if len(list) != 1 || list[0].Owner != "shop" || list[0].SizeBytes == nil || *list[0].SizeBytes != 4096 {
		t.Errorf("list %+v", list)
	}
}

func TestCreateRefusesWhatIsNotOurs(t *testing.T) {
	m, f := newManager(t)
	f.dbs["shop_legacy"] = true
	if _, err := m.Create(CreateSpec{Engine: "mysql", Owner: "shop", Name: "shop_legacy"}); domains.KindOf(err) != domains.KindConflict {
		t.Errorf("existing db: %v", err)
	}
	f.users["shop_app"] = true
	if _, err := m.Create(CreateSpec{Engine: "mysql", Owner: "shop", Name: "shop_app"}); domains.KindOf(err) != domains.KindConflict {
		t.Errorf("existing login: %v", err)
	}
	if _, err := m.Create(CreateSpec{Engine: "mysql", Owner: "bob", Name: "bob_db"}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("owner without a site: %v", err)
	}
	if _, err := m.Create(CreateSpec{Engine: "postgresql", Owner: "shop", Name: "shop_db"}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("unconfigured engine: %v", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("nothing may run: %v", f.calls)
	}
}

func TestFailedCreateRollsBack(t *testing.T) {
	m, f := newManager(t)
	f.failOn = "CreateDatabase"
	_, err := m.Create(CreateSpec{Engine: "mysql", Owner: "shop", Name: "shop_wp", Password: "Secret-Password-123"})
	var me *mutate.Error
	if !errors.As(err, &me) {
		t.Fatalf("got %v", err)
	}
	if f.users["shop_wp"] {
		t.Error("login must be dropped again")
	}
	if _, err := os.Stat(m.recordPath("mysql", "shop_wp")); err == nil {
		t.Error("no record may remain")
	}
}

func TestPasswordReset(t *testing.T) {
	m, f := newManager(t)
	m.Create(CreateSpec{Engine: "mysql", Owner: "shop", Name: "shop_wp"})
	res, err := m.SetPassword(PasswordSpec{Engine: "mysql", Name: "shop_wp"})
	if err != nil || len(res.Password) != 24 || f.passwords["shop_wp"] != res.Password {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := m.SetPassword(PasswordSpec{Engine: "mysql", Name: "shop_wp", Password: "Chosen-Password-42"}); err != nil || f.passwords["shop_wp"] != "Chosen-Password-42" {
		t.Errorf("chosen password: %v", err)
	}
	if _, err := m.SetPassword(PasswordSpec{Engine: "mysql", Name: "shop_nope"}); domains.KindOf(err) != domains.KindNotFound {
		t.Errorf("unknown: %v", err)
	}
	if _, err := m.SetPassword(PasswordSpec{Engine: "mysql", Name: "shop_wp", Password: "x'"}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("bad password: %v", err)
	}
}

func TestDeleteDumpsFirstAndPrunes(t *testing.T) {
	m, f := newManager(t)
	for i := 0; i < keepDumps+2; i++ {
		if _, err := m.Create(CreateSpec{Engine: "mysql", Owner: "shop", Name: "shop_wp"}); err != nil {
			t.Fatal(err)
		}
		f.calls = nil
		res, err := m.Delete(DeleteSpec{Engine: "mysql", Name: "shop_wp"})
		if err != nil || res.Status != "deleted" {
			t.Fatalf("%+v %v", res, err)
		}
		if strings.Join(f.calls, ",") != "Dump,DropDatabase,DropUser" {
			t.Fatalf("order: %v", f.calls)
		}
		if b, err := os.ReadFile(res.Backup); err != nil || len(b) == 0 {
			t.Fatalf("backup %s: %v", res.Backup, err)
		}
	}
	got, _ := filepath.Glob(filepath.Join(m.BackupDir, "mysql-shop_wp-*.sql.gz"))
	if len(got) != keepDumps {
		t.Errorf("kept %d dumps", len(got))
	}
	if len(f.dbs)+len(f.users) != 0 {
		t.Error("server objects remain")
	}
}

func TestFailedDumpDropsNothing(t *testing.T) {
	m, f := newManager(t)
	m.Create(CreateSpec{Engine: "mysql", Owner: "shop", Name: "shop_wp"})
	f.failOn = "Dump"
	if _, err := m.Delete(DeleteSpec{Engine: "mysql", Name: "shop_wp"}); err == nil {
		t.Fatal("expected error")
	}
	if !f.dbs["shop_wp"] || !f.users["shop_wp"] {
		t.Error("nothing may be dropped without a backup")
	}
	if left, _ := filepath.Glob(filepath.Join(m.BackupDir, "*")); len(left) != 0 {
		t.Errorf("partial dump left behind: %v", left)
	}
}

func TestDeleteRetryAfterPartialFailureCompletes(t *testing.T) {
	m, f := newManager(t)
	m.Create(CreateSpec{Engine: "mysql", Owner: "shop", Name: "shop_wp"})
	f.failOn = "DropUser"
	if _, err := m.Delete(DeleteSpec{Engine: "mysql", Name: "shop_wp"}); err == nil {
		t.Fatal("expected error")
	}
	f.failOn = ""
	res, err := m.Delete(DeleteSpec{Engine: "mysql", Name: "shop_wp"})
	if err != nil || res.Status != "deleted" || res.Backup != "" {
		t.Fatalf("retry: %+v %v", res, err)
	}
	if f.users["shop_wp"] {
		t.Error("login not dropped on retry")
	}
}

func TestOwnedBy(t *testing.T) {
	m, _ := newManager(t)
	m.Create(CreateSpec{Engine: "mysql", Owner: "shop", Name: "shop_wp"})
	m.Create(CreateSpec{Engine: "mysql", Owner: "alice", Name: "alice_db"})
	got, _ := m.OwnedBy("shop")
	if strings.Join(got, ",") != "mysql:shop_wp" {
		t.Errorf("%v", got)
	}
}

func TestSecretsAreScrubbedFromErrors(t *testing.T) {
	c := CLI{Cmd: []string{"sh", "-c", "cat >&2; exit 1"}}
	_, err := c.Run(context.Background(), "ALTER USER x IDENTIFIED BY 'Hunter2-Hunter2'", "Hunter2-Hunter2")
	if err == nil || strings.Contains(err.Error(), "Hunter2") || !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("got %v", err)
	}
}

// RFC 7677 test vector: user "user", password "pencil", salt W22ZaJ0SNY7soEsUEjb6gQ==, 4096 iterations.
func TestSCRAMVerifierMatchesRFC7677(t *testing.T) {
	salt := []byte{0x5b, 0x6d, 0x99, 0x68, 0x9d, 0x12, 0x35, 0x8e, 0xec, 0xa0, 0x4b, 0x14, 0x12, 0x36, 0xfa, 0x81}
	got := scramWithSalt("pencil", salt, 4096)
	// StoredKey/ServerKey derived from the RFC's SaltedPassword
	want := "SCRAM-SHA-256$4096:W22ZaJ0SNY7soEsUEjb6gQ==$WG5d8oPm3OtcPnkdi4Uo7BkeZkBFzpcXkuLmtbsT4qY=:wfPLwcE6nTWhTAmQ7tl2KeoiWGPlZqQxSrmfPwDl2dU="
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestExtraLoginsAndRemoteHosts(t *testing.T) {
	m, f := newManager(t)
	m.Create(CreateSpec{Engine: "mysql", Owner: "shop", Name: "shop_wp"})

	if _, err := m.CreateLogin(LoginSpec{Engine: "mysql", Name: "shop_wp", Login: "alice_ro"}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("login must carry the owner prefix: %v", err)
	}
	if _, err := m.CreateLogin(LoginSpec{Engine: "mysql", Name: "shop_wp", Login: "shop_wp"}); err == nil {
		t.Error("main login name accepted")
	}
	dry, _ := m.CreateLogin(LoginSpec{Engine: "mysql", Name: "shop_wp", Login: "shop_ro", ReadOnly: true, DryRun: true})
	if f.users["shop_ro"] || !strings.Contains(strings.Join(dry.Steps, " "), "read-only") {
		t.Fatalf("dry run: %+v", dry)
	}
	res, err := m.CreateLogin(LoginSpec{Engine: "mysql", Name: "shop_wp", Login: "shop_ro", ReadOnly: true})
	if err != nil || len(res.Password) != 24 || !f.users["shop_ro"] {
		t.Fatalf("%+v %v", res, err)
	}
	recs, _ := m.List()
	if len(recs[0].Logins) != 1 || !recs[0].Logins[0].ReadOnly {
		t.Errorf("record %+v", recs[0])
	}
	if again, _ := m.CreateLogin(LoginSpec{Engine: "mysql", Name: "shop_wp", Login: "shop_ro", ReadOnly: true}); again.Status != "unchanged" || again.Password != "" {
		t.Errorf("repeat must not change the password: %+v", again)
	}
	if _, err := m.SetPassword(PasswordSpec{Engine: "mysql", Name: "shop_wp", Login: "shop_ro"}); err != nil {
		t.Error(err)
	}

	for _, bad := range [][]string{{"0.0.0.0/0"}, {"10.0.0.0/4"}, {"db.example.com"}, {"::"}, {"2001:db8::/32"}} {
		if _, err := m.SetHosts(HostsSpec{Engine: "mysql", Name: "shop_wp", Login: "shop_ro", Hosts: bad}); domains.KindOf(err) != domains.KindInvalid {
			t.Errorf("%v: %v", bad, err)
		}
	}
	h, err := m.SetHosts(HostsSpec{Engine: "mysql", Name: "shop_wp", Login: "shop_ro", Hosts: []string{"203.0.113.7", " 198.51.100.0/24", "203.0.113.7", "2001:db8::1"}})
	if err != nil || h.Password == "" || len(f.remote["shop_ro"]) != 3 {
		t.Fatalf("%+v %v %v", h, err, f.remote)
	}
	if !strings.Contains(strings.Join(h.Notes, " "), "local connections only") {
		t.Errorf("must warn that the server is not listening remotely: %v", h.Notes)
	}
	recs, _ = m.List()
	if strings.Join(recs[0].Logins[0].RemoteHosts, ",") != "198.51.100.0/24,2001:db8::1,203.0.113.7" {
		t.Errorf("hosts %v", recs[0].Logins[0].RemoteHosts)
	}

	f.failOn = "SetRemote"
	if _, err := m.SetHosts(HostsSpec{Engine: "mysql", Name: "shop_wp", Hosts: []string{"192.0.2.1"}}); err == nil {
		t.Fatal("expected failure")
	}
	if recs, _ = m.List(); len(recs[0].RemoteHosts) != 0 {
		t.Error("record must be restored after a failed change")
	}
	f.failOn = ""

	del, err := m.DeleteLogin(LoginDeleteSpec{Engine: "mysql", Name: "shop_wp", Login: "shop_ro"})
	if err != nil || f.users["shop_ro"] || del.Status != "deleted" {
		t.Fatalf("%+v %v", del, err)
	}
	m.CreateLogin(LoginSpec{Engine: "mysql", Name: "shop_wp", Login: "shop_app"})
	f.calls = nil
	m.Delete(DeleteSpec{Engine: "mysql", Name: "shop_wp"})
	if f.users["shop_app"] || f.users["shop_wp"] || callIdx(f.calls, "DropLogin") < 0 {
		t.Errorf("deleting the database must drop its extra logins: %v", f.calls)
	}
}

func callIdx(calls []string, name string) int {
	for i, c := range calls {
		if c == name {
			return i
		}
	}
	return -1
}

func TestNormalizeHosts(t *testing.T) {
	got, err := NormalizeHosts([]string{"10.1.2.3/8", "192.0.2.5/32", "2001:DB8::1"})
	if err != nil || strings.Join(got, ",") != "10.0.0.0/8,192.0.2.5,2001:db8::1" {
		t.Errorf("%v %v", got, err)
	}
	if mysqlHost("198.51.100.0/24") != "198.51.100.0/255.255.255.0" || pgCIDR("192.0.2.5") != "192.0.2.5/32" || pgCIDR("2001:db8::1") != "2001:db8::1/128" {
		t.Error("host forms")
	}
}
