package main

import (
	"log"
	"path/filepath"

	"github.com/sadorect/mycpanel/agent/internal/panelsite"
	"github.com/sadorect/mycpanel/agent/internal/server"
)

// setupPanel serves the panel with its own nginx, on its own port and as its own account.
func setupPanel(s *server.Server, stateDir, sandbox, host string, port int, root, phpSocket, user string, reverb int) {
	if phpSocket == "" {
		phpSocket = "/run/mycpanel-panel/php-fpm.sock"
	}
	p := &panelsite.Site{Host: host, Port: port, Root: root, PHPSocket: phpSocket, ReverbPort: reverb, User: user,
		Dir: filepath.Join(stateDir, "panel-web"), NginxEtc: "/etc/nginx", PIDFile: filepath.Join(stateDir, "panel-web", "nginx.pid"), Web: s.Domains.Web,
		Certs: s.Domains.Certs, SelfDir: filepath.Join(stateDir, "panel-cert"), Run: s.Domains.Run}
	if sandbox != "" {
		root, _ := filepath.Abs(sandbox)
		p.SelfDir = filepath.Join(root, "var/lib/mycpanel/panel-cert")
		p.Dir = filepath.Join(root, "var/lib/mycpanel/panel-web")
		p.PIDFile = filepath.Join(p.Dir, "nginx.pid")
	}
	if err := p.Validate(); err != nil {
		log.Fatal(err)
	}
	if err := p.Ensure(); err != nil {
		// the agent stays up: the panel page says what is wrong once it is reachable
		log.Printf("serving the panel FAILED: %v", err)
	}
	s.Panel = p
	st := p.Status()
	log.Printf("serving the panel at %s (certificate: %s)", st.URL, map[bool]string{true: "self-signed until Let's Encrypt's is obtained", false: "Let's Encrypt"}[st.SelfSigned])
}
