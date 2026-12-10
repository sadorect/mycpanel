// mycpanel-devca is a throwaway ACME certificate authority for local
// development and end-to-end tests of HTTPS (agent --sandbox together with
// --acme-directory and --acme-ca-roots). It really fetches HTTP-01 tokens
// and looks up DNS-01 records (from a DNS server, or straight from the zone
// files of a sandboxed agent, which has no BIND running), but certificates it issues are trusted by nothing except what you point
// at its root. Never expose it.
package main

import (
	"crypto/tls"
	"flag"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/certs/acmetest"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:14000", "address for the ACME directory (HTTPS)")
	httpAddr := flag.String("http-addr", "", "host:port to fetch HTTP-01 challenges from (Host header = domain); empty = <domain>:80")
	rootOut := flag.String("root-out", "devca-root.pem", "write the CA root certificate here (pass it to the agent's --acme-ca-roots)")
	dnsAddr := flag.String("dns-addr", "", "DNS server (host:port) to look up DNS-01 records at; empty = the system resolver")
	zoneDir := flag.String("zone-dir", "", "read DNS-01 records from the zone files in this directory instead of DNS (the sandboxed agent's zones)")
	lifetime := flag.Duration("lifetime", 90*24*time.Hour, "lifetime of issued certificates")
	flag.Parse()

	ca, err := acmetest.New()
	if err != nil {
		log.Fatal(err)
	}
	ca.HTTPAddr, ca.Lifetime, ca.BaseURL, ca.DNSAddr = *httpAddr, *lifetime, "https://"+*listen, *dnsAddr
	if *zoneDir != "" {
		dir := *zoneDir
		ca.LookupTXT = func(name string) ([]string, error) { return zoneTXT(dir, name) }
	}
	if err := os.WriteFile(*rootOut, ca.RootPEM(), 0o644); err != nil {
		log.Fatal(err)
	}
	cert, err := ca.ServerCert(*listen)
	if err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{Addr: *listen, Handler: logged(ca.Handler()), TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
		ReadHeaderTimeout: 10 * time.Second}
	log.Printf("dev CA: directory https://%s/dir, root in %s", *listen, *rootOut)
	log.Fatal(srv.ListenAndServeTLS("", ""))
}

var quoted = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)

// zoneTXT finds TXT records for name in the zone files of dir (the format
// the agent writes: one record per line, names relative to $ORIGIN).
func zoneTXT(dir, name string) ([]string, error) {
	files, _ := filepath.Glob(filepath.Join(dir, "*.zone"))
	var out []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		origin := ""
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "$ORIGIN ") {
				origin = strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(line, "$ORIGIN ")), ".")
				continue
			}
			fields := strings.Split(line, "\t")
			if len(fields) < 5 || fields[3] != "TXT" {
				continue
			}
			full := fields[0] + "." + origin
			if fields[0] == "@" {
				full = origin
			}
			if full != name {
				continue
			}
			var v strings.Builder
			for _, m := range quoted.FindAllStringSubmatch(fields[4], -1) {
				v.WriteString(m[1])
			}
			out = append(out, v.String())
		}
	}
	return out, nil
}

func logged(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("%s %s", r.Method, r.URL.Path)
		h.ServeHTTP(w, r)
	})
}
