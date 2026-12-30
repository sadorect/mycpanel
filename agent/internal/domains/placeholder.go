package domains

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"html"
	"strings"
)

// PlaceholderMax is the size a placeholder page stays below.
const PlaceholderMax = 16 << 10

//go:embed placeholder.html
var placeholderPage string

const (
	placeholderMark = "<!-- mycpanel placeholder "
	placeholderEnd  = " -->\n"
)

// blankPage is for owners who want visitors to see nothing yet. It is still a
// page: an empty web folder would answer "403 Forbidden".
const blankPage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="robots" content="noindex"><title>{{DOMAIN}}</title></head><body></body></html>
`

// placeholder is the page a new site shows until its owner publishes
// something: the default page, or a blank one. Its last line is a checksum of the rest, so that IsPlaceholder
// can tell an untouched page from one the owner made their own.
func placeholder(domain, php string, blank bool) (name, body string) {
	name, running := "index.html", ""
	if php != "" {
		name, running = "index.php", " · PHP <?= PHP_MAJOR_VERSION . '.' . PHP_MINOR_VERSION ?>"
	}
	page := placeholderPage
	if blank {
		page = blankPage
	}
	body = strings.NewReplacer("{{DOMAIN}}", html.EscapeString(domain), "{{FILE}}", name, "{{PHP}}", running).Replace(page)
	return name, body + placeholderMark + placeholderSum([]byte(body)) + placeholderEnd
}

func placeholderSum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// IsPlaceholder says whether a file in a web folder is the page mycpanel put
// there, unchanged, and so may be replaced without asking.
func IsPlaceholder(name string, body []byte) bool {
	if (name != "index.html" && name != "index.php") || len(body) >= PlaceholderMax {
		return false
	}
	if i := bytes.LastIndex(body, []byte(placeholderMark)); i >= 0 {
		return string(body[i:]) == placeholderMark+placeholderSum(body[:i])+placeholderEnd
	}
	// the short page of versions up to 0.3.1
	return len(body) < 400 && bytes.HasPrefix(body, []byte("<!doctype html><title>")) && bytes.Contains(body, []byte("<p>Hosted by mycpanel"))
}
