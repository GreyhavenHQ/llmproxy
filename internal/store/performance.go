package store

import (
	"context"
	"strconv"
)

// Performance reads the performance view of the filter window from the
// rollups, with buckets of granularity g. Latency samples exist only for ok,
// uncancelled requests, so an outcome filter selecting anything else leaves
// the histograms empty.
func (s *Store) Performance(ctx context.Context, f UsageFilter, g Granularity) (*Performance, error) {
	bucket := "SUBSTR(e.bucket, 1, " + strconv.Itoa(g.prefixLen()) + ")"
	out := &Performance{}

	from, args, err := s.aggregateFrom(f, g, eventRows, providerJoin)
	if err != nil {
		return nil, err
	}
	if err := s.scanRows(ctx, `SELECT `+bucket+`, `+sumInt("e.requests")+`, `+sumInt("e.duration_ms")+`,
		`+sumInt("CASE WHEN "+startsBucket(g)+" THEN e.busy_before_ms ELSE 0 END")+`
		FROM `+from+` GROUP BY `+bucket, args, func(scan func(...any) error) error {
		var b PerformanceBucket
		if err := scan(&b.Bucket, &b.Requests, &b.DurationMs, &b.BusyBeforeMs); err != nil {
			return err
		}
		out.Buckets = append(out.Buckets, b)
		return nil
	}); err != nil {
		return nil, err
	}

	from, args, err = s.aggregateFrom(f, GranularityMonth, eventRows, providerJoin)
	if err != nil {
		return nil, err
	}
	if err := s.scanRows(ctx, `SELECT `+providerNameSQL+`, e.alias, `+sumInt("e.requests")+`
		FROM `+from+` GROUP BY `+providerNameSQL+`, e.alias`, args, func(scan func(...any) error) error {
		var m PerformanceModel
		if err := scan(&m.Provider, &m.Alias, &m.Requests); err != nil {
			return err
		}
		out.Models = append(out.Models, m)
		return nil
	}); err != nil {
		return nil, err
	}

	if f.Outcome != "" && f.Outcome != "ok" {
		return out, nil
	}
	lf := f
	lf.Outcome = ""
	from, args, err = s.aggregateFrom(lf, g, latencyRows, providerJoin)
	if err != nil {
		return nil, err
	}
	if err := s.scanRows(ctx, `SELECT `+bucket+`, '', e.metric, e.bin, `+sumInt("e.samples")+`, SUM(e.total)
		FROM `+from+` GROUP BY `+bucket+`, e.metric, e.bin`, args, func(scan func(...any) error) error {
		var b LatencyBin
		if err := scan(&b.Key, &b.Alias, &b.Metric, &b.Bin, &b.Samples, &b.Total); err != nil {
			return err
		}
		out.BucketLatency = append(out.BucketLatency, b)
		return nil
	}); err != nil {
		return nil, err
	}
	from, args, err = s.aggregateFrom(lf, GranularityMonth, latencyRows, providerJoin)
	if err != nil {
		return nil, err
	}
	if err := s.scanRows(ctx, `SELECT `+providerNameSQL+`, e.alias, e.metric, e.bin, `+sumInt("e.samples")+`,
		SUM(e.total) FROM `+from+` GROUP BY `+providerNameSQL+`, e.alias, e.metric, e.bin`, args,
		func(scan func(...any) error) error {
			var b LatencyBin
			if err := scan(&b.Key, &b.Alias, &b.Metric, &b.Bin, &b.Samples, &b.Total); err != nil {
				return err
			}
			out.ModelLatency = append(out.ModelLatency, b)
			return nil
		}); err != nil {
		return nil, err
	}
	return out, nil
}

// startsBucket holds for a row (of any tier) that starts where its bucket of
// granularity g starts. Only such a row's busy_before_ms falls outside the
// bucket; for any other row that time lies within the same bucket.
func startsBucket(g Granularity) string {
	switch g {
	case GranularityDay:
		return "(LENGTH(e.bucket) < 13 OR SUBSTR(e.bucket, 12, 2) = '00')"
	case GranularityMonth:
		return "(LENGTH(e.bucket) = 7 OR (SUBSTR(e.bucket, 9, 2) = '01'" +
			" AND (LENGTH(e.bucket) = 10 OR SUBSTR(e.bucket, 12, 2) = '00')))"
	default:
		return "1 = 1"
	}
}

// PerformanceSpans returns the end and duration of every request in the
// filter window, at most limit of them. The bool is true when the window
// holds more than limit.
func (s *Store) PerformanceSpans(ctx context.Context, f UsageFilter, limit int) ([]PerformanceSpan, bool, error) {
	where, args := usageWhere(f)
	var out []PerformanceSpan
	err := s.scanRows(ctx, `SELECT e.ts, e.duration_ms FROM usage_event e`+providerJoin+where+` LIMIT ?`,
		append(args, limit+1), func(scan func(...any) error) error {
			var sp PerformanceSpan
			if err := scan(&sp.TS, &sp.DurationMs); err != nil {
				return err
			}
			out = append(out, sp)
			return nil
		})
	if err != nil {
		return nil, false, err
	}
	if len(out) > limit {
		return nil, true, nil
	}
	return out, false, nil
}

// scanRows runs query and calls row for each result row.
func (s *Store) scanRows(ctx context.Context, query string, args []any, row func(scan func(...any) error) error) error {
	rows, err := s.db.QueryContext(ctx, s.q(query), args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := row(rows.Scan); err != nil {
			return err
		}
	}
	return rows.Err()
}
