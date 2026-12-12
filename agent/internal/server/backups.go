package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/audit"
	"github.com/sadorect/mycpanel/agent/internal/backup"
)

var errBackupsOff = fmt.Errorf("backups are not enabled on this agent (--backups)")

func (s *Server) backupRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/v1/backups", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			s.opFor(http.MethodPost, "backups.create", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
				var spec backup.BackupSpec
				if err := decodeJSON(w, r, &spec); err != nil {
					return nil, nil, err
				}
				if s.Backups == nil {
					return spec, nil, errBackupsOff
				}
				res, err := s.Backups.Backup(spec)
				return spec, res, err
			})(w, r)
			return
		}
		s.op("backups.list", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
			if s.Backups == nil {
				return nil, nil, errBackupsOff
			}
			q := r.URL.Query()
			list, err := s.Backups.List(q.Get("domain"), q.Get("destination"))
			return nil, map[string]any{"backups": list}, err
		})(w, r)
	})
	mux.HandleFunc("/v1/backups/restore", s.opFor(http.MethodPost, "backups.restore", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec backup.RestoreSpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Backups == nil {
			return spec, nil, errBackupsOff
		}
		res, err := s.Backups.Restore(spec)
		return spec, res, err
	}))
	mux.HandleFunc("/v1/backups/verify", s.opFor(http.MethodPost, "backups.verify", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec backup.VerifySpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Backups == nil {
			return spec, nil, errBackupsOff
		}
		res, err := s.Backups.Verify(spec)
		return spec, res, err
	}))
	mux.HandleFunc("/v1/backups/copy", s.opFor(http.MethodPost, "backups.copy", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec backup.CopySpec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Backups == nil {
			return spec, nil, errBackupsOff
		}
		res, err := s.Backups.Copy(spec)
		return spec, res, err
	}))
	mux.HandleFunc("/v1/backups/delete", s.opFor(http.MethodPost, "backups.delete", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec struct{ Domain, ID, Destination string }
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		if s.Backups == nil {
			return spec, nil, errBackupsOff
		}
		return spec, map[string]string{"status": "deleted"}, s.Backups.Delete(spec.Domain, spec.ID, spec.Destination)
	}))
	mux.HandleFunc("/v1/backups/destinations", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			s.opFor(http.MethodPost, "backups.destination", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
				var spec backup.DestinationSpec
				if err := decodeJSON(w, r, &spec); err != nil {
					return nil, nil, err
				}
				logged := spec
				if spec.S3 != nil {
					red := spec.S3.Redacted()
					logged.S3 = &red
				}
				if s.Backups == nil {
					return logged, nil, errBackupsOff
				}
				res, err := s.Backups.SetDestination(spec)
				return logged, res, err
			})(w, r)
			return
		}
		s.op("backups.destinations", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
			if s.Backups == nil {
				return nil, nil, errBackupsOff
			}
			d, err := s.Backups.Destinations()
			return nil, d, err
		})(w, r)
	})
	mux.HandleFunc("/v1/backups/download", s.download)
}

// download streams one file of a backup. Errors found before the first
// byte are JSON like everywhere else; a failure mid-stream aborts the
// connection short of its Content-Length, which the client detects.
func (s *Server) download(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	args := map[string]string{"domain": q.Get("domain"), "id": q.Get("id"), "destination": q.Get("destination"), "file": q.Get("file")}
	uid := peerUID(r)
	if r.Method != http.MethodGet || !s.AllowedUIDs[uid] || s.Backups == nil {
		s.op("backups.download", func(http.ResponseWriter, *http.Request) (any, any, error) { return args, nil, errBackupsOff })(w, r)
		return
	}
	started := false
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Hour)
	defer cancel()
	err := s.Backups.Open(ctx, args["domain"], args["id"], args["destination"], args["file"], func(size int64) io.Writer {
		started = true
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		w.Header().Set("Content-Disposition", `attachment; filename="`+args["domain"]+"-"+args["id"]+"-"+args["file"]+`"`)
		w.WriteHeader(http.StatusOK)
		return w
	})
	switch {
	case err == nil:
		s.Audit.Log(audit.Entry{Op: "backups.download", Args: args, UID: uid, Result: "ok"})
	case started:
		s.Audit.Log(audit.Entry{Op: "backups.download", Args: args, UID: uid, Result: "error", Error: err.Error()})
		panic(http.ErrAbortHandler)
	default:
		// nothing sent yet: the usual JSON error mapping (and audit entry)
		s.op("backups.download", func(http.ResponseWriter, *http.Request) (any, any, error) { return args, nil, err })(w, r)
	}
}
