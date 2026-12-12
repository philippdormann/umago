package stats

import (
	"context"
	"math"
	"time"
)

// MinBase is the smallest previous-window count whose percent change may be
// headlined. Below it, percent moves are noise dressed as signal ("3 to 6
// visitors = +100%"), so Change.Pct is suppressed and callers show absolutes.
const MinBase = 30

// Wilson returns the 95% Wilson score interval for a proportion k/n. It
// behaves well at small n and near 0 or 1, where the normal approximation
// does not. n <= 0 yields (0, 0).
func Wilson(k, n int) (lo, hi float64) {
	if n <= 0 {
		return 0, 0
	}
	const z = 1.96
	p := float64(k) / float64(n)
	nf := float64(n)
	denom := 1 + z*z/nf
	centre := (p + z*z/(2*nf)) / denom
	half := z * math.Sqrt(p*(1-p)/nf+z*z/(4*nf*nf)) / denom
	lo, hi = centre-half, centre+half
	if lo < 0 {
		lo = 0
	}
	if hi > 1 {
		hi = 1
	}
	return lo, hi
}

// Change is an honesty-aware comparison of a count against its previous
// window. Pct is nil when the base is too small to headline (or zero); the
// interval bounds are still reported whenever both counts allow one.
// Reliable means the base reached MinBase. Significant means the 95%
// interval for the percent change excludes zero.
type Change struct {
	Pct         *float64 `json:"pct"`
	LowPct      *float64 `json:"low_pct,omitempty"`
	HighPct     *float64 `json:"high_pct,omitempty"`
	Current     int      `json:"current"`
	Base        int      `json:"base"`
	Reliable    bool     `json:"reliable"`
	Significant bool     `json:"significant"`
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// CompareCounts compares cur against prev, counts from equal-length windows.
// The interval uses the Poisson rate-ratio approximation (log scale):
// SE(log RR) = sqrt(1/cur + 1/prev).
func CompareCounts(cur, prev int) Change {
	c := Change{Current: cur, Base: prev}
	if prev <= 0 || cur <= 0 {
		// No ratio exists. A move away from zero is reported through the
		// absolutes, never as a percent.
		return c
	}
	rr := float64(cur) / float64(prev)
	se := math.Sqrt(1/float64(cur) + 1/float64(prev))
	lo := math.Exp(math.Log(rr) - 1.96*se)
	hi := math.Exp(math.Log(rr) + 1.96*se)
	loPct := round1((lo - 1) * 100)
	hiPct := round1((hi - 1) * 100)
	c.LowPct, c.HighPct = &loPct, &hiPct
	c.Significant = loPct > 0 || hiPct < 0
	c.Reliable = prev >= MinBase
	if c.Reliable {
		p := round1((rr - 1) * 100)
		c.Pct = &p
	}
	return c
}

// Fidelity describes where a Summary's numbers came from and what they mean,
// so no reader has to guess whether a total is exact, truncated, or an
// approximation forced by the storage model.
type Fidelity struct {
	// Source is "rollup" (daily/hourly aggregates) or "raw" (segmented
	// views computed from retained raw events).
	Source string `json:"source"`
	// VisitorMetric says what a "visitor" total counts: daily uniques
	// summed over the window (rollups), bucket uniques summed (short
	// windows), or distinct visitor-days (raw segmented views).
	VisitorMetric string `json:"visitor_metric"`
	// Truncated mirrors Summary.Truncated.
	Truncated bool `json:"truncated"`
	// FoldedOtherPct is the share of breakdown counts folded into "Other"
	// by the per-day key cap, over the window's days. Rollups only.
	FoldedOtherPct float64 `json:"folded_other_pct,omitempty"`
}

// foldedOtherPct returns the percent of breakdown counts in [from, to)
// that the per-day key cap folded into "Other", across all dimensions.
func (s *Store) foldedOtherPct(ctx context.Context, siteID string, from, to time.Time) float64 {
	var other, total float64
	err := s.db.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN key = 'Other' THEN pageviews ELSE 0 END), 0),
		COALESCE(SUM(pageviews), 0)
		FROM daily_stats WHERE site_id = ? AND dim != 'total' AND day >= ? AND day <= ?`,
		siteID, from.Format("2006-01-02"), to.Add(-time.Second).Format("2006-01-02")).Scan(&other, &total)
	if err != nil || total == 0 {
		return 0
	}
	return math.Round(other/total*1000) / 10
}

// attachChanges fills the Change and Fidelity fields of a built Summary.
// prevOK is false when the comparison window is unavailable, in which case
// the changes report the current counts with a zero base.
func (s *Summary) attachChanges(source, bucket string, prevOK bool) {
	s.Fidelity.Source = source
	switch {
	case source == "raw":
		s.Fidelity.VisitorMetric = "distinct_visitor_days"
	case bucket == "day":
		s.Fidelity.VisitorMetric = "sum_of_daily_uniques"
	default:
		s.Fidelity.VisitorMetric = "sum_of_bucket_uniques"
	}
	s.Fidelity.Truncated = s.Truncated
	prevV, prevP := 0, 0
	if prevOK {
		prevV, prevP = s.Previous.Visitors, s.Previous.Pageviews
	}
	s.VisitorsChange = CompareCounts(s.Totals.Visitors, prevV)
	s.PageviewsChange = CompareCounts(s.Totals.Pageviews, prevP)
}
