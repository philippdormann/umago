// Package anomalies detects traffic deviations against a median baseline
// built from the rollup tables: the same weekday over the previous eight
// weeks for a day, the same hour-of-day over the previous seven days for
// an hour. It owns no tables; alert rules live elsewhere.
package anomalies

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
)

const (
	dayLayout  = "2006-01-02"
	hourLayout = "2006-01-02T15"

	dailySampleWeeks = 8 // same weekday, day-7 .. day-56
	hourlySampleDays = 7 // same hour-of-day, hour-24h .. hour-168h

	topKeysPerDim = 5
)

// ErrInvalid wraps validation failures on a detection request.
var ErrInvalid = errors.New("invalid anomaly detection request")

// scanDims are the daily breakdown dimensions ScanDaily checks, in order.
var scanDims = []string{"page", "ref", "country", "channel", "event"}

// Detection is one metric compared against its median baseline.
type Detection struct {
	SiteID           string  `json:"site_id"`
	Metric           string  `json:"metric"` // pageviews | visitors
	Dim              string  `json:"dim"`    // "total" for site totals
	DimKey           string  `json:"dim_key"`
	Period           string  `json:"period"` // daily | hourly
	Actual           float64 `json:"actual"`
	Expected         float64 `json:"expected"`
	Median           float64 `json:"median"`
	DeviationPercent float64 `json:"deviation_percent"`
	Direction        string  `json:"direction"` // up | down | flat
	Samples          int     `json:"samples"`
	At               string  `json:"at"` // day (YYYY-MM-DD) or hour (YYYY-MM-DDTHH)
}

// Median returns the middle sample, or the mean of the middle two for an
// even count. It returns 0 for no samples and does not mutate its input.
func Median(samples []float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	sorted := make([]float64, len(samples))
	copy(sorted, samples)
	sort.Float64s(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}

// Breach reports whether det deviates enough to alert: its expected value
// reaches minExpected and |deviation| reaches minPercent. direction
// filters by det.Direction: "up" or "down" only, anything else (including
// "both") allows either. A detection with no baseline never breaches.
func Breach(det Detection, minExpected, minPercent float64, direction string) bool {
	if det.Expected <= 0 || det.Expected < minExpected {
		return false
	}
	if math.Abs(det.DeviationPercent) < minPercent {
		return false
	}
	switch direction {
	case "up":
		return det.Direction == "up"
	case "down":
		return det.Direction == "down"
	default:
		return true
	}
}

// Detector reads baselines from the rollup tables.
type Detector struct{ DB *database.DB }

// New returns a Detector.
func New(db *database.DB) *Detector { return &Detector{DB: db} }

func metricColumn(metric string) (string, error) {
	switch metric {
	case "pageviews", "visitors":
		return metric, nil
	default:
		return "", fmt.Errorf("%w: metric must be pageviews or visitors", ErrInvalid)
	}
}

func directionOf(actual, expected float64) string {
	switch {
	case actual > expected:
		return "up"
	case actual < expected:
		return "down"
	default:
		return "flat"
	}
}

// buildDetection fills det and reports whether a usable baseline exists:
// at least one sample and a non-zero median. A missing actual row reads
// as 0, so a silent day against a real baseline still deviates.
func buildDetection(siteID, metric, dim, dimKey, period, at string, actual float64, samples []float64) (Detection, bool) {
	median := Median(samples)
	det := Detection{
		SiteID: siteID, Metric: metric, Dim: dim, DimKey: dimKey, Period: period, At: at,
		Actual: actual, Expected: median, Median: median, Samples: len(samples),
	}
	if median != 0 {
		det.DeviationPercent = (actual - median) / median * 100
	}
	det.Direction = directionOf(actual, median)
	return det, len(samples) > 0 && median != 0
}

// DetectDaily compares one day's metric against the same weekday in the
// previous eight weeks. dim "" (or "total") reads the site-total row.
// The returned detection is usable only when the bool is true.
func (d *Detector) DetectDaily(ctx context.Context, siteID, metric, dim, dimKey string, day time.Time) (Detection, bool, error) {
	col, err := metricColumn(metric)
	if err != nil {
		return Detection{}, false, err
	}
	if dim == "" || dim == "total" {
		dim, dimKey = "total", ""
	}
	d0 := day.UTC().Truncate(24 * time.Hour)
	actual, err := d.dailyValue(ctx, siteID, dim, dimKey, col, d0.Format(dayLayout))
	if err != nil {
		return Detection{}, false, err
	}
	days := make([]string, 0, dailySampleWeeks)
	for k := 1; k <= dailySampleWeeks; k++ {
		days = append(days, d0.AddDate(0, 0, -7*k).Format(dayLayout))
	}
	samples, err := d.dailySamples(ctx, siteID, dim, dimKey, col, days)
	if err != nil {
		return Detection{}, false, err
	}
	det, found := buildDetection(siteID, metric, dim, dimKey, "daily", d0.Format(dayLayout), actual, samples)
	return det, found, nil
}

// DetectHourly compares one hour's metric against the same hour-of-day on
// the previous seven days, from hourly_stats site totals.
func (d *Detector) DetectHourly(ctx context.Context, siteID, metric string, hour time.Time) (Detection, bool, error) {
	col, err := metricColumn(metric)
	if err != nil {
		return Detection{}, false, err
	}
	h0 := hour.UTC().Truncate(time.Hour)
	actual, err := d.hourlyValue(ctx, siteID, col, h0.Format(hourLayout))
	if err != nil {
		return Detection{}, false, err
	}
	hours := make([]string, 0, hourlySampleDays)
	for k := 1; k <= hourlySampleDays; k++ {
		hours = append(hours, h0.Add(-24*time.Hour*time.Duration(k)).Format(hourLayout))
	}
	samples, err := d.hourlySamples(ctx, siteID, col, hours)
	if err != nil {
		return Detection{}, false, err
	}
	det, found := buildDetection(siteID, metric, "total", "", "hourly", h0.Format(hourLayout), actual, samples)
	return det, found, nil
}

// ScanDaily checks the site totals plus the top 5 keys of each scan dim
// present that day (by pageviews), for both metrics, and returns only
// detections breaching minExpected/minPercent in either direction.
func (d *Detector) ScanDaily(ctx context.Context, siteID string, day time.Time, minExpected, minPercent float64) ([]Detection, error) {
	out := []Detection{}
	add := func(det Detection, found bool) {
		if found && Breach(det, minExpected, minPercent, "both") {
			out = append(out, det)
		}
	}
	for _, metric := range []string{"pageviews", "visitors"} {
		det, found, err := d.DetectDaily(ctx, siteID, metric, "", "", day)
		if err != nil {
			return nil, err
		}
		add(det, found)
	}
	dayKey := day.UTC().Truncate(24 * time.Hour).Format(dayLayout)
	for _, dim := range scanDims {
		keys, err := d.topKeys(ctx, siteID, dim, dayKey)
		if err != nil {
			return nil, err
		}
		for _, key := range keys {
			for _, metric := range []string{"pageviews", "visitors"} {
				det, found, err := d.DetectDaily(ctx, siteID, metric, dim, key, day)
				if err != nil {
					return nil, err
				}
				add(det, found)
			}
		}
	}
	return out, nil
}

// ScanHourly checks both metrics' site totals for one hour against the
// same hour-of-day on the previous seven days.
func (d *Detector) ScanHourly(ctx context.Context, siteID string, hour time.Time, minExpected, minPercent float64) ([]Detection, error) {
	out := []Detection{}
	for _, metric := range []string{"pageviews", "visitors"} {
		det, found, err := d.DetectHourly(ctx, siteID, metric, hour)
		if err != nil {
			return nil, err
		}
		if found && Breach(det, minExpected, minPercent, "both") {
			out = append(out, det)
		}
	}
	return out, nil
}

func (d *Detector) dailyValue(ctx context.Context, siteID, dim, key, col, day string) (float64, error) {
	var v int64
	err := d.DB.QueryRowContext(ctx, `SELECT `+col+` FROM daily_stats WHERE site_id = ? AND day = ? AND dim = ? AND key = ?`, siteID, day, dim, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return float64(v), nil
}

func (d *Detector) dailySamples(ctx context.Context, siteID, dim, key, col string, days []string) ([]float64, error) {
	if len(days) == 0 {
		return nil, nil
	}
	args := []any{siteID, dim, key}
	for _, day := range days {
		args = append(args, day)
	}
	rows, err := d.DB.QueryContext(ctx, `SELECT `+col+` FROM daily_stats WHERE site_id = ? AND dim = ? AND key = ? AND day IN (`+inPlaceholders(len(days))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanValues(rows)
}

func (d *Detector) hourlyValue(ctx context.Context, siteID, col, hour string) (float64, error) {
	var v int64
	err := d.DB.QueryRowContext(ctx, `SELECT `+col+` FROM hourly_stats WHERE site_id = ? AND hour = ?`, siteID, hour).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return float64(v), nil
}

func (d *Detector) hourlySamples(ctx context.Context, siteID, col string, hours []string) ([]float64, error) {
	if len(hours) == 0 {
		return nil, nil
	}
	args := []any{siteID}
	for _, hour := range hours {
		args = append(args, hour)
	}
	rows, err := d.DB.QueryContext(ctx, `SELECT `+col+` FROM hourly_stats WHERE site_id = ? AND hour IN (`+inPlaceholders(len(hours))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanValues(rows)
}

func (d *Detector) topKeys(ctx context.Context, siteID, dim, day string) ([]string, error) {
	rows, err := d.DB.QueryContext(ctx, `SELECT key FROM daily_stats WHERE site_id = ? AND day = ? AND dim = ? ORDER BY pageviews DESC, key ASC LIMIT ?`, siteID, day, dim, topKeysPerDim)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []string{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

func inPlaceholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func scanValues(rows *sql.Rows) ([]float64, error) {
	out := []float64{}
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, float64(v))
	}
	return out, rows.Err()
}
