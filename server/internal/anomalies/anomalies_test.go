package anomalies

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
)

// anomalousDay is a Monday; its eight prior same-weekday samples are the
// eight Mondays before it.
var anomalousDay = time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)

func newTestDetector(t *testing.T) (*Detector, *database.DB) {
	t.Helper()
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ddl := `CREATE TABLE IF NOT EXISTS daily_stats (
		site_id TEXT NOT NULL, day TEXT NOT NULL, dim TEXT NOT NULL, key TEXT NOT NULL,
		pageviews INTEGER NOT NULL DEFAULT 0, visitors INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (site_id, day, dim, key));
		CREATE TABLE IF NOT EXISTS hourly_stats (
		site_id TEXT NOT NULL, hour TEXT NOT NULL,
		pageviews INTEGER NOT NULL DEFAULT 0, visitors INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (site_id, hour))`
	if _, err := db.ExecContext(context.Background(), ddl); err != nil {
		t.Fatal(err)
	}
	return New(db), db
}

func insertDaily(t *testing.T, db *database.DB, siteID string, day time.Time, dim, key string, pv, vis int) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(),
		`INSERT INTO daily_stats (site_id, day, dim, key, pageviews, visitors) VALUES (?,?,?,?,?,?)`,
		siteID, day.UTC().Format("2006-01-02"), dim, key, pv, vis); err != nil {
		t.Fatal(err)
	}
}

func insertHourly(t *testing.T, db *database.DB, siteID string, hour time.Time, pv, vis int) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(),
		`INSERT INTO hourly_stats (site_id, hour, pageviews, visitors) VALUES (?,?,?,?)`,
		siteID, hour.UTC().Format("2006-01-02T15"), pv, vis); err != nil {
		t.Fatal(err)
	}
}

func approx(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// seedDaily writes eight same-weekday samples plus the anomalous day for
// the site total and a few dimension keys:
//
//	total:   pv median 100 -> 200 (+100%), vis median 50 -> 60 (+20%)
//	page /pricing: pv median 10 -> 30 (+200%)
//	page /about:   pv median 20 -> 20 (0%)
//	country DE:    pv median 50 -> 5 (-90%), vis median 20 -> 2 (-90%)
//	channel email: pv median 5 -> 50 (+900%, below most minExpected)
//	ref google.com: pv median 10 -> 11 (+10%)
func seedDaily(t *testing.T, db *database.DB) {
	t.Helper()
	totalPV := []int{80, 90, 100, 100, 100, 100, 110, 120}
	for k := 1; k <= 8; k++ {
		day := anomalousDay.AddDate(0, 0, -7*k)
		pv := totalPV[k-1]
		insertDaily(t, db, "site_1", day, "total", "", pv, pv/2)
		insertDaily(t, db, "site_1", day, "page", "/pricing", 10, 5)
		insertDaily(t, db, "site_1", day, "page", "/about", 20, 10)
		insertDaily(t, db, "site_1", day, "country", "DE", 50, 20)
		insertDaily(t, db, "site_1", day, "channel", "email", 5, 3)
		insertDaily(t, db, "site_1", day, "ref", "google.com", 10, 5)
	}
	insertDaily(t, db, "site_1", anomalousDay, "total", "", 200, 60)
	insertDaily(t, db, "site_1", anomalousDay, "page", "/pricing", 30, 6)
	insertDaily(t, db, "site_1", anomalousDay, "page", "/about", 20, 10)
	insertDaily(t, db, "site_1", anomalousDay, "country", "DE", 5, 2)
	insertDaily(t, db, "site_1", anomalousDay, "channel", "email", 50, 30)
	insertDaily(t, db, "site_1", anomalousDay, "ref", "google.com", 11, 5)
}

func TestMedian(t *testing.T) {
	cases := []struct {
		in   []float64
		want float64
	}{
		{nil, 0},
		{[]float64{}, 0},
		{[]float64{5}, 5},
		{[]float64{3, 1, 2}, 2},
		{[]float64{4, 1, 3, 2}, 2.5},
		{[]float64{80, 90, 100, 100, 100, 100, 110, 120}, 100},
	}
	for _, c := range cases {
		if got := Median(c.in); !approx(got, c.want) {
			t.Fatalf("Median(%v) = %v, want %v", c.in, got, c.want)
		}
	}
	in := []float64{3, 1, 2}
	_ = Median(in)
	if in[0] != 3 || in[1] != 1 || in[2] != 2 {
		t.Fatalf("Median mutated its input: %v", in)
	}
}

func TestDetectDaily(t *testing.T) {
	d, db := newTestDetector(t)
	seedDaily(t, db)
	ctx := context.Background()

	det, found, err := d.DetectDaily(ctx, "site_1", "pageviews", "", "", anomalousDay)
	if err != nil || !found {
		t.Fatalf("total pageviews: %+v found=%v err=%v", det, found, err)
	}
	if det.Actual != 200 || det.Expected != 100 || det.Median != 100 || !approx(det.DeviationPercent, 100) ||
		det.Direction != "up" || det.Samples != 8 || det.Period != "daily" || det.Dim != "total" || det.DimKey != "" || det.At != "2026-01-05" {
		t.Fatalf("total pageviews detection: %+v", det)
	}

	det, found, err = d.DetectDaily(ctx, "site_1", "visitors", "total", "", anomalousDay)
	if err != nil || !found || det.Actual != 60 || det.Expected != 50 || !approx(det.DeviationPercent, 20) || det.Direction != "up" {
		t.Fatalf("total visitors: %+v found=%v err=%v", det, found, err)
	}

	det, found, err = d.DetectDaily(ctx, "site_1", "pageviews", "page", "/pricing", anomalousDay)
	if err != nil || !found || det.Actual != 30 || det.Expected != 10 || !approx(det.DeviationPercent, 200) || det.Dim != "page" || det.DimKey != "/pricing" {
		t.Fatalf("page /pricing: %+v found=%v err=%v", det, found, err)
	}

	// A drop: DE fell 90% under its median.
	det, found, err = d.DetectDaily(ctx, "site_1", "pageviews", "country", "DE", anomalousDay)
	if err != nil || !found || det.Actual != 5 || det.Expected != 50 || !approx(det.DeviationPercent, -90) || det.Direction != "down" {
		t.Fatalf("country DE: %+v found=%v err=%v", det, found, err)
	}

	// No baseline at all: not found, no samples.
	det, found, err = d.DetectDaily(ctx, "site_1", "pageviews", "", "", time.Date(2030, 1, 7, 0, 0, 0, 0, time.UTC))
	if err != nil || found || det.Samples != 0 || det.Expected != 0 {
		t.Fatalf("no baseline: %+v found=%v err=%v", det, found, err)
	}

	// Missing actual row against a real baseline reads as zero traffic.
	nextWeek := anomalousDay.AddDate(0, 0, 7)
	det, found, err = d.DetectDaily(ctx, "site_1", "pageviews", "", "", nextWeek)
	if err != nil || !found || det.Actual != 0 || det.Direction != "down" {
		t.Fatalf("missing actual day: %+v found=%v err=%v", det, found, err)
	}

	if _, _, err := d.DetectDaily(ctx, "site_1", "sessions", "", "", anomalousDay); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad metric: %v", err)
	}
}

func TestScanDaily(t *testing.T) {
	d, db := newTestDetector(t)
	seedDaily(t, db)
	ctx := context.Background()

	out, err := d.ScanDaily(ctx, "site_1", anomalousDay, 10, 50)
	if err != nil {
		t.Fatal(err)
	}
	type key struct{ metric, dim, dimKey string }
	got := map[key]Detection{}
	for _, det := range out {
		if det.Period != "daily" || det.At != "2026-01-05" {
			t.Fatalf("scan detection period/at: %+v", det)
		}
		got[key{det.Metric, det.Dim, det.DimKey}] = det
	}
	want := map[key]struct {
		dev float64
		dir string
	}{
		{"pageviews", "total", ""}:        {100, "up"},
		{"pageviews", "page", "/pricing"}: {200, "up"},
		{"pageviews", "country", "DE"}:    {-90, "down"},
		{"visitors", "country", "DE"}:     {-90, "down"},
	}
	if len(got) != len(want) {
		t.Fatalf("scan returned %d detections %+v, want %d keys %v", len(got), out, len(want), want)
	}
	for k, w := range want {
		det, ok := got[k]
		if !ok || !approx(det.DeviationPercent, w.dev) || det.Direction != w.dir {
			t.Fatalf("scan[%v]: got %+v ok=%v, want dev=%v dir=%s", k, det, ok, w.dev, w.dir)
		}
	}
	// Filtered out on purpose: total visitors (+20%), /about (0%),
	// channel email (+900% but expected 5 < 10), ref google.com (+10%).
	for _, k := range []key{
		{"visitors", "total", ""},
		{"pageviews", "page", "/about"},
		{"pageviews", "channel", "email"},
		{"pageviews", "ref", "google.com"},
	} {
		if _, ok := got[k]; ok {
			t.Fatalf("scan must filter %v, got %+v", k, got[k])
		}
	}
}

func TestDetectAndScanHourly(t *testing.T) {
	d, db := newTestDetector(t)
	ctx := context.Background()
	hour := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC) // 10:00 UTC
	pv := []int{10, 20, 30, 40, 50, 60, 70}
	for k := 1; k <= 7; k++ {
		insertHourly(t, db, "site_1", hour.Add(-24*time.Hour*time.Duration(k)), pv[k-1], pv[k-1]/2)
	}
	insertHourly(t, db, "site_1", hour, 80, 20)

	det, found, err := d.DetectHourly(ctx, "site_1", "pageviews", hour)
	if err != nil || !found {
		t.Fatalf("hourly pageviews: %+v found=%v err=%v", det, found, err)
	}
	if det.Actual != 80 || det.Expected != 40 || !approx(det.DeviationPercent, 100) || det.Direction != "up" ||
		det.Samples != 7 || det.Period != "hourly" || det.At != "2026-01-05T10" || det.Dim != "total" {
		t.Fatalf("hourly pageviews detection: %+v", det)
	}

	det, found, err = d.DetectHourly(ctx, "site_1", "visitors", hour)
	if err != nil || !found || det.Actual != 20 || det.Expected != 20 || det.Direction != "flat" {
		t.Fatalf("hourly visitors: %+v found=%v err=%v", det, found, err)
	}

	out, err := d.ScanHourly(ctx, "site_1", hour, 10, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].Metric != "pageviews" {
		t.Fatalf("scan hourly: %+v", out)
	}
	if _, _, err := d.DetectHourly(ctx, "site_1", "sessions", hour); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad hourly metric: %v", err)
	}
}

func TestBreach(t *testing.T) {
	up := Detection{Expected: 100, DeviationPercent: 100, Direction: "up"}
	down := Detection{Expected: 100, DeviationPercent: -75, Direction: "down"}
	cases := []struct {
		det            Detection
		minExp, minPct float64
		direction      string
		want           bool
	}{
		{up, 50, 50, "both", true},
		{up, 50, 50, "up", true},
		{up, 50, 50, "down", false},
		{down, 50, 50, "both", true},
		{down, 50, 50, "up", false},
		{down, 50, 50, "down", true},
		{Detection{Expected: 100, DeviationPercent: 49.9, Direction: "up"}, 0, 50, "both", false},
		{Detection{Expected: 10, DeviationPercent: 100, Direction: "up"}, 50, 50, "both", false},
		{Detection{Expected: 50, DeviationPercent: 50, Direction: "up"}, 50, 50, "both", true}, // thresholds are inclusive
		{Detection{Expected: 0, DeviationPercent: 0, Direction: "flat"}, 0, 0, "both", false},
		{Detection{Expected: 100, DeviationPercent: 0, Direction: "flat"}, 10, 50, "both", false},
	}
	for _, c := range cases {
		if got := Breach(c.det, c.minExp, c.minPct, c.direction); got != c.want {
			t.Fatalf("Breach(%+v, %v, %v, %q) = %v, want %v", c.det, c.minExp, c.minPct, c.direction, got, c.want)
		}
	}
}
