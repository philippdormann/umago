package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/philippdormann/umago/server/internal/users"
)

func TestSharePasswordAndSegmentLock(t *testing.T) {
	s := newPlatformServer(t)
	h := s.Handler()
	admin := func(method, path string, body any) *httptestRecorder {
		return doAs(t, h, method, path, body, "root", "root-password")
	}
	site := admin("POST", "/api/v1/sites", map[string]any{"domain": "shared.example"})
	if site.Code != 201 {
		t.Fatalf("site: %d %s", site.Code, site.Body)
	}
	var st struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(site.Body.Bytes(), &st)

	seg := admin("POST", "/api/v1/segments", map[string]any{
		"site_id": st.ID, "name": "Google visitors", "scope": "site",
		"conditions": []map[string]any{{"dim": "ref", "op": "contains", "values": []string{"google"}}},
	})
	if seg.Code != 201 {
		t.Fatalf("segment: %d %s", seg.Code, seg.Body)
	}
	var segment struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(seg.Body.Bytes(), &segment)

	created := admin("POST", "/api/v1/sites/"+st.ID+"/shares", map[string]any{
		"password": "correct horse", "segment_id": segment.ID,
	})
	if created.Code != 201 {
		t.Fatalf("share: %d %s", created.Code, created.Body)
	}
	var sh users.Share
	_ = json.Unmarshal(created.Body.Bytes(), &sh)
	if !sh.PasswordProtected || sh.SegmentID != segment.ID || sh.SegmentName != "Google visitors" {
		t.Fatalf("share metadata: %+v", sh)
	}
	if sh.Token() != "" || sh.CreatedBy == "" {
		t.Fatal("share response must not carry the unlock token")
	}

	path := "/api/v1/share/" + sh.Slug
	if rr := do(t, h, http.MethodGet, path, nil, nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("locked share: %d %s", rr.Code, rr.Body)
	}
	if rr := do(t, h, http.MethodPost, path+"/unlock", map[string]any{"password": "wrong"}, nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d %s", rr.Code, rr.Body)
	}
	unlock := do(t, h, http.MethodPost, path+"/unlock", map[string]any{"password": "correct horse"}, nil)
	if unlock.Code != http.StatusNoContent || unlock.Header().Get("Set-Cookie") == "" {
		t.Fatalf("unlock: %d %s", unlock.Code, unlock.Body)
	}
	// The cookie issued by the unlock response carries the raw token;
	// only its hash is stored server-side.
	setCookie := unlock.Header().Get("Set-Cookie")
	pair, _, _ := strings.Cut(setCookie, ";")
	if pair == "" {
		t.Fatal("unlock did not set a cookie")
	}
	cookie := map[string]string{"Cookie": pair}
	if rr := do(t, h, http.MethodGet, path, nil, cookie); rr.Code != http.StatusOK {
		t.Fatalf("unlocked share: %d %s", rr.Code, rr.Body)
	}
	if rr := do(t, h, http.MethodGet, path+"/widget", nil, cookie); rr.Code != http.StatusOK {
		t.Fatalf("widget: %d %s", rr.Code, rr.Body)
	}
	if rr := do(t, h, http.MethodGet, path+"/widget", nil, nil); rr.Code != http.StatusNotFound {
		t.Fatalf("locked widget: %d %s", rr.Code, rr.Body)
	}
	// A segment-locked share must not read the unfiltered per-site API:
	// its segment is only enforced by the dedicated share endpoint above.
	if rr := do(t, h, http.MethodGet, "/api/v1/sites/"+st.ID+"/stats?range=24h&share="+sh.Slug, nil, cookie); rr.Code != http.StatusUnauthorized {
		t.Fatalf("share-scoped stats for locked share: %d %s", rr.Code, rr.Body)
	}
	// Nor may any share identity reach non-analytics endpoints.
	if rr := do(t, h, http.MethodGet, "/api/v1/sites/"+st.ID+"/people?share="+sh.Slug, nil, cookie); rr.Code != http.StatusUnauthorized {
		t.Fatalf("share-scoped people: %d %s", rr.Code, rr.Body)
	}

	// Clearing the password keeps the slug and the segment lock.
	updated := admin("PUT", "/api/v1/sites/"+st.ID+"/shares/"+sh.ID, map[string]any{"clear_password": true})
	if updated.Code != http.StatusOK {
		t.Fatalf("update share: %d %s", updated.Code, updated.Body)
	}
	if rr := do(t, h, http.MethodGet, path, nil, nil); rr.Code != http.StatusOK {
		t.Fatalf("unprotected share: %d %s", rr.Code, rr.Body)
	}
}

func TestShareRejectsForeignSegment(t *testing.T) {
	s := newPlatformServer(t)
	h := s.Handler()
	admin := func(method, path string, body any) *httptestRecorder {
		return doAs(t, h, method, path, body, "root", "root-password")
	}
	site := admin("POST", "/api/v1/sites", map[string]any{"domain": "one.example"})
	var st struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(site.Body.Bytes(), &st)
	rr := admin("POST", "/api/v1/sites/"+st.ID+"/shares", map[string]any{"segment_id": "seg_missing"})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("foreign segment: %d %s", rr.Code, rr.Body)
	}
}
