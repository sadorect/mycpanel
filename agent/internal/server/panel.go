package server

import (
	"fmt"
	"net/http"
)

var errPanelOff = fmt.Errorf("the agent does not serve the panel (--panel-root)")

func (s *Server) panelRoutes(mux *http.ServeMux) {
	off := func() error {
		if s.Panel == nil {
			return errPanelOff
		}
		return nil
	}
	mux.HandleFunc("/v1/panel", s.op("panel.status", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		if err := off(); err != nil {
			return nil, nil, err
		}
		return nil, s.Panel.Status(), nil
	}))
	type none struct{}
	postOp(s, mux, "/v1/panel/certificate", "panel.certificate", off, nil, func(none) (any, error) {
		return s.Panel.ObtainCertificate(contextBackground())
	})
}
