package vimport

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sadorect/mycpanel/agent/internal/dns"
	"github.com/sadorect/mycpanel/agent/internal/mail"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// Mail and zones of imported domains. Virtualmin's feature files:
//
//   DOMAIN_mail_users     two lines per user: user:hash:uid|w:gid:real:home:
//                         shell:email:quota:-:dbs:dbpass:groups:first:last,
//                         then the destinations ("\login" = its own mailbox)
//   DOMAIN_mail_aliases   "from: to1,to2" per forwarder (from "@DOMAIN" =
//                         the catch-all)
//   DOMAIN_mail_plainpass Webmin key=value: login=plain text password
//   DOMAIN_mail_domdkim   the domain's own DKIM key (empty: the server's)
//   DOMAIN_dns            the zone in BIND's format
//
// The mail itself is in each user's home (homes/LOGIN/Maildir, the owner's
// Maildir at the top of the domain's home), inside the home data.

// Mail is what the import needs of mail (nil: mail is not enabled).
type Mail interface {
	Lock() func()
	RestoreSteps(*mail.Export, string) ([]mutate.Step, []string, error)
	MailboxesDir(user string) string
	Remove(domain string) error
}

// Zones is what the import needs of DNS hosting (nil: not enabled).
type Zones interface {
	Hosted(string) bool
	Create(dns.CreateSpec) (*dns.Result, error)
	SetRecords(dns.RecordsSpec) (*dns.Result, error)
	GetSettings() (dns.Settings, error)
}

type vmUser struct {
	login, hash, home, email string
	to                       []string
}

type vmAlias struct {
	from string
	to   []string
}

func parseMailUsers(s string) []vmUser {
	lines := strings.Split(strings.ReplaceAll(s, "\r", ""), "\n")
	var out []vmUser
	for i := 0; i+1 < len(lines); i += 2 {
		f := strings.Split(lines[i], ":")
		if len(f) < 8 || f[0] == "" {
			continue
		}
		u := vmUser{login: f[0], hash: f[1], home: strings.TrimRight(f[5], "/"), email: strings.ToLower(strings.TrimSpace(f[7]))}
		for _, t := range strings.Split(lines[i+1], ",") {
			if t = strings.TrimSpace(t); t != "" {
				u.to = append(u.to, t)
			}
		}
		out = append(out, u)
	}
	return out
}

func parseMailAliases(s string) []vmAlias {
	var out []vmAlias
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r", ""), "\n") {
		from, to, ok := strings.Cut(l, ": ")
		if !ok || from == "" {
			continue
		}
		a := vmAlias{from: strings.ToLower(strings.TrimSpace(from))}
		for _, t := range strings.Split(to, ",") {
			if t = strings.TrimSpace(t); t != "" {
				a.to = append(a.to, t)
			}
		}
		out = append(out, a)
	}
	return out
}

// parseWebminFile reads Webmin's key=value files.
func parseWebminFile(s string) map[string]string {
	out := map[string]string{}
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r", ""), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			out[k] = v
		}
	}
	return out
}

// mailboxLocal is the mailbox an imported user becomes (its address
// before @), or "" if it has no address in this domain.
func mailboxLocal(u vmUser, domain string) string {
	if l, d, ok := strings.Cut(u.email, "@"); ok && d == domain {
		return l
	}
	return ""
}

// folderCopy: a user's Maildir in the backup, and the mailbox it fills.
type folderCopy struct {
	unit, prefix string // in the home data
	user, dst    string // the account here, the Maildir under its home
}

// mailFor turns a domain's Virtualmin mail into mail settings here, the
// Maildirs to copy and notes on what could not come along.
func mailFor(a *Analysis, d Domain, user string, aliasMail bool, recs []dns.Record) (*mail.Export, []folderCopy, []string) {
	var notes []string
	note := func(s string) { notes = append(notes, d.Domain+": "+s) }
	exp := &mail.Export{Format: 1, Domain: mail.Domain{Domain: d.Domain, Mailboxes: []mail.Mailbox{}, Aliases: []mail.Alias{}, AliasMail: aliasMail}}
	// homes of the units' roots, to find each user's Maildir
	roots := map[string]string{}
	for _, o := range a.Domains {
		if o.home != "" && o.unit == unitOwnHome+o.Domain {
			roots[o.home] = o.unit
		}
	}
	byLogin := map[string]string{} // login -> address here
	var copies []folderCopy
	for _, u := range d.mailUsers {
		local := mailboxLocal(u, d.Domain)
		if u.login == d.VirtualminUser {
			if d.Kind != "server" {
				continue // the owner's mailbox is its server's
			}
			if local == "" {
				local = strings.ToLower(u.login)
			}
		}
		if local == "" {
			continue // no mail (a web or FTP login only)
		}
		if err := mail.ValidLocal(local); err != nil {
			note(local + "@" + d.Domain + " was not imported (" + err.Error() + ")")
			continue
		}
		byLogin[u.login] = local + "@" + d.Domain
		hash := u.hash
		if !mail.UsableHash(hash) {
			if pw := d.plain[u.login]; pw != "" {
				hash, _ = mail.HashPassword(pw)
			} else {
				hash, _ = mail.HashPassword(randomPassword())
				note(local + "@" + d.Domain + " needs a new password (set it on the Mail page): its old one could not be carried over")
			}
		}
		exp.Domain.Mailboxes = append(exp.Domain.Mailboxes, mail.Mailbox{Local: local, Hash: hash})
		// its Maildir: under the root of the unit holding its home
		best := ""
		for h := range roots {
			if (u.home == h || strings.HasPrefix(u.home, h+"/")) && len(h) > len(best) {
				best = h
			}
		}
		if best != "" {
			rel := strings.TrimPrefix(strings.TrimPrefix(u.home, best), "/")
			copies = append(copies, folderCopy{unit: roots[best], prefix: path.Join(rel, "Maildir"), user: user,
				dst: path.Join("mailboxes", d.Domain, local, "Maildir")})
		}
	}
	// forwarding of mailboxes, then the forwarders
	aliases := map[string][]string{}
	skippedTargets := 0
	target := func(t string) (string, bool) {
		switch {
		case strings.HasPrefix(t, "\\"):
			a, ok := byLogin[strings.ReplaceAll(strings.TrimPrefix(t, "\\"), "\\", "")]
			return a, ok
		case strings.HasPrefix(t, "%1@"), strings.HasPrefix(t, "BOUNCE"), strings.HasPrefix(t, "|"), strings.HasPrefix(t, "/"), strings.HasPrefix(t, ":"):
			return "", false
		case strings.Contains(t, "@"):
			return strings.ToLower(t), true
		}
		return "", false
	}
	for _, u := range d.mailUsers {
		self, ok := byLogin[u.login]
		if !ok || len(u.to) == 0 {
			continue
		}
		var to []string
		for _, t := range u.to {
			if a, ok := target(t); ok {
				to = append(to, a)
			} else {
				skippedTargets++
			}
		}
		if len(to) > 0 && !(len(to) == 1 && to[0] == self) {
			aliases[strings.SplitN(self, "@", 2)[0]] = to
		}
	}
	for _, al := range d.mailAliases {
		local, dom, ok := strings.Cut(al.from, "@")
		if !ok || dom != d.Domain {
			continue
		}
		if local == "" {
			local = "*"
		} else if mail.ValidLocal(local) != nil {
			note("the forwarder " + al.from + " was not imported (not a valid name here)")
			continue
		}
		var to []string
		for _, t := range al.to {
			if a, ok := target(t); ok {
				to = append(to, a)
			} else {
				skippedTargets++
			}
		}
		if len(to) == 0 {
			if !(local == "*" && len(al.to) == 1 && strings.HasPrefix(al.to[0], "%1@")) {
				note("the forwarder " + al.from + " was not imported (it delivers to programs, files or bounces)")
			}
			continue
		}
		aliases[local] = to
	}
	if skippedTargets > 0 {
		note(fmt.Sprintf("%d forwarding destination(s) to programs, files, autoreplies or bounces were left out", skippedTargets))
	}
	// a destination in this domain must exist here
	exists := map[string]bool{}
	for _, b := range exp.Domain.Mailboxes {
		exists[b.Local+"@"+d.Domain] = true
	}
	for l := range aliases {
		exists[l+"@"+d.Domain] = true
	}
	locals := make([]string, 0, len(aliases))
	for l := range aliases {
		locals = append(locals, l)
	}
	sort.Strings(locals)
	for _, l := range locals {
		var to []string
		for _, t := range aliases[l] {
			if strings.HasSuffix(t, "@"+d.Domain) && !exists[t] && t != l+"@"+d.Domain {
				note("the forwarder " + l + " no longer forwards to " + t + " (not imported)")
				continue
			}
			to = append(to, t)
		}
		if len(to) > 0 {
			exp.Domain.Aliases = append(exp.Domain.Aliases, mail.Alias{Local: l, To: to})
		}
	}
	// the domain's own DKIM key, kept when the zone says which selector it had
	if d.dkim != "" {
		if pub, err := mail.DKIMPublic(d.dkim); err == nil {
			for _, r := range recs {
				if r.Type == "TXT" && strings.HasSuffix(r.Name, "._domainkey") && strings.Contains(strings.ReplaceAll(r.Value, " ", ""), "p="+pub) {
					exp.DKIMKey, exp.Domain.Selector = d.dkim, strings.TrimSuffix(r.Name, "._domainkey")
				}
			}
		}
		if exp.DKIMKey == "" {
			note("a new DKIM key is made (the old one's DNS record was not found): publish the new record where the DNS is not hosted here")
		}
	}
	return exp, copies, notes
}

func randomPassword() string {
	b := make([]byte, 18)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// zoneFor turns a domain's Virtualmin zone into records here: addresses
// of the old server become this server's (except for a mail host that
// stays behind), and when mail moves here the records the panel publishes
// for it (MX, SPF, DMARC, DKIM) are left to the panel.
func zoneFor(d Domain, recs []dns.Record, mailHere bool, ipv4, ipv6 string) ([]dns.Record, []string) {
	var notes []string
	oldV4, oldV6 := d.settings["ip"], d.settings["ip6"]
	mx := map[string]bool{}
	for _, r := range recs {
		if r.Type == "MX" {
			mx[r.Value] = true
		}
	}
	var out []dns.Record
	rewritten, dropped := 0, 0
	for _, r := range recs {
		full := d.Domain
		if r.Name != "@" {
			full = r.Name + "." + d.Domain
		}
		if mailHere && (r.Type == "MX" && r.Name == "@" || r.Type == "TXT" && (r.Name == "@" && strings.HasPrefix(r.Value, "v=spf1") || r.Name == "_dmarc" || strings.HasSuffix(r.Name, "._domainkey"))) {
			dropped++
			continue
		}
		if !mailHere && mx[full] {
			out = append(out, r) // mail stays on the old server
			continue
		}
		if r.Type == "A" && oldV4 != "" && r.Value == oldV4 && ipv4 != "" {
			r.Value = ipv4
			rewritten++
		}
		if r.Type == "AAAA" && oldV6 != "" && r.Value == oldV6 && ipv6 != "" {
			r.Value = ipv6
			rewritten++
		}
		out = append(out, r)
	}
	if rewritten > 0 {
		notes = append(notes, fmt.Sprintf("%s: %d address record(s) of the old server now point here", d.Domain, rewritten))
	}
	if dropped > 0 {
		notes = append(notes, fmt.Sprintf("%s: the old MX, SPF, DMARC and DKIM records were replaced by this server's", d.Domain))
	}
	return out, notes
}

// copyMaildirs streams the chosen Maildirs out of the backup into each
// account's home, through tar running as the account (like the files).
func (m *Manager) copyMaildirs(ctx context.Context, meta *Meta, a *Analysis, copies []folderCopy) (int, error) {
	if len(copies) == 0 {
		return 0, nil
	}
	type sink struct {
		tw    *tar.Writer
		stdin io.WriteCloser
		cmd   *exec.Cmd
		errb  *bytes.Buffer
	}
	sinks := map[string]*sink{}
	open := func(user string) (*sink, error) {
		if s := sinks[user]; s != nil {
			return s, nil
		}
		home := filepath.Dir(m.Mail.MailboxesDir(user))
		argv := m.AsUser(user, []string{"tar", "--extract", "--file=-", "--directory=" + home, "--no-same-owner", "--delay-directory-restore"})
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		var errb bytes.Buffer
		cmd.Stderr = &errb
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		s := &sink{tw: tar.NewWriter(stdin), stdin: stdin, cmd: cmd, errb: &errb}
		sinks[user] = s
		return s, nil
	}
	count := 0
	err := walk(ctx, filepath.Join(m.Dir, meta.ID, "source"), func(unit string, e *entry) error {
		if unit == unitFeature {
			return nil
		}
		if unit == unitOwnHome {
			if a.OwnHome == "" {
				return nil
			}
			unit = unitOwnHome + a.OwnHome
		}
		for _, c := range copies {
			if c.unit != unit || !pathUnder(e.name, c.prefix) {
				continue
			}
			rest := strings.TrimPrefix(strings.TrimPrefix(e.name, c.prefix), "/")
			s, err := open(c.user)
			if err != nil {
				return err
			}
			name := path.Join(c.dst, rest)
			switch e.kind {
			case 'd':
				return s.tw.WriteHeader(&tar.Header{Name: name + "/", Typeflag: tar.TypeDir, Mode: 0o700, ModTime: e.mtime, Format: tar.FormatPAX})
			case 'f':
				if err := s.tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o600, Size: e.size, ModTime: e.mtime, Format: tar.FormatPAX}); err != nil {
					return err
				}
				if _, err := io.CopyN(s.tw, e.r, e.size); err != nil {
					return err
				}
				count++
			}
			return nil // links and others are never part of a Maildir
		}
		return nil
	})
	var first error
	for u, s := range sinks {
		if err := s.tw.Close(); err != nil && first == nil {
			first = err
		}
		s.stdin.Close()
		if err := s.cmd.Wait(); err != nil && first == nil {
			first = fmt.Errorf("unpacking the mail of %s: %v: %s", u, err, trim(strings.TrimSpace(s.errb.String()), 1500))
		}
	}
	if err == nil {
		err = first
	}
	if err != nil {
		return 0, fmt.Errorf("copying the mail: %w", err)
	}
	return count, nil
}

func (m *Manager) applyMail(ctx context.Context, meta *Meta, a *Analysis, plan []plannedSite, res *Result, journal func(Action)) error {
	var copies []folderCopy
	for _, p := range plan {
		if !p.mail {
			continue
		}
		var recs []dns.Record
		if p.d.zone != "" {
			recs, _, _ = dns.ParseZone(p.d.zone, p.d.Domain)
		}
		aliasMail := false
		for _, o := range a.Domains {
			if o.Kind == "alias" && o.Parent == p.d.Domain && o.Mail && contains(p.aliases, o.Domain) {
				aliasMail = true
			}
		}
		exp, cs, notes := mailFor(a, p.d, p.user, aliasMail, recs)
		res.Notes = append(res.Notes, notes...)
		unlock := m.Mail.Lock()
		steps, rn, err := m.Mail.RestoreSteps(exp, p.user)
		if err == nil {
			journal(Action{Kind: "mail", Domain: p.d.Domain, User: p.user})
			err = mutate.Apply(steps)
		}
		unlock()
		if err != nil {
			// the site works without its mail: say so, carry on
			res.Notes = append(res.Notes, p.d.Domain+": its mail was not imported ("+err.Error()+")")
			continue
		}
		for _, n := range rn {
			res.Notes = append(res.Notes, p.d.Domain+": "+n)
		}
		res.Mailboxes += len(exp.Domain.Mailboxes)
		copies = append(copies, cs...)
	}
	n, err := m.copyMaildirs(ctx, meta, a, copies)
	res.Messages = n
	return err
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func (m *Manager) applyZones(plan []plannedSite, res *Result) {
	var v4, v6 string
	if m.Zones != nil {
		if s, err := m.Zones.GetSettings(); err == nil {
			v4, v6 = s.IPv4, s.IPv6
		}
	}
	for _, p := range plan {
		if !p.dns || m.Zones.Hosted(p.d.Domain) {
			continue
		}
		recs, skipped, err := dns.ParseZone(p.d.zone, p.d.Domain)
		if err != nil {
			res.Notes = append(res.Notes, p.d.Domain+": its zone was not imported ("+err.Error()+")")
			continue
		}
		recs, notes := zoneFor(p.d, recs, p.mail, v4, v6)
		if _, err := m.Zones.Create(dns.CreateSpec{Domain: p.d.Domain}); err != nil {
			res.Notes = append(res.Notes, p.d.Domain+": its zone was not imported ("+err.Error()+"); host it on the DNS page")
			continue
		}
		if _, err := m.Zones.SetRecords(dns.RecordsSpec{Domain: p.d.Domain, Records: recs}); err != nil {
			res.Notes = append(res.Notes, p.d.Domain+": the zone is hosted with the default records; its own were not taken ("+err.Error()+")")
			continue
		}
		res.Zones = append(res.Zones, p.d.Domain)
		res.Notes = append(res.Notes, notes...)
		if len(skipped) > 0 {
			res.Notes = append(res.Notes, fmt.Sprintf("%s: %d record(s) of the old zone were left out (%s)", p.d.Domain, len(skipped), trim(strings.Join(skipped, "; "), 300)))
		}
	}
	if len(res.Zones) > 0 {
		res.Notes = append(res.Notes, "the zones answer once the domains' name servers (at the registrar) point to this server")
	}
}
