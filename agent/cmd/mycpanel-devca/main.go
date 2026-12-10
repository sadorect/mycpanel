// mycpanel-devca is a throwaway ACME certificate authority for local
// development and end-to-end tests of HTTPS (agent --sandbox together with
// --acme-directory and --acme-ca-roots). It really fetches HTTP-01 tokens,
// but certificates it issues are trusted by nothing except what you point
// at its root. Never expose it.
package main

import (
	"crypto/tls"
	"flag"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/certs/acmetest"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:14000", "address for the ACME directory (HTTPS)")
	httpAddr := flag.String("http-addr", "", "host:port to fetch HTTP-01 challenges from (Host header = domain); empty = <domain>:80")
	rootOut := flag.String("root-out", "devca-root.pem", "write the CA root certificate here (pass it to the agent's --acme-ca-roots)")
	lifetime := flag.Duration("lifetime", 90*24*time.Hour, "lifetime of issued certificates")
	flag.Parse()

	ca, err := acmetest.New()
	if err != nil {
		log.Fatal(err)
	}
	ca.HTTPAddr, ca.Lifetime, ca.BaseURL = *httpAddr, *lifetime, "https://"+*listen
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

func logged(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("%s %s", r.Method, r.URL.Path)
		h.ServeHTTP(w, r)
	})
}
