package store

import (
	"context"
	"sort"
	"strconv"
)

// Error analytics: the queries behind /stats/errors. Everything here reads
// usage metadata only; there is no content anywhere to aggregate.

// ErrorSeries buckets request counts by outcome at granularity g. Same
// timestamp-prefix bucketing as UsageSeries, without the units and cost: the
// errors chart needs counts only.
func (s *Store) ErrorSeries(ctx context.Context, f UsageFilter, g Granularity) ([]ErrorSeriesRow, error) {
	bucket := "SUBSTR(e.bucket, 1, " + strconv.Itoa(g.prefixLen()) + ")"
	from, args, err := s.aggregateFrom(f, g, eventRows, providerJoin)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT `+bucket+`, `+sumInt("e.requests")+`,
			`+sumInt("CASE WHEN e.outcome = 'ok' THEN e.requests ELSE 0 END")+`,
			`+sumInt("CASE WHEN e.outcome = 'upstream_error' THEN e.requests ELSE 0 END")+`,
			`+sumInt("CASE WHEN e.outcome = 'unreachable' THEN e.requests ELSE 0 END")+`,
			`+sumInt("CASE WHEN e.outcome = 'cancelled' THEN e.requests ELSE 0 END")+`
		FROM `+from+`
		GROUP BY `+bucket), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ErrorSeriesRow
	for rows.Next() {
		var r ErrorSeriesRow
		if err := rows.Scan(&r.Bucket, &r.Requests, &r.OK, &r.UpstreamError,
			&r.Unreachable, &r.Cancelled); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Bucket < out[j].Bucket })
	return out, nil
}

// ErrorBreakdown aggregates the filter window by (provider, model, endpoint,
// client, tags, outcome, error_kind, status_code), each cell carrying its
// request count, average duration, latest timestamp and duration-band counts
// (see durationBandBounds). One query feeds every roll-up the errors
// dashboard shows; ok rows are kept so a dimension's error rate has its
// denominator in the same response.
func (s *Store) ErrorBreakdown(ctx context.Context, f UsageFilter) ([]ErrorBreakdownRow, error) {
	const dims = providerNameSQL + `, e.alias, e.endpoint, e.client, e.tags,
		e.outcome, e.error_kind, e.status_code`
	from, args, err := s.aggregateFrom(f, GranularityMonth, eventRows, providerJoin)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT `+providerNameSQL+`, e.alias, e.endpoint, e.client, e.tags, e.outcome, e.error_kind,
			NULLIF(e.status_code, -1), `+sumInt("e.requests")+`,
			CAST(SUM(e.duration_ms) AS DOUBLE PRECISION) / CAST(SUM(e.requests) AS DOUBLE PRECISION),
			MAX(e.last_ts), `+bandColumns(func(i int) string { return sumInt("e.band_" + strconv.Itoa(i)) })+`
		FROM `+from+`
		GROUP BY `+dims), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ErrorBreakdownRow
	for rows.Next() {
		var r ErrorBreakdownRow
		if err := rows.Scan(&r.Provider, &r.Alias, &r.Endpoint, &r.Client, &r.Tags,
			&r.Outcome, &r.ErrorKind, &r.StatusCode, &r.Requests, &r.AvgMs, &r.LastSeen,
			&r.Bands[0], &r.Bands[1], &r.Bands[2], &r.Bands[3], &r.Bands[4],
			&r.Bands[5], &r.Bands[6]); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
