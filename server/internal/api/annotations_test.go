package api

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/annotations"
)

func TestAnnotationCRUD(t *testing.T) {
	s := newServer(t, "", "")
	fixed := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return fixed }
	h := s.Handler()

	rr := do(t, h, "POST", "/api/v1/sites", map[string]any{"name": "A", "domain": "example.com"}, nil)
	if rr.Code != 201 {
		t.Fatalf("create site: %d %s", rr.Code, rr.Body)
	}
	var site siteView
	_ = json.Unmarshal(rr.Body.Bytes(), &site)
	base := "/api/v1/sites/" + site.ID + "/annotations"

	create := func(body map[string]any) (int, annotations.Annotation) {
		rr := do(t, h, "POST", base, body, nil)
		var a annotations.Annotation
		_ = json.Unmarshal(rr.Body.Bytes(), &a)
		return rr.Code, a
	}
	code, a := create(map[string]any{"ts": fixed.Add(-time.Hour).Format(time.RFC3339), "text": "Launch", "color": "#ff0000"})
	if code != 201 || a.ID == "" || a.Text != "Launch" || a.Color != "#ff0000" || a.SiteID != site.ID {
		t.Fatalf("create: %d %+v", code, a)
	}
	if a.CreatedAt == "" || a.UpdatedAt == "" {
		t.Fatalf("timestamps missing: %+v", a)
	}

	list := func(path string) []annotations.Annotation {
		rr := do(t, h, "GET", path, nil, nil)
		if rr.Code != 200 {
			t.Fatalf("list: %d %s", rr.Code, rr.Body)
		}
		var out struct {
			Annotations []annotations.Annotation `json:"annotations"`
		}
		_ = json.Unmarshal(rr.Body.Bytes(), &out)
		return out.Annotations
	}
	if got := list(base + "?range=24h"); len(got) != 1 || got[0].ID != a.ID {
		t.Fatalf("list in range: %+v", got)
	}
	if got := list(base + "?range=custom&from=2026-09-01&to=2026-09-02"); len(got) != 0 {
		t.Fatalf("out-of-range note returned: %+v", got)
	}
	if got := list(base); len(got) != 1 {
		t.Fatalf("list without range should return all: %+v", got)
	}

	rr = do(t, h, "PUT", base+"/"+a.ID, map[string]any{"text": "Launch day", "color": "#0af"}, nil)
	if rr.Code != 200 {
		t.Fatalf("update: %d %s", rr.Code, rr.Body)
	}
	var updated annotations.Annotation
	_ = json.Unmarshal(rr.Body.Bytes(), &updated)
	if updated.Text != "Launch day" || updated.Color != "#0af" || updated.Ts != a.Ts {
		t.Fatalf("update result: %+v", updated)
	}
	if got := list(base); len(got) != 1 || got[0].Text != "Launch day" {
		t.Fatalf("list after update: %+v", got)
	}

	if code, _ := create(map[string]any{"ts": "nope"}); code != 422 {
		t.Fatalf("bad ts: %d", code)
	}
	if code, _ := create(map[string]any{"ts": fixed.Format(time.RFC3339), "color": "red"}); code != 422 {
		t.Fatalf("bad colour: %d", code)
	}
	if rr := do(t, h, "PUT", base+"/missing", map[string]any{"text": "x"}, nil); rr.Code != 404 {
		t.Fatalf("update missing: %d", rr.Code)
	}
	if rr := do(t, h, "DELETE", base+"/"+a.ID, nil, nil); rr.Code != 204 {
		t.Fatalf("delete: %d %s", rr.Code, rr.Body)
	}
	if rr := do(t, h, "DELETE", base+"/"+a.ID, nil, nil); rr.Code != 404 {
		t.Fatalf("delete twice: %d", rr.Code)
	}
	if got := list(base); len(got) != 0 {
		t.Fatalf("list after delete: %+v", got)
	}

	// Deleting the site removes its notes with it.
	if _, err := s.Annotations.Create(context.Background(), site.ID, annotations.CreateInput{Ts: fixed.Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	if rr := do(t, h, "DELETE", "/api/v1/sites/"+site.ID, nil, nil); rr.Code != 204 {
		t.Fatalf("delete site: %d", rr.Code)
	}
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM annotations`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("annotations after site delete: %d, %v", n, err)
	}
}
