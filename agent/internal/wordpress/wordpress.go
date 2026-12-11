// Package wordpress installs WordPress into a site's empty web folder.
//
// The release comes from wordpress.org (its version API, then the archive,
// checked against the SHA-1 published next to it, over HTTPS) and is kept
// in the agent's state for the next install. Everything in the site is
// done as the site's account: the archive is written, extracted and moved
// by the file manager's helper, and WordPress's own installer runs in the
// PHP command line as the account. Running the installer here, with a
// random password, means nobody can reach install.php first and take the
// site over.
package wordpress

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/files"
)

// DefaultAPI is wordpress.org's version API.
const DefaultAPI = "https://api.wordpress.org/core/version-check/1.7/"

// Files is the file manager: it acts as the account.
type Files interface {
	List(ctx context.Context, user, p string) (*files.Listing, error)
	Read(ctx context.Context, user, p string, max int64, before func(*files.Entry) io.Writer) error
	Write(ctx context.Context, user string, req files.Request, r io.Reader) (*files.OpResult, error)
	Do(ctx context.Context, spec files.OpSpec) (*files.OpResult, error)
}

// Sites finds a site's paths.
type Sites interface {
	Paths(domain string) (*domains.SitePaths, error)
}

type Installer struct {
	Sites Sites
	Files Files
	// StateDir keeps downloaded releases.
	StateDir string
	API      string
	HTTP     *http.Client
	// Hosts the API and the archive may come from (default wordpress.org).
	Hosts []string
	// AsUser turns argv into one that runs as user (systemd-run in production).
	AsUser func(user, home string, argv []string) []string
	// PHP finds the command-line PHP of a version ("8.4" -> /usr/bin/php8.4).
	PHP func(version string) (string, error)
	mu  sync.Mutex
}

// Spec is one install. DB is a database the panel created for it.
type Spec struct {
	Domain string `json:"domain"`
	Title  string `json:"title"`
	Admin  string `json:"admin"`
	Email  string `json:"email"`
	DB     DB     `json:"db"`
}

type DB struct {
	Name     string `json:"name"`
	User     string `json:"user"`
	Password string `json:"password"`
	Host     string `json:"host"`
}

type Result struct {
	Domain   string `json:"domain"`
	Version  string `json:"version"`
	URL      string `json:"url"`
	AdminURL string `json:"admin_url"`
	Admin    string `json:"admin"`
	// Password of the admin account: shown once, never stored.
	Password string `json:"password"`
}

var (
	adminRe = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,60}$`)
	emailRe = regexp.MustCompile(`^[^\s@<>"'\\]{1,64}@[A-Za-z0-9.-]{1,190}\.[A-Za-z]{2,63}$`)
	dbRe    = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	hostRe  = regexp.MustCompile(`^[A-Za-z0-9.:_/-]{1,200}$`)
)

func (s *Spec) validate() error {
	s.Title = strings.TrimSpace(s.Title)
	switch {
	case s.Title == "" || len(s.Title) > 100 || strings.ContainsFunc(s.Title, func(r rune) bool { return r < 0x20 || r == 0x7f }):
		return domains.Invalid("the site title must be 1-100 characters on one line")
	case !adminRe.MatchString(s.Admin):
		return domains.Invalid("the admin user name may use letters, digits, . _ @ and - (at most 60)")
	case !emailRe.MatchString(s.Email):
		return domains.Invalid("enter a valid e-mail address for the admin")
	case !dbRe.MatchString(s.DB.Name) || !dbRe.MatchString(s.DB.User):
		return domains.Invalid("database name and user must be lowercase letters, digits and _")
	case s.DB.Password == "" || len(s.DB.Password) > 200 || strings.ContainsAny(s.DB.Password, "\r\n\x00"):
		return domains.Invalid("the database password is missing or not on one line")
	}
	if s.DB.Host == "" {
		s.DB.Host = "localhost"
	}
	if !hostRe.MatchString(s.DB.Host) {
		return domains.Invalid("the database host is not valid")
	}
	return nil
}

// Release is a WordPress version and where to get it.
type Release struct {
	Version string `json:"version"`
	URL     string `json:"url"`
}

func (i *Installer) client() *http.Client {
	if i.HTTP != nil {
		return i.HTTP
	}
	return &http.Client{Timeout: 10 * time.Minute}
}

func (i *Installer) allowed(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" {
		return fmt.Errorf("refusing to download from %q: not https", raw)
	}
	hosts := i.Hosts
	if len(hosts) == 0 {
		hosts = []string{"wordpress.org"}
	}
	h := u.Hostname()
	for _, a := range hosts {
		if h == a || strings.HasSuffix(h, "."+a) {
			return nil
		}
	}
	return fmt.Errorf("refusing to download from %s: not %s", h, strings.Join(hosts, ", "))
}

func (i *Installer) get(ctx context.Context, raw string, max int64) ([]byte, error) {
	if err := i.allowed(raw); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	resp, err := i.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("downloading %s: %w", raw, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("downloading %s: %s", raw, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, fmt.Errorf("downloading %s: %w", raw, err)
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s is larger than expected", raw)
	}
	return b, nil
}

var versionRe = regexp.MustCompile(`^\d+\.\d+(\.\d+)?$`)

// Latest asks wordpress.org for the current release.
func (i *Installer) Latest(ctx context.Context) (*Release, error) {
	api := i.API
	if api == "" {
		api = DefaultAPI
	}
	b, err := i.get(ctx, api, 1<<20)
	if err != nil {
		return nil, err
	}
	var v struct {
		Offers []struct {
			Response string `json:"response"`
			Version  string `json:"version"`
			Download string `json:"download"`
		} `json:"offers"`
	}
	if err := json.Unmarshal(b, &v); err != nil || len(v.Offers) == 0 {
		return nil, errors.New("wordpress.org answered without a release")
	}
	o := v.Offers[0]
	if !versionRe.MatchString(o.Version) || !strings.HasSuffix(o.Download, ".zip") {
		return nil, fmt.Errorf("wordpress.org offered an unexpected release %q (%s)", o.Version, o.Download)
	}
	return &Release{Version: o.Version, URL: o.Download}, i.allowed(o.Download)
}

// fetch returns the path of the release's verified archive, downloading
// it once.
func (i *Installer) fetch(ctx context.Context, rel *Release) (string, error) {
	dir := filepath.Join(i.StateDir, "wordpress")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	file := filepath.Join(dir, "wordpress-"+rel.Version+".zip")
	if _, err := os.Stat(file); err == nil {
		return file, nil
	}
	sum, err := i.get(ctx, rel.URL+".sha1", 1024)
	if err != nil {
		return "", err
	}
	want := strings.ToLower(strings.TrimSpace(strings.Fields(string(sum) + " x")[0]))
	if len(want) != 40 {
		return "", errors.New("wordpress.org published no usable SHA-1 for " + rel.URL)
	}
	zip, err := i.get(ctx, rel.URL, 200<<20)
	if err != nil {
		return "", err
	}
	got := sha1.Sum(zip)
	if hex.EncodeToString(got[:]) != want {
		return "", fmt.Errorf("the WordPress %s archive does not match its published checksum: refusing it", rel.Version)
	}
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, zip, 0o600); err != nil {
		return "", err
	}
	// keep only this release
	old, _ := filepath.Glob(filepath.Join(dir, "wordpress-*.zip"))
	if err := os.Rename(tmp, file); err != nil {
		return "", err
	}
	for _, o := range old {
		if o != file {
			os.Remove(o)
		}
	}
	return file, nil
}

func isPlaceholder(name string, body []byte) bool {
	return (name == "index.html" || name == "index.php") && len(body) < 2048 && bytes.Contains(body, []byte("Hosted by mycpanel"))
}

// Install puts WordPress into the site and runs its installer.
func (i *Installer) Install(ctx context.Context, spec Spec) (*Result, error) {
	if err := spec.validate(); err != nil {
		return nil, err
	}
	sp, err := i.Sites.Paths(spec.Domain)
	if err != nil {
		return nil, err
	}
	rec := sp.Record
	if rec.PHP == "" {
		return nil, domains.Invalid(rec.Domain + " does not run PHP: choose a PHP version for it first")
	}
	php, err := i.PHP(rec.PHP)
	if err != nil {
		return nil, domains.Invalid("the command-line PHP " + rec.PHP + " is not installed (package php" + rec.PHP + "-cli)")
	}
	// one install at a time: they share the download
	i.mu.Lock()
	defer i.mu.Unlock()

	user, root := rec.User, sp.DocRootRel
	// the web folder must hold nothing but our placeholder page
	list, err := i.Files.List(ctx, user, root)
	if err != nil {
		return nil, err
	}
	placeholders := map[string][]byte{}
	for _, e := range list.Entries {
		var buf bytes.Buffer
		if e.Type == "file" && e.Size < 2048 {
			_ = i.Files.Read(ctx, user, e.Path, 2048, func(*files.Entry) io.Writer { return &buf })
		}
		if !isPlaceholder(e.Name, buf.Bytes()) {
			return nil, domains.Conflict("the web folder " + root + " is not empty (" + e.Name + "): WordPress is installed only into an empty site")
		}
		placeholders[e.Name] = buf.Bytes()
	}

	release, err := i.Latest(ctx)
	if err != nil {
		return nil, err
	}
	archive, err := i.fetch(ctx, release)
	if err != nil {
		return nil, err
	}

	stage := sp.SiteRel + "/.mycpanel-wp-" + randomHex(6)
	defer i.Files.Do(context.WithoutCancel(ctx), files.OpSpec{User: user, Request: files.Request{Op: "delete", Paths: []string{stage}}})
	if _, err := i.Files.Do(ctx, files.OpSpec{User: user, Request: files.Request{Op: "mkdir", Path: stage}}); err != nil {
		return nil, err
	}
	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	_, err = i.Files.Write(ctx, user, files.Request{Path: stage + "/wordpress.zip"}, f)
	f.Close()
	if err != nil {
		return nil, err
	}
	if _, err := i.Files.Do(ctx, files.OpSpec{User: user, Request: files.Request{Op: "extract", Path: stage + "/wordpress.zip", To: stage}}); err != nil {
		return nil, err
	}
	inner, err := i.Files.List(ctx, user, stage+"/wordpress")
	if err != nil {
		return nil, fmt.Errorf("the archive has no wordpress folder: %w", err)
	}

	// from here on, a failure takes the site back to its placeholder
	var moved []string
	undo := func() {
		bg := context.WithoutCancel(ctx)
		if len(moved) > 0 {
			i.Files.Do(bg, files.OpSpec{User: user, Request: files.Request{Op: "delete", Paths: moved}})
		}
		for name, body := range placeholders {
			i.Files.Write(bg, user, files.Request{Path: root + "/" + name}, bytes.NewReader(body))
		}
	}
	if len(placeholders) > 0 {
		var paths []string
		for name := range placeholders {
			paths = append(paths, root+"/"+name)
		}
		if _, err := i.Files.Do(ctx, files.OpSpec{User: user, Request: files.Request{Op: "delete", Paths: paths}}); err != nil {
			return nil, err
		}
	}
	for _, e := range inner.Entries {
		to := root + "/" + e.Name
		if _, err := i.Files.Do(ctx, files.OpSpec{User: user, Request: files.Request{Op: "rename", Path: e.Path, To: to}}); err != nil {
			undo()
			return nil, err
		}
		moved = append(moved, to)
	}
	cfg, err := wpConfig(spec.DB)
	if err != nil {
		undo()
		return nil, err
	}
	moved = append(moved, root+"/wp-config.php")
	if _, err := i.Files.Write(ctx, user, files.Request{Path: root + "/wp-config.php"}, strings.NewReader(cfg)); err != nil {
		undo()
		return nil, err
	}
	mode := uint32(0o600)
	if _, err := i.Files.Do(ctx, files.OpSpec{User: user, Request: files.Request{Op: "chmod", Path: root + "/wp-config.php", Mode: &mode}}); err != nil {
		undo()
		return nil, err
	}

	res := &Result{Domain: rec.Domain, Version: release.Version, URL: rec.URL(), Admin: spec.Admin, Password: password(20, plain)}
	res.AdminURL = res.URL + "/wp-admin/"
	if err := i.runInstaller(ctx, php, sp, spec, res); err != nil {
		undo()
		return nil, err
	}
	return res, nil
}

// installPHP runs WordPress's installer; its input comes on stdin, so no
// password appears in the process list.
const installPHP = `$in = json_decode(stream_get_contents(STDIN), true);
chdir($in['root']);
$u = parse_url($in['url']);
$_SERVER['HTTP_HOST'] = $u['host'];
$_SERVER['SERVER_NAME'] = $u['host'];
$_SERVER['REQUEST_URI'] = '/wp-admin/install.php';
$_SERVER['SERVER_PROTOCOL'] = 'HTTP/1.1';
if ($u['scheme'] === 'https') { $_SERVER['HTTPS'] = 'on'; }
define('WP_INSTALLING', true);
// no e-mail about the new site: the panel shows the details
function wp_new_blog_notification() {}
require $in['root'] . '/wp-load.php';
require_once ABSPATH . 'wp-admin/includes/upgrade.php';
if (is_blog_installed()) { fwrite(STDERR, "WordPress is already installed in this database\n"); exit(4); }
$r = wp_install($in['title'], $in['admin'], $in['email'], true, '', wp_slash($in['password']));
if (is_wp_error($r)) { fwrite(STDERR, $r->get_error_message() . "\n"); exit(5); }
update_option('siteurl', $in['url']);
update_option('home', $in['url']);
echo json_encode(['user_id' => $r['user_id']]), "\n";
`

func (i *Installer) runInstaller(ctx context.Context, php string, sp *domains.SitePaths, spec Spec, res *Result) error {
	in, _ := json.Marshal(map[string]string{"root": sp.DocRoot, "url": res.URL, "title": spec.Title, "admin": spec.Admin, "email": spec.Email, "password": res.Password})
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	argv := i.AsUser(sp.Record.User, sp.Home, []string{php, "-d", "display_errors=stderr", "-d", "memory_limit=256M", "-r", installPHP})
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var out, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(in), &out, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String()) // WordPress prints database errors as HTML
		}
		if len(msg) > 600 {
			msg = msg[:600] + "…"
		}
		return fmt.Errorf("the WordPress installer failed: %v: %s", err, msg)
	}
	if !strings.Contains(out.String(), `"user_id"`) {
		return fmt.Errorf("the WordPress installer did not finish: %.400s", out.String())
	}
	return nil
}

// phpString quotes s as a PHP single-quoted string.
func phpString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

func wpConfig(db DB) (string, error) {
	var b strings.Builder
	b.WriteString("<?php\n// Written by mycpanel when WordPress was installed.\n")
	for _, kv := range [][2]string{{"DB_NAME", db.Name}, {"DB_USER", db.User}, {"DB_PASSWORD", db.Password}, {"DB_HOST", db.Host}, {"DB_CHARSET", "utf8mb4"}, {"DB_COLLATE", ""}} {
		fmt.Fprintf(&b, "define(%s, %s);\n", phpString(kv[0]), phpString(kv[1]))
	}
	for _, k := range []string{"AUTH_KEY", "SECURE_AUTH_KEY", "LOGGED_IN_KEY", "NONCE_KEY", "AUTH_SALT", "SECURE_AUTH_SALT", "LOGGED_IN_SALT", "NONCE_SALT"} {
		fmt.Fprintf(&b, "define(%s, %s);\n", phpString(k), phpString(password(64, keyChars)))
	}
	b.WriteString(`$table_prefix = 'wp_';
// files belong to the site's account, which PHP runs as: updates need no FTP
define('FS_METHOD', 'direct');
define('WP_DEBUG', false);
if (!defined('ABSPATH')) {
	define('ABSPATH', __DIR__ . '/');
}
require_once ABSPATH . 'wp-settings.php';
`)
	return b.String(), nil
}

const (
	// plain: easy to copy (no look-alikes); keyChars: WordPress's keys
	plain    = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	keyChars = plain + "-_.!#%^*()[]{}<>~+=,;:?|"
)

// password is n random characters of alphabet (never a quote or backslash).
func password(n int, alphabet string) string {
	out := make([]byte, n)
	max := big.NewInt(int64(len(alphabet)))
	for k := range out {
		v, err := rand.Int(rand.Reader, max)
		if err != nil {
			panic(err)
		}
		out[k] = alphabet[v.Int64()]
	}
	return string(out)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
