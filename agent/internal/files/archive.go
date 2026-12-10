package files

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// archiveKind tells archives apart by name.
func archiveKind(name string) string {
	n := strings.ToLower(name)
	switch {
	case strings.HasSuffix(n, ".zip"):
		return "zip"
	case strings.HasSuffix(n, ".tar.gz"), strings.HasSuffix(n, ".tgz"):
		return "tgz"
	case strings.HasSuffix(n, ".tar"):
		return "tar"
	}
	return ""
}

// IsArchive reports whether the file manager can extract name.
func IsArchive(name string) bool { return archiveKind(name) != "" }

type member struct {
	name   string // cleaned, relative, no ".."
	kind   byte   // 'd', 'f', 'l'
	mode   os.FileMode
	link   string
	size   int64
	mtime  time.Time
	open   func() (io.Reader, error)
	closer func()
}

// cleanMember makes an archive name relative to the destination; names
// that would leave it are refused (zip-slip).
func cleanMember(name string) (string, bool) {
	name = strings.ReplaceAll(name, "\\", "/")
	if name == "" || strings.ContainsRune(name, 0) {
		return "", false
	}
	c := path.Clean("/" + name)
	if c == "/" {
		return "", false
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return "", false
		}
	}
	return c[1:], true
}

// walkArchive calls fn for each member of the archive at rel.
func (j *jail) walkArchive(rel string, fn func(m member) error) error {
	f, err := j.open(rel, syscall.O_RDONLY)
	if err != nil {
		return err
	}
	defer f.Close()
	switch archiveKind(rel) {
	case "zip":
		fi, err := f.Stat()
		if err != nil {
			return err
		}
		zr, err := zip.NewReader(f, fi.Size())
		if err != nil {
			return &Error{Kind: "invalid", Msg: Display(rel) + ": not a valid zip file (" + err.Error() + ")"}
		}
		for _, zf := range zr.File {
			m := member{name: zf.Name, mode: zf.Mode().Perm(), size: int64(zf.UncompressedSize64), mtime: zf.Modified}
			switch {
			case zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/"):
				m.kind = 'd'
			case zf.Mode()&fs.ModeSymlink != 0:
				m.kind = 'l'
				rc, err := zf.Open()
				if err != nil {
					return err
				}
				b, _ := io.ReadAll(io.LimitReader(rc, 4096))
				rc.Close()
				m.link = string(b)
			case zf.Mode().IsRegular():
				m.kind = 'f'
				zf := zf
				var rc io.ReadCloser
				m.open = func() (io.Reader, error) { var err error; rc, err = zf.Open(); return rc, err }
				m.closer = func() {
					if rc != nil {
						rc.Close()
					}
				}
			default:
				m.kind = '?'
			}
			if err := fn(m); err != nil {
				return err
			}
		}
		return nil
	case "tgz", "tar":
		var r io.Reader = f
		if archiveKind(rel) == "tgz" {
			gz, err := gzip.NewReader(f)
			if err != nil {
				return &Error{Kind: "invalid", Msg: Display(rel) + ": not a valid gzip file"}
			}
			defer gz.Close()
			r = gz
		}
		tr := tar.NewReader(r)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return &Error{Kind: "invalid", Msg: Display(rel) + ": damaged archive (" + err.Error() + ")"}
			}
			m := member{name: h.Name, mode: os.FileMode(h.Mode).Perm(), size: h.Size, link: h.Linkname, mtime: h.ModTime}
			switch h.Typeflag {
			case tar.TypeDir:
				m.kind = 'd'
			case tar.TypeReg, tar.TypeRegA:
				m.kind = 'f'
				m.open = func() (io.Reader, error) { return tr, nil }
			case tar.TypeSymlink:
				m.kind = 'l'
			default:
				m.kind = '?' // hard links, devices, fifos
			}
			if err := fn(m); err != nil {
				return err
			}
		}
	}
	return &Error{Kind: "invalid", Msg: Display(rel) + ": only .zip, .tar, .tar.gz and .tgz can be extracted"}
}

// safeLink reports whether a symlink stays inside the directory it would
// be created in when read by anything outside the jail (the web server):
// relative and never climbing above the destination.
func safeLink(name, link string) bool {
	if link == "" || strings.HasPrefix(link, "/") || strings.ContainsRune(link, 0) {
		return false
	}
	// count depth below the destination (path.Clean would clamp at "/")
	depth := strings.Count(name, "/")
	for _, part := range strings.Split(link, "/") {
		switch part {
		case "", ".":
		case "..":
			if depth--; depth < 0 {
				return false
			}
		default:
			depth++
		}
	}
	return true
}

// extract unpacks the archive at rel into the directory to. Without
// overwrite, any existing file stops it before anything is written.
func (j *jail) extract(rel, to string, overwrite bool) (*OpResult, error) {
	if d, err := j.open(to, oPath|syscall.O_DIRECTORY); err != nil {
		return nil, err
	} else {
		d.Close()
	}
	// first pass: names, limits, conflicts
	var total int64
	count := 0
	var conflicts []string
	err := j.walkArchive(rel, func(m member) error {
		count++
		total += m.size
		if count > MaxExtractFiles || total > MaxExtractBytes {
			return &Error{Kind: "invalid", Msg: fmt.Sprintf("archive too large to extract here (over %d files or %d GB)", MaxExtractFiles, MaxExtractBytes>>30)}
		}
		name, ok := cleanMember(m.name)
		if !ok || m.kind == 'd' {
			return nil
		}
		if f, err := j.open(path.Join(to, name), oPath|syscall.O_NOFOLLOW); err == nil || errors.Is(err, syscall.ELOOP) {
			if f != nil {
				f.Close()
			}
			if !overwrite && len(conflicts) < 5 {
				conflicts = append(conflicts, Display(path.Join(to, name)))
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(conflicts) > 0 {
		return nil, &Error{Kind: "conflict", Msg: "these already exist (choose overwrite to replace them): " + strings.Join(conflicts, ", ")}
	}
	res := &OpResult{Status: "done"}
	skip := func(name, why string) {
		if len(res.Skipped) < 50 {
			res.Skipped = append(res.Skipped, name+" ("+why+")")
		}
	}
	err = j.walkArchive(rel, func(m member) error {
		name, ok := cleanMember(m.name)
		if !ok {
			skip(m.name, "leads outside the folder")
			return nil
		}
		target := path.Join(to, name)
		switch m.kind {
		case 'd':
			return j.mkdirAll(target)
		case 'l':
			if !safeLink(name, m.link) {
				skip(name, "symbolic link pointing outside the folder")
				return nil
			}
		case 'f':
		default:
			skip(name, "not a regular file, folder or link")
			return nil
		}
		if err := j.mkdirAll(path.Dir(target)); err != nil {
			return err
		}
		p, done, err := j.at(target)
		if err != nil {
			return err
		}
		defer done()
		if fi, err := os.Lstat(p); err == nil {
			if fi.IsDir() {
				skip(name, "a folder of that name exists")
				return nil
			}
			if err := os.Remove(p); err != nil {
				return pathErr(target, err)
			}
		}
		if m.kind == 'l' {
			if err := os.Symlink(m.link, p); err != nil {
				return pathErr(target, err)
			}
			res.Count++
			return nil
		}
		r, err := m.open()
		if m.closer != nil {
			defer m.closer()
		}
		if err != nil {
			return &Error{Kind: "invalid", Msg: name + ": " + err.Error()}
		}
		mode := m.mode
		if mode == 0 {
			mode = 0o644
		}
		out, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, mode&0o777)
		if err != nil {
			return pathErr(target, err)
		}
		if _, err := io.Copy(out, io.LimitReader(r, m.size+1)); err != nil {
			out.Close()
			return pathErr(target, err)
		}
		if err := out.Close(); err != nil {
			return pathErr(target, err)
		}
		if !m.mtime.IsZero() {
			os.Chtimes(p, m.mtime, m.mtime) // keep the archive's dates
		}
		res.Count++
		return nil
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// compress writes the given paths (files or folders, named by their last
// component) to a new .zip or .tar.gz at to.
func (j *jail) compress(paths []string, to string) (*OpResult, error) {
	kind := archiveKind(to)
	if kind != "zip" && kind != "tgz" {
		return nil, &Error{Kind: "invalid", Msg: "the archive name must end in .zip or .tar.gz"}
	}
	if len(paths) == 0 || len(paths) > 1000 {
		return nil, &Error{Kind: "invalid", Msg: "choose 1 to 1000 files or folders to compress"}
	}
	dst, done, err := j.at(to)
	if err != nil {
		return nil, err
	}
	defer done()
	if _, err := os.Lstat(dst); err == nil {
		return nil, &Error{Kind: "conflict", Msg: Display(to) + " already exists"}
	}
	tmp := filepath.Join(filepath.Dir(dst), randName())
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return nil, pathErr(to, err)
	}
	fail := func(err error) (*OpResult, error) {
		out.Close()
		os.Remove(tmp)
		return nil, err
	}
	var zw *zip.Writer
	var gz *gzip.Writer
	var tw *tar.Writer
	if kind == "zip" {
		zw = zip.NewWriter(out)
	} else {
		gz = gzip.NewWriter(out)
		tw = tar.NewWriter(gz)
	}
	n := 0
	for _, raw := range paths {
		rel, err := Clean(raw)
		if err != nil {
			return fail(err)
		}
		src, d, err := j.at(rel)
		if err != nil {
			return fail(err)
		}
		base := path.Base(rel)
		err = filepath.WalkDir(src, func(p string, de fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if strings.HasPrefix(de.Name(), tmpPrefix) {
				return nil
			}
			name := base + strings.TrimPrefix(p, src)
			fi, err := de.Info()
			if err != nil {
				return err
			}
			var link string
			if fi.Mode()&fs.ModeSymlink != 0 {
				if link, err = os.Readlink(p); err != nil {
					return err
				}
			} else if !fi.IsDir() && !fi.Mode().IsRegular() {
				return nil
			}
			n++
			if zw != nil {
				h, err := zip.FileInfoHeader(fi)
				if err != nil {
					return err
				}
				h.Name = name
				if fi.IsDir() {
					h.Name += "/"
				} else if link == "" {
					h.Method = zip.Deflate
				}
				w, err := zw.CreateHeader(h)
				if err != nil {
					return err
				}
				if link != "" {
					_, err = io.WriteString(w, link)
					return err
				}
				if fi.Mode().IsRegular() {
					return copyInto(w, p)
				}
				return nil
			}
			h, err := tar.FileInfoHeader(fi, link)
			if err != nil {
				return err
			}
			h.Name, h.Uname, h.Gname = name, "", ""
			if fi.IsDir() {
				h.Name += "/"
			}
			if err := tw.WriteHeader(h); err != nil {
				return err
			}
			if fi.Mode().IsRegular() {
				return copyInto(tw, p)
			}
			return nil
		})
		d()
		if err != nil {
			return fail(pathErr(rel, err))
		}
	}
	if zw != nil {
		err = zw.Close()
	} else if err = tw.Close(); err == nil {
		err = gz.Close()
	}
	if err == nil {
		err = out.Close()
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		os.Remove(tmp)
		return nil, pathErr(to, err)
	}
	res, err := j.result(to)
	if res != nil {
		res.Count = n
	}
	return res, err
}

func copyInto(w io.Writer, p string) error {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(w, f)
	return err
}
