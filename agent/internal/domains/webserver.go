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
    index index.html index.htm;

    access_log {{.LogDir}}/access.log;
    error_log {{.LogDir}}/error.log;

    location / {
        try_files $uri $uri/ =404;
    }

    # never serve dotfiles such as .git or .env
    location ~ /\. {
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
        AllowOverride None
        Require all granted
    </Directory>

    # never serve dotfiles such as .git or .env
    <FilesMatch "^\.">
        Require all denied
    </FilesMatch>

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

type vhost struct{ Domain, DocRoot, LogDir string }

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
