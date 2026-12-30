package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/deploy"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/server"
)

// setupDeploy publishes sites from Git: the helper runs as the account in
// its slice, so the build commands get the account's limits.
func setupDeploy(s *server.Server, stateDir, sandbox string) {
	exe, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	for _, bin := range []string{"git", "ssh", "ssh-keygen", "ssh-keyscan", "tar"} {
		if _, err := exec.LookPath(bin); err != nil {
			log.Fatalf("--deploy: %s not found (install git, openssh-client and tar)", bin)
		}
	}
	asUser := func(user, home string, maxSec int, argv []string) []string {
		return append([]string{"systemd-run", "--quiet", "--pipe", "--wait", "--collect", "--no-ask-password", "--expand-environment=no",
			"--uid=" + user, "--gid=" + user, "--slice=" + domains.Slice(user), "--working-directory=" + home,
			"--property=RuntimeMaxSec=" + strconv.Itoa(maxSec), "--description=mycpanel deploy for " + user, "--"}, argv...)
	}
	dm := s.Domains
	phpBin := func(v string) (string, error) { return exec.LookPath("php" + v) }
	health := checkSite
	if sandbox != "" {
		// sandbox accounts are not real users, and no web server serves the sites
		asUser = func(_, _ string, _ int, argv []string) []string { return argv }
		health = nil
		phpBin = func(v string) (string, error) {
			if p, err := exec.LookPath("php" + v); err == nil {
				return p, nil
			}
			return exec.LookPath("php")
		}
	} else if _, err := exec.LookPath("systemd-run"); err != nil {
		log.Fatal("--deploy: systemd-run not found")
	}
	m := &deploy.Manager{Sites: dm, Exe: exe, AsUser: asUser, StateDir: filepath.Join(stateDir, "deploys"),
		PHPBin: phpBin, Health: health}
	m.AfterSwitch = func(domain string) []string {
		var warn []string
		if err := dm.ReloadPHP(domain); err != nil {
			warn = append(warn, "reloading PHP-FPM: "+err.Error())
		}
		if s.Apps != nil {
			if _, err := s.Apps.RestartSite(domain); err != nil {
				warn = append(warn, "restarting the site's apps: "+err.Error())
			}
		}
		return warn
	}
	if n := m.Recover(); n > 0 {
		log.Printf("marked %d deploy(s) as interrupted (the agent stopped while they ran)", n)
	}
	s.Deploy = m
	dm.DomainRemoveSteps = chainSteps(dm.DomainRemoveSteps, m.RemovalSteps)
	log.Printf("Git deploys enabled")
}

// checkSite asks the local web server for the site's path: a connection
// error or a 5xx answer fails. HTTPS sites are asked over HTTPS (the
// certificate is not checked: this is the server talking to itself).
func checkSite(ctx context.Context, rec *domains.Record, path string) error {
	scheme, port := "http", "80"
	if rec.HTTPS != nil {
		scheme, port = "https", "443"
	}
	host := rec.Domain
	if rec.Rules != nil && rec.Rules.Canonical == "www" {
		host = "www." + rec.Domain
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
			},
			TLSClientConfig: &tls.Config{ServerName: host, InsecureSkipVerify: true},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+"://"+host+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "mycpanel-deploy-check")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 500 {
		return fmt.Errorf("%s%s answered %s", host, path, resp.Status)
	}
	return nil
}
