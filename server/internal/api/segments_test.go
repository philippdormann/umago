package api

import (
	"context"
	"encoding/json"
	"net/url"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/rollup"
	"github.com/philippdormann/umago/server/internal/segments"
	"github.com/philippdormann/umago/server/internal/stats"
	"github.com/philippdormann/umago/server/internal/users"
)

func testSegmentConditions() stats.Conditions {
	return stats.Conditions{
		{Dim: "ref", Op: stats.OpContains, Values: []string{"google"}},
		{Dim: "browser", Op: stats.OpIs, Values: []string{"Chrome", "Safari"}},
	}
}

func TestSegmentsAPIAndOperatorFilters(t *testing.T) {
	s := newServer(t, "", "")
	h := s.Handler()
	fixed := time.Date(2026, 9, 3, 12, 30, 0, 0, time.UTC)
	s.Now = func() time.Time { return fixed }
	s.TrustProxy = true

	rr := do(t, h, "POST", "/api/v1/sites", map[string]any{"domain": "example.com"}, nil)
	var site siteView
	_ = json.Unmarshal(rr.Body.Bytes(), &site)
	hit := func(ua, ip, ref, path string) {
		t.Helper()
		do(t, h, "POST", "/api/v1/collect", map[string]any{"s": site.ID, "u": "https://example.com" + path, "r": ref, "w": 1440, "tz": "Europe/London"}, map[string]string{"User-Agent": ua, "X-Forwarded-For": ip})
	}
	hit(chromeMac, "1.1.1.1", "https://www.google.com/", "/pricing")
	hit(safariPhone, "2.2.2.2", "", "/blog")
	if err := s.Writer.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := rollup.Run(context.Background(), s.DB, s.Log, fixed); err != nil {
		t.Fatal(err)
	}

	create := do(t, h, "POST", "/api/v1/segments", map[string]any{
		"site_id": site.ID, "name": "Search visitors", "scope": "site", "conditions": testSegmentConditions(),
	}, nil)
	if create.Code != 201 {
		t.Fatalf("create: %d %s", create.Code, create.Body)
	}
	var seg segments.Segment
	_ = json.Unmarshal(create.Body.Bytes(), &seg)
	if seg.Scope != "site" || len(seg.Conditions) != 2 || seg.Conditions[0].Op != stats.OpContains {
		t.Fatalf("stored segment: %+v", seg)
	}

	list := do(t, h, "GET", "/api/v1/segments?site="+site.ID, nil, nil)
	var listed struct{ Segments []segments.Segment }
	_ = json.Unmarshal(list.Body.Bytes(), &listed)
	if list.Code != 200 || len(listed.Segments) != 1 || listed.Segments[0].ID != seg.ID {
		t.Fatalf("list: %d %s", list.Code, list.Body)
	}

	// Applying the saved conditions through the URL narrows the dashboard.
	q := url.Values{}
	b, _ := json.Marshal(seg.Conditions)
	q.Set("f", string(b))
	q.Set("range", "7d")
	statsRR := do(t, h, "GET", "/api/v1/sites/"+site.ID+"/stats?"+q.Encode(), nil, nil)
	if statsRR.Code != 200 {
		t.Fatalf("segmented stats: %d %s", statsRR.Code, statsRR.Body)
	}
	var resp struct{ Stats stats.Summary }
	_ = json.Unmarshal(statsRR.Body.Bytes(), &resp)
	if resp.Stats.Totals.Visitors != 1 || len(resp.Stats.Conditions) != 2 || len(resp.Stats.Filters) != 0 {
		t.Fatalf("segmented totals: %+v filters=%v", resp.Stats.Totals, resp.Stats.Filters)
	}

	// Flat dashboard links still work and still populate filters.
	flat := do(t, h, "GET", "/api/v1/sites/"+site.ID+"/stats?range=7d&page=%2Fblog", nil, nil)
	var flatResp struct{ Stats stats.Summary }
	_ = json.Unmarshal(flat.Body.Bytes(), &flatResp)
	if flat.Code != 200 || flatResp.Stats.Filters["page"] != "/blog" || flatResp.Stats.Totals.Visitors != 1 {
		t.Fatalf("flat compatibility: %d %+v", flat.Code, flatResp.Stats.Totals)
	}

	update := do(t, h, "PUT", "/api/v1/segments/"+seg.ID, map[string]any{
		"name": "Renamed", "conditions": stats.Conditions{{Dim: "country", Op: stats.OpIsNot, Values: []string{"US"}}},
	}, nil)
	if update.Code != 200 {
		t.Fatalf("update: %d %s", update.Code, update.Body)
	}
	var updated segments.Segment
	_ = json.Unmarshal(update.Body.Bytes(), &updated)
	if updated.Name != "Renamed" || updated.Conditions[0].Op != stats.OpIsNot {
		t.Fatalf("updated: %+v", updated)
	}

	if del := do(t, h, "DELETE", "/api/v1/segments/"+seg.ID, nil, nil); del.Code != 204 {
		t.Fatalf("delete: %d %s", del.Code, del.Body)
	}
	list = do(t, h, "GET", "/api/v1/segments?site="+site.ID, nil, nil)
	_ = json.Unmarshal(list.Body.Bytes(), &listed)
	if len(listed.Segments) != 0 {
		t.Fatalf("segment should be gone: %s", list.Body)
	}

	bad := do(t, h, "POST", "/api/v1/segments", map[string]any{"site_id": site.ID, "name": "Broken", "conditions": nil}, nil)
	if bad.Code != 422 {
		t.Fatalf("invalid segment: %d %s", bad.Code, bad.Body)
	}
}

func TestSegmentsAPIPersonalArePrivate(t *testing.T) {
	s := newServer(t, "admin", "password")
	s.Users = users.New(s.DB)
	s.Admin.SetUsers(s.Users)
	h := s.Handler()
	ctx := context.Background()
	alice, err := s.Users.Create(ctx, "alice", "password1", users.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := s.Users.Create(ctx, "bob", "password2", users.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Users.Create(ctx, "root", "password0", users.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	rr := doAs(t, h, "POST", "/api/v1/sites", map[string]any{"domain": "example.com"}, "root", "password0")
	var site siteView
	_ = json.Unmarshal(rr.Body.Bytes(), &site)

	create := func(user, pass, name string) segments.Segment {
		t.Helper()
		rr := doAs(t, h, "POST", "/api/v1/segments", map[string]any{
			"site_id": site.ID, "name": name, "scope": "user", "conditions": testSegmentConditions(),
		}, user, pass)
		if rr.Code != 201 {
			t.Fatalf("create %s: %d %s", name, rr.Code, rr.Body)
		}
		var seg segments.Segment
		_ = json.Unmarshal(rr.Body.Bytes(), &seg)
		return seg
	}
	a := create("alice", "password1", "Alice's")
	b := create("bob", "password2", "Bob's")
	if a.UserID != alice.ID || b.UserID != bob.ID {
		t.Fatalf("owners: %+v %+v", a, b)
	}

	list := doAs(t, h, "GET", "/api/v1/segments?site="+site.ID, nil, "alice", "password1")
	var out struct{ Segments []segments.Segment }
	_ = json.Unmarshal(list.Body.Bytes(), &out)
	if len(out.Segments) != 1 || out.Segments[0].ID != a.ID {
		t.Fatalf("alice's list: %s", list.Body)
	}
	forbidden := doAs(t, h, "PUT", "/api/v1/segments/"+b.ID, map[string]any{"name": "Stolen", "conditions": testSegmentConditions()}, "alice", "password1")
	if forbidden.Code != 403 {
		t.Fatalf("alice must not edit bob's segment: %d %s", forbidden.Code, forbidden.Body)
	}

	// A shared segment is visible to every member with site access.
	shared := doAs(t, h, "POST", "/api/v1/segments", map[string]any{
		"site_id": site.ID, "name": "Shared", "scope": "site", "conditions": testSegmentConditions(),
	}, "root", "password0")
	if shared.Code != 201 {
		t.Fatalf("shared create: %d %s", shared.Code, shared.Body)
	}
	list = doAs(t, h, "GET", "/api/v1/segments?site="+site.ID, nil, "bob", "password2")
	_ = json.Unmarshal(list.Body.Bytes(), &out)
	if len(out.Segments) != 2 {
		t.Fatalf("bob should see own and shared: %s", list.Body)
	}
}
