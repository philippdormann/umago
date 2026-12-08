package api

import (
	"net/http"

	"github.com/philippdormann/umago/server/internal/mail"
)

// getMailReport returns a site's report schedule, recipients and last sends.
func (s *Server) getMailReport(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.Mail == nil {
		writeError(w, http.StatusServiceUnavailable, "mail_unavailable", "mail reports are not initialised")
		return
	}
	if _, err := s.Sites.Get(r.Context(), id); err != nil {
		s.fail(w, err)
		return
	}
	v, err := s.Mail.View(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// updateMailReport validates and saves a site's report settings.
func (s *Server) updateMailReport(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.Mail == nil {
		writeError(w, http.StatusServiceUnavailable, "mail_unavailable", "mail reports are not initialised")
		return
	}
	if _, err := s.Sites.Get(r.Context(), id); err != nil {
		s.fail(w, err)
		return
	}
	var p mail.Patch
	if !readJSON(w, r, &p) {
		return
	}
	v, err := s.Mail.Apply(r.Context(), id, p)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
