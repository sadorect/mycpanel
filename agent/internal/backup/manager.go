// Package backup makes and restores per-site backups: the site's files
// (as the site's own user) plus its databases, kept in a local directory
// or an S3 bucket, with retention and a dry run for every restore.
package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/databases"
	"github.com/sadorect/mycpanel/agent/internal/dns"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mail"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

const (
	manifestName   = "manifest.json"
	filesName      = "files.tar.gz"
	mailName       = "mail.tar.gz"
	mailConfigName = "mail.json"
	idLayout       = "20060102-150405"
	maxKeep        = 365
	defaultKeep    = 7
)

var idRe = regexp.MustCompile(`^\d{8}-\d{6}(-\d{1,2})?$`)

type Manager struct {
	Sites *domains.Manager
	// DBs is nil when database management is disabled.
	DBs *databases.Manager
	// Mail and DNS are nil when disabled: a site's mail (settings and
	// mailboxes) and hosted zones (its domain's and aliases') are backed up
	// with it.
	Mail *mail.Manager
	DNS  *dns.Manager
	// Dir holds local backups (DOMAIN/ID/...) and staging (.staging);
	// normally /var/lib/mycpanel/backups/sites.
	Dir string
	// ConfigPath stores the S3 destination (with its secret, mode 0600).
	ConfigPath string
	// AsUser wraps a command to run as a site's user (runuser if nil).
	AsUser func(user string, argv []string) []string
	Now    func() time.Time
	// Agent is recorded in each manifest.
	Agent string
	// Timeout bounds one backup or restore.
	Timeout time.Duration

	newS3 func(S3Config) *S3
	mu    sync.Mutex
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) ctx() (context.Context, context.CancelFunc) {
	d := m.Timeout
	if d <= 0 {
		d = 6 * time.Hour
	}
	return context.WithTimeout(context.Background(), d)
}

func (m *Manager) lock() error {
	if !m.mu.TryLock() {
		return domains.Conflict("another backup or restore is running; try again when it has finished")
	}
	return nil
}

// Item is one file of a backup.
type Item struct {
	File   string `json:"file"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type DBItem struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
	Item
}

// Manifest describes a complete backup; its presence marks it complete.
type Manifest struct {
	Format    int        `json:"format"`
	ID        string     `json:"id"`
	Domain    string     `json:"domain"`
	User      string     `json:"user"`
	CreatedAt time.Time  `json:"created_at"`
	Agent     string     `json:"agent,omitempty"`
	PHP       string     `json:"php,omitempty"`
	WebDir    string     `json:"web_dir,omitempty"`
	Files     *Item      `json:"files,omitempty"`
	Databases []DBItem   `json:"databases,omitempty"`
	Mail      *MailItem  `json:"mail,omitempty"`
	Zones     []ZoneItem `json:"zones,omitempty"`
	Warnings  []string   `json:"warnings,omitempty"`
	SizeBytes int64      `json:"size_bytes"`
	Seconds   float64    `json:"seconds"`
}

// MailItem is the domain's mail: settings (mailboxes with password
// hashes, forwarders, filters, DKIM key) and the mailbox folders.
type MailItem struct {
	Config    Item  `json:"config"`
	Folder    *Item `json:"folder,omitempty"`
	Mailboxes int   `json:"mailboxes"`
}

// ZoneItem is a hosted zone's own records and DNSSEC setting.
type ZoneItem struct {
	Domain  string `json:"domain"`
	Records int    `json:"records"`
	Item
}

// zoneFile is a zone as a backup holds it.
type zoneFile struct {
	Format  int          `json:"format"`
	Domain  string       `json:"domain"`
	DNSSEC  bool         `json:"dnssec"`
	Records []dns.Record `json:"records"`
}

func (mf *Manifest) items() []Item {
	var out []Item
	if mf.Files != nil {
		out = append(out, *mf.Files)
	}
	for _, d := range mf.Databases {
		out = append(out, d.Item)
	}
	if mf.Mail != nil {
		out = append(out, mf.Mail.Config)
		if mf.Mail.Folder != nil {
			out = append(out, *mf.Mail.Folder)
		}
	}
	for _, z := range mf.Zones {
		out = append(out, z.Item)
	}
	return out
}

type DBRef struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
}

type BackupSpec struct {
	Domain      string `json:"domain"`
	Destination string `json:"destination"` // local or s3
	// Databases to include; null means all the site owner's databases.
	Databases *[]DBRef `json:"databases"`
	SkipFiles bool     `json:"skip_files"`
	// SkipMail, SkipDNS leave out the domain's mail and hosted zones
	// (included when there are any).
	SkipMail bool `json:"skip_mail"`
	SkipDNS  bool `json:"skip_dns"`
	// Keep is how many backups of this site to keep at the destination.
	Keep   int  `json:"keep"`
	DryRun bool `json:"dry_run"`
}

type RestoreSpec struct {
	Domain      string  `json:"domain"`
	ID          string  `json:"id"`
	Destination string  `json:"destination"`
	Files       bool    `json:"files"`
	Databases   []DBRef `json:"databases"`
	// Mail puts back the mailboxes, their mail and the mail settings; DNS
	// the zones' records (creating zones not hosted now).
	Mail   bool `json:"mail"`
	DNS    bool `json:"dns"`
	DryRun bool `json:"dry_run"`
}

type DBPlan struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	// CurrentBytes is the live database's size now, if known.
	CurrentBytes *int64 `json:"current_bytes,omitempty"`
}

type Result struct {
	Domain      string   `json:"domain"`
	Destination string   `json:"destination"`
	ID          string   `json:"id,omitempty"`
	Location    string   `json:"location,omitempty"`
	Status      string   `json:"status"`
	Steps       []string `json:"steps"`
	Warnings    []string `json:"warnings,omitempty"`
	// backup
	EstimatedBytes int64     `json:"estimated_bytes,omitempty"`
	Manifest       *Manifest `json:"manifest,omitempty"`
	Pruned         []string  `json:"pruned,omitempty"`
	// restore
	Archive      *ArchiveInfo `json:"archive,omitempty"`
	CurrentBytes int64        `json:"current_bytes,omitempty"`
	Databases    []DBPlan     `json:"databases,omitempty"`
	SafetyCopy   string       `json:"safety_copy,omitempty"`
	MailArchive  *ArchiveInfo `json:"mail_archive,omitempty"`
	Zones        []string     `json:"zones,omitempty"`
}

// ---- destinations ----

type Destinations struct {
	Local string    `json:"local"`
	S3    *S3Config `json:"s3"`
}

type DestinationSpec struct {
	// S3 replaces the S3 destination; an empty secret keeps the stored one
	// (same access key). Remove deletes it.
	S3     *S3Config `json:"s3"`
	Remove bool      `json:"remove"`
}

func (m *Manager) loadS3() (*S3Config, error) {
	b, err := os.ReadFile(m.ConfigPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c S3Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", m.ConfigPath, err)
	}
	return &c, nil
}

func (m *Manager) Destinations() (*Destinations, error) {
	c, err := m.loadS3()
	if err != nil {
		return nil, err
	}
	d := &Destinations{Local: m.Dir}
	if c != nil {
		r := c.Redacted()
		d.S3 = &r
	}
	return d, nil
}

func (m *Manager) client(c S3Config) *S3 {
	if m.newS3 != nil {
		return m.newS3(c)
	}
	return NewS3(c)
}

// SetDestination checks a new S3 destination (write, read, list, delete)
// before saving it, so a typo shows now rather than at the next backup.
func (m *Manager) SetDestination(spec DestinationSpec) (*Destinations, error) {
	if spec.Remove {
		if err := os.Remove(m.ConfigPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return m.Destinations()
	}
	if spec.S3 == nil {
		return nil, domains.Invalid("nothing to change: give s3 or remove")
	}
	c := *spec.S3
	if c.SecretKey == "" {
		old, err := m.loadS3()
		if err != nil {
			return nil, err
		}
		if old == nil || old.AccessKey != c.AccessKey {
			return nil, domains.Invalid("the secret key is required for a new access key")
		}
		c.SecretKey = old.SecretKey
	}
	if err := c.Validate(); err != nil {
		return nil, domains.Invalid(err.Error())
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := m.client(c).Check(ctx); err != nil {
		return nil, domains.Invalid("the bucket could not be used: " + err.Error())
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	if err := os.MkdirAll(filepath.Dir(m.ConfigPath), 0o700); err != nil {
		return nil, err
	}
	tmp := m.ConfigPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, m.ConfigPath); err != nil {
		return nil, err
	}
	return m.Destinations()
}

func (m *Manager) store(kind string) (store, error) {
	switch kind {
	case "", "local":
		return localStore{dir: m.Dir}, nil
	case "s3":
		c, err := m.loadS3()
		if err != nil {
			return nil, err
		}
		if c == nil {
			return nil, domains.Invalid("no S3 destination is configured")
		}
		return s3Store{c: m.client(*c)}, nil
	}
	return nil, domains.Invalid("destination must be local or s3")
}

// ---- listing ----

// List returns the complete backups of domain at a destination, newest first.
func (m *Manager) List(domain, destination string) ([]Manifest, error) {
	if err := domains.ValidateDomain(domain); err != nil {
		return nil, err
	}
	st, err := m.store(destination)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	complete, _, err := m.scan(ctx, st, domain)
	if err != nil {
		return nil, err
	}
	out := make([]Manifest, 0, len(complete))
	for i := len(complete) - 1; i >= 0; i-- {
		mf, err := m.manifest(ctx, st, domain, complete[i])
		if err != nil {
			return nil, err
		}
		out = append(out, *mf)
	}
	return out, nil
}

// scan returns the ids of complete backups (oldest first) and of
// incomplete ones (no manifest) of a domain.
func (m *Manager) scan(ctx context.Context, st store, domain string) (complete, incomplete []string, err error) {
	objs, err := st.List(ctx, domain+"/")
	if err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	for _, o := range objs {
		parts := strings.Split(o.Name, "/")
		if len(parts) != 3 || parts[0] != domain || !idRe.MatchString(parts[1]) {
			continue
		}
		if _, ok := seen[parts[1]]; !ok {
			seen[parts[1]] = false
		}
		if parts[2] == manifestName {
			seen[parts[1]] = true
		}
	}
	for id, ok := range seen {
		if ok {
			complete = append(complete, id)
		} else {
			incomplete = append(incomplete, id)
		}
	}
	sort.Strings(complete)
	sort.Strings(incomplete)
	return complete, incomplete, nil
}

func (m *Manager) manifest(ctx context.Context, st store, domain, id string) (*Manifest, error) {
	if !idRe.MatchString(id) {
		return nil, domains.Invalid("backup id " + id + " is not valid")
	}
	var b strings.Builder
	if err := st.Get(ctx, domain+"/"+id+"/"+manifestName, &b); err != nil {
		var se *S3Error
		if errors.Is(err, os.ErrNotExist) || (errors.As(err, &se) && se.Status == 404) {
			return nil, domains.NotFound("backup " + id + " of " + domain + " does not exist at this destination")
		}
		return nil, err
	}
	var mf Manifest
	if err := json.Unmarshal([]byte(b.String()), &mf); err != nil {
		return nil, fmt.Errorf("backup %s of %s: damaged manifest: %w", id, domain, err)
	}
	if mf.Domain != domain || mf.ID != id {
		return nil, fmt.Errorf("backup %s of %s: manifest describes %s/%s", id, domain, mf.Domain, mf.ID)
	}
	return &mf, nil
}

// ---- backup ----

func dirSize(root string) int64 {
	var n int64
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && p == filepath.Join(root, "logs") {
			return filepath.SkipDir
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

func (m *Manager) databasesFor(user string, want *[]DBRef) ([]databases.Record, error) {
	if m.DBs == nil {
		if want != nil && len(*want) > 0 {
			return nil, domains.Invalid("database management is not enabled")
		}
		return nil, nil
	}
	owned, err := m.DBs.Owned(user)
	if err != nil {
		return nil, err
	}
	if want == nil {
		return owned, nil
	}
	var out []databases.Record
	for _, w := range *want {
		found := false
		for _, r := range owned {
			if r.Engine == w.Engine && r.Name == w.Name {
				out, found = append(out, r), true
			}
		}
		if !found {
			return nil, domains.Invalid(w.Engine + " database " + w.Name + " is not one of " + user + "'s databases")
		}
	}
	return out, nil
}

// Backup plans (and unless DryRun, makes) a backup of one site.
func (m *Manager) Backup(spec BackupSpec) (*Result, error) {
	rec, err := m.Sites.Get(spec.Domain)
	if err != nil {
		return nil, err
	}
	if spec.Keep == 0 {
		spec.Keep = defaultKeep
	}
	if spec.Keep < 1 || spec.Keep > maxKeep {
		return nil, domains.Invalid(fmt.Sprintf("keep must be 1-%d", maxKeep))
	}
	st, err := m.store(spec.Destination)
	if err != nil {
		return nil, err
	}
	dbs, err := m.databasesFor(rec.User, spec.Databases)
	if err != nil {
		return nil, err
	}
	var exp *mail.Export
	if m.Mail != nil && !spec.SkipMail {
		if exp, err = m.Mail.Export(rec.Domain); err != nil {
			return nil, err
		}
	}
	var zones []zoneFile
	if m.DNS != nil && !spec.SkipDNS {
		for _, name := range append([]string{rec.Domain}, rec.Aliases...) {
			if !m.DNS.Hosted(name) {
				continue
			}
			v, err := m.DNS.View(name)
			if err != nil {
				return nil, err
			}
			if v.User == rec.User {
				zones = append(zones, zoneFile{Format: 1, Domain: name, DNSSEC: v.DNSSEC, Records: v.Records})
			}
		}
	}
	if spec.SkipFiles && len(dbs) == 0 && exp == nil && len(zones) == 0 {
		return nil, domains.Invalid("nothing to back up: no files, databases, mail or zones")
	}
	siteDir := m.Sites.SiteDir(*rec)
	res := &Result{Domain: rec.Domain, Destination: st.Kind(), Status: "planned"}
	if !spec.SkipFiles {
		res.Steps = append(res.Steps, "archive "+siteDir+" as "+rec.User+" (logs excluded)")
		res.EstimatedBytes += dirSize(siteDir)
	}
	for _, d := range dbs {
		res.Steps = append(res.Steps, "dump "+d.Engine+" database "+d.Name)
		if d.SizeBytes != nil {
			res.EstimatedBytes += *d.SizeBytes
		}
	}
	mailFolder := ""
	if exp != nil {
		res.Steps = append(res.Steps, fmt.Sprintf("save the mail settings of %s (%d mailbox(es), forwarders, filters, DKIM key)", rec.Domain, len(exp.Domain.Mailboxes)))
		if f := m.Mail.Folder(rec.User, rec.Domain); exists(f) {
			mailFolder = f
			res.Steps = append(res.Steps, "archive the mail in "+f+" as "+rec.User)
			res.EstimatedBytes += dirSize(f)
		}
	}
	for _, z := range zones {
		res.Steps = append(res.Steps, fmt.Sprintf("save the DNS zone of %s (%d record(s) of its own)", z.Domain, len(z.Records)))
	}
	res.Steps = append(res.Steps,
		"record sizes and SHA-256 checksums in "+manifestName,
		"store at "+st.Where(rec.Domain+"/ID/"),
		fmt.Sprintf("keep the newest %d backups of %s there", spec.Keep, rec.Domain))
	if spec.DryRun {
		return res, nil
	}
	if err := m.lock(); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	ctx, cancel := m.ctx()
	defer cancel()
	m.cleanStaging()

	start := m.now()
	id := start.UTC().Format(idLayout)
	if existing, _, _ := m.scan(ctx, st, rec.Domain); contains(existing, id) {
		id += "-2"
	}
	staging := filepath.Join(m.Dir, ".staging", rec.Domain+"-"+id)
	if err := os.MkdirAll(staging, 0o700); err != nil {
		return nil, err
	}
	defer os.RemoveAll(staging)

	mf := &Manifest{Format: 1, ID: id, Domain: rec.Domain, User: rec.User, CreatedAt: start.UTC(), Agent: m.Agent, PHP: rec.PHP, WebDir: rec.WebDir}
	var files []string
	add := func(name string) (Item, error) {
		size, sum, err := hashFile(filepath.Join(staging, name))
		files = append(files, name)
		mf.SizeBytes += size
		return Item{File: name, Size: size, SHA256: sum}, err
	}
	if !spec.SkipFiles {
		warnings, err := m.archiveSite(ctx, rec.User, siteDir, filepath.Join(staging, filesName))
		if err != nil {
			return nil, err
		}
		mf.Warnings = append(mf.Warnings, warnings...)
		it, err := add(filesName)
		if err != nil {
			return nil, err
		}
		mf.Files = &it
	}
	for _, d := range dbs {
		ext, err := m.DBs.BackupExt(d.Engine)
		if err != nil {
			return nil, err
		}
		name := "db-" + d.Engine + "-" + d.Name + ext
		if err := m.DBs.DumpTo(ctx, d.Engine, d.Name, rec.User, filepath.Join(staging, name)); err != nil {
			return nil, fmt.Errorf("dumping %s database %s: %w", d.Engine, d.Name, err)
		}
		it, err := add(name)
		if err != nil {
			return nil, err
		}
		mf.Databases = append(mf.Databases, DBItem{Engine: d.Engine, Name: d.Name, Item: it})
	}
	if exp != nil {
		b, _ := json.MarshalIndent(exp, "", "  ")
		if err := os.WriteFile(filepath.Join(staging, mailConfigName), b, 0o600); err != nil {
			return nil, err
		}
		cfg, err := add(mailConfigName)
		if err != nil {
			return nil, err
		}
		mf.Mail = &MailItem{Config: cfg, Mailboxes: len(exp.Domain.Mailboxes)}
		if mailFolder != "" {
			warnings, err := m.archiveDir(ctx, rec.User, mailFolder, filepath.Join(staging, mailName))
			if err != nil {
				return nil, err
			}
			mf.Warnings = append(mf.Warnings, warnings...)
			it, err := add(mailName)
			if err != nil {
				return nil, err
			}
			mf.Mail.Folder = &it
		}
	}
	for _, z := range zones {
		name := "zone-" + z.Domain + ".json"
		b, _ := json.MarshalIndent(z, "", "  ")
		if err := os.WriteFile(filepath.Join(staging, name), b, 0o600); err != nil {
			return nil, err
		}
		it, err := add(name)
		if err != nil {
			return nil, err
		}
		mf.Zones = append(mf.Zones, ZoneItem{Domain: z.Domain, Records: len(z.Records), Item: it})
	}
	mf.Seconds = m.now().Sub(start).Seconds()
	b, _ := json.MarshalIndent(mf, "", "  ")
	if err := os.WriteFile(filepath.Join(staging, manifestName), b, 0o600); err != nil {
		return nil, err
	}
	prefix := rec.Domain + "/" + id
	if err := st.Commit(ctx, staging, prefix, files); err != nil {
		return nil, fmt.Errorf("storing the backup: %w", err)
	}
	res.ID, res.Location, res.Manifest, res.Warnings = id, st.Where(prefix+"/"), mf, mf.Warnings
	res.Status = "done"
	pruned, err := m.prune(ctx, st, rec.Domain, spec.Keep, id)
	res.Pruned = pruned
	if err != nil {
		res.Warnings = append(res.Warnings, "the backup is complete, but removing old backups failed: "+err.Error())
	}
	return res, nil
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// prune keeps the newest keep complete backups and removes leftovers of
// interrupted ones (never the backup just made).
func (m *Manager) prune(ctx context.Context, st store, domain string, keep int, current string) ([]string, error) {
	complete, incomplete, err := m.scan(ctx, st, domain)
	if err != nil {
		return nil, err
	}
	var gone []string
	for _, id := range incomplete {
		if id != current {
			if err := st.DeletePrefix(ctx, domain+"/"+id+"/"); err != nil {
				return gone, err
			}
		}
	}
	for len(complete) > keep {
		if complete[0] == current {
			break
		}
		if err := st.DeletePrefix(ctx, domain+"/"+complete[0]+"/"); err != nil {
			return gone, err
		}
		gone = append(gone, complete[0])
		complete = complete[1:]
	}
	return gone, nil
}

// cleanStaging removes staging left by crashes (older than a day).
func (m *Manager) cleanStaging() {
	dir := filepath.Join(m.Dir, ".staging")
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && m.now().Sub(fi.ModTime()) > 24*time.Hour {
			os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

// Delete removes one backup.
func (m *Manager) Delete(domain, id, destination string) error {
	if err := domains.ValidateDomain(domain); err != nil {
		return err
	}
	st, err := m.store(destination)
	if err != nil {
		return err
	}
	if err := m.lock(); err != nil {
		return err
	}
	defer m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if _, err := m.manifest(ctx, st, domain, id); err != nil {
		return err
	}
	return st.DeletePrefix(ctx, domain+"/"+id+"/")
}

// Open streams one file of a backup (for downloads); size is from the manifest.
func (m *Manager) Open(ctx context.Context, domain, id, destination, file string, w func(size int64) io.Writer) error {
	if err := domains.ValidateDomain(domain); err != nil {
		return err
	}
	st, err := m.store(destination)
	if err != nil {
		return err
	}
	mf, err := m.manifest(ctx, st, domain, id)
	if err != nil {
		return err
	}
	for _, it := range mf.items() {
		if it.File == file {
			return st.Get(ctx, domain+"/"+id+"/"+file, w(it.Size))
		}
	}
	return domains.NotFound(file + " is not part of backup " + id)
}

// ---- restore ----

// Restore verifies a backup (checksums, archive contents) and plans
// putting it back; unless DryRun, it applies the plan. The current site
// directory is kept beside the restored one until the next restore, and
// each database gets a safety dump first, so a restore can be undone.
func (m *Manager) Restore(spec RestoreSpec) (*Result, error) {
	rec, err := m.Sites.Get(spec.Domain)
	if err != nil {
		return nil, err
	}
	st, err := m.store(spec.Destination)
	if err != nil {
		return nil, err
	}
	if !spec.Files && len(spec.Databases) == 0 && !spec.Mail && !spec.DNS {
		return nil, domains.Invalid("choose what to restore: files, databases, mail or DNS")
	}
	if err := m.lock(); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	ctx, cancel := m.ctx()
	defer cancel()
	m.cleanStaging()

	mf, err := m.manifest(ctx, st, rec.Domain, spec.ID)
	if err != nil {
		return nil, err
	}
	if mf.User != rec.User {
		return nil, domains.Invalid(fmt.Sprintf("backup %s was made when %s belonged to %s; it now belongs to %s", mf.ID, rec.Domain, mf.User, rec.User))
	}
	var want []Item
	var dbs []DBItem
	if spec.Files {
		if mf.Files == nil {
			return nil, domains.Invalid("backup " + mf.ID + " has no files")
		}
		want = append(want, *mf.Files)
	}
	for _, r := range spec.Databases {
		found := false
		for _, d := range mf.Databases {
			if d.Engine == r.Engine && d.Name == r.Name {
				dbs, want, found = append(dbs, d), append(want, d.Item), true
			}
		}
		if !found {
			return nil, domains.Invalid(r.Engine + " database " + r.Name + " is not in backup " + mf.ID)
		}
	}
	if len(dbs) > 0 && m.DBs == nil {
		return nil, domains.Invalid("database management is not enabled")
	}
	if spec.Mail {
		if mf.Mail == nil {
			return nil, domains.Invalid("backup " + mf.ID + " has no mail")
		}
		if m.Mail == nil {
			return nil, domains.Invalid("mail is not enabled on this server")
		}
		want = append(want, mf.Mail.Config)
		if mf.Mail.Folder != nil {
			want = append(want, *mf.Mail.Folder)
		}
	}
	if spec.DNS {
		if len(mf.Zones) == 0 {
			return nil, domains.Invalid("backup " + mf.ID + " has no DNS zones")
		}
		if m.DNS == nil {
			return nil, domains.Invalid("DNS hosting is not enabled on this server")
		}
		for _, z := range mf.Zones {
			want = append(want, z.Item)
		}
	}

	res := &Result{Domain: rec.Domain, Destination: st.Kind(), ID: mf.ID, Status: "planned"}
	// fetch (S3) and verify every chosen file before planning anything
	src, download, err := m.fetchVerified(ctx, st, rec.Domain, mf, want)
	if err != nil {
		return nil, err
	}
	res.Steps = append(res.Steps, fmt.Sprintf("verified %d file(s) of backup %s against their SHA-256 checksums", len(want), mf.ID))

	var steps []mutate.Step
	siteDir := m.Sites.SiteDir(*rec)
	if spec.Files {
		webDir := "public_html"
		if rec.WebDir != "" {
			webDir += "/" + rec.WebDir
		}
		info, err := inspectFor(src[filesName], webDir)
		if err != nil {
			return nil, domains.Invalid(err.Error())
		}
		res.Archive, res.CurrentBytes = info, dirSize(siteDir)
		if !info.HasWebDir {
			res.Warnings = append(res.Warnings, "the backup has no "+webDir+", the site's web directory: the site will show an error until it exists")
		}
		fsteps, safety := m.fileSteps(ctx, rec, siteDir, src[filesName], mf.ID)
		steps = append(steps, fsteps...)
		if exists(siteDir) {
			res.SafetyCopy = safety
		}
	}
	var unlock func()
	if len(dbs) > 0 {
		recs, _ := m.DBs.Owned(rec.User)
		for _, d := range dbs {
			plan := DBPlan{Engine: d.Engine, Name: d.Name, Bytes: d.Size}
			for _, r := range recs {
				if r.Engine == d.Engine && r.Name == d.Name {
					plan.CurrentBytes = r.SizeBytes
				}
			}
			res.Databases = append(res.Databases, plan)
			dsteps, err := m.DBs.RestoreSteps(ctx, databases.RestoreSpec{Engine: d.Engine, Name: d.Name, Owner: rec.User, Source: src[d.File]})
			if err != nil {
				return nil, err
			}
			steps = append(steps, dsteps...)
		}
	}
	if spec.Mail {
		// held from planning through applying: the plan is built on the current mail state
		unlockMail := m.Mail.Lock()
		defer unlockMail()
		msteps, info, notes, err := m.mailSteps(ctx, rec, mf, src)
		if err != nil {
			return nil, err
		}
		steps = append(steps, msteps...)
		res.MailArchive = info
		res.Warnings = append(res.Warnings, notes...)
	}
	if spec.DNS {
		zsteps, names, err := m.zoneSteps(rec, mf, src)
		if err != nil {
			return nil, err
		}
		steps = append(steps, zsteps...)
		res.Zones = names
	}
	res.Steps = append(res.Steps, mutate.Descriptions(steps)...)
	if spec.DryRun {
		return res, nil // a downloaded copy stays in staging for the real run
	}
	if len(dbs) > 0 {
		unlock = m.DBs.Lock()
		defer unlock()
	}
	if err := mutate.Apply(steps); err != nil {
		return nil, err
	}
	os.RemoveAll(download)
	res.Status = "restored"
	return res, nil
}

// fetchVerified gives local paths of a backup's files (downloading them
// from S3 into staging, where a dry run leaves them for the real run) after
// checking each against the manifest.
func (m *Manager) fetchVerified(ctx context.Context, st store, domain string, mf *Manifest, want []Item) (map[string]string, string, error) {
	src := map[string]string{}
	download := filepath.Join(m.Dir, ".staging", "restore-"+domain+"-"+mf.ID+"-"+st.Kind())
	for _, it := range want {
		p, ok := st.Local(domain + "/" + mf.ID + "/" + it.File)
		if !ok {
			p = filepath.Join(download, it.File)
			if size, sum, err := hashFile(p); err != nil || size != it.Size || sum != it.SHA256 {
				if err := os.MkdirAll(download, 0o700); err != nil {
					return nil, download, err
				}
				if err := fetch(ctx, st, domain+"/"+mf.ID+"/"+it.File, p); err != nil {
					return nil, download, err
				}
			}
		}
		size, sum, err := hashFile(p)
		if err != nil {
			return nil, download, err
		}
		if size != it.Size || sum != it.SHA256 {
			return nil, download, fmt.Errorf("backup %s is damaged: %s does not match its checksum", mf.ID, it.File)
		}
		src[it.File] = p
	}
	return src, download, nil
}

func fetch(ctx context.Context, st store, name, dst string) error {
	tmp := dst + ".partial"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if err := st.Get(ctx, name, f); err != nil {
		f.Close()
		return fmt.Errorf("downloading %s: %w", name, err)
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// fileSteps: unpack beside the site as its user, then swap directories
// (the live logs directory moves into the restored tree, so the web
// server's open log files keep working), then drop older safety copies.
func (m *Manager) fileSteps(ctx context.Context, rec *domains.Record, siteDir, archive, id string) ([]mutate.Step, string) {
	parent := filepath.Dir(siteDir)
	staging := filepath.Join(parent, "."+rec.Domain+".restore-"+id)
	safety := filepath.Join(parent, "."+rec.Domain+".pre-restore-"+m.now().UTC().Format(idLayout))
	logs := "logs"
	hadSite := exists(siteDir)
	movedLogs := false
	return []mutate.Step{
		{
			Desc: "unpack the files as " + rec.User + " into " + staging,
			Do: func() error {
				os.RemoveAll(staging)
				if err := os.Mkdir(staging, 0o700); err != nil {
					return err
				}
				if err := m.Sites.Users.Chown(staging, rec.User); err != nil {
					return err
				}
				return m.extractSite(ctx, rec.User, archive, staging)
			},
			Undo: func() error { return os.RemoveAll(staging) },
		},
		{
			Desc: "swap it in for " + siteDir + "; the current files are kept as " + safety + " (logs stay in place)",
			Do: func() error {
				if hadSite {
					if err := os.Rename(siteDir, safety); err != nil {
						return err
					}
					if exists(filepath.Join(safety, logs)) {
						os.RemoveAll(filepath.Join(staging, logs))
						if err := os.Rename(filepath.Join(safety, logs), filepath.Join(staging, logs)); err != nil {
							os.Rename(safety, siteDir)
							return err
						}
						movedLogs = true
					}
				}
				if err := os.Rename(staging, siteDir); err != nil {
					if movedLogs {
						os.Rename(filepath.Join(staging, logs), filepath.Join(safety, logs))
					}
					if hadSite {
						os.Rename(safety, siteDir)
					}
					return err
				}
				return nil
			},
			Undo: func() error {
				if err := os.Rename(siteDir, staging); err != nil {
					return err
				}
				if movedLogs {
					if err := os.Rename(filepath.Join(staging, logs), filepath.Join(safety, logs)); err != nil {
						return err
					}
				}
				if hadSite {
					return os.Rename(safety, siteDir)
				}
				return nil
			},
		},
		{
			Desc: "remove older pre-restore copies of " + rec.Domain + " (this one is kept)",
			Do: func() error {
				old, _ := filepath.Glob(filepath.Join(parent, "."+rec.Domain+".pre-restore-*"))
				for _, p := range old {
					if p != safety && idRe.MatchString(strings.TrimPrefix(path.Base(filepath.ToSlash(p)), "."+rec.Domain+".pre-restore-")) {
						if err := os.RemoveAll(p); err != nil {
							return err
						}
					}
				}
				return nil
			},
		},
	}, safety
}
