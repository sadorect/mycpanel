package mail

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// Filter is one rule of a mailbox's Sieve script: when Field matches
// Value, Action happens and later rules are skipped.
type Filter struct {
	Field  string `json:"field"`            // from, to, subject, header
	Header string `json:"header,omitempty"` // the header's name (Field "header")
	Match  string `json:"match"`            // contains, is, not_contains
	Value  string `json:"value"`
	Action string `json:"action"`           // move, forward, copy, discard
	Target string `json:"target,omitempty"` // folder (move) or address (forward, copy)
}

// Vacation answers incoming mail, at most once per sender every Days days,
// between Start and End (YYYY-MM-DD, both optional, in the server's time
// zone). Spam, mailing lists and automatic mail get no answer.
type Vacation struct {
	Enabled bool   `json:"enabled"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
	Start   string `json:"start,omitempty"`
	End     string `json:"end,omitempty"`
	Days    int    `json:"days"`
}

type FiltersSpec struct {
	Domain   string    `json:"domain"`
	Local    string    `json:"local"`
	Filters  []Filter  `json:"filters"`
	Vacation *Vacation `json:"vacation"`
	DryRun   bool      `json:"dry_run"`
}

const (
	maxFilters   = 50
	maxValue     = 200
	maxVacation  = 4000
	sieveFile    = ".dovecot.sieve"
	sieveCompile = ".dovecot.svbin"
)

var (
	headerRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	folderRe = regexp.MustCompile(`^[\p{L}\p{N} _\-]+(\.[\p{L}\p{N} _\-]+)*$`)
	dateRe   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

func printable(s string, multiline bool) bool {
	for _, r := range s {
		if r == '\n' && multiline {
			continue
		}
		if unicode.IsControl(r) && !(multiline && r == '\r') && r != '\t' {
			return false
		}
	}
	return true
}

func normalizeFilters(in []Filter, self string) ([]Filter, error) {
	if len(in) > maxFilters {
		return nil, domains.Invalid(fmt.Sprintf("at most %d filters", maxFilters))
	}
	out := []Filter{}
	for i, f := range in {
		n := fmt.Sprintf("filter %d: ", i+1)
		f.Field, f.Match, f.Action = strings.TrimSpace(f.Field), strings.TrimSpace(f.Match), strings.TrimSpace(f.Action)
		f.Value, f.Target, f.Header = strings.TrimSpace(f.Value), strings.TrimSpace(f.Target), strings.TrimSpace(f.Header)
		switch f.Field {
		case "from", "to", "subject":
			f.Header = ""
		case "header":
			if !headerRe.MatchString(f.Header) {
				return nil, domains.Invalid(n + "a header name is letters, digits and hyphens")
			}
		default:
			return nil, domains.Invalid(n + "the field is from, to, subject or header")
		}
		switch f.Match {
		case "contains", "is", "not_contains":
		default:
			return nil, domains.Invalid(n + "the match is contains, is or not_contains")
		}
		if f.Value == "" || len(f.Value) > maxValue || !printable(f.Value, false) {
			return nil, domains.Invalid(fmt.Sprintf("%sthe value is 1-%d characters on one line", n, maxValue))
		}
		switch f.Action {
		case "move":
			if len(f.Target) > 100 || !folderRe.MatchString(f.Target) || strings.EqualFold(f.Target, "INBOX") {
				return nil, domains.Invalid(n + "the folder is letters, digits, spaces, - and _ (sub-folders with a dot: Work.Projects), not INBOX")
			}
		case "forward", "copy":
			t := strings.ToLower(f.Target)
			if err := validTarget(t); err != nil {
				return nil, domains.Invalid(n + err.Error())
			}
			if t == self {
				return nil, domains.Invalid(n + "a mailbox cannot forward to itself")
			}
			f.Target = t
		case "discard":
			f.Target = ""
		default:
			return nil, domains.Invalid(n + "the action is move, forward, copy or discard")
		}
		out = append(out, f)
	}
	return out, nil
}

// validTarget checks an address mail is forwarded to.
func validTarget(a string) error {
	at := strings.LastIndexByte(a, '@')
	if at < 1 || len(a) > 254 || strings.ContainsAny(a, " \t\r\n\"\\,;<>()") {
		return errors.New("the address to forward to is not valid")
	}
	if err := domains.ValidateDomain(a[at+1:]); err != nil {
		return errors.New("the address to forward to has no valid domain")
	}
	return nil
}

func normalizeVacation(v *Vacation, now time.Time) (*Vacation, error) {
	if v == nil || !v.Enabled {
		return nil, nil
	}
	c := *v
	c.Subject, c.Body = strings.TrimSpace(c.Subject), strings.TrimSpace(strings.ReplaceAll(c.Body, "\r\n", "\n"))
	if c.Subject == "" {
		c.Subject = "Out of office"
	}
	if len(c.Subject) > maxValue || !printable(c.Subject, false) {
		return nil, domains.Invalid(fmt.Sprintf("the vacation subject is at most %d characters on one line", maxValue))
	}
	if c.Body == "" || len(c.Body) > maxVacation || !printable(c.Body, true) {
		return nil, domains.Invalid(fmt.Sprintf("the vacation message is 1-%d characters", maxVacation))
	}
	if c.Days == 0 {
		c.Days = 1
	}
	if c.Days < 1 || c.Days > 30 {
		return nil, domains.Invalid("a sender gets the vacation answer again after 1-30 days")
	}
	var start, end time.Time
	for _, d := range []struct {
		s *string
		t *time.Time
	}{{&c.Start, &start}, {&c.End, &end}} {
		*d.s = strings.TrimSpace(*d.s)
		if *d.s == "" {
			continue
		}
		t, err := time.Parse("2006-01-02", *d.s)
		if err != nil || !dateRe.MatchString(*d.s) {
			return nil, domains.Invalid("vacation dates are YYYY-MM-DD")
		}
		*d.t = t
	}
	if !start.IsZero() && !end.IsZero() && end.Before(start) {
		return nil, domains.Invalid("the vacation ends before it starts")
	}
	if !end.IsZero() && end.Before(now.Truncate(24*time.Hour).AddDate(0, 0, -1)) {
		return nil, domains.Invalid("the vacation has already ended")
	}
	return &c, nil
}

// sieveQuote writes a Sieve quoted string.
func sieveQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// renderSieve is a mailbox's own script; "" means it needs none.
// addresses are the mailbox's address and the aliases that reach it (the
// vacation answers mail sent to any of them).
func renderSieve(filters []Filter, v *Vacation, addresses []string) string {
	if len(filters) == 0 && v == nil {
		return ""
	}
	req := map[string]bool{}
	var body strings.Builder
	if v != nil {
		req["vacation"] = true
		var conds []string
		if v.Start != "" {
			conds = append(conds, `currentdate :value "ge" "date" `+sieveQuote(v.Start))
		}
		if v.End != "" {
			conds = append(conds, `currentdate :value "le" "date" `+sieveQuote(v.End))
		}
		quoted := make([]string, len(addresses))
		for i, a := range addresses {
			quoted[i] = sieveQuote(a)
		}
		act := fmt.Sprintf("vacation :days %d :subject %s :addresses [%s] %s;", v.Days, sieveQuote(v.Subject), strings.Join(quoted, ", "), sieveQuote(v.Body))
		if len(conds) > 0 {
			req["date"], req["relational"] = true, true
			fmt.Fprintf(&body, "if allof (%s) {\n  %s\n}\n", strings.Join(conds, ", "), act)
		} else {
			body.WriteString(act + "\n")
		}
	}
	for _, f := range filters {
		test := ""
		match := ":contains"
		if f.Match == "is" {
			match = ":is"
		}
		switch f.Field {
		case "from":
			test = fmt.Sprintf(`address %s "from" %s`, match, sieveQuote(f.Value))
		case "to":
			test = fmt.Sprintf(`address %s ["to", "cc"] %s`, match, sieveQuote(f.Value))
		case "subject":
			test = fmt.Sprintf(`header %s "subject" %s`, match, sieveQuote(f.Value))
		case "header":
			test = fmt.Sprintf(`header %s %s %s`, match, sieveQuote(f.Header), sieveQuote(f.Value))
		}
		if f.Match == "not_contains" {
			test = "not " + test
		}
		var act string
		switch f.Action {
		case "move":
			req["fileinto"], req["mailbox"] = true, true
			act = "fileinto :create " + sieveQuote(f.Target) + ";"
		case "forward":
			act = "redirect " + sieveQuote(f.Target) + ";"
		case "copy":
			req["copy"] = true
			act = "redirect :copy " + sieveQuote(f.Target) + ";"
		case "discard":
			act = "discard;"
		}
		fmt.Fprintf(&body, "if %s {\n  %s\n  stop;\n}\n", test, act)
	}
	var names []string
	for _, n := range []string{"fileinto", "mailbox", "copy", "vacation", "date", "relational"} {
		if req[n] {
			names = append(names, sieveQuote(n))
		}
	}
	head := "# " + marker + ": filters and vacation answer set in the panel (changes here are overwritten)\n"
	if len(names) > 0 {
		head += "require [" + strings.Join(names, ", ") + "];\n"
	}
	return head + body.String()
}

// checkSieve compiles a script with sievec in a private directory.
func (m *Manager) checkSieve(script string) error {
	if len(m.Sievec) == 0 || script == "" {
		return nil
	}
	dir, err := os.MkdirTemp("", "mycpanel-sieve-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "check.sieve")
	if err := os.WriteFile(p, []byte(script), 0o600); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := m.Run(ctx, m.Sievec[0], append(append([]string{}, m.Sievec[1:]...), p, filepath.Join(dir, "check.svbin"))...)
	if err != nil {
		return fmt.Errorf("the generated Sieve script does not compile: %s", toolOutput(out, err))
	}
	return nil
}

// mailboxAddresses are the addresses that deliver to a mailbox: its own
// and the domain's aliases forwarding to it.
func mailboxAddresses(dom *Domain, local string) []string {
	self := addr(local, dom.Domain)
	out := []string{self}
	for _, a := range dom.Aliases {
		if a.Local == "*" {
			continue
		}
		for _, t := range a.To {
			if t == self {
				out = append(out, addr(a.Local, dom.Domain))
			}
		}
	}
	return out
}

// SetFilters replaces a mailbox's filters and vacation answer.
func (m *Manager) SetFilters(spec FiltersSpec) (*Result, error) {
	if !m.sieveOn() {
		return nil, domains.Invalid("filters and vacation answers need Dovecot's Sieve plugin (package dovecot-sieve); install it and save the mail settings again")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.setup().Enabled {
		return nil, domains.Invalid("mail is not set up")
	}
	dom, all, err := m.editDomain(spec.Domain)
	if err != nil {
		return nil, err
	}
	i, err := m.mailboxIndex(dom, spec.Local)
	if err != nil {
		return nil, err
	}
	self := addr(spec.Local, spec.Domain)
	fs, err := normalizeFilters(spec.Filters, self)
	if err != nil {
		return nil, err
	}
	v, err := normalizeVacation(spec.Vacation, m.now())
	if err != nil {
		return nil, err
	}
	nd := clone(dom)
	nd.Mailboxes[i].Filters, nd.Mailboxes[i].Vacation = fs, v
	if len(fs) == 0 {
		nd.Mailboxes[i].Filters = nil
	}
	old, script := m.scriptFor(dom, spec.Local), m.scriptFor(nd, spec.Local)
	res := &Result{Domain: spec.Domain, Status: "planned"}
	if old == script && sameFilters(dom.Mailboxes[i], nd.Mailboxes[i]) {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	if err := m.checkSieve(script); err != nil {
		return nil, err
	}
	ss, err := m.syncSteps(replace(all, nd.Domain, nd))
	if err != nil {
		return nil, err
	}
	steps := append([]mutate.Step{m.stateStep(nd, dom)}, ss...)
	steps = append(steps, m.scriptStep(dom.User, dom.Domain, spec.Local, old, script))
	return m.finish(res, steps, spec.DryRun, "updated")
}

func sameFilters(a, b Mailbox) bool {
	return fmt.Sprint(a.Filters) == fmt.Sprint(b.Filters) && fmt.Sprint(a.Vacation) == fmt.Sprint(b.Vacation)
}

// scriptFor renders the script of one mailbox of dom.
func (m *Manager) scriptFor(dom *Domain, local string) string {
	for _, b := range dom.Mailboxes {
		if b.Local == local {
			return renderSieve(b.Filters, b.Vacation, mailboxAddresses(dom, local))
		}
	}
	return ""
}

// scriptStep writes (or removes) a mailbox's script, as its account.
func (m *Manager) scriptStep(user, domain, local, old, script string) mutate.Step {
	home := m.mailboxHome(user, domain, local)
	desc := "write the mailbox's Sieve script " + filepath.Join(home, sieveFile)
	if script == "" {
		desc = "remove the mailbox's Sieve script " + filepath.Join(home, sieveFile)
	}
	return mutate.Step{
		Desc: desc,
		Do:   func() error { return m.putScript(user, domain, local, script) },
		Undo: func() error { return m.putScript(user, domain, local, old) },
	}
}

// aliasScriptSteps rewrites the scripts whose vacation answers depend on
// the domain's aliases (they list the addresses that reach the mailbox).
func (m *Manager) aliasScriptSteps(old, nd *Domain) []mutate.Step {
	var steps []mutate.Step
	for _, b := range nd.Mailboxes {
		if b.Vacation == nil {
			continue
		}
		a, c := m.scriptFor(old, b.Local), m.scriptFor(nd, b.Local)
		if a != c {
			steps = append(steps, m.scriptStep(nd.User, nd.Domain, b.Local, a, c))
		}
	}
	return steps
}

// putScript writes the script into the mailbox's home without following
// links (the account owns that directory); "" removes it.
func (m *Manager) putScript(user, domain, local, script string) error {
	home := m.mailboxHome(user, domain, local)
	rel, err := filepath.Rel(m.HomeBase, home)
	if err != nil || strings.HasPrefix(rel, "..") {
		return fmt.Errorf("%s is outside %s", home, m.HomeBase)
	}
	fd, err := syscall.Open(m.HomeBase, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		next, err := syscall.Openat(fd, part, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		syscall.Close(fd)
		if err != nil {
			if errors.Is(err, syscall.ENOENT) && script == "" {
				return nil
			}
			return fmt.Errorf("open %s: %w", home, err)
		}
		fd = next
	}
	defer syscall.Close(fd)
	// the compiled copy Dovecot keeps goes too: it is rebuilt from the script
	syscall.Unlinkat(fd, sieveCompile)
	if script == "" {
		if err := syscall.Unlinkat(fd, sieveFile); err != nil && !errors.Is(err, syscall.ENOENT) {
			return err
		}
		return nil
	}
	tmp := sieveFile + ".mycpanel-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	wfd, err := syscall.Openat(fd, tmp, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(wfd), tmp)
	_, werr := f.WriteString(script)
	if werr == nil && m.UID != nil && m.Own != nil {
		// as the account: Dovecot delivers (and compiles the script) as it
		uid, gid, err := m.UID(user)
		if err == nil {
			err = syscall.Fchown(wfd, uid, gid)
		}
		werr = err
	}
	if err := f.Close(); werr == nil {
		werr = err
	}
	if werr == nil {
		werr = syscall.Renameat(fd, tmp, fd, sieveFile)
	}
	if werr != nil {
		syscall.Unlinkat(fd, tmp)
	}
	return werr
}
