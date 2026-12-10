package vimport

import (
	"regexp"
	"strings"
)

// Cred is a database's new name, login and password, by its old name.
type Cred struct {
	Engine, Name, Login, Password string
}

var (
	wpDefine = regexp.MustCompile(`(define\s*\(\s*['"](DB_NAME|DB_USER|DB_PASSWORD)['"]\s*,\s*)(?:'((?:\\.|[^\\'])*)'|"((?:\\.|[^\\"])*)")(\s*\))`)
	envLine  = regexp.MustCompile(`(?m)^(DB_DATABASE|DB_USERNAME|DB_PASSWORD|DB_CONNECTION)[ \t]*=[ \t]*(.*?)[ \t]*\r?$`)
)

func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

// rewriteWP points a WordPress wp-config.php at the imported database when
// its DB_NAME is one of the old databases. Passwords contain no quotes or
// backslashes, so single quotes are safe.
func rewriteWP(src string, creds map[string]Cred) (string, bool) {
	var name string
	for _, m := range wpDefine.FindAllStringSubmatch(src, -1) {
		if m[2] == "DB_NAME" {
			name = m[3] + m[4]
		}
	}
	c, ok := creds["mysql:"+name]
	if !ok {
		return src, false
	}
	out := wpDefine.ReplaceAllStringFunc(src, func(s string) string {
		m := wpDefine.FindStringSubmatch(s)
		v := map[string]string{"DB_NAME": c.Name, "DB_USER": c.Login, "DB_PASSWORD": c.Password}[m[2]]
		return m[1] + "'" + v + "'" + m[5]
	})
	return out, out != src
}

// rewriteEnv does the same for a Laravel-style .env.
func rewriteEnv(src string, creds map[string]Cred) (string, bool) {
	vals := map[string]string{}
	for _, m := range envLine.FindAllStringSubmatch(src, -1) {
		vals[m[1]] = unquote(m[2])
	}
	engine := "mysql"
	if strings.HasPrefix(vals["DB_CONNECTION"], "pgsql") {
		engine = "postgresql"
	}
	c, ok := creds[engine+":"+vals["DB_DATABASE"]]
	if !ok {
		return src, false
	}
	out := envLine.ReplaceAllStringFunc(src, func(s string) string {
		m := envLine.FindStringSubmatch(s)
		switch m[1] {
		case "DB_DATABASE":
			return "DB_DATABASE=" + c.Name
		case "DB_USERNAME":
			return "DB_USERNAME=" + c.Login
		case "DB_PASSWORD":
			return "DB_PASSWORD='" + c.Password + "'"
		}
		return s
	})
	return out, out != src
}
