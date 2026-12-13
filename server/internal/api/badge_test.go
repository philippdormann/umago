package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// badgeTestSite creates a badge-enabled site with 120 visitors over the
// last three seeded days, and returns its handler and domain.
func badgeTestSite(t *testing.T) (http.Handler, string) {
	t.Helper()
	s := newServer(t, "", "")
	h := s.Handler()
	rr := do(t, h, "POST", "/api/v1/sites", map[string]any{"domain": "styled.example.com"}, nil)
	if rr.Code != 201 {
		t.Fatalf("create site: %d %s", rr.Code, rr.Body.String())
	}
	var site struct{ ID string }
	_ = json.Unmarshal(rr.Body.Bytes(), &site)
	now := time.Now().UTC()
	for i := 2; i < 5; i++ {
		seedDailyTotal(t, s, site.ID, now.AddDate(0, 0, -i), 100, 40)
	}
	return h, "styled.example.com"
}

func badgeSVG(t *testing.T, h http.Handler, path string) string {
	t.Helper()
	rr := do(t, h, "GET", path, nil, nil)
	if rr.Code != 200 {
		t.Fatalf("GET %s: %d %s", path, rr.Code, rr.Body.String())
	}
	return rr.Body.String()
}

func TestBadgeStyles(t *testing.T) {
	h, domain := badgeTestSite(t)
	cases := []struct {
		name  string
		query string
		want  []string
	}{
		{"default is flat", "", []string{`height="20"`, `rx="3"`, ">120</text>"}},
		{"flat", "style=flat", []string{`height="20"`, `rx="3"`}},
		{"flat-square", "style=flat-square", []string{`height="20"`, `rx="0"`}},
		{"plastic", "style=plastic", []string{`<linearGradient`, `fill="url(#p)"`}},
		{"for-the-badge", "style=for-the-badge", []string{`height="28"`, ">VISITORS 7D</text>"}},
		{"theme alias", "theme=for-the-badge", []string{`height="28"`, ">VISITORS 7D</text>"}},
		{"social", "style=social", []string{`fill="#f6f8fa"`, `stroke="#d5d9de"`, `font-weight="bold"`}},
		{"unknown style falls back to flat", "style=wobbly", []string{`height="20"`, `rx="3"`}},
		{"labelColor recolours label", "labelColor=%23ff0000", []string{`fill="#ff0000"`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svg := badgeSVG(t, h, "/badge/"+domain+".svg?range=7d&"+tc.query)
			for _, want := range tc.want {
				if !strings.Contains(svg, want) {
					t.Fatalf("badge %q missing %q:\n%s", tc.query, want, svg)
				}
			}
		})
	}
}

func TestBadgePoweredBy(t *testing.T) {
	h, domain := badgeTestSite(t)
	svg := badgeSVG(t, h, "/badge/"+domain+".svg?metric=powered")
	// Width regression lock: "umago" (wide m) must fit its segment —
	// label "powered by" (63.6px + 12 pad + 18 icon) + value (36.5 + 12).
	for _, want := range []string{"powered by", ">umago</text>", umagoIndigo, `fill="` + umagoIndigo + `"`, `width="141"`} {
		if !strings.Contains(svg, want) {
			t.Fatalf("powered badge missing %q:\n%s", want, svg)
		}
	}
	// The alias and a custom value both work.
	svg = badgeSVG(t, h, "/badge/"+domain+".svg?metric=powered-by&value=selfhosted")
	if !strings.Contains(svg, ">selfhosted</text>") {
		t.Fatalf("powered-by alias/custom value:\n%s", svg)
	}
	// JSON reports the static badge, and it caches for an hour.
	rr := do(t, h, "GET", "/badge/"+domain+".json?metric=powered", nil, nil)
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"metric":"powered"`) || !strings.Contains(rr.Body.String(), `"display":"umago"`) {
		t.Fatalf("powered json: %d %s", rr.Code, rr.Body.String())
	}
	if cc := rr.Header().Get("Cache-Control"); cc != "public, max-age=3600" {
		t.Fatalf("powered cache %q", cc)
	}
}

func TestBadgeLogoParam(t *testing.T) {
	h, domain := badgeTestSite(t)
	plain := badgeSVG(t, h, "/badge/"+domain+".svg?range=7d")
	if strings.Contains(plain, umagoIndigo) {
		t.Fatalf("plain badge unexpectedly carries the Umago mark:\n%s", plain)
	}
	withLogo := badgeSVG(t, h, "/badge/"+domain+".svg?range=7d&logo=umago")
	if !strings.Contains(withLogo, umagoIndigo) || !strings.Contains(withLogo, `stroke="#ffffff"`) {
		t.Fatalf("logo badge missing the mark:\n%s", withLogo)
	}
	// A light label segment flips the U to dark so the mark stays visible.
	light := badgeSVG(t, h, "/badge/"+domain+".svg?range=7d&logo=umago&labelColor=%23eeeeee")
	if !strings.Contains(light, `stroke="#24292f"`) {
		t.Fatalf("light-label badge should use a dark U:\n%s", light)
	}
}
