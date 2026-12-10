package backup

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// store is where finished backups live: a local directory or a bucket.
// Names are DOMAIN/ID/FILE.
type store interface {
	Kind() string
	Where(name string) string
	// Commit publishes a finished backup from a local staging directory;
	// manifest.json goes last, so a backup without one is incomplete.
	Commit(ctx context.Context, staging, prefix string, files []string) error
	Get(ctx context.Context, name string, w io.Writer) error
	// Local returns a path to read name from directly, if the store has one.
	Local(name string) (string, bool)
	List(ctx context.Context, prefix string) ([]Object, error)
	DeletePrefix(ctx context.Context, prefix string) error
}

type localStore struct{ dir string }

func (s localStore) Kind() string             { return "local" }
func (s localStore) Where(name string) string { return filepath.Join(s.dir, filepath.FromSlash(name)) }

func (s localStore) Commit(_ context.Context, staging, prefix string, _ []string) error {
	dst := s.Where(prefix)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return os.Rename(staging, dst) // same filesystem: atomic
}

func (s localStore) Get(_ context.Context, name string, w io.Writer) error {
	f, err := os.Open(s.Where(name))
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(w, f)
	return err
}

func (s localStore) Local(name string) (string, bool) { return s.Where(name), true }

func (s localStore) List(_ context.Context, prefix string) ([]Object, error) {
	var out []Object
	root := s.Where(prefix)
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return filepath.SkipDir
			}
			return err
		}
		if d.Type().IsRegular() {
			fi, err := d.Info()
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(s.dir, p)
			out = append(out, Object{Name: filepath.ToSlash(rel), Size: fi.Size()})
		}
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, err
}

func (s localStore) DeletePrefix(_ context.Context, prefix string) error {
	return os.RemoveAll(s.Where(strings.TrimSuffix(prefix, "/")))
}

type s3Store struct{ c *S3 }

func (s s3Store) Kind() string { return "s3" }
func (s s3Store) Where(name string) string {
	return "s3://" + s.c.Cfg.Bucket + "/" + s.c.key(name)
}

func (s s3Store) Commit(ctx context.Context, staging, prefix string, files []string) error {
	for _, f := range append(files, manifestName) {
		if err := s.c.PutFile(ctx, prefix+"/"+f, filepath.Join(staging, f)); err != nil {
			return err
		}
	}
	return os.RemoveAll(staging)
}

func (s s3Store) Get(ctx context.Context, name string, w io.Writer) error {
	return s.c.Get(ctx, name, w)
}
func (s s3Store) Local(string) (string, bool) { return "", false }
func (s s3Store) List(ctx context.Context, prefix string) ([]Object, error) {
	return s.c.List(ctx, prefix)
}

func (s s3Store) DeletePrefix(ctx context.Context, prefix string) error {
	objs, err := s.c.List(ctx, prefix)
	if err != nil {
		return err
	}
	// manifest first: a half-deleted backup must not look complete
	sort.Slice(objs, func(i, j int) bool {
		return strings.HasSuffix(objs[i].Name, manifestName) && !strings.HasSuffix(objs[j].Name, manifestName)
	})
	for _, o := range objs {
		if err := s.c.Delete(ctx, o.Name); err != nil {
			return err
		}
	}
	return nil
}
