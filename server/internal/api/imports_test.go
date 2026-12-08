package api

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// serveUpload builds the multipart body the Settings UI sends and runs it
// through the router, keeping the body and its boundary together.
func serveUpload(t *testing.T, h http.Handler, method, path, siteID, format, filename string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("site_id", siteID)
	_ = w.WriteField("format", format)
	part, err := w.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(body)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestImportEndpoints(t *testing.T) {
	s := newServer(t, "", "")
	h := s.Handler()
	rr := do(t, h, "POST", "/api/v1/sites", map[string]any{"name": "Example", "domain": "https://example.com"}, nil)
	if rr.Code != 201 {
		t.Fatalf("site: %d %s", rr.Code, rr.Body)
	}
	var site siteView
	_ = json.Unmarshal(rr.Body.Bytes(), &site)

	csv := []byte("date,path,hostname,views,visitors,country\n2026-09-03,/docs,example.com,2,1,FR\n")
	rr = serveUpload(t, h, "POST", "/api/v1/imports/preview", site.ID, "goatcounter", "export.csv", csv)
	if rr.Code != 200 {
		t.Fatalf("preview: %d %s", rr.Code, rr.Body)
	}
	var preview struct {
		Rows   int `json:"rows"`
		Events int `json:"events"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &preview)
	if preview.Rows != 1 || preview.Events != 2 {
		t.Fatalf("preview: %+v", preview)
	}
	var raw int
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&raw)
	if raw != 0 {
		t.Fatal("preview wrote events")
	}

	rr = serveUpload(t, h, "POST", "/api/v1/imports", site.ID, "goatcounter", "export.csv", csv)
	if rr.Code != 202 {
		t.Fatalf("start: %d %s", rr.Code, rr.Body)
	}
	var job struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &job)
	if job.ID == "" {
		t.Fatal("no job id")
	}

	deadline := time.Now().Add(10 * time.Second)
	var done struct {
		Status         string `json:"status"`
		EventsInserted int    `json:"events_inserted"`
		RowsProcessed  int    `json:"rows_processed"`
	}
	for time.Now().Before(deadline) {
		rr = do(t, h, "GET", "/api/v1/imports/"+job.ID, nil, nil)
		if rr.Code != 200 {
			t.Fatalf("status: %d %s", rr.Code, rr.Body)
		}
		_ = json.Unmarshal(rr.Body.Bytes(), &done)
		if done.Status == "complete" || done.Status == "failed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if done.Status != "complete" || done.EventsInserted != 2 || done.RowsProcessed != 2 {
		t.Fatalf("job: %+v", done)
	}

	rr = do(t, h, "GET", "/api/v1/imports", nil, nil)
	if rr.Code != 200 || !bytes.Contains(rr.Body.Bytes(), []byte(job.ID)) {
		t.Fatalf("list: %d %s", rr.Code, rr.Body)
	}
	rr = serveUpload(t, h, "POST", "/api/v1/imports", site.ID, "goatcounter", "other.csv", csv)
	var replay struct{ ID string }
	_ = json.Unmarshal(rr.Body.Bytes(), &replay)
	if rr.Code != 202 || replay.ID != job.ID {
		t.Fatalf("replay: %d %+v", rr.Code, replay)
	}
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&raw)
	if raw != 2 {
		t.Fatalf("replay duplicated events: %d", raw)
	}
}

func TestImportEndpointValidation(t *testing.T) {
	s := newServer(t, "", "")
	h := s.Handler()
	rr := do(t, h, "POST", "/api/v1/sites", map[string]any{"name": "Example", "domain": "example.com"}, nil)
	var site siteView
	_ = json.Unmarshal(rr.Body.Bytes(), &site)

	csv := []byte("date,path,hostname,views\n2026-09-03,/docs,example.com,1\n")
	if rr := serveUpload(t, h, "POST", "/api/v1/imports/preview", "site_missing", "goatcounter", "x.csv", csv); rr.Code != 422 {
		t.Fatalf("unknown site: %d", rr.Code)
	}
	if rr := serveUpload(t, h, "POST", "/api/v1/imports", site.ID, "unknown", "x.csv", csv); rr.Code != 422 {
		t.Fatalf("unknown format: %d", rr.Code)
	}
	if rr := do(t, h, "GET", "/api/v1/imports/imp_missing", nil, nil); rr.Code != 404 {
		t.Fatalf("unknown job: %d", rr.Code)
	}
	if rr := do(t, h, "GET", "/api/v1/imports", nil, nil); rr.Code != 200 {
		t.Fatalf("list: %d", rr.Code)
	}
}
