package server

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"

	"github.com/sadorect/mycpanel/agent/internal/apps"
)

var errAppsOff = fmt.Errorf("app processes are not enabled on this agent (--apps)")

func (s *Server) appRoutes(mux *http.ServeMux) {
	off := func() error {
		if s.Apps == nil {
			return errAppsOff
		}
		return nil
	}
	// the audit log gets environment variable names, not their values (secrets)
	redact := func(spec apps.SetSpec) any {
		keys := make([]string, 0, len(spec.Env))
		for k := range spec.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		spec.Env = nil
		return map[string]any{"spec": spec, "env_names": keys}
	}
	mux.HandleFunc("/v1/apps", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			s.opFor(http.MethodPost, "apps.set", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
				var spec apps.SetSpec
				if err := decodeJSON(w, r, &spec); err != nil {
					return nil, nil, err
				}
				if err := off(); err != nil {
					return redact(spec), nil, err
				}
				res, err := s.Apps.Set(spec)
				return redact(spec), res, err
			})(w, r)
			return
		}
		s.op("apps.list", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
			if err := off(); err != nil {
				return nil, nil, err
			}
			q := r.URL.Query()
			list, err := s.Apps.List(r.Context(), q.Get("domain"), q.Get("user"))
			return nil, map[string]any{"apps": list}, err
		})(w, r)
	})
	postOp(s, mux, "/v1/apps/delete", "apps.delete", off, nil, func(spec apps.DeleteSpec) (any, error) {
		return s.Apps.Delete(spec)
	})
	postOp(s, mux, "/v1/apps/action", "apps.action", off, nil, func(spec apps.ActionSpec) (any, error) {
		return s.Apps.Action(spec)
	})
	mux.HandleFunc("/v1/apps/logs", s.op("apps.logs", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		if err := off(); err != nil {
			return nil, nil, err
		}
		q := r.URL.Query()
		n, _ := strconv.Atoi(q.Get("lines"))
		lines, err := s.Apps.Logs(r.Context(), q.Get("domain"), q.Get("name"), n)
		return nil, map[string]any{"lines": lines}, err
	}))
}
