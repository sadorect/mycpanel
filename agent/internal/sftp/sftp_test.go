package sftp

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
)

func genKey(t *testing.T, args ...string) string {
	t.Helper()
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen not installed")
	}
	p := filepath.Join(t.TempDir(), "k")
	if out, err := exec.Command("ssh-keygen", append([]string{"-q", "-N", "", "-C", "tosin@laptop", "-f", p}, args...)...).CombinedOutput(); err != nil {
		t.Skipf("ssh-keygen %v: %s", args, out)
	}
	b, _ := os.ReadFile(p + ".pub")
	return strings.TrimSpace(string(b))
}

func fingerprint(t *testing.T, line string) string {
	p := filepath.Join(t.TempDir(), "k.pub")
	os.WriteFile(p, []byte(line+"\n"), 0o644)
	out, _ := exec.Command("ssh-keygen", "-l", "-f", p).Output()
	return strings.Fields(string(out))[1]
}

func TestParseRealKeys(t *testing.T) {
	for _, args := range [][]string{{"-t", "ed25519"}, {"-t", "ecdsa", "-b", "384"}, {"-t", "rsa", "-b", "3072"}} {
		line := genKey(t, args...)
		k, err := ParseKey(line)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if k.Fingerprint != fingerprint(t, line) || k.Comment != "tosin@laptop" {
			t.Errorf("%v: %+v, ssh-keygen says %s", args, k, fingerprint(t, line))
		}
		if args[1] == "rsa" && k.Bits != 3072 {
			t.Errorf("bits %d", k.Bits)
		}
	}
	weak := genKey(t, "-t", "rsa", "-b", "1024")
	if _, err := ParseKey(weak); err == nil || !strings.Contains(err.Error(), "2048") {
		t.Errorf("1024-bit RSA: %v", err)
	}
	ed := genKey(t, "-t", "ed25519")
	f := strings.Fields(ed)
	for _, bad := range []string{
		`command="rm -rf /" ` + ed, `from="10.0.0.1" ` + ed, "ssh-dss " + f[1], "ssh-rsa " + f[1], f[0] + " not-base64!!",
		f[0], ed + "\nssh-ed25519 AAAA", "",
	} {
		if _, err := ParseKey(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	keys, err := ParseKeys([]string{ed, "", ed, genKey(t, "-t", "ed25519")})
	if err != nil || len(keys) != 2 {
		t.Errorf("dedupe: %v %v", keys, err)
	}
}

type fakeHost struct {
	members   map[string]bool
	pwState   map[string]string
	groupOK   bool
	sshdFails bool
	calls     []string
	stdin     []string
}

func (f *fakeHost) run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, call)
	switch {
	case name == "id":
		if f.members[args[2]] {
			return []byte("shop mycpanel-sftp\n"), nil
		}
		return []byte("shop\n"), nil
	case name == "passwd":
		return []byte(args[2] + " " + f.pwState[args[2]] + " 2026-12-10 0 99999 7 -1\n"), nil
	case name == "getent":
		if f.groupOK {
			return []byte("mycpanel-sftp:x:999:\n"), nil
		}
		return nil, errors.New("exit 2")
	case name == "groupadd":
		f.groupOK = true
	case name == "gpasswd" && args[0] == "-a":
		f.members[args[1]] = true
	case name == "gpasswd" && args[0] == "-d":
		delete(f.members, args[1])
	case name == "usermod":
		f.pwState[args[3]] = "NP"
	case name == "sshd" && f.sshdFails:
		return nil, &execx.ExitError{Err: errors.New("exit 255"), Stderr: "/etc/ssh/sshd_config.d/mycpanel-sftp.conf line 5: Bad configuration option"}
	case name == "systemctl" && args[0] == "is-active":
		return []byte("active\n"), nil
	}
	return nil, nil
}

func (f *fakeHost) runIn(_ context.Context, stdin, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	f.stdin = append(f.stdin, stdin)
	return nil, nil
}

func newManager(t *testing.T) (*Manager, *fakeHost) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "home", "shop"), 0o711)
	os.MkdirAll(filepath.Join(root, "etc", "ssh", "sshd_config.d"), 0o755)
	f := &fakeHost{members: map[string]bool{}, pwState: map[string]string{"shop": "L"}}
	return &Manager{
		Group: "mycpanel-sftp", DropIn: filepath.Join(root, "etc/ssh/sshd_config.d/mycpanel-sftp.conf"), KeysDir: filepath.Join(root, "etc/ssh/mycpanel-keys"),
		HomeBase: filepath.Join(root, "home"), Service: "ssh", TestCmd: []string{"sshd", "-t"}, Passwords: true,
		Run: f.run, RunIn: f.runIn, Users: &domains.SandboxUsers{File: filepath.Join(root, "passwd"), HomeBase: filepath.Join(root, "home")},
		Accounts: func() ([]string, error) { return []string{"shop"}, nil },
	}, f
}

func indexOf(calls []string, prefix string) int {
	for i, c := range calls {
		if strings.HasPrefix(c, prefix) {
			return i
		}
	}
	return -1
}

func TestEnableAndDisable(t *testing.T) {
	m, f := newManager(t)
	dry, err := m.Enable(Spec{User: "shop", DryRun: true})
	if err != nil || dry.Status != "planned" || f.members["shop"] {
		t.Fatalf("%+v %v", dry, err)
	}
	if _, err := os.Stat(m.DropIn); err == nil {
		t.Fatal("dry run wrote the sshd config")
	}
	res, err := m.Enable(Spec{User: "shop"})
	if err != nil || res.Status != "enabled" || !f.members["shop"] {
		t.Fatalf("%+v %v", res, err)
	}
	b, _ := os.ReadFile(m.DropIn)
	for _, want := range []string{"Match Group mycpanel-sftp", "ChrootDirectory %h", "ForceCommand internal-sftp -u 0022", "AuthorizedKeysFile " + m.KeysDir + "/%u", "X11Forwarding no", "PermitTTY no", "PasswordAuthentication yes"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("drop-in missing %q", want)
		}
	}
	test, reload, join := indexOf(f.calls, "sshd -t"), indexOf(f.calls, "systemctl reload -- ssh.service"), indexOf(f.calls, "gpasswd -a shop")
	if !(test >= 0 && test < reload && reload < join) {
		t.Errorf("order must be: test, reload, then grant access:\n%s", strings.Join(f.calls, "\n"))
	}
	if fi, _ := os.Stat(m.home("shop")); fi.Mode().Perm() != 0o751 {
		t.Errorf("home mode %v", fi.Mode().Perm())
	}
	if f.pwState["shop"] != "NP" {
		t.Error("locked marker must be replaced so key logins work")
	}
	if strings.Contains(strings.Join(res.Notes, " "), "no password or key") == false {
		t.Error("expected a note that the account cannot log in yet")
	}
	if again, _ := m.Enable(Spec{User: "shop"}); again.Status != "unchanged" {
		t.Errorf("repeat: %s", again.Status)
	}

	f.calls = nil
	res, err = m.Disable(Spec{User: "shop"})
	if err != nil || f.members["shop"] || indexOf(f.calls, "loginctl terminate-user shop") < 0 {
		t.Fatalf("disable: %+v %v %v", res, err, f.calls)
	}
}

func TestBrokenSSHDConfigIsRolledBackBeforeReload(t *testing.T) {
	m, f := newManager(t)
	f.sshdFails = true
	_, err := m.Enable(Spec{User: "shop"})
	if err == nil || !strings.Contains(err.Error(), "Bad configuration option") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(m.DropIn); err == nil {
		t.Error("broken drop-in left in place")
	}
	if indexOf(f.calls, "systemctl reload") >= 0 || f.members["shop"] {
		t.Error("sshd reloaded or access granted despite a failed test")
	}
}

func TestForeignDropInIsAConflict(t *testing.T) {
	m, _ := newManager(t)
	os.WriteFile(m.DropIn, []byte("Match User bob\n"), 0o644)
	if _, err := m.Enable(Spec{User: "shop"}); domains.KindOf(err) != domains.KindConflict {
		t.Fatalf("got %v", err)
	}
}

func TestPasswordsGoThroughStdinOnly(t *testing.T) {
	m, f := newManager(t)
	res, err := m.SetPassword(PasswordSpec{User: "shop"})
	if err != nil || len(res.Password) != 24 {
		t.Fatalf("%+v %v", res, err)
	}
	if f.stdin[0] != "shop:"+res.Password+"\n" || strings.Contains(strings.Join(f.calls, " "), res.Password) {
		t.Error("password must be passed on stdin, never as an argument")
	}
	if _, err := m.SetPassword(PasswordSpec{User: "shop", Password: "short"}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("weak password: %v", err)
	}
	if _, err := m.SetPassword(PasswordSpec{User: "ghost"}); domains.KindOf(err) != domains.KindNotFound {
		t.Errorf("unknown account: %v", err)
	}
	m.Passwords = false
	if _, err := m.SetPassword(PasswordSpec{User: "shop"}); domains.KindOf(err) != domains.KindInvalid {
		t.Errorf("passwords disabled: %v", err)
	}
	m.Passwords = true
	m.Enable(Spec{User: "shop"})
	b, _ := os.ReadFile(m.DropIn)
	if !strings.Contains(string(b), "PasswordAuthentication yes") {
		t.Error("drop-in")
	}
}

func TestKeysFile(t *testing.T) {
	m, _ := newManager(t)
	k1, k2 := genKey(t, "-t", "ed25519"), genKey(t, "-t", "ecdsa")
	res, err := m.SetKeys(KeysSpec{User: "shop", Add: []string{k1}})
	if err == nil {
		res, err = m.SetKeys(KeysSpec{User: "shop", Add: []string{k2, k1}}) // k1 again: deduped
	}
	if err != nil || len(res.Keys) != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	b, _ := os.ReadFile(m.keysFile("shop"))
	if !strings.HasPrefix(string(b), marker) || strings.Count(string(b), "\n") != 3 {
		t.Errorf("keys file:\n%s", b)
	}
	st, _ := m.List()
	if len(st) != 1 || len(st[0].Keys) != 2 {
		t.Errorf("list %+v", st)
	}
	if _, err := m.SetKeys(KeysSpec{User: "shop", Add: []string{genKey(t, "-t", "ed25519"), `command="id" ` + k1}}); err == nil {
		t.Error("options accepted")
	}
	if b2, _ := os.ReadFile(m.keysFile("shop")); string(b2) != string(b) {
		t.Error("a rejected update must not change the file")
	}
	res, _ = m.SetKeys(KeysSpec{User: "shop", Remove: []string{res.Keys[0].Fingerprint}})
	if st, _ := m.List(); len(st[0].Keys) != 1 || st[0].Keys[0].Fingerprint != res.Keys[0].Fingerprint {
		t.Errorf("remove: %+v", st[0].Keys)
	}
	m.Forget("shop")
	if _, err := os.Stat(m.keysFile("shop")); err == nil {
		t.Error("forget")
	}
}

// The real sshd must accept the drop-in inside an Ubuntu-style main config,
// apply it to members only, and leave everyone else's settings alone.
func TestDropInWithRealSSHD(t *testing.T) {
	sshd := "/usr/sbin/sshd"
	if _, err := os.Stat(sshd); err != nil {
		t.Skip("sshd not installed")
	}
	me, _ := user.Current()
	g, err := user.LookupGroupId(me.Gid)
	if err != nil {
		t.Skip(err)
	}
	d := t.TempDir()
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", d+"/hostkey").CombinedOutput(); err != nil {
		t.Skipf("%s", out)
	}
	m := &Manager{Group: g.Name, KeysDir: "/etc/ssh/mycpanel-keys", Passwords: true}
	os.MkdirAll(d+"/conf.d", 0o755)
	os.WriteFile(d+"/conf.d/mycpanel-sftp.conf", []byte(m.renderDropIn()), 0o644)
	os.WriteFile(d+"/sshd_config", []byte("Include "+d+"/conf.d/*.conf\nHostKey "+d+"/hostkey\nPidFile "+d+"/pid\nKbdInteractiveAuthentication no\nPasswordAuthentication no\nUsePAM yes\nX11Forwarding yes\nPrintMotd no\nSubsystem sftp /usr/lib/openssh/sftp-server\n"), 0o644)
	if out, err := exec.Command(sshd, "-t", "-f", d+"/sshd_config").CombinedOutput(); err != nil {
		t.Fatalf("sshd -t rejected the drop-in: %s", out)
	}
	eff := func(u string) map[string]string {
		out, err := exec.Command(sshd, "-T", "-f", d+"/sshd_config", "-C", "user="+u+",host=h,addr=127.0.0.1").CombinedOutput()
		if err != nil {
			t.Fatalf("sshd -T: %s", out)
		}
		m := map[string]string{}
		for _, l := range strings.Split(string(out), "\n") {
			if f := strings.SplitN(l, " ", 2); len(f) == 2 {
				m[f[0]] = f[1]
			}
		}
		return m
	}
	member := eff(me.Username)
	for k, want := range map[string]string{"chrootdirectory": "%h", "forcecommand": "internal-sftp -u 0022", "x11forwarding": "no", "permittty": "no",
		"allowtcpforwarding": "no", "allowagentforwarding": "no", "permittunnel": "no", "passwordauthentication": "yes", "authorizedkeysfile": "/etc/ssh/mycpanel-keys/%u"} {
		if member[k] != want {
			t.Errorf("member %s = %q, want %q", k, member[k], want)
		}
	}
	other := eff("root")
	for k, want := range map[string]string{"chrootdirectory": "none", "forcecommand": "none", "x11forwarding": "yes", "passwordauthentication": "no", "permittty": "yes"} {
		if other[k] != want {
			t.Errorf("non-member %s = %q, want %q (the drop-in leaked)", k, other[k], want)
		}
	}
}
