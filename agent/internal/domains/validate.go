package domains

import (
	"regexp"
	"strings"
)

var (
	labelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	userRe  = regexp.MustCompile(`^[a-z][a-z0-9]{2,15}$`)
	digits  = regexp.MustCompile(`^[0-9]+$`)
	webDir  = regexp.MustCompile(`^[a-z0-9_-]{1,32}(/[a-z0-9_-]{1,32}){0,3}$`)
)

// reserved usernames are refused even if no such account exists yet.
var reserved = map[string]bool{
	"root": true, "admin": true, "administrator": true, "daemon": true, "bin": true, "sys": true, "sync": true,
	"games": true, "man": true, "lp": true, "mail": true, "news": true, "uucp": true, "proxy": true, "backup": true,
	"list": true, "irc": true, "nobody": true, "operator": true, "ftp": true, "git": true, "www": true, "wwwdata": true,
	"nginx": true, "apache": true, "httpd": true, "mysql": true, "mariadb": true, "postgres": true, "redis": true,
	"ubuntu": true, "debian": true, "mycpanel": true, "postfix": true, "dovecot": true, "bind": true, "named": true,
	"sshd": true, "systemd": true, "messagebus": true, "syslog": true, "polkitd": true,
}

// ValidateDomain enforces RFC 1123 host names, lowercase only, at least two
// labels, no numeric TLD (so no IP addresses), and no "www." prefix
// (the www alias is added automatically).
func ValidateDomain(d string) error {
	if d == "" || len(d) > 253 || d != strings.ToLower(d) || strings.TrimSpace(d) != d {
		return invalid("domain must be a lowercase host name of at most 253 characters")
	}
	labels := strings.Split(d, ".")
	if len(labels) < 2 {
		return invalid("domain must have at least two labels, e.g. example.com")
	}
	for _, l := range labels {
		if !labelRe.MatchString(l) {
			return invalid("domain label " + quote(l) + " is not valid (letters, digits and inner hyphens, 1-63 characters)")
		}
	}
	if digits.MatchString(labels[len(labels)-1]) {
		return invalid("IP addresses and numeric top-level domains are not allowed")
	}
	if labels[0] == "www" {
		return invalid("give the bare domain; the www alias is added automatically")
	}
	return nil
}

// ValidateUser enforces a conservative Linux username: lowercase letter
// first, then letters/digits, 3-16 characters, not reserved.
func ValidateUser(u string) error {
	if !userRe.MatchString(u) {
		return invalid("system user must be 3-16 lowercase letters or digits, starting with a letter")
	}
	if reserved[u] {
		return invalid("system user " + quote(u) + " is reserved")
	}
	return nil
}

func quote(s string) string {
	if len(s) > 70 {
		s = s[:70] + "…"
	}
	return `"` + s + `"`
}

// ValidateWebDir checks the optional web root inside public_html, e.g.
// "public" for Laravel. Empty means public_html itself.
func ValidateWebDir(d string) error {
	if d == "" {
		return nil
	}
	if !webDir.MatchString(d) {
		return invalid("web directory must be a relative path like \"public\" (lowercase letters, digits, _ and -; up to 4 levels)")
	}
	return nil
}
