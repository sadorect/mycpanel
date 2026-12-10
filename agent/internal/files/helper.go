package files

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Request is one operation; the agent sends it as the first line of the
// helper's stdin (file names never appear in the process list), followed
// by the data of a write.
type Request struct {
	Op        string   `json:"op"`
	Path      string   `json:"path,omitempty"`
	Paths     []string `json:"paths,omitempty"`
	To        string   `json:"to,omitempty"`
	Mode      *uint32  `json:"mode,omitempty"`
	Overwrite bool     `json:"overwrite,omitempty"`
	// ExpectMtime (write): fail if the file changed since it was opened.
	ExpectMtime int64 `json:"expect_mtime,omitempty"`
	// Max (read): refuse files larger than this.
	Max int64 `json:"max,omitempty"`
}

type Entry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Type  string `json:"type"` // dir, file, link, other
	Size  int64  `json:"size"`
	Mode  string `json:"mode"`  // 0644
	Mtime int64  `json:"mtime"` // unix nanoseconds
	// Link: the symlink's text and what it points to (dir, file, broken).
	Link     string `json:"link,omitempty"`
	LinkType string `json:"link_type,omitempty"`
}

type Listing struct {
	Path      string  `json:"path"`
	Entries   []Entry `json:"entries"`
	Truncated bool    `json:"truncated,omitempty"`
}

type OpResult struct {
	Status  string   `json:"status"`
	Entry   *Entry   `json:"entry,omitempty"`
	Count   int      `json:"count,omitempty"`
	Skipped []string `json:"skipped,omitempty"`
}

const (
	MaxList         = 5000
	MaxExtractFiles = 200000
	MaxExtractBytes = 50 << 30
	tmpPrefix       = ".mycpanel-tmp-"
)

// RunHelper is the helper process: args = [home]. It exits 0 with the
// result (or data) on stdout, or 3 with an Error as JSON on stderr.
func RunHelper(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		var fe *Error
		if !errors.As(err, &fe) {
			fe = &Error{Kind: "error", Msg: err.Error()}
		}
		json.NewEncoder(stderr).Encode(fe)
		return 3
	}
	if len(args) != 1 {
		return fail(errors.New("usage: file-helper HOME"))
	}
	syscall.Umask(0o022)
	in := bufio.NewReaderSize(stdin, 64<<10)
	line, err := in.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return fail(errors.New("no request"))
	}
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		return fail(&Error{Kind: "invalid", Msg: "bad request: " + err.Error()})
	}
	j, err := openJail(args[0])
	if err != nil {
		return fail(err)
	}
	out, err := j.do(req, in, stdout)
	if err != nil {
		return fail(err)
	}
	if out != nil {
		json.NewEncoder(stdout).Encode(out)
	}
	return 0
}

func (j *jail) do(req Request, in io.Reader, out io.Writer) (any, error) {
	rel, err := Clean(req.Path)
	if err != nil && req.Op != "delete" && req.Op != "compress" {
		return nil, err
	}
	switch req.Op {
	case "list":
		return j.list(rel)
	case "stat":
		return j.stat(rel)
	case "read":
		return nil, j.read(rel, req.Max, out)
	case "write":
		return j.write(rel, req, in)
	case "mkdir":
		p, done, err := j.at(rel)
		if err != nil {
			return nil, err
		}
		defer done()
		if err := os.Mkdir(p, 0o755); err != nil {
			return nil, pathErr(rel, err)
		}
		return j.result(rel)
	case "rename", "copy":
		to, err := Clean(req.To)
		if err != nil {
			return nil, err
		}
		if to == rel || strings.HasPrefix(to+"/", rel+"/") && req.Op == "copy" {
			return nil, &Error{Kind: "invalid", Msg: "cannot " + req.Op + " " + Display(rel) + " into itself"}
		}
		if req.Op == "rename" {
			return j.rename(rel, to, req.Overwrite)
		}
		return j.copy(rel, to)
	case "delete":
		return j.delete(req.Paths)
	case "chmod":
		if req.Mode == nil || *req.Mode > 0o777 {
			return nil, &Error{Kind: "invalid", Msg: "mode must be 0000-0777 (no setuid, setgid or sticky bits)"}
		}
		return j.chmod(rel, *req.Mode)
	case "extract":
		to, err := Clean(req.To)
		if err != nil {
			return nil, err
		}
		return j.extract(rel, to, req.Overwrite)
	case "compress":
		to, err := Clean(req.To)
		if err != nil {
			return nil, err
		}
		return j.compress(req.Paths, to)
	}
	return nil, &Error{Kind: "invalid", Msg: "unknown operation " + trunc(req.Op)}
}

func entryOf(name, rel string, fi fs.FileInfo) Entry {
	e := Entry{Name: name, Path: Display(rel), Size: fi.Size(), Mode: "0" + strconvOct(uint32(fi.Mode().Perm())), Mtime: fi.ModTime().UnixNano()}
	switch {
	case fi.IsDir():
		e.Type, e.Size = "dir", 0
	case fi.Mode().IsRegular():
		e.Type = "file"
	case fi.Mode()&fs.ModeSymlink != 0:
		e.Type = "link"
	default:
		e.Type = "other"
	}
	return e
}

func strconvOct(m uint32) string {
	s := ""
	for i := 0; i < 3; i++ {
		s = string(rune('0'+m%8)) + s
		m /= 8
	}
	return s
}

func (j *jail) list(rel string) (*Listing, error) {
	d, err := j.open(rel, syscall.O_RDONLY|syscall.O_DIRECTORY)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	ents, err := d.ReadDir(-1)
	if err != nil {
		return nil, pathErr(rel, err)
	}
	l := &Listing{Path: Display(rel), Entries: []Entry{}}
	for _, de := range ents {
		if strings.HasPrefix(de.Name(), tmpPrefix) {
			continue
		}
		if len(l.Entries) >= MaxList {
			l.Truncated = true
			break
		}
		fi, err := de.Info()
		if err != nil {
			continue // vanished
		}
		child := path.Join(rel, de.Name())
		e := entryOf(de.Name(), child, fi)
		if e.Type == "link" {
			e.Link, _ = os.Readlink(d.Name() + "/" + de.Name())
			e.LinkType = "broken"
			if f, err := j.open(child, oPath); err == nil {
				if st, err := f.Stat(); err == nil {
					e.LinkType = map[bool]string{true: "dir", false: "file"}[st.IsDir()]
				}
				f.Close()
			}
		}
		l.Entries = append(l.Entries, e)
	}
	sort.Slice(l.Entries, func(a, b int) bool {
		da, db := l.Entries[a].Type == "dir" || l.Entries[a].LinkType == "dir", l.Entries[b].Type == "dir" || l.Entries[b].LinkType == "dir"
		if da != db {
			return da
		}
		return strings.ToLower(l.Entries[a].Name) < strings.ToLower(l.Entries[b].Name)
	})
	return l, nil
}

// stat follows symlinks (inside the jail).
func (j *jail) stat(rel string) (*Entry, error) {
	f, err := j.open(rel, oPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, pathErr(rel, err)
	}
	e := entryOf(path.Base(Display(rel)), rel, fi)
	return &e, nil
}

func (j *jail) result(rel string) (*OpResult, error) {
	e, err := j.stat(rel)
	if err != nil {
		return nil, err
	}
	return &OpResult{Status: "done", Entry: e}, nil
}

func (j *jail) read(rel string, max int64, out io.Writer) error {
	f, err := j.open(rel, syscall.O_RDONLY|syscall.O_NONBLOCK)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return pathErr(rel, err)
	}
	if !fi.Mode().IsRegular() {
		return &Error{Kind: "invalid", Msg: Display(rel) + ": not a regular file"}
	}
	if max > 0 && fi.Size() > max {
		return &Error{Kind: "invalid", Msg: Display(rel) + ": too large to open here; download it instead"}
	}
	_, err = io.Copy(out, f)
	return err
}

func randName() string {
	b := make([]byte, 6)
	rand.Read(b)
	return tmpPrefix + hex.EncodeToString(b)
}

// write replaces or creates a file atomically (temporary file in the same
// directory, then rename), keeping an existing file's mode.
func (j *jail) write(rel string, req Request, in io.Reader) (*OpResult, error) {
	p, done, err := j.at(rel)
	if err != nil {
		return nil, err
	}
	defer done()
	mode := os.FileMode(0o644)
	if req.Mode != nil && *req.Mode <= 0o777 {
		mode = os.FileMode(*req.Mode)
	}
	if fi, err := os.Lstat(p); err == nil {
		switch {
		case !req.Overwrite:
			return nil, &Error{Kind: "conflict", Msg: Display(rel) + " already exists"}
		case fi.Mode()&fs.ModeSymlink != 0:
			return nil, &Error{Kind: "invalid", Msg: Display(rel) + " is a symbolic link; edit what it points to instead"}
		case !fi.Mode().IsRegular():
			return nil, &Error{Kind: "invalid", Msg: Display(rel) + " is not a regular file"}
		case req.ExpectMtime != 0 && fi.ModTime().UnixNano() != req.ExpectMtime:
			return nil, &Error{Kind: "conflict", Msg: Display(rel) + " was changed since you opened it (by SFTP, the site or another tab); reload it and apply your changes again"}
		}
		mode = fi.Mode().Perm()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, pathErr(rel, err)
	}
	tmp := filepath.Join(filepath.Dir(p), randName())
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return nil, pathErr(rel, err)
	}
	_, err = io.Copy(f, in)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, mode)
	}
	if err == nil {
		err = os.Rename(tmp, p)
	}
	if err != nil {
		os.Remove(tmp)
		return nil, pathErr(rel, err)
	}
	return j.result(rel)
}

func (j *jail) rename(rel, to string, overwrite bool) (*OpResult, error) {
	src, d1, err := j.at(rel)
	if err != nil {
		return nil, err
	}
	defer d1()
	dst, d2, err := j.at(to)
	if err != nil {
		return nil, err
	}
	defer d2()
	if _, err := os.Lstat(src); err != nil {
		return nil, pathErr(rel, err)
	}
	if fi, err := os.Lstat(dst); err == nil {
		if !overwrite || fi.IsDir() {
			return nil, &Error{Kind: "conflict", Msg: Display(to) + " already exists"}
		}
	}
	if err := os.Rename(src, dst); err != nil {
		return nil, pathErr(rel, err)
	}
	return &OpResult{Status: "done"}, nil
}

// copy copies a file or a tree (symlinks as symlinks) to a new name.
func (j *jail) copy(rel, to string) (*OpResult, error) {
	src, d1, err := j.at(rel)
	if err != nil {
		return nil, err
	}
	defer d1()
	dst, d2, err := j.at(to)
	if err != nil {
		return nil, err
	}
	defer d2()
	if _, err := os.Lstat(dst); err == nil {
		return nil, &Error{Kind: "conflict", Msg: Display(to) + " already exists"}
	}
	n := 0
	err = filepath.WalkDir(src, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := dst + strings.TrimPrefix(p, src)
		fi, err := de.Info()
		if err != nil {
			return err
		}
		n++
		switch {
		case de.IsDir():
			return os.Mkdir(target, fi.Mode().Perm()|0o700)
		case fi.Mode()&fs.ModeSymlink != 0:
			l, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(l, target)
		case fi.Mode().IsRegular():
			return copyFile(p, target, fi.Mode().Perm())
		}
		n--
		return nil // sockets, devices: skipped
	})
	if err != nil {
		return nil, pathErr(rel, err)
	}
	return &OpResult{Status: "done", Count: n}, nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func (j *jail) delete(paths []string) (*OpResult, error) {
	if len(paths) == 0 || len(paths) > 1000 {
		return nil, &Error{Kind: "invalid", Msg: "give 1 to 1000 paths to delete"}
	}
	n := 0
	for _, raw := range paths {
		rel, err := Clean(raw)
		if err != nil {
			return nil, err
		}
		p, done, err := j.at(rel)
		if err != nil {
			return nil, err
		}
		if _, err := os.Lstat(p); err != nil {
			done()
			return &OpResult{Status: "partial", Count: n}, pathErr(rel, err)
		}
		// RemoveAll never follows symlinks: a link is removed, not its target
		err = os.RemoveAll(p)
		done()
		if err != nil {
			return &OpResult{Status: "partial", Count: n}, pathErr(rel, err)
		}
		n++
	}
	return &OpResult{Status: "done", Count: n}, nil
}

func (j *jail) chmod(rel string, mode uint32) (*OpResult, error) {
	p, done, err := j.at(rel)
	if err != nil {
		return nil, err
	}
	defer done()
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, pathErr(rel, err)
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return nil, &Error{Kind: "invalid", Msg: Display(rel) + " is a symbolic link (links have no permissions of their own)"}
	}
	if err := os.Chmod(p, os.FileMode(mode)); err != nil {
		return nil, pathErr(rel, err)
	}
	return j.result(rel)
}

// mkdirAll creates rel and its parents inside the jail.
func (j *jail) mkdirAll(rel string) error {
	if rel == "." {
		return nil
	}
	if f, err := j.open(rel, oPath|syscall.O_DIRECTORY); err == nil {
		f.Close()
		return nil
	}
	if err := j.mkdirAll(path.Dir(rel)); err != nil {
		return err
	}
	p, done, err := j.at(rel)
	if err != nil {
		return err
	}
	defer done()
	if err := os.Mkdir(p, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return pathErr(rel, err)
	}
	return nil
}

var _ = time.Now
