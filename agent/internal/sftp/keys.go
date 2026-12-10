package sftp

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"unicode"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

// Key is a validated OpenSSH public key.
type Key struct {
	Type        string `json:"type"`
	Bits        int    `json:"bits,omitempty"`
	Fingerprint string `json:"fingerprint"` // SHA256:..., as ssh-keygen -l shows
	Comment     string `json:"comment,omitempty"`
	line        string
}

const maxKeys = 20

var allowedTypes = map[string]bool{
	"ssh-ed25519": true, "sk-ssh-ed25519@openssh.com": true,
	"ecdsa-sha2-nistp256": true, "ecdsa-sha2-nistp384": true, "ecdsa-sha2-nistp521": true,
	"sk-ecdsa-sha2-nistp256@openssh.com": true, "ssh-rsa": true,
}

// ParseKey accepts "type base64 [comment]" only: no authorized_keys options
// (command=, from=, ...), which would let a pasted line change what the key
// may do. DSA and RSA under 2048 bits are refused.
func ParseKey(line string) (Key, error) {
	line = strings.TrimSpace(line)
	if strings.ContainsAny(line, "\r\n\x00") || len(line) > 16384 {
		return Key{}, domains.Invalid("a key must be a single line")
	}
	f := strings.Fields(line)
	if len(f) < 2 {
		return Key{}, domains.Invalid("not an OpenSSH public key (expected: type base64 [comment])")
	}
	typ := f[0]
	if strings.ContainsAny(typ, "=,\"") {
		return Key{}, domains.Invalid("paste the public key only: authorized_keys options such as command= or from= are not allowed")
	}
	if !allowedTypes[typ] {
		if typ == "ssh-dss" {
			return Key{}, domains.Invalid("DSA keys are insecure and not accepted; use ssh-keygen -t ed25519")
		}
		return Key{}, domains.Invalid(fmt.Sprintf("unsupported key type %q (options such as command= are not allowed)", truncate(typ, 40)))
	}
	blob, err := base64.StdEncoding.DecodeString(f[1])
	if err != nil {
		return Key{}, domains.Invalid("the key data is not valid base64")
	}
	r := reader{b: blob}
	inner, err := r.str()
	if err != nil || string(inner) != typ {
		return Key{}, domains.Invalid("the key data does not match its type")
	}
	k := Key{Type: typ}
	if typ == "ssh-rsa" {
		if _, err := r.str(); err != nil { // e
			return Key{}, domains.Invalid("malformed RSA key")
		}
		n, err := r.str()
		if err != nil {
			return Key{}, domains.Invalid("malformed RSA key")
		}
		k.Bits = new(big.Int).SetBytes(n).BitLen()
		if k.Bits < 2048 {
			return Key{}, domains.Invalid(fmt.Sprintf("RSA keys need at least 2048 bits (this one has %d)", k.Bits))
		}
	}
	sum := sha256.Sum256(blob)
	k.Fingerprint = "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
	comment := strings.Join(f[2:], " ")
	comment = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, comment)
	k.Comment = truncate(comment, 100)
	k.line = typ + " " + f[1]
	if k.Comment != "" {
		k.line += " " + k.Comment
	}
	return k, nil
}

// ParseKeys validates a full key list and drops exact duplicates.
func ParseKeys(lines []string) ([]Key, error) {
	var out []Key
	seen := map[string]bool{}
	for i, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		k, err := ParseKey(l)
		if err != nil {
			return nil, domains.Invalid(fmt.Sprintf("key %d: %v", i+1, err))
		}
		if !seen[k.Fingerprint] {
			seen[k.Fingerprint] = true
			out = append(out, k)
		}
	}
	if len(out) > maxKeys {
		return nil, domains.Invalid(fmt.Sprintf("at most %d keys per account", maxKeys))
	}
	return out, nil
}

type reader struct{ b []byte }

func (r *reader) str() ([]byte, error) {
	if len(r.b) < 4 {
		return nil, errors.New("short")
	}
	n := binary.BigEndian.Uint32(r.b)
	if uint32(len(r.b)-4) < n {
		return nil, errors.New("short")
	}
	s := r.b[4 : 4+n]
	r.b = r.b[4+n:]
	return s, nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
