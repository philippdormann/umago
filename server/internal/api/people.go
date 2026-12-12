package api

import (
	"net/http"
	"strings"
)

// ---- identified users (people) ----

func (s *Server) peopleStore(w http.ResponseWriter) bool {
	if s.People == nil {
		writeError(w, http.StatusNotFound, "not_found", "people explorer is unavailable")
		return false
	}
	return true
}

// listPeople returns one page of identified users for a site, from the
// forever daily_users rollup.
func (s *Server) listPeople(w http.ResponseWriter, r *http.Request) {
	if !s.peopleStore(w) {
		return
	}
	if _, err := s.Sites.Get(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	q := r.URL.Query()
	p, err := parsePage(q, 100, maxPageSize)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	rows, err := s.People.List(r.Context(), r.PathValue("id"), strings.TrimSpace(q.Get("q")),
		strings.ToLower(strings.TrimSpace(q.Get("sort"))), p.limit, p.offset)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p.addNext(map[string]any{"people": rows}, len(rows)))
}

// personProfile returns one identified user's totals, recent raw activity
// and goal conversions.
func (s *Server) personProfile(w http.ResponseWriter, r *http.Request) {
	if !s.peopleStore(w) {
		return
	}
	if _, err := s.Sites.Get(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	distinctID := strings.TrimSpace(r.URL.Query().Get("distinct_id"))
	if distinctID == "" {
		writeError(w, http.StatusBadRequest, "invalid", "distinct_id is required")
		return
	}
	prof, err := s.People.Profile(r.Context(), r.PathValue("id"), distinctID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, prof)
}

// siteCohorts returns weekly first-seen cohort retention for a site.
func (s *Server) siteCohorts(w http.ResponseWriter, r *http.Request) {
	if !s.peopleStore(w) {
		return
	}
	if _, err := s.Sites.Get(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	rep, err := s.People.Cohorts(r.Context(), r.PathValue("id"), s.Now())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}
