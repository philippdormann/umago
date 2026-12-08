package api

import (
	"net/http"
	"strings"

	"github.com/philippdormann/umago/server/internal/segments"
	"github.com/philippdormann/umago/server/internal/stats"
)

// segmentID is the caller's user id when signed in, or "" when auth is off;
// the scope column keeps personal segments distinct from shared ones in the
// latter case.
func segmentOwner(id identity) string { return id.userID }

// canSegmentSite reports whether the caller may read or write segments of a
// site. Global credentials bypass team scoping, as on the other API routes.
func (s *Server) canSegmentSite(r *http.Request, id identity, siteID string, write bool) bool {
	if id.global {
		return true
	}
	if id.share || s.Users == nil || siteID == "" {
		return false
	}
	read, canWrite, err := s.Users.SiteAccess(r.Context(), id.userID, id.role, siteID)
	return err == nil && read && (!write || canWrite)
}

func (s *Server) listSegments(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	siteID := strings.TrimSpace(r.URL.Query().Get("site"))
	if siteID == "" {
		writeError(w, http.StatusBadRequest, "invalid", "site is required")
		return
	}
	if !s.canSegmentSite(r, id, siteID, false) {
		writeError(w, http.StatusForbidden, "forbidden", "no access to this site")
		return
	}
	list, err := s.Segments.List(r.Context(), siteID, segmentOwner(id))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"segments": list})
}

func (s *Server) createSegment(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	var in struct {
		SiteID     string           `json:"site_id"`
		Name       string           `json:"name"`
		Scope      string           `json:"scope"`
		Conditions stats.Conditions `json:"conditions"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	siteID := strings.TrimSpace(in.SiteID)
	if siteID == "" {
		writeError(w, http.StatusBadRequest, "invalid", "site_id is required")
		return
	}
	if !s.canSegmentSite(r, id, siteID, true) {
		writeError(w, http.StatusForbidden, "forbidden", "no write access to this site")
		return
	}
	if strings.TrimSpace(in.Scope) == "" {
		in.Scope = segments.ScopeUser
	}
	seg, err := s.Segments.Create(r.Context(), siteID, segmentOwner(id), in.Name, in.Scope, in.Conditions)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, seg)
}

func (s *Server) updateSegment(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	seg, err := s.Segments.GetByID(r.Context(), r.PathValue("sid"))
	if err != nil {
		s.fail(w, err)
		return
	}
	if seg.Scope == segments.ScopeUser && seg.UserID != segmentOwner(id) {
		writeError(w, http.StatusForbidden, "forbidden", "this personal segment belongs to another user")
		return
	}
	if !s.canSegmentSite(r, id, seg.SiteID, true) {
		writeError(w, http.StatusForbidden, "forbidden", "no write access to this site")
		return
	}
	var in struct {
		Name       string           `json:"name"`
		Conditions stats.Conditions `json:"conditions"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	seg, err = s.Segments.Update(r.Context(), seg.SiteID, seg.ID, in.Name, in.Conditions)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, seg)
}

func (s *Server) deleteSegment(w http.ResponseWriter, r *http.Request) {
	id, ok := s.identify(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "login_required", "sign in to Umago")
		return
	}
	seg, err := s.Segments.GetByID(r.Context(), r.PathValue("sid"))
	if err != nil {
		s.fail(w, err)
		return
	}
	if seg.Scope == segments.ScopeUser && seg.UserID != segmentOwner(id) {
		writeError(w, http.StatusForbidden, "forbidden", "this personal segment belongs to another user")
		return
	}
	if !s.canSegmentSite(r, id, seg.SiteID, true) {
		writeError(w, http.StatusForbidden, "forbidden", "no write access to this site")
		return
	}
	if err := s.Segments.Delete(r.Context(), seg.SiteID, seg.ID); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
