package api

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/philippdormann/umago/server/internal/stats"
)

// Public visitor badge: a shields-style SVG served at /badge/<site>.svg
// (site id or domain). Aggregate counts only — safe to publish — and
// cached so a README embedding it costs one rollup query per window.
//
// Styles (?style=): flat (default), flat-square, plastic, for-the-badge
// and social; the legacy ?theme=for-the-badge alias still works.
// Metrics (?metric=): visitors (default), pageviews, live, and powered —
// a static "powered by umago" badge carrying the Umago mark, meant to
// link back at the Umago instance. ?logo=umago adds the mark to any
// badge's label segment, ?labelColor=#hex recolours that segment and
// ?value= overrides the powered badge's right-hand text.

const umagoIndigo = "#6f79f2" // sampled from the Umago mark

// umagoIcon renders the Umago mark — a U holding two bars, with three
// sparks at its upper left — scaled into a size×size box at (x, y).
// uColor is the U's colour: white on dark segments, dark on light ones.
// The bars and sparks are always indigo. A vector (not the PNG logo) so
// badges stay tiny and self-contained when embedded as images.
func umagoIcon(x, y, size int, uColor string) string {
	return fmt.Sprintf(`<g transform="translate(%d %d) scale(%.3f)" fill="none"><path d="M24 36 V62 A29 29 0 0 0 80 62 V36" stroke="%s" stroke-width="14" stroke-linecap="round"/><g fill="%s"><rect x="40" y="52" width="10" height="24" rx="5"/><rect x="58" y="42" width="10" height="34" rx="5"/><rect x="2" y="35" width="12" height="7" rx="3.5"/><rect x="8.5" y="17.5" width="17" height="7" rx="3.5" transform="rotate(45 17 21)"/><rect x="29.5" y="6" width="7" height="16" rx="3.5" transform="rotate(18 33 14)"/></g></g>`,
		x, y, float64(size)/100, uColor, umagoIndigo)
}

// isLightHex reports whether a #rgb/#rrggbb colour reads as light, so
// badge icons drawn on it can switch from white to a dark U.
func isLightHex(c string) bool {
	if len(c) == 4 {
		c = "#" + string([]byte{c[1], c[1], c[2], c[2], c[3], c[3]})
	}
	if len(c) != 7 {
		return false
	}
	n, err := strconv.ParseInt(c[1:], 16, 32)
	if err != nil {
		return false
	}
	r := float64((n>>16)&0xff) / 255
	g := float64((n>>8)&0xff) / 255
	b := float64(n&0xff) / 255
	return 0.2126*r+0.7152*g+0.0722*b > 0.6
}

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
	if metric == "powered-by" {
		metric = "powered"
	}
	if metric == "" {
		metric = "visitors"
	}
	if metric != "visitors" && metric != "pageviews" && metric != "live" && metric != "powered" {
		metric = "visitors"
	}
	now := s.Now()
	var value int
	var display string
	rng := ""
	switch metric {
	case "powered":
		// Static attribution badge: no count, just the mark. ?value=
		// overrides the right-hand text (default "umago").
		display = strings.TrimSpace(q.Get("value"))
		if display == "" {
			display = "umago"
		}
		if utf8.RuneCountInString(display) > 24 {
			display = string([]rune(display)[:24])
		}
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
	if display == "" {
		display = compactCount(value)
	}
	label := strings.TrimSpace(q.Get("label"))
	if label == "" {
		switch metric {
		case "pageviews":
			label = "pageviews"
		case "live":
			label = "online now"
		case "powered":
			label = "powered by"
		default:
			label = "visitors"
		}
		if rng != "" && rng != "30d" {
			label += " " + rng
		}
	}
	if utf8.RuneCountInString(label) > 40 {
		label = string([]rune(label)[:40])
	}
	return badgeData{
		SiteID: siteID, Domain: domain, Metric: metric, Range: rng,
		Label: label, Value: value, Display: display,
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

// badgeStyle describes one shields-style rendering preset.
type badgeStyle struct {
	height   int
	rx       int
	fontSize int
	letterSp float64
	pad      int // total horizontal padding inside a segment
	upper    bool
	bold     bool // bold label and value (social bolds the value only)
	plastic  bool
	social   bool
}

func parseBadgeStyle(q url.Values) badgeStyle {
	name := strings.ToLower(strings.TrimSpace(q.Get("style")))
	if name == "" {
		// Legacy alias: ?theme=for-the-badge predates ?style=.
		name = strings.ToLower(strings.TrimSpace(q.Get("theme")))
	}
	switch name {
	case "flat-square":
		return badgeStyle{height: 20, fontSize: 11, pad: 12}
	case "plastic":
		return badgeStyle{height: 20, rx: 3, fontSize: 11, pad: 12, plastic: true}
	case "for-the-badge":
		return badgeStyle{height: 28, rx: 3, fontSize: 11, letterSp: 1, pad: 16, upper: true, bold: true}
	case "social":
		return badgeStyle{height: 20, rx: 3, fontSize: 11, pad: 12, social: true}
	default: // flat
		return badgeStyle{height: 20, rx: 3, fontSize: 11, pad: 12}
	}
}

// badgeCharWidth approximates Verdana 11px glyph widths by class — a
// uniform per-character estimate undercounts wide glyphs (m, w) enough
// for text to spill out of its segment, so narrow/wide letters differ.
func badgeCharWidth(r rune) float64 {
	switch {
	case r == ' ':
		return 3.5
	case strings.ContainsRune("ilj.,:;'!|", r):
		return 3.4
	case strings.ContainsRune("ftr-", r):
		return 4.6
	case r == 'm':
		return 10.1
	case r == 'w':
		return 9.3
	case r >= '0' && r <= '9':
		return 6.7
	case r >= 'A' && r <= 'Z':
		return 7.9
	case r > 127:
		return 6.7 // non-ASCII: assume a typical lowercase width
	default:
		return 6.6
	}
}

func badgeTextWidth(text string, st badgeStyle) int {
	w := 0.0
	for _, r := range text {
		w += badgeCharWidth(r)
	}
	if st.bold {
		w *= 1.07
	}
	return int(w+float64(utf8.RuneCountInString(text))*st.letterSp) + st.pad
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
	st := parseBadgeStyle(q)
	colorExplicit := validHexColor(q.Get("color"))
	color := "#007ec6"
	switch {
	case colorExplicit:
		color = q.Get("color")
	case d.Metric == "powered":
		// The attribution badge wears Umago indigo unless recolored.
		color = umagoIndigo
	default:
		if site, err := s.Sites.Get(r.Context(), d.SiteID); err == nil && site.Accent != "" {
			color = site.Accent
		}
	}
	labelBg := "#555555"
	if lc := q.Get("labelColor"); validHexColor(lc) {
		labelBg = lc
	} else if lc := q.Get("labelcolor"); validHexColor(lc) {
		labelBg = lc
	}
	valueBg := color
	label, value := d.Label, d.Display
	if st.upper {
		label, value = strings.ToUpper(label), strings.ToUpper(value)
	}
	logo := d.Metric == "powered" || strings.EqualFold(q.Get("logo"), "umago")
	const iconSize = 14
	lw, vw := badgeTextWidth(label, st), badgeTextWidth(value, st)
	if logo {
		lw += iconSize + 4 // icon plus the gap before the label text
	}
	total := lw + vw
	textY := 14
	if st.height == 28 {
		textY = 19
	}
	cache := "public, max-age=300"
	switch d.Metric {
	case "live":
		cache = "public, max-age=5"
	case "powered":
		cache = "public, max-age=3600"
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", cache)
	w.Header().Set("Access-Control-Allow-Origin", "*")

	labelText, valueText := "#ffffff", "#ffffff"
	labelWeight, valueWeight := "", ""
	if st.social && !colorExplicit {
		valueText = "#24292f"
	}
	if st.social {
		labelBg, valueBg = "#f6f8fa", "#ffffff"
		labelText = "#24292f"
		if colorExplicit {
			valueText = color
		}
		valueWeight = ` font-weight="bold"`
	} else if st.bold {
		labelWeight, valueWeight = ` font-weight="bold"`, ` font-weight="bold"`
	}
	letterSp := ""
	if st.letterSp > 0 {
		letterSp = fmt.Sprintf(` letter-spacing="%v"`, st.letterSp)
	}

	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" role="img" aria-label="%s: %s"><title>%s: %s</title>`,
		total, st.height, xmlEscape(label), xmlEscape(value), xmlEscape(label), xmlEscape(value))
	if st.plastic {
		b.WriteString(`<defs><linearGradient id="p" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#ffffff" stop-opacity=".35"/><stop offset="1" stop-color="#000000" stop-opacity=".12"/></linearGradient></defs>`)
	}
	fmt.Fprintf(&b, `<clipPath id="c"><rect width="%d" height="%d" rx="%d"/></clipPath><g clip-path="url(#c)">`, total, st.height, st.rx)
	fmt.Fprintf(&b, `<rect width="%d" height="%d" fill="%s"/><rect x="%d" width="%d" height="%d" fill="%s"/>`, lw, st.height, labelBg, lw, vw, st.height, valueBg)
	if st.plastic {
		fmt.Fprintf(&b, `<rect width="%d" height="%d" fill="url(#p)"/>`, total, st.height)
	}
	b.WriteString(`</g>`)
	if st.social {
		fmt.Fprintf(&b, `<rect width="%d" height="%d" rx="%d" fill="none" stroke="#d5d9de"/><line x1="%d" y1="1" x2="%d" y2="%d" stroke="#d5d9de"/>`, total, st.height, st.rx, lw, lw, st.height-1)
	}
	padX := 5
	if st.upper {
		padX = 8
	}
	labelX := padX
	if logo {
		uColor := "#ffffff"
		if isLightHex(labelBg) {
			uColor = "#24292f"
		}
		b.WriteString(umagoIcon(padX, (st.height-iconSize)/2, iconSize, uColor))
		labelX += iconSize + 4
	}
	fmt.Fprintf(&b, `<g fill="%s" font-family="Verdana,Geneva,sans-serif" font-size="%d"%s><text x="%d" y="%d"%s>%s</text><text x="%d" y="%d"%s fill="%s">%s</text></g>`,
		labelText, st.fontSize, letterSp,
		labelX, textY, labelWeight, xmlEscape(label),
		lw+padX, textY, valueWeight, valueText, xmlEscape(value))
	b.WriteString(`</svg>`)
	_, _ = w.Write([]byte(b.String()))
}

func (s *Server) badgeJSON(w http.ResponseWriter, r *http.Request) {
	d, ok := s.badgeData(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such badge")
		return
	}
	switch d.Metric {
	case "live":
		w.Header().Set("Cache-Control", "public, max-age=5")
	case "powered":
		w.Header().Set("Cache-Control", "public, max-age=3600")
	default:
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
