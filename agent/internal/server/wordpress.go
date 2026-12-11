package server

import (
	"errors"
	"net/http"

	"github.com/sadorect/mycpanel/agent/internal/wordpress"
)

var errWordPressOff = errors.New("WordPress installs need --webserver and --files")

func (s *Server) wordpressRoutes(mux *http.ServeMux) {
	// The admin password comes back once in the answer; neither it nor the
	// database password is logged.
	mux.HandleFunc("/v1/wordpress/install", s.opFor(http.MethodPost, "wordpress.install", func(w http.ResponseWriter, r *http.Request) (any, any, error) {
		var spec wordpress.Spec
		if err := decodeJSON(w, r, &spec); err != nil {
			return nil, nil, err
		}
		args := map[string]string{"domain": spec.Domain, "title": spec.Title, "admin": spec.Admin, "email": spec.Email, "db": spec.DB.Name}
		if s.WordPress == nil {
			return args, nil, errWordPressOff
		}
		// a panel that gives up cancels the install, which then rolls back
		res, err := s.WordPress.Install(r.Context(), spec)
		return args, res, err
	}))
}
