// Package sftp gives site owners SFTP-only access to their home directory:
// members of one group are jailed (ChrootDirectory) with internal-sftp, no
// shell, tty or forwarding, and public keys managed by the panel.
package sftp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/databases"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

const marker = "# managed-by: mycpanel"

type Manager struct {
	Group     string // mycpanel-sftp
	DropIn    string // /etc/ssh/sshd_config.d/mycpanel-sftp.conf
	KeysDir   string // /etc/ssh/mycpanel-keys (root-owned; one file per user)
	HomeBase  string
	Service   string   // ssh (Debian/Ubuntu) or sshd
	TestCmd   []string // sshd -t
	Passwords bool     // allow password logins for SFTP users (keys always work)
	Run       execx.Runner
	RunIn     execx.RunnerIn
	Users     domains.Users
	// Accounts lists the system users of mycpanel sites.
	Accounts func() ([]string, error)

	mu sync.Mutex
}

type Status struct {
	User        string `json:"user"`
	Enabled     bool   `json:"enabled"`
	PasswordSet bool   `json:"password_set"`
	Keys        []Key  `json:"keys"`
}

type Spec struct {
	User   string `json:"user"`
	DryRun bool   `json:"dry_run"`
}

type PasswordSpec struct {
	User     string `json:"user"`
	Password string `json:"password"`
}

func (s PasswordSpec) Redacted() PasswordSpec {
	if s.Password != "" {
		s.Password = "[redacted]"
	}
	return s
}

// KeysSpec adds public keys (full lines) and removes keys by fingerprint.
type KeysSpec struct {
	User   string   `json:"user"`
	Add    []string `json:"add"`
	Remove []string `json:"remove"`
}

type Result struct {
	User     string   `json:"user"`
	Status   string   `json:"status"`
	Steps    []string `json:"steps"`
	Password string   `json:"password,omitempty"`
	Keys     []Key    `json:"keys,omitempty"`
	Notes    []string `json:"notes,omitempty"`
}

var dropInTmpl = template.Must(template.New("sshd").Parse(marker + ` (do not edit: changes are overwritten)
# SFTP-only access for site owners (members of {{.Group}}): jailed to their
# home directory, no shell, tty or forwarding; keys managed by the panel.
# This Match block ends with this file; it does not affect other users.
Match Group {{.Group}}
    ChrootDirectory %h
    ForceCommand internal-sftp -u 0022
    AuthorizedKeysFile {{.KeysDir}}/%u
    PubkeyAuthentication yes
    PasswordAuthentication {{if .Passwords}}yes{{else}}no{{end}}
    KbdInteractiveAuthentication no
    AllowTcpForwarding no
    AllowStreamLocalForwarding no
    AllowAgentForwarding no
    X11Forwarding no
    PermitTunnel no
    PermitTTY no
    PermitUserRC no
    MaxSessions 10
`))

func (m *Manager) renderDropIn() string {
	var b bytes.Buffer
	dropInTmpl.Execute(&b, m)
	return b.String()
}

func ctx30() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 30*time.Second)
}

func (m *Manager) checkAccount(user string) error {
	if err := domains.ValidateUser(user); err != nil {
		return err
	}
	accts, err := m.Accounts()
	if err != nil {
		return err
	}
	for _, a := range accts {
		if a == user {
			return nil
		}
	}
	return domains.NotFound(fmt.Sprintf("system user %q has no mycpanel site", user))
}

func (m *Manager) home(user string) string { return filepath.Join(m.HomeBase, user) }

func (m *Manager) keysFile(user string) string { return filepath.Join(m.KeysDir, user) }

func (m *Manager) isMember(user string) (bool, error) {
	ctx, cancel := ctx30()
	defer cancel()
	out, err := m.Run(ctx, "id", "-nG", "--", user)
	if err != nil {
		return false, err
	}
	for _, g := range strings.Fields(string(out)) {
		if g == m.Group {
			return true, nil
		}
	}
	return false, nil
}

// passwordState is "P" (usable), "L" (locked), "NP" (none) per passwd -S.
func (m *Manager) passwordState(user string) string {
	ctx, cancel := ctx30()
	defer cancel()
	out, err := m.Run(ctx, "passwd", "-S", "--", user)
	if err != nil {
		return ""
	}
	f := strings.Fields(string(out))
	if len(f) < 2 {
		return ""
	}
	return f[1]
}

func (m *Manager) keys(user string) []Key {
	b, err := os.ReadFile(m.keysFile(user))
	if err != nil {
		return []Key{}
	}
	var lines []string
	for _, l := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "#") {
			lines = append(lines, l)
		}
	}
	ks, _ := ParseKeys(lines)
	if ks == nil {
		ks = []Key{}
	}
	return ks
}

func (m *Manager) status(user string) (Status, error) {
	en, err := m.isMember(user)
	if err != nil {
		return Status{}, err
	}
	return Status{User: user, Enabled: en, PasswordSet: m.passwordState(user) == "P", Keys: m.keys(user)}, nil
}

// List reports every hosting account.
func (m *Manager) List() ([]Status, error) {
	accts, err := m.Accounts()
	if err != nil {
		return nil, err
	}
	sort.Strings(accts)
	out := []Status{}
	for _, u := range accts {
		st, err := m.status(u)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

func (m *Manager) groupExists() bool {
	ctx, cancel := ctx30()
	defer cancel()
	_, err := m.Run(ctx, "getent", "group", m.Group)
	return err == nil
}

// Enable lets user log in over SFTP, jailed to their home directory.
func (m *Manager) Enable(spec Spec) (*Result, error) {
	if err := m.checkAccount(spec.User); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	res := &Result{User: spec.User, Status: "planned"}
	member, err := m.isMember(spec.User)
	if err != nil {
		return nil, err
	}
	if member {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	var steps []mutate.Step
	if !m.groupExists() {
		steps = append(steps, mutate.Step{
			Desc: "create system group " + m.Group,
			Do: func() error {
				ctx, cancel := ctx30()
				defer cancel()
				_, err := m.Run(ctx, "groupadd", "--system", "--", m.Group)
				return err
			},
		})
	}
	steps = append(steps, mutate.Step{
		Desc: "create " + m.KeysDir + " (root-owned: keys are changed only through the panel)",
		Do:   func() error { return os.MkdirAll(m.KeysDir, 0o755) },
	})
	want := m.renderDropIn()
	old, readErr := os.ReadFile(m.DropIn)
	if readErr == nil && !strings.HasPrefix(string(old), marker) {
		return nil, domains.Conflict(m.DropIn + " exists and was not written by mycpanel; refusing to overwrite it")
	}
	if string(old) != want {
		steps = append(steps,
			mutate.Step{
				Desc: "write sshd settings " + m.DropIn,
				Do:   func() error { return writeFile(m.DropIn, want, 0o644) },
				Undo: func() error {
					if readErr != nil {
						return os.Remove(m.DropIn)
					}
					return writeFile(m.DropIn, string(old), 0o644)
				},
			},
			mutate.Step{
				// a broken sshd config could lock everyone out: test before reload
				Desc: "test the sshd configuration (" + strings.Join(m.TestCmd, " ") + ")",
				Do:   m.testSSHD,
			},
			mutate.Step{Desc: "reload " + m.Service + " if it is running", Do: m.reloadSSHD},
		)
	}
	home := m.home(spec.User)
	steps = append(steps, mutate.Step{
		// sshd only chroots into a directory owned by root and not writable by others.
		Desc: "make " + home + " owned by root, group " + spec.User + ", mode 0751 (required for the SFTP jail; files below stay the owner's)",
		Do:   func() error { return m.Users.ChownRoot(home, spec.User) },
		Undo: func() error { return m.Users.Chown(home, spec.User) },
	})
	if m.passwordState(spec.User) == "L" {
		// useradd leaves "!" (locked); with UsePAM=no sshd would then refuse keys too
		steps = append(steps, mutate.Step{
			Desc: "replace the locked password marker so key logins work (no password is set)",
			Do: func() error {
				ctx, cancel := ctx30()
				defer cancel()
				_, err := m.Run(ctx, "usermod", "-p", "*", "--", spec.User)
				return err
			},
		})
	}
	steps = append(steps, mutate.Step{
		Desc: "add " + spec.User + " to " + m.Group + " (SFTP login allowed)",
		Do: func() error {
			ctx, cancel := ctx30()
			defer cancel()
			_, err := m.Run(ctx, "gpasswd", "-a", spec.User, m.Group)
			return err
		},
	})
	if len(m.keys(spec.User)) == 0 && m.passwordState(spec.User) != "P" {
		res.Notes = append(res.Notes, "the account has no password or key yet: set one before it can log in")
	}
	res.Steps = mutate.Descriptions(steps)
	if spec.DryRun {
		return res, nil
	}
	if err := mutate.Apply(steps); err != nil {
		return nil, err
	}
	res.Status = "enabled"
	return res, nil
}

// Disable removes SFTP access and ends the user's open sessions.
func (m *Manager) Disable(spec Spec) (*Result, error) {
	if err := m.checkAccount(spec.User); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	res := &Result{User: spec.User, Status: "planned"}
	member, err := m.isMember(spec.User)
	if err != nil {
		return nil, err
	}
	if !member {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	steps := []mutate.Step{
		{
			Desc: "remove " + spec.User + " from " + m.Group,
			Do: func() error {
				ctx, cancel := ctx30()
				defer cancel()
				_, err := m.Run(ctx, "gpasswd", "-d", spec.User, m.Group)
				return err
			},
		},
		{
			// removing the group does not end sessions already open
			Desc: "end " + spec.User + "'s open SFTP sessions",
			Do: func() error {
				ctx, cancel := ctx30()
				defer cancel()
				m.Run(ctx, "loginctl", "terminate-user", spec.User) // no session: nothing to do
				return nil
			},
		},
	}
	res.Steps = mutate.Descriptions(steps)
	if spec.DryRun {
		return res, nil
	}
	if err := mutate.Apply(steps); err != nil {
		return nil, err
	}
	res.Status = "disabled"
	return res, nil
}

// SetPassword sets (or generates) the account's login password, returned once.
func (m *Manager) SetPassword(spec PasswordSpec) (*Result, error) {
	if err := m.checkAccount(spec.User); err != nil {
		return nil, err
	}
	if !m.Passwords {
		return nil, domains.Invalid("password logins are disabled for SFTP on this server; add an SSH key instead")
	}
	pw := spec.Password
	if pw == "" {
		var err error
		if pw, err = databases.GeneratePassword(); err != nil {
			return nil, err
		}
	} else if err := databases.ValidatePassword(pw); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	ctx, cancel := ctx30()
	defer cancel()
	if _, err := m.RunIn(ctx, spec.User+":"+pw+"\n", "chpasswd"); err != nil {
		var ee *execx.ExitError
		if errors.As(err, &ee) {
			ee.Stderr = strings.ReplaceAll(ee.Stderr, pw, "[redacted]")
		}
		return nil, err
	}
	return &Result{User: spec.User, Status: "password_set", Steps: []string{"set a new login password for " + spec.User}, Password: pw}, nil
}

// SetKeys adds and removes authorized keys; the whole change is validated
// before the file is (atomically) rewritten.
func (m *Manager) SetKeys(spec KeysSpec) (*Result, error) {
	if err := m.checkAccount(spec.User); err != nil {
		return nil, err
	}
	added, err := ParseKeys(spec.Add)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	drop := map[string]bool{}
	for _, f := range spec.Remove {
		drop[f] = true
	}
	var lines []string
	for _, k := range append(m.keys(spec.User), added...) {
		if !drop[k.Fingerprint] {
			lines = append(lines, k.line)
		}
	}
	keys, err := ParseKeys(lines) // dedupes, enforces the limit
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(m.KeysDir, 0o755); err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString(marker + " (keys for " + spec.User + "; change them in the panel)\n")
	for _, k := range keys {
		b.WriteString(k.line + "\n")
	}
	if err := writeFile(m.keysFile(spec.User), b.String(), 0o644); err != nil {
		return nil, err
	}
	if keys == nil {
		keys = []Key{}
	}
	return &Result{User: spec.User, Status: "keys_set", Steps: []string{fmt.Sprintf("added %d, removed %d: %d key(s) in %s", len(added), len(spec.Remove), len(keys), m.keysFile(spec.User))}, Keys: keys}, nil
}

// Forget removes a deleted account's key file.
func (m *Manager) Forget(user string) error {
	if err := os.Remove(m.keysFile(user)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (m *Manager) testSSHD() error {
	ctx, cancel := ctx30()
	defer cancel()
	out, err := m.Run(ctx, m.TestCmd[0], m.TestCmd[1:]...)
	if err != nil {
		msg := strings.TrimSpace(string(out))
		var ee *execx.ExitError
		if errors.As(err, &ee) {
			msg = strings.TrimSpace(msg + "\n" + ee.Stderr)
		}
		return &domains.ConfigTestError{Output: "sshd: " + msg}
	}
	return nil
}

func (m *Manager) reloadSSHD() error {
	ctx, cancel := ctx30()
	defer cancel()
	state, _ := m.Run(ctx, "systemctl", "is-active", "--", m.Service+".service")
	if strings.TrimSpace(string(state)) != "active" {
		return nil
	}
	_, err := m.Run(ctx, "systemctl", "reload", "--", m.Service+".service")
	return err
}

func writeFile(path, data string, perm os.FileMode) error {
	tmp := path + ".mycpanel-tmp"
	if err := os.WriteFile(tmp, []byte(data), perm); err != nil {
		return err
	}
	if err := os.Chmod(tmp, perm); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
