package backup

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"strconv"
)

// HostPair replaces the host From with To in addresses (copying a site to
// its staging copy and back).
type HostPair struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// hostOK: a lower-case DNS name (what the panel accepts for sites).
func hostOK(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, label := range bytes.Split([]byte(h), []byte(".")) {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// addressPrefixes: a host is replaced only where it starts an address
// (https://HOST, //HOST in markup, JSON's https:\/\/HOST, URL-encoded),
// never in e-mail addresses or text that merely mentions it.
var addressPrefixes = [][]byte{[]byte("//"), []byte(`\/\/`), []byte("%2F%2F"), []byte("%2f%2f")}

func hostByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_'
}

// replaceHosts rewrites every address of each pair's host in b, in order.
func replaceHosts(b []byte, hosts []HostPair) []byte {
	for _, h := range hosts {
		for _, p := range addressPrefixes {
			needle := append(append([]byte{}, p...), h.From...)
			if !bytes.Contains(b, needle) {
				continue
			}
			var out []byte
			rest := b
			for {
				i := bytes.Index(rest, needle)
				if i < 0 {
					break
				}
				end := i + len(needle)
				if end < len(rest) && hostByte(rest[end]) {
					// example.com.evil.test or example.community: another host
					out = append(out, rest[:end]...)
					rest = rest[end:]
					continue
				}
				out = append(append(append(out, rest[:i]...), p...), h.To...)
				rest = rest[end:]
			}
			b = append(out, rest...)
		}
	}
	return b
}

// rewriteValue replaces hosts in a column value. PHP serialized data
// (WordPress options, widgets, meta) keeps its string lengths right, also
// for serialized strings inside serialized strings.
func rewriteValue(v []byte, hosts []HostPair, depth int) []byte {
	if depth < 8 && len(v) >= 4 && (v[0] == 'a' || v[0] == 'O' || v[0] == 's') && v[1] == ':' {
		p := &phpSer{in: v, hosts: hosts, depth: depth}
		if p.value() && p.pos == len(v) {
			return p.out
		}
	}
	return replaceHosts(v, hosts)
}

// phpSer rewrites PHP's serialize() format; value reports whether one
// value parsed (else the input was not serialized data).
type phpSer struct {
	in, out []byte
	pos     int
	hosts   []HostPair
	depth   int
}

func (p *phpSer) peek() byte {
	if p.pos < len(p.in) {
		return p.in[p.pos]
	}
	return 0
}

func (p *phpSer) expect(s string) bool {
	if !bytes.HasPrefix(p.in[p.pos:], []byte(s)) {
		return false
	}
	p.pos += len(s)
	return true
}

// until reads up to (not including) the byte c and skips c.
func (p *phpSer) until(c byte) ([]byte, bool) {
	i := bytes.IndexByte(p.in[p.pos:], c)
	if i < 0 {
		return nil, false
	}
	s := p.in[p.pos : p.pos+i]
	p.pos += i + 1
	return s, true
}

func (p *phpSer) number(c byte) (int, bool) {
	s, ok := p.until(c)
	if !ok || len(s) == 0 || len(s) > 10 {
		return 0, false
	}
	n, err := strconv.Atoi(string(s))
	return n, err == nil && n >= 0
}

// copyFrom appends the input from start to the current position.
func (p *phpSer) copyFrom(start int) { p.out = append(p.out, p.in[start:p.pos]...) }

func (p *phpSer) value() bool {
	start := p.pos
	if p.pos+1 >= len(p.in) {
		return false
	}
	t := p.in[p.pos]
	if t == 'N' {
		if !p.expect("N;") {
			return false
		}
		p.copyFrom(start)
		return true
	}
	if p.in[p.pos+1] != ':' {
		return false
	}
	p.pos += 2
	switch t {
	case 'b', 'i', 'd', 'r', 'R':
		if _, ok := p.until(';'); !ok {
			return false
		}
		p.copyFrom(start)
		return true
	case 's':
		n, ok := p.number(':')
		if !ok || !p.expect(`"`) || p.pos+n+2 > len(p.in) {
			return false
		}
		s := p.in[p.pos : p.pos+n]
		p.pos += n
		if !p.expect(`";`) {
			return false
		}
		s = rewriteValue(s, p.hosts, p.depth+1)
		p.out = append(p.out, fmt.Sprintf(`s:%d:"`, len(s))...)
		p.out = append(append(p.out, s...), `";`...)
		return true
	case 'E':
		n, ok := p.number(':')
		if !ok || !p.expect(`"`) || p.pos+n+2 > len(p.in) {
			return false
		}
		p.pos += n
		if !p.expect(`";`) {
			return false
		}
		p.copyFrom(start)
		return true
	case 'a':
		n, ok := p.number(':')
		if !ok || !p.expect("{") {
			return false
		}
		p.copyFrom(start)
		return p.members(2 * n)
	case 'O':
		n, ok := p.number(':')
		if !ok || !p.expect(`"`) || p.pos+n > len(p.in) {
			return false
		}
		p.pos += n
		if !p.expect(`":`) {
			return false
		}
		count, ok := p.number(':')
		if !ok || !p.expect("{") {
			return false
		}
		p.copyFrom(start)
		return p.members(2 * count)
	case 'C':
		// custom serialization: opaque bytes, copied as they are
		n, ok := p.number(':')
		if !ok || !p.expect(`"`) || p.pos+n > len(p.in) {
			return false
		}
		p.pos += n
		if !p.expect(`":`) {
			return false
		}
		size, ok := p.number(':')
		if !ok || !p.expect("{") || p.pos+size+1 > len(p.in) {
			return false
		}
		p.pos += size
		if !p.expect("}") {
			return false
		}
		p.copyFrom(start)
		return true
	}
	return false
}

func (p *phpSer) members(n int) bool {
	for i := 0; i < n; i++ {
		if !p.value() {
			return false
		}
	}
	if p.peek() != '}' {
		return false
	}
	p.pos++
	p.out = append(p.out, '}')
	return true
}

// ---- SQL dumps ----

// mysqlUnescape turns the inside of a single-quoted literal into its value.
func mysqlUnescape(raw []byte) []byte {
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c == '\'' && i+1 < len(raw) && raw[i+1] == '\'' {
			out = append(out, '\'')
			i++
			continue
		}
		if c != '\\' || i+1 == len(raw) {
			out = append(out, c)
			continue
		}
		i++
		switch e := raw[i]; e {
		case '0':
			out = append(out, 0)
		case 'b':
			out = append(out, 8)
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'Z':
			out = append(out, 26)
		case '%', '_':
			out = append(out, '\\', e) // MySQL keeps the backslash for these
		default:
			out = append(out, e)
		}
	}
	return out
}

// mysqlEscape is mysql_real_escape_string, as mysqldump writes literals.
func mysqlEscape(v []byte) []byte {
	out := make([]byte, 0, len(v)+16)
	for _, c := range v {
		switch c {
		case 0:
			out = append(out, '\\', '0')
		case '\n':
			out = append(out, '\\', 'n')
		case '\r':
			out = append(out, '\\', 'r')
		case '\\':
			out = append(out, '\\', '\\')
		case '\'':
			out = append(out, '\\', '\'')
		case '"':
			out = append(out, '\\', '"')
		case 26:
			out = append(out, '\\', 'Z')
		default:
			out = append(out, c)
		}
	}
	return out
}

// RewriteMySQLDump copies a mysqldump file from r to w, replacing the
// hosts in every string literal (serialized PHP kept valid) and renaming
// databases and logins where the dump names them (`db`.`table`, USE `db`,
// DEFINER=`login`@...). Table and column names are never renamed.
// Returns how many literals changed.
func RewriteMySQLDump(r io.Reader, w io.Writer, hosts []HostPair, names map[string]string) (int, error) {
	br := bufio.NewReaderSize(r, 1<<20)
	bw := bufio.NewWriterSize(w, 1<<20)
	changed := 0
	var recent []byte // the last bytes written outside literals
	remember := func(b ...byte) {
		recent = append(recent, b...)
		if len(recent) > 64 {
			recent = append(recent[:0], recent[len(recent)-16:]...)
		}
	}
	lineStart := true
	var lit []byte
	for {
		c, err := br.ReadByte()
		if err == io.EOF {
			break
		}
		if err != nil {
			return changed, err
		}
		switch {
		case lineStart && c == '-':
			// "-- comment" lines are copied as they are
			if next, _ := br.Peek(2); len(next) == 2 && next[0] == '-' && (next[1] == ' ' || next[1] == '\n') {
				line, err := br.ReadBytes('\n')
				bw.WriteByte(c)
				bw.Write(line)
				if err == io.EOF {
					return changed, bw.Flush()
				}
				if err != nil {
					return changed, err
				}
				lineStart = true
				continue
			}
			bw.WriteByte(c)
			remember(c)
		case c == '\'':
			lit = lit[:0]
			for {
				b, err := br.ReadByte()
				if err != nil {
					return changed, fmt.Errorf("the dump ends inside a string")
				}
				if b == '\\' {
					e, err := br.ReadByte()
					if err != nil {
						return changed, fmt.Errorf("the dump ends inside a string")
					}
					lit = append(lit, b, e)
					continue
				}
				if b == '\'' {
					if next, _ := br.Peek(1); len(next) == 1 && next[0] == '\'' {
						br.ReadByte()
						lit = append(lit, '\'', '\'')
						continue
					}
					break
				}
				lit = append(lit, b)
			}
			out := lit
			if len(hosts) > 0 && containsAnyHost(lit, hosts) {
				v := mysqlUnescape(lit)
				if nv := rewriteValue(v, hosts, 0); !bytes.Equal(nv, v) {
					out = mysqlEscape(nv)
					changed++
				}
			}
			bw.WriteByte('\'')
			bw.Write(out)
			bw.WriteByte('\'')
			remember('\'')
		case c == '`':
			var id []byte
			for {
				b, err := br.ReadByte()
				if err != nil {
					return changed, fmt.Errorf("the dump ends inside a name")
				}
				if b == '`' {
					if next, _ := br.Peek(1); len(next) == 1 && next[0] == '`' {
						br.ReadByte()
						id = append(id, '`', '`')
						continue
					}
					break
				}
				id = append(id, b)
			}
			if to, ok := names[string(id)]; ok {
				next, _ := br.Peek(1)
				if (len(next) == 1 && next[0] == '.') || bytes.HasSuffix(recent, []byte("DEFINER=")) || bytes.HasSuffix(bytes.ToUpper(recent), []byte("USE ")) {
					id = []byte(to)
				}
			}
			bw.WriteByte('`')
			bw.Write(id)
			bw.WriteByte('`')
			remember('`')
		default:
			bw.WriteByte(c)
			remember(c)
		}
		lineStart = c == '\n'
	}
	return changed, bw.Flush()
}

func containsAnyHost(b []byte, hosts []HostPair) bool {
	for _, h := range hosts {
		if bytes.Contains(b, []byte(h.From)) {
			return true
		}
	}
	return false
}
