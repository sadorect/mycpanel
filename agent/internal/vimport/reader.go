// Package vimport imports Virtualmin backups: analysis (a dry run that
// reads the whole backup and proposes a plan), apply (sites, databases,
// files and cron jobs created through the agent's own managers, journaled)
// and rollback from the journal.
//
// Virtualmin writes, per domain, feature files named DOMAIN_FEATURE
// (DOMAIN_virtualmin: the domain's settings as key=value lines;
// DOMAIN_mysql_DB / DOMAIN_postgres_DB: database dumps; DOMAIN_ssl_cert,
// _key, _ca; DOMAIN_web: the Apache vhost). A "one file per domain"
// backup is a tar of the home directory with the feature files in
// .backup/; a single-file backup holds the feature files at the top level
// and each home as a nested archive DOMAIN_dir.tar. Archives may be gzip,
// bzip2, zstd or zip compressed.
package vimport

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"strings"
	"time"
)

// entry is one item of a backup, its name relative to the home (for home
// data) or the feature file name.
type entry struct {
	name  string
	kind  byte // 'f' file, 'd' dir, 'l' symlink, '?' other
	mode  os.FileMode
	size  int64
	link  string
	mtime time.Time
	r     io.Reader
}

// Units an entry can belong to: unitFeature (a DOMAIN_FEATURE file),
// or a home: "home:DOMAIN" when the domain is known from the layout, or
// unitOwnHome for a per-domain archive's home (its domain is the one whose
// files are in .backup/).
const (
	unitFeature = "feature"
	unitOwnHome = "home:"
)

type visitor func(unit string, e *entry) error

// ErrEncrypted: Virtualmin can encrypt backups with GPG.
var ErrEncrypted = errors.New("this backup is encrypted (GPG): decrypt it with gpg --decrypt first, then import the result")

// decompress looks at r's first bytes and returns the decompressed
// stream and the archive kind left ("tar" or "zip").
func decompress(ctx context.Context, r io.Reader) (io.Reader, string, func(), error) {
	br := bufio.NewReaderSize(r, 1<<16)
	head, _ := br.Peek(512)
	done := func() {}
	switch {
	case len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b:
		gz, err := gzip.NewReader(br)
		if err != nil {
			return nil, "", done, fmt.Errorf("damaged gzip data: %w", err)
		}
		inner, kind, d2, err := decompress(ctx, gz)
		return inner, kind, func() { d2(); gz.Close() }, err
	case bytes.HasPrefix(head, []byte("BZh")):
		return decompress(ctx, bzip2.NewReader(br))
	case bytes.HasPrefix(head, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		if _, err := exec.LookPath("zstd"); err != nil {
			return nil, "", done, errors.New("this backup is zstd-compressed and zstd is not installed (apt install zstd)")
		}
		cmd := exec.CommandContext(ctx, "zstd", "-dc")
		cmd.Stdin = br
		out, err := cmd.StdoutPipe()
		if err != nil {
			return nil, "", done, err
		}
		if err := cmd.Start(); err != nil {
			return nil, "", done, err
		}
		inner, kind, d2, err := decompress(ctx, out)
		return inner, kind, func() { d2(); cmd.Process.Kill(); cmd.Wait() }, err
	case bytes.HasPrefix(head, []byte("PK\x03\x04")):
		return br, "zip", done, nil
	case len(head) >= 262 && string(head[257:262]) == "ustar":
		return br, "tar", done, nil
	case bytes.HasPrefix(head, []byte("-----BEGIN PGP")) || len(head) > 0 && (head[0] == 0x85 || head[0] == 0x84 || head[0] == 0x8c || head[0] == 0xa3 || head[0] == 0xc1 || head[0] == 0xc3):
		return nil, "", done, ErrEncrypted
	case len(head) == 0:
		return nil, "", done, errors.New("empty file")
	}
	return nil, "", done, errors.New("not a Virtualmin backup: expected a tar, tar.gz, tar.bz2, tar.zst or zip archive")
}

// cleanName makes an archive name relative ("./a/b" -> "a/b"); ok=false
// for names leaving the archive.
func cleanName(n string) (string, bool) {
	n = strings.ReplaceAll(n, "\\", "/")
	if strings.ContainsRune(n, 0) {
		return "", false
	}
	for _, part := range strings.Split(n, "/") {
		if part == ".." {
			return "", false
		}
	}
	c := strings.TrimPrefix(path.Clean("/"+n), "/")
	return c, true
}

// archives inside a backup: nested homes and per-domain archives.
func nestedKind(name string) (string, bool) {
	for _, s := range []string{".tar.gz", ".tgz", ".tar.bz2", ".tar.zst", ".tar", ".zip"} {
		if strings.HasSuffix(name, s) {
			return strings.TrimSuffix(name, s), true
		}
	}
	return "", false
}

// isDomain is a loose check for a Virtualmin domain name.
func isDomain(s string) bool {
	if len(s) < 3 || len(s) > 253 || !strings.Contains(s, ".") || strings.HasPrefix(s, ".") {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

// featureOf splits "example.com_mysql_shop" into domain and feature.
func featureOf(name string) (dom, feature string, ok bool) {
	i := strings.IndexByte(name, '_')
	if i <= 0 || !isDomain(name[:i]) {
		return "", "", false
	}
	return strings.ToLower(name[:i]), name[i+1:], true
}

// walk reads the backup file at p and calls fn for every entry.
func walk(ctx context.Context, p string, fn visitor) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	return walkStream(ctx, f, f, "", 0, fn)
}

// walkStream reads one archive. home is "" at the top level, or the unit
// its entries belong to (a nested home). ra is set when r can be read at
// random (zip needs it).
func walkStream(ctx context.Context, r io.Reader, ra *os.File, home string, depth int, fn visitor) error {
	if depth > 2 {
		return errors.New("archives nested too deep")
	}
	inner, kind, done, err := decompress(ctx, r)
	if err != nil {
		return err
	}
	defer done()
	if kind == "zip" {
		var f *os.File
		if ra != nil && inner != nil && depth == 0 {
			if _, err := ra.Seek(0, io.SeekStart); err != nil {
				return err
			}
			f = ra
		} else {
			// a nested zip: spill to a temporary file (zip needs random access)
			tmp, err := os.CreateTemp("", "mycpanel-import-*.zip")
			if err != nil {
				return err
			}
			defer os.Remove(tmp.Name())
			defer tmp.Close()
			if _, err := io.Copy(tmp, inner); err != nil {
				return err
			}
			f = tmp
		}
		fi, err := f.Stat()
		if err != nil {
			return err
		}
		zr, err := zip.NewReader(f, fi.Size())
		if err != nil {
			return fmt.Errorf("damaged zip archive: %w", err)
		}
		for _, zf := range zr.File {
			e := &entry{name: zf.Name, mode: zf.Mode().Perm(), size: int64(zf.UncompressedSize64), mtime: zf.Modified}
			switch {
			case zf.FileInfo().IsDir():
				e.kind = 'd'
			case zf.Mode()&os.ModeSymlink != 0:
				e.kind = 'l'
				rc, err := zf.Open()
				if err != nil {
					return err
				}
				b, _ := io.ReadAll(io.LimitReader(rc, 4096))
				rc.Close()
				e.link = string(b)
			case zf.Mode().IsRegular():
				e.kind = 'f'
			default:
				e.kind = '?'
			}
			var rc io.ReadCloser
			if e.kind == 'f' {
				if rc, err = zf.Open(); err != nil {
					return err
				}
				e.r = rc
			}
			err := dispatch(ctx, home, depth, e, fn)
			if rc != nil {
				rc.Close()
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	tr := tar.NewReader(inner)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("damaged archive: %w", err)
		}
		e := &entry{name: h.Name, mode: os.FileMode(h.Mode).Perm(), size: h.Size, link: h.Linkname, mtime: h.ModTime}
		switch h.Typeflag {
		case tar.TypeDir:
			e.kind = 'd'
		case tar.TypeReg, tar.TypeRegA:
			e.kind, e.r = 'f', tr
		case tar.TypeSymlink:
			e.kind = 'l'
		default:
			e.kind = '?'
		}
		if err := dispatch(ctx, home, depth, e, fn); err != nil {
			return err
		}
	}
}

// dispatch sorts an entry into features, homes and nested archives.
func dispatch(ctx context.Context, home string, depth int, e *entry, fn visitor) error {
	name, ok := cleanName(e.name)
	if !ok || name == "" {
		return nil // leaves the archive: never used
	}
	e.name = name
	if home != "" {
		// inside a home: its .backup/ holds the feature files
		if rest, ok := strings.CutPrefix(name, ".backup/"); ok && !strings.Contains(rest, "/") {
			if _, _, isFeature := featureOf(rest); isFeature {
				e.name = rest
				return fn(unitFeature, e)
			}
		}
		if name == ".backup" {
			return nil
		}
		return fn(home, e)
	}
	// top level; a per-domain archive has its feature files in .backup/
	if rest, ok := strings.CutPrefix(name, ".backup/"); ok && !strings.Contains(rest, "/") {
		if _, _, isFeature := featureOf(rest); isFeature {
			e.name = rest
			return fn(unitFeature, e)
		}
	}
	if name == ".backup" {
		return nil
	}
	if dom, feature, ok := featureOf(name); ok && !strings.Contains(name, "/") {
		if base, nested := nestedKind(feature); nested && base == "dir" && e.kind == 'f' {
			return walkStream(ctx, e.r, nil, unitOwnHome+dom, depth+1, fn)
		}
		return fn(unitFeature, e)
	}
	if dom, nested := nestedKind(name); nested && e.kind == 'f' && isDomain(dom) && !strings.Contains(name, "/") {
		// a per-domain archive inside a tarball of a backup folder
		return walkStream(ctx, e.r, nil, unitOwnHome+strings.ToLower(dom), depth+1, fn)
	}
	if strings.HasPrefix(name, "virtualmin_") || strings.HasSuffix(name, ".info") || strings.HasSuffix(name, ".dom") {
		return nil // Virtualmin's own settings and sidecars
	}
	// anything else at the top level of a per-domain archive is its home
	return fn(unitOwnHome, e)
}
