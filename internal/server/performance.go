package server

import (
	"math"
	"net/http"
	"sort"
	"time"

	"github.com/greyhavenhq/llmproxy/internal/apierr"
	"github.com/greyhavenhq/llmproxy/internal/store"
)

// performanceEventCap bounds the raw events one /stats/performance call reads
// for peak concurrency. A window holding more requests shows no peak.
var performanceEventCap = 200000

// latencyMetrics are the histogram metrics, named as the response fields.
var latencyMetrics = []string{"duration_ms", "ttft_ms", "tokens_per_second"}

// figure is the mean, p50 and p95 of one measure; nil when nothing qualified.
type figure struct {
	Mean *float64 `json:"mean"`
	P50  *float64 `json:"p50"`
	P95  *float64 `json:"p95"`
}

type binStats struct {
	samples int64
	total   float64
}

// histogram is one latency metric in 3% bins, keyed by bin index.
type histogram map[int64]*binStats

func (h histogram) add(bin, samples int64, total float64) {
	b := h[bin]
	if b == nil {
		b = &binStats{}
		h[bin] = b
	}
	b.samples += samples
	b.total += total
}

// figure reads the mean exactly from the sums, and each percentile as the
// mean of the nearest-rank sample's bin: exact for a bin of one sample, and
// within the 3% bin width otherwise.
func (h histogram) figure() figure {
	bins := make([]int64, 0, len(h))
	var n int64
	var sum float64
	for bin, b := range h {
		bins = append(bins, bin)
		n += b.samples
		sum += b.total
	}
	if n == 0 {
		return figure{}
	}
	sort.Slice(bins, func(i, j int) bool { return bins[i] < bins[j] })
	at := func(p float64) float64 {
		rank := max(int64(math.Ceil(p/100*float64(n))), 1)
		var seen int64
		for _, bin := range bins {
			seen += h[bin].samples
			if seen >= rank {
				return h[bin].total / float64(h[bin].samples)
			}
		}
		return h[bins[len(bins)-1]].total / float64(h[bins[len(bins)-1]].samples)
	}
	mean, p50, p95 := sum/float64(n), at(50), at(95)
	return figure{Mean: &mean, P50: &p50, P95: &p95}
}

// perfStats is the request count and latency histograms of one slice.
type perfStats struct {
	requests int64
	latency  map[string]histogram
}

func newPerfStats() *perfStats {
	p := &perfStats{latency: make(map[string]histogram, len(latencyMetrics))}
	for _, m := range latencyMetrics {
		p.latency[m] = histogram{}
	}
	return p
}

func (p *perfStats) addLatency(b store.LatencyBin) {
	if h, ok := p.latency[b.Metric]; ok {
		h.add(b.Bin, b.Samples, b.Total)
	}
}

// view reports requests (every request) and measured (the ok, uncancelled
// ones behind the latency figures).
func (p *perfStats) view() map[string]any {
	var measured int64
	for _, b := range p.latency["duration_ms"] {
		measured += b.samples
	}
	view := map[string]any{"requests": p.requests, "measured": measured}
	for _, m := range latencyMetrics {
		view[m] = p.latency[m].figure()
	}
	return view
}

type interval struct{ start, end time.Time }

// segment is a stretch of time with a constant number of requests in flight.
type segment struct {
	start, end time.Time
	count      int
}

// concurrencySegments sweeps the start and end points into sorted segments.
// An end sorts before a start at the same instant, so touching intervals do
// not overlap.
func concurrencySegments(spans []interval) []segment {
	type point struct {
		at    time.Time
		delta int
	}
	points := make([]point, 0, 2*len(spans))
	for _, s := range spans {
		if !s.end.After(s.start) {
			continue
		}
		points = append(points, point{s.start, 1}, point{s.end, -1})
	}
	sort.Slice(points, func(i, j int) bool {
		if points[i].at.Equal(points[j].at) {
			return points[i].delta < points[j].delta
		}
		return points[i].at.Before(points[j].at)
	})
	var segs []segment
	count := 0
	for i, p := range points {
		count += p.delta
		if count > 0 && i+1 < len(points) && points[i+1].at.After(p.at) {
			segs = append(segs, segment{p.at, points[i+1].at, count})
		}
	}
	return segs
}

// concurrency returns the average and the peak in-flight count over
// [from, to) from segments sorted by start.
func concurrency(segs []segment, from, to time.Time) (float64, int) {
	if !to.After(from) {
		return 0, 0
	}
	i := sort.Search(len(segs), func(i int) bool { return segs[i].end.After(from) })
	var busy time.Duration
	peak := 0
	for ; i < len(segs) && segs[i].start.Before(to); i++ {
		start, end := segs[i].start, segs[i].end
		if start.Before(from) {
			start = from
		}
		if end.After(to) {
			end = to
		}
		busy += time.Duration(segs[i].count) * end.Sub(start)
		if segs[i].count > peak {
			peak = segs[i].count
		}
	}
	return float64(busy) / float64(to.Sub(from)), peak
}

// handleStatsPerformance answers the performance view: latency, time to first
// token, output speed and concurrency under the shared stats filters, read
// from the rollups. Latency figures land in the bucket where the request
// ended. Average concurrency credits each request's time to the bucket it
// happened in; peak concurrency needs every request's span, so it is read
// from raw events and left out when the window holds more than
// performanceEventCap requests.
func (s *Server) handleStatsPerformance(w http.ResponseWriter, r *http.Request, auth *Auth) {
	filter, ok := s.statsFilter(w, r)
	if !ok {
		return
	}
	granularity := r.URL.Query().Get("bucket")
	if granularity == "" {
		granularity = "day"
	}
	if !bucketGranularities[granularity] {
		writeProxyError(w, apierr.New(400, "invalid_bucket", "bucket must be hour, day, week or month"))
		return
	}
	data, err := s.store.Performance(r.Context(), filter, storeGranularity(granularity))
	if err != nil {
		internalErr(w, "failed to read performance data")
		return
	}

	summary := newPerfStats()
	byStart := make(map[time.Time]*perfStats)
	statsAt := func(at time.Time) *perfStats {
		if byStart[at] == nil {
			byStart[at] = newPerfStats()
		}
		return byStart[at]
	}
	busyMs := make(map[time.Time]float64)
	var earliest time.Time
	for _, b := range data.Buckets {
		at, ok := parseBucketKey(b.Bucket)
		if !ok {
			continue
		}
		if earliest.IsZero() || at.Before(earliest) {
			earliest = at
		}
		start := truncateBucket(at, granularity)
		statsAt(start).requests += b.Requests
		summary.requests += b.Requests
		busyMs[start] += float64(b.DurationMs - b.BusyBeforeMs)
		busyMs[truncateBucket(at.Add(-time.Nanosecond), granularity)] += float64(b.BusyBeforeMs)
	}
	for _, b := range data.BucketLatency {
		at, ok := parseBucketKey(b.Key)
		if !ok {
			continue
		}
		statsAt(truncateBucket(at, granularity)).addLatency(b)
		summary.addLatency(b)
	}
	type modelKey struct{ provider, alias string }
	byModel := make(map[modelKey]*perfStats)
	modelAt := func(k modelKey) *perfStats {
		if byModel[k] == nil {
			byModel[k] = newPerfStats()
		}
		return byModel[k]
	}
	for _, m := range data.Models {
		modelAt(modelKey{m.Provider, m.Alias}).requests += m.Requests
	}
	for _, b := range data.ModelLatency {
		modelAt(modelKey{b.Key, b.Alias}).addLatency(b)
	}

	first, last, perr := seriesBounds(filter.Since, filter.Until, earliest, granularity)
	if perr != nil {
		writeProxyError(w, perr)
		return
	}

	var segs []segment
	peakKnown := false
	if summary.requests <= int64(performanceEventCap) {
		spans, tooMany, err := s.store.PerformanceSpans(r.Context(), filter, performanceEventCap)
		if err != nil {
			internalErr(w, "failed to read performance data")
			return
		}
		if !tooMany {
			intervals := make([]interval, 0, len(spans))
			for _, sp := range spans {
				end, err := time.Parse(storeTimeLayout, sp.TS)
				if err != nil {
					continue
				}
				intervals = append(intervals, interval{end.Add(-time.Duration(sp.DurationMs) * time.Millisecond), end})
			}
			segs = concurrencySegments(intervals)
			peakKnown = true
		}
	}

	now := time.Now().UTC()
	var busy, elapsed float64
	peak := 0
	series := make([]map[string]any, 0, len(byStart))
	for at := first; !at.After(last); at = nextBucket(at, granularity) {
		if len(series) >= maxBuckets {
			writeProxyError(w, apierr.Newf(400, "range_too_large",
				"a %s series over this range needs more than %d buckets; narrow it or use a coarser bucket",
				granularity, maxBuckets))
			return
		}
		end := nextBucket(at, granularity)
		if end.After(now) {
			end = now
		}
		avg := 0.0
		if span := float64(end.Sub(at).Milliseconds()); span > 0 {
			avg = busyMs[at] / span
			busy += busyMs[at]
			elapsed += span
		}
		var bucketPeak any
		if peakKnown {
			_, p := concurrency(segs, at, end)
			peak = max(peak, p)
			bucketPeak = p
		}
		stats := byStart[at]
		if stats == nil {
			stats = newPerfStats()
		}
		view := stats.view()
		view["start"] = at.Format(time.RFC3339)
		view["concurrency"] = map[string]any{"average": avg, "peak": bucketPeak}
		series = append(series, view)
	}

	summaryView := summary.view()
	average := 0.0
	if elapsed > 0 {
		average = busy / elapsed
	}
	var summaryPeak any
	if peakKnown {
		summaryPeak = peak
	}
	summaryView["concurrency"] = map[string]any{"average": average, "peak": summaryPeak}

	models := make([]map[string]any, 0, len(byModel))
	for key, stats := range byModel {
		view := stats.view()
		view["provider"] = key.provider
		view["model"] = key.alias
		models = append(models, view)
	}
	sort.Slice(models, func(i, j int) bool {
		a, b := models[i]["requests"].(int64), models[j]["requests"].(int64)
		if a != b {
			return a > b
		}
		return models[i]["model"].(string) < models[j]["model"].(string)
	})
	writeJSON(w, 200, map[string]any{
		"bucket": granularity, "summary": summaryView, "series": series, "models": models,
	})
}
