package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"strings"
)

// archiveSite writes siteDir (except logs/) to out as a gzipped tar. tar
// runs as the site's own user, so it can only read what the owner can: a
// symlink planted in the site cannot pull other people's files into the
// backup. Returns tar's warnings (unreadable or changing files).
func (m *Manager) archiveSite(ctx context.Context, user, siteDir, out string) (warnings []string, err error) {
	return m.archiveDir(ctx, user, siteDir, out, "--exclude=./logs")
}

// archiveDir is archiveSite for any directory of the user's (excludes are
// tar options).
func (m *Manager) archiveDir(ctx context.Context, user, siteDir, out string, excludes ...string) (warnings []string, err error) {
	f, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	args := append([]string{"tar", "--create", "--gzip", "--file=-", "--directory=" + siteDir, "--anchored"}, excludes...)
	argv := m.asUser(user, append(args, "--warning=no-file-changed", "--warning=no-file-removed", "."))
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = f, &stderr
	runErr := cmd.Run()
	if err := f.Sync(); err != nil {
		return nil, err
	}
	for _, l := range strings.Split(strings.TrimSpace(stderr.String()), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.Contains(l, "Exiting with failure status") && len(warnings) < 20 {
			warnings = append(warnings, l)
		}
	}
	var ee *exec.ExitError
	if runErr != nil && !(errors.As(runErr, &ee) && ee.ExitCode() <= 2) {
		return nil, fmt.Errorf("archiving %s: %v: %s", siteDir, runErr, strings.Join(warnings, "; "))
	}
	// exit 1/2 still wrote an archive (minus what could not be read); make
	// sure it is complete before calling the backup good
	if _, err := inspectArchive(out); err != nil {
		return nil, fmt.Errorf("archiving %s: %v (%s)", siteDir, err, strings.Join(warnings, "; "))
	}
	return warnings, nil
}

// extractSite unpacks a verified archive into dir as the site's user.
func (m *Manager) extractSite(ctx context.Context, user, archive, dir string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	argv := m.asUser(user, []string{"tar", "--extract", "--gzip", "--file=-", "--directory=" + dir,
		"--preserve-permissions", "--no-same-owner"})
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var stderr bytes.Buffer
	cmd.Stdin, cmd.Stderr = f, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 1500 {
			msg = msg[:1500]
		}
		return fmt.Errorf("extracting the files: %v: %s", err, msg)
	}
	return nil
}

func (m *Manager) asUser(user string, argv []string) []string {
	if m.AsUser != nil {
		return m.AsUser(user, argv)
	}
	return append([]string{"runuser", "-u", user, "--"}, argv...)
}

// ArchiveInfo summarises a files archive.
type ArchiveInfo struct {
	Files int   `json:"files"`
	Dirs  int   `json:"dirs"`
	Links int   `json:"links"`
	Bytes int64 `json:"bytes"`
	// HasWebDir: the site's current web directory is in the archive.
	HasWebDir bool `json:"has_web_dir"`
}

// inspectArchive reads the whole archive (proving it is complete and not
// corrupt) and refuses anything a site backup cannot legitimately hold:
// absolute names, names leaving the site, devices. Extraction happens as
// the unprivileged owner anyway; this is a second line of defence and the
// numbers for the dry run.
func inspectArchive(p string) (*ArchiveInfo, error) { return inspectFor(p, "") }

// inspectFor is inspectArchive that also reports whether want (a relative
// directory such as public_html/public) is in the archive.
func inspectFor(p, want string) (*ArchiveInfo, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("files archive is not gzip: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	info := &ArchiveInfo{}
	bad := func(name string) bool {
		c := path.Clean(name)
		return strings.HasPrefix(name, "/") || c == ".." || strings.HasPrefix(c, "../")
	}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return info, nil
		}
		if err != nil {
			return nil, fmt.Errorf("files archive is damaged: %w", err)
		}
		if want != "" && path.Clean(h.Name) == want {
			info.HasWebDir = true
		}
		if bad(h.Name) {
			return nil, fmt.Errorf("files archive holds %q, outside the site", h.Name)
		}
		switch h.Typeflag {
		case tar.TypeReg, tar.TypeRegA:
			info.Files++
			info.Bytes += h.Size
		case tar.TypeDir:
			info.Dirs++
		case tar.TypeSymlink:
			info.Links++
		case tar.TypeLink:
			if bad(h.Linkname) {
				return nil, fmt.Errorf("files archive links %q to %q, outside the site", h.Name, h.Linkname)
			}
			info.Links++
		case tar.TypeXGlobalHeader, tar.TypeXHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
		default:
			return nil, fmt.Errorf("files archive holds %q of a type a site never has (%c)", h.Name, h.Typeflag)
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return nil, fmt.Errorf("files archive is damaged: %w", err)
		}
	}
}

// hashFile returns the size and SHA-256 of a file.
func hashFile(p string) (int64, string, error) {
	f, err := os.Open(p)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return n, hex.EncodeToString(h.Sum(nil)), err
}
