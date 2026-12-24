// Package server exposes the agent's closed set of operations as JSON over a
// Unix domain socket. Callers are authenticated by kernel-verified peer uid
// (SO_PEERCRED); there is no generic "run command" endpoint.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/sadorect/mycpanel/agent/internal/backup"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/apps"
	"github.com/sadorect/mycpanel/agent/internal/audit"
	"github.com/sadorect/mycpanel/agent/internal/certs"
	"github.com/sadorect/mycpanel/agent/internal/cron"
	"github.com/sadorect/mycpanel/agent/internal/databases"
	"github.com/sadorect/mycpanel/agent/internal/deploy"
	"github.com/sadorect/mycpanel/agent/internal/dns"
	"github.com/sadorect/mycpanel/agent/internal/dnsprov"
	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
	"github.com/sadorect/mycpanel/agent/internal/files"
	"github.com/sadorect/mycpanel/agent/internal/firewall"
	"github.com/sadorect/mycpanel/agent/internal/limits"
	"github.com/sadorect/mycpanel/agent/internal/mail"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
	"github.com/sadorect/mycpanel/agent/internal/panelsite"
	"github.com/sadorect/mycpanel/agent/internal/processes"
	"github.com/sadorect/mycpanel/agent/internal/services"
	"github.com/sadorect/mycpanel/agent/internal/sftp"
	"github.com/sadorect/mycpanel/agent/internal/sitelogs"
	"github.com/sadorect/mycpanel/agent/internal/sysinfo"
	"github.com/sadorect/mycpanel/agent/internal/update"
	"github.com/sadorect/mycpanel/agent/internal/vimport"
	"github.com/sadorect/mycpanel/agent/internal/wordpress"
)

const Version = "0.3.1"

type ctxKey struct{}

type Server struct {
	Sys   *sysinfo.Collector
	Procs *processes.Lister
	// Domains is nil when domain management is disabled.
	Domains *domains.Manager
	// Databases is nil when database management is disabled.
	Databases *databases.Manager
	// SFTP is nil when SFTP management is disabled.
	SFTP *sftp.Manager
	// Cron is nil when cron management is disabled.
	Cron *cron.Manager
	// Backups is nil when backups are disabled.
	Backups *backup.Manager
	// Limits is nil when resource limits are disabled.
	Limits *limits.Manager
	// Files is nil when the file manager is disabled.
	Files *files.Manager
	// Imports is nil when Virtualmin import is disabled.
	Imports *vimport.Manager
	// DNS is nil when DNS hosting is disabled.
	DNS *dns.Manager
	// Firewall manages nftables rules and fail2ban (nil without --firewall).
	Firewall *firewall.Manager
	// Apps runs sites' long-running processes (nil without --apps).
	Apps *apps.Manager
	// Panel serves the panel itself (nil without --panel-root).
	Panel *panelsite.Site
	// WordPress installs WordPress into empty sites (nil without --files).
	WordPress *wordpress.Installer
	// Deploy publishes sites from Git repositories (nil without --deploy).
	Deploy *deploy.Manager
	// Stats are sites' visitor statistics (nil without --webserver).
	Stats *sitelogs.Stats
	// Updates installs new releases (nil without --updates).
	Updates *update.Manager
	// DNSProviders routes DNS-01 challenges (provider accounts, CNAMEs).
	DNSProviders *dnsprov.Manager
	// DNSService is BIND's unit (for the impact preview).
	DNSService string
	// Mail is nil when mail is disabled.
	Mail *mail.Manager
	// Sample is the window used to compute CPU percentages.
	Sample   time.Duration
	Services *services.Manager
	Audit    *audit.Logger
	// AllowedUIDs may call the API (e.g. root and the web app's user).
	AllowedUIDs map[int]bool
}

// peerUID returns the caller uid recorded at connection time, or -1.
func peerUID(r *http.Request) int {
	if v, ok := r.Context().Value(ctxKey{}).(int); ok {
		return v
	}
	return -1
}

// WithUID is used by tests to simulate a peer.
func WithUID(ctx context.Context, uid int) context.Context {
	return context.WithValue(ctx, ctxKey{}, uid)
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/health", s.op("health", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		return nil, map[string]string{"status": "ok", "version": Version}, nil
	}))
	mux.HandleFunc("/v1/system/info", s.op("system.info", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		info, err := s.Sys.Collect()
		return nil, info, err
	}))
	mux.HandleFunc("/v1/system/metrics", s.op("system.metrics", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		m, err := s.Sys.Metrics(s.sample())
		return nil, m, err
	}))
	mux.HandleFunc("/v1/system/processes", s.op("system.processes", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		sortBy := r.URL.Query().Get("sort")
		limit, err := intParam(r, "limit", 25, 1, 200)
		args := map[string]any{"sort": sortBy, "limit": limit}
		if err != nil {
			return args, nil, err
		}
		res, err := s.Procs.List(s.sample(), sortBy, limit)
		if errors.Is(err, processes.ErrBadSort) {
			err = badRequest(err.Error())
		}
		return args, res, err
	}))
	mux.HandleFunc("/v1/domains", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			s.opFor(http.MethodPost, "domains.create", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
				var spec domains.CreateSpec
				if err := decodeJSON(w, r, &spec); err != nil {
					return nil, nil, err
				}
				if s.Domains == nil {
					return spec, nil, errNotConfigured
				}
				res, err := s.Domains.Create(spec)
				return spec, res, err
			})(w, r)
			return
		}
		s.op("domains.list", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
			if s.Domains == nil {
				return nil, nil, errNotConfigured
			}
			l, err := s.Domains.ListWithCerts()
			return nil, l, err
		})(w, r)
	})
	mux.HandleFunc("/v1/domains/update", s.opFor(http.MethodPost, "domains.update", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec domains.UpdateSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Domains == nil {
			return spec, nil, errNotConfigured
		}
		res, err := s.Domains.Update(spec)
		return spec, res, err
	}))
	mux.HandleFunc("/v1/domains/rules", s.opFor(http.MethodPost, "domains.rules", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec domains.RulesSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		// the audit log gets the rules without passwords
		logged := spec
		logged.Rules.Protected = nil
		for _, p := range spec.Rules.Protected {
			c := p
			c.Users = nil
			for _, u := range p.Users {
				if u.Password != "" {
					u.Password = "(new)"
				}
				c.Users = append(c.Users, u)
			}
			logged.Rules.Protected = append(logged.Rules.Protected, c)
		}
		if s.Domains == nil {
			return logged, nil, errNotConfigured
		}
		res, err := s.Domains.SetRules(spec)
		return logged, res, err
	}))
	mux.HandleFunc("/v1/domains/htaccess", s.opFor(http.MethodPost, "domains.htaccess", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec domains.HtaccessSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Domains == nil {
			return spec, nil, errNotConfigured
		}
		res, err := s.Domains.SetHtaccess(spec)
		return spec, res, err
	}))
	mux.HandleFunc("/v1/domains/aliases", s.opFor(http.MethodPost, "domains.aliases", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec domains.AliasSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Domains == nil {
			return spec, nil, errNotConfigured
		}
		var before []string
		if rec, err := s.Domains.Get(spec.Domain); err == nil {
			before = rec.Aliases
		}
		res, err := s.Domains.SetAliases(spec)
		if err == nil && !spec.DryRun && s.Mail != nil {
			// aliases receiving mail follow
			if merr := s.Mail.SiteAliasesChanged(spec.Domain, before); merr != nil && res != nil {
				res.Notes = append(res.Notes, "the mail tables for the aliases could not be updated: "+merr.Error())
			}
		}
		return spec, res, err
	}))
	mux.HandleFunc("/v1/databases/engines", s.op("databases.engines", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		if s.Databases == nil {
			return nil, nil, errNotConfigured
		}
		return nil, s.Databases.EngineInfo(), nil
	}))
	mux.HandleFunc("/v1/databases", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			s.opFor(http.MethodPost, "databases.create", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
				var spec databases.CreateSpec
				if err := decodeJSON(w, r, &spec); err != nil {
					return nil, nil, err
				}
				if s.Databases == nil {
					return spec.Redacted(), nil, errNotConfigured
				}
				res, err := s.Databases.Create(spec)
				return spec.Redacted(), res, err
			})(w, r)
			return
		}
		s.op("databases.list", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
			if s.Databases == nil {
				return nil, nil, errNotConfigured
			}
			l, err := s.Databases.List()
			return nil, l, err
		})(w, r)
	})
	mux.HandleFunc("/v1/databases/password", s.opFor(http.MethodPost, "databases.password", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec databases.PasswordSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Databases == nil {
			return spec.Redacted(), nil, errNotConfigured
		}
		res, err := s.Databases.SetPassword(spec)
		return spec.Redacted(), res, err
	}))
	// SQL from the panel's database web UI, run as a temporary login with
	// the database's own rights; the audit log keeps the first 200 bytes.
	mux.HandleFunc("/v1/databases/query", s.opFor(http.MethodPost, "databases.query", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec databases.QuerySpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Databases == nil {
			return spec.Audit(), nil, errNotConfigured
		}
		res, err := s.Databases.Query(r.Context(), spec)
		return spec.Audit(), res, err
	}))
	mux.HandleFunc("/v1/databases/delete", s.opFor(http.MethodPost, "databases.delete", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec databases.DeleteSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Databases == nil {
			return spec, nil, errNotConfigured
		}
		res, err := s.Databases.Delete(spec)
		return spec, res, err
	}))
	mux.HandleFunc("/v1/domains/https", s.opFor(http.MethodPost, "domains.https", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec domains.HTTPSSpec
		// room for an uploaded certificate chain and key
		if err := decodeJSONMax(w, r, &spec, 3*certs.MaxUpload); err != nil {
			return nil, nil, err
		}
		if s.Domains == nil {
			return spec.Redacted(), nil, errNotConfigured
		}
		res, err := s.Domains.SetHTTPS(spec)
		return spec.Redacted(), res, err
	}))
	mux.HandleFunc("/v1/databases/logins", s.opFor(http.MethodPost, "databases.login_create", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec databases.LoginSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Databases == nil {
			return spec, nil, errNotConfigured
		}
		res, err := s.Databases.CreateLogin(spec)
		return spec, res, err
	}))
	mux.HandleFunc("/v1/databases/logins/delete", s.opFor(http.MethodPost, "databases.login_delete", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec databases.LoginDeleteSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Databases == nil {
			return spec, nil, errNotConfigured
		}
		res, err := s.Databases.DeleteLogin(spec)
		return spec, res, err
	}))
	mux.HandleFunc("/v1/databases/hosts", s.opFor(http.MethodPost, "databases.hosts", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec databases.HostsSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Databases == nil {
			return spec, nil, errNotConfigured
		}
		res, err := s.Databases.SetHosts(spec)
		return spec, res, err
	}))
	mux.HandleFunc("/v1/cron", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			s.opFor(http.MethodPost, "cron.set", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
				var spec cron.SetSpec
				if err := decodeJSON(w, r, &spec); err != nil {
					return nil, nil, err
				}
				if s.Cron == nil {
					return spec, nil, errNotConfigured
				}
				res, err := s.Cron.Set(spec)
				return spec, res, err
			})(w, r)
			return
		}
		s.op("cron.list", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
			if s.Cron == nil {
				return nil, nil, errNotConfigured
			}
			jobs, err := s.Cron.List(r.URL.Query().Get("user"))
			return nil, map[string]any{"jobs": jobs}, err
		})(w, r)
	})
	mux.HandleFunc("/v1/limits", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			s.opFor(http.MethodPost, "limits.set", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
				var spec limits.SetSpec
				if err := decodeJSON(w, r, &spec); err != nil {
					return nil, nil, err
				}
				if s.Limits == nil {
					return spec, nil, errNotConfigured
				}
				res, err := s.Limits.Set(spec)
				return spec, res, err
			})(w, r)
			return
		}
		s.op("limits.list", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
			if s.Limits == nil {
				return nil, nil, errNotConfigured
			}
			rep, err := s.Limits.Report(r.URL.Query().Get("user"))
			return nil, rep, err
		})(w, r)
	})
	mux.HandleFunc("/v1/limits/defaults", s.opFor(http.MethodPost, "limits.defaults", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec struct {
			Limits limits.Limits `json:"limits"`
			DryRun bool          `json:"dry_run"`
		}
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Limits == nil {
			return spec, nil, errNotConfigured
		}
		res, err := s.Limits.SetDefaults(spec.Limits, spec.DryRun)
		return spec, res, err
	}))
	mux.HandleFunc("/v1/limits/scan", s.opFor(http.MethodPost, "limits.scan", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		if s.Limits == nil {
			return nil, nil, errNotConfigured
		}
		go s.Limits.Scan()
		return nil, map[string]string{"status": "started"}, nil
	}))
	mux.HandleFunc("/v1/sftp", s.op("sftp.list", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		if s.SFTP == nil {
			return nil, nil, errNotConfigured
		}
		l, err := s.SFTP.List()
		return nil, map[string]any{"passwords_allowed": s.SFTP.Passwords, "accounts": l}, err
	}))
	for _, route := range []struct {
		path string
		fn   func(sftp.Spec) (*sftp.Result, error)
	}{{"enable", func(sp sftp.Spec) (*sftp.Result, error) { return s.SFTP.Enable(sp) }}, {"disable", func(sp sftp.Spec) (*sftp.Result, error) { return s.SFTP.Disable(sp) }}} {
		route := route
		mux.HandleFunc("/v1/sftp/"+route.path, s.opFor(http.MethodPost, "sftp."+route.path, func(w http.ResponseWriter, r *http.Request) (any, any, error) {
			var spec sftp.Spec
			if err := decodeJSON(w, r, &spec); err != nil {
				return nil, nil, err
			}
			if s.SFTP == nil {
				return spec, nil, errNotConfigured
			}
			res, err := route.fn(spec)
			return spec, res, err
		}))
	}
	mux.HandleFunc("/v1/sftp/password", s.opFor(http.MethodPost, "sftp.password", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec sftp.PasswordSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.SFTP == nil {
			return spec.Redacted(), nil, errNotConfigured
		}
		res, err := s.SFTP.SetPassword(spec)
		return spec.Redacted(), res, err
	}))
	mux.HandleFunc("/v1/sftp/keys", s.opFor(http.MethodPost, "sftp.keys", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec sftp.KeysSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.SFTP == nil {
			return map[string]any{"user": spec.User}, nil, errNotConfigured
		}
		res, err := s.SFTP.SetKeys(spec)
		return map[string]any{"user": spec.User, "added": len(spec.Add), "removed": spec.Remove}, res, err
	}))
	mux.HandleFunc("/v1/php", s.op("php.versions", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		if s.Domains == nil {
			return nil, nil, errNotConfigured
		}
		return nil, map[string]any{"versions": s.Domains.PHPVersions(), "extensions": s.Domains.PHP.Extensions(execx.Exec),
			"defaults": domains.DefaultPHPSettings, "default_max_children": s.Domains.PHP.MaxChildren}, nil
	}))
	mux.HandleFunc("/v1/domains/delete", s.opFor(http.MethodPost, "domains.delete", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec domains.DeleteSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Domains == nil {
			return spec, nil, errNotConfigured
		}
		res, err := s.Domains.Delete(spec)
		return spec, res, err
	}))
	// system users whose last site was deleted without them
	mux.HandleFunc("/v1/accounts/kept", s.op("accounts.kept", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		if s.Domains == nil {
			return nil, nil, errNotConfigured
		}
		accs, err := s.Domains.KeptAccounts()
		return nil, map[string]any{"accounts": accs}, err
	}))
	mux.HandleFunc("/v1/accounts/delete", s.opFor(http.MethodPost, "accounts.delete", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec domains.DeleteAccountSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Domains == nil {
			return spec, nil, errNotConfigured
		}
		res, err := s.Domains.DeleteAccount(spec)
		return spec, res, err
	}))
	s.backupRoutes(mux)
	s.fileRoutes(mux)
	s.importRoutes(mux)
	s.dnsRoutes(mux)
	s.dnsProviderRoutes(mux)
	s.firewallRoutes(mux)
	s.appRoutes(mux)
	s.panelRoutes(mux)
	s.updateRoutes(mux)
	s.siteLogRoutes(mux)
	s.wordpressRoutes(mux)
	s.deployRoutes(mux)
	s.mailRoutes(mux)
	mux.HandleFunc("/v1/services", s.servicesRoute)
	mux.HandleFunc("/v1/services/", s.servicesRoute)
	return mux
}

func (s *Server) sample() time.Duration {
	if s.Sample > 0 {
		return s.Sample
	}
	return 300 * time.Millisecond
}

// servicesRoute handles /v1/services, /v1/services/{name} and /v1/services/{name}/logs.
func (s *Server) servicesRoute(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/v1/services"), "/")
	parts := strings.Split(rest, "/")
	switch {
	case rest == "":
		s.op("services.list", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
			l, err := s.Services.List()
			return nil, l, err
		})(w, r)
	case rest == "details":
		s.op("services.details", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
			l, err := s.Services.Details()
			return nil, l, err
		})(w, r)
	case rest == "action":
		s.opFor(http.MethodPost, "services.action", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
			var spec services.ActionSpec
			if err := decodeJSON(w, r, &spec); err != nil {
				return nil, nil, err
			}
			res, err := s.Services.Act(spec)
			return spec, res, err
		})(w, r)
	case len(parts) == 1:
		s.op("services.status", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
			st, err := s.Services.Status(parts[0])
			return map[string]string{"name": parts[0]}, st, err
		})(w, r)
	case len(parts) == 2 && parts[1] == "logs":
		s.op("services.logs", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
			q := r.URL.Query()
			lines, err := intParam(r, "lines", 100, 1, services.MaxLogLines)
			if err != nil {
				return nil, nil, err
			}
			prio, err := intParam(r, "priority", -1, -1, 7)
			if err != nil {
				return nil, nil, err
			}
			args := map[string]any{"name": parts[0], "lines": lines, "priority": prio, "grep": q.Get("grep")}
			out, err := s.Services.Logs(parts[0], lines, prio, q.Get("grep"))
			if errors.Is(err, services.ErrBadLogQuery) {
				err = badRequest("invalid log query")
			}
			return args, map[string]any{"name": parts[0], "lines": out}, err
		})(w, r)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

var errNotConfigured = errors.New("domain management is not configured on this agent")

// decodeJSON reads exactly one JSON object: 64 KiB max, unknown fields rejected.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) error {
	return decodeJSONMax(w, r, v, 64<<10)
}

func decodeJSONMax(w http.ResponseWriter, r *http.Request, v any, max int64) error {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		return badRequest("Content-Type must be application/json")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, max))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return badRequest("invalid JSON body: " + err.Error())
	}
	if dec.More() {
		return badRequest("body must contain a single JSON object")
	}
	return nil
}

type badRequestError string

func (e badRequestError) Error() string { return string(e) }
func badRequest(msg string) error       { return badRequestError(msg) }

// intParam reads an optional integer query parameter within [min, max].
func intParam(r *http.Request, key string, def, min, max int) (int, error) {
	v := r.URL.Query().Get(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < min || n > max {
		return 0, badRequest(key + " must be an integer between " + strconv.Itoa(min) + " and " + strconv.Itoa(max))
	}
	return n, nil
}

type opFn func(http.ResponseWriter, *http.Request) (args any, result any, err error)

// op wraps a read-only (GET) operation.
func (s *Server) op(name string, fn opFn) http.HandlerFunc { return s.opFor(http.MethodGet, name, fn) }

// opFor wraps every operation with authz, audit and uniform JSON errors.
func (s *Server) opFor(method, name string, fn opFn) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		uid := peerUID(r)
		if _, err := url.ParseQuery(r.URL.RawQuery); err != nil {
			// Go would otherwise silently drop the bad pair and run with defaults.
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "malformed query string"})
			return
		}
		if !s.AllowedUIDs[uid] {
			s.Audit.Log(audit.Entry{Op: name, UID: uid, Result: "denied"})
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		args, res, err := fn(w, r)
		var bad badRequestError
		var cte *domains.ConfigTestError
		var me *mutate.Error
		var sqle *databases.SQLError
		var svcErr *services.ActionError
		var s3e *backup.S3Error
		entry := audit.Entry{Op: name, Args: args, UID: uid}
		fail := func(result string, code int, body any) {
			entry.Result, entry.Error = result, err.Error()
			s.Audit.Log(entry)
			writeJSON(w, code, body)
		}
		switch {
		case err == nil:
			entry.Result = "ok"
			s.Audit.Log(entry)
			writeJSON(w, http.StatusOK, res)
		case errors.As(err, &bad):
			fail("denied", http.StatusBadRequest, map[string]string{"error": err.Error()})
		case errors.Is(err, services.ErrTimeout):
			fail("error", http.StatusGatewayTimeout, map[string]string{"error": "timed out reading logs; try fewer lines or a narrower filter"})
		case errors.As(err, &svcErr):
			body := map[string]any{"error": svcErr.Msg}
			if svcErr.Output != "" {
				body["output"] = svcErr.Output
			}
			if len(svcErr.Journal) > 0 {
				body["journal"] = svcErr.Journal
			}
			result := "error"
			if svcErr.Status < 500 {
				result = "denied"
			}
			fail(result, svcErr.Status, body)
		case errors.Is(err, services.ErrNotAllowed):
			fail("denied", http.StatusForbidden, map[string]string{"error": err.Error()})
		case errors.Is(err, errNotConfigured) || errors.Is(err, errBackupsOff) || errors.Is(err, errFilesOff) || errors.Is(err, errImportsOff) || errors.Is(err, errDNSOff) || errors.Is(err, errMailOff) || errors.Is(err, errProvidersOff) || errors.Is(err, errFirewallOff) || errors.Is(err, errAppsOff) || errors.Is(err, errPanelOff) || errors.Is(err, errUpdatesOff) || errors.Is(err, errWordPressOff) || errors.Is(err, errDeployOff):
			fail("error", http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		case domains.KindOf(err) != 0:
			code := map[domains.Kind]int{domains.KindInvalid: 400, domains.KindConflict: 409, domains.KindNotFound: 404}[domains.KindOf(err)]
			fail("denied", code, map[string]string{"error": err.Error()})
		case errors.As(err, &cte):
			// The admin needs the web server's own explanation; the change was rolled back.
			fail("error", http.StatusUnprocessableEntity, map[string]any{
				"error":               "the web server rejected the generated configuration; the change was rolled back",
				"output":              cte.Output,
				"rollback_incomplete": mutate.IsIncomplete(err),
			})
		case errors.As(err, &s3e) && !errors.As(err, &me):
			fail("error", http.StatusBadGateway, map[string]any{"error": "the backup destination returned an error", "detail": s3e.Error()})
		case errors.As(err, &sqle) && !errors.As(err, &me):
			// The database server itself refused or is down (message has secrets removed).
			fail("error", http.StatusBadGateway, map[string]any{"error": "the database server returned an error", "detail": sqle.Msg})
		case errors.As(err, &me):
			// A step failed and was rolled back; which step is admin-facing detail.
			fail("error", http.StatusInternalServerError, map[string]any{
				"error":               "the change failed and was rolled back",
				"detail":              me.Error(),
				"rollback_incomplete": mutate.IsIncomplete(err),
			})
		default:
			fail("error", http.StatusInternalServerError, map[string]string{"error": "internal error"})
		}
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// Serve listens on a Unix socket until ctx is cancelled.
// socketGID < 0 leaves the group unchanged; mode is typically 0660.
func (s *Server) Serve(ctx context.Context, path string, mode os.FileMode, socketGID int) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, mode); err != nil {
		ln.Close()
		return err
	}
	if socketGID >= 0 {
		if err := os.Chown(path, -1, socketGID); err != nil {
			ln.Close()
			return err
		}
	}
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, ctxKey{}, uidOf(c))
		},
	}
	go func() {
		<-ctx.Done()
		sh, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sh)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func uidOf(c net.Conn) int {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return -1
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return -1
	}
	uid := -1
	_ = raw.Control(func(fd uintptr) {
		cred, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		if err == nil {
			uid = int(cred.Uid)
		}
	})
	return uid
}

// ParseUIDs is a small helper for the CLI flag "0,33".
func ParseUIDs(s string) (map[int]bool, error) {
	out := map[int]bool{}
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		n := 0
		for _, ch := range p {
			if ch < '0' || ch > '9' {
				return nil, errors.New("invalid uid: " + p)
			}
			n = n*10 + int(ch-'0')
		}
		out[n] = true
	}
	return out, nil
}

// RenewCertificates runs certificate renewal now and then every interval
// until ctx ends, recording each outcome in the audit log.
func (s *Server) RenewCertificates(ctx context.Context, first, interval time.Duration) {
	t := time.NewTimer(first)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		renewed, failed := s.Domains.RenewDue(time.Now())
		if s.Panel != nil {
			if tried, err := s.Panel.RenewDue(ctx); tried {
				e := audit.Entry{Op: "panel.certificate", Args: map[string]string{"host": s.Panel.Host}, UID: -1, Result: "ok"}
				if err != nil {
					e.Result, e.Error = "error", err.Error()
				}
				s.Audit.Log(e)
			}
		}
		for _, d := range renewed {
			s.Audit.Log(audit.Entry{Op: "certs.renew", Args: map[string]string{"domain": d}, UID: -1, Result: "ok"})
		}
		for d, err := range failed {
			s.Audit.Log(audit.Entry{Op: "certs.renew", Args: map[string]string{"domain": d}, UID: -1, Result: "error", Error: err.Error()})
		}
		t.Reset(interval)
	}
}
