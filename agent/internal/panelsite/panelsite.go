// Package panelsite serves the panel itself, apart from the sites: its own
// nginx (mycpanel-web.service) on its own port (8443 by default), whose
// workers run as the panel's own account, with TLS. The web server that
// serves customers' sites can reach neither the panel's files nor its
// PHP-FPM socket. That server only gets, when the panel has a hostname, a
// port-80 vhost for the name that answers Let's Encrypt's HTTP-01 checks and
// redirects to the panel. The certificate is Let's Encrypt's when it can be
// had and a self-signed one until then; it is renewed with the sites'
// certificates. /app/ is passed to the panel's Reverb (live updates).
package panelsite

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/certs"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
)

const (
	confName = "mycpanel-panel.conf"
	// Unit is the panel's own nginx (install.sh writes the unit).
	Unit = "mycpanel-web.service"
)

type Site struct {
	Host       string             // panel.example.com; "" = reached by IP address only
	Port       int                // 8443
	Root       string             // the panel's public/ folder
	PHPSocket  string             // PHP-FPM socket the panel runs on
	ReverbPort int                // 127.0.0.1 port of the panel's Reverb (0 = none)
	User       string             // the panel's account: its nginx workers run as it
	Dir        string             // the panel's nginx.conf and its temporary files
	NginxEtc   string             // where nginx's mime.types and fastcgi_params are (/etc/nginx)
	PIDFile    string             // the panel nginx's pid file
	Web        *domains.WebServer // the sites' web server
	Certs      domains.CertIssuer // nil: self-signed only
	SelfDir    string             // where the self-signed certificate lives
	Run        execx.Runner
	Now        func() time.Time

	mu        sync.Mutex
	lastError string
	lastTry   time.Time
}

type Status struct {
	Host       string      `json:"host"`
	Port       int         `json:"port"`
	URL        string      `json:"url"`
	SelfSigned bool        `json:"self_signed"`
	Cert       *certs.Info `json:"cert,omitempty"`
	CertError  string      `json:"cert_error,omitempty"`
	LastTry    *time.Time  `json:"last_try,omitempty"`
}

var userRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

var hostRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// Validate checks the settings at startup.
func (s *Site) Validate() error {
	if s.Host != "" && !hostRe.MatchString(s.Host) {
		return fmt.Errorf("--panel-host %q is not a hostname", s.Host)
	}
	if s.Port < 1 || s.Port > 65535 || s.Port == 80 {
		return fmt.Errorf("--panel-port %d cannot serve the panel", s.Port)
	}
	if !filepath.IsAbs(s.Root) || !filepath.IsAbs(s.PHPSocket) {
		return errors.New("--panel-root and --panel-php-socket must be absolute paths")
	}
	if !filepath.IsAbs(s.Dir) || !filepath.IsAbs(s.NginxEtc) || !filepath.IsAbs(s.PIDFile) {
		return errors.New("the panel's nginx paths must be absolute")
	}
	if !userRe.MatchString(s.User) || s.User == "root" || s.User == "www-data" {
		return fmt.Errorf("--panel-user %q: the panel needs an account of its own, not root's or the sites' web server's", s.User)
	}
	return nil
}

func (s *Site) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// certPaths: Let's Encrypt's certificate when one is installed and valid,
// otherwise the self-signed one.
func (s *Site) certPaths() (chain, key string, selfSigned bool, info *certs.Info) {
	if s.Host != "" && s.Certs != nil {
		if i, err := s.Certs.Info(s.Host); err == nil && i != nil && s.now().Before(i.NotAfter) {
			c, k := s.Certs.Paths(s.Host)
			return c, k, false, i
		}
	}
	return filepath.Join(s.SelfDir, "fullchain.pem"), filepath.Join(s.SelfDir, "privkey.pem"), true, nil
}

// ensureSelfSigned writes a self-signed certificate if none is valid for
// another 30 days.
func (s *Site) ensureSelfSigned() error {
	chain := filepath.Join(s.SelfDir, "fullchain.pem")
	if b, err := os.ReadFile(chain); err == nil {
		if blk, _ := pem.Decode(b); blk != nil {
			if c, err := x509.ParseCertificate(blk.Bytes); err == nil && s.now().Add(30*24*time.Hour).Before(c.NotAfter) {
				return nil
			}
		}
	}
	if err := os.MkdirAll(s.SelfDir, 0o700); err != nil {
		return err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	name := s.Host
	if name == "" {
		name = "mycpanel"
	}
	tmpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: name},
		NotBefore: s.now().Add(-time.Hour), NotAfter: s.now().Add(825 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if s.Host != "" {
		tmpl.DNSNames = []string{s.Host}
	}
	tmpl.IPAddresses = localIPs()
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(s.SelfDir, "privkey.pem"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		return err
	}
	return writeAtomic(chain, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
}

func localIPs() []net.IP {
	var out []net.IP
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
			out = append(out, n.IP)
		}
	}
	return out
}

// panelTmpl is the whole configuration of the panel's nginx.
var panelTmpl = template.Must(template.New("panel").Parse(`# managed-by: mycpanel (the panel's own nginx; do not edit: changes are overwritten)
user {{.User}} {{.User}};
worker_processes 2;
pid {{.PIDFile}};
error_log stderr warn;

events {
    worker_connections 1024;
}

http {
    include {{.NginxEtc}}/mime.types;
    default_type application/octet-stream;
    server_tokens off;
    access_log off;
    sendfile on;
    tcp_nopush on;
    keepalive_timeout 65;
    client_body_temp_path {{.Dir}}/tmp/body;
    fastcgi_temp_path {{.Dir}}/tmp/fastcgi;
    proxy_temp_path {{.Dir}}/tmp/proxy;
    uwsgi_temp_path {{.Dir}}/tmp/uwsgi;
    scgi_temp_path {{.Dir}}/tmp/scgi;

    gzip on;
    gzip_vary on;
    gzip_comp_level 5;
    gzip_min_length 1024;
    gzip_types text/css text/plain application/javascript text/javascript application/json image/svg+xml;

    server {
        listen {{.Port}} ssl default_server;
        listen [::]:{{.Port}} ssl default_server;
        http2 on;
        server_name {{if .Host}}{{.Host}}{{else}}_{{end}};

        ssl_certificate {{.Chain}};
        ssl_certificate_key {{.Key}};
        ssl_protocols TLSv1.2 TLSv1.3;
        ssl_prefer_server_ciphers off;
        ssl_session_cache shared:mycpanel_panel:1m;
        ssl_session_tickets off;
        # plain HTTP sent to this port: send the browser to HTTPS
        error_page 497 =301 https://$host:$server_port$request_uri;

        root {{.Root}};
        index index.php;
        client_max_body_size 2048m;
        add_header X-Frame-Options SAMEORIGIN always;
        add_header X-Content-Type-Options nosniff always;
        add_header Referrer-Policy same-origin always;

        location ~ /\.(?!well-known) {
            deny all;
        }
{{- if .ReverbPort}}

        # live updates: Laravel Reverb. "/app/", not "/app": a prefix location
        # would also take the panel's own /apps page and /apple-touch-icon.png
        location /app/ {
            proxy_pass http://127.0.0.1:{{.ReverbPort}};
            proxy_http_version 1.1;
            proxy_set_header Host $host;
            proxy_set_header Upgrade $http_upgrade;
            proxy_set_header Connection "upgrade";
            proxy_read_timeout 3600s;
        }
{{- end}}

        # built assets have a hash in their name: they never change
        location ^~ /build/assets/ {
            add_header X-Content-Type-Options nosniff always;
            add_header Cache-Control "public, max-age=31536000, immutable";
            try_files $uri =404;
        }

        location / {
            try_files $uri $uri/ /index.php?$query_string;
        }

        location ~ \.php$ {
            try_files $uri =404;
            include {{.NginxEtc}}/fastcgi_params;
            fastcgi_param SCRIPT_FILENAME $realpath_root$fastcgi_script_name;
            fastcgi_param DOCUMENT_ROOT $realpath_root;
            fastcgi_param HTTPS on;
            fastcgi_pass unix:{{.PHPSocket}};
            fastcgi_read_timeout 3600s;
        }
    }
}
`))

// The sites' web server only answers for the panel's hostname on port 80.
var nginxTmpl = template.Must(template.New("nginx").Parse(`# managed-by: mycpanel (the panel's hostname on port 80; do not edit: changes are overwritten)
server {
    listen 80;
    listen [::]:80;
    server_name {{.Host}};
{{- if .ACMEWebroot}}

    location ^~ /.well-known/acme-challenge/ {
        root {{.ACMEWebroot}};
        default_type text/plain;
        try_files $uri =404;
    }
{{- end}}

    location / {
        return 301 https://{{.Host}}:{{.Port}}$request_uri;
    }
}
`))

var apacheTmpl = template.Must(template.New("apache").Parse(`# managed-by: mycpanel (the panel's hostname on port 80; do not edit: changes are overwritten)
<VirtualHost *:80>
    ServerName {{.Host}}
{{- if .ACMEWebroot}}
    Alias /.well-known/acme-challenge/ "{{.ACMEWebroot}}/.well-known/acme-challenge/"
    <Directory "{{.ACMEWebroot}}/.well-known/acme-challenge">
        Options None
        AllowOverride None
        ForceType text/plain
        Require all granted
    </Directory>
{{- end}}
    RedirectMatch 301 "^/(?!\.well-known/acme-challenge/)(.*)$" "https://{{.Host}}:{{.Port}}/$1"
</VirtualHost>
`))

func (s *Site) data() map[string]any {
	chain, key, _, _ := s.certPaths()
	d := map[string]any{"Host": s.Host, "Port": s.Port, "Root": s.Root, "PHPSocket": s.PHPSocket, "ReverbPort": s.ReverbPort,
		"Chain": chain, "Key": key, "ACMEWebroot": "", "User": s.User, "Dir": s.Dir, "NginxEtc": s.NginxEtc, "PIDFile": s.PIDFile}
	if s.Certs != nil {
		d["ACMEWebroot"] = s.Certs.WebrootDir()
	}
	return d
}

func render(t *template.Template, data any) (string, error) {
	var b bytes.Buffer
	if err := t.Execute(&b, data); err != nil {
		return "", err
	}
	return b.String(), nil
}

// Render returns the configuration of the panel's nginx for the current
// certificate.
func (s *Site) Render() (string, error) { return render(panelTmpl, s.data()) }

// RenderPort80 returns the sites' web server's vhost for the panel's
// hostname ("" without one).
func (s *Site) RenderPort80() (string, error) {
	if s.Host == "" {
		return "", nil
	}
	if s.Web.Kind == "apache" {
		return render(apacheTmpl, s.data())
	}
	return render(nginxTmpl, s.data())
}

// ConfPath is the panel nginx's configuration.
func (s *Site) ConfPath() string { return filepath.Join(s.Dir, "nginx.conf") }

func (s *Site) paths() (conf, link string) {
	return filepath.Join(s.Web.AvailableDir, confName), filepath.Join(s.Web.EnabledDir, confName)
}

// Ensure writes both configurations for the current certificate, tests them
// and reloads what changed; one its server refuses is put back as it was.
func (s *Site) Ensure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ensure(false)
}

// ensure: reload reloads the panel's nginx even if its configuration did not
// change (a renewed certificate keeps its path).
func (s *Site) ensure(reload bool) error {
	if _, _, self, _ := s.certPaths(); self {
		if err := s.ensureSelfSigned(); err != nil {
			return fmt.Errorf("self-signed certificate: %w", err)
		}
	}
	// first the sites' server: agents before 0.3 served the panel there, so
	// this also frees the panel's port
	if err := s.ensurePort80(); err != nil {
		return err
	}
	config, err := s.Render()
	if err != nil {
		return err
	}
	conf := s.ConfPath()
	old, readErr := os.ReadFile(conf)
	if readErr == nil && string(old) == config {
		if !reload {
			return nil
		}
		return s.systemctl("reload-or-restart", Unit)
	}
	if err := os.MkdirAll(filepath.Join(s.Dir, "tmp"), 0o755); err != nil {
		return err
	}
	if err := writeAtomic(conf, []byte(config), 0o644); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if out, err := s.Run(ctx, "nginx", "-t", "-c", conf); err != nil {
		if readErr == nil {
			writeAtomic(conf, old, 0o644)
		} else {
			os.Remove(conf)
		}
		return fmt.Errorf("the panel's nginx refuses its configuration: %w", describe(out, err))
	}
	return s.systemctl("reload-or-restart", Unit)
}

func describe(out []byte, err error) error {
	msg := strings.TrimSpace(string(out))
	var ee *execx.ExitError
	if errors.As(err, &ee) {
		msg = strings.TrimSpace(msg + " " + ee.Stderr)
	}
	return fmt.Errorf("%w %s", err, msg)
}

func (s *Site) systemctl(args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if out, err := s.Run(ctx, "systemctl", args...); err != nil {
		return fmt.Errorf("systemctl %s: %w", strings.Join(args, " "), describe(out, err))
	}
	return nil
}

// ensurePort80 keeps the sites' web server's vhost for the panel's hostname.
func (s *Site) ensurePort80() error {
	config, err := s.RenderPort80()
	if err != nil {
		return err
	}
	conf, link := s.paths()
	old, readErr := os.ReadFile(conf)
	_, linkErr := os.Lstat(link)
	if config == "" {
		if readErr != nil && linkErr != nil {
			return nil
		}
		os.Remove(link)
		os.Remove(conf)
	} else {
		if readErr == nil && string(old) == config && linkErr == nil {
			return nil
		}
		if err := writeAtomic(conf, []byte(config), 0o644); err != nil {
			return err
		}
		if linkErr != nil {
			if err := os.Symlink(conf, link); err != nil {
				return err
			}
		}
	}
	if err := s.Web.Test(s.Run); err != nil {
		if readErr == nil {
			writeAtomic(conf, old, 0o644)
			if linkErr == nil && config == "" {
				os.Symlink(conf, link)
			}
		} else {
			os.Remove(link)
			os.Remove(conf)
		}
		return err
	}
	_, err = s.Web.Reload(s.Run)
	return err
}

// ObtainCertificate gets (or renews) the Let's Encrypt certificate for the
// panel's hostname over HTTP-01 and switches the panel to it.
func (s *Site) ObtainCertificate(ctx context.Context) (*Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Host == "" {
		return nil, domains.Invalid("the panel has no hostname (--panel-host): it keeps its self-signed certificate")
	}
	if s.Certs == nil {
		return nil, domains.Invalid("HTTPS certificates are not enabled on this agent (--acme-email)")
	}
	if err := s.ensure(false); err != nil { // port 80 must answer the check
		return nil, err
	}
	s.lastTry = s.now()
	if _, err := s.Certs.Obtain(ctx, []string{s.Host}); err != nil {
		s.lastError = err.Error()
		return nil, err
	}
	s.lastError = ""
	if err := s.ensure(true); err != nil {
		return nil, err
	}
	return s.status(), nil
}

// RenewDue gets a certificate when the panel has none from Let's Encrypt
// (at most every 6 hours) or when its own is due. It runs with the sites'
// renewals.
func (s *Site) RenewDue(ctx context.Context) (tried bool, err error) {
	if s.Host == "" || s.Certs == nil {
		return false, nil
	}
	s.mu.Lock()
	_, _, self, info := s.certPaths()
	due := (self && s.now().Sub(s.lastTry) >= 6*time.Hour) || (!self && info != nil && !s.now().Before(info.RenewAt()))
	s.mu.Unlock()
	if !due {
		return false, nil
	}
	_, err = s.ObtainCertificate(ctx)
	return true, err
}

func (s *Site) Status() *Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status()
}

func (s *Site) status() *Status {
	_, _, self, info := s.certPaths()
	host := s.Host
	if host == "" {
		host = "SERVER-IP"
	}
	st := &Status{Host: s.Host, Port: s.Port, URL: "https://" + host + ":" + strconv.Itoa(s.Port) + "/", SelfSigned: self, Cert: info, CertError: s.lastError}
	if s.Port == 443 {
		st.URL = "https://" + host + "/"
	}
	if !s.lastTry.IsZero() {
		t := s.lastTry
		st.LastTry = &t
	}
	return st
}

func writeAtomic(path string, b []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
