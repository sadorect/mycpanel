// Package server exposes the agent's closed set of operations as JSON over a
// Unix domain socket. Callers are authenticated by kernel-verified peer uid
// (SO_PEERCRED); there is no generic "run command" endpoint.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/audit"
	"github.com/sadorect/mycpanel/agent/internal/services"
	"github.com/sadorect/mycpanel/agent/internal/sysinfo"
)

const Version = "0.1.0"

type ctxKey struct{}

type Server struct {
	Sys      *sysinfo.Collector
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
	mux.HandleFunc("/v1/services/", s.op("services.status", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		name := strings.TrimPrefix(r.URL.Path, "/v1/services/")
		st, err := s.Services.Status(name)
		return map[string]string{"name": name}, st, err
	}))
	return mux
}

type opFn func(http.ResponseWriter, *http.Request) (args any, result any, err error)

// op wraps every operation with authz, audit and uniform JSON errors.
func (s *Server) op(name string, fn opFn) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		uid := peerUID(r)
		if !s.AllowedUIDs[uid] {
			s.Audit.Log(audit.Entry{Op: name, UID: uid, Result: "denied"})
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		args, res, err := fn(w, r)
		switch {
		case errors.Is(err, services.ErrNotAllowed):
			s.Audit.Log(audit.Entry{Op: name, Args: args, UID: uid, Result: "denied", Error: err.Error()})
			writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
		case err != nil:
			s.Audit.Log(audit.Entry{Op: name, Args: args, UID: uid, Result: "error", Error: err.Error()})
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		default:
			s.Audit.Log(audit.Entry{Op: name, Args: args, UID: uid, Result: "ok"})
			writeJSON(w, http.StatusOK, res)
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
