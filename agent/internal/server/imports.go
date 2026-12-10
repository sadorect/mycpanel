package server

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/vimport"
)

var errImportsOff = fmt.Errorf("Virtualmin import is not enabled on this agent (--imports)")

// MaxImportUpload caps a backup streamed through the panel; bigger ones
// go into the incoming folder (scp) instead.
const MaxImportUpload = 200 << 30

// importCtx: analysis and apply run to the end even when the panel stops
// waiting, so an apply is never cut off halfway by a client timeout.
func importCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 12*time.Hour)
}

func (s *Server) importRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/v1/imports", s.op("imports.list", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		if s.Imports == nil {
			return nil, nil, errImportsOff
		}
		if id := r.URL.Query().Get("id"); id != "" {
			meta, err := s.Imports.Get(id)
			return nil, meta, err
		}
		list, err := s.Imports.List()
		if err != nil {
			return nil, nil, err
		}
		incoming, err := s.Imports.ListIncoming()
		return nil, map[string]any{"imports": list, "incoming": incoming, "incoming_dir": s.Imports.Incoming}, err
	}))
	mux.HandleFunc("/v1/imports/upload", s.opFor(http.MethodPost, "imports.upload", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		args := map[string]string{"name": r.URL.Query().Get("name")}
		if s.Imports == nil {
			return args, nil, errImportsOff
		}
		if r.Header.Get("Content-Type") != "application/octet-stream" {
			return args, nil, badRequest("Content-Type must be application/octet-stream")
		}
		meta, err := s.Imports.Upload(args["name"], http.MaxBytesReader(w, r.Body, MaxImportUpload))
		return args, meta, err
	}))
	mux.HandleFunc("/v1/imports/adopt", s.opFor(http.MethodPost, "imports.adopt", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec struct {
			Name string `json:"name"`
		}
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Imports == nil {
			return spec, nil, errImportsOff
		}
		meta, err := s.Imports.Adopt(spec.Name)
		return spec, meta, err
	}))
	type idSpec struct {
		ID string `json:"id"`
	}
	mux.HandleFunc("/v1/imports/analyze", s.opFor(http.MethodPost, "imports.analyze", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec idSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Imports == nil {
			return spec, nil, errImportsOff
		}
		ctx, cancel := importCtx()
		defer cancel()
		meta, err := s.Imports.Analyze(ctx, spec.ID)
		return spec, meta, err
	}))
	mux.HandleFunc("/v1/imports/apply", s.opFor(http.MethodPost, "imports.apply", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec vimport.ApplySpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Imports == nil {
			return spec, nil, errImportsOff
		}
		ctx, cancel := importCtx()
		defer cancel()
		res, err := s.Imports.Apply(ctx, spec)
		return spec, res, err
	}))
	mux.HandleFunc("/v1/imports/rollback", s.opFor(http.MethodPost, "imports.rollback", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec idSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Imports == nil {
			return spec, nil, errImportsOff
		}
		meta, err := s.Imports.Rollback(spec.ID)
		return spec, meta, err
	}))
	mux.HandleFunc("/v1/imports/delete", s.opFor(http.MethodPost, "imports.delete", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec idSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Imports == nil {
			return spec, nil, errImportsOff
		}
		return spec, map[string]string{"status": "deleted"}, s.Imports.Delete(spec.ID)
	}))
}
