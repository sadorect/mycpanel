package backup

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/sadorect/mycpanel/agent/internal/databases"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// DBCopy copies the database From into To (both the account's own).
type DBCopy struct {
	Engine string `json:"engine"`
	From   string `json:"from"`
	To     string `json:"to"`
}

// CopySpec copies one site's files and databases over another site of the
// same account: a staging copy is made from its live site, and pushed back.
type CopySpec struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Files bool   `json:"files"`
	// KeepFiles (relative to the site folder, like public_html/.env) stay
	// as the target has them: config files that hold the target's own
	// database password. A file the target lacks is left out of the copy.
	KeepFiles []string `json:"keep_files"`
	Databases []DBCopy `json:"databases"`
	// Hosts are replaced in addresses in MySQL databases (PHP serialized
	// data kept valid); PostgreSQL databases are copied as they are.
	Hosts  []HostPair `json:"hosts"`
	DryRun bool       `json:"dry_run"`
}

const maxKeepFiles = 20

func cleanKeepFile(p string) (string, error) {
	c := path.Clean(p)
	if p == "" || strings.HasPrefix(p, "/") || c == "." || c == ".." || strings.HasPrefix(c, "../") || strings.ContainsAny(p, "\x00\n") ||
		c == "logs" || strings.HasPrefix(c, "logs/") {
		return "", domains.Invalid(fmt.Sprintf("%q is not a file in the site's folder", p))
	}
	return c, nil
}

// gitDeployed: public_html is a link to a release (step 27).
func gitDeployed(siteDir string) bool {
	fi, err := os.Lstat(filepath.Join(siteDir, "public_html"))
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}

// Copy plans (and unless DryRun, does) copying a site's files and
// databases over another site of the same account, the way a restore
// does: the target's files are kept beside it until the next restore or
// copy, and each target database gets a safety dump; if anything fails,
// the target is put back as it was.
func (m *Manager) Copy(spec CopySpec) (*Result, error) {
	if spec.From == spec.To {
		return nil, domains.Invalid("a site cannot be copied onto itself")
	}
	from, err := m.Sites.Get(spec.From)
	if err != nil {
		return nil, err
	}
	to, err := m.Sites.Get(spec.To)
	if err != nil {
		return nil, err
	}
	if from.User != to.User {
		return nil, domains.Invalid(fmt.Sprintf("%s belongs to %s and %s to %s: copies stay within one account", from.Domain, from.User, to.Domain, to.User))
	}
	if !spec.Files && len(spec.Databases) == 0 {
		return nil, domains.Invalid("choose what to copy: files or databases")
	}
	for _, h := range spec.Hosts {
		if !hostOK(h.From) || !hostOK(h.To) || h.From == h.To {
			return nil, domains.Invalid(fmt.Sprintf("%q to %q is not a host name change", h.From, h.To))
		}
	}
	if len(spec.KeepFiles) > maxKeepFiles {
		return nil, domains.Invalid(fmt.Sprintf("at most %d files can be kept", maxKeepFiles))
	}
	var keep []string
	for _, p := range spec.KeepFiles {
		c, err := cleanKeepFile(p)
		if err != nil {
			return nil, err
		}
		keep = append(keep, c)
	}
	fromDir, toDir := m.Sites.SiteDir(*from), m.Sites.SiteDir(*to)
	if spec.Files {
		for _, d := range []string{fromDir, toDir} {
			if gitDeployed(d) {
				return nil, domains.Invalid(filepath.Base(d) + " is deployed from Git: its files come from the repository, so deploy the branch there instead of copying files")
			}
		}
	}
	if len(spec.Databases) > 0 && m.DBs == nil {
		return nil, domains.Invalid("database management is not enabled")
	}
	var owned []databases.Record
	if m.DBs != nil {
		if owned, err = m.DBs.Owned(from.User); err != nil {
			return nil, err
		}
	}
	find := func(engine, name string) *databases.Record {
		for i := range owned {
			if owned[i].Engine == engine && owned[i].Name == name {
				return &owned[i]
			}
		}
		return nil
	}
	seen := map[string]bool{}
	for _, d := range spec.Databases {
		if d.From == d.To {
			return nil, domains.Invalid("database " + d.From + " cannot be copied onto itself")
		}
		for _, n := range []string{d.From, d.To} {
			if find(d.Engine, n) == nil {
				return nil, domains.Invalid(d.Engine + " database " + n + " is not one of " + from.User + "'s databases")
			}
		}
		if seen[d.Engine+"/"+d.To] || seen[d.Engine+"/"+d.From] {
			return nil, domains.Invalid("database " + d.To + " is named twice")
		}
		seen[d.Engine+"/"+d.To] = true
	}

	res := &Result{Domain: to.Domain, Destination: "copy", Status: "planned"}
	if len(spec.Hosts) > 0 {
		for _, d := range spec.Databases {
			if d.Engine != "mysql" {
				res.Warnings = append(res.Warnings, "addresses are not rewritten in the PostgreSQL database "+d.To+": it is copied as it is")
			}
		}
	}
	if spec.DryRun {
		if spec.Files {
			res.CurrentBytes = dirSize(toDir)
			res.EstimatedBytes = dirSize(fromDir)
			res.Steps = append(res.Steps, "archive "+fromDir+" as "+from.User+" (logs excluded)",
				"unpack it as "+to.User+" beside "+toDir)
			for _, k := range keep {
				res.Steps = append(res.Steps, "keep "+to.Domain+"'s own "+k)
			}
			res.Steps = append(res.Steps, "swap it in for "+toDir+"; the current files are kept beside it until the next restore or copy (logs stay in place)")
		}
		for _, d := range spec.Databases {
			src, dst := find(d.Engine, d.From), find(d.Engine, d.To)
			plan := DBPlan{Engine: d.Engine, Name: d.To, CurrentBytes: dst.SizeBytes}
			if src.SizeBytes != nil {
				plan.Bytes = *src.SizeBytes
			}
			res.Databases = append(res.Databases, plan)
			res.Steps = append(res.Steps, "dump "+d.Engine+" database "+d.From)
			if d.Engine == "mysql" && len(spec.Hosts) > 0 {
				res.Steps = append(res.Steps, "rewrite addresses in it: "+describeHosts(spec.Hosts))
			}
			res.Steps = append(res.Steps, "dump the current "+d.To+" (the way back), drop and re-create it, load the copy")
		}
		return res, nil
	}

	if err := m.lock(); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	ctx, cancel := m.ctx()
	defer cancel()
	m.cleanStaging()
	id := m.now().UTC().Format(idLayout)
	work := filepath.Join(m.Dir, ".staging", "copy-"+to.Domain+"-"+id)
	if err := os.MkdirAll(work, 0o700); err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)

	// gather everything first: nothing of the target changes until it is all here
	var steps []mutate.Step
	if spec.Files {
		archive := filepath.Join(work, filesName)
		warnings, err := m.archiveSite(ctx, from.User, fromDir, archive)
		if err != nil {
			return nil, err
		}
		res.Warnings = append(res.Warnings, warnings...)
		webDir := "public_html"
		if to.WebDir != "" {
			webDir += "/" + to.WebDir
		}
		info, err := inspectFor(archive, webDir)
		if err != nil {
			return nil, err
		}
		res.Archive, res.CurrentBytes = info, dirSize(toDir)
		if !info.HasWebDir {
			res.Warnings = append(res.Warnings, from.Domain+" has no "+webDir+", the web folder of "+to.Domain)
		}
		fsteps, safety := m.fileSteps(ctx, to, toDir, archive, "copy-"+id)
		if len(keep) > 0 {
			staging := filepath.Join(filepath.Dir(toDir), "."+to.Domain+".restore-copy-"+id)
			ks := mutate.Step{
				Desc: "keep " + to.Domain + "'s own " + strings.Join(keep, ", "),
				Do:   func() error { return m.keepFiles(ctx, to.User, toDir, staging, keep) },
			}
			fsteps = append(fsteps[:1], append([]mutate.Step{ks}, fsteps[1:]...)...)
		}
		steps = append(steps, fsteps...)
		if exists(toDir) {
			res.SafetyCopy = safety
		}
	}
	names := map[string]string{}
	for _, d := range spec.Databases {
		names[d.From] = d.To
	}
	for _, d := range spec.Databases {
		ext, err := m.DBs.BackupExt(d.Engine)
		if err != nil {
			return nil, err
		}
		dump := filepath.Join(work, "db-"+d.Engine+"-"+d.From+ext)
		if err := m.DBs.DumpTo(ctx, d.Engine, d.From, from.User, dump); err != nil {
			return nil, fmt.Errorf("dumping %s database %s: %w", d.Engine, d.From, err)
		}
		if d.Engine == "mysql" && strings.HasSuffix(dump, ".gz") {
			out := filepath.Join(work, "db-"+d.Engine+"-"+d.To+".copy"+ext)
			n, err := rewriteDumpFile(dump, out, spec.Hosts, names)
			if err != nil {
				return nil, fmt.Errorf("rewriting the copy of %s: %w", d.From, err)
			}
			if len(spec.Hosts) > 0 {
				res.Steps = append(res.Steps, fmt.Sprintf("rewrote addresses in %d value(s) of %s: %s", n, d.From, describeHosts(spec.Hosts)))
			}
			dump = out
		}
		src, dst := find(d.Engine, d.From), find(d.Engine, d.To)
		plan := DBPlan{Engine: d.Engine, Name: d.To, CurrentBytes: dst.SizeBytes}
		if src.SizeBytes != nil {
			plan.Bytes = *src.SizeBytes
		}
		res.Databases = append(res.Databases, plan)
		dsteps, err := m.DBs.RestoreSteps(ctx, databases.RestoreSpec{Engine: d.Engine, Name: d.To, Owner: to.User, Source: dump})
		if err != nil {
			return nil, err
		}
		steps = append(steps, dsteps...)
	}
	res.Steps = append(res.Steps, mutate.Descriptions(steps)...)
	if len(spec.Databases) > 0 {
		unlock := m.DBs.Lock()
		defer unlock()
	}
	if err := mutate.Apply(steps); err != nil {
		return nil, err
	}
	res.Status = "copied"
	return res, nil
}

func describeHosts(hosts []HostPair) string {
	var parts []string
	for _, h := range hosts {
		parts = append(parts, h.From+" → "+h.To)
	}
	return strings.Join(parts, ", ")
}

func rewriteDumpFile(in, out string, hosts []HostPair, names map[string]string) (int, error) {
	f, err := os.Open(in)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return 0, err
	}
	o, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer o.Close()
	zw := gzip.NewWriter(o)
	n, err := RewriteMySQLDump(gz, zw, hosts, names)
	if err != nil {
		return n, err
	}
	if err := zw.Close(); err != nil {
		return n, err
	}
	return n, o.Sync()
}

// keepFiles puts the target's own copies of files (its config) into the
// unpacked copy, as the account: nothing here follows the account's links
// with root's rights.
func (m *Manager) keepFiles(ctx context.Context, user, current, staging string, keep []string) error {
	for _, k := range keep {
		dst := filepath.Join(staging, filepath.FromSlash(k))
		if err := m.runAs(ctx, user, "rm", "-rf", "--", dst); err != nil {
			return err
		}
		src := filepath.Join(current, filepath.FromSlash(k))
		if !exists(src) {
			continue
		}
		if err := m.runAs(ctx, user, "mkdir", "-p", "--", filepath.Dir(dst)); err != nil {
			return err
		}
		if err := m.runAs(ctx, user, "cp", "-a", "--no-target-directory", "--", src, dst); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) runAs(ctx context.Context, user string, argv ...string) error {
	full := m.asUser(user, argv)
	cmd := exec.CommandContext(ctx, full[0], full[1:]...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %v: %s", argv[0], err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
