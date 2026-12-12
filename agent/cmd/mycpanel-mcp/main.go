// mycpanel-mcp gives AI assistants (Claude Desktop, Claude Code, any MCP
// client) a mycpanel account's sites as tools, through the panel's REST
// API and a panel API token.
//
// Stdio, on your own computer (the assistant starts it):
//
//	MYCPANEL_URL=https://panel.example.com:8443 MYCPANEL_TOKEN='12|mycp_…' mycpanel-mcp
//
// HTTP, for clients that connect to a URL (each request brings its own
// token as "Authorization: Bearer"; put it behind HTTPS):
//
//	mycpanel-mcp --panel https://panel.example.com:8443 --http 127.0.0.1:8765
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/mcp"
)

var version = "dev"

func main() {
	panelURL := flag.String("panel", os.Getenv("MYCPANEL_URL"), "the panel's address, e.g. https://panel.example.com:8443 (or MYCPANEL_URL)")
	httpAddr := flag.String("http", "", "serve MCP over HTTP at host:port (path /mcp) instead of stdio")
	caFile := flag.String("ca-file", os.Getenv("MYCPANEL_CA_FILE"), "trust this PEM certificate for the panel too (a self-signed panel)")
	origins := flag.String("allowed-origins", "", "comma-separated browser origins allowed to call the HTTP endpoint (besides localhost)")
	showVersion := flag.Bool("version", false, "print the version")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	logger := log.New(os.Stderr, "mycpanel-mcp: ", log.LstdFlags)

	u, err := url.Parse(strings.TrimSpace(*panelURL))
	if *panelURL == "" || err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		logger.Fatal("set the panel's address with --panel or MYCPANEL_URL, e.g. https://panel.example.com:8443")
	}
	if u.Scheme == "http" && !isLocal(u.Hostname()) {
		logger.Fatal("the panel's address must use https (the API token would cross the network in clear text)")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if *caFile != "" {
		pem, err := os.ReadFile(*caFile)
		if err != nil {
			logger.Fatal(err)
		}
		pool, _ := x509.SystemCertPool()
		if pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			logger.Fatalf("%s holds no PEM certificate", *caFile)
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	srv := &mcp.Server{
		Panel:   &mcp.Panel{Base: strings.TrimRight(u.String(), "/"), HTTP: &http.Client{Transport: tr}, UA: "mycpanel-mcp/" + version},
		Version: version,
		Logf:    logger.Printf,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *httpAddr == "" {
		token := strings.TrimSpace(os.Getenv("MYCPANEL_TOKEN"))
		if token == "" {
			logger.Print("MYCPANEL_TOKEN is not set: every tool will fail until it is (Settings → API tokens in the panel)")
		}
		if err := srv.ServeStdio(ctx, token, os.Stdin, os.Stdout); err != nil {
			logger.Fatal(err)
		}
		return
	}
	var allowed []string
	for _, o := range strings.Split(*origins, ",") {
		if o = strings.TrimSpace(o); o != "" {
			allowed = append(allowed, o)
		}
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", srv.HTTPHandler(allowed))
	hs := &http.Server{Addr: *httpAddr, Handler: mux, ReadHeaderTimeout: 10 * time.Second, WriteTimeout: 3 * time.Minute}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		hs.Shutdown(sctx)
	}()
	logger.Printf("serving MCP at http://%s/mcp for %s", *httpAddr, srv.Panel.Base)
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Fatal(err)
	}
}

func isLocal(h string) bool {
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}
