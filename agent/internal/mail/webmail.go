package mail

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// Webmail: the distribution's Roundcube (package roundcube-core), served
// on its own TLS port (2096 by default) with the mail certificate, so no
// site's name or vhost is involved. Our configuration lives in
// /etc/mycpanel/roundcube (loaded after the package's, through
// RCUBE_CONFIG_PATH), its database (SQLite) and files in
// /var/lib/mycpanel/roundcube, its PHP in a pool of the distribution's
// PHP-FPM running as the web server's user. Logins go to Dovecot on
// localhost:143 and mail out through submission on localhost:587 with the
// same login, so every mailbox rule (sender checks, limits) applies.
type WebmailSettings struct {
	Enabled bool `json:"enabled"`
	Port    int  `json:"port"`
}

const defaultWebmailPort = 2096

// WebHost is what the agent's web server and PHP give webmail.
type WebHost struct {
	Kind       string // nginx or apache
	Conf, Link string // the vhost file and its enabled link
	HTTP2On    bool
	Test       func() error
	Reload     func() error
	// the distribution's PHP-FPM: a pool file, its test, its service
	Pool, Socket string
	PoolTest     func() error
	PoolReload   func() error
	WebUser      string // www-data
	// Check: the web server can serve it (TLS, FastCGI); run when turning it on
	Check func() error
}

func (m *Manager) webmailAvailable() error {
	if m.Roundcube == "" || m.WebmailHost == nil {
		return domains.Invalid("webmail is not available on this agent")
	}
	if _, err := os.Stat(filepath.Join(m.Roundcube, "index.php")); err != nil {
		return domains.Invalid("Roundcube is not installed (packages roundcube-core and roundcube-sqlite3)")
	}
	if _, err := m.WebmailHost(); err != nil {
		return domains.Invalid("webmail: " + err.Error())
	}
	return nil
}

func (s WebmailSettings) normalize() (WebmailSettings, error) {
	if s.Port == 0 {
		s.Port = defaultWebmailPort
	}
	if s.Port < 1024 || s.Port > 65535 || s.Port == 8080 || s.Port == 8443 {
		return s, domains.Invalid("the webmail port must be 1024-65535 (and not 8080 or 8443)")
	}
	return s, nil
}

// WebmailURL is where mailbox owners sign in ("" when webmail is off).
func WebmailURL(s Setup) string {
	if !s.Enabled || !s.Webmail.Enabled {
		return ""
	}
	return "https://" + s.Hostname + ":" + strconv.Itoa(s.Webmail.Port) + "/"
}

func (m *Manager) webmailConf() string { return filepath.Join(m.WebmailDir, "config.inc.php") }
func (m *Manager) webmailKey() string  { return filepath.Join(m.WebmailDir, "des_key") }
func (m *Manager) webmailDB() string   { return filepath.Join(m.WebmailState, "roundcube.db") }
func (m *Manager) webmailConfigPath() string {
	// the package's directory first (defaults.inc.php), ours last: ours wins
	return m.RoundcubeConfDir + ":" + m.WebmailDir
}

// desKey is the secret Roundcube encrypts the session's password with,
// made once.
func (m *Manager) desKey() (key string, fresh bool, err error) {
	if b, err := os.ReadFile(m.webmailKey()); err == nil && len(strings.TrimSpace(string(b))) == 24 {
		return strings.TrimSpace(string(b)), false, nil
	}
	buf := make([]byte, 18)
	if _, err := rand.Read(buf); err != nil {
		return "", false, err
	}
	return base64.RawURLEncoding.EncodeToString(buf), true, nil
}

func phpQuote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

func (m *Manager) renderWebmailConf(s Setup, key string) string {
	lines := []string{
		"<?php",
		"// " + marker + " (do not edit: changes are overwritten)",
		"$config['db_dsnw'] = " + phpQuote("sqlite:///"+m.webmailDB()+"?mode=0640") + ";",
		"$config['imap_host'] = 'localhost:143';",
		"$config['smtp_host'] = 'tls://localhost:587';",
		"$config['smtp_user'] = '%u';",
		"$config['smtp_pass'] = '%p';",
		"// localhost: the certificate names the mail host, not localhost",
		"$config['smtp_conn_options'] = ['ssl' => ['verify_peer' => false, 'verify_peer_name' => false]];",
		"$config['des_key'] = " + phpQuote(key) + ";",
		"$config['product_name'] = 'Webmail';",
		"$config['temp_dir'] = " + phpQuote(filepath.Join(m.WebmailState, "temp")+"/") + ";",
		"$config['log_dir'] = " + phpQuote(filepath.Join(m.WebmailState, "logs")+"/") + ";",
		"$config['plugins'] = ['archive', 'zipdownload'];",
		"$config['skin'] = 'elastic';",
		"$config['enable_installer'] = false;",
		"$config['use_https'] = true;",
		"$config['ip_check'] = true;",
		"$config['login_rate_limit'] = 3;",
		"$config['junk_mbox'] = 'Junk';",
		"$config['max_message_size'] = '" + strconv.Itoa(s.SizeLimitMB) + "M';",
		"$config['support_url'] = '';",
		"",
	}
	return strings.Join(lines, "\n")
}

func (m *Manager) renderWebmailPool(h *WebHost, s Setup) string {
	upload := s.SizeLimitMB
	return "; " + marker + " (do not edit: changes are overwritten)\n" +
		"[mycpanel-webmail]\n" +
		"user = " + h.WebUser + "\ngroup = " + h.WebUser + "\n" +
		"listen = " + h.Socket + "\nlisten.owner = " + h.WebUser + "\nlisten.group = " + h.WebUser + "\nlisten.mode = 0660\n" +
		"pm = ondemand\npm.max_children = 10\npm.process_idle_timeout = 30s\n" +
		"env[RCUBE_CONFIG_PATH] = " + m.webmailConfigPath() + "\n" +
		"php_admin_value[upload_max_filesize] = " + strconv.Itoa(upload) + "M\n" +
		"php_admin_value[post_max_size] = " + strconv.Itoa(upload+8) + "M\n" +
		"php_admin_value[memory_limit] = 256M\n" +
		"php_admin_flag[session.auto_start] = off\n" +
		"php_admin_flag[display_errors] = off\n"
}

var webmailNginx = template.Must(template.New("nginx").Parse(`# {{.Marker}} (do not edit: changes are overwritten)
# webmail (Roundcube) on its own port, with the mail certificate
server {
    listen {{.Port}} ssl;
    listen [::]:{{.Port}} ssl;
{{- if .HTTP2On}}
    http2 on;
{{- end}}
    server_name _;
    ssl_certificate {{.Cert}};
    ssl_certificate_key {{.Key}};
    ssl_protocols TLSv1.2 TLSv1.3;
    root {{.Root}};
    index index.php;
    client_max_body_size {{.BodyMB}}m;
    access_log /var/log/nginx/mycpanel-webmail.access.log;
    error_log /var/log/nginx/mycpanel-webmail.error.log;

    location = /index.php {
        include fastcgi_params;
        fastcgi_param SCRIPT_FILENAME $document_root/index.php;
        fastcgi_param HTTPS on;
        fastcgi_pass unix:{{.Socket}};
        fastcgi_read_timeout 300s;
    }
    # only index.php runs
    location ~ \.php$ {
        deny all;
    }
    location ~ /\. {
        deny all;
    }
    location / {
        try_files $uri $uri/ =404;
    }
}
`))

var webmailApache = template.Must(template.New("apache").Parse(`# {{.Marker}} (do not edit: changes are overwritten)
# webmail (Roundcube) on its own port, with the mail certificate
Listen {{.Port}}
<VirtualHost *:{{.Port}}>
    DocumentRoot {{.Root}}
    SSLEngine on
    SSLCertificateFile {{.Cert}}
    SSLCertificateKeyFile {{.Key}}
    SSLProtocol -all +TLSv1.2 +TLSv1.3
{{- if .HTTP2On}}
    Protocols h2 http/1.1
{{- end}}
    LimitRequestBody {{.BodyBytes}}
    ErrorLog ${APACHE_LOG_DIR}/mycpanel-webmail.error.log
    CustomLog ${APACHE_LOG_DIR}/mycpanel-webmail.access.log combined
    # the package's .htaccess files are not read
    <Directory {{.Parent}}>
        AllowOverride None
    </Directory>
    <Directory {{.Root}}>
        Options +FollowSymLinks
        AllowOverride None
        Require all granted
        DirectoryIndex index.php
    </Directory>
    # only index.php runs
    <FilesMatch "\.php$">
        Require all denied
    </FilesMatch>
    <FilesMatch "^index\.php$">
        Require all granted
        SetHandler "proxy:unix:{{.Socket}}|fcgi://localhost"
    </FilesMatch>
    <FilesMatch "^\.">
        Require all denied
    </FilesMatch>
</VirtualHost>
`))

func (m *Manager) renderWebmailVhost(h *WebHost, s Setup) (string, error) {
	cert, key := m.certPaths(s)
	body := s.SizeLimitMB + 8
	data := map[string]any{"Marker": marker, "Port": s.Webmail.Port, "HTTP2On": h.HTTP2On, "Cert": cert, "Key": key,
		"Root": m.RoundcubeWeb, "Parent": filepath.Dir(m.RoundcubeWeb), "BodyMB": body, "BodyBytes": int64(body) << 20, "Socket": h.Socket}
	t := webmailNginx
	if h.Kind == "apache" {
		t = webmailApache
	}
	var b strings.Builder
	if err := t.Execute(&b, data); err != nil {
		return "", err
	}
	return b.String(), nil
}

// webmailSteps turns webmail on, keeps it in step with the mail settings
// (certificate, size limit), or turns it off. Its database and the
// users' settings stay when it is turned off.
func (m *Manager) webmailSteps(old, ns Setup) ([]mutate.Step, error) {
	wasOn := old.Enabled && old.Webmail.Enabled
	on := ns.Enabled && ns.Webmail.Enabled
	if !wasOn && !on {
		return nil, nil
	}
	if m.WebmailHost == nil {
		return nil, nil
	}
	h, err := m.WebmailHost()
	if err != nil {
		if on {
			return nil, domains.Invalid("webmail: " + err.Error())
		}
		return nil, nil
	}
	for _, p := range []string{h.Conf, h.Pool, m.webmailConf()} {
		if b, err := os.ReadFile(p); err == nil && !strings.Contains(string(b), marker) {
			return nil, domains.Conflict(p + " exists and was not written by mycpanel; refusing to overwrite it")
		}
	}
	if !on {
		return m.webmailOffSteps(h), nil
	}
	if !wasOn && h.Check != nil {
		if err := h.Check(); err != nil {
			return nil, domains.Invalid("webmail: " + err.Error())
		}
	}
	var steps []mutate.Step
	key, fresh, err := m.desKey()
	if err != nil {
		return nil, err
	}
	steps = append(steps, mutate.Step{Desc: "create " + m.WebmailState + " (database, temporary files and logs of webmail; owned by " + h.WebUser + ")",
		Do: func() error {
			for _, d := range []string{m.WebmailState, filepath.Join(m.WebmailState, "temp"), filepath.Join(m.WebmailState, "logs")} {
				if err := os.MkdirAll(d, 0o750); err != nil {
					return err
				}
				if m.Own != nil {
					if err := m.Own(d, h.WebUser+":"+h.WebUser); err != nil {
						return err
					}
				}
			}
			return nil
		}})
	if fresh {
		steps = append(steps, mutate.Step{Desc: "create the key webmail sessions are encrypted with " + m.webmailKey(),
			Do: func() error {
				if err := os.MkdirAll(m.WebmailDir, 0o755); err != nil {
					return err
				}
				return writeAtomic(m.webmailKey(), []byte(key+"\n"), 0o600)
			},
			Undo: func() error { return removeIfExists(m.webmailKey()) }})
	}
	// the web server's user reads it; it holds the session key
	if st, ok := fileStep("write the webmail settings "+m.webmailConf(), m.webmailConf(), m.renderWebmailConf(ns, key), 0o640, m.owner(m.webmailConf(), ":"+h.WebUser)); ok {
		steps = append(steps, st)
	}
	if _, err := os.Stat(m.webmailDB()); err != nil {
		steps = append(steps, mutate.Step{Desc: "create webmail's database " + m.webmailDB() + " (Roundcube's schema)", Do: func() error { return m.initWebmailDB(h) }})
	}
	poolChanged := false
	if st, ok := fileStep("write webmail's PHP pool "+h.Pool, h.Pool, m.renderWebmailPool(h, ns), 0o644, nil); ok {
		steps = append(steps, st, mutate.Step{Desc: "check PHP-FPM's configuration", Do: h.PoolTest})
		poolChanged = true
	}
	vh, err := m.renderWebmailVhost(h, ns)
	if err != nil {
		return nil, err
	}
	webChanged := false
	if st, ok := fileStep("write webmail's site on port "+strconv.Itoa(ns.Webmail.Port)+" "+h.Conf, h.Conf, vh, 0o644, nil); ok {
		steps = append(steps, st)
		webChanged = true
	}
	if h.Link != "" && h.Link != h.Conf {
		if _, err := os.Lstat(h.Link); err != nil {
			steps = append(steps, mutate.Step{Desc: "enable it (" + h.Link + ")", Do: func() error { return os.Symlink(h.Conf, h.Link) }, Undo: func() error { return removeIfExists(h.Link) }})
			webChanged = true
		}
	}
	if poolChanged {
		steps = append(steps, mutate.Step{Desc: "reload PHP-FPM (webmail's pool)", Do: h.PoolReload, Undo: h.PoolReload})
	}
	if webChanged {
		steps = append(steps,
			mutate.Step{Desc: "check the web server's configuration", Do: h.Test},
			mutate.Step{Desc: "reload the web server", Do: h.Reload, Undo: h.Reload})
	}
	return steps, nil
}

func (m *Manager) webmailOffSteps(h *WebHost) []mutate.Step {
	var steps []mutate.Step
	remove := func(p string, mode os.FileMode) {
		old, err := os.ReadFile(p)
		if err != nil {
			return
		}
		steps = append(steps, mutate.Step{Desc: "remove " + p, Do: func() error { return removeIfExists(p) }, Undo: func() error { return writeAtomic(p, old, mode) }})
	}
	if h.Link != "" && h.Link != h.Conf {
		if target, err := os.Readlink(h.Link); err == nil {
			steps = append(steps, mutate.Step{Desc: "disable webmail's site (" + h.Link + ")", Do: func() error { return removeIfExists(h.Link) }, Undo: func() error { return os.Symlink(target, h.Link) }})
		}
	}
	remove(h.Conf, 0o644)
	remove(h.Pool, 0o644)
	if len(steps) > 0 {
		steps = append(steps,
			mutate.Step{Desc: "check the web server's configuration", Do: h.Test},
			mutate.Step{Desc: "reload the web server and PHP-FPM", Do: func() error {
				if err := h.Reload(); err != nil {
					return err
				}
				return h.PoolReload()
			}, Undo: func() error { h.Reload(); return h.PoolReload() }})
	}
	return steps
}

// initWebmailDB creates Roundcube's tables from its schema (what the
// package's own database setup does), as the web server's user: the
// database file must be its.
func (m *Manager) initWebmailDB(h *WebHost) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	const code = `$db = new PDO('sqlite:' . $argv[1]); $db->setAttribute(PDO::ATTR_ERRMODE, PDO::ERRMODE_EXCEPTION); $db->exec(file_get_contents($argv[2])); chmod($argv[1], 0640);`
	cmd := append(append([]string{}, m.WebmailPHP...), "-r", code, m.webmailDB(), filepath.Join(m.Roundcube, "SQL", "sqlite.initial.sql"))
	if m.Own != nil {
		cmd = append([]string{"runuser", "-u", h.WebUser, "--"}, cmd...)
	}
	out, err := m.Run(ctx, cmd[0], cmd[1:]...)
	if err != nil {
		removeIfExists(m.webmailDB())
		return fmt.Errorf("creating webmail's database: %s", toolOutput(out, err))
	}
	return nil
}

// PublicPorts lists the TCP ports mail needs open to everyone (none until
// mail is set up): SMTP from other servers, submission and the mailbox
// protocols over TLS, and webmail's port when it is on.
func (m *Manager) PublicPorts() []PortUse {
	s, err := m.loadSetup()
	if err != nil || !s.Enabled {
		return nil
	}
	out := []PortUse{{25, "mail from other servers (SMTP)"}, {465, "sending from mail apps (SMTPS)"}, {587, "sending from mail apps (submission)"},
		{993, "mailboxes (IMAPS)"}, {995, "mailboxes (POP3S)"}}
	if s.Webmail.Enabled && s.Webmail.Port > 0 {
		out = append(out, PortUse{s.Webmail.Port, "webmail"})
	}
	return out
}

// PortUse is a port and what it is for.
type PortUse struct {
	Port int
	Why  string
}
