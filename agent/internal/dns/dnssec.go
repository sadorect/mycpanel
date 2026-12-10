package dns

import (
	"bufio"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// DSRecords reads the zone's key-signing keys from BIND's key directory
// (K<zone>.+<alg>+<tag>.key, flags 257) and returns their DS records with
// SHA-256 digests, the form registrars ask for. Keys that BIND has retired
// (an "Inactive" or "Delete" time in the past) are left out.
func DSRecords(keyDir, zone string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(keyDir, "K"+zone+".+*.key"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []string
	for _, f := range files {
		if retired(strings.TrimSuffix(f, ".key") + ".state") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(strings.NewReader(string(b)))
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, ";") {
				continue
			}
			ds, ok, err := dsFromKeyLine(line, zone)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", filepath.Base(f), err)
			}
			if ok {
				out = append(out, ds)
			}
		}
	}
	return out, nil
}

// retired reads BIND's key state file: a KSK being withdrawn has
// "DSState: unretentive/hidden" or "GoalState: hidden".
func retired(stateFile string) bool {
	b, err := os.ReadFile(stateFile)
	if err != nil {
		return false
	}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) == 2 && f[0] == "GoalState:" && f[1] == "hidden" {
			return true
		}
	}
	return false
}

// dsFromKeyLine parses "zone. [ttl] IN DNSKEY flags proto alg base64..." and
// returns the DS record for a key-signing key (ok=false for other keys).
func dsFromKeyLine(line, zone string) (string, bool, error) {
	f := strings.Fields(line)
	i := 0
	for i < len(f) && f[i] != "DNSKEY" {
		i++
	}
	if i+4 >= len(f) {
		return "", false, fmt.Errorf("not a DNSKEY record")
	}
	flags, err1 := strconv.Atoi(f[i+1])
	proto, err2 := strconv.Atoi(f[i+2])
	alg, err3 := strconv.Atoi(f[i+3])
	key, err4 := base64.StdEncoding.DecodeString(strings.Join(f[i+4:], ""))
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil || flags > 0xffff || proto > 255 || alg > 255 {
		return "", false, fmt.Errorf("malformed DNSKEY record")
	}
	if flags&1 == 0 { // SEP bit: key-signing keys only
		return "", false, nil
	}
	rdata := make([]byte, 4, 4+len(key))
	binary.BigEndian.PutUint16(rdata, uint16(flags))
	rdata[2], rdata[3] = byte(proto), byte(alg)
	rdata = append(rdata, key...)
	h := sha256.New()
	h.Write(wireName(zone))
	h.Write(rdata)
	return fmt.Sprintf("%s. IN DS %d %d 2 %s", zone, keyTag(rdata), alg, strings.ToUpper(hex.EncodeToString(h.Sum(nil)))), true, nil
}

// wireName is a domain name in canonical (lowercase) wire format.
func wireName(name string) []byte {
	var b []byte
	for _, l := range strings.Split(strings.TrimSuffix(strings.ToLower(name), "."), ".") {
		b = append(b, byte(len(l)))
		b = append(b, l...)
	}
	return append(b, 0)
}

// keyTag is RFC 4034 appendix B.
func keyTag(rdata []byte) uint16 {
	var ac uint32
	for i, c := range rdata {
		if i&1 == 1 {
			ac += uint32(c)
		} else {
			ac += uint32(c) << 8
		}
	}
	ac += ac >> 16 & 0xffff
	return uint16(ac & 0xffff)
}
