package server

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/sadorect/mycpanel/agent/internal/deploy"
)

var errDeployOff = errors.New("Git deploys need --webserver and --deploy")

func (s *Server) deployRoutes(mux *http.ServeMux) {
	// the site's deploy key (created on first use); rotate makes a new one
	mux.HandleFunc("/v1/deploy/key", s.opFor(http.MethodPost, "deploy.key", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec struct {
			Domain string `json:"domain"`
			Rotate bool   `json:"rotate"`
		}
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Deploy == nil {
			return spec, nil, errDeployOff
		}
		k, err := s.Deploy.Key(r.Context(), spec.Domain, spec.Rotate)
		return spec, k, err
	}))
	mux.HandleFunc("/v1/deploy/check", s.opFor(http.MethodPost, "deploy.check", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec deploy.CheckSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		args := map[string]string{"domain": spec.Domain, "branch": spec.Branch}
		if s.Deploy == nil {
			return args, nil, errDeployOff
		}
		res, err := s.Deploy.Check(r.Context(), spec)
		return args, res, err
	}))
	mux.HandleFunc("/v1/deploy/forget-host", s.opFor(http.MethodPost, "deploy.forget_host", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec struct {
			Domain string `json:"domain"`
			Repo   string `json:"repo"`
		}
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		args := map[string]string{"domain": spec.Domain}
		if s.Deploy == nil {
			return args, nil, errDeployOff
		}
		return args, map[string]string{"status": "forgotten"}, s.Deploy.ForgetHost(r.Context(), spec.Domain, spec.Repo)
	}))
	// starts a deploy in the background: 202-like answer with the run
	mux.HandleFunc("/v1/deploy/start", s.opFor(http.MethodPost, "deploy.start", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec deploy.StartSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		args := map[string]string{"domain": spec.Domain, "id": spec.ID, "branch": spec.Branch, "commit": spec.Commit}
		if s.Deploy == nil {
			return args, nil, errDeployOff
		}
		run, err := s.Deploy.Start(spec)
		return args, run, err
	}))
	mux.HandleFunc("/v1/deploy/status", s.op("deploy.status", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		q := r.URL.Query()
		args := map[string]string{"domain": q.Get("domain"), "id": q.Get("id")}
		if s.Deploy == nil {
			return args, nil, errDeployOff
		}
		offset, _ := strconv.ParseInt(q.Get("offset"), 10, 64)
		run, log, next, err := s.Deploy.Status(q.Get("domain"), q.Get("id"), offset)
		if err != nil {
			return args, nil, err
		}
		return args, map[string]any{"run": run, "log": log, "next_offset": next}, nil
	}))
	mux.HandleFunc("/v1/deploy/releases", s.op("deploy.releases", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		q := r.URL.Query()
		args := map[string]string{"domain": q.Get("domain")}
		if s.Deploy == nil {
			return args, nil, errDeployOff
		}
		rels, err := s.Deploy.Releases(r.Context(), q.Get("domain"))
		return args, map[string]any{"releases": rels}, err
	}))
	mux.HandleFunc("/v1/deploy/activate", s.opFor(http.MethodPost, "deploy.activate", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec deploy.ActivateSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Deploy == nil {
			return spec, nil, errDeployOff
		}
		res, err := s.Deploy.Activate(r.Context(), spec)
		return spec, res, err
	}))
	mux.HandleFunc("/v1/deploy/disable", s.opFor(http.MethodPost, "deploy.disable", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec deploy.DisableSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Deploy == nil {
			return spec, nil, errDeployOff
		}
		res, err := s.Deploy.Disable(r.Context(), spec)
		return spec, res, err
	}))
}
