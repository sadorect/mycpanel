package backup

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

// VerifySpec asks for a restore test of one backup (the newest when ID is
// empty).
type VerifySpec struct {
	Domain      string `json:"domain"`
	ID          string `json:"id"`
	Destination string `json:"destination"`
}

// Check is one part of a restore test.
type Check struct {
	Item   string `json:"item"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

type VerifyResult struct {
	Domain      string    `json:"domain"`
	Destination string    `json:"destination"`
	ID          string    `json:"id"`
	CreatedAt   time.Time `json:"created_at"`
	// Status is passed when every check passed, else failed.
	Status  string  `json:"status"`
	Checks  []Check `json:"checks"`
	Seconds float64 `json:"seconds"`
}

// Verify tests that a backup can be restored without touching the site:
// every file is checked against the manifest, the files archive is read in
// full and unpacked as the site's account into a scratch folder beside
// the site, each database dump is loaded into a throwaway database and its
// tables counted, mail and zone files are parsed. Everything made for the
// test is removed again.
func (m *Manager) Verify(spec VerifySpec) (*VerifyResult, error) {
	rec, err := m.Sites.Get(spec.Domain)
	if err != nil {
		return nil, err
	}
	st, err := m.store(spec.Destination)
	if err != nil {
		return nil, err
	}
	if err := m.lock(); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	ctx, cancel := m.ctx()
	defer cancel()
	m.cleanStaging()
	start := m.now()

	id := spec.ID
	if id == "" {
		complete, _, err := m.scan(ctx, st, rec.Domain)
		if err != nil {
			return nil, err
		}
		if len(complete) == 0 {
			return nil, domains.NotFound("there is no backup of " + rec.Domain + " at " + st.Kind() + " to test")
		}
		id = complete[len(complete)-1]
	}
	mf, err := m.manifest(ctx, st, rec.Domain, id)
	if err != nil {
		return nil, err
	}
	res := &VerifyResult{Domain: rec.Domain, Destination: st.Kind(), ID: mf.ID, CreatedAt: mf.CreatedAt, Status: "passed"}
	add := func(item string, err error, ok string) {
		c := Check{Item: item, OK: err == nil, Detail: ok}
		if err != nil {
			c.Detail = err.Error()
			res.Status = "failed"
		}
		res.Checks = append(res.Checks, c)
	}
	defer func() { res.Seconds = m.now().Sub(start).Seconds() }()

	items := mf.items()
	src, download, err := m.fetchVerified(ctx, st, rec.Domain, mf, items)
	defer os.RemoveAll(download)
	add("checksums", err, fmt.Sprintf("%d file(s) match the manifest", len(items)))
	if err != nil {
		return res, nil
	}

	if mf.Files != nil {
		webDir := "public_html"
		if mf.WebDir != "" {
			webDir += "/" + mf.WebDir
		}
		info, err := inspectFor(src[filesName], webDir)
		if err == nil && !info.HasWebDir {
			err = fmt.Errorf("the archive has no %s, the site's web folder", webDir)
		}
		if err != nil {
			add("files", err, "")
		} else {
			scratch := filepath.Join(filepath.Dir(m.Sites.SiteDir(*rec)), "."+rec.Domain+".verify-"+mf.ID)
			err := m.unpackScratch(rec.User, src[filesName], scratch)
			add("files", err, fmt.Sprintf("%d files, %d folders, %d links, %s unpacked as %s", info.Files, info.Dirs, info.Links, humanBytes(info.Bytes), rec.User))
		}
	}
	for _, d := range mf.Databases {
		item := d.Engine + " database " + d.Name
		if m.DBs == nil {
			add(item, fmt.Errorf("database management is not enabled"), "")
			continue
		}
		n, err := m.DBs.CheckDump(ctx, d.Engine, d.Name, rec.User, src[d.File])
		add(item, err, fmt.Sprintf("loaded into a scratch database: %d table(s)", n))
	}
	if mf.Mail != nil {
		b, err := os.ReadFile(src[mf.Mail.Config.File])
		if err == nil && !json.Valid(b) {
			err = fmt.Errorf("%s is not valid JSON", mf.Mail.Config.File)
		}
		add("mail settings", err, fmt.Sprintf("%d mailbox(es)", mf.Mail.Mailboxes))
		if mf.Mail.Folder != nil {
			info, err := inspectArchive(src[mf.Mail.Folder.File])
			detail := ""
			if err == nil {
				detail = fmt.Sprintf("%d files, %s", info.Files, humanBytes(info.Bytes))
			}
			add("mail folders", err, detail)
		}
	}
	for _, z := range mf.Zones {
		var zf zoneFile
		b, err := os.ReadFile(src[z.File])
		if err == nil {
			err = json.Unmarshal(b, &zf)
		}
		if err == nil && zf.Domain != z.Domain {
			err = fmt.Errorf("the file holds %s", zf.Domain)
		}
		add("DNS zone "+z.Domain, err, fmt.Sprintf("%d record(s)", len(zf.Records)))
	}
	return res, nil
}

// unpackScratch extracts the files as the account (as a restore would)
// into a fresh folder beside the site, then removes it.
func (m *Manager) unpackScratch(user, archive, scratch string) error {
	ctx, cancel := m.ctx()
	defer cancel()
	os.RemoveAll(scratch)
	if err := os.Mkdir(scratch, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	if err := m.Sites.Users.Chown(scratch, user); err != nil {
		return err
	}
	return m.extractSite(ctx, user, archive, scratch)
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}
