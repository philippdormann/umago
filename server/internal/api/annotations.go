package api

import (
	"net/http"
	"time"

	"github.com/philippdormann/umago/server/internal/annotations"
)

// listAnnotations returns a site's notes. No range means all of them; with a
// range (including range=custom&from=&to=) only notes inside that window are
// returned, which is what the chart asks for.
func (s *Server) listAnnotations(w http.ResponseWriter, r *http.Request) {
	st, err := s.Sites.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	var from, to time.Time
	if r.URL.Query().Get("range") != "" {
		_, _, f, t, ok := windowFor(r, st, s.Now())
		if !ok {
			rangeError(w)
			return
		}
		from, to = f, t
	}
	list, err := s.Annotations.List(r.Context(), st.ID, from, to)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"annotations": list})
}

func (s *Server) createAnnotation(w http.ResponseWriter, r *http.Request) {
	st, err := s.Sites.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	var in annotations.CreateInput
	if !readJSON(w, r, &in) {
		return
	}
	a, err := s.Annotations.Create(r.Context(), st.ID, in)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, a)
}

func (s *Server) updateAnnotation(w http.ResponseWriter, r *http.Request) {
	st, err := s.Sites.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	var in annotations.Patch
	if !readJSON(w, r, &in) {
		return
	}
	a, err := s.Annotations.Update(r.Context(), st.ID, r.PathValue("aid"), in)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func (s *Server) deleteAnnotation(w http.ResponseWriter, r *http.Request) {
	if _, err := s.Sites.Get(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.Annotations.Delete(r.Context(), r.PathValue("id"), r.PathValue("aid")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
