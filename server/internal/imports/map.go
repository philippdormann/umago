package imports

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/philippdormann/umago/server/internal/enrich"
	"github.com/philippdormann/umago/server/internal/events"
	"github.com/philippdormann/umago/server/internal/sites"
)

// hash16 is a deterministic, short id derived from import metadata. Imported
// visits need stable ids so replaying a file reproduces the same rollups.
func hash16(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:8])
}

// hashKey is the full, collision-resistant event dedupe key.
func hashKey(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// mapped holds the per-row fields shared by every expanded event.
type mapped struct {
	event    events.Event
	seed     string
	ua       string
	visitors int
}

// capString trims a field to a byte budget without splitting a UTF-8 rune at
// the edge (a small overrun is harmless for these display-only fields).
func capString(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

// normaliseHost strips a scheme, path, port and leading www from a host
// column found in an export.
func normaliseHost(raw string) string {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(strings.TrimPrefix(raw, "https://"), "http://")
	if i := strings.IndexAny(raw, "/?#"); i >= 0 {
		raw = raw[:i]
	}
	if i := strings.LastIndex(raw, "@"); i >= 0 {
		raw = raw[i+1:]
	}
	if i := strings.LastIndex(raw, ":"); i >= 0 {
		raw = raw[:i]
	}
	return capString(strings.TrimPrefix(strings.ToLower(raw), "www."), 200)
}

// normaliseRef accepts both full referrer URLs and bare hosts ("google.com").
func normaliseRef(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "://") {
		return raw
	}
	host := normaliseHost(raw)
	switch host {
	case "google", "bing", "duckduckgo", "yahoo", "brave", "yandex":
		host += ".com"
	}
	if host == "" || !strings.Contains(host, ".") {
		return ""
	}
	return "https://" + host
}

// validCountry keeps only a two-letter code; longer names would skew the
// country dimension.
func validCountry(raw string) string {
	cc := strings.ToUpper(strings.TrimSpace(raw))
	if len(cc) != 2 || cc[0] < 'A' || cc[0] > 'Z' || cc[1] < 'A' || cc[1] > 'Z' {
		return ""
	}
	return cc
}

// mapRow turns one parsed row into the fields shared by its expanded events.
// ok is false for rows without a timestamp or whose host does not belong to
// the target site (or a local development host).
func mapRow(site sites.Site, r rawRow, salt string, opt events.PropsOptions) (mapped, bool) {
	if r.At.IsZero() {
		return mapped{}, false
	}
	rawURL := strings.TrimSpace(r.URLRaw)
	hostRaw := normaliseHost(r.HostRaw)
	if strings.HasPrefix(rawURL, "/") && hostRaw != "" {
		rawURL = "https://" + hostRaw + rawURL
	}
	path, host := enrich.Path(rawURL)
	if host == "" {
		host = hostRaw
	}
	if host == "" {
		host = site.Domain
	}
	if !enrich.SameSite(host, site.Domain) && !enrich.LocalHost(host) {
		return mapped{}, false
	}
	host = strings.TrimPrefix(host, "www.")

	uaString := ""
	if strings.Contains(r.BrowserRaw, "/") {
		uaString = r.BrowserRaw
	}
	ua := enrich.ParseUA(uaString, 0)
	browser := capString(r.BrowserRaw, 80)
	if browser == "" || uaString != "" {
		browser = ua.Browser
	}
	os := capString(r.OSRaw, 80)
	if os == "" {
		os = ua.OS
	}
	device := capString(r.DeviceRaw, 40)
	if device == "" {
		device = ua.Device
	} else {
		switch strings.ToLower(device) {
		case "mobile", "phone", "smartphone":
			device = enrich.DeviceMobile
		case "tablet", "pad":
			device = enrich.DeviceTablet
		case "desktop", "computer":
			device = enrich.DeviceDesktop
		}
	}

	src, med, camp, cont, term := enrich.UTMTags(rawURL)
	if v := capString(r.UTMSource, 80); v != "" {
		src = strings.ToLower(v)
	}
	if v := capString(r.UTMMedium, 80); v != "" {
		med = strings.ToLower(v)
	}
	if v := capString(r.UTMCampaign, 80); v != "" {
		camp = v
	}
	if v := capString(r.UTMContent, 80); v != "" {
		cont = v
	}
	if v := capString(r.UTMTerm, 80); v != "" {
		term = v
	}
	ads := enrich.ParseAdTags(rawURL)
	for k, v := range r.AdTags {
		adsValue := capString(v, 100)
		switch k {
		case "gclid":
			ads.Gclid = adsValue
		case "fbclid":
			ads.Fbclid = adsValue
		case "msclkid":
			ads.Msclkid = adsValue
		case "ttclid":
			ads.Ttclid = adsValue
		case "lifatid":
			ads.LiFatID = adsValue
		case "twclid":
			ads.Twclid = adsValue
		}
	}
	refHost := enrich.Referrer(normaliseRef(r.RefRaw), site.Domain)

	kind := events.KindPageview
	if strings.Contains(strings.ToLower(r.KindRaw), "event") || (r.KindRaw != "" && r.KindRaw != "pageview" && r.NameRaw != "") {
		kind = events.KindEvent
	}
	name := ""
	if kind == events.KindEvent {
		name = capString(r.NameRaw, 50)
	}

	// Without an export-provided visitor id, derive a stable seed from the
	// row itself. Seeding with the UTC day keeps visitors day-scoped even
	// though the live salt is only fetched once per job.
	seed := capString(r.VisitorRaw, 200)
	if seed == "" {
		seed = hash16(strings.Join([]string{r.At.Format("2006-01-02T15:04:05"), path, r.RefRaw, r.CountryRaw}, "|"))
	}
	seed = site.ID + "|" + r.At.Format("2006-01-02") + "|" + seed
	visitor := events.VisitorHash(salt, site.ID, seed, uaString)
	visitID := "vst_" + hash16("visit|"+site.ID+"|"+seed)

	var props map[string]any
	if raw := strings.TrimSpace(r.PropsRaw); raw != "" && raw != "null" && raw != "{}" && json.Valid([]byte(raw)) {
		props = events.ParseProps([]byte(raw), opt)
	}

	m := mapped{
		event: events.Event{
			SiteID: site.ID, At: r.At, Kind: kind, Name: name, Path: path, Hostname: host,
			RefHost: refHost, Country: validCountry(r.CountryRaw), Region: capString(r.RegionRaw, 100),
			Device: device, Browser: browser, OS: os,
			UTMSrc: src, UTMMed: med, UTMCamp: camp, UTMCont: cont, UTMTerm: term,
			Gclid: ads.Gclid, Fbclid: ads.Fbclid, Msclkid: ads.Msclkid, Ttclid: ads.Ttclid,
			LiFatID: ads.LiFatID, Twclid: ads.Twclid,
			Channel:  enrich.ChannelWithAds(refHost, src, med, ads),
			Language: capString(r.LangRaw, 35), Title: capString(r.TitleRaw, 500), Tag: capString(r.TagRaw, 50),
			Visitor: visitor, VisitID: visitID, Props: props,
		},
		seed: seed, ua: uaString, visitors: r.Visitors,
	}
	if m.visitors < 1 {
		m.visitors = 1
	}
	return m, true
}

// buildEvent applies the per-expansion fields: a distinct visitor for each
// counted visitor and a unique dedupe key per (row, expansion) pair.
func buildEvent(m mapped, siteID string, format Format, rowIndex, i int, salt string) events.Event {
	e := m.event
	if i > 0 && m.visitors > 1 {
		e.Visitor = events.VisitorHash(salt, siteID, m.seed+"|visitor:"+strconv.Itoa(i%m.visitors), m.ua)
	}
	e.ImportKey = hashKey(strings.Join([]string{
		siteID, string(format), strconv.Itoa(rowIndex), strconv.Itoa(i),
		e.At.Format("2006-01-02T15:04:05.000000000Z"), e.Kind, e.Name, e.Path, e.Visitor, e.RefHost,
	}, "|"))
	return e
}
