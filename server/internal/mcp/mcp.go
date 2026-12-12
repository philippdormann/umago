// Package mcp exposes Umago's analytics to AI agents over the Model Context
// Protocol. Every tool is read-only. Besides raw numbers the tools return
// small computed signals (deltas, trend, spikes) so an agent can answer
// "how are my sites doing" without doing arithmetic on long series.
package mcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/philippdormann/umago/server/internal/annotations"
	"github.com/philippdormann/umago/server/internal/anomalies"
	"github.com/philippdormann/umago/server/internal/funnels"
	"github.com/philippdormann/umago/server/internal/goals"
	"github.com/philippdormann/umago/server/internal/journeys"
	"github.com/philippdormann/umago/server/internal/people"
	"github.com/philippdormann/umago/server/internal/polar"
	"github.com/philippdormann/umago/server/internal/searchconsole"
	"github.com/philippdormann/umago/server/internal/sites"
	"github.com/philippdormann/umago/server/internal/stats"
)

// Stores is what the tools read from.
type Stores struct {
	// RetentionDays bounds filtered views, which read raw events.
	RetentionDays func(ctx context.Context) int
	Sites         *sites.Store
	Stats         *stats.Store
	Search        *searchconsole.Store
	Revenue       *polar.Store
	Funnels       *funnels.Store
	Journeys      *journeys.Store
	Annotations   *annotations.Store
	Goals         *goals.Store
	Anomalies     *anomalies.Detector
	People        *people.Store
	Now           func() time.Time
}

// NewServer builds the MCP server with every tool registered.
func NewServer(st Stores, version string) *sdk.Server {
	if st.Now == nil {
		st.Now = time.Now
	}
	s := sdk.NewServer(&sdk.Implementation{Name: "umago", Title: "Umago", Version: version}, &sdk.ServerOptions{
		Instructions: "Umago is a self-hosted, cookieless web analytics service tracking the owner's websites. These tools are read-only. " +
			"Ranges are 90m, 24h, 48h, 7d, 30d, 90d or 180d and always end now; 90m uses minute buckets. Visitors are daily uniques (multi-day totals sum daily uniques); pageviews are raw counts. " +
			"Every stats result includes a comparison with the equal window before it: delta_pct is null when the previous window had fewer than 30 visitors/pageviews (too small to headline honestly), and visitors_change/pageviews_change always carry the absolutes plus a 95% interval (pct, low_pct, high_pct, reliable, significant); trend is rising/falling only when the second-half-versus-first interval excludes no-change. " +
			"Start with overview for all sites at once, then site_stats for detail, breakdown for full lists of pages, referrers, countries, devices, browsers, operating systems or events, and journey for the paths visits take through a site. " +
			"activity returns a weekday-by-hour heatmap from the hourly rollups (UTC), with the busiest cell named in peak_weekday and peak_hour. " + "Sites can be referred to by id, name or domain. " +
			"site_stats and breakdown accept filters, a map of dimension to key, which narrows everything to the visitors who matched every entry (a visitor who arrived from google.com and then browsed three pages contributes all three under ref=google.com; an empty ref means direct). They also accept conditions: a list of {dim, op, values} clauses for the operators is, is_not, contains and not_contains, with several values per dimension as alternatives; clauses combine with AND and can be mixed with the flat filters. Filtered views are computed from raw events, which are kept only for the retention period, so the answer may carry truncated=true with retention_days and previous_unavailable=true; say so rather than presenting a cut-short window as the full range. " +
			"search_terms lists the Google search queries that brought clicks and impressions, from Search Console; it is only populated for sites the owner has connected, and Google's data trails by two to three days. " +
			"revenue gives Polar sales for a site: totals, the previous window, a series, revenue per visitor, and revenue attributed to first-touch referrer, source, campaign, landing page, country and product. Revenue is net of discounts and tax, less refunds, in minor units (cents, pence) of the given currency; refunds reduce the day the order was placed. " +
			"annotations lists the notes a site's owner pinned to moments on the traffic chart, with their time, text and colour; use it to explain a spike or dip. " +
			"people lists visitors who explicitly identified themselves (identify) with forever-rollup totals, or one user's profile with recent activity and goal hits; cohorts gives weekly first-seen retention for identified users only (anonymous visitors are day-salted and cannot be tracked across days, so never present cohorts as all-traffic retention). " +
			"Attribution works like this: the site's snippet records each visitor's first referrer and landing URL in their own browser, the site passes them into the Polar checkout metadata, and Umago normalises them with the same rules as page views, so 'revenue by source' lines up with 'sources'. Orders placed before the site started passing attribution, and orders whose buyer arrived direct, both appear under the empty key; attributed_orders and unattributed_orders say how many of each there are, so do not read an empty-key total as 'direct traffic converts best' when most orders predate attribution.",
	})
	t := &tools{st: st}
	ro := &sdk.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: boolPtr(false)}

	sdk.AddTool(s, &sdk.Tool{Name: "list_sites", Title: "List sites", Annotations: ro,
		Description: "List every tracked website with its id, name, domain, visitors this week and last week, and visitors online right now."}, t.listSites)
	sdk.AddTool(s, &sdk.Tool{Name: "overview", Title: "Overview of all sites", Annotations: ro,
		Description: "Totals for every site over a range with the change versus the previous equal window, a trend, spike buckets, and the top page, referrer and country. The best first call for questions like 'how are my sites doing this week'."}, t.overview)
	sdk.AddTool(s, &sdk.Tool{Name: "site_stats", Title: "Site stats", Annotations: ro,
		Description: "Full detail for one site over a range: totals, previous window, delta, trend, spikes, the time series (hourly for 24h, 48h and 7d, daily for the longer ranges) and the top 10 of every breakdown. Pass filters to narrow to visitors who matched, e.g. pages viewed by visitors from a referrer, or referrers of visitors who fired an event; filtered answers come from raw events and may be truncated to the retention window."}, t.siteStats)
	sdk.AddTool(s, &sdk.Tool{Name: "breakdown", Title: "Breakdown", Annotations: ro,
		Description: "The full list for one dimension of one site over a range, best first: page, ref (referrer host, empty = direct), entry, exit, channel, country (ISO code, empty = unknown), region (time-zone city), language, device, browser, os, title, hostname, event, utm_source, utm_medium, utm_campaign, utm_content, utm_term, gclid, fbclid, msclkid, ttclid, li_fat_id, twclid, distinct_id. Accepts the same filters as site_stats."}, t.breakdown)
	sdk.AddTool(s, &sdk.Tool{Name: "search_terms", Title: "Google search terms", Annotations: ro,
		Description: "The Google search queries that sent visitors to one site over a range, from Search Console, most clicked first, with impressions and average position. Empty when the site is not connected."}, t.searchTerms)
	sdk.AddTool(s, &sdk.Tool{Name: "revenue", Title: "Revenue", Annotations: ro,
		Description: "Polar revenue for one site over a range: totals and previous window (minor currency units, net of discounts, tax and refunds), a per-bucket series, revenue per visitor, and revenue by first-touch referrer, source, campaign, landing page, country and product. The empty key in a breakdown mixes direct buyers with orders that predate attribution; attributed_orders versus unattributed_orders tells you which dominates. Empty when the site is not connected."}, t.revenue)
	sdk.AddTool(s, &sdk.Tool{Name: "funnel", Title: "Funnel", Annotations: ro,
		Description: "Evaluate a saved funnel for one site over a range: visitor-days reaching each page/event step in order, with step rates and overall conversion. Reads raw events, so it only reaches back as far as the retention period."}, t.funnel)
	sdk.AddTool(s, &sdk.Tool{Name: "journey", Title: "Journey", Annotations: ro,
		Description: "Paths visits take through one site over a range: top page sequences with visits and share of visits, top pages per step position, and top step-to-step transitions. Reads raw events, so it only reaches back as far as the retention period."}, t.journey)
	sdk.AddTool(s, &sdk.Tool{Name: "sessions", Title: "Sessions", Annotations: ro,
		Description: "Recent visits for one site, newest first: start, duration, pageviews, events, entry and exit pages, country, browser and device. Reads raw events, so it only reaches back as far as the retention period."}, t.sessions)
	sdk.AddTool(s, &sdk.Tool{Name: "vitals", Title: "Web vitals", Annotations: ro,
		Description: "Web Vitals percentiles (LCP, INP, CLS, FCP, TTFB) for one site plus the slowest paths by LCP p75. Empty unless the site's snippet runs with data-performance."}, t.vitals)
	sdk.AddTool(s, &sdk.Tool{Name: "activity", Title: "Activity heatmap", Annotations: ro,
		Description: "A weekday x hour heatmap for one site over a range (default 7d): visitors and page views per UTC hour from the hourly rollups, with the busiest cell in peak_weekday and peak_hour. Cells are ordered weekday-major, index = weekday * 24 + hour (Sunday = 0)."}, t.activity)
	sdk.AddTool(s, &sdk.Tool{Name: "annotations", Title: "Chart annotations", Annotations: ro,
		Description: "Read-only list of the notes pinned to moments on a site's traffic chart: each has an RFC 3339 timestamp, optional text and an optional #RRGGBB colour. Useful for explaining a spike or dip."}, t.annotations)
	sdk.AddTool(s, &sdk.Tool{Name: "goals", Title: "Goal conversions", Annotations: ro,
		Description: "Saved conversion goals for one site over a range: conversions, distinct visitor-days converting, and conversion rate versus total visitors. Only enabled goals are evaluated; reads raw events, limited by retention."}, t.goals)
	sdk.AddTool(s, &sdk.Tool{Name: "anomalies", Title: "Anomaly detection", Annotations: ro,
		Description: "Detect abnormal traffic for one site: yesterday (or the last complete hour) versus the median of the same slot over previous weeks, per total and top breakdown keys. Returns only breaches beyond the thresholds."}, t.anomaliesTool)
	sdk.AddTool(s, &sdk.Tool{Name: "people", Title: "Identified users", Annotations: ro,
		Description: "List visitors who explicitly identified themselves (umago.identify) on one site, from the forever rollups: first/last seen, active days, pageviews, events and visits. With distinct_id, returns one user's profile: rollup totals, recent activity (raw events, limited by retention) with event properties, and goal conversions. Anonymous visitors are never reconstructed across days."}, t.people)
	sdk.AddTool(s, &sdk.Tool{Name: "cohorts", Title: "Cohort retention", Annotations: ro,
		Description: "Weekly first-seen cohort retention for identified users on one site: users per cohort week (Monday), active-days and usage per user, and the share active at each of the next 12 week offsets. reliable is false for cohorts under 30 users; retention beyond the elapsed weeks is flagged observable=false. Anonymous visitors cannot be cohorted (daily-salted hashes), so cohorts cover identified users only; identified_pageviews_share says how much traffic that is."}, t.cohorts)
	return s
}

// Handler returns an HTTP handler speaking Streamable HTTP. Authentication
// is the caller's job (wrap it).
func Handler(s *sdk.Server, log *slog.Logger) http.Handler {
	return sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, &sdk.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, Logger: log,
		DisableLocalhostProtection: true,
	})
}

type tools struct{ st Stores }

func (t *tools) resolve(ctx context.Context, ref string) (sites.Site, error) {
	ref = strings.TrimSpace(strings.ToLower(ref))
	if ref == "" {
		return sites.Site{}, fmt.Errorf("site is required (id, name or domain)")
	}
	list, err := t.st.Sites.List(ctx)
	if err != nil {
		return sites.Site{}, err
	}
	for _, s := range list {
		if strings.ToLower(s.ID) == ref || strings.ToLower(s.Domain) == ref || strings.ToLower(s.Name) == ref {
			return s, nil
		}
	}
	var fuzzy []sites.Site
	for _, s := range list {
		if strings.Contains(strings.ToLower(s.Name), ref) || strings.Contains(strings.ToLower(s.Domain), ref) {
			fuzzy = append(fuzzy, s)
		}
	}
	if len(fuzzy) == 1 {
		return fuzzy[0], nil
	}
	if len(fuzzy) > 1 {
		// Answering for the wrong site is worse than asking: name the
		// candidates so the caller can pick an exact id or domain.
		names := make([]string, len(fuzzy))
		for i, s := range fuzzy {
			names[i] = s.Domain
		}
		return sites.Site{}, fmt.Errorf("site %q is ambiguous (matches %s); use an exact id or domain", ref, strings.Join(names, ", "))
	}
	return sites.Site{}, fmt.Errorf("no site matches %q; call list_sites", ref)
}

func normRange(r string) (string, error) {
	r = strings.ToLower(strings.TrimSpace(r))
	switch r {
	case "":
		return "7d", nil
	case "90m", "ninety minutes", "1h30m":
		return "90m", nil
	case "24h", "1d", "day", "today":
		return "24h", nil
	case "48h", "2d", "two days":
		return "48h", nil
	case "7d", "week", "1w":
		return "7d", nil
	case "30d", "month", "1m":
		return "30d", nil
	case "90d", "quarter", "3m":
		return "90d", nil
	case "180d", "6m", "half year", "6 months":
		return "180d", nil
	}
	if stats.ValidRange(r) {
		return r, nil
	}
	return "", fmt.Errorf("range must be one of %s", strings.Join(stats.Ranges, ", "))
}

// clampLimit applies a tool's limit default and ceiling: a non-positive
// limit becomes def, a limit above max becomes max. A max of 0 means no
// ceiling here (journey's store owns its cap).
func clampLimit(limit, def, max int) int {
	if limit <= 0 {
		return def
	}
	if max > 0 && limit > max {
		return max
	}
	return limit
}

// ---- analysis ----

// Signals are the computed summaries attached to every stats answer.
type Signals struct {
	VisitorsDeltaPct  *float64 `json:"visitors_delta_pct" jsonschema:"percent change in visitors versus the previous equal window; null when the previous window had none or fewer than 30 visitors (too small to headline; see visitors_change absolutes)"`
	PageviewsDeltaPct *float64 `json:"pageviews_delta_pct"`
	// VisitorsChange and PageviewsChange carry the same comparison with a
	// 95% interval: pct is null below a 30-count base, reliable marks a
	// headlinable base, significant means the interval excludes zero.
	VisitorsChange  stats.Change `json:"visitors_change"`
	PageviewsChange stats.Change `json:"pageviews_change"`
	Trend           string       `json:"trend" jsonschema:"rising, falling or flat: second half versus first, only called rising/falling when the 95% interval excludes no-change"`
	TrendPct        float64      `json:"trend_pct" jsonschema:"percent change from the first half of the window to the second"`
	Spikes          []Spike      `json:"spikes" jsonschema:"buckets whose visitors were far above the window's mean (at least 30 visitors)"`
	PeakBucket      string       `json:"peak_bucket,omitempty" jsonschema:"start of the busiest bucket"`
	PeakVisitors    int          `json:"peak_visitors,omitempty"`
	ViewsPerVisitor float64      `json:"views_per_visitor"`
}

// Spike is one unusually busy bucket.
type Spike struct {
	Bucket   string  `json:"bucket" jsonschema:"bucket start, RFC 3339 UTC"`
	Visitors int     `json:"visitors"`
	Ratio    float64 `json:"ratio_to_mean" jsonschema:"visitors divided by the window mean"`
}

func pct(now, prev int) *float64 {
	if prev == 0 {
		return nil
	}
	v := math.Round(float64(now-prev)/float64(prev)*1000) / 10
	return &v
}

// Analyse derives Signals from a summary.
func Analyse(sum stats.Summary) Signals {
	sig := Signals{Spikes: []Spike{}, Trend: "flat"}
	if sum.PreviousUnavailable {
		sig.VisitorsChange = stats.CompareCounts(sum.Totals.Visitors, 0)
		sig.PageviewsChange = stats.CompareCounts(sum.Totals.Pageviews, 0)
	} else {
		sig.VisitorsChange = stats.CompareCounts(sum.Totals.Visitors, sum.Previous.Visitors)
		sig.PageviewsChange = stats.CompareCounts(sum.Totals.Pageviews, sum.Previous.Pageviews)
	}
	// Headline percents only on a reliable base; the Change objects above
	// carry the absolutes and intervals either way.
	sig.VisitorsDeltaPct = sig.VisitorsChange.Pct
	sig.PageviewsDeltaPct = sig.PageviewsChange.Pct
	if sum.Totals.Visitors > 0 {
		sig.ViewsPerVisitor = math.Round(float64(sum.Totals.Pageviews)/float64(sum.Totals.Visitors)*100) / 100
	}
	n := len(sum.Series)
	if n == 0 {
		return sig
	}
	var total, first, second int
	for i, p := range sum.Series {
		total += p.Visitors
		if i < n/2 {
			first += p.Visitors
		} else {
			second += p.Visitors
		}
		if p.Visitors > sig.PeakVisitors {
			sig.PeakVisitors, sig.PeakBucket = p.Visitors, p.T
		}
	}
	if first > 0 {
		sig.TrendPct = math.Round(float64(second-first)/float64(first)*1000) / 10
		// Rising/falling only when the halves differ beyond noise: the
		// rate-ratio interval must exclude no-change.
		if ch := stats.CompareCounts(second, first); ch.Significant {
			if ch.LowPct != nil && *ch.LowPct > 0 {
				sig.Trend = "rising"
			} else if ch.HighPct != nil && *ch.HighPct < 0 {
				sig.Trend = "falling"
			}
		}
	} else if second >= stats.MinBase {
		sig.Trend, sig.TrendPct = "rising", 100
	}
	mean := float64(total) / float64(n)
	var variance float64
	for _, p := range sum.Series {
		d := float64(p.Visitors) - mean
		variance += d * d
	}
	sd := math.Sqrt(variance / float64(n))
	for _, p := range sum.Series {
		if mean > 0 && p.Visitors >= stats.MinBase && float64(p.Visitors) > mean+2*sd && float64(p.Visitors) > 2*mean {
			sig.Spikes = append(sig.Spikes, Spike{Bucket: p.T, Visitors: p.Visitors, Ratio: math.Round(float64(p.Visitors)/mean*10) / 10})
		}
	}
	sort.Slice(sig.Spikes, func(i, j int) bool { return sig.Spikes[i].Visitors > sig.Spikes[j].Visitors })
	if len(sig.Spikes) > 5 {
		sig.Spikes = sig.Spikes[:5]
	}
	return sig
}

// ---- list_sites ----

type ListSitesIn struct{}

type SiteOut struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Domain       string `json:"domain"`
	VisitorsWeek int    `json:"visitors_this_week"`
	VisitorsPrev int    `json:"visitors_last_week"`
	Online       int    `json:"online_now" jsonschema:"distinct visitors seen in the last five minutes"`
}

type ListSitesOut struct {
	Sites []SiteOut `json:"sites"`
}

func (t *tools) listSites(ctx context.Context, _ *sdk.CallToolRequest, _ ListSitesIn) (*sdk.CallToolResult, ListSitesOut, error) {
	list, err := t.st.Sites.List(ctx)
	if err != nil {
		return nil, ListSitesOut{}, err
	}
	now := t.st.Now()
	out := ListSitesOut{Sites: []SiteOut{}}
	for _, s := range list {
		card, err := t.st.Stats.Card(ctx, s.ID, now)
		if err != nil {
			return nil, ListSitesOut{}, err
		}
		live, _ := t.st.Stats.LiveVisitors(ctx, s.ID, now)
		out.Sites = append(out.Sites, SiteOut{ID: s.ID, Name: s.Name, Domain: s.Domain, VisitorsWeek: card.Visitors, VisitorsPrev: card.Previous, Online: live})
	}
	return nil, out, nil
}

// ---- overview ----

type OverviewIn struct {
	Range string `json:"range,omitempty" jsonschema:"24h, 48h, 7d, 30d, 90d or 180d; default 7d"`
}

type SiteOverview struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Domain      string      `json:"domain"`
	Visitors    int         `json:"visitors"`
	Pageviews   int         `json:"pageviews"`
	PrevVisits  int         `json:"previous_visitors"`
	PrevViews   int         `json:"previous_pageviews"`
	Signals     Signals     `json:"signals"`
	TopPage     *stats.Row  `json:"top_page,omitempty"`
	TopReferrer *stats.Row  `json:"top_referrer,omitempty" jsonschema:"empty key means direct"`
	TopCountry  *stats.Row  `json:"top_country,omitempty"`
	TopEvents   []stats.Row `json:"top_events,omitempty"`
}

type OverviewOut struct {
	Range    string         `json:"range"`
	From     string         `json:"from"`
	To       string         `json:"to"`
	Totals   stats.Totals   `json:"totals" jsonschema:"all sites combined"`
	Previous stats.Totals   `json:"previous"`
	Sites    []SiteOverview `json:"sites" jsonschema:"busiest first"`
}

func firstRow(rows []stats.Row) *stats.Row {
	if len(rows) == 0 {
		return nil
	}
	r := rows[0]
	return &r
}

func (t *tools) overview(ctx context.Context, _ *sdk.CallToolRequest, in OverviewIn) (*sdk.CallToolResult, OverviewOut, error) {
	rng, err := normRange(in.Range)
	if err != nil {
		return nil, OverviewOut{}, err
	}
	list, err := t.st.Sites.List(ctx)
	if err != nil {
		return nil, OverviewOut{}, err
	}
	now := t.st.Now()
	out := OverviewOut{Range: rng, Sites: []SiteOverview{}}
	for _, s := range list {
		sum, err := t.st.Stats.Summary(ctx, s.ID, rng, now, 3)
		if err != nil {
			return nil, OverviewOut{}, err
		}
		out.From, out.To = sum.From, sum.To
		out.Totals.Visitors += sum.Totals.Visitors
		out.Totals.Pageviews += sum.Totals.Pageviews
		out.Previous.Visitors += sum.Previous.Visitors
		out.Previous.Pageviews += sum.Previous.Pageviews
		out.Sites = append(out.Sites, SiteOverview{
			ID: s.ID, Name: s.Name, Domain: s.Domain,
			Visitors: sum.Totals.Visitors, Pageviews: sum.Totals.Pageviews, PrevVisits: sum.Previous.Visitors, PrevViews: sum.Previous.Pageviews,
			Signals: Analyse(sum), TopPage: firstRow(sum.Breakdowns["page"]), TopReferrer: firstRow(sum.Breakdowns["ref"]), TopCountry: firstRow(sum.Breakdowns["country"]), TopEvents: sum.Breakdowns["event"],
		})
	}
	sort.SliceStable(out.Sites, func(i, j int) bool { return out.Sites[i].Visitors > out.Sites[j].Visitors })
	return nil, out, nil
}

// ---- site_stats ----

// ConditionIn is the operator-aware filter shape accepted by site_stats and
// breakdown, alongside the original flat filters map.
type ConditionIn struct {
	Dim    string   `json:"dim" jsonschema:"breakdown dimension, e.g. ref, country, page"`
	Op     string   `json:"op,omitempty" jsonschema:"is, is_not, contains or not_contains; defaults to is"`
	Values []string `json:"values" jsonschema:"alternatives within this clause; several values are ORed, clauses are ANDed"`
}

type SiteStatsIn struct {
	Site       string            `json:"site" jsonschema:"site id, name or domain"`
	Range      string            `json:"range,omitempty" jsonschema:"24h, 48h, 7d, 30d, 90d or 180d; default 7d"`
	Filters    map[string]string `json:"filters,omitempty" jsonschema:"narrow to visitors matching every entry, dimension to key, e.g. {\"ref\": \"google.com\", \"country\": \"GB\"}; an empty ref means direct. Filtered views come from raw events and only reach back as far as retention, so truncated may be set"`
	Conditions []ConditionIn     `json:"conditions,omitempty" jsonschema:"operator-aware clauses; each has dim, op (is, is_not, contains, not_contains) and values. Combined with filters and with each other using AND"`
}

type SiteStatsOut struct {
	Site    SiteOut       `json:"site"`
	Stats   stats.Summary `json:"stats"`
	Signals Signals       `json:"signals"`
}

func (t *tools) siteStats(ctx context.Context, _ *sdk.CallToolRequest, in SiteStatsIn) (*sdk.CallToolResult, SiteStatsOut, error) {
	s, err := t.resolve(ctx, in.Site)
	if err != nil {
		return nil, SiteStatsOut{}, err
	}
	rng, err := normRange(in.Range)
	if err != nil {
		return nil, SiteStatsOut{}, err
	}
	now := t.st.Now()
	conditions, err := t.conditions(in.Filters, in.Conditions)
	if err != nil {
		return nil, SiteStatsOut{}, err
	}
	var sum stats.Summary
	if len(conditions) > 0 {
		sum, err = t.st.Stats.SegmentedSummary(ctx, s.ID, rng, now, 10, conditions, t.retention(ctx))
	} else {
		sum, err = t.st.Stats.Summary(ctx, s.ID, rng, now, 10)
	}
	if err != nil {
		return nil, SiteStatsOut{}, err
	}
	card, _ := t.st.Stats.Card(ctx, s.ID, now)
	live, _ := t.st.Stats.LiveVisitors(ctx, s.ID, now)
	return nil, SiteStatsOut{Site: SiteOut{ID: s.ID, Name: s.Name, Domain: s.Domain, VisitorsWeek: card.Visitors, VisitorsPrev: card.Previous, Online: live}, Stats: sum, Signals: Analyse(sum)}, nil
}

// ---- breakdown ----

type BreakdownIn struct {
	Site       string            `json:"site" jsonschema:"site id, name or domain"`
	Dim        string            `json:"dim" jsonschema:"page, ref, entry, exit, channel, country, region, language, device, browser, os, title, hostname, event, utm_source, utm_medium, utm_campaign, utm_content, utm_term, gclid, fbclid, msclkid, ttclid, li_fat_id, twclid or distinct_id"`
	Range      string            `json:"range,omitempty" jsonschema:"24h, 48h, 7d, 30d, 90d or 180d; default 7d"`
	Limit      int               `json:"limit,omitempty" jsonschema:"1-500, default 100"`
	Filters    map[string]string `json:"filters,omitempty" jsonschema:"narrow to visitors matching every entry, dimension to key; see site_stats"`
	Conditions []ConditionIn     `json:"conditions,omitempty" jsonschema:"operator-aware clauses; see site_stats"`
}

type BreakdownOut struct {
	Site  string      `json:"site"`
	Dim   string      `json:"dim"`
	Range string      `json:"range"`
	Rows  []stats.Row `json:"rows" jsonschema:"best first; visitors are daily uniques summed over the range"`
}

func (t *tools) breakdown(ctx context.Context, _ *sdk.CallToolRequest, in BreakdownIn) (*sdk.CallToolResult, BreakdownOut, error) {
	s, err := t.resolve(ctx, in.Site)
	if err != nil {
		return nil, BreakdownOut{}, err
	}
	rng, err := normRange(in.Range)
	if err != nil {
		return nil, BreakdownOut{}, err
	}
	dim := strings.ToLower(strings.TrimSpace(in.Dim))
	switch dim {
	case "pages":
		dim = "page"
	case "referrer", "referrers", "refs":
		dim = "ref"
	case "countries":
		dim = "country"
	case "devices":
		dim = "device"
	case "browsers":
		dim = "browser"
	case "events":
		dim = "event"
	case "regions", "cities", "city":
		dim = "region"
	case "source", "sources", "utm", "utm_sources":
		dim = "utm_source"
	case "medium", "utm_medium":
		dim = "utm_medium"
	case "campaign", "campaigns", "utm_campaigns":
		dim = "utm_campaign"
	case "content", "utm_content":
		dim = "utm_content"
	case "term", "terms", "utm_term":
		dim = "utm_term"
	case "channel", "channels":
		dim = "channel"
	case "language", "languages", "locale":
		dim = "language"
	case "titles":
		dim = "title"
	case "tags", "tag":
		dim = "tag"
	case "hosts", "hostname", "hostnames":
		dim = "hostname"
	case "entry", "entries", "landing", "landings":
		dim = "entry"
	case "exits":
		dim = "exit"
	case "user", "users", "distinct", "distinct_id":
		dim = "distinct_id"
	}
	if !stats.ValidDim(dim) {
		return nil, BreakdownOut{}, fmt.Errorf("dim must be one of %s", strings.Join(stats.Dims, ", "))
	}
	limit := clampLimit(in.Limit, 100, 500)
	conditions, err := t.conditions(in.Filters, in.Conditions)
	if err != nil {
		return nil, BreakdownOut{}, err
	}
	var rows []stats.Row
	if len(conditions) > 0 {
		rows, err = t.st.Stats.SegmentedBreakdown(ctx, s.ID, dim, rng, t.st.Now(), limit, 0, conditions, t.retention(ctx))
	} else {
		rows, err = t.st.Stats.Breakdown(ctx, s.ID, dim, rng, t.st.Now(), limit, 0)
	}
	if err != nil {
		return nil, BreakdownOut{}, err
	}
	return nil, BreakdownOut{Site: s.Name, Dim: dim, Range: rng, Rows: rows}, nil
}

type SearchTermsIn struct {
	Site  string `json:"site" jsonschema:"site id, name or domain"`
	Range string `json:"range,omitempty" jsonschema:"24h, 48h, 7d, 30d, 90d or 180d; default 30d. Search Console trails by two to three days so 24h is usually empty"`
	Limit int    `json:"limit,omitempty" jsonschema:"1-500, default 100"`
}

type SearchTermsOut struct {
	Site      string               `json:"site"`
	Range     string               `json:"range"`
	Connected bool                 `json:"connected" jsonschema:"false when the site has no Search Console connection"`
	Rows      []searchconsole.Term `json:"rows" jsonschema:"most clicked first; position is the impression-weighted average ranking"`
}

func (t *tools) searchTerms(ctx context.Context, _ *sdk.CallToolRequest, in SearchTermsIn) (*sdk.CallToolResult, SearchTermsOut, error) {
	s, err := t.resolve(ctx, in.Site)
	if err != nil {
		return nil, SearchTermsOut{}, err
	}
	if in.Range == "" {
		in.Range = "30d"
	}
	rng, err := normRange(in.Range)
	if err != nil {
		return nil, SearchTermsOut{}, err
	}
	limit := clampLimit(in.Limit, 100, 500)
	out := SearchTermsOut{Site: s.Name, Range: rng, Rows: []searchconsole.Term{}}
	if t.st.Search == nil {
		return nil, out, nil
	}
	if _, err := t.st.Search.Get(ctx, s.ID); err != nil {
		if errors.Is(err, searchconsole.ErrNotConnected) {
			return nil, out, nil
		}
		return nil, out, err
	}
	out.Connected = true
	from, to, _ := stats.Window(rng, t.st.Now())
	rows, err := t.st.Search.Terms(ctx, s.ID, from.Format("2006-01-02"), to.Add(-time.Second).Format("2006-01-02"), limit)
	if err != nil {
		return nil, out, err
	}
	out.Rows = rows
	return nil, out, nil
}

type RevenueIn struct {
	Site  string `json:"site" jsonschema:"site id, name or domain"`
	Range string `json:"range,omitempty" jsonschema:"24h, 48h, 7d, 30d, 90d or 180d; default 30d"`
	Limit int    `json:"limit,omitempty" jsonschema:"rows per breakdown, 1-100, default 10"`
}

type RevenueOut struct {
	Site               string                 `json:"site"`
	Range              string                 `json:"range"`
	Connected          bool                   `json:"connected"`
	Currency           string                 `json:"currency" jsonschema:"ISO code; amounts are in its minor unit"`
	Totals             polar.Totals           `json:"totals" jsonschema:"revenue is net of discounts, tax and refunds"`
	Previous           polar.Totals           `json:"previous"`
	DeltaPct           *float64               `json:"revenue_delta_pct"`
	Visitors           int                    `json:"visitors" jsonschema:"daily-unique visitors over the same range, from the traffic rollups"`
	RevenuePerVisitor  float64                `json:"revenue_per_visitor" jsonschema:"minor units per visitor; 0 when there were no visitors"`
	AttributedOrders   int                    `json:"attributed_orders" jsonschema:"paid orders whose checkout carried first-touch attribution"`
	UnattributedOrders int                    `json:"unattributed_orders" jsonschema:"paid orders with no attribution: direct buyers, or orders placed before the site passed attribution to checkout"`
	Series             []polar.Point          `json:"series"`
	Breakdowns         map[string][]polar.Row `json:"breakdowns" jsonschema:"keys ref, source, campaign, landing, country, product; the empty key is unattributed (see unattributed_orders)"`
}

func (t *tools) revenue(ctx context.Context, _ *sdk.CallToolRequest, in RevenueIn) (*sdk.CallToolResult, RevenueOut, error) {
	s, err := t.resolve(ctx, in.Site)
	if err != nil {
		return nil, RevenueOut{}, err
	}
	if in.Range == "" {
		in.Range = "30d"
	}
	rng, err := normRange(in.Range)
	if err != nil {
		return nil, RevenueOut{}, err
	}
	limit := clampLimit(in.Limit, 10, 100)
	out := RevenueOut{Site: s.Name, Range: rng, Series: []polar.Point{}, Breakdowns: map[string][]polar.Row{}}
	if t.st.Revenue == nil {
		return nil, out, nil
	}
	if _, err := t.st.Revenue.Get(ctx, s.ID); err != nil {
		if errors.Is(err, polar.ErrNotConnected) {
			return nil, out, nil
		}
		return nil, out, err
	}
	out.Connected = true
	from, to, bucket := stats.Window(rng, t.st.Now())
	if out.Currency, err = t.st.Revenue.Currency(ctx, s.ID); err != nil {
		return nil, out, err
	}
	if out.Series, err = t.st.Revenue.Series(ctx, s.ID, from, to, bucket); err != nil {
		return nil, out, err
	}
	if out.Totals, err = t.st.Revenue.Totals(ctx, s.ID, from, to); err != nil {
		return nil, out, err
	}
	if out.Previous, err = t.st.Revenue.Totals(ctx, s.ID, from.Add(-to.Sub(from)), from); err != nil {
		return nil, out, err
	}
	out.DeltaPct = pct(out.Totals.Revenue, out.Previous.Revenue)
	for _, dim := range polar.Dims {
		if out.Breakdowns[dim], err = t.st.Revenue.Breakdown(ctx, s.ID, dim, from, to, limit); err != nil {
			return nil, out, err
		}
	}
	// Attributed versus not, read off the referrer breakdown without a limit.
	if rows, err := t.st.Revenue.Breakdown(ctx, s.ID, "ref", from, to, 10000); err == nil {
		for _, r := range rows {
			if r.Key == "" {
				out.UnattributedOrders += r.Orders
			} else {
				out.AttributedOrders += r.Orders
			}
		}
	}
	if sum, err := t.st.Stats.Summary(ctx, s.ID, rng, t.st.Now(), 1); err == nil {
		out.Visitors = sum.Totals.Visitors
		if out.Visitors > 0 {
			out.RevenuePerVisitor = math.Round(float64(out.Totals.Revenue)/float64(out.Visitors)*100) / 100
		}
	}
	return nil, out, nil
}

func (t *tools) filters(in map[string]string) stats.Filters {
	f := stats.Filters{}
	for dim, key := range in {
		dim = strings.ToLower(strings.TrimSpace(dim))
		if stats.ValidDim(dim) && key != "Other" {
			f[dim] = key
		}
	}
	return f
}

// conditions merges the legacy flat filters map with operator-aware clauses.
// An explicit clause for a dimension wins over its flat entry; both remain
// subject to the same validation and bounds as a saved segment.
func (t *tools) conditions(flat map[string]string, advanced []ConditionIn) (stats.Conditions, error) {
	out := stats.Conditions{}
	seenDims := map[string]bool{}
	for _, c := range advanced {
		dim := strings.ToLower(strings.TrimSpace(c.Dim))
		if !stats.ValidDim(dim) {
			return nil, fmt.Errorf("unknown filter dimension %q", c.Dim)
		}
		if seenDims[dim] {
			return nil, fmt.Errorf("duplicate filter dimension %q: combine its values into one clause", dim)
		}
		seenDims[dim] = true
		op := stats.NormalizeOp(c.Op)
		if op == "" {
			return nil, fmt.Errorf("filter op must be is, is_not, contains or not_contains, got %q", c.Op)
		}
		values := make([]string, 0, len(c.Values))
		for _, v := range c.Values {
			v = strings.TrimSpace(v)
			// Normalize would silently drop these; error instead so
			// the caller never gets unfiltered numbers for a filter
			// they believe was applied.
			if len(v) > 500 || v == "Other" {
				return nil, fmt.Errorf("filter value for %s is invalid or too long (max 500 characters)", dim)
			}
			values = append(values, v)
		}
		if len(values) == 0 {
			return nil, fmt.Errorf("filter for %s needs at least one value", dim)
		}
		out = append(out, stats.Condition{Dim: dim, Op: op, Values: values})
	}
	normalized := append(out, t.filters(flat).Conditions()...).Normalize()
	if len(advanced) > 0 && len(normalized) == 0 {
		return nil, fmt.Errorf("filter conditions are invalid or exceed the supported bounds")
	}
	return normalized, nil
}

func (t *tools) retention(ctx context.Context) int {
	if t.st.RetentionDays != nil {
		return t.st.RetentionDays(ctx)
	}
	return 7
}

// retentionWindow clips a raw-event window to the retention floor the
// way the REST handlers do, reporting whether anything was clipped so
// partial answers are never presented as a full quiet window.
func (t *tools) retentionWindow(ctx context.Context, from time.Time) (time.Time, bool) {
	floor := t.st.Now().UTC().AddDate(0, 0, -t.retention(ctx)).Truncate(24 * time.Hour)
	if floor.After(from) {
		return floor, true
	}
	return from, false
}

func boolPtr(b bool) *bool { return &b }

// ---- funnel ----

type FunnelIn struct {
	Site   string `json:"site" jsonschema:"site id, name or domain"`
	Funnel string `json:"funnel" jsonschema:"funnel id or name"`
	Range  string `json:"range,omitempty" jsonschema:"24h, 48h, 7d, 30d, 90d or 180d; default 7d. Reads raw events, limited by retention"`
}

type FunnelOut struct {
	Site   string         `json:"site"`
	Funnel string         `json:"funnel"`
	Range  string         `json:"range"`
	Result funnels.Result `json:"result" jsonschema:"per-step visitors, rates and overall conversion"`
	// Truncated reports the requested range reached past raw-event
	// retention, so the result covers only the retained window.
	Truncated bool `json:"truncated,omitempty" jsonschema:"true when the range was clipped to the raw-event retention window"`
}

func (t *tools) funnel(ctx context.Context, _ *sdk.CallToolRequest, in FunnelIn) (*sdk.CallToolResult, FunnelOut, error) {
	s, err := t.resolve(ctx, in.Site)
	if err != nil {
		return nil, FunnelOut{}, err
	}
	rng, err := normRange(in.Range)
	if err != nil {
		return nil, FunnelOut{}, err
	}
	if t.st.Funnels == nil {
		return nil, FunnelOut{}, fmt.Errorf("funnels are not configured")
	}
	list, err := t.st.Funnels.List(ctx, s.ID)
	if err != nil {
		return nil, FunnelOut{}, err
	}
	want := strings.ToLower(strings.TrimSpace(in.Funnel))
	var found *funnels.Funnel
	for i := range list {
		if strings.ToLower(list[i].ID) == want || strings.ToLower(list[i].Name) == want {
			found = &list[i]
			break
		}
	}
	if found == nil {
		return nil, FunnelOut{}, fmt.Errorf("no such funnel")
	}
	from, to, _ := stats.Window(rng, t.st.Now())
	from, truncated := t.retentionWindow(ctx, from)
	res, err := t.st.Funnels.Evaluate(ctx, s.ID, found.Steps, from, to)
	if err != nil {
		return nil, FunnelOut{}, err
	}
	return nil, FunnelOut{Site: s.Name, Funnel: found.Name, Range: rng, Result: res, Truncated: truncated}, nil
}

// ---- journey ----

type JourneyIn struct {
	Site  string `json:"site" jsonschema:"site id, name or domain"`
	Range string `json:"range,omitempty" jsonschema:"24h, 48h, 7d, 30d, 90d or 180d; default 7d. Reads raw events, limited by retention"`
	Steps int    `json:"steps,omitempty" jsonschema:"pages per visit to follow, 2-7, default 4"`
	Limit int    `json:"limit,omitempty" jsonschema:"paths and transitions returned, 1-100, default 20"`
	Start string `json:"start,omitempty" jsonschema:"only visits whose first page is this path, e.g. /"`
}

type JourneyOut struct {
	Site     string          `json:"site"`
	Range    string          `json:"range"`
	Journeys journeys.Report `json:"journeys"`
	// Truncated reports the requested range reached past raw-event
	// retention, so the report covers only the retained window.
	Truncated bool `json:"truncated,omitempty" jsonschema:"true when the range was clipped to the raw-event retention window"`
}

func (t *tools) journey(ctx context.Context, _ *sdk.CallToolRequest, in JourneyIn) (*sdk.CallToolResult, JourneyOut, error) {
	s, err := t.resolve(ctx, in.Site)
	if err != nil {
		return nil, JourneyOut{}, err
	}
	rng, err := normRange(in.Range)
	if err != nil {
		return nil, JourneyOut{}, err
	}
	steps := in.Steps
	if steps == 0 {
		steps = 4
	}
	limit := clampLimit(in.Limit, 20, 0)
	if t.st.Journeys == nil {
		return nil, JourneyOut{}, fmt.Errorf("journeys are not configured")
	}
	from, to, _ := stats.Window(rng, t.st.Now())
	from, truncated := t.retentionWindow(ctx, from)
	res, err := t.st.Journeys.Report(ctx, s.ID, from, to, steps, limit, 0, strings.TrimSpace(in.Start))
	if err != nil {
		return nil, JourneyOut{}, err
	}
	return nil, JourneyOut{Site: s.Name, Range: rng, Journeys: res, Truncated: truncated}, nil
}

// ---- sessions ----
type SessionsIn struct {
	Site  string `json:"site" jsonschema:"site id, name or domain"`
	Range string `json:"range,omitempty" jsonschema:"24h, 48h, 7d, 30d, 90d or 180d; default 7d. Reads raw events, limited by retention"`
	Limit int    `json:"limit,omitempty" jsonschema:"1-500, default 100"`
}

type SessionsOut struct {
	Site     string           `json:"site"`
	Range    string           `json:"range"`
	Sessions []stats.VisitRow `json:"sessions" jsonschema:"newest first"`
	// Truncated reports the requested range reached past raw-event
	// retention, so the list covers only the retained window.
	Truncated bool `json:"truncated,omitempty" jsonschema:"true when the range was clipped to the raw-event retention window"`
}

func (t *tools) sessions(ctx context.Context, _ *sdk.CallToolRequest, in SessionsIn) (*sdk.CallToolResult, SessionsOut, error) {
	s, err := t.resolve(ctx, in.Site)
	if err != nil {
		return nil, SessionsOut{}, err
	}
	rng, err := normRange(in.Range)
	if err != nil {
		return nil, SessionsOut{}, err
	}
	limit := clampLimit(in.Limit, 100, 500)
	from, to, _ := stats.Window(rng, t.st.Now())
	from, truncated := t.retentionWindow(ctx, from)
	rows, err := t.st.Stats.Sessions(ctx, s.ID, from, to, limit, 0)
	if err != nil {
		return nil, SessionsOut{}, err
	}
	return nil, SessionsOut{Site: s.Name, Range: rng, Sessions: rows, Truncated: truncated}, nil
}

// ---- vitals ----

type VitalsIn struct {
	Site  string `json:"site" jsonschema:"site id, name or domain"`
	Range string `json:"range,omitempty" jsonschema:"24h, 48h, 7d, 30d, 90d or 180d; default 30d"`
}

type VitalsOut struct {
	Site   string             `json:"site"`
	Range  string             `json:"range"`
	Vitals stats.VitalsReport `json:"vitals" jsonschema:"percentiles plus slowest paths by LCP p75"`
}

func (t *tools) vitals(ctx context.Context, _ *sdk.CallToolRequest, in VitalsIn) (*sdk.CallToolResult, VitalsOut, error) {
	s, err := t.resolve(ctx, in.Site)
	if err != nil {
		return nil, VitalsOut{}, err
	}
	rng, err := normRange(in.Range)
	if err != nil {
		return nil, VitalsOut{}, err
	}
	from, to, _ := stats.Window(rng, t.st.Now())
	rep, err := t.st.Stats.Vitals(ctx, s.ID, from, to)
	if err != nil {
		return nil, VitalsOut{}, err
	}
	return nil, VitalsOut{Site: s.Name, Range: rng, Vitals: rep}, nil
}

// ---- activity ----

type ActivityIn struct {
	Site  string `json:"site" jsonschema:"site id, name or domain"`
	Range string `json:"range,omitempty" jsonschema:"default 7d; 24h, 48h, 7d, 30d, 90d or 180d"`
}

type ActivityOut struct {
	Site     string         `json:"site"`
	Range    string         `json:"range"`
	Activity stats.Activity `json:"activity" jsonschema:"weekday x hour grid from hourly rollups; hours are UTC, cells are weekday-major and peak_weekday/peak_hour mark the busiest cell"`
}

func (t *tools) activity(ctx context.Context, _ *sdk.CallToolRequest, in ActivityIn) (*sdk.CallToolResult, ActivityOut, error) {
	s, err := t.resolve(ctx, in.Site)
	if err != nil {
		return nil, ActivityOut{}, err
	}
	rng, err := normRange(in.Range)
	if err != nil {
		return nil, ActivityOut{}, err
	}
	from, to, _ := stats.Window(rng, t.st.Now())
	act, err := t.st.Stats.Activity(ctx, s.ID, from, to)
	if err != nil {
		return nil, ActivityOut{}, err
	}
	act.Range = rng
	return nil, ActivityOut{Site: s.Name, Range: rng, Activity: act}, nil
}

// ---- annotations ----

type AnnotationsIn struct {
	Site  string `json:"site" jsonschema:"site id, name or domain"`
	Range string `json:"range,omitempty" jsonschema:"90m, 24h, 48h, 7d, 30d, 90d or 180d; default 30d. Ignored when from and to are given"`
	From  string `json:"from,omitempty" jsonschema:"optional YYYY-MM-DD start of an explicit window"`
	To    string `json:"to,omitempty" jsonschema:"optional YYYY-MM-DD inclusive end of an explicit window"`
	Limit int    `json:"limit,omitempty" jsonschema:"1-500, default 100"`
}

type AnnotationsOut struct {
	Site        string                   `json:"site"`
	Range       string                   `json:"range"`
	Annotations []annotations.Annotation `json:"annotations" jsonschema:"oldest first"`
}

func (t *tools) annotations(ctx context.Context, _ *sdk.CallToolRequest, in AnnotationsIn) (*sdk.CallToolResult, AnnotationsOut, error) {
	s, err := t.resolve(ctx, in.Site)
	if err != nil {
		return nil, AnnotationsOut{}, err
	}
	if in.Range == "" && in.From == "" && in.To == "" {
		in.Range = "30d"
	}
	rng, err := normRange(in.Range)
	if err != nil {
		return nil, AnnotationsOut{}, err
	}
	limit := clampLimit(in.Limit, 100, 500)
	from, to, _ := stats.Window(rng, t.st.Now())
	if in.From != "" || in.To != "" {
		f, t2, _, ok := stats.ParseCustom(map[string]string{"from": in.From, "to": in.To})
		if !ok {
			return nil, AnnotationsOut{}, fmt.Errorf("from and to must be YYYY-MM-DD dates with to on or after from")
		}
		from, to, rng = f, t2, "custom"
	}
	out := AnnotationsOut{Site: s.Name, Range: rng, Annotations: []annotations.Annotation{}}
	if t.st.Annotations == nil {
		return nil, out, nil
	}
	list, err := t.st.Annotations.List(ctx, s.ID, from, to)
	if err != nil {
		return nil, AnnotationsOut{}, err
	}
	if len(list) > limit {
		list = list[:limit]
	}
	out.Annotations = list
	return nil, out, nil
}

// ---- goals ----

type GoalsIn struct {
	Site  string `json:"site" jsonschema:"site id, name or domain"`
	Range string `json:"range,omitempty" jsonschema:"24h, 48h, 7d, 30d, 90d or 180d; default 7d. Reads raw events, limited by retention"`
}

type GoalsOut struct {
	Site    string         `json:"site"`
	Range   string         `json:"range"`
	Results []goals.Result `json:"results"`
}

func (t *tools) goals(ctx context.Context, _ *sdk.CallToolRequest, in GoalsIn) (*sdk.CallToolResult, GoalsOut, error) {
	s, err := t.resolve(ctx, in.Site)
	if err != nil {
		return nil, GoalsOut{}, err
	}
	rng, err := normRange(in.Range)
	if err != nil {
		return nil, GoalsOut{}, err
	}
	if t.st.Goals == nil {
		return nil, GoalsOut{}, fmt.Errorf("goals are not configured")
	}
	from, to, _ := stats.Window(rng, t.st.Now())
	var total int
	if sum, serr := t.st.Stats.SummaryCustom(ctx, s.ID, from, to, "day", 1); serr == nil {
		total = sum.Totals.Visitors
	}
	res, err := t.st.Goals.Evaluate(ctx, s.ID, from, to, total)
	if err != nil {
		return nil, GoalsOut{}, err
	}
	if res == nil {
		res = []goals.Result{}
	}
	return nil, GoalsOut{Site: s.Name, Range: rng, Results: res}, nil
}

// ---- people + cohorts ----

type PeopleIn struct {
	Site       string `json:"site" jsonschema:"site id, name or domain"`
	DistinctID string `json:"distinct_id,omitempty" jsonschema:"when set, return this one identified user's profile instead of a list"`
	Query      string `json:"query,omitempty" jsonschema:"substring filter on distinct_id (list mode)"`
	Sort       string `json:"sort,omitempty" jsonschema:"recent (default), active, newest or longest (list mode)"`
	Limit      int    `json:"limit,omitempty" jsonschema:"1-500, default 100 (list mode)"`
}

type PeopleOut struct {
	Site    string             `json:"site"`
	People  []people.PersonRow `json:"people,omitempty"`
	Profile *people.Profile    `json:"profile,omitempty"`
}

func (t *tools) people(ctx context.Context, _ *sdk.CallToolRequest, in PeopleIn) (*sdk.CallToolResult, PeopleOut, error) {
	s, err := t.resolve(ctx, in.Site)
	if err != nil {
		return nil, PeopleOut{}, err
	}
	if t.st.People == nil {
		return nil, PeopleOut{}, fmt.Errorf("people explorer is not configured")
	}
	out := PeopleOut{Site: s.Name}
	if id := strings.TrimSpace(in.DistinctID); id != "" {
		prof, err := t.st.People.Profile(ctx, s.ID, id)
		if err != nil {
			return nil, PeopleOut{}, err
		}
		out.Profile = &prof
		return nil, out, nil
	}
	limit := clampLimit(in.Limit, 100, 500)
	out.People, err = t.st.People.List(ctx, s.ID, strings.TrimSpace(in.Query), strings.ToLower(strings.TrimSpace(in.Sort)), limit, 0)
	if err != nil {
		return nil, PeopleOut{}, err
	}
	if out.People == nil {
		out.People = []people.PersonRow{}
	}
	return nil, out, nil
}

type CohortsIn struct {
	Site string `json:"site" jsonschema:"site id, name or domain"`
}

type CohortsOut struct {
	Site string `json:"site"`
	people.CohortReport
}

func (t *tools) cohorts(ctx context.Context, _ *sdk.CallToolRequest, in CohortsIn) (*sdk.CallToolResult, CohortsOut, error) {
	s, err := t.resolve(ctx, in.Site)
	if err != nil {
		return nil, CohortsOut{}, err
	}
	if t.st.People == nil {
		return nil, CohortsOut{}, fmt.Errorf("people explorer is not configured")
	}
	rep, err := t.st.People.Cohorts(ctx, s.ID, t.st.Now())
	if err != nil {
		return nil, CohortsOut{}, err
	}
	return nil, CohortsOut{Site: s.Name, CohortReport: rep}, nil
}

// ---- anomalies ----

type AnomaliesIn struct {
	Site        string  `json:"site" jsonschema:"site id, name or domain"`
	Window      string  `json:"window,omitempty" jsonschema:"daily (yesterday vs previous weeks) or hourly (last complete hour); default daily"`
	MinPercent  float64 `json:"min_percent,omitempty" jsonschema:"minimum absolute deviation percent, default 30"`
	MinExpected float64 `json:"min_expected,omitempty" jsonschema:"minimum expected value, default 10"`
}

type AnomaliesOut struct {
	Site      string                `json:"site"`
	Window    string                `json:"window"`
	Anomalies []anomalies.Detection `json:"anomalies"`
}

func (t *tools) anomaliesTool(ctx context.Context, _ *sdk.CallToolRequest, in AnomaliesIn) (*sdk.CallToolResult, AnomaliesOut, error) {
	s, err := t.resolve(ctx, in.Site)
	if err != nil {
		return nil, AnomaliesOut{}, err
	}
	if t.st.Anomalies == nil {
		return nil, AnomaliesOut{}, fmt.Errorf("anomaly detection is not configured")
	}
	window := strings.ToLower(strings.TrimSpace(in.Window))
	if window == "" {
		window = "daily"
	}
	minPercent := in.MinPercent
	if minPercent <= 0 {
		minPercent = 30
	}
	minExpected := in.MinExpected
	if minExpected <= 0 {
		minExpected = 10
	}
	now := t.st.Now().UTC()
	var dets []anomalies.Detection
	if window == "hourly" {
		hour := now.Truncate(time.Hour).Add(-time.Hour)
		dets, err = t.st.Anomalies.ScanHourly(ctx, s.ID, hour, minExpected, minPercent)
	} else {
		day := now.Truncate(24*time.Hour).AddDate(0, 0, -1)
		dets, err = t.st.Anomalies.ScanDaily(ctx, s.ID, day, minExpected, minPercent)
	}
	if err != nil {
		return nil, AnomaliesOut{}, err
	}
	if dets == nil {
		dets = []anomalies.Detection{}
	}
	return nil, AnomaliesOut{Site: s.Name, Window: window, Anomalies: dets}, nil
}
