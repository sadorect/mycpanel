// Package dns makes this server the primary name server for site domains:
// one BIND zone per domain, records edited in the panel, the zone's name
// servers and mail records maintained automatically, optional DNSSEC, and
// zone transfers to secondary servers. Every change is tested with BIND's
// own checkers before it is loaded.
package dns

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

const marker = "managed-by: mycpanel"

type Manager struct {
	ZoneDir   string   // /var/lib/bind/mycpanel: zone files; BIND writes signed copies and journals beside them
	KeyDir    string   // DNSSEC keys (BIND creates them)
	ConfFile  string   // /etc/bind/named.conf.mycpanel
	IncludeIn string   // /etc/bind/named.conf.local: gets one include line for ConfFile
	MainConf  string   // /etc/bind/named.conf, given to named-checkconf
	StateDir  string   // /var/lib/mycpanel/dns
	Service   string   // named
	CheckZone []string // named-checkzone
	CheckConf []string // named-checkconf
	Rndc      []string // rndc
	Run       execx.Runner
	// Chgrp gives BIND's group write access to a directory (signing,
	// journals); nil leaves ownership alone (sandbox).
	Chgrp func(path string) error
	// Sites lists the panel's sites: zones exist for site domains and
	// their aliases only.
	Sites func() ([]domains.Record, error)
	// Contrib returns records other features publish in a zone (mail: MX,
	// SPF, DKIM, DMARC). It must not call back into this manager.
	Contrib func(zone string) []Record
	Now     func() time.Time
	// LocalDNS is this server's BIND (host:port), asked whether challenge
	// records are served yet; "" = 127.0.0.1:53.
	LocalDNS string
	// WaitServed returns once every authoritative server answers name with
	// values; nil = ask LocalDNS and each name server (sandbox: a no-op).
	WaitServed func(ctx context.Context, zone, name string, values []string) error

	mu         sync.Mutex
	challenges map[string]map[string][]string // zone -> relative name -> ACME DNS-01 values
}

// NS is one name server of every zone. Addresses are needed only when the
// name lies inside a zone hosted here (glue records).
type NS struct {
	Host string `json:"host"`
	IPv4 string `json:"ipv4,omitempty"`
	IPv6 string `json:"ipv6,omitempty"`
}

// Settings apply to every zone.
type Settings struct {
	Nameservers []NS     `json:"nameservers"`
	IPv4        string   `json:"ipv4"` // the server's public addresses: defaults for new zones
	IPv6        string   `json:"ipv6"`
	Secondaries []string `json:"secondaries"` // addresses allowed to transfer zones; notified of changes
	Hostmaster  string   `json:"hostmaster"`  // contact address in SOA records
	TTL         int      `json:"ttl"`         // default TTL
}

// Zone is the agent's record of one zone (custom records only; managed
// records are computed when the zone is written).
type Zone struct {
	Domain    string    `json:"domain"`
	User      string    `json:"user"`
	DNSSEC    bool      `json:"dnssec"`
	WasSigned bool      `json:"was_signed,omitempty"` // once signed, turning DNSSEC off goes through BIND's "insecure" policy
	Records   []Record  `json:"records"`
	Serial    uint32    `json:"serial"`
	CreatedAt time.Time `json:"created_at"`
}

// View is a zone as the panel shows it.
type View struct {
	Zone
	Managed     []Record `json:"managed"`
	Nameservers []string `json:"nameservers"`
	DS          []string `json:"ds,omitempty"`
	DSNote      string   `json:"ds_note,omitempty"`
}

type Result struct {
	Domain string   `json:"domain,omitempty"`
	Status string   `json:"status"` // planned | created | updated | unchanged | deleted
	Steps  []string `json:"steps"`
	Config string   `json:"config,omitempty"` // the zone file (or named.conf part) that will be written
	Notes  []string `json:"notes,omitempty"`
	Zone   *View    `json:"zone,omitempty"`
}

type CreateSpec struct {
	Domain string `json:"domain"`
	DNSSEC bool   `json:"dnssec"`
	DryRun bool   `json:"dry_run"`
}

type RecordsSpec struct {
	Domain  string   `json:"domain"`
	Records []Record `json:"records"`
	DryRun  bool     `json:"dry_run"`
}

type DNSSECSpec struct {
	Domain string `json:"domain"`
	Enable bool   `json:"enable"`
	DryRun bool   `json:"dry_run"`
}

type DeleteSpec struct {
	Domain string `json:"domain"`
	DryRun bool   `json:"dry_run"`
}

type SettingsSpec struct {
	Settings Settings `json:"settings"`
	DryRun   bool     `json:"dry_run"`
}

func ctx30() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 30*time.Second)
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) zoneFile(d string) string  { return filepath.Join(m.ZoneDir, d+".zone") }
func (m *Manager) statePath(d string) string { return filepath.Join(m.StateDir, "zones", d+".json") }
func (m *Manager) settingsPath() string      { return filepath.Join(m.StateDir, "settings.json") }

// ---- state -------------------------------------------------------------

// GetSettings returns the settings (zero value when never saved).
func (m *Manager) GetSettings() (Settings, error) {
	var s Settings
	b, err := os.ReadFile(m.settingsPath())
	if errors.Is(err, os.ErrNotExist) {
		return Settings{TTL: 3600, Nameservers: []NS{}, Secondaries: []string{}}, nil
	}
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(b, &s)
	return s, err
}

func (m *Manager) load(d string) (*Zone, error) {
	b, err := os.ReadFile(m.statePath(d))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var z Zone
	if err := json.Unmarshal(b, &z); err != nil {
		return nil, err
	}
	return &z, nil
}

// Zones lists every zone (custom records included).
func (m *Manager) Zones() ([]Zone, error) {
	entries, err := os.ReadDir(filepath.Join(m.StateDir, "zones"))
	if errors.Is(err, os.ErrNotExist) {
		return []Zone{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Zone{}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		z, err := m.load(strings.TrimSuffix(name, ".json"))
		if err != nil {
			return nil, err
		}
		if z != nil {
			out = append(out, *z)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Domain < out[j].Domain })
	return out, nil
}

// Hosted reports whether a zone for domain is served here.
func (m *Manager) Hosted(domain string) bool {
	z, err := m.load(domain)
	return err == nil && z != nil
}

// ZoneOf returns the hosted zone that a name belongs to (the longest
// matching zone), or "".
func (m *Manager) ZoneOf(name string) string {
	zs, _ := m.Zones()
	best := ""
	for _, z := range zs {
		if (name == z.Domain || strings.HasSuffix(name, "."+z.Domain)) && len(z.Domain) > len(best) {
			best = z.Domain
		}
	}
	return best
}

func (m *Manager) site(domain string) (*domains.Record, error) {
	recs, err := m.Sites()
	if err != nil {
		return nil, err
	}
	for i := range recs {
		if recs[i].Domain == domain {
			return &recs[i], nil
		}
		for _, a := range recs[i].Aliases {
			if a == domain { // an alias's zone belongs to its site's account
				return &recs[i], nil
			}
		}
	}
	return nil, nil
}

// ---- validation --------------------------------------------------------

var hostmasterRe = regexp.MustCompile(`^[a-z0-9._+-]{1,64}$`)

// NormalizeSettings validates settings and returns them in canonical form.
func NormalizeSettings(s Settings) (Settings, error) {
	if len(s.Nameservers) == 0 || len(s.Nameservers) > 6 {
		return s, domains.Invalid("give 1-6 name servers (registrars usually require at least two)")
	}
	seen := map[string]bool{}
	for i, ns := range s.Nameservers {
		ns.Host = normalizeHost(ns.Host)
		if ns.Host == "@" || validHost(ns.Host) != nil {
			return s, domains.Invalid(fmt.Sprintf("name server %q must be a full host name such as ns1.example.com", ns.Host))
		}
		if seen[ns.Host] {
			return s, domains.Invalid("name server " + ns.Host + " is listed twice")
		}
		seen[ns.Host] = true
		var err error
		if ns.IPv4, err = normIP(ns.IPv4, 4, "name server "+ns.Host); err != nil {
			return s, err
		}
		if ns.IPv6, err = normIP(ns.IPv6, 6, "name server "+ns.Host); err != nil {
			return s, err
		}
		s.Nameservers[i] = ns
	}
	var err error
	if s.IPv4, err = normIP(s.IPv4, 4, "server address"); err != nil {
		return s, err
	}
	if s.IPv6, err = normIP(s.IPv6, 6, "server address"); err != nil {
		return s, err
	}
	if len(s.Secondaries) > 10 {
		return s, domains.Invalid("at most 10 secondary server addresses")
	}
	secs := []string{}
	for _, a := range s.Secondaries {
		ip := net.ParseIP(strings.TrimSpace(a))
		if ip == nil || ip.IsUnspecified() {
			return s, domains.Invalid(fmt.Sprintf("secondary server %q must be a single IP address", a))
		}
		secs = append(secs, ip.String())
	}
	s.Secondaries = secs
	s.Hostmaster = strings.ToLower(strings.TrimSpace(s.Hostmaster))
	addr, err := mail.ParseAddress(s.Hostmaster)
	at := strings.LastIndex(s.Hostmaster, "@")
	if err != nil || addr.Address != s.Hostmaster || at < 1 || !hostmasterRe.MatchString(s.Hostmaster[:at]) || validHost(s.Hostmaster[at+1:]) != nil {
		return s, domains.Invalid("hostmaster must be an e-mail address such as hostmaster@example.com")
	}
	if s.TTL == 0 {
		s.TTL = 3600
	}
	if s.TTL < 300 || s.TTL > 86400 {
		return s, domains.Invalid("default TTL must be 300-86400 seconds")
	}
	return s, nil
}

func normIP(a string, v int, what string) (string, error) {
	a = strings.TrimSpace(a)
	if a == "" {
		return "", nil
	}
	ip := net.ParseIP(a)
	if ip == nil || (v == 4) != (ip.To4() != nil) || (v == 6 && strings.Contains(a, ".")) || ip.IsUnspecified() {
		return "", domains.Invalid(fmt.Sprintf("%s: %q is not an IPv%d address", what, a, v))
	}
	return ip.String(), nil
}

// ---- rendering ---------------------------------------------------------

// rname turns hostmaster@example.com into hostmaster.example.com. (dots in
// the local part escaped).
func rname(email string) string {
	at := strings.LastIndex(email, "@")
	return strings.ReplaceAll(email[:at], ".", `\.`) + "." + email[at+1:] + "."
}

func inZone(host, zone string) (string, bool) {
	if host == zone {
		return "@", true
	}
	if strings.HasSuffix(host, "."+zone) {
		return strings.TrimSuffix(host, "."+zone), true
	}
	return "", false
}

// managed returns the records the panel maintains in a zone: NS, glue for
// name servers inside it, and records of other features (unless a custom
// record replaces them).
func (m *Manager) managed(z *Zone, s Settings) ([]Record, error) {
	var out []Record
	for _, ns := range s.Nameservers {
		out = append(out, Record{Name: "@", Type: "NS", Value: ns.Host, Managed: "nameservers"})
	}
	for _, ns := range s.Nameservers {
		name, ok := inZone(ns.Host, z.Domain)
		if !ok {
			continue
		}
		if ns.IPv4 == "" && ns.IPv6 == "" {
			return nil, domains.Invalid(fmt.Sprintf("name server %s lies inside %s, so the zone must hold its address: add its IP addresses in the DNS settings", ns.Host, z.Domain))
		}
		if ns.IPv4 != "" {
			out = append(out, Record{Name: name, Type: "A", Value: ns.IPv4, Managed: "nameservers"})
		}
		if ns.IPv6 != "" {
			out = append(out, Record{Name: name, Type: "AAAA", Value: ns.IPv6, Managed: "nameservers"})
		}
	}
	if m.Contrib != nil {
		for _, r := range m.Contrib(z.Domain) {
			if !overridden(r, z.Records) {
				out = append(out, r)
			}
		}
	}
	names := make([]string, 0, len(m.challenges[z.Domain]))
	for n := range m.challenges[z.Domain] {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		for _, v := range m.challenges[z.Domain][n] {
			out = append(out, Record{Name: n, Type: "TXT", TTL: 60, Value: v, Managed: "acme"})
		}
	}
	return out, nil
}

// render produces the zone file for z with its current serial.
func (m *Manager) render(z *Zone, s Settings) (string, error) {
	if len(s.Nameservers) == 0 {
		return "", domains.Invalid("the name servers are not set yet: an administrator sets them in the DNS settings first")
	}
	managed, err := m.managed(z, s)
	if err != nil {
		return "", err
	}
	// glue may not be shadowed by a custom CNAME (checked here because the
	// settings can change after the records were saved)
	if _, err := NormalizeAll(z.Records, z.Domain, managed); err != nil {
		return "", err
	}
	all := append(append([]Record{}, managed...), z.Records...)
	sortRecords(all)
	var b strings.Builder
	fmt.Fprintf(&b, "; %s: zone %s (do not edit: changes are overwritten)\n", marker, z.Domain)
	fmt.Fprintf(&b, "$ORIGIN %s.\n$TTL %d\n", z.Domain, s.TTL)
	fmt.Fprintf(&b, "@\t%d\tIN\tSOA\t%s. %s (\n\t\t%d ; serial\n\t\t3600 ; refresh\n\t\t900 ; retry\n\t\t1209600 ; expire\n\t\t300 ) ; negative answers\n",
		s.TTL, s.Nameservers[0].Host, rname(s.Hostmaster), z.Serial)
	for _, r := range all {
		ttl := ""
		if r.TTL > 0 {
			ttl = strconv.Itoa(r.TTL)
		}
		fmt.Fprintf(&b, "%s\t%s\tIN\t%s\t%s\n", r.Name, ttl, r.Type, rdata(r, z.Domain))
	}
	return b.String(), nil
}

func (m *Manager) renderConf(zones []Zone, s Settings) string {
	var b strings.Builder
	fmt.Fprintf(&b, "// %s (do not edit: changes are overwritten)\n// Zones this server is the primary name server for; edit them in the panel.\n", marker)
	transfer := "none;"
	if len(s.Secondaries) > 0 {
		transfer = strings.Join(s.Secondaries, "; ") + ";"
	}
	for _, z := range zones {
		fmt.Fprintf(&b, "\nzone \"%s\" {\n\ttype primary;\n\tfile \"%s\";\n\tallow-update { none; };\n\tallow-transfer { %s };\n", z.Domain, m.zoneFile(z.Domain), transfer)
		if len(s.Secondaries) > 0 {
			fmt.Fprintf(&b, "\tnotify explicit;\n\talso-notify { %s };\n", transfer)
		} else {
			b.WriteString("\tnotify no;\n")
		}
		switch {
		case z.DNSSEC:
			fmt.Fprintf(&b, "\tdnssec-policy default;\n\tinline-signing yes;\n\tkey-directory \"%s\";\n", m.KeyDir)
		case z.WasSigned:
			// signed before: BIND removes the signatures safely over time
			fmt.Fprintf(&b, "\tdnssec-policy insecure;\n\tinline-signing yes;\n\tkey-directory \"%s\";\n", m.KeyDir)
		}
		b.WriteString("};\n")
	}
	return b.String()
}

func (m *Manager) includeLine() string {
	return fmt.Sprintf("include \"%s\"; // %s", m.ConfFile, marker)
}

// nextSerial is YYYYMMDDnn, always greater than the previous serial.
func nextSerial(old uint32, now time.Time) uint32 {
	day, _ := strconv.ParseUint(now.UTC().Format("20060102")+"00", 10, 32)
	if uint32(day) > old {
		return uint32(day)
	}
	return old + 1
}

func newID() string {
	b := make([]byte, 4)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// ---- applying ----------------------------------------------------------

type change struct {
	domain string
	old    *Zone // nil: new zone
	new    *Zone // nil: remove the zone
	reload bool  // the zone file changed (reload the zone)
}

// plan turns zone changes into steps: zone files written and checked, the
// zone list rewritten and checked, state saved, BIND reloaded, files of
// removed zones moved aside.
func (m *Manager) plan(changes []change, s Settings, res *Result) ([]mutate.Step, error) {
	var steps []mutate.Step
	all, err := m.Zones()
	if err != nil {
		return nil, err
	}
	byDomain := map[string]Zone{}
	for _, z := range all {
		byDomain[z.Domain] = z
	}
	steps = append(steps, mutate.Step{
		Desc: "create " + m.ZoneDir + " (writable by BIND's group for signing and journals)",
		Do: func() error {
			for _, d := range []string{m.ZoneDir, m.KeyDir} {
				if err := os.MkdirAll(d, 0o775); err != nil {
					return err
				}
				if m.Chgrp != nil {
					if err := m.Chgrp(d); err != nil {
						return err
					}
				}
				if err := os.Chmod(d, 0o775); err != nil {
					return err
				}
			}
			return nil
		},
	})
	reloadZones := []string{}
	for _, c := range changes {
		c := c
		if c.new == nil {
			delete(byDomain, c.domain)
			continue
		}
		byDomain[c.domain] = *c.new
		if !c.reload {
			continue
		}
		text, err := m.render(c.new, s)
		if err != nil {
			return nil, err
		}
		res.Config = text
		file := m.zoneFile(c.domain)
		old, readErr := os.ReadFile(file)
		if readErr == nil && !strings.Contains(firstLine(string(old)), marker) {
			return nil, domains.Conflict(file + " exists and was not written by mycpanel; refusing to overwrite it")
		}
		steps = append(steps,
			mutate.Step{
				Desc: fmt.Sprintf("write zone %s (serial %d)", file, c.new.Serial),
				Do:   func() error { return writeAtomic(file, []byte(text), 0o644) },
				Undo: func() error {
					if readErr != nil {
						return removeIfExists(file)
					}
					return writeAtomic(file, old, 0o644)
				},
			},
			mutate.Step{Desc: "check the zone (" + m.CheckZone[0] + ")", Do: func() error { return m.checkZone(c.domain, file) }},
		)
		if c.old != nil {
			reloadZones = append(reloadZones, c.domain)
		}
	}
	zones := make([]Zone, 0, len(byDomain))
	for _, z := range byDomain {
		zones = append(zones, z)
	}
	sort.Slice(zones, func(i, j int) bool { return zones[i].Domain < zones[j].Domain })
	conf := m.renderConf(zones, s)
	oldConf, confErr := os.ReadFile(m.ConfFile)
	if confErr == nil && !strings.Contains(firstLine(string(oldConf)), marker) {
		return nil, domains.Conflict(m.ConfFile + " exists and was not written by mycpanel; refusing to overwrite it")
	}
	confChanged := string(oldConf) != conf
	if confChanged {
		if res.Config == "" {
			res.Config = conf
		}
		steps = append(steps, mutate.Step{
			Desc: "write the zone list " + m.ConfFile,
			Do:   func() error { return writeAtomic(m.ConfFile, []byte(conf), 0o644) },
			Undo: func() error {
				if confErr != nil {
					return removeIfExists(m.ConfFile)
				}
				return writeAtomic(m.ConfFile, oldConf, 0o644)
			},
		})
		inc, incErr := os.ReadFile(m.IncludeIn)
		if !strings.Contains(string(inc), m.includeLine()) {
			if incErr != nil && !errors.Is(incErr, os.ErrNotExist) {
				return nil, incErr
			}
			steps = append(steps, mutate.Step{
				Desc: "include it from " + m.IncludeIn,
				Do: func() error {
					text := string(inc)
					if text != "" && !strings.HasSuffix(text, "\n") {
						text += "\n"
					}
					return writeAtomic(m.IncludeIn, []byte(text+m.includeLine()+"\n"), 0o644)
				},
				Undo: func() error {
					if incErr != nil {
						return removeIfExists(m.IncludeIn)
					}
					return writeAtomic(m.IncludeIn, inc, 0o644)
				},
			})
		}
		steps = append(steps, mutate.Step{Desc: "check BIND's configuration (" + m.CheckConf[0] + ")", Do: m.checkConf})
	}
	for _, c := range changes {
		c := c
		path := m.statePath(c.domain)
		steps = append(steps, mutate.Step{
			Desc: "record zone " + c.domain,
			Do: func() error {
				if c.new == nil {
					return removeIfExists(path)
				}
				return m.save(c.new)
			},
			Undo: func() error {
				if c.old == nil {
					return removeIfExists(path)
				}
				return m.save(c.old)
			},
		})
	}
	if confChanged || len(reloadZones) > 0 {
		desc := "load the changes into BIND (" + strings.Join(append(map[bool][]string{true: {"rndc reconfig"}}[confChanged], prefixAll("rndc reload ", reloadZones)...), ", ") + ") if it is running"
		steps = append(steps, mutate.Step{Desc: desc, Do: func() error { return m.reload(confChanged, reloadZones, res) }})
	}
	for _, c := range changes {
		if c.new != nil {
			continue
		}
		steps = append(steps, m.moveAsideStep(c.domain))
	}
	return steps, nil
}

func prefixAll(p string, l []string) []string {
	out := make([]string, len(l))
	for i, s := range l {
		out[i] = p + s
	}
	return out
}

// moveAsideStep moves a removed zone's files (zone, BIND's signed copy and
// journals, DNSSEC keys) into the state directory, newest 5 kept per zone.
func (m *Manager) moveAsideStep(domain string) mutate.Step {
	dest := filepath.Join(m.StateDir, "removed", domain+"-"+m.now().UTC().Format("20060102-150405"))
	var moved [][2]string
	return mutate.Step{
		Desc: "move the zone's files (and DNSSEC keys) to " + dest,
		Do: func() error {
			if err := os.MkdirAll(dest, 0o700); err != nil {
				return err
			}
			var files []string
			for _, pat := range []string{filepath.Join(m.ZoneDir, domain+".zone*"), filepath.Join(m.KeyDir, "K"+domain+".+*")} {
				f, _ := filepath.Glob(pat)
				files = append(files, f...)
			}
			for _, f := range files {
				to := filepath.Join(dest, filepath.Base(f))
				if err := os.Rename(f, to); err != nil {
					return err
				}
				moved = append(moved, [2]string{f, to})
			}
			m.pruneRemoved(domain)
			return nil
		},
		Undo: func() error {
			for _, mv := range moved {
				if err := os.Rename(mv[1], mv[0]); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

func (m *Manager) pruneRemoved(domain string) {
	dirs, _ := filepath.Glob(filepath.Join(m.StateDir, "removed", domain+"-*"))
	sort.Strings(dirs)
	for len(dirs) > 5 {
		os.RemoveAll(dirs[0])
		dirs = dirs[1:]
	}
}

func (m *Manager) save(z *Zone) error {
	if err := os.MkdirAll(filepath.Dir(m.statePath(z.Domain)), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(z, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(m.statePath(z.Domain), b, 0o600)
}

func toolOutput(out []byte, err error) string {
	msg := strings.TrimSpace(string(out))
	var ee *execx.ExitError
	if errors.As(err, &ee) {
		msg = strings.TrimSpace(msg + "\n" + ee.Stderr)
	}
	if msg == "" {
		msg = err.Error()
	}
	return msg
}

func (m *Manager) checkZone(domain, file string) error {
	ctx, cancel := ctx30()
	defer cancel()
	args := append(append([]string{}, m.CheckZone[1:]...), "-k", "fail", domain, file)
	out, err := m.Run(ctx, m.CheckZone[0], args...)
	if err != nil {
		return &domains.ConfigTestError{Output: "named-checkzone: " + toolOutput(out, err)}
	}
	return nil
}

func (m *Manager) checkConf() error {
	ctx, cancel := ctx30()
	defer cancel()
	out, err := m.Run(ctx, m.CheckConf[0], append(append([]string{}, m.CheckConf[1:]...), m.MainConf)...)
	if err != nil {
		return &domains.ConfigTestError{Output: "named-checkconf: " + toolOutput(out, err)}
	}
	return nil
}

func (m *Manager) active() bool {
	ctx, cancel := ctx30()
	defer cancel()
	out, _ := m.Run(ctx, "systemctl", "is-active", "--", m.Service+".service")
	return strings.TrimSpace(string(out)) == "active"
}

func (m *Manager) rndc(args ...string) error {
	ctx, cancel := ctx30()
	defer cancel()
	out, err := m.Run(ctx, m.Rndc[0], append(append([]string{}, m.Rndc[1:]...), args...)...)
	if err != nil {
		return fmt.Errorf("rndc %s: %s", strings.Join(args, " "), toolOutput(out, err))
	}
	return nil
}

func (m *Manager) reload(reconfig bool, zones []string, res *Result) error {
	if !m.active() {
		res.Notes = append(res.Notes, m.Service+" is not running: the zones load when it starts")
		return nil
	}
	if reconfig {
		if err := m.rndc("reconfig"); err != nil {
			return err
		}
	}
	for _, z := range zones {
		if err := m.rndc("reload", z); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) finish(res *Result, steps []mutate.Step, dryRun bool, status string) (*Result, error) {
	res.Steps = mutate.Descriptions(steps)
	if dryRun {
		return res, nil
	}
	if err := mutate.Apply(steps); err != nil {
		return nil, err
	}
	res.Status = status
	if res.Domain != "" {
		if v, err := m.view(res.Domain); err == nil {
			res.Zone = v
		}
	}
	return res, nil
}

// ---- operations --------------------------------------------------------

// View returns a zone with its managed records, name servers and DS records.
func (m *Manager) View(domain string) (*View, error) {
	if err := domains.ValidateDomain(domain); err != nil {
		return nil, err
	}
	return m.view(domain)
}

func (m *Manager) view(domain string) (*View, error) {
	z, err := m.load(domain)
	if err != nil {
		return nil, err
	}
	if z == nil {
		return nil, domains.NotFound("no DNS zone for " + domain + " on this server")
	}
	s, err := m.GetSettings()
	if err != nil {
		return nil, err
	}
	v := &View{Zone: *z, Nameservers: []string{}}
	v.Managed, err = m.managed(z, s)
	if err != nil {
		v.Managed = []Record{}
	}
	if v.Records == nil {
		v.Records = []Record{}
	}
	sortRecords(v.Managed)
	for _, ns := range s.Nameservers {
		v.Nameservers = append(v.Nameservers, ns.Host)
	}
	if z.DNSSEC {
		v.DS, err = DSRecords(m.KeyDir, domain)
		switch {
		case err != nil:
			v.DSNote = "could not read the zone's keys: " + err.Error()
		case len(v.DS) == 0:
			v.DSNote = "BIND creates the signing keys when it loads the zone; the DS record appears here shortly after"
		}
	}
	return v, nil
}

// defaultRecords: the site's address for the zone and www, and for sites
// that are subdomains of it.
func (m *Manager) defaultRecords(domain string, s Settings) ([]Record, error) {
	names := []string{"@", "www"}
	sites, err := m.Sites()
	if err != nil {
		return nil, err
	}
	for _, r := range sites {
		for _, name := range append([]string{r.Domain}, r.Aliases...) {
			if label, ok := inZone(name, domain); ok && label != "@" {
				names = append(names, label, "www."+label)
			}
		}
	}
	var out []Record
	for _, n := range names {
		if s.IPv4 != "" {
			out = append(out, Record{ID: newID(), Name: n, Type: "A", Value: s.IPv4})
		}
		if s.IPv6 != "" {
			out = append(out, Record{ID: newID(), Name: n, Type: "AAAA", Value: s.IPv6})
		}
	}
	return out, nil
}

// Create starts serving a zone for a site's domain, with the site's
// address for the domain and www.
func (m *Manager) Create(spec CreateSpec) (*Result, error) {
	if err := domains.ValidateDomain(spec.Domain); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	site, err := m.site(spec.Domain)
	if err != nil {
		return nil, err
	}
	if site == nil {
		return nil, domains.NotFound(spec.Domain + " is not a site on this server")
	}
	res := &Result{Domain: spec.Domain, Status: "planned"}
	if z, err := m.load(spec.Domain); err != nil {
		return nil, err
	} else if z != nil {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	s, err := m.GetSettings()
	if err != nil {
		return nil, err
	}
	if len(s.Nameservers) == 0 {
		return nil, domains.Invalid("the name servers are not set yet: an administrator sets them in the DNS settings first")
	}
	recs, err := m.defaultRecords(spec.Domain, s)
	if err != nil {
		return nil, err
	}
	z := &Zone{Domain: spec.Domain, User: site.User, DNSSEC: spec.DNSSEC, WasSigned: spec.DNSSEC, Records: recs,
		Serial: nextSerial(0, m.now()), CreatedAt: m.now().UTC()}
	steps, err := m.plan([]change{{domain: spec.Domain, new: z, reload: true}}, s, res)
	if err != nil {
		return nil, err
	}
	if s.IPv4 == "" && s.IPv6 == "" {
		res.Notes = append(res.Notes, "the server's addresses are not set in the DNS settings, so the zone starts without A/AAAA records")
	}
	res.Notes = append(res.Notes, "at the domain's registrar, set the name servers to "+strings.Join(nsHosts(s), ", "))
	if spec.DNSSEC {
		res.Notes = append(res.Notes, "DNSSEC: once BIND has signed the zone, give the DS record shown on the zone to the registrar")
	}
	return m.finish(res, steps, spec.DryRun, "created")
}

func nsHosts(s Settings) []string {
	var out []string
	for _, ns := range s.Nameservers {
		out = append(out, ns.Host)
	}
	return out
}

// SetRecords replaces the zone's custom records; records without an id are new.
func (m *Manager) SetRecords(spec RecordsSpec) (*Result, error) {
	if err := domains.ValidateDomain(spec.Domain); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	z, err := m.load(spec.Domain)
	if err != nil {
		return nil, err
	}
	if z == nil {
		return nil, domains.NotFound("no DNS zone for " + spec.Domain + " on this server")
	}
	s, err := m.GetSettings()
	if err != nil {
		return nil, err
	}
	managed, err := m.managed(z, s)
	if err != nil {
		return nil, err
	}
	recs, err := NormalizeAll(spec.Records, spec.Domain, managed)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, r := range z.Records {
		known[r.ID] = true
	}
	for i := range recs {
		if recs[i].ID == "" {
			recs[i].ID = newID()
		} else if !known[recs[i].ID] {
			return nil, domains.Invalid("record " + recs[i].ID + " does not exist (reload the zone)")
		}
	}
	res := &Result{Domain: spec.Domain, Status: "planned"}
	if sameRecords(z.Records, recs) {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	nz := *z
	nz.Records, nz.Serial = recs, nextSerial(z.Serial, m.now())
	steps, err := m.plan([]change{{domain: z.Domain, old: z, new: &nz, reload: true}}, s, res)
	if err != nil {
		return nil, err
	}
	return m.finish(res, steps, spec.DryRun, "updated")
}

func sameRecords(a, b []Record) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}

// SetDNSSEC signs the zone (BIND's default policy: ECDSA P-256, automatic
// key rollover) or turns signing off through the "insecure" policy, which
// keeps the zone valid while resolvers still hold the old DS record.
func (m *Manager) SetDNSSEC(spec DNSSECSpec) (*Result, error) {
	if err := domains.ValidateDomain(spec.Domain); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	z, err := m.load(spec.Domain)
	if err != nil {
		return nil, err
	}
	if z == nil {
		return nil, domains.NotFound("no DNS zone for " + spec.Domain + " on this server")
	}
	res := &Result{Domain: spec.Domain, Status: "planned"}
	if z.DNSSEC == spec.Enable {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	s, err := m.GetSettings()
	if err != nil {
		return nil, err
	}
	nz := *z
	nz.DNSSEC = spec.Enable
	nz.WasSigned = z.WasSigned || spec.Enable
	steps, err := m.plan([]change{{domain: z.Domain, old: z, new: &nz}}, s, res)
	if err != nil {
		return nil, err
	}
	if spec.Enable {
		res.Notes = append(res.Notes, "once BIND has signed the zone (a few seconds), give the DS record shown on the zone to the registrar")
	} else {
		res.Notes = append(res.Notes, "remove the DS record at the registrar now; BIND keeps signing until resolvers have forgotten it, then serves the zone unsigned")
	}
	return m.finish(res, steps, spec.DryRun, "updated")
}

// Delete stops serving a zone; its files are kept in the state directory.
func (m *Manager) Delete(spec DeleteSpec) (*Result, error) {
	if err := domains.ValidateDomain(spec.Domain); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	res := &Result{Domain: spec.Domain, Status: "planned"}
	steps, err := m.removalSteps(spec.Domain, res)
	if err != nil {
		return nil, err
	}
	if steps == nil {
		return nil, domains.NotFound("no DNS zone for " + spec.Domain + " on this server")
	}
	res.Steps = mutate.Descriptions(steps)
	if spec.DryRun {
		return res, nil
	}
	if err := mutate.Apply(steps); err != nil {
		return nil, err
	}
	res.Status = "deleted"
	return res, nil
}

func (m *Manager) removalSteps(domain string, res *Result) ([]mutate.Step, error) {
	z, err := m.load(domain)
	if err != nil || z == nil {
		return nil, err
	}
	s, err := m.GetSettings()
	if err != nil {
		return nil, err
	}
	if z.DNSSEC {
		res.Notes = append(res.Notes, "the zone is signed: remove its DS record at the registrar, or resolvers will refuse the domain wherever it is served next")
	}
	return m.plan([]change{{domain: domain, old: z}}, s, res)
}

// RemovalSteps are the steps that remove a deleted site's zone (none
// without a zone); they run inside the site deletion's plan.
func (m *Manager) RemovalSteps(domain string) ([]mutate.Step, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.removalSteps(domain, &Result{})
}

// Refresh rewrites a zone after records another feature publishes changed
// (nothing happens when the zone is not hosted here or nothing changed).
func (m *Manager) Refresh(domain string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.refresh(domain)
}

func (m *Manager) refresh(domain string) error {
	z, err := m.load(domain)
	if err != nil || z == nil {
		return err
	}
	s, err := m.GetSettings()
	if err != nil {
		return err
	}
	text, err := m.render(z, s)
	if err != nil {
		return err
	}
	if cur, err := os.ReadFile(m.zoneFile(domain)); err == nil && string(cur) == text {
		return nil
	}
	nz := *z
	nz.Serial = nextSerial(z.Serial, m.now())
	steps, err := m.plan([]change{{domain: domain, old: z, new: &nz, reload: true}}, s, &Result{})
	if err != nil {
		return err
	}
	return mutate.Apply(steps)
}

// SetSettings changes the settings and rewrites every zone with them.
func (m *Manager) SetSettings(spec SettingsSpec) (*Result, error) {
	s, err := NormalizeSettings(spec.Settings)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	old, err := m.GetSettings()
	if err != nil {
		return nil, err
	}
	res := &Result{Status: "planned"}
	jo, _ := json.Marshal(old)
	jn, _ := json.Marshal(s)
	if string(jo) == string(jn) {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	zones, err := m.Zones()
	if err != nil {
		return nil, err
	}
	var changes []change
	for i := range zones {
		z := zones[i]
		nz := z
		nz.Serial = nextSerial(z.Serial, m.now())
		changes = append(changes, change{domain: z.Domain, old: &z, new: &nz, reload: true})
	}
	_, statErr := os.Stat(m.settingsPath())
	steps := []mutate.Step{{
		Desc: "save the DNS settings",
		Do:   func() error { return m.saveSettings(s) },
		Undo: func() error {
			if statErr != nil {
				return removeIfExists(m.settingsPath())
			}
			return m.saveSettings(old)
		},
	}}
	ps, err := m.plan(changes, s, res)
	if err != nil {
		return nil, err
	}
	steps = append(steps, ps...)
	if len(zones) > 0 {
		res.Notes = append(res.Notes, fmt.Sprintf("%d zone(s) are rewritten with the new settings", len(zones)))
	}
	if len(s.Nameservers) < 2 {
		res.Notes = append(res.Notes, "most registrars require at least two name servers")
	}
	res.Config = ""
	return m.finish(res, steps, spec.DryRun, "updated")
}

func (m *Manager) saveSettings(s Settings) error {
	if err := os.MkdirAll(m.StateDir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(m.settingsPath(), b, 0o600)
}

// ---- helpers -----------------------------------------------------------

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func removeIfExists(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// writeAtomic never leaves a half-written file: temp file, fsync, rename.
func writeAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".mycpanel-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
