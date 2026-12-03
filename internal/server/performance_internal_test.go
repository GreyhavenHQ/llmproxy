package server

import (
	"testing"
	"time"
)

func TestHistogramFigure(t *testing.T) {
	h := histogram{}
	for v := 1; v <= 10; v++ {
		h.add(int64(v), 1, float64(v))
	}
	f := h.figure()
	if *f.Mean != 5.5 || *f.P50 != 5 || *f.P95 != 10 {
		t.Fatalf("figure = %v/%v/%v, want 5.5/5/10", *f.Mean, *f.P50, *f.P95)
	}

	// A bin of several samples reads as their mean.
	shared := histogram{}
	shared.add(7, 2, 3.0+3.2)
	f = shared.figure()
	if *f.P50 != 3.1 || *f.P95 != 3.1 || *f.Mean != 3.1 {
		t.Fatalf("shared bin = %v/%v/%v, want 3.1", *f.Mean, *f.P50, *f.P95)
	}
}

func TestFigureEmptyIsNull(t *testing.T) {
	f := histogram{}.figure()
	if f.Mean != nil || f.P50 != nil || f.P95 != nil {
		t.Fatalf("empty figure = %+v, want all nil", f)
	}
}

func TestConcurrencySweep(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return base.Add(time.Duration(s) * time.Second) }
	from, to := base, at(100)

	overlapping := concurrencySegments([]interval{{at(0), at(30)}, {at(10), at(40)}, {at(20), at(50)}})
	avg, peak := concurrency(overlapping, from, to)
	if peak != 3 {
		t.Fatalf("overlapping peak = %d, want 3", peak)
	}
	if avg != 0.9 {
		t.Fatalf("overlapping average = %v, want 0.9", avg)
	}

	touching := concurrencySegments([]interval{{at(0), at(10)}, {at(10), at(20)}})
	if _, peak := concurrency(touching, from, to); peak != 1 {
		t.Fatalf("touching peak = %d, want 1", peak)
	}

	split := concurrencySegments([]interval{{at(90), at(110)}})
	avg, peak = concurrency(split, from, to)
	if peak != 1 || avg != 0.1 {
		t.Fatalf("boundary-spanning = %v/%d, want 0.1/1", avg, peak)
	}
}
