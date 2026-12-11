package dns

import (
	"fmt"
	"strconv"
	"strings"
)

// ParseZone reads a zone file in BIND's text format (as another panel
// exports it) into records of the types this panel serves, each passed
// through Normalize. SOA and the zone's own NS records are left out (they
// come from the server's settings); anything else that cannot be served
// here is listed in skipped. Names and targets end up as Normalize keeps
// them: relative names, full target names.
func ParseZone(text, zone string) (recs []Record, skipped []string, err error) {
	zone = strings.TrimSuffix(strings.ToLower(zone), ".")
	origin, owner := zone, zone
	lines, err := zoneLines(text)
	if err != nil {
		return nil, nil, err
	}
	abs := func(n string) string {
		n = strings.ToLower(n)
		switch {
		case n == "@":
			return origin
		case strings.HasSuffix(n, "."):
			return strings.TrimSuffix(n, ".")
		}
		return n + "." + origin
	}
	for _, l := range lines {
		f := l.fields
		if len(f) == 0 {
			continue
		}
		switch strings.ToUpper(f[0]) {
		case "$ORIGIN":
			if len(f) > 1 {
				origin = abs(f[1])
			}
			continue
		case "$TTL":
			continue
		case "$INCLUDE", "$GENERATE":
			skipped = append(skipped, l.text+" (directive not supported)")
			continue
		}
		if !l.indented {
			owner = abs(f[0])
			f = f[1:]
		}
		rttl := 0 // stated on the record only: the old zone's default is not ours
		// optional TTL and class, in either order
		for i := 0; i < 2 && len(f) > 0; i++ {
			if t, ok := parseTTL(f[0]); ok {
				rttl, f = t, f[1:]
			} else if u := strings.ToUpper(f[0]); u == "IN" || u == "CH" || u == "HS" {
				f = f[1:]
			}
		}
		if len(f) == 0 {
			continue
		}
		typ, data := strings.ToUpper(f[0]), f[1:]
		name := NormalizeName(owner, zone)
		if owner != zone && !strings.HasSuffix(owner, "."+zone) {
			skipped = append(skipped, l.text+" (outside the zone)")
			continue
		}
		if typ == "SOA" || typ == "NS" && name == "@" {
			continue
		}
		r := Record{Name: name, Type: typ, TTL: rttl}
		host := func(s string) string {
			if s == "." {
				return "."
			}
			return abs(s)
		}
		num := func(s string) int { n, _ := strconv.Atoi(s); return n }
		bad := false
		switch typ {
		case "A", "AAAA":
			bad = len(data) != 1
			if !bad {
				r.Value = data[0]
			}
		case "CNAME", "NS":
			bad = len(data) != 1
			if !bad {
				r.Value = host(data[0])
			}
		case "MX":
			bad = len(data) != 2
			if !bad {
				r.Priority, r.Value = num(data[0]), host(data[1])
			}
		case "SRV":
			bad = len(data) != 4
			if !bad {
				r.Priority, r.Weight, r.Port, r.Value = num(data[0]), num(data[1]), num(data[2]), host(data[3])
			}
		case "TXT", "SPF":
			r.Type = "TXT"
			r.Value = strings.Join(data, "")
			bad = len(data) == 0
		case "CAA":
			bad = len(data) != 3
			if !bad {
				r.Flags, r.Tag, r.Value = num(data[0]), data[1], data[2]
			}
		default:
			skipped = append(skipped, l.text+" (type "+typ+" is not supported here)")
			continue
		}
		if bad {
			skipped = append(skipped, l.text+" (cannot read it)")
			continue
		}
		if r.TTL != 0 && (r.TTL < MinTTL || r.TTL > MaxTTL) {
			r.TTL = 0
		}
		n, err := Normalize(r, zone)
		if err != nil {
			skipped = append(skipped, l.text+" ("+err.Error()+")")
			continue
		}
		recs = append(recs, n)
	}
	return recs, skipped, nil
}

type zoneLine struct {
	fields   []string // quoted strings unquoted
	indented bool     // no owner: the previous one applies
	text     string
}

// zoneLines splits zone text into logical lines (parentheses join lines,
// ";" starts a comment outside quotes).
func zoneLines(text string) ([]zoneLine, error) {
	var out []zoneLine
	var cur zoneLine
	var b strings.Builder
	depth, inQuote, started, tok := 0, false, false, false
	flush := func() {
		if tok {
			cur.fields = append(cur.fields, b.String())
		}
		b.Reset()
		tok = false
	}
	if len(text) > 4<<20 {
		return nil, fmt.Errorf("the zone file is larger than 4 MiB")
	}
	for i := 0; i < len(text); i++ {
		c := text[i]
		if !started {
			cur = zoneLine{indented: c == ' ' || c == '\t'}
			started = true
		}
		switch {
		case inQuote && c == '\\' && i+1 < len(text):
			i++
			b.WriteByte(text[i])
			cur.text += string(c) + string(text[i])
			continue
		case c == '"':
			inQuote, tok = !inQuote, true
		case inQuote:
			b.WriteByte(c)
		case c == ';':
			for i < len(text) && text[i] != '\n' {
				i++
			}
			i--
			continue
		case c == '(':
			flush()
			depth++
		case c == ')':
			flush()
			if depth > 0 {
				depth--
			}
		case c == '\n':
			flush()
			if depth == 0 {
				cur.text = strings.TrimSpace(cur.text)
				if len(cur.fields) > 0 {
					out = append(out, cur)
				}
				started = false
			}
			continue
		case c == ' ' || c == '\t' || c == '\r':
			flush()
		default:
			b.WriteByte(c)
			tok = true
		}
		cur.text += string(c)
	}
	flush()
	if started && len(cur.fields) > 0 {
		cur.text = strings.TrimSpace(cur.text)
		out = append(out, cur)
	}
	return out, nil
}

func parseTTL(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	total, n, digits := 0, 0, false
	for _, c := range strings.ToLower(s) {
		switch {
		case c >= '0' && c <= '9':
			n, digits = n*10+int(c-'0'), true
		case digits && strings.ContainsRune("smhdw", c):
			total += n * map[rune]int{'s': 1, 'm': 60, 'h': 3600, 'd': 86400, 'w': 604800}[c]
			n, digits = 0, false
		default:
			return 0, false
		}
		if total+n > 1<<30 {
			return 0, false
		}
	}
	return total + n, true
}
