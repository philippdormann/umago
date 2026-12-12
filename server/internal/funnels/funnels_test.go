package funnels

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/philippdormann/umago/server/internal/database"
	"github.com/philippdormann/umago/server/internal/ids"
)

func TestEvaluateHonestyIntervals(t *testing.T) {
	db, err := database.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	ins := func(kind, name, path, visitor string, mins int) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `INSERT INTO events (site_id, ts, kind, name, path, visitor) VALUES (?,?,?,?,?,?)`,
			"site_1", ids.Format(at.Add(time.Duration(mins)*time.Minute)), kind, name, path, visitor); err != nil {
			t.Fatal(err)
		}
	}
	// 30 visitors see /pricing; 15 of them then fire signup.
	for i := 0; i < 30; i++ {
		v := fmt.Sprintf("v%d", i)
		ins("pageview", "", "/pricing", v, 0)
		if i < 15 {
			ins("event", "signup", "", v, 5)
		}
	}
	s := New(db)
	res, err := s.Evaluate(ctx, "site_1", []Step{{Type: "page", Value: "/pricing"}, {Type: "event", Value: "signup"}},
		at.Add(-time.Hour), at.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Steps) != 2 || res.Steps[0].Visitors != 30 || res.Steps[1].Visitors != 15 {
		t.Fatalf("steps: %+v", res.Steps)
	}
	if res.Conversion != 0.5 || !(res.ConversionLow < 0.5 && 0.5 < res.ConversionHigh) {
		t.Fatalf("conversion CI: %v in %.4f..%.4f", res.Conversion, res.ConversionLow, res.ConversionHigh)
	}
	if !res.Steps[1].Reliable {
		t.Fatalf("step with 30 base visitors must be reliable: %+v", res.Steps[1])
	}
	// Below the honesty base the interval still brackets, Reliable is false.
	res, err = s.Evaluate(ctx, "site_1", []Step{{Type: "page", Value: "/pricing"}, {Type: "event", Value: "signup"}},
		at.Add(time.Hour), at.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Steps) == 0 || res.Steps[0].Reliable {
		t.Fatalf("empty window must be unreliable: %+v", res.Steps)
	}
}
