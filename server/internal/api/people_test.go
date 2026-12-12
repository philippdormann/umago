package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/philippdormann/umago/server/internal/people"
)

func TestPeopleEndpoints(t *testing.T) {
	s := newServer(t, "", "")
	s.People = people.New(s.DB)
	h := s.Handler()
	rr := do(t, h, "POST", "/api/v1/sites", map[string]any{"name": "Example", "domain": "example.com"}, nil)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create site: %d %s", rr.Code, rr.Body)
	}
	var site struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &site); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, row := range []struct {
		day    string
		user   string
		pv, ev int
	}{
		{"2026-01-05", "user-1", 3, 1},
		{"2026-01-05", "user-2", 1, 0},
	} {
		if _, err := s.DB.ExecContext(ctx, `INSERT INTO daily_users (site_id, day, distinct_id, pageviews, events, visits)
			VALUES (?, ?, ?, ?, ?, 1)`, site.ID, row.day, row.user, row.pv, row.ev); err != nil {
			t.Fatal(err)
		}
	}

	rr = do(t, h, "GET", "/api/v1/sites/"+site.ID+"/people", nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("people: %d %s", rr.Code, rr.Body)
	}
	var list struct {
		People []people.PersonRow `json:"people"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.People) != 2 {
		t.Fatalf("people: %+v", list.People)
	}

	rr = do(t, h, "GET", "/api/v1/sites/"+site.ID+"/person?distinct_id=user-1", nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("person: %d %s", rr.Code, rr.Body)
	}
	var prof people.Profile
	if err := json.Unmarshal(rr.Body.Bytes(), &prof); err != nil {
		t.Fatal(err)
	}
	if prof.DistinctID != "user-1" || prof.ActiveDays != 1 || prof.Pageviews != 3 {
		t.Fatalf("profile: %+v", prof)
	}

	rr = do(t, h, "GET", "/api/v1/sites/"+site.ID+"/person?distinct_id=ghost", nil, nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("ghost person: %d %s, want 404", rr.Code, rr.Body)
	}

	rr = do(t, h, "GET", "/api/v1/sites/"+site.ID+"/cohorts", nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("cohorts: %d %s", rr.Code, rr.Body)
	}
	var rep people.CohortReport
	if err := json.Unmarshal(rr.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.IdentifiedUsers != 2 || len(rep.Cohorts) != 1 || rep.Cohorts[0].Users != 2 {
		t.Fatalf("cohorts: %+v", rep)
	}
}
