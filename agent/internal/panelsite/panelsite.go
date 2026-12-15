// Package panelsite serves the panel itself: a vhost of the host's web
// server on its own port (8443 by default) with TLS, plus, when it has a
// hostname, a port-80 server for that name that answers Let's Encrypt's
// HTTP-01 checks and redirects to the panel. The certificate is Let's
// Encrypt's when it can be had and a self-signed one until then; it is
// renewed with the sites' certificates. /app is passed to the panel's
// Reverb (live updates).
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
	"sync"
	"text/template"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/certs"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
)

const confName = "mycpanel-panel.conf"

type Site struct {
	Host       string // panel.example.com; "" = reached by IP address only
	Port       int    // 8443
	Root       string // the panel's public/ folder
	PHPSocket  string // PHP-FPM socket the panel runs on
	ReverbPort int    // 127.0.0.1 port of the panel's Reverb (0 = none)
	Web        *domains.WebServer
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

var tmplFuncs = template.FuncMap{"q": strconv.Quote}

var nginxTmpl = template.Must(template.New("nginx").Funcs(tmplFuncs).Parse(`# managed-by: mycpanel (the panel itself; do not edit: changes are overwritten)
{{- if .Host}}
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
{{- end}}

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

    location / {
        try_files $uri $uri/ /index.php?$query_string;
    }

    location ~ \.php$ {
        try_files $uri =404;
        include fastcgi_params;
        fastcgi_param SCRIPT_FILENAME $realpath_root$fastcgi_script_name;
        fastcgi_param DOCUMENT_ROOT $realpath_root;
        fastcgi_param HTTPS on;
        fastcgi_pass unix:{{.PHPSocket}};
        fastcgi_read_timeout 3600s;
    }

    location ~ /\.(?!well-known) {
        deny all;
    }
}
`))

var apacheTmpl = template.Must(template.New("apache").Funcs(tmplFuncs).Parse(`# managed-by: mycpanel (the panel itself; do not edit: changes are overwritten)
{{- if ne .Port 443}}
Listen {{.Port}}
{{- end}}
{{- if .Host}}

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
{{- end}}

<VirtualHost *:{{.Port}}>
    ServerName {{if .Host}}{{.Host}}{{else}}mycpanel{{end}}
    SSLEngine on
    SSLCertificateFile "{{.Chain}}"
    SSLCertificateKeyFile "{{.Key}}"
    SSLProtocol -all +TLSv1.2 +TLSv1.3
    SSLSessionTickets off
    <IfModule mod_http2.c>
        Protocols h2 http/1.1
    </IfModule>

    DocumentRoot "{{.Root}}"
    LimitRequestBody 0
    Header always set X-Frame-Options SAMEORIGIN
    Header always set X-Content-Type-Options nosniff
    Header always set Referrer-Policy same-origin
{{- if .ReverbPort}}

    # live updates: Laravel Reverb
    ProxyPassMatch "^(/app(?:/.*)?)$" "http://127.0.0.1:{{.ReverbPort}}$1" upgrade=websocket
{{- end}}

    <Directory "{{.Root}}">
        Options -Indexes +FollowSymLinks
        AllowOverride All
        DirectoryIndex index.php
        FallbackResource /index.php
        Require all granted
    </Directory>
    <FilesMatch "\.php$">
        <If "-f %{REQUEST_FILENAME}">
            SetHandler "proxy:unix:{{.PHPSocket}}|fcgi://localhost"
        </If>
    </FilesMatch>
    ProxyTimeout 3600
    <FilesMatch "^\.">
        Require all denied
    </FilesMatch>
</VirtualHost>
`))

// Render returns the vhost for the current certificate.
func (s *Site) Render() (string, error) {
	chain, key, _, _ := s.certPaths()
	data := map[string]any{"Host": s.Host, "Port": s.Port, "Root": s.Root, "PHPSocket": s.PHPSocket, "ReverbPort": s.ReverbPort,
		"Chain": chain, "Key": key, "ACMEWebroot": ""}
	if s.Certs != nil {
		data["ACMEWebroot"] = s.Certs.WebrootDir()
	}
	t := nginxTmpl
	if s.Web.Kind == "apache" {
		t = apacheTmpl
	}
	var b bytes.Buffer
	if err := t.Execute(&b, data); err != nil {
		return "", err
	}
	return b.String(), nil
}

func (s *Site) paths() (conf, link string) {
	return filepath.Join(s.Web.AvailableDir, confName), filepath.Join(s.Web.EnabledDir, confName)
}

// Ensure writes the panel's vhost for the current certificate, tests the
// web server's configuration and reloads it; a config the server refuses
// is put back as it was.
func (s *Site) Ensure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ensure()
}

func (s *Site) ensure() error {
	if _, _, self, _ := s.certPaths(); self {
		if err := s.ensureSelfSigned(); err != nil {
			return fmt.Errorf("self-signed certificate: %w", err)
		}
	}
	config, err := s.Render()
	if err != nil {
		return err
	}
	conf, link := s.paths()
	old, readErr := os.ReadFile(conf)
	if readErr == nil && string(old) == config {
		if _, err := os.Lstat(link); err == nil {
			return nil
		}
	}
	if err := writeAtomic(conf, []byte(config), 0o644); err != nil {
		return err
	}
	if _, err := os.Lstat(link); err != nil {
		if err := os.Symlink(conf, link); err != nil {
			return err
		}
	}
	if err := s.Web.Test(s.Run); err != nil {
		if readErr == nil {
			writeAtomic(conf, old, 0o644)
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
	if err := s.ensure(); err != nil { // port 80 must answer the check
		return nil, err
	}
	s.lastTry = s.now()
	if _, err := s.Certs.Obtain(ctx, []string{s.Host}); err != nil {
		s.lastError = err.Error()
		return nil, err
	}
	s.lastError = ""
	if err := s.ensure(); err != nil {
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
