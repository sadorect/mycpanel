package mail

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// SpamSettings: rspamd checks every message Postfix receives or sends (as a
// milter, before DKIM signing). Messages scoring JunkScore or more get an
// "X-Spam: Yes" header and land in the mailbox's Junk folder (a Sieve
// script run before the mailbox's own); RejectScore or more are refused.
// Greylisting asks doubtful senders to try again later (real servers do).
type SpamSettings struct {
	Enabled     bool    `json:"enabled"`
	Greylisting bool    `json:"greylisting"`
	JunkScore   float64 `json:"junk_score"`
	RejectScore float64 `json:"reject_score"`
}

const (
	defaultJunkScore   = 6
	defaultRejectScore = 15
	rspamdMilterPort   = 11332
	rspamdService      = "rspamd"
)

// normalize fills in defaults and checks the scores.
func (s SpamSettings) normalize() (SpamSettings, error) {
	if s.JunkScore == 0 {
		s.JunkScore = defaultJunkScore
	}
	if s.RejectScore == 0 {
		s.RejectScore = defaultRejectScore
	}
	if s.JunkScore < 1 || s.JunkScore > 50 || s.RejectScore < 2 || s.RejectScore > 100 {
		return s, domains.Invalid("spam scores: Junk at 1-50, refuse at 2-100")
	}
	if s.RejectScore <= s.JunkScore {
		return s, domains.Invalid("the score that refuses a message must be above the one that files it as Junk")
	}
	return s, nil
}

func score(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// rspamdFiles are the files mycpanel keeps in rspamd's local.d (nil content:
// the file is removed). Only what differs from rspamd's defaults is set.
func (m *Manager) rspamdFiles(s Setup) map[string]string {
	names := []string{"redis.conf", "actions.conf", "greylist.conf", "classifier-bayes.conf", "milter_headers.conf", "dkim_signing.conf"}
	out := map[string]string{}
	if !s.Spam.Enabled {
		for _, n := range names {
			out[n] = ""
		}
		for n := range m.limitFiles(s) {
			out[n] = ""
		}
		return out
	}
	head := "# " + marker + " (do not edit: changes are overwritten)\n"
	greylist := "null"
	if s.Spam.Greylisting {
		greylist = score(greylistScore(s.Spam))
	}
	out["redis.conf"] = head + fmt.Sprintf("servers = %q;\n", m.redisAddr())
	out["actions.conf"] = head + fmt.Sprintf("reject = %s;\nadd_header = %s;\ngreylist = %s;\nrewrite_subject = null;\n", score(s.Spam.RejectScore), score(s.Spam.JunkScore), greylist)
	out["greylist.conf"] = head + fmt.Sprintf("enabled = %t;\n", s.Spam.Greylisting)
	// learn from clear cases (Bayes statistics in Redis)
	out["classifier-bayes.conf"] = head + "backend = \"redis\";\nautolearn = true;\n"
	// the score bar and authentication results for incoming mail
	out["milter_headers.conf"] = head + "use = [\"x-spamd-bar\", \"authentication-results\"];\nskip_local = false;\nskip_authenticated = true;\n"
	// OpenDKIM signs: rspamd must not sign a second time
	out["dkim_signing.conf"] = head + "enabled = false;\n"
	for n, c := range m.limitFiles(s) {
		out[n] = c
	}
	return out
}

// greylistScore sits between "no action" and Junk.
func greylistScore(s SpamSettings) float64 {
	g := s.JunkScore - 2
	if g < 1 {
		g = s.JunkScore / 2
	}
	return g
}

func (m *Manager) redisAddr() string {
	if m.RedisAddr != "" {
		return m.RedisAddr
	}
	return "127.0.0.1:6379"
}

// redisReachable checks rspamd's Redis (greylisting, statistics and the
// sending limits keep their data there).
func (m *Manager) redisReachable() error {
	if m.RedisPing != nil {
		return m.RedisPing()
	}
	c, err := net.DialTimeout("tcp", m.redisAddr(), 3*time.Second)
	if err != nil {
		return err
	}
	return c.Close()
}

func (m *Manager) milters(s Setup) string {
	dkim := "inet:127.0.0.1:" + strconv.Itoa(dkimPort)
	if s.Spam.Enabled {
		return "inet:127.0.0.1:" + strconv.Itoa(rspamdMilterPort) + ", " + dkim
	}
	return dkim
}

func (m *Manager) rspamdLocal(name string) string { return filepath.Join(m.RspamdDir, "local.d", name) }

// spamChecks refuses spam filtering when rspamd or Redis is missing.
func (m *Manager) spamChecks(s Setup) error {
	if !s.Spam.Enabled {
		return nil
	}
	if m.RspamdDir == "" {
		return domains.Invalid("spam filtering is not available on this agent")
	}
	if _, err := os.Stat(filepath.Join(m.RspamdDir, "rspamd.conf")); err != nil {
		return domains.Invalid("rspamd is not installed (package rspamd)")
	}
	if err := m.redisReachable(); err != nil {
		return domains.Invalid("Redis is not reachable at " + m.redisAddr() + " (package redis-server; rspamd keeps greylisting, statistics and sending limits there): " + err.Error())
	}
	return nil
}

// spamSteps writes rspamd's files (refusing files that are not ours),
// tests the configuration and restarts or stops rspamd.
func (m *Manager) spamSteps(old, ns Setup) ([]mutate.Step, error) {
	if m.RspamdDir == "" {
		return nil, nil
	}
	var steps []mutate.Step
	changed := false
	files := m.rspamdFiles(ns)
	for _, name := range sortedKeys(files) {
		p, content := m.rspamdLocal(name), files[name]
		cur, err := os.ReadFile(p)
		if err == nil && !strings.Contains(firstLine(string(cur)), marker) {
			if content == "" {
				continue // not ours, and we do not want one: leave it
			}
			return nil, domains.Conflict(p + " exists and was not written by mycpanel; refusing to overwrite it")
		}
		if content == "" {
			if err != nil {
				continue
			}
			old := cur
			steps = append(steps, mutate.Step{Desc: "remove " + p, Do: func() error { return removeIfExists(p) }, Undo: func() error { return writeAtomic(p, old, 0o644) }})
			changed = true
			continue
		}
		if s, ok := fileStep("write rspamd settings "+p, p, content, 0o644, nil); ok {
			steps = append(steps, s)
			changed = true
		}
	}
	// the sending limits script: written by the shared sync steps (it
	// lists the mail domains), removed here
	if ns.Spam.Enabled {
		if err := m.limitScriptConflict(); err != nil {
			return nil, err
		}
		all, err := m.Domains()
		if err != nil {
			return nil, err
		}
		if cur, err := os.ReadFile(m.limitScriptPath()); err != nil || string(cur) != m.renderLimits(ns, all) {
			changed = true
		}
	} else if st, ok := m.limitScriptRemove(); ok {
		steps = append(steps, st)
		changed = true
	}
	switch {
	case ns.Spam.Enabled && (changed || !old.Spam.Enabled):
		steps = append(steps,
			m.test("check rspamd's configuration (rspamadm configtest)", m.RspamdTest, "rspamd"),
			mutate.Step{Desc: "restart rspamd and enable it at boot", Do: func() error {
				if err := m.systemctl("enable", "--", rspamdService+".service"); err != nil {
					return err
				}
				return m.systemctl("restart", "--", rspamdService+".service")
			}})
	case !ns.Spam.Enabled && old.Spam.Enabled:
		steps = append(steps, mutate.Step{Desc: "stop rspamd and disable it at boot", Do: func() error {
			return m.systemctl("disable", "--now", "--", rspamdService+".service")
		}, Undo: func() error { return m.systemctl("enable", "--now", "--", rspamdService+".service") }})
	}
	return steps, nil
}

// ---- Sieve: the script run before each mailbox's own ----

// sieveOn reports whether Dovecot's Sieve plugin (Pigeonhole) is installed.
func (m *Manager) sieveOn() bool {
	if m.SievePlugin == "" {
		return false
	}
	_, err := os.Stat(m.SievePlugin)
	return err == nil
}

func (m *Manager) beforeScript() string { return filepath.Join(m.SieveDir, "before.sieve") }

// beforeSieve files spam (as rspamd marks it) into Junk; nothing else runs
// for it, so filters and vacation replies never answer spam.
const beforeSieve = `# ` + marker + ` (do not edit: changes are overwritten)
require ["fileinto", "mailbox"];
if header :is "X-Spam" "Yes" {
  fileinto :create "Junk";
  stop;
}
`

// sieveSteps writes and compiles the script run before every mailbox's own.
func (m *Manager) sieveSteps() []mutate.Step {
	if !m.sieveOn() {
		return nil
	}
	p := m.beforeScript()
	s, ok := fileStep("write the Sieve script that files spam into Junk "+p, p, beforeSieve, 0o644, nil)
	if !ok {
		return nil
	}
	steps := []mutate.Step{s}
	if len(m.Sievec) > 0 {
		// compiled once as root: mailboxes cannot write here
		steps = append(steps, m.test("compile it (sievec)", append(append([]string{}, m.Sievec...), p), "sievec"))
	}
	return steps
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}
