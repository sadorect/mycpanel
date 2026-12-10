package dns

import (
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

// Record is one resource record. Name is relative to the zone ("@" is the
// zone itself, "www", "*.dev", "_dmarc"); host-name values (CNAME, NS, MX,
// SRV targets) are always full names, or "@" for the zone itself.
type Record struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	TTL      int    `json:"ttl,omitempty"` // 0 = the zone's default
	Value    string `json:"value"`
	Priority int    `json:"priority,omitempty"` // MX, SRV
	Weight   int    `json:"weight,omitempty"`   // SRV
	Port     int    `json:"port,omitempty"`     // SRV
	Flags    int    `json:"flags,omitempty"`    // CAA: 0 or 128
	Tag      string `json:"tag,omitempty"`      // CAA: issue, issuewild, iodef
	// Managed is set on listings for records the panel maintains (name
	// servers, mail); they are changed through their own settings.
	Managed string `json:"managed,omitempty"`
}

// Types that owners may add.
var Types = []string{"A", "AAAA", "CNAME", "MX", "TXT", "SRV", "CAA", "NS"}

const (
	MaxRecords = 500
	MinTTL     = 60
	MaxTTL     = 604800
	maxTXT     = 4000
)

var (
	nameLabelRe = regexp.MustCompile(`^(\*|_?[a-z0-9]([a-z0-9_-]{0,61}[a-z0-9])?)$`)
	idRe        = regexp.MustCompile(`^[a-f0-9]{1,16}$`)
	caaTags     = map[string]bool{"issue": true, "issuewild": true, "iodef": true}
)

// NormalizeName turns a record name into its relative form: "" and the zone
// itself become "@", a full name ending in the zone loses the zone part.
func NormalizeName(name, zone string) string {
	n := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
	switch {
	case n == "" || n == "@" || n == zone:
		return "@"
	case strings.HasSuffix(n, "."+zone):
		return strings.TrimSuffix(n, "."+zone)
	}
	return n
}

// normalizeHost turns a target into a full name without the final dot ("@"
// stays as is).
func normalizeHost(h string) string {
	h = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
	if h == "" {
		return "@"
	}
	return h
}

func validName(n, zone string) error {
	if n == "@" {
		return nil
	}
	labels := strings.Split(n, ".")
	for i, l := range labels {
		if !nameLabelRe.MatchString(l) || (l == "*" && i != 0) {
			return domains.Invalid(fmt.Sprintf("record name %q is not valid (labels of letters, digits, hyphens; a leading _ or a leading * label are allowed)", n))
		}
	}
	if len(n)+1+len(zone) > 253 {
		return domains.Invalid(fmt.Sprintf("record name %q is too long", n))
	}
	return nil
}

func validHost(h string) error {
	if h == "@" {
		return nil
	}
	if net.ParseIP(h) != nil {
		return domains.Invalid(fmt.Sprintf("%q is an IP address; this record needs a host name (use an A or AAAA record for addresses)", h))
	}
	if len(h) > 253 || !strings.Contains(h, ".") {
		return domains.Invalid(fmt.Sprintf("%q must be a full host name such as mail.example.com, or @ for the zone itself", h))
	}
	for _, l := range strings.Split(h, ".") {
		if !nameLabelRe.MatchString(l) || l == "*" {
			return domains.Invalid(fmt.Sprintf("%q is not a valid host name", h))
		}
	}
	return nil
}

func printable(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// Normalize validates one record and puts it in canonical form.
func Normalize(r Record, zone string) (Record, error) {
	r.Type = strings.ToUpper(strings.TrimSpace(r.Type))
	r.Name = NormalizeName(r.Name, zone)
	r.Managed = ""
	if err := validName(r.Name, zone); err != nil {
		return r, err
	}
	if r.TTL != 0 && (r.TTL < MinTTL || r.TTL > MaxTTL) {
		return r, domains.Invalid(fmt.Sprintf("TTL must be 0 (zone default) or %d-%d seconds", MinTTL, MaxTTL))
	}
	if r.ID != "" && !idRe.MatchString(r.ID) {
		return r, domains.Invalid("invalid record id")
	}
	port16 := func(v int, what string) error {
		if v < 0 || v > 65535 {
			return domains.Invalid(what + " must be 0-65535")
		}
		return nil
	}
	switch r.Type {
	case "A", "AAAA":
		ip := net.ParseIP(strings.TrimSpace(r.Value))
		if ip == nil || (r.Type == "A") != (ip.To4() != nil) || (r.Type == "AAAA" && strings.Contains(r.Value, ".")) {
			return r, domains.Invalid(fmt.Sprintf("%s record needs an IPv%s address, got %q", r.Type, map[string]string{"A": "4", "AAAA": "6"}[r.Type], r.Value))
		}
		r.Value = ip.String()
		r.Priority, r.Weight, r.Port, r.Flags, r.Tag = 0, 0, 0, 0, ""
	case "CNAME", "NS", "MX":
		r.Value = normalizeHost(r.Value)
		if err := validHost(r.Value); err != nil {
			return r, err
		}
		if r.Type == "CNAME" && r.Name == "@" {
			return r, domains.Invalid("a CNAME cannot be at the zone itself (@): use A/AAAA records")
		}
		if r.Type == "NS" && r.Name == "@" {
			return r, domains.Invalid("the zone's own NS records come from the server's name server settings; NS records here delegate a subdomain")
		}
		if r.Type == "MX" {
			if err := port16(r.Priority, "MX priority"); err != nil {
				return r, err
			}
		} else {
			r.Priority = 0
		}
		r.Weight, r.Port, r.Flags, r.Tag = 0, 0, 0, ""
	case "TXT":
		if r.Value == "" || len(r.Value) > maxTXT || !printable(r.Value) {
			return r, domains.Invalid(fmt.Sprintf("TXT value must be 1-%d printable characters", maxTXT))
		}
		r.Priority, r.Weight, r.Port, r.Flags, r.Tag = 0, 0, 0, 0, ""
	case "SRV":
		if l := strings.Split(r.Name, "."); len(l) < 2 || !strings.HasPrefix(l[0], "_") || !strings.HasPrefix(l[1], "_") {
			return r, domains.Invalid("an SRV record's name is _service._protocol (e.g. _sip._tcp), optionally followed by a subdomain")
		}
		for _, c := range []struct {
			v int
			n string
		}{{r.Priority, "SRV priority"}, {r.Weight, "SRV weight"}, {r.Port, "SRV port"}} {
			if err := port16(c.v, c.n); err != nil {
				return r, err
			}
		}
		if v := strings.TrimSpace(r.Value); v == "." {
			r.Value = "." // "no such service here"
		} else {
			r.Value = normalizeHost(v)
			if err := validHost(r.Value); err != nil {
				return r, err
			}
		}
		r.Flags, r.Tag = 0, ""
	case "CAA":
		r.Tag = strings.ToLower(strings.TrimSpace(r.Tag))
		if !caaTags[r.Tag] {
			return r, domains.Invalid("CAA tag must be issue, issuewild or iodef")
		}
		if r.Flags != 0 && r.Flags != 128 {
			return r, domains.Invalid("CAA flags must be 0 or 128 (critical)")
		}
		if len(r.Value) > 255 || !printable(r.Value) || strings.ContainsAny(r.Value, `"\`) {
			return r, domains.Invalid("CAA value must be up to 255 printable characters without quotes or backslashes")
		}
		r.Priority, r.Weight, r.Port = 0, 0, 0
	default:
		return r, domains.Invalid(fmt.Sprintf("record type %q is not supported (use %s)", r.Type, strings.Join(Types, ", ")))
	}
	return r, nil
}

// NormalizeAll validates a full set of custom records and the rules
// between them (CNAME exclusivity, size limit), keeping their order.
func NormalizeAll(recs []Record, zone string, managed []Record) ([]Record, error) {
	if len(recs) > MaxRecords {
		return nil, domains.Invalid(fmt.Sprintf("a zone may hold at most %d records", MaxRecords))
	}
	out := make([]Record, 0, len(recs))
	ids := map[string]bool{}
	for _, r := range recs {
		n, err := Normalize(r, zone)
		if err != nil {
			return nil, err
		}
		if n.ID != "" {
			if ids[n.ID] {
				return nil, domains.Invalid("duplicate record id " + n.ID)
			}
			ids[n.ID] = true
		}
		out = append(out, n)
	}
	byName := map[string][]Record{}
	seen := map[string]bool{}
	for _, r := range out {
		byName[r.Name] = append(byName[r.Name], r)
		key := r.Name + "\x00" + r.Type + "\x00" + rdata(r, zone)
		if seen[key] {
			return nil, domains.Invalid(fmt.Sprintf("duplicate %s record for %s", r.Type, r.Name))
		}
		seen[key] = true
	}
	for name, rs := range byName {
		cname := 0
		for _, r := range rs {
			if r.Type == "CNAME" {
				cname++
			}
		}
		if cname > 0 && len(rs) > 1 {
			return nil, domains.Invalid(fmt.Sprintf("%s has a CNAME, so it can have no other records (and only one CNAME)", name))
		}
	}
	for _, m := range managed {
		if m.Managed == "nameservers" {
			for _, r := range byName[m.Name] {
				if r.Type == "CNAME" {
					return nil, domains.Invalid(fmt.Sprintf("%s holds a name server address; it cannot be a CNAME", m.Name))
				}
			}
		}
	}
	return out, nil
}

// quoteTXT splits text into quoted strings of at most 255 bytes.
func quoteTXT(s string) string {
	var parts []string
	for len(s) > 0 {
		n := len(s)
		if n > 255 {
			n = 255
			// do not split a multi-byte character
			for n > 0 && s[n]&0xC0 == 0x80 {
				n--
			}
		}
		chunk := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s[:n])
		parts = append(parts, `"`+chunk+`"`)
		s = s[n:]
	}
	return strings.Join(parts, " ")
}

func fqdn(h, zone string) string {
	if h == "@" {
		return zone + "."
	}
	return h + "."
}

// rdata is the record's data in zone-file syntax.
func rdata(r Record, zone string) string {
	switch r.Type {
	case "CNAME", "NS":
		return fqdn(r.Value, zone)
	case "MX":
		return strconv.Itoa(r.Priority) + " " + fqdn(r.Value, zone)
	case "TXT":
		return quoteTXT(r.Value)
	case "SRV":
		t := "."
		if r.Value != "" && r.Value != "." {
			t = fqdn(r.Value, zone)
		}
		return fmt.Sprintf("%d %d %d %s", r.Priority, r.Weight, r.Port, t)
	case "CAA":
		return fmt.Sprintf("%d %s %q", r.Flags, r.Tag, r.Value)
	}
	return r.Value
}

// overridden reports whether a custom record replaces a managed one: same
// name and type (for TXT: the same v= tag), or a CNAME at that name.
func overridden(m Record, custom []Record) bool {
	for _, c := range custom {
		if c.Name != m.Name {
			continue
		}
		if c.Type == "CNAME" {
			return true
		}
		if c.Type != m.Type {
			continue
		}
		if m.Type != "TXT" || txtTag(c.Value) == txtTag(m.Value) {
			return true
		}
	}
	return false
}

func txtTag(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if i := strings.IndexAny(v, "; "); strings.HasPrefix(v, "v=") && i > 0 {
		return v[:i]
	}
	if strings.HasPrefix(v, "v=") {
		return v
	}
	return "\x00" + v // untagged TXT: only an identical value replaces it
}

// sortRecords orders records for display and zone files: by name (the zone
// first), then type.
func sortRecords(rs []Record) {
	sort.SliceStable(rs, func(i, j int) bool {
		a, b := rs[i], rs[j]
		if (a.Name == "@") != (b.Name == "@") {
			return a.Name == "@"
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Type < b.Type
	})
}
