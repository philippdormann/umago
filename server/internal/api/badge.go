package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/philippdormann/umago/server/internal/stats"
)

// Public visitor badge: a shields-style SVG served at /badge/<site>.svg
// (site id or domain). Aggregate counts only — safe to publish — and
// cached so a README embedding it costs one rollup query per window.

type badgeData struct {
	SiteID  string `json:"site_id"`
	Domain  string `json:"domain"`
	Metric  string `json:"metric"`
	Range   string `json:"range,omitempty"`
	Label   string `json:"label"`
	Value   int    `json:"value"`
	Display string `json:"display"`
}

func (s *Server) badgeSite(r *http.Request) (siteID, domain string, ok bool) {
	slug := strings.TrimSpace(r.PathValue("slug"))
	slug = strings.TrimSuffix(strings.TrimSuffix(slug, ".svg"), ".json")
	if slug == "" {
		slug = strings.TrimSpace(r.URL.Query().Get("site"))
	}
	if slug == "" {
		return "", "", false
	}
	// Site id first, then domain.
	if st, err := s.Sites.Get(r.Context(), slug); err == nil {
		return st.ID, st.Domain, st.BadgeEnabled
	}
	list, _ := s.Sites.List(r.Context())
	for _, st := range list {
		if strings.EqualFold(st.Domain, slug) || strings.EqualFold(st.Name, slug) {
			return st.ID, st.Domain, st.BadgeEnabled
		}
	}
	return "", "", false
}

func (s *Server) badgeData(r *http.Request) (badgeData, bool) {
	siteID, domain, enabled := s.badgeSite(r)
	if siteID == "" || !enabled {
		return badgeData{}, false
	}
	q := r.URL.Query()
	metric := strings.ToLower(q.Get("metric"))
	if metric == "" {
		metric = "visitors"
	}
	if metric != "visitors" && metric != "pageviews" && metric != "live" {
		metric = "visitors"
	}
	now := s.Now()
	var value int
	rng := ""
	switch metric {
	case "live":
		v, _ := s.Stats.LiveVisitors(r.Context(), siteID, now)
		value = v
	default:
		rng = q.Get("range")
		if rng == "" {
			rng = "30d"
		}
		if !stats.ValidRange(rng) || rng == "custom" {
			rng = "30d"
		}
		// No freshen here: this endpoint is unauthenticated and embedded
		// in READMEs, so it must never trigger an all-sites rollup
		// rebuild. The minute ticker plus the 300s cache below keep
		// badges fresh enough.
		from, to, _ := stats.Window(rng, now)
		col := "visitors"
		if metric == "pageviews" {
			col = "pageviews"
		}
		// SUM over the dim='total' rollup rows (daily uniques summed,
		// the same convention as the dashboard totals).
		var v int
		err := s.DB.QueryRowContext(r.Context(),
			fmt.Sprintf(`SELECT COALESCE(SUM(%s),0) FROM daily_stats WHERE site_id = ? AND dim = 'total' AND day >= ? AND day < ?`, col),
			siteID, from.Format("2006-01-02"), to.Format("2006-01-02")).Scan(&v)
		if err != nil {
			return badgeData{}, false
		}
		value = v
		_ = to
	}
	label := strings.TrimSpace(q.Get("label"))
	if label == "" {
		switch metric {
		case "pageviews":
			label = "pageviews"
		case "live":
			label = "online now"
		default:
			label = "visitors"
		}
		if rng != "" && rng != "30d" {
			label += " " + rng
		}
	}
	if len(label) > 40 {
		label = label[:40]
	}
	return badgeData{
		SiteID: siteID, Domain: domain, Metric: metric, Range: rng,
		Label: label, Value: value, Display: compactCount(value),
	}, true
}

// compactCount renders 1234567 as 1.2M, the shields/readme convention.
func compactCount(n int) string {
	f := float64(n)
	switch {
	case f >= 1e9:
		return strconv.FormatFloat(f/1e9, 'f', 1, 64) + "B"
	case f >= 1e6:
		return strconv.FormatFloat(f/1e6, 'f', 1, 64) + "M"
	case f >= 1e3:
		s := strconv.FormatFloat(f/1e3, 'f', 1, 64)
		return strings.TrimSuffix(s, ".0") + "k"
	default:
		return strconv.Itoa(n)
	}
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}

// badgeWidth approximates Verdana 11px at ~6.1px per character (shields
// uses a measured table; this keeps badges aligned to within a pixel).
func badgeWidth(text string) int {
	return int(float64(len(text))*6.1) + 10
}

// badgeDispatch routes /badge/<slug>.svg|json (ServeMux wildcards must
// own a whole segment, so the suffix is parsed here).
func (s *Server) badgeDispatch(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(strings.ToLower(r.URL.Path), ".json") {
		s.badgeJSON(w, r)
		return
	}
	s.badgeSVG(w, r)
}

func (s *Server) badgeSVG(w http.ResponseWriter, r *http.Request) {
	d, ok := s.badgeData(r)
	if !ok {
		w.Header().Set("Cache-Control", "no-store")
		writeError(w, http.StatusNotFound, "not_found", "no such badge")
		return
	}
	q := r.URL.Query()
	color := "#007ec6"
	if c := strings.TrimSpace(q.Get("color")); validHexColor(c) {
		color = c
	} else if st, err := s.Sites.Get(r.Context(), d.SiteID); err == nil && st.Accent != "" {
		color = st.Accent
	}
	label, value := d.Label, d.Display
	if q.Get("theme") == "for-the-badge" {
		label, value = strings.ToUpper(label), strings.ToUpper(value)
	}
	lw, vw := badgeWidth(label), badgeWidth(value)
	total := lw + vw
	cache := "public, max-age=300"
	if d.Metric == "live" {
		cache = "public, max-age=5"
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", cache)
	w.Header().Set("Access-Control-Allow-Origin", "*")
	svg := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="20" role="img" aria-label="%s: %s"><title>%s: %s</title><rect width="%d" height="20" fill="#555555"/><rect x="%d" width="%d" height="20" fill="%s"/><g fill="#ffffff" font-family="Verdana,Geneva,sans-serif" font-size="11"><text x="5" y="14">%s</text><text x="%d" y="14">%s</text></g></svg>`,
		total, xmlEscape(label), xmlEscape(value), xmlEscape(label), xmlEscape(value),
		lw, lw, vw, color, xmlEscape(label), lw+5, xmlEscape(value))
	_, _ = w.Write([]byte(svg))
}

func (s *Server) badgeJSON(w http.ResponseWriter, r *http.Request) {
	d, ok := s.badgeData(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such badge")
		return
	}
	if d.Metric == "live" {
		w.Header().Set("Cache-Control", "public, max-age=5")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=300")
	}
	writeJSON(w, http.StatusOK, d)
}

func validHexColor(c string) bool {
	if len(c) != 4 && len(c) != 7 {
		return false
	}
	if c[0] != '#' {
		return false
	}
	for _, r := range c[1:] {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}
