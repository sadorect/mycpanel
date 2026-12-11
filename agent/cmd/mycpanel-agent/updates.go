package main

import (
	"context"
	"encoding/base64"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/execx"
	"github.com/sadorect/mycpanel/agent/internal/server"
	"github.com/sadorect/mycpanel/agent/internal/update"
)

// releasePubKey is the release signing key (base64 of its PEM), set at
// build time by build-release.sh: -ldflags "-X main.releasePubKey=...".
var releasePubKey string

// setupUpdates lets the agent install new releases. --update-pubkey
// overrides the built-in key (for test releases).
func setupUpdates(s *server.Server, stateDir, sandbox, api, pubFile string) *update.Manager {
	var pemBytes []byte
	switch {
	case pubFile != "":
		b, err := os.ReadFile(pubFile)
		if err != nil {
			log.Fatalf("--update-pubkey: %v", err)
		}
		pemBytes = b
	case releasePubKey != "":
		b, err := base64.StdEncoding.DecodeString(releasePubKey)
		if err != nil {
			log.Fatalf("built-in release key: %v", err)
		}
		pemBytes = b
	}
	m := &update.Manager{StateDir: stateDir, API: api, Current: server.Version, Arch: runtime.GOARCH, Run: execx.Exec}
	if pemBytes != nil {
		k, err := update.ParsePublicKey(pemBytes)
		if err != nil {
			log.Fatalf("release key: %v", err)
		}
		m.PubKey = k
	}
	if sandbox != "" {
		root, _ := filepath.Abs(sandbox)
		m.StateDir = filepath.Join(root, "var/lib/mycpanel")
		// the installer is not run: the update "finishes" at once
		m.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			log.Printf("sandbox: simulated %s %s", name, strings.Join(args, " "))
			if name == "systemd-run" {
				r := update.ReadRun(m.RunPath())
				if r != nil {
					b := "state=done\nfrom=" + r.From + "\nto=" + r.To + "\nstarted=" + r.Started.UTC().Format(time.RFC3339) +
						"\nfinished=" + time.Now().UTC().Format(time.RFC3339) + "\nmessage=sandbox: the installer was not run\n"
					_ = os.WriteFile(m.RunPath(), []byte(b), 0o600)
				}
				return nil, nil
			}
			return []byte("inactive\n"), nil
		}
	}
	s.Updates = m
	if m.PubKey == nil {
		log.Printf("updates: no release key in this build: updates can be listed, not installed (--update-pubkey FILE)")
	} else {
		log.Printf("updates enabled (%s, channel %s, automatic: %v)", api, m.Settings().Channel, m.Settings().Auto)
	}
	return m
}
