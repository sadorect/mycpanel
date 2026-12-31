package domains

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"text/template"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/execx"
)

const managedMarker = "# managed-by: mycpanel"

// poolMarker starts PHP-FPM pool files (ini syntax: ";" comments).
const poolMarker = "; managed-by: mycpanel"

// WebServer describes one supported server on the Debian/Ubuntu
// sites-available / sites-enabled layout.
type WebServer struct {
	Kind         string
	AvailableDir string
	EnabledDir   string
	Service      string
	TestCmd      []string
	// HTTP2On: nginx >= 1.25.1 enables HTTP/2 with "http2 on;" (the older
	// "listen ... http2" form is deprecated there).
	HTTP2On bool
	tmpl    *template.Template
}

// TLS settings follow Mozilla's "intermediate" profile: TLS 1.2 and 1.3,
// forward-secret AEAD ciphers only, no session tickets.
const tlsCiphers = "ECDHE-ECDSA-AES128-GCM-SHA256:ECDHE-RSA-AES128-GCM-SHA256:ECDHE-ECDSA-AES256-GCM-SHA384:ECDHE-RSA-AES256-GCM-SHA384:ECDHE-ECDSA-CHACHA20-POLY1305:ECDHE-RSA-CHACHA20-POLY1305"

// hstsValue: two years. Only sent when the owner opts in, because browsers
// then refuse plain HTTP for the domain until it expires.
const hstsValue = "max-age=63072000"

var tmplFuncs = template.FuncMap{"ciphers": func() string { return tlsCiphers }, "hsts": func() string { return hstsValue }}

var nginxTmpl = template.Must(template.New("nginx").Funcs(tmplFuncs).Parse(`{{define "body"}}
    root {{.DocRoot}};
    index {{if .PHPSocket}}index.php {{end}}index.html index.htm;
    client_max_body_size {{.MaxBodyMB}}m;
    # a link is followed only to files of the account that made it
    disable_symlinks if_not_owner;

    access_log {{.LogDir}}/access.log;
    error_log {{.LogDir}}/error.log;
{{- with .Rules}}
{{- if eq .Canonical "bare"}}

    # the preferred name is without www.
    if ($host ~* ^www\.(.+)$) {
        return 301 $scheme://$1$request_uri;
    }
{{- else if eq .Canonical "www"}}

    # the preferred name starts with www.
    if ($host !~* ^www\.) {
        return 301 $scheme://www.$host$request_uri;
    }
{{- end}}
{{- if .ErrorPages}}

    # the site's own error pages
{{- range .ErrorPages}}
    error_page {{.Code}} {{.Page}};
{{- end}}
{{- end}}
{{- if .Protected}}

    # password-protected folders (the most specific one wins)
    set $mycpanel_auth off;
    set $mycpanel_auth_file /dev/null;
{{- range .Protected}}
    if ($uri ~ "{{.Regex}}") {
        set $mycpanel_auth "{{.Realm}}";
        set $mycpanel_auth_file {{.File}};
    }
{{- end}}
    auth_basic $mycpanel_auth;
    auth_basic_user_file $mycpanel_auth_file;
{{- end}}
{{- range .Redirects}}

    # redirect {{.From}}{{if .Prefix}} and everything below{{end}}
    location = {{.From}} {
        return {{.Code}} {{.ExactTarget}};
    }
{{- if .Prefix}}
    location ^~ {{.From}}/ {
        rewrite "{{.RegexBelow}}" {{.ToBase}}/$1 {{if .Permanent}}permanent{{else}}redirect{{end}};
    }
{{- end}}
{{- end}}
{{- end}}

    # compress text responses
    gzip on;
    gzip_vary on;
    gzip_comp_level 5;
    gzip_min_length 256;
    gzip_types text/plain text/css text/xml application/json application/javascript application/xml application/rss+xml image/svg+xml;
{{- if or .RootProxy .PathProxies}}

    # the scheme apps are told: the visitor's own. A tunnel on this server
    # (cloudflared) ends HTTPS itself and passes the scheme on; believed only
    # from this machine, so a visitor cannot claim it
    set $mycpanel_scheme $scheme;
    set $mycpanel_peer "$realip_remote_addr $http_x_forwarded_proto";
    if ($mycpanel_peer ~ "^(?:127\.0\.0\.1|::1) https$") {
        set $mycpanel_scheme https;
    }
{{- end}}

{{- range .PathProxies}}

    # {{.Path}} is served by the app {{.App}}
    location = {{.Path}} {
{{- template "proxy" .Port}}
    }
    location ^~ {{.Path}}/ {
{{- template "proxy" .Port}}
    }
{{- end}}
{{- if .RootProxy}}

    # the app serves the whole site
    location / {
{{- template "proxy" .RootProxy}}
    }
{{- else}}

    # never serve dotfiles or anything in hidden folders such as .git (ACME's
    # .well-known stays reachable); first, because the first match wins
    location ~ /\.(?!well-known) {
        deny all;
    }

    # long-lived caching for static assets
    location ~* \.(?:css|js|mjs|jpg|jpeg|png|gif|webp|avif|ico|svg|woff2?|ttf|otf|eot)$ {
        expires 30d;
        add_header Cache-Control "public";
{{- if and .CertFile .HSTS}}
        # add_header in a location replaces the server's, so repeat HSTS here
        add_header Strict-Transport-Security "{{hsts}}" always;
{{- end}}
        access_log off;
        try_files $uri =404;
    }

    location / {
        try_files $uri $uri/ {{if .PHPSocket}}/index.php?$query_string{{else}}=404{{end}};
    }
{{if .PHPSocket}}
    location ~ \.php$ {
        try_files $uri =404;
        fastcgi_split_path_info ^(.+\.php)(/.+)$;
        include fastcgi_params;
        fastcgi_param SCRIPT_FILENAME $realpath_root$fastcgi_script_name;
        fastcgi_param DOCUMENT_ROOT $realpath_root;
        fastcgi_pass unix:{{.PHPSocket}};
        fastcgi_read_timeout {{.TimeoutSec}}s;
    }
{{else}}
    # PHP is off for this site: never serve PHP source as plain text
    location ~ \.php$ {
        deny all;
    }
{{end}}
{{- end}}
{{- end}}
{{define "proxy"}}
        proxy_pass http://127.0.0.1:{{.}};
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $mycpanel_scheme;
        proxy_set_header X-Forwarded-Host $host;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $http_connection;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
{{- end}}` + managedMarker + ` (do not edit: changes are overwritten)
server {
    listen 80;
    listen [::]:80;
    server_name {{.Domain}} www.{{.Domain}}{{range .Aliases}} {{.}} www.{{.}}{{end}};
{{- if .ACMEWebroot}}

    # Let's Encrypt HTTP-01 challenges, served by the agent's webroot
    location ^~ /.well-known/acme-challenge/ {
        root {{.ACMEWebroot}};
        default_type text/plain;
        try_files $uri =404;
    }
{{- end}}
{{- if .CertFile}}

    location / {
        return 301 https://$host$request_uri;
    }
}
{{- if .Uncovered}}

# aliases the certificate does not cover go to the site's own name
server {
    listen 80;
    listen [::]:80;
    server_name{{range .Uncovered}} {{.}} www.{{.}}{{end}};
{{- if .ACMEWebroot}}

    location ^~ /.well-known/acme-challenge/ {
        root {{.ACMEWebroot}};
        default_type text/plain;
        try_files $uri =404;
    }
{{- end}}

    location / {
        return 301 https://{{.Domain}}$request_uri;
    }
}
{{- end}}

server {
    listen 443 ssl{{if not .HTTP2On}} http2{{end}};
    listen [::]:443 ssl{{if not .HTTP2On}} http2{{end}};
{{- if .HTTP2On}}
    http2 on;
{{- end}}
    server_name {{.Domain}} www.{{.Domain}}{{range .Aliases}} {{.}} www.{{.}}{{end}};

    ssl_certificate {{.CertFile}};
    ssl_certificate_key {{.KeyFile}};
    ssl_protocols TLSv1.2 TLSv1.3;
    ssl_ciphers {{ciphers}};
    ssl_prefer_server_ciphers off;
    ssl_session_timeout 1d;
    ssl_session_cache shared:mycpanel:10m;
    ssl_session_tickets off;
{{- if .HSTS}}
    add_header Strict-Transport-Security "{{hsts}}" always;
{{- end}}
{{template "body" .}}
}
{{- else}}
{{template "body" .}}
}
{{- end}}
`))

var apacheTmpl = template.Must(template.New("apache").Funcs(tmplFuncs).Parse(`{{define "body"}}
    DocumentRoot "{{.DocRoot}}"
    LimitRequestBody {{.MaxBodyBytes}}
{{- with .Rules}}
{{- if .Canonical}}

    # the preferred name {{if eq .Canonical "www"}}starts with www.{{else}}is without www.{{end}}
    RewriteEngine On
    RewriteCond %{REQUEST_URI} !^/\.well-known/acme-challenge/
{{- if eq .Canonical "bare"}}
    RewriteCond %{HTTP_HOST} ^www\.(.+)$ [NC]
    RewriteRule ^ %{REQUEST_SCHEME}://%1%{REQUEST_URI} [R=301,L]
{{- else}}
    RewriteCond %{HTTP_HOST} !^www\. [NC]
    RewriteRule ^ %{REQUEST_SCHEME}://www.%{HTTP_HOST}%{REQUEST_URI} [R=301,L]
{{- end}}
{{- end}}
{{- range .Redirects}}
    RedirectMatch {{.Code}} "{{.RegexFrom}}" "{{.To}}"
{{- if .Prefix}}
    RedirectMatch {{.Code}} "{{.RegexBelow}}" "{{.ToBase}}/$1"
{{- end}}
{{- end}}
{{- range .ErrorPages}}
    ErrorDocument {{.Code}} {{.Page}}
{{- end}}
{{- range .Protected}}

    # password-protected: {{.Path}}
    <LocationMatch "{{.Regex}}">
        AuthType Basic
        AuthName "{{.Realm}}"
        AuthUserFile "{{.File}}"
        Require valid-user
    </LocationMatch>
{{- end}}
{{- end}}
{{- if or .RootProxy .PathProxies}}

    # paths served by apps (WebSocket upgrades pass through)
    ProxyPreserveHost On
    ProxyTimeout 3600
{{- if .CertFile}}
    RequestHeader set X-Forwarded-Proto "https"
{{- else}}
    # https only when a tunnel on this server (cloudflared) says so
    RequestHeader set X-Forwarded-Proto "http" "expr=!(%{CONN_REMOTE_ADDR} =~ /^(127\.0\.0\.1|::1)$/ && %{HTTP:X-Forwarded-Proto} == 'https')"
{{- end}}
{{- if .ACMEWebroot}}
    ProxyPass "/.well-known/acme-challenge/" "!"
{{- end}}
{{- range .Rules.Redirects}}
    ProxyPassMatch "^{{.RegexPath}}(?:/.*)?$" "!"
{{- end}}
{{- range .PathProxies}}
    ProxyPassMatch "^({{.Path}}(?:/.*)?)$" "http://127.0.0.1:{{.Port}}$1" upgrade=websocket
{{- end}}
{{- if .RootProxy}}
    ProxyPass "/" "http://127.0.0.1:{{.RootProxy}}/" upgrade=websocket
    ProxyPassReverse "/" "http://127.0.0.1:{{.RootProxy}}/"
{{- end}}
{{- end}}

    <Directory "{{.DocRoot}}">
        Options -Indexes +SymLinksIfOwnerMatch
{{- if .PHPSocket}}
        DirectoryIndex index.php index.html
        FallbackResource /index.php
{{- end}}
{{- if .Htaccess}}
        # .htaccess is on for this site (set by an administrator): links stay limited to the account's own files
        AllowOverride AuthConfig FileInfo Indexes Limit Options=Indexes,MultiViews,SymLinksIfOwnerMatch Nonfatal=Override
{{- else}}
        # .htaccess is not read, as on nginx: its rules would run as the web
        # server, which serves every account. Redirects, protected folders and
        # error pages are set in the panel; unknown paths go to index.php.
        AllowOverride None
{{- end}}
        Require all granted
    </Directory>
{{if .PHPSocket}}
    <FilesMatch "\.php$">
        <If "-f %{REQUEST_FILENAME}">
            SetHandler "proxy:unix:{{.PHPSocket}}|fcgi://localhost"
        </If>
    </FilesMatch>
    # if the FastCGI handler is ever missing, refuse rather than leak PHP source
    <IfModule !mod_proxy_fcgi.c>
        <FilesMatch "\.php$">
            Require all denied
        </FilesMatch>
    </IfModule>
    <IfModule mod_proxy.c>
        ProxyTimeout {{.TimeoutSec}}
    </IfModule>
{{else}}
    # PHP is off for this site: never serve PHP source as plain text
    <FilesMatch "\.php$">
        Require all denied
    </FilesMatch>
{{end}}
    # never serve dotfiles such as .env or anything in hidden folders such as .git
    <FilesMatch "^\.">
        Require all denied
    </FilesMatch>
{{- if not .RootProxy}}
    <LocationMatch "^{{range .PathProxies}}(?!{{.Path}}(?:/|$)){{end}}/(?:.*/)?\.(?!well-known)">
        Require all denied
    </LocationMatch>
{{- end}}

    # compress text responses and cache static assets (if the modules are enabled)
    <IfModule mod_deflate.c>
        AddOutputFilterByType DEFLATE text/html text/plain text/css text/xml application/json application/javascript application/xml image/svg+xml
    </IfModule>
    <IfModule mod_expires.c>
        ExpiresActive On
        ExpiresByType text/css "access plus 30 days"
        ExpiresByType application/javascript "access plus 30 days"
        ExpiresByType image/png "access plus 30 days"
        ExpiresByType image/jpeg "access plus 30 days"
        ExpiresByType image/gif "access plus 30 days"
        ExpiresByType image/webp "access plus 30 days"
        ExpiresByType image/svg+xml "access plus 30 days"
        ExpiresByType font/woff2 "access plus 30 days"
    </IfModule>

    ErrorLog "{{.LogDir}}/error.log"
    CustomLog "{{.LogDir}}/access.log" combined
{{- end}}` + managedMarker + ` (do not edit: changes are overwritten)
<VirtualHost *:80>
    ServerName {{.Domain}}
    ServerAlias www.{{.Domain}}{{range .Aliases}} {{.}} www.{{.}}{{end}}{{range .Uncovered}} {{.}} www.{{.}}{{end}}
{{- if .ACMEWebroot}}

    # Let's Encrypt HTTP-01 challenges, served by the agent's webroot
    Alias /.well-known/acme-challenge/ "{{.ACMEWebroot}}/.well-known/acme-challenge/"
    <Directory "{{.ACMEWebroot}}/.well-known/acme-challenge">
        Options None
        AllowOverride None
        ForceType text/plain
        Require all granted
    </Directory>
{{- end}}
{{- if .CertFile}}

    RedirectMatch 301 "^/(?!\.well-known/acme-challenge/)(.*)$" "https://{{.Domain}}/$1"
    ErrorLog "{{.LogDir}}/error.log"
    CustomLog "{{.LogDir}}/access.log" combined
</VirtualHost>

<VirtualHost *:443>
    ServerName {{.Domain}}
    ServerAlias www.{{.Domain}}{{range .Aliases}} {{.}} www.{{.}}{{end}}
    <IfModule mod_http2.c>
        Protocols h2 http/1.1
    </IfModule>

    SSLEngine on
    SSLCertificateFile "{{.CertFile}}"
    SSLCertificateKeyFile "{{.KeyFile}}"
    SSLProtocol -all +TLSv1.2 +TLSv1.3
    SSLCipherSuite {{ciphers}}
    SSLHonorCipherOrder off
    SSLSessionTickets off
{{- if .HSTS}}
    Header always set Strict-Transport-Security "{{hsts}}"
{{- end}}
{{template "body" .}}
</VirtualHost>
{{- else}}
{{template "body" .}}
</VirtualHost>
{{- end}}
`))

// NewWebServer returns the definition for "nginx" or "apache" rooted at etc
// (normally "/etc").
func NewWebServer(kind, etc string) (*WebServer, error) {
	switch kind {
	case "nginx":
		return &WebServer{Kind: kind, AvailableDir: etc + "/nginx/sites-available", EnabledDir: etc + "/nginx/sites-enabled",
			Service: "nginx", TestCmd: []string{"nginx", "-t"}, HTTP2On: true, tmpl: nginxTmpl}, nil
	case "apache":
		return &WebServer{Kind: kind, AvailableDir: etc + "/apache2/sites-available", EnabledDir: etc + "/apache2/sites-enabled",
			Service: "apache2", TestCmd: []string{"apache2ctl", "configtest"}, tmpl: apacheTmpl}, nil
	}
	return nil, fmt.Errorf("unsupported web server %q (want nginx or apache)", kind)
}

type vhost struct {
	Domain, DocRoot, LogDir, PHPSocket string
	ACMEWebroot                        string // "" when HTTPS is unavailable
	CertFile, KeyFile                  string // "" = HTTP only
	// Aliases are extra names served like the domain (each with its www.);
	// with HTTPS, only those the certificate covers. Uncovered are the
	// others: over plain HTTP they redirect to https://Domain.
	Aliases, Uncovered []string
	HSTS               bool
	HTTP2On            bool
	Htaccess           bool // see Record.Htaccess
	MaxBodyMB          int  // request body limit, in step with PHP's post_max_size
	TimeoutSec         int  // proxy/FastCGI read timeout, in step with PHP's limits
	// RootProxy: an app serves the whole site on 127.0.0.1:RootProxy (0 = none).
	RootProxy int
	// PathProxies: paths served by apps, longest first.
	PathProxies []Proxy
	Rules       vhostRules
}

func (v vhost) MaxBodyBytes() int64 { return int64(v.MaxBodyMB) << 20 }

// Render is only ever called with validated values; the template has no
// other inputs, so nothing user-controlled can add directives.
func (w *WebServer) Render(v vhost) (string, error) {
	v.HTTP2On = w.HTTP2On
	if v.MaxBodyMB == 0 {
		v.MaxBodyMB = 64
	}
	if v.TimeoutSec == 0 {
		v.TimeoutSec = 300
	}
	var b bytes.Buffer
	if err := w.tmpl.Execute(&b, v); err != nil {
		return "", err
	}
	return b.String(), nil
}

func (w *WebServer) Test(run execx.Runner) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := run(ctx, w.TestCmd[0], w.TestCmd[1:]...)
	if err != nil {
		msg := strings.TrimSpace(string(out))
		var ee *execx.ExitError
		if errors.As(err, &ee) {
			msg = strings.TrimSpace(msg + "\n" + ee.Stderr)
		}
		if msg == "" {
			msg = err.Error()
		}
		return &ConfigTestError{Output: msg}
	}
	return nil
}

// Reload reloads the service if it is running. A stopped server is left
// stopped (the new site goes live when it is started); that is reported.
func (w *WebServer) Reload(run execx.Runner) (reloaded bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	state, _ := run(ctx, "systemctl", "is-active", "--", w.Service+".service")
	if strings.TrimSpace(string(state)) != "active" {
		return false, nil
	}
	if _, err := run(ctx, "systemctl", "reload", "--", w.Service+".service"); err != nil {
		return false, err
	}
	return true, nil
}

// CheckPHPSupport makes sure the web server can actually hand .php files to
// PHP-FPM. On Apache a missing mod_proxy_fcgi would otherwise mean PHP
// source is served as plain text, so PHP sites are refused until it is enabled.
func (w *WebServer) CheckPHPSupport(run execx.Runner) error {
	if w.Kind != "apache" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := run(ctx, "apache2ctl", "-M")
	if err != nil && len(out) == 0 {
		return fmt.Errorf("could not list Apache modules: %w", err)
	}
	var missing []string
	for _, mod := range []string{"proxy_module", "proxy_fcgi_module"} {
		if !strings.Contains(string(out), mod) {
			missing = append(missing, mod)
		}
	}
	if len(missing) > 0 {
		return invalid("Apache cannot run PHP sites until these modules are enabled: " + strings.Join(missing, ", ") +
			" (run: a2enmod proxy_fcgi && systemctl restart apache2)")
	}
	return nil
}

// CheckTLSSupport refuses HTTPS when the web server could not serve it (or
// would silently drop HSTS).
func (w *WebServer) CheckTLSSupport(run execx.Runner, hsts bool) error {
	if w.Kind != "apache" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := run(ctx, "apache2ctl", "-M")
	if err != nil && len(out) == 0 {
		return fmt.Errorf("could not list Apache modules: %w", err)
	}
	need := []string{"ssl_module"}
	if hsts {
		need = append(need, "headers_module")
	}
	var missing []string
	for _, mod := range need {
		if !strings.Contains(string(out), mod) {
			missing = append(missing, mod)
		}
	}
	if len(missing) > 0 {
		return invalid("Apache cannot serve HTTPS for this site until these modules are enabled: " + strings.Join(missing, ", ") +
			" (run: a2enmod ssl headers http2 && systemctl restart apache2)")
	}
	return nil
}

// NginxHTTP2On reports whether `nginx -v` output is 1.25.1 or newer.
func NginxHTTP2On(versionOutput string) bool {
	i := strings.Index(versionOutput, "nginx/")
	if i < 0 {
		return true
	}
	var a, b, c int
	fmt.Sscanf(versionOutput[i+len("nginx/"):], "%d.%d.%d", &a, &b, &c)
	return a > 1 || (a == 1 && (b > 25 || (b == 25 && c >= 1)))
}
