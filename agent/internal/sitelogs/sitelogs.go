// Package sitelogs shows a site's logs to its owner and works out visitor
// statistics from its access logs.
//
// The log folder belongs to the site's account, so its owner could put a
// symbolic link there in place of a log (to /etc/shadow, say) and have the
// agent read it. Every file is therefore opened with openat2 and
// RESOLVE_NO_SYMLINKS (no link anywhere in the path), must be a regular
// file and must have a single name (no hard link to another file).
package sitelogs

import (
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

// Files are the logs a site has.
var Files = map[string]string{
	"access":    "access.log",
	"error":     "error.log",
	"php-error": "php-error.log",
	"php-slow":  "php-slow.log",
}

// Limits of a log view.
const (
	MaxLines   = 2000
	tailBytes  = 8 << 20 // read at most the last 8 MiB for a view
	maxLineLen = 4096
)

// Sites finds a site's log folder.
type Sites interface {
	LogDir(domain string) (string, error)
}

const (
	sysOpenat2          = 437
	resolveNoMagiclinks = 0x02
	resolveNoSymlinks   = 0x04
)

// atFDCWD: paths are absolute (a variable: a negative constant cannot become a uintptr)
var atFDCWD = -100

type openHow struct{ flags, mode, resolve uint64 }

// openSafe opens path for reading, refusing symbolic links anywhere in it,
// anything but a regular file and files with more than one name.
func openSafe(path string) (*os.File, error) {
	b, err := syscall.BytePtrFromString(path)
	if err != nil {
		return nil, err
	}
	how := openHow{flags: uint64(syscall.O_RDONLY | syscall.O_CLOEXEC | syscall.O_NOCTTY | syscall.O_NONBLOCK), resolve: resolveNoSymlinks | resolveNoMagiclinks}
	var fd uintptr
	for i := 0; ; i++ {
		r, _, e := syscall.Syscall6(sysOpenat2, uintptr(atFDCWD), uintptr(unsafe.Pointer(b)), uintptr(unsafe.Pointer(&how)), unsafe.Sizeof(how), 0, 0)
		if (e == syscall.EINTR || e == syscall.EAGAIN) && i < 100 {
			continue
		}
		if e == syscall.ELOOP || e == syscall.EXDEV {
			return nil, domains.Invalid("the log path contains a symbolic link: refusing to read it")
		}
		if e != 0 {
			return nil, &os.PathError{Op: "open", Path: path, Err: e}
		}
		fd = r
		break
	}
	f := os.NewFile(fd, path)
	var st syscall.Stat_t
	if err := syscall.Fstat(int(fd), &st); err != nil {
		f.Close()
		return nil, err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		f.Close()
		return nil, domains.Invalid(filepath.Base(path) + " is not a regular file: refusing to read it")
	}
	if st.Nlink != 1 {
		f.Close()
		return nil, domains.Invalid(filepath.Base(path) + " has more than one name (a hard link): refusing to read it")
	}
	return f, nil
}

// View is the end of a log.
type View struct {
	Domain string   `json:"domain"`
	File   string   `json:"file"`
	Size   int64    `json:"size"`
	Lines  []string `json:"lines"`
	// Partial: only the last part of a large file was searched.
	Partial bool `json:"partial"`
}

// Tail returns the last lines of one of a site's logs (those containing
// grep, ignoring case, when it is set).
func Tail(sites Sites, domain, file string, lines int, grep string) (*View, error) {
	name, ok := Files[file]
	if !ok {
		return nil, domains.Invalid("log must be access, error, php-error or php-slow")
	}
	if lines <= 0 {
		lines = 200
	}
	if lines > MaxLines {
		lines = MaxLines
	}
	if len(grep) > 200 {
		return nil, domains.Invalid("search text is too long")
	}
	dir, err := sites.LogDir(domain)
	if err != nil {
		return nil, err
	}
	v := &View{Domain: domain, File: file, Lines: []string{}}
	f, err := openSafe(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return v, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	v.Size = st.Size()
	start := int64(0)
	if v.Size > tailBytes {
		start, v.Partial = v.Size-tailBytes, true
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, err
	}
	sc := bufio.NewScanner(io.LimitReader(f, tailBytes))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	needle := strings.ToLower(grep)
	ring := make([]string, 0, lines)
	first := start > 0
	for sc.Scan() {
		if first {
			first = false // a partial line
			continue
		}
		l := sc.Text()
		if needle != "" && !strings.Contains(strings.ToLower(l), needle) {
			continue
		}
		if len(l) > maxLineLen {
			l = l[:maxLineLen] + "…"
		}
		l = strings.ToValidUTF8(l, "?")
		if len(ring) == lines {
			copy(ring, ring[1:])
			ring = ring[:lines-1]
		}
		ring = append(ring, l)
	}
	v.Lines = ring
	return v, nil
}

// readLog opens a log (gzip-compressed when it ends in .gz) for parsing.
func readLog(path string) (io.ReadCloser, error) {
	f, err := openSafe(path)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(path, ".gz") {
		return f, nil
	}
	// a .gz larger than this is not one of ours
	z, err := gzip.NewReader(io.LimitReader(f, 2<<30))
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return struct {
		io.Reader
		io.Closer
	}{io.LimitReader(z, 20<<30), closers{z, f}}, nil
}

type closers []io.Closer

func (c closers) Close() error {
	var errs []error
	for _, x := range c {
		errs = append(errs, x.Close())
	}
	return errors.Join(errs...)
}
