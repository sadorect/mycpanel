package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// sandboxAccounts simulates group membership and password state for SFTP in
// --sandbox mode (persisted in a JSON file), so enable/disable and the
// password indicator behave like on a real host. sshd -t runs for real
// against the sandbox's own sshd_config.
type sandboxAccounts struct {
	file string
	mu   sync.Mutex
}

type sandboxState struct {
	Members   map[string]bool   `json:"members"`
	Passwords map[string]string `json:"passwords"` // user -> P/L/NP
	Groups    map[string]bool   `json:"groups"`
}

func (s *sandboxAccounts) load() sandboxState {
	st := sandboxState{Members: map[string]bool{}, Passwords: map[string]string{}, Groups: map[string]bool{}}
	if b, err := os.ReadFile(s.file); err == nil {
		json.Unmarshal(b, &st)
	}
	return st
}

func (s *sandboxAccounts) save(st sandboxState) {
	b, _ := json.Marshal(st)
	os.WriteFile(s.file, b, 0o600)
}

// handle returns handled=false for commands it does not simulate.
func (s *sandboxAccounts) handle(name string, args []string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.load()
	last := ""
	if len(args) > 0 {
		last = args[len(args)-1]
	}
	switch {
	case name == "id" && len(args) == 3:
		groups := last
		for g := range st.Groups {
			if st.Members[last+"/"+g] {
				groups += " " + g
			}
		}
		return []byte(groups + "\n"), true, nil
	case name == "passwd" && len(args) == 3 && args[0] == "-S":
		p := st.Passwords[last]
		if p == "" {
			p = "L" // what useradd leaves
		}
		return []byte(last + " " + p + " 2026-01-01 0 99999 7 -1\n"), true, nil
	case name == "getent" && len(args) == 2 && args[0] == "group":
		if st.Groups[last] {
			return []byte(last + ":x:999:\n"), true, nil
		}
		return nil, true, errors.New("exit status 2")
	case name == "groupadd":
		st.Groups[last] = true
	case name == "gpasswd" && len(args) == 3:
		if args[0] == "-a" {
			st.Members[args[1]+"/"+args[2]] = true
		} else {
			delete(st.Members, args[1]+"/"+args[2])
		}
	case name == "usermod" && len(args) == 4 && args[0] == "-p":
		st.Passwords[last] = "NP"
	case name == "chpasswd":
		st.Passwords[last] = "P" // last = user, filled in by runIn
	default:
		return nil, false, nil
	}
	s.save(st)
	return nil, true, nil
}

// sandboxSSHD writes a minimal Ubuntu-style sshd_config (Include first) with
// its own host key, so the drop-in is checked by the real sshd -t.
func sandboxSSHD(etc string) (testCmd []string) {
	sshDir := filepath.Join(etc, "ssh")
	os.MkdirAll(filepath.Join(sshDir, "sshd_config.d"), 0o755)
	key := filepath.Join(sshDir, "ssh_host_ed25519_key")
	if _, err := os.Stat(key); err != nil {
		if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
			log.Printf("sandbox: ssh-keygen: %v %s (sshd -t will be simulated)", err, out)
			return []string{"true"}
		}
	}
	conf := filepath.Join(sshDir, "sshd_config")
	os.WriteFile(conf, []byte("Include "+filepath.Join(sshDir, "sshd_config.d")+"/*.conf\nHostKey "+key+
		"\nKbdInteractiveAuthentication no\nUsePAM yes\nX11Forwarding yes\nSubsystem sftp internal-sftp\n"), 0o644)
	if _, err := os.Stat("/usr/sbin/sshd"); err != nil {
		return []string{"true"}
	}
	return []string{"/usr/sbin/sshd", "-t", "-f", conf}
}

func sandboxRunIn(acc *sandboxAccounts) func(ctx context.Context, stdin, name string, args ...string) ([]byte, error) {
	return func(_ context.Context, stdin, name string, args ...string) ([]byte, error) {
		log.Printf("sandbox: simulated %s %s (stdin redacted)", name, strings.Join(args, " "))
		if name == "chpasswd" {
			user, _, _ := strings.Cut(stdin, ":")
			acc.handle("chpasswd", []string{user})
		}
		return nil, nil
	}
}
