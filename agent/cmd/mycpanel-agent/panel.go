package main

import (
	"log"
	"path/filepath"
	"sort"

	"github.com/sadorect/mycpanel/agent/internal/panelsite"
	"github.com/sadorect/mycpanel/agent/internal/server"
)

// setupPanel serves the panel from the hosts' web server on its own port.
func setupPanel(s *server.Server, stateDir, sandbox, host string, port int, root, phpSocket string, reverb int) {
	if phpSocket == "" {
		socks, _ := filepath.Glob("/run/php/php*-fpm.sock")
		sort.Strings(socks)
		if len(socks) == 0 {
			if sandbox == "" {
				log.Fatal("--panel-root: no PHP-FPM socket in /run/php (install php-fpm or pass --panel-php-socket)")
			}
			socks = []string{"/run/php/php8.4-fpm.sock"}
		}
		phpSocket = socks[len(socks)-1]
	}
	p := &panelsite.Site{Host: host, Port: port, Root: root, PHPSocket: phpSocket, ReverbPort: reverb, Web: s.Domains.Web,
		Certs: s.Domains.Certs, SelfDir: filepath.Join(stateDir, "panel-cert"), Run: s.Domains.Run}
	if sandbox != "" {
		root, _ := filepath.Abs(sandbox)
		p.SelfDir = filepath.Join(root, "var/lib/mycpanel/panel-cert")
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
