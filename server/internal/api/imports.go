package api

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/philippdormann/umago/server/internal/imports"
	"github.com/philippdormann/umago/server/internal/sites"
)

// importUpload is the multipart input shared by preview and start. The
// request body is capped before parsing; multipart itself spills to disk,
// and the service spools the file again in bounded chunks for the job.
type importUpload struct {
	site     sites.Site
	format   imports.Format
	filename string
	file     io.Reader
}

func (s *Server) importUpload(w http.ResponseWriter, r *http.Request) (importUpload, bool) {
	var out importUpload
	if s.Imports == nil {
		writeError(w, http.StatusInternalServerError, "internal", "imports are unavailable")
		return out, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, imports.MaxUploadBytes+(1<<20))
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "upload must be 100 MB or smaller")
		} else {
			writeError(w, http.StatusBadRequest, "invalid", "could not read the multipart upload")
		}
		return out, false
	}
	f, hdr, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid", `multipart form must carry the export as "file"`)
		return out, false
	}
	out.filename = hdr.Filename
	out.file = f
	format, err := imports.ParseFormat(r.FormValue("format"))
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "invalid", err.Error())
		return out, false
	}
	out.format = format
	st, err := s.Sites.Get(r.Context(), strings.TrimSpace(r.FormValue("site_id")))
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "invalid", "choose an existing site to import into")
		return out, false
	}
	out.site = st
	if id, ok := s.identify(r); ok && !id.global {
		_, write, err := s.Users.SiteAccess(r.Context(), id.userID, id.role, st.ID)
		if err != nil || !write {
			writeError(w, http.StatusForbidden, "forbidden", "no access to this site")
			return out, false
		}
	}
	return out, true
}

// importPreview is a dry run: it streams and maps the file but writes nothing.
func (s *Server) importPreview(w http.ResponseWriter, r *http.Request) {
	in, ok := s.importUpload(w, r)
	if !ok {
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	p, err := s.Imports.Preview(r.Context(), in.site, in.format, in.filename, in.file)
	if err != nil {
		s.importFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// importCreate starts the background job and returns its initial state.
func (s *Server) importCreate(w http.ResponseWriter, r *http.Request) {
	in, ok := s.importUpload(w, r)
	if !ok {
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	job, err := s.Imports.Start(r.Context(), in.site, in.format, in.filename, in.file)
	if err != nil {
		s.importFail(w, err)
		return
	}
	s.Log.Info("import.started", "job", job.ID, "site", job.SiteID, "format", job.Format)
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) importsList(w http.ResponseWriter, r *http.Request) {
	if s.Imports == nil {
		writeError(w, http.StatusInternalServerError, "internal", "imports are unavailable")
		return
	}
	jobs, err := s.Imports.Jobs(r.Context(), 50)
	if err != nil {
		s.fail(w, err)
		return
	}
	id, _ := s.identify(r)
	if id.global {
		writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
		return
	}
	visible := make([]imports.Job, 0, len(jobs))
	for _, j := range jobs {
		if _, write, err := s.Users.SiteAccess(r.Context(), id.userID, id.role, j.SiteID); err == nil && write {
			visible = append(visible, j)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": visible})
}

func (s *Server) importGet(w http.ResponseWriter, r *http.Request) {
	if s.Imports == nil {
		writeError(w, http.StatusInternalServerError, "internal", "imports are unavailable")
		return
	}
	job, err := s.Imports.Job(r.Context(), r.PathValue("id"))
	if err != nil {
		s.importFail(w, err)
		return
	}
	if id, ok := s.identify(r); ok && !id.global {
		if _, write, err := s.Users.SiteAccess(r.Context(), id.userID, id.role, job.SiteID); err != nil || !write {
			writeError(w, http.StatusForbidden, "forbidden", "no access to this site")
			return
		}
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) importFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, imports.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, imports.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", err.Error())
	case errors.Is(err, imports.ErrInvalid):
		writeError(w, http.StatusUnprocessableEntity, "invalid", err.Error())
	default:
		s.fail(w, err)
	}
}
