package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Usage aggregates read usage_rollup and usage_rollup_quantity instead of
// rescanning every event: hour, day and month rows maintained by database
// triggers, so every writer keeps them current whatever its version. A query
// window is split into the coarsest rollup buckets that fit it, with finer
// buckets at its edges and raw events for any partial hour. Usage is
// append-only; a path that ever deletes or rewrites events must rebuild the
// affected rollups.

// Granularity is a rollup bucket width.
type Granularity string

const (
	GranularityHour  Granularity = "hour"
	GranularityDay   Granularity = "day"
	GranularityMonth Granularity = "month"
)

// granularityRaw is the pseudo-tier of unaggregated events, used for window
// edges and to compute an aggregate straight from usage_event.
const granularityRaw Granularity = "raw"

var granularityOrder = []Granularity{granularityRaw, GranularityHour, GranularityDay, GranularityMonth}

// prefixLen is how much of a TimeFormat timestamp names the bucket.
func (g Granularity) prefixLen() int {
	switch g {
	case GranularityHour:
		return 13
	case GranularityDay:
		return 10
	default:
		return 7
	}
}

func (g Granularity) layout() string {
	return TimeFormat[:g.prefixLen()]
}

func (g Granularity) floor(t time.Time) time.Time {
	t = t.UTC()
	switch g {
	case GranularityHour:
		return t.Truncate(time.Hour)
	case GranularityDay:
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	default:
		return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
	}
}

func (g Granularity) ceil(t time.Time) time.Time {
	f := g.floor(t)
	if f.Equal(t) {
		return f
	}
	switch g {
	case GranularityHour:
		return f.Add(time.Hour)
	case GranularityDay:
		return f.AddDate(0, 0, 1)
	default:
		return f.AddDate(0, 1, 0)
	}
}

const rollupDims = `principal_id, api_key_id, provider_id, alias, endpoint, client, tags,
	outcome, error_kind, status_code, cancelled, failed_over`

const rollupMeasures = `requests, unpriced, cost, duration_ms, last_ts,
	band_0, band_1, band_2, band_3, band_4, band_5, band_6`

// durationBandBounds are the upper bounds in milliseconds of every band but
// the last. They sit around common client timeouts (60s, 120s), so a cluster
// of cancellations in one band reads as "the callers' timeout fired".
var durationBandBounds = [DurationBands - 1]int{1000, 5000, 15000, 30000, 60000, 120000}

// bandCase is 1 when the duration column falls in band i, else 0.
func bandCase(col string, i int) string {
	var cond string
	switch i {
	case 0:
		cond = col + " < " + strconv.Itoa(durationBandBounds[0])
	case DurationBands - 1:
		cond = col + " >= " + strconv.Itoa(durationBandBounds[i-1])
	default:
		cond = col + " >= " + strconv.Itoa(durationBandBounds[i-1]) +
			" AND " + col + " < " + strconv.Itoa(durationBandBounds[i])
	}
	return "CASE WHEN " + cond + " THEN 1 ELSE 0 END"
}

func bandColumns(expr func(i int) string) string {
	parts := make([]string, DurationBands)
	for i := range parts {
		parts[i] = expr(i)
	}
	return strings.Join(parts, ", ")
}

// rawEventRollup aggregates usage_event rows matching where into hourly
// rollup-shaped rows: bucket, rollupDims, rollupMeasures.
func rawEventRollup(where string) string {
	return `SELECT substr(ts, 1, 13) AS bucket, principal_id, api_key_id, provider_id, alias, endpoint,
		client, tags, outcome, error_kind, COALESCE(status_code, -1) AS status_code, cancelled, failed_over,
		COUNT(*) AS requests, SUM(unpriced) AS unpriced, SUM(cost) AS cost, SUM(duration_ms) AS duration_ms,
		MAX(ts) AS last_ts, ` + bandColumns(func(i int) string {
		return "SUM(" + bandCase("duration_ms", i) + ") AS band_" + strconv.Itoa(i)
	}) + `
	FROM usage_event WHERE ` + where + `
	GROUP BY substr(ts, 1, 13), principal_id, api_key_id, provider_id, alias, endpoint,
		client, tags, outcome, error_kind, COALESCE(status_code, -1), cancelled, failed_over`
}

// rawQuantityRollup is rawEventRollup for quantities: bucket, rollupDims,
// unit, quantity.
func rawQuantityRollup(where string) string {
	return `SELECT substr(e.ts, 1, 13) AS bucket, e.principal_id, e.api_key_id, e.provider_id, e.alias,
		e.endpoint, e.client, e.tags, e.outcome, e.error_kind, COALESCE(e.status_code, -1) AS status_code,
		e.cancelled, e.failed_over, q.unit, SUM(q.quantity) AS quantity
	FROM usage_quantity q JOIN usage_event e ON q.usage_event_id = e.id WHERE ` + where + `
	GROUP BY substr(e.ts, 1, 13), e.principal_id, e.api_key_id, e.provider_id, e.alias, e.endpoint,
		e.client, e.tags, e.outcome, e.error_kind, COALESCE(e.status_code, -1), e.cancelled, e.failed_over, q.unit`
}

// eventUpsertSQL folds the new usage_event row into one granularity. The
// same text runs in a SQLite trigger body and a Postgres trigger function.
func eventUpsertSQL(g Granularity) string {
	return `INSERT INTO usage_rollup (granularity, bucket, ` + rollupDims + `, ` + rollupMeasures + `)
	VALUES ('` + string(g) + `', substr(NEW.ts, 1, ` + strconv.Itoa(g.prefixLen()) + `),
		NEW.principal_id, NEW.api_key_id, NEW.provider_id, NEW.alias, NEW.endpoint, NEW.client, NEW.tags,
		NEW.outcome, NEW.error_kind, COALESCE(NEW.status_code, -1), NEW.cancelled, NEW.failed_over,
		1, NEW.unpriced, NEW.cost, NEW.duration_ms, NEW.ts, ` +
		bandColumns(func(i int) string { return bandCase("NEW.duration_ms", i) }) + `)
	ON CONFLICT (granularity, bucket, ` + rollupDims + `) DO UPDATE SET
		requests = usage_rollup.requests + excluded.requests,
		unpriced = usage_rollup.unpriced + excluded.unpriced,
		cost = CASE WHEN excluded.cost IS NULL THEN usage_rollup.cost
			ELSE COALESCE(usage_rollup.cost, 0) + excluded.cost END,
		duration_ms = usage_rollup.duration_ms + excluded.duration_ms,
		last_ts = CASE WHEN excluded.last_ts > usage_rollup.last_ts THEN excluded.last_ts
			ELSE usage_rollup.last_ts END, ` +
		bandColumns(func(i int) string {
			b := "band_" + strconv.Itoa(i)
			return b + " = usage_rollup." + b + " + excluded." + b
		})
}

// quantityUpsertSQL folds the new usage_quantity row into one granularity,
// reading its event's dimensions; the event is always inserted first.
func quantityUpsertSQL(g Granularity) string {
	return `INSERT INTO usage_rollup_quantity (granularity, bucket, ` + rollupDims + `, unit, quantity)
	SELECT '` + string(g) + `', substr(e.ts, 1, ` + strconv.Itoa(g.prefixLen()) + `),
		e.principal_id, e.api_key_id, e.provider_id, e.alias, e.endpoint, e.client, e.tags,
		e.outcome, e.error_kind, COALESCE(e.status_code, -1), e.cancelled, e.failed_over, NEW.unit, NEW.quantity
	FROM usage_event e WHERE e.id = NEW.usage_event_id
	ON CONFLICT (granularity, bucket, ` + rollupDims + `, unit) DO UPDATE SET
		quantity = usage_rollup_quantity.quantity + excluded.quantity`
}

var rollupGranularities = []Granularity{GranularityHour, GranularityDay, GranularityMonth}

func upsertBody(stmt func(Granularity) string) string {
	parts := make([]string, len(rollupGranularities))
	for i, g := range rollupGranularities {
		parts[i] = stmt(g) + ";"
	}
	return strings.Join(parts, "\n")
}

// rollupTriggerDDL creates (or replaces) the triggers that keep the rollups
// current on every insert.
func rollupTriggerDDL(dialect string) []string {
	ev, qty := upsertBody(eventUpsertSQL), upsertBody(quantityUpsertSQL)
	if dialect == "postgres" {
		return []string{
			`CREATE OR REPLACE FUNCTION usage_rollup_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
` + ev + `
RETURN NULL;
END $$`,
			`CREATE OR REPLACE FUNCTION usage_rollup_quantity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
` + qty + `
RETURN NULL;
END $$`,
			`DROP TRIGGER IF EXISTS usage_rollup_event ON usage_event`,
			`CREATE TRIGGER usage_rollup_event AFTER INSERT ON usage_event
				FOR EACH ROW EXECUTE FUNCTION usage_rollup_event()`,
			`DROP TRIGGER IF EXISTS usage_rollup_quantity ON usage_quantity`,
			`CREATE TRIGGER usage_rollup_quantity AFTER INSERT ON usage_quantity
				FOR EACH ROW EXECUTE FUNCTION usage_rollup_quantity()`,
		}
	}
	return []string{
		`DROP TRIGGER IF EXISTS usage_rollup_event`,
		"CREATE TRIGGER usage_rollup_event AFTER INSERT ON usage_event FOR EACH ROW BEGIN\n" + ev + "\nEND",
		`DROP TRIGGER IF EXISTS usage_rollup_quantity`,
		"CREATE TRIGGER usage_rollup_quantity AFTER INSERT ON usage_quantity FOR EACH ROW BEGIN\n" + qty + "\nEND",
	}
}

// rebuildRollups recomputes every rollup bucket from the hour of from onward
// (everything when from is zero) out of the raw events. Coarser buckets are
// summed from finer ones, so a day or month straddling from is rebuilt whole.
func (s *Store) rebuildRollups(ctx context.Context, tx *sql.Tx, from time.Time) error {
	exec := func(query string, args ...any) error {
		_, err := tx.ExecContext(ctx, s.q(query), args...)
		return err
	}
	bound := func(g Granularity) []any {
		if from.IsZero() {
			return nil
		}
		return []any{g.floor(from).Format(g.layout())}
	}
	since := func(col string) string {
		if from.IsZero() {
			return "1 = 1"
		}
		return col + " >= ?"
	}
	if s.dialect == "postgres" {
		// The backfill hashes every event: give it memory, and keep it out of
		// parallel workers, whose shared memory a default Docker /dev/shm
		// (64 MB) cannot hold.
		for _, stmt := range []string{
			`SET LOCAL work_mem = '256MB'`,
			`SET LOCAL max_parallel_workers_per_gather = 0`,
		} {
			if err := exec(stmt); err != nil {
				return err
			}
		}
	}
	for _, table := range []string{"usage_rollup", "usage_rollup_quantity"} {
		if from.IsZero() {
			if err := exec(`DELETE FROM ` + table); err != nil {
				return err
			}
			continue
		}
		args := append(append(bound(GranularityHour), bound(GranularityDay)...), bound(GranularityMonth)...)
		if err := exec(`DELETE FROM `+table+` WHERE (granularity = 'hour' AND bucket >= ?)
			OR (granularity = 'day' AND bucket >= ?) OR (granularity = 'month' AND bucket >= ?)`, args...); err != nil {
			return err
		}
	}
	if err := exec(`INSERT INTO usage_rollup (granularity, bucket, `+rollupDims+`, `+rollupMeasures+`)
		SELECT 'hour', r.* FROM (`+rawEventRollup(since("ts"))+`) r`,
		bound(GranularityHour)...); err != nil {
		return fmt.Errorf("hourly usage rollup: %w", err)
	}
	if err := exec(`INSERT INTO usage_rollup_quantity (granularity, bucket, `+rollupDims+`, unit, quantity)
		SELECT 'hour', r.* FROM (`+rawQuantityRollup(since("e.ts"))+`) r`,
		bound(GranularityHour)...); err != nil {
		return fmt.Errorf("hourly quantity rollup: %w", err)
	}
	for _, step := range [][2]Granularity{{GranularityHour, GranularityDay}, {GranularityDay, GranularityMonth}} {
		fine, coarse := step[0], step[1]
		prefix := `substr(bucket, 1, ` + strconv.Itoa(coarse.prefixLen()) + `)`
		where := `granularity = '` + string(fine) + `' AND ` + since("bucket")
		if err := exec(`INSERT INTO usage_rollup (granularity, bucket, `+rollupDims+`, `+rollupMeasures+`)
			SELECT '`+string(coarse)+`', `+prefix+`, `+rollupDims+`,
				SUM(requests), SUM(unpriced), SUM(cost), SUM(duration_ms), MAX(last_ts), `+
			bandColumns(func(i int) string { return "SUM(band_" + strconv.Itoa(i) + ")" })+`
			FROM usage_rollup WHERE `+where+`
			GROUP BY `+prefix+`, `+rollupDims, bound(coarse)...); err != nil {
			return fmt.Errorf("%s usage rollup: %w", coarse, err)
		}
		if err := exec(`INSERT INTO usage_rollup_quantity (granularity, bucket, `+rollupDims+`, unit, quantity)
			SELECT '`+string(coarse)+`', `+prefix+`, `+rollupDims+`, unit, SUM(quantity)
			FROM usage_rollup_quantity WHERE `+where+`
			GROUP BY `+prefix+`, `+rollupDims+`, unit`, bound(coarse)...); err != nil {
			return fmt.Errorf("%s quantity rollup: %w", coarse, err)
		}
	}
	return nil
}

// windowPiece is one part of a query window, read from one tier. A nil bound
// is open on that side.
type windowPiece struct {
	tier     Granularity
	from, to *time.Time
}

// splitWindow covers [since, until) with the coarsest tiers that fit, never
// coarser than coarsest: whole months in the middle, then whole days, whole
// hours, and raw events for a partial hour at either edge. Empty bounds are
// open.
func splitWindow(since, until string, coarsest Granularity) ([]windowPiece, error) {
	s, err := parseBound(since)
	if err != nil {
		return nil, err
	}
	e, err := parseBound(until)
	if err != nil {
		return nil, err
	}
	nonEmpty := func(s, e *time.Time) bool { return s == nil || e == nil || s.Before(*e) }
	var out []windowPiece
	for i := 0; ; i++ {
		tier := granularityOrder[i]
		if tier == coarsest {
			if nonEmpty(s, e) {
				out = append(out, windowPiece{tier, s, e})
			}
			return out, nil
		}
		next := granularityOrder[i+1]
		var s2, e2 *time.Time
		if s != nil {
			v := next.ceil(*s)
			s2 = &v
		}
		if e != nil {
			v := next.floor(*e)
			e2 = &v
		}
		if s2 != nil && e2 != nil && !s2.Before(*e2) {
			if nonEmpty(s, e) {
				out = append(out, windowPiece{tier, s, e})
			}
			return out, nil
		}
		if s != nil && s.Before(*s2) {
			out = append(out, windowPiece{tier, s, s2})
		}
		if e != nil && e2.Before(*e) {
			out = append(out, windowPiece{tier, e2, e})
		}
		s, e = s2, e2
	}
}

func parseBound(v string) (*time.Time, error) {
	if v == "" {
		return nil, nil
	}
	for _, layout := range []string{TimeFormat, time.RFC3339Nano} {
		if t, err := time.Parse(layout, v); err == nil {
			t = t.UTC()
			return &t, nil
		}
	}
	return nil, fmt.Errorf("invalid usage window bound %q", v)
}

// pieceSQL selects one piece in rollup shape. Raw pieces aggregate events by
// hour on the fly so they union with the stored tiers.
func (p windowPiece) pieceSQL(quantities bool) (string, []any) {
	var conds []string
	var args []any
	layout, col := TimeFormat, "bucket"
	if p.tier == granularityRaw && quantities {
		col = "e.ts"
	} else if p.tier == granularityRaw {
		col = "ts"
	} else {
		layout = p.tier.layout()
		conds = append(conds, "granularity = '"+string(p.tier)+"'")
	}
	if p.from != nil {
		conds = append(conds, col+" >= ?")
		args = append(args, p.from.Format(layout))
	}
	if p.to != nil {
		conds = append(conds, col+" < ?")
		args = append(args, p.to.Format(layout))
	}
	where := "1 = 1"
	if len(conds) > 0 {
		where = strings.Join(conds, " AND ")
	}
	switch {
	case p.tier == granularityRaw && quantities:
		return rawQuantityRollup(where), args
	case p.tier == granularityRaw:
		return rawEventRollup(where), args
	case quantities:
		return `SELECT bucket, ` + rollupDims + `, unit, quantity FROM usage_rollup_quantity WHERE ` + where, args
	default:
		return `SELECT bucket, ` + rollupDims + `, ` + rollupMeasures + ` FROM usage_rollup WHERE ` + where, args
	}
}

// usageSource is the FROM operand, aliased e, holding the window of f in
// rollup shape: event rows (bucket, rollupDims, rollupMeasures) or quantity
// rows (bucket, rollupDims, unit, quantity). The caller filters on the other
// fields of f; the window is consumed here.
func (s *Store) usageSource(f UsageFilter, coarsest Granularity, quantities bool) (string, []any, error) {
	if s.rawAggregates {
		coarsest = granularityRaw
	}
	pieces, err := splitWindow(f.Since, f.Until, coarsest)
	if err != nil {
		return "", nil, err
	}
	if len(pieces) == 0 {
		pieces = []windowPiece{{tier: granularityRaw, from: new(time.Time), to: new(time.Time)}}
	}
	parts := make([]string, len(pieces))
	var args []any
	for i, p := range pieces {
		sqlText, pieceArgs := p.pieceSQL(quantities)
		parts[i] = sqlText
		args = append(args, pieceArgs...)
	}
	return "(" + strings.Join(parts, "\nUNION ALL\n") + ") e", args, nil
}

// sumInt sums an integer expression as BIGINT: Postgres widens SUM(bigint)
// to numeric, which does not scan into int64.
func sumInt(expr string) string {
	return "CAST(SUM(" + expr + ") AS BIGINT)"
}
