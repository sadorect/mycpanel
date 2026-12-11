package server

import (
	"context"
	"fmt"
	"net/http"

	"github.com/sadorect/mycpanel/agent/internal/firewall"
)

var errFirewallOff = fmt.Errorf("firewall management is not enabled on this agent (--firewall)")

func (s *Server) firewallRoutes(mux *http.ServeMux) {
	off := func() error {
		if s.Firewall == nil {
			return errFirewallOff
		}
		return nil
	}
	mux.HandleFunc("/v1/firewall", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			s.opFor(http.MethodPost, "firewall.apply", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
				var spec firewall.Spec
				if err := decodeJSON(w, r, &spec); err != nil {
					return nil, nil, err
				}
				if err := off(); err != nil {
					return spec, nil, err
				}
				res, err := s.Firewall.Apply(r.Context(), spec)
				return spec, res, err
			})(w, r)
			return
		}
		s.op("firewall.status", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
			if err := off(); err != nil {
				return nil, nil, err
			}
			st, err := s.Firewall.Status(r.Context())
			return nil, st, err
		})(w, r)
	})
	type tokenSpec struct {
		Token string `json:"token"`
	}
	postOp(s, mux, "/v1/firewall/confirm", "firewall.confirm", off, func(t tokenSpec) any { return "[token]" }, func(t tokenSpec) (any, error) {
		return s.Firewall.Confirm(contextBackground(), t.Token)
	})
	postOp(s, mux, "/v1/firewall/fail2ban", "firewall.fail2ban", off, nil, func(spec firewall.F2BSpec) (any, error) {
		return s.Firewall.F2B.Apply(contextBackground(), spec)
	})
	type unbanSpec struct {
		Address string `json:"address"`
	}
	postOp(s, mux, "/v1/firewall/unban", "firewall.unban", off, nil, func(u unbanSpec) (any, error) {
		return map[string]string{"status": "unbanned", "address": u.Address}, s.Firewall.F2B.Unban(contextBackground(), u.Address)
	})
}

func contextBackground() context.Context { return context.Background() }
