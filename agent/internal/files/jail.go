// Package files is the web file manager. Every operation runs in a helper
// process as the account's own user (so the kernel applies its permissions
// and quota, and new files are its own), and every path is resolved with
// openat2(RESOLVE_IN_ROOT) anchored at the account's home: ".." and
// absolute symlinks stay inside it, exactly as in the SFTP chroot.
package files

import (
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"syscall"
	"unsafe"
)

const (
	sysOpenat2          = 437 // same number on every Linux architecture
	resolveNoMagiclinks = 0x02
	resolveInRoot       = 0x10
	oPath               = 0x200000 // O_PATH on amd64, arm64 and most others (not in package syscall)
)

type openHow struct{ flags, mode, resolve uint64 }

func openat2(dirfd int, p string, flags int, mode uint32) (int, error) {
	b, err := syscall.BytePtrFromString(p)
	if err != nil {
		return -1, err
	}
	how := openHow{flags: uint64(flags | syscall.O_CLOEXEC), mode: uint64(mode), resolve: resolveInRoot | resolveNoMagiclinks}
	for i := 0; ; i++ {
		fd, _, e := syscall.Syscall6(sysOpenat2, uintptr(dirfd), uintptr(unsafe.Pointer(b)), uintptr(unsafe.Pointer(&how)), unsafe.Sizeof(how), 0, 0)
		// EAGAIN: a concurrent rename raced the lookup; retry a little
		if (e == syscall.EINTR || e == syscall.EAGAIN) && i < 100 {
			continue
		}
		if e != 0 {
			return -1, e
		}
		return int(fd), nil
	}
}

// Clean turns a path as the owner sees it ("/domains/x") into one relative
// to the home ("domains/x"; "." for the home itself).
func Clean(p string) (string, error) {
	if p == "" || p[0] != '/' || len(p) > 4096 || strings.ContainsRune(p, 0) {
		return "", &Error{Kind: "invalid", Msg: fmt.Sprintf("path must start with / and be at most 4096 characters, got %q", trunc(p))}
	}
	c := path.Clean(p)
	if c == "/" {
		return ".", nil
	}
	return c[1:], nil
}

// Display is the owner's view of rel.
func Display(rel string) string {
	if rel == "." {
		return "/"
	}
	return "/" + rel
}

func trunc(s string) string {
	if len(s) > 80 {
		return s[:80] + "..."
	}
	return s
}

// jail is the account's home, opened once.
type jail struct{ root int }

func openJail(home string) (*jail, error) {
	fd, err := syscall.Open(home, oPath|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("opening the home directory %s: %w", home, err)
	}
	return &jail{root: fd}, nil
}

func procPath(fd int) string { return fmt.Sprintf("/proc/self/fd/%d", fd) }

// open resolves rel inside the jail (symlinks followed, but never out).
func (j *jail) open(rel string, flags int) (*os.File, error) {
	fd, err := openat2(j.root, rel, flags, 0)
	if err != nil {
		return nil, pathErr(rel, err)
	}
	return os.NewFile(uintptr(fd), procPath(fd)), nil
}

// at returns a path that names rel's last component inside its resolved
// parent directory (through /proc/self/fd), for the ordinary os calls; the
// parent is resolved in the jail, the last component is not followed by
// calls that do not follow symlinks (Lstat, Remove, Rename, Mkdir...).
func (j *jail) at(rel string) (p string, closer func(), err error) {
	if rel == "." {
		return "", nil, &Error{Kind: "invalid", Msg: "not allowed on the home directory itself"}
	}
	dir, base := path.Split(rel)
	if dir == "" {
		dir = "."
	}
	if base == "." || base == ".." || base == "" {
		return "", nil, &Error{Kind: "invalid", Msg: "bad name " + Display(rel)}
	}
	f, err := j.open(dir, oPath|syscall.O_DIRECTORY)
	if err != nil {
		return "", nil, err
	}
	return f.Name() + "/" + base, func() { f.Close() }, nil
}

// Error is an error the owner can act on; Kind maps to an HTTP status.
type Error struct {
	Kind string `json:"kind"` // invalid, not_found, conflict, denied
	Msg  string `json:"error"`
}

func (e *Error) Error() string { return e.Msg }

func pathErr(rel string, err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		err = le.Err
	}
	var fe *Error
	if errors.As(err, &fe) {
		return fe
	}
	msg := Display(rel) + ": "
	switch {
	case errors.Is(err, syscall.ENOENT):
		return &Error{Kind: "not_found", Msg: msg + "no such file or directory"}
	case errors.Is(err, syscall.EEXIST), errors.Is(err, syscall.ENOTEMPTY):
		return &Error{Kind: "conflict", Msg: msg + "already exists"}
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return &Error{Kind: "denied", Msg: msg + "permission denied"}
	case errors.Is(err, syscall.EXDEV):
		return &Error{Kind: "invalid", Msg: msg + "leads out of the home directory"}
	case errors.Is(err, syscall.ENOTDIR):
		return &Error{Kind: "invalid", Msg: msg + "not a directory"}
	case errors.Is(err, syscall.EISDIR):
		return &Error{Kind: "invalid", Msg: msg + "is a directory"}
	case errors.Is(err, syscall.ELOOP):
		return &Error{Kind: "invalid", Msg: msg + "too many symbolic links"}
	case errors.Is(err, syscall.EDQUOT), errors.Is(err, syscall.ENOSPC):
		return &Error{Kind: "conflict", Msg: msg + "disk quota exceeded or disk full"}
	case errors.Is(err, syscall.EINVAL):
		return &Error{Kind: "invalid", Msg: msg + "invalid operation (moving a folder into itself?)"}
	}
	return &Error{Kind: "error", Msg: msg + err.Error()}
}
