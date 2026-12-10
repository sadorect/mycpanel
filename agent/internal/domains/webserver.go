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

// WebServer describes one supported server on the Debian/Ubuntu
// sites-available / sites-enabled layout.
type WebServer struct {
	Kind         string
	AvailableDir string
	EnabledDir   string
	Service      string
	TestCmd      []string
	tmpl         *template.Template
}

var nginxTmpl = template.Must(template.New("nginx").Parse(managedMarker + ` (do not edit: changes are overwritten)
server {
    listen 80;
    listen [::]:80;
    server_name {{.Domain}} www.{{.Domain}};
    root {{.DocRoot}};
    index {{if .PHPSocket}}index.php {{end}}index.html index.htm;
    client_max_body_size 64m;

    access_log {{.LogDir}}/access.log;
    error_log {{.LogDir}}/error.log;

    # compress text responses
    gzip on;
    gzip_vary on;
    gzip_comp_level 5;
    gzip_min_length 256;
    gzip_types text/plain text/css text/xml application/json application/javascript application/xml application/rss+xml image/svg+xml;

    # long-lived caching for static assets
    location ~* \.(?:css|js|mjs|jpg|jpeg|png|gif|webp|avif|ico|svg|woff2?|ttf|otf|eot)$ {
        expires 30d;
        add_header Cache-Control "public";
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
        fastcgi_read_timeout 300s;
    }
{{else}}
    # PHP is off for this site: never serve PHP source as plain text
    location ~ \.php$ {
        deny all;
    }
{{end}}
    # never serve dotfiles such as .git or .env (ACME's .well-known stays reachable)
    location ~ /\.(?!well-known) {
        deny all;
    }
}
`))

var apacheTmpl = template.Must(template.New("apache").Parse(managedMarker + ` (do not edit: changes are overwritten)
<VirtualHost *:80>
    ServerName {{.Domain}}
    ServerAlias www.{{.Domain}}
    DocumentRoot "{{.DocRoot}}"

    <Directory "{{.DocRoot}}">
        Options -Indexes +SymLinksIfOwnerMatch
{{- if .PHPSocket}}
        # .htaccess allowed: WordPress, Laravel and most PHP apps ship rules there
        AllowOverride All
        DirectoryIndex index.php index.html
        FallbackResource /index.php
{{- else}}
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
        ProxyTimeout 300
    </IfModule>
{{else}}
    # PHP is off for this site: never serve PHP source as plain text
    <FilesMatch "\.php$">
        Require all denied
    </FilesMatch>
{{end}}
    # never serve dotfiles such as .git or .env
    <FilesMatch "^\.">
        Require all denied
    </FilesMatch>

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
</VirtualHost>
`))

// NewWebServer returns the definition for "nginx" or "apache" rooted at etc
// (normally "/etc").
func NewWebServer(kind, etc string) (*WebServer, error) {
	switch kind {
	case "nginx":
		return &WebServer{Kind: kind, AvailableDir: etc + "/nginx/sites-available", EnabledDir: etc + "/nginx/sites-enabled",
			Service: "nginx", TestCmd: []string{"nginx", "-t"}, tmpl: nginxTmpl}, nil
	case "apache":
		return &WebServer{Kind: kind, AvailableDir: etc + "/apache2/sites-available", EnabledDir: etc + "/apache2/sites-enabled",
			Service: "apache2", TestCmd: []string{"apache2ctl", "configtest"}, tmpl: apacheTmpl}, nil
	}
	return nil, fmt.Errorf("unsupported web server %q (want nginx or apache)", kind)
}

type vhost struct{ Domain, DocRoot, LogDir, PHPSocket string }

// Render is only ever called with validated values; the template has no
// other inputs, so nothing user-controlled can add directives.
func (w *WebServer) Render(v vhost) (string, error) {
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
