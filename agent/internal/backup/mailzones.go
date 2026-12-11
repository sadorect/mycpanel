package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sadorect/mycpanel/agent/internal/dns"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mail"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// mailSteps plans putting a domain's mail back: its mailbox folders are
// unpacked beside the current ones and swapped in (the current folder is
// kept as a safety copy until the next restore), then the settings are
// replaced. Call with the mail lock held.
func (m *Manager) mailSteps(ctx context.Context, rec *domains.Record, mf *Manifest, src map[string]string) ([]mutate.Step, *ArchiveInfo, []string, error) {
	b, err := os.ReadFile(src[mf.Mail.Config.File])
	if err != nil {
		return nil, nil, nil, err
	}
	var exp mail.Export
	if err := json.Unmarshal(b, &exp); err != nil {
		return nil, nil, nil, domains.Invalid("the backup's mail settings are damaged: " + err.Error())
	}
	if exp.Domain.Domain != rec.Domain {
		return nil, nil, nil, domains.Invalid("the backup's mail settings are for " + exp.Domain.Domain)
	}
	var steps []mutate.Step
	var info *ArchiveInfo
	if mf.Mail.Folder != nil {
		archive := src[mf.Mail.Folder.File]
		if info, err = inspectArchive(archive); err != nil {
			return nil, nil, nil, domains.Invalid(strings.Replace(err.Error(), "files archive", "mail archive", 1))
		}
		steps = append(steps, m.mailFolderSteps(ctx, rec, archive, mf.ID)...)
	}
	ms, notes, err := m.Mail.RestoreSteps(&exp, rec.User)
	if err != nil {
		return nil, nil, nil, err
	}
	return append(steps, ms...), info, notes, nil
}

func (m *Manager) mailFolderSteps(ctx context.Context, rec *domains.Record, archive, id string) []mutate.Step {
	parent := m.Mail.MailboxesDir(rec.User)
	dir := m.Mail.Folder(rec.User, rec.Domain)
	staging := filepath.Join(parent, "."+rec.Domain+".restore-"+id)
	safety := filepath.Join(parent, "."+rec.Domain+".pre-restore-"+m.now().UTC().Format(idLayout))
	hadDir := false
	return []mutate.Step{
		{
			Desc: "unpack the mail as " + rec.User + " into " + staging,
			Do: func() error {
				// the account's own folder of mail domains, never a link elsewhere
				if fi, err := os.Lstat(parent); err == nil && !fi.IsDir() {
					return fmt.Errorf("%s is not a directory", parent)
				} else if err != nil {
					if err := os.Mkdir(parent, 0o700); err != nil {
						return err
					}
					if err := m.Sites.Users.Chown(parent, rec.User); err != nil {
						return err
					}
				}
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
			Desc: "swap it in for " + dir + "; the current mail is kept as " + safety,
			Do: func() error {
				hadDir = exists(dir)
				if hadDir {
					if err := os.Rename(dir, safety); err != nil {
						return err
					}
				}
				if err := os.Rename(staging, dir); err != nil {
					if hadDir {
						os.Rename(safety, dir)
					}
					return err
				}
				return nil
			},
			Undo: func() error {
				if err := os.Rename(dir, staging); err != nil {
					return err
				}
				if hadDir {
					return os.Rename(safety, dir)
				}
				return nil
			},
		},
		{
			Desc: "remove older pre-restore copies of " + rec.Domain + "'s mail (this one is kept)",
			Do: func() error {
				old, _ := filepath.Glob(filepath.Join(parent, "."+rec.Domain+".pre-restore-*"))
				for _, p := range old {
					if p != safety && idRe.MatchString(strings.TrimPrefix(filepath.Base(p), "."+rec.Domain+".pre-restore-")) {
						if err := os.RemoveAll(p); err != nil {
							return err
						}
					}
				}
				return nil
			},
		},
	}
}

// zoneSteps plans putting zones' records back: a zone hosted now gets the
// backup's records in place of its own; one not hosted is created first
// (with the backup's DNSSEC setting: new keys, so a new DS record).
func (m *Manager) zoneSteps(rec *domains.Record, mf *Manifest, src map[string]string) ([]mutate.Step, []string, error) {
	var steps []mutate.Step
	var names []string
	for _, zi := range mf.Zones {
		var z zoneFile
		b, err := os.ReadFile(src[zi.File])
		if err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal(b, &z); err != nil || z.Domain != zi.Domain {
			return nil, nil, domains.Invalid("the backup's zone of " + zi.Domain + " is damaged")
		}
		if z.Domain != rec.Domain && !contains(rec.Aliases, z.Domain) {
			return nil, nil, domains.Invalid(z.Domain + " is no longer the domain or an alias of " + rec.Domain + ": its zone is not restored")
		}
		names = append(names, z.Domain)
		if m.DNS.Hosted(z.Domain) {
			v, err := m.DNS.View(z.Domain)
			if err != nil {
				return nil, nil, err
			}
			if v.User != rec.User {
				return nil, nil, domains.Conflict("the zone of " + z.Domain + " belongs to " + v.User)
			}
			old := v.Records
			steps = append(steps, mutate.Step{
				Desc: fmt.Sprintf("replace the records of zone %s with the backup's %d", z.Domain, len(z.Records)),
				Do:   func() error { return m.setRecords(z.Domain, z.Records) },
				Undo: func() error { return m.setRecords(z.Domain, old) },
			})
			continue
		}
		steps = append(steps, mutate.Step{
			Desc: fmt.Sprintf("host the zone of %s again%s with the backup's %d record(s)", z.Domain, map[bool]string{true: " (DNSSEC, with new keys)", false: ""}[z.DNSSEC], len(z.Records)),
			Do: func() error {
				if _, err := m.DNS.Create(dns.CreateSpec{Domain: z.Domain, DNSSEC: z.DNSSEC}); err != nil {
					return err
				}
				if err := m.setRecords(z.Domain, z.Records); err != nil {
					m.DNS.Delete(dns.DeleteSpec{Domain: z.Domain})
					return err
				}
				return nil
			},
			Undo: func() error { _, err := m.DNS.Delete(dns.DeleteSpec{Domain: z.Domain}); return err },
		})
	}
	return steps, names, nil
}

// setRecords replaces a zone's own records; they get new ids (ids name
// records the zone has now).
func (m *Manager) setRecords(domain string, in []dns.Record) error {
	recs := make([]dns.Record, 0, len(in))
	for _, r := range in {
		r.ID, r.Managed = "", ""
		recs = append(recs, r)
	}
	_, err := m.DNS.SetRecords(dns.RecordsSpec{Domain: domain, Records: recs})
	return err
}
