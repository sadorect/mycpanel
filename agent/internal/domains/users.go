package domains

import (
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/execx"
)

// Users manages system accounts. The real implementation shells out to
// useradd/userdel; the sandbox one keeps a list in a file.
type Users interface {
	Exists(name string) (bool, error)
	Create(name, home string) error
	Delete(name string, removeHome bool) error
	Chown(path, name string) error
	// ChownRoot makes path owned by root with name's group, mode 0751: the
	// layout sshd requires for a chroot (SFTP jail).
	ChownRoot(path, name string) error
}

type SystemUsers struct{ Run execx.Runner }

func (s SystemUsers) Exists(name string) (bool, error) {
	_, err := user.Lookup(name)
	var unknown user.UnknownUserError
	if errors.As(err, &unknown) {
		return false, nil
	}
	return err == nil, err
}

func (s SystemUsers) Create(name, home string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// No login shell: site owners get file access (later: SFTP), not a shell.
	_, err := s.Run(ctx, "useradd", "--create-home", "--home-dir", home, "--shell", "/usr/sbin/nologin", "--user-group", "--", name)
	return err
}

func (s SystemUsers) Delete(name string, removeHome bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	args := []string{}
	if removeHome {
		args = append(args, "--remove")
		// an SFTP-jailed home is root-owned; hand it back so userdel removes it
		if u, err := user.Lookup(name); err == nil {
			s.Chown(u.HomeDir, name)
		}
	}
	_, err := s.Run(ctx, "userdel", append(args, "--", name)...)
	return err
}

// Chown uses Lchown so a symlink planted in the tree is never followed.
func (s SystemUsers) Chown(path, name string) error {
	u, err := user.Lookup(name)
	if err != nil {
		return err
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	return os.Lchown(path, uid, gid)
}

func (s SystemUsers) ChownRoot(path, name string) error {
	u, err := user.Lookup(name)
	if err != nil {
		return err
	}
	gid, _ := strconv.Atoi(u.Gid)
	if err := os.Lchown(path, 0, gid); err != nil {
		return err
	}
	return os.Chmod(path, 0o751)
}

// SandboxUsers simulates accounts for --sandbox mode and tests.
type SandboxUsers struct {
	File     string // one username per line
	HomeBase string // to simulate userdel --remove
	mu       sync.Mutex
}

func (s *SandboxUsers) list() map[string]bool {
	out := map[string]bool{}
	b, _ := os.ReadFile(s.File)
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out[l] = true
		}
	}
	return out
}

func (s *SandboxUsers) save(m map[string]bool) error {
	var b strings.Builder
	for n := range m {
		b.WriteString(n + "\n")
	}
	os.MkdirAll(filepath.Dir(s.File), 0o755)
	return os.WriteFile(s.File, []byte(b.String()), 0o644)
}

func (s *SandboxUsers) Exists(name string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.list()[name], nil
}

func (s *SandboxUsers) Create(name, home string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.list()
	if m[name] {
		return errors.New("useradd: user '" + name + "' already exists")
	}
	if err := os.MkdirAll(home, 0o750); err != nil {
		return err
	}
	m[name] = true
	return s.save(m)
}

func (s *SandboxUsers) Delete(name string, removeHome bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.list()
	if !m[name] {
		return errors.New("userdel: user '" + name + "' does not exist")
	}
	delete(m, name)
	if removeHome && s.HomeBase != "" {
		if err := os.RemoveAll(filepath.Join(s.HomeBase, name)); err != nil {
			return err
		}
	}
	return s.save(m)
}

func (s *SandboxUsers) Chown(string, string) error { return nil }

// ChownRoot only sets the mode: changing the owner needs root.
func (s *SandboxUsers) ChownRoot(path, _ string) error { return os.Chmod(path, 0o751) }
