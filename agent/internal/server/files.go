package server

import (
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/sadorect/mycpanel/agent/internal/audit"
	"github.com/sadorect/mycpanel/agent/internal/files"
)

var errFilesOff = errors.New("the file manager is not enabled on this agent (start it with --files)")

// MaxUpload bounds one uploaded or saved file.
const MaxUpload = 16 << 30

func (s *Server) fileRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/v1/files", s.op("files.list", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		q := r.URL.Query()
		args := map[string]string{"user": q.Get("user"), "path": q.Get("path")}
		if s.Files == nil {
			return args, nil, errFilesOff
		}
		res, err := s.Files.List(r.Context(), args["user"], args["path"])
		return args, res, err
	}))
	mux.HandleFunc("/v1/files/stat", s.op("files.stat", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		q := r.URL.Query()
		args := map[string]string{"user": q.Get("user"), "path": q.Get("path")}
		if s.Files == nil {
			return args, nil, errFilesOff
		}
		res, err := s.Files.Stat(r.Context(), args["user"], args["path"])
		return args, res, err
	}))
	mux.HandleFunc("/v1/files/read", s.fileRead)
	// The body is the file's content (application/octet-stream); the
	// rest is in the query, so nothing is buffered.
	mux.HandleFunc("/v1/files/write", s.opFor(http.MethodPost, "files.write", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		q := r.URL.Query()
		args := map[string]string{"user": q.Get("user"), "path": q.Get("path"), "overwrite": q.Get("overwrite"), "expect_mtime": q.Get("expect_mtime")}
		if s.Files == nil {
			return args, nil, errFilesOff
		}
		if r.Header.Get("Content-Type") != "application/octet-stream" {
			return args, nil, badRequest("Content-Type must be application/octet-stream")
		}
		req := files.Request{Path: args["path"], Overwrite: args["overwrite"] == "1" || args["overwrite"] == "true"}
		if v := args["expect_mtime"]; v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return args, nil, badRequest("expect_mtime must be unix nanoseconds")
			}
			req.ExpectMtime = n
		}
		res, err := s.Files.Write(r.Context(), args["user"], req, http.MaxBytesReader(w, r.Body, MaxUpload))
		return args, res, err
	}))
	mux.HandleFunc("/v1/files/op", s.opFor(http.MethodPost, "files.op", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec files.OpSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Files == nil {
			return spec, nil, errFilesOff
		}
		res, err := s.Files.Do(r.Context(), spec)
		return spec, res, err
	}))
}

// fileRead streams a file: JSON errors before the first byte, an aborted
// connection (short of Content-Length) after.
func (s *Server) fileRead(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	args := map[string]string{"user": q.Get("user"), "path": q.Get("path"), "max": q.Get("max")}
	uid := peerUID(r)
	if r.Method != http.MethodGet || !s.AllowedUIDs[uid] || s.Files == nil {
		s.op("files.read", func(http.ResponseWriter, *http.Request) (any, any, error) { return args, nil, errFilesOff })(w, r)
		return
	}
	max, _ := strconv.ParseInt(args["max"], 10, 64)
	started := false
	err := s.Files.Read(r.Context(), args["user"], args["path"], max, func(e *files.Entry) io.Writer {
		started = true
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(e.Size, 10))
		w.Header().Set("X-Mtime", strconv.FormatInt(e.Mtime, 10))
		w.WriteHeader(http.StatusOK)
		return w
	})
	switch {
	case err == nil:
		s.Audit.Log(audit.Entry{Op: "files.read", Args: args, UID: uid, Result: "ok"})
	case started:
		s.Audit.Log(audit.Entry{Op: "files.read", Args: args, UID: uid, Result: "error", Error: err.Error()})
		panic(http.ErrAbortHandler)
	default:
		s.op("files.read", func(http.ResponseWriter, *http.Request) (any, any, error) { return args, nil, err })(w, r)
	}
}
