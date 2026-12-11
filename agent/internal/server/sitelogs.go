package server

import (
	"net/http"
	"strconv"

	"github.com/sadorect/mycpanel/agent/internal/sitelogs"
)

func (s *Server) siteLogRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/v1/sites/logs", s.op("sites.logs", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		q := r.URL.Query()
		args := map[string]string{"domain": q.Get("domain"), "file": q.Get("file")}
		if s.Domains == nil {
			return args, nil, errNotConfigured
		}
		lines, _ := strconv.Atoi(q.Get("lines"))
		v, err := sitelogs.Tail(s.Domains, q.Get("domain"), q.Get("file"), lines, q.Get("grep"))
		return args, v, err
	}))
	mux.HandleFunc("/v1/sites/stats", s.op("sites.stats", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		q := r.URL.Query()
		args := map[string]string{"domain": q.Get("domain"), "days": q.Get("days")}
		if s.Stats == nil {
			return args, nil, errNotConfigured
		}
		days, _ := strconv.Atoi(q.Get("days"))
		rep, err := s.Stats.Report(q.Get("domain"), days)
		return args, rep, err
	}))
}
