package stats

import (
	"math"
	"testing"
)

func TestWilson(t *testing.T) {
	lo, hi := Wilson(50, 100)
	if math.Abs(lo-0.4038) > 0.002 || math.Abs(hi-0.5962) > 0.002 {
		t.Fatalf("wilson(50,100) = %.4f..%.4f, want ~0.404..0.596", lo, hi)
	}
	lo, hi = Wilson(0, 10)
	if lo != 0 || hi <= 0 || hi > 0.35 {
		t.Fatalf("wilson(0,10) = %.4f..%.4f, want 0..~0.28", lo, hi)
	}
	if lo, hi := Wilson(3, 0); lo != 0 || hi != 0 {
		t.Fatalf("wilson with n=0 = %.4f..%.4f, want 0..0", lo, hi)
	}
	lo, hi = Wilson(10, 10)
	if hi != 1 || lo < 0.65 {
		t.Fatalf("wilson(10,10) = %.4f..%.4f, want ~0.72..1", lo, hi)
	}
}

func TestCompareCounts(t *testing.T) {
	// Reliable base: pct headlined, interval excludes zero on a clear move.
	c := CompareCounts(310, 200)
	if c.Pct == nil || *c.Pct != 55 || !c.Reliable || !c.Significant {
		t.Fatalf("310v200: %+v", c)
	}
	if c.LowPct == nil || *c.LowPct <= 0 {
		t.Fatalf("310v200 interval should exclude 0: %+v", c)
	}
	// Small base: pct suppressed even though the move looks dramatic.
	c = CompareCounts(6, 3)
	if c.Pct != nil {
		t.Fatalf("6v3 pct must be suppressed, got %v", *c.Pct)
	}
	if c.Reliable {
		t.Fatalf("6v3 must be unreliable")
	}
	if c.Current != 6 || c.Base != 3 {
		t.Fatalf("absolutes missing: %+v", c)
	}
	// Flat on a reliable base: pct present, not significant.
	c = CompareCounts(205, 200)
	if c.Pct == nil || !c.Reliable || c.Significant {
		t.Fatalf("205v200: %+v", c)
	}
	// Zero base: no percent at all.
	c = CompareCounts(40, 0)
	if c.Pct != nil || c.LowPct != nil || c.Reliable {
		t.Fatalf("40v0: %+v", c)
	}
	c = CompareCounts(0, 0)
	if c.Pct != nil || c.Significant {
		t.Fatalf("0v0: %+v", c)
	}
	// Clear drop on reliable base is significant and negative.
	c = CompareCounts(100, 200)
	if c.Pct == nil || *c.Pct != -50 || !c.Significant {
		t.Fatalf("100v200: %+v", c)
	}
}
