package deploy

import (
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// Repo is a repository address the deploy may fetch from.
type Repo struct {
	URL    string // passed to git as is
	Scheme string // ssh, https, file
	Host   string
	Port   string
}

// Display is the address without any password.
func (r *Repo) Display() string {
	if r.Scheme == "https" {
		if u, err := url.Parse(r.URL); err == nil && u.User != nil {
			u.User = nil
			return u.String()
		}
	}
	return r.URL
}

var (
	hostRe   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	userRe   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	pathRe   = regexp.MustCompile(`^[A-Za-z0-9._~/+-]{1,300}$`)
	scpRe    = regexp.MustCompile(`^([A-Za-z0-9._-]{1,64})@([A-Za-z0-9.-]{1,253}):([A-Za-z0-9._~/+-]{1,300})$`)
	commitRe = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	branchRe = regexp.MustCompile(`^[A-Za-z0-9._/+-]{1,200}$`)
	sharedRe = regexp.MustCompile(`^[A-Za-z0-9._@+-]+(/[A-Za-z0-9._@+-]+)*/?$`)
)

// ParseRepo accepts git@host:owner/repo.git, ssh://[user@]host[:port]/path
// and https://host/path (public repositories, or a token in the address).
// Nothing that starts an option or another transport gets through.
func ParseRepo(raw string, allowFile bool) (*Repo, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 500 || strings.HasPrefix(raw, "-") || strings.ContainsAny(raw, " \t\r\n'\"\\`$;|&<>") {
		return nil, hInvalid("enter the repository's address, like git@github.com:you/site.git")
	}
	if m := scpRe.FindStringSubmatch(raw); m != nil {
		if !hostRe.MatchString(m[2]) || strings.Contains(m[3], "..") {
			return nil, hInvalid("the repository address %q is not valid", raw)
		}
		return &Repo{URL: raw, Scheme: "ssh", Host: m[2]}, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, hInvalid("the repository address %q is not valid", raw)
	}
	switch u.Scheme {
	case "ssh", "https":
	case "file":
		if allowFile && u.Host == "" && path.IsAbs(u.Path) {
			return &Repo{URL: raw, Scheme: "file"}, nil
		}
		fallthrough
	default:
		return nil, hInvalid("use an ssh:// or https:// address, or git@host:path (not %q)", u.Scheme)
	}
	host, port := u.Hostname(), u.Port()
	if !hostRe.MatchString(host) || u.RawQuery != "" || u.Fragment != "" || !pathRe.MatchString(u.Path) || strings.Contains(u.Path, "..") {
		return nil, hInvalid("the repository address %q is not valid", raw)
	}
	if n, err := strconv.Atoi(port); port != "" && (err != nil || n < 1 || n > 65535) {
		return nil, hInvalid("the port in %q is not valid", raw)
	}
	if u.User != nil {
		if !userRe.MatchString(u.User.Username()) {
			return nil, hInvalid("the user name in the repository address is not valid")
		}
		if _, has := u.User.Password(); has && u.Scheme == "ssh" {
			return nil, hInvalid("ssh addresses use the deploy key, not a password")
		}
	}
	return &Repo{URL: raw, Scheme: u.Scheme, Host: host, Port: port}, nil
}

func validBranch(b string) error {
	if !branchRe.MatchString(b) || strings.HasPrefix(b, "-") || strings.HasPrefix(b, "/") || strings.HasSuffix(b, "/") ||
		strings.Contains(b, "..") || strings.Contains(b, "//") || strings.HasSuffix(b, ".lock") || strings.HasSuffix(b, ".") {
		return hInvalid("the branch name %q is not valid", b)
	}
	return nil
}

// CleanShared checks the shared paths: relative, inside the release, a
// trailing / for folders. At most 30.
func CleanShared(in []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		p := strings.TrimSuffix(s, "/")
		if !sharedRe.MatchString(s) || len(s) > 200 {
			return nil, hInvalid("shared path %q: use a path inside the repository, like .env or storage/", s)
		}
		for _, part := range strings.Split(p, "/") {
			if part == "." || part == ".." || part == ".git" {
				return nil, hInvalid("shared path %q: . .. and .git are not allowed", s)
			}
		}
		if seen[p] {
			continue
		}
		for q := range seen {
			if strings.HasPrefix(p+"/", q+"/") || strings.HasPrefix(q+"/", p+"/") {
				return nil, hInvalid("shared paths %q and %q overlap", q, p)
			}
		}
		seen[p] = true
		out = append(out, s)
	}
	if len(out) > 30 {
		return nil, hInvalid("at most 30 shared paths")
	}
	return out, nil
}
