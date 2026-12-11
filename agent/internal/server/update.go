package server

import (
	"fmt"
	"net/http"

	"github.com/sadorect/mycpanel/agent/internal/update"
)

var errUpdatesOff = fmt.Errorf("updates are not enabled on this agent (--updates)")

func (s *Server) updateRoutes(mux *http.ServeMux) {
	off := func() error {
		if s.Updates == nil {
			return errUpdatesOff
		}
		return nil
	}
	mux.HandleFunc("/v1/update", s.op("update.status", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		if err := off(); err != nil {
			return nil, nil, err
		}
		return nil, s.Updates.Status(r.Context()), nil
	}))
	type none struct{}
	postOp(s, mux, "/v1/update/check", "update.check", off, nil, func(none) (any, error) {
		return s.Updates.Check(contextBackground())
	})
	postOp(s, mux, "/v1/update/settings", "update.settings", off, nil, func(st update.Settings) (any, error) {
		return s.Updates.SetSettings(st)
	})
	type applySpec struct {
		Version string `json:"version"`
	}
	postOp(s, mux, "/v1/update/apply", "update.apply", off, nil, func(a applySpec) (any, error) {
		return s.Updates.Apply(contextBackground(), a.Version)
	})
}
