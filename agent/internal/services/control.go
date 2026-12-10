package services

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/execx"
)

// Actions a unit may get. What a unit allows is its Policy; reload also
// needs systemd to say the unit can reload (CanReload).
var actions = map[string]bool{"start": true, "stop": true, "restart": true, "reload": true}

// Policy says what may be done to a unit and how to check it first.
type Policy struct {
	Actions []string `json:"actions"`
	// Test is run before start/restart/reload; a failure stops the action
	// (a restart with a broken config would take the service down).
	Test []string `json:"test,omitempty"`
	// Critical: stopping it takes sites offline, so the panel asks for the
	// unit name to be typed.
	Critical bool   `json:"critical"`
	Note     string `json:"note,omitempty"`
}

var (
	phpFPMRe     = regexp.MustCompile(`^php([0-9]\.[0-9]{1,2})-fpm$`)
	accountFPMRe = regexp.MustCompile(`^mycpanel-php([0-9]\.[0-9]{1,2})@([a-z][a-z0-9]{2,15})$`)
)

// AccountFPMConfDir is where the accounts' PHP-FPM masters are configured
// (each tested before a start, restart or reload).
var AccountFPMConfDir = "/etc/mycpanel/php-fpm"

// DKIMConf is the configuration of mycpanel's OpenDKIM service.
var DKIMConf = "/etc/mycpanel/opendkim/opendkim.conf"

// PolicyFor is the built-in policy. SSH may only be reloaded after sshd -t:
// stopping or restarting it is how an administrator locks themselves out.
// The agent itself is never controllable from the API it serves.
func PolicyFor(unit string) Policy {
	all := []string{"start", "stop", "restart", "reload"}
	switch {
	case unit == "mycpanel-agent":
		return Policy{Actions: []string{}, Note: "the agent cannot control itself"}
	case unit == "ssh" || unit == "sshd":
		return Policy{Actions: []string{"reload"}, Test: []string{"sshd", "-t"}, Note: "SSH can only be reloaded (after sshd -t): stopping or restarting it could lock you out"}
	case unit == "nginx":
		return Policy{Actions: all, Test: []string{"nginx", "-t"}, Critical: true}
	case unit == "apache2" || unit == "httpd":
		return Policy{Actions: all, Test: []string{"apache2ctl", "configtest"}, Critical: true}
	case phpFPMRe.MatchString(unit):
		v := phpFPMRe.FindStringSubmatch(unit)[1]
		return Policy{Actions: all, Test: []string{"php-fpm" + v, "-t"}, Critical: true}
	case accountFPMRe.MatchString(unit):
		m := accountFPMRe.FindStringSubmatch(unit)
		return Policy{Actions: all, Test: []string{"php-fpm" + m[1], "-t", "-y", AccountFPMConfDir + "/" + m[1] + "/" + m[2] + ".conf"}, Critical: true}
	case unit == "mysql" || unit == "mariadb" || unit == "postgresql" || strings.HasPrefix(unit, "postgresql@"):
		return Policy{Actions: all, Critical: true}
	case unit == "postfix":
		return Policy{Actions: all, Test: []string{"postfix", "check"}, Critical: true, Note: "stopped, no mail is received or sent"}
	case unit == "dovecot":
		return Policy{Actions: all, Test: []string{"doveconf", "-n"}, Critical: true, Note: "stopped, mail is not delivered to mailboxes and nobody can read it"}
	case unit == "named" || unit == "bind9":
		return Policy{Actions: all, Test: []string{"named-checkconf"}, Critical: true, Note: "stopped, the zones hosted here stop answering"}
	case unit == "mycpanel-opendkim":
		return Policy{Actions: all, Test: []string{"opendkim", "-n", "-x", DKIMConf}, Note: "stopped, outgoing mail is sent unsigned"}
	}
	return Policy{Actions: all}
}

func (p Policy) allows(a string) bool {
	for _, x := range p.Actions {
		if x == a {
			return true
		}
	}
	return false
}

// Detail is a unit's status with what the panel may do to it.
type Detail struct {
	Name        string    `json:"name"`
	Active      string    `json:"active"`
	Sub         string    `json:"sub,omitempty"`
	Enabled     string    `json:"enabled,omitempty"` // enabled, disabled, static...
	Since       time.Time `json:"since,omitempty"`
	MainPID     int       `json:"main_pid,omitempty"`
	MemoryBytes int64     `json:"memory_bytes,omitempty"`
	CanReload   bool      `json:"can_reload"`
	Policy      Policy    `json:"policy"`
	Exists      bool      `json:"exists"`
}

// Show reads one unit's properties from systemctl show.
func (m *Manager) Show(name string) (*Detail, error) {
	if !m.allowed(name) {
		return nil, ErrNotAllowed
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, _ := m.Run(ctx, "systemctl", "show", "--property=ActiveState,SubState,UnitFileState,ActiveEnterTimestamp,MainPID,MemoryCurrent,CanReload,LoadState", "--", name+".service")
	props := map[string]string{}
	for _, l := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			props[k] = strings.TrimSpace(v)
		}
	}
	d := &Detail{Name: name, Active: props["ActiveState"], Sub: props["SubState"], Enabled: props["UnitFileState"],
		CanReload: props["CanReload"] == "yes", Policy: PolicyFor(name), Exists: props["LoadState"] == "loaded"}
	if d.Active == "" {
		d.Active = "unknown"
	}
	fmt.Sscan(props["MainPID"], &d.MainPID)
	fmt.Sscan(props["MemoryCurrent"], &d.MemoryBytes) // "[not set]" leaves 0
	if t, err := time.Parse("Mon 2006-01-02 15:04:05 MST", props["ActiveEnterTimestamp"]); err == nil {
		d.Since = t.UTC()
	}
	if !d.CanReload {
		var keep []string
		for _, a := range d.Policy.Actions {
			if a != "reload" {
				keep = append(keep, a)
			}
		}
		d.Policy.Actions = append([]string{}, keep...)
	}
	return d, nil
}

// Details lists every allowlisted unit that exists on this host.
func (m *Manager) Details() ([]Detail, error) {
	out := []Detail{}
	for _, n := range m.Names() {
		d, err := m.Show(n)
		if err != nil {
			return nil, err
		}
		if d.Exists {
			out = append(out, *d)
		}
	}
	return out, nil
}

type ActionSpec struct {
	Name   string `json:"name"`
	Action string `json:"action"`
	DryRun bool   `json:"dry_run"`
}

type ActionResult struct {
	Name   string   `json:"name"`
	Action string   `json:"action"`
	Status string   `json:"status"` // planned | done
	Steps  []string `json:"steps"`
	Impact []string `json:"impact,omitempty"`
	Active string   `json:"active,omitempty"`
}

// ActionError is a refused or failed action, with the evidence an admin
// needs: the config test's output, or the unit's last journal lines.
type ActionError struct {
	Status  int // HTTP status: 400 refused, 422 config test failed, 500 the unit failed
	Msg     string
	Output  string
	Journal []string
}

func (e *ActionError) Error() string { return e.Msg }

var actMu sync.Mutex

// Act runs start/stop/restart/reload with the unit's policy: config test
// first, then systemctl, then a check that the unit reached the expected
// state (a restart that leaves it failed is reported with its journal).
func (m *Manager) Act(spec ActionSpec) (*ActionResult, error) {
	if !m.allowed(spec.Name) {
		return nil, ErrNotAllowed
	}
	if !actions[spec.Action] {
		return nil, &ActionError{Status: 400, Msg: fmt.Sprintf("unknown action %q (start, stop, restart, reload)", spec.Action)}
	}
	d, err := m.Show(spec.Name)
	if err != nil {
		return nil, err
	}
	if !d.Exists {
		return nil, &ActionError{Status: 400, Msg: spec.Name + " is not installed on this server"}
	}
	if !d.Policy.allows(spec.Action) {
		msg := spec.Action + " is not allowed for " + spec.Name
		if spec.Action == "reload" && !d.CanReload && PolicyFor(spec.Name).allows("reload") {
			msg = spec.Name + " does not support reload; use restart"
		} else if d.Policy.Note != "" {
			msg += ": " + d.Policy.Note
		}
		return nil, &ActionError{Status: 400, Msg: msg}
	}
	res := &ActionResult{Name: spec.Name, Action: spec.Action, Status: "planned"}
	if m.Impact != nil && (spec.Action == "stop" || spec.Action == "restart") {
		res.Impact = m.Impact(spec.Name, spec.Action)
	}
	test := d.Policy.Test
	if len(test) > 0 && spec.Action != "stop" {
		res.Steps = append(res.Steps, "check the configuration ("+strings.Join(test, " ")+"); stop here if it fails")
	}
	res.Steps = append(res.Steps, "systemctl "+spec.Action+" "+spec.Name+".service")
	want := "active"
	if spec.Action == "stop" {
		want = "inactive"
	}
	res.Steps = append(res.Steps, "confirm "+spec.Name+" is "+want+" (up to 15 s)")
	if spec.DryRun {
		return res, nil
	}

	actMu.Lock()
	defer actMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if len(test) > 0 && spec.Action != "stop" {
		if out, err := m.Run(ctx, test[0], test[1:]...); err != nil {
			return nil, &ActionError{Status: 422, Msg: "the configuration test failed; " + spec.Name + " was not touched", Output: strings.TrimSpace(string(out) + "\n" + stderrOf(err))}
		}
	}
	if _, err := m.Run(ctx, "systemctl", spec.Action, "--", spec.Name+".service"); err != nil {
		return nil, m.failed(spec, "systemctl "+spec.Action+" failed: "+strings.TrimSpace(stderrOf(err)))
	}
	state := ""
	for i := 0; i < 30; i++ {
		out, _ := m.Run(ctx, "systemctl", "is-active", "--", spec.Name+".service")
		state = strings.TrimSpace(string(out))
		if state == want || (want == "inactive" && state == "failed") || state == "failed" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if state != want && !(want == "inactive" && state == "failed") {
		return nil, m.failed(spec, fmt.Sprintf("%s is %q after %s, expected %q", spec.Name, state, spec.Action, want))
	}
	res.Status, res.Active = "done", state
	return res, nil
}

func (m *Manager) failed(spec ActionSpec, msg string) error {
	lines, _ := m.Logs(spec.Name, 20, -1, "")
	return &ActionError{Status: 500, Msg: msg, Journal: lines}
}

func stderrOf(err error) string {
	var ee *execx.ExitError
	if errors.As(err, &ee) {
		return ee.Stderr
	}
	return err.Error()
}
