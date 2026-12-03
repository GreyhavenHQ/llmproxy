package store

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"math/rand"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// rollupStores returns an initialised SQLite store, plus a Postgres one in a
// throwaway schema when LLMPROXY_TEST_POSTGRES_URL is set.
func rollupStores(t *testing.T) map[string]*Store {
	t.Helper()
	ctx := context.Background()
	out := map[string]*Store{"sqlite": openTemp(t)}
	if url := os.Getenv("LLMPROXY_TEST_POSTGRES_URL"); url != "" {
		admin, err := sql.Open("pgx", url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = admin.Close() })
		schema := fmt.Sprintf("rollup_test_%d", time.Now().UnixNano())
		if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = admin.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE") })
		sep := "?"
		if strings.Contains(url, "?") {
			sep = "&"
		}
		st, err := Open(url + sep + "search_path=" + schema)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		out["postgres"] = st
	}
	for name, st := range out {
		if err := st.Init(ctx); err != nil {
			t.Fatalf("%s init: %v", name, err)
		}
	}
	return out
}

// seedUsage inserts n events with random dimensions between from and from+span,
// covering every outcome, null costs and status codes, failovers, the relay
// provider, a deleted provider and all four token units.
func seedUsage(t *testing.T, st *Store, rng *rand.Rand, n int, from time.Time, span time.Duration) {
	t.Helper()
	ctx := context.Background()
	var providerID string
	if err := st.db.QueryRowContext(ctx, `SELECT id FROM provider WHERE name = 'vllm'`).Scan(&providerID); err != nil {
		p := &Provider{Name: "vllm", WireFormat: "openai", BaseURL: "http://x", VerifyTLS: true,
			TimeoutConnect: 5, TimeoutRead: 60, Enabled: true}
		if err := st.CreateProvider(ctx, p, nil, nil); err != nil {
			t.Fatal(err)
		}
		providerID = p.ID
	}
	pick := func(values ...string) string { return values[rng.Intn(len(values))] }
	for i := 0; i < n; i++ {
		ts := from.Add(time.Duration(rng.Int63n(int64(span)))).UTC()
		outcome := pick("ok", "ok", "ok", "upstream_error", "unreachable", "cancelled")
		ev := &UsageEvent{
			TS:          ts.Format(TimeFormat),
			PrincipalID: pick("alice", "bob", "svc"),
			APIKeyID:    pick("key-1", "key-2", "relay-1"),
			ProviderID:  pick(providerID, providerID, anthropicProviderID, "gone"),
			Alias:       pick("m-large", "m-small", ""),
			Endpoint:    pick("chat", "chat", "embeddings"),
			Client:      pick("claude-cli/1.0", "claude-cli/2.1", "curl/8", ""),
			Tags:        pick("", "app:alpha", "app:beta,context:x", "context:y"),
			Outcome:     outcome,
			Cancelled:   outcome == "cancelled",
			Streamed:    rng.Intn(2) == 0,
			DurationMs:  int64(rng.Intn(150000)),
			FailedOver:  rng.Intn(10) == 0,
		}
		if outcome == "upstream_error" {
			ev.ErrorKind = pick("rate_limit", "server_error")
		}
		if rng.Intn(4) > 0 {
			ev.StatusCode = sql.NullInt64{Int64: int64([]int{200, 429, 502}[rng.Intn(3)]), Valid: true}
		}
		if rng.Intn(3) > 0 {
			ev.Cost = sql.NullFloat64{Float64: rng.Float64() / 7, Valid: true}
		} else {
			ev.Unpriced = true
		}
		var qs []UsageQuantity
		for _, unit := range []string{"input_tokens", "output_tokens", "cached_input_tokens", "cache_creation_tokens"} {
			if rng.Intn(3) > 0 {
				qs = append(qs, UsageQuantity{Unit: unit, Quantity: float64(rng.Intn(50000)), Measurement: "upstream_reported"})
			}
		}
		if err := st.InsertUsageEvent(ctx, ev, qs); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSplitWindow(t *testing.T) {
	type piece struct{ tier, from, to string }
	cases := []struct {
		since, until string
		coarsest     Granularity
		want         []piece
	}{
		{"", "", GranularityMonth, []piece{{"month", "", ""}}},
		{"2026-01-01T00:00:00.000000Z", "2026-03-01T00:00:00.000000Z", GranularityMonth,
			[]piece{{"month", "2026-01-01T00", "2026-03-01T00"}}},
		{"2026-01-14T10:17:23.512000Z", "2026-03-02T16:40:05.000000Z", GranularityMonth, []piece{
			{"raw", "2026-01-14T10", "2026-01-14T11"}, {"raw", "2026-03-02T16", "2026-03-02T16"},
			{"hour", "2026-01-14T11", "2026-01-15T00"}, {"hour", "2026-03-02T00", "2026-03-02T16"},
			{"day", "2026-01-15T00", "2026-02-01T00"}, {"day", "2026-03-01T00", "2026-03-02T00"},
			{"month", "2026-02-01T00", "2026-03-01T00"}}},
		{"2026-01-03T05:00:00.000000Z", "2026-02-17T05:00:00.000000Z", GranularityDay, []piece{
			{"hour", "2026-01-03T05", "2026-01-04T00"}, {"hour", "2026-02-17T00", "2026-02-17T05"},
			{"day", "2026-01-04T00", "2026-02-17T00"}}},
		{"2026-01-03T05:10:00.000000Z", "2026-01-03T05:20:00.000000Z", GranularityMonth,
			[]piece{{"raw", "2026-01-03T05", "2026-01-03T05"}}},
		{"2026-01-03T05:00:00.000000Z", "", GranularityHour,
			[]piece{{"hour", "2026-01-03T05", ""}}},
		{"", "2026-01-03T05:30:00.000000Z", GranularityMonth,
			[]piece{{"raw", "2026-01-03T05", "2026-01-03T05"}, {"hour", "2026-01-03T00", "2026-01-03T05"},
				{"day", "2026-01-01T00", "2026-01-03T00"}, {"month", "", "2026-01-01T00"}}},
		{"2026-02-01T00:00:00.000000Z", "2026-01-01T00:00:00.000000Z", GranularityMonth, nil},
	}
	hour := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return t.Format("2006-01-02T15")
	}
	for _, c := range cases {
		pieces, err := splitWindow(c.since, c.until, c.coarsest)
		if err != nil {
			t.Fatal(err)
		}
		var got []piece
		for _, p := range pieces {
			got = append(got, piece{string(p.tier), hour(p.from), hour(p.to)})
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("splitWindow(%q, %q, %s)\n got %v\nwant %v", c.since, c.until, c.coarsest, got, c.want)
		}
	}
}

// aggregates runs every rollup-backed query for one filter, in a stable order.
func aggregates(t *testing.T, st *Store, f UsageFilter) map[string]any {
	t.Helper()
	ctx := context.Background()
	out := map[string]any{}
	must := func(name string, v any, err error) {
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out[name] = v
	}
	summary, err := st.UsageSummary(ctx, f.PrincipalID, f.Since, f.Until)
	sort.Slice(summary, func(i, j int) bool {
		return fmt.Sprint(summary[i].PrincipalID, summary[i].Alias, summary[i].Endpoint) <
			fmt.Sprint(summary[j].PrincipalID, summary[j].Alias, summary[j].Endpoint)
	})
	must("summary", summary, err)
	breakdown, err := st.UsageBreakdown(ctx, f)
	sort.Slice(breakdown, func(i, j int) bool {
		a, b := breakdown[i], breakdown[j]
		return fmt.Sprint(a.PrincipalID, a.Provider, a.Alias, a.Endpoint, a.Client, a.Tags) <
			fmt.Sprint(b.PrincipalID, b.Provider, b.Alias, b.Endpoint, b.Client, b.Tags)
	})
	must("breakdown", breakdown, err)
	for _, g := range rollupGranularities {
		series, err := st.UsageSeries(ctx, f, g)
		must("series/"+string(g), series, err)
		errSeries, err := st.ErrorSeries(ctx, f, g)
		must("errors/"+string(g), errSeries, err)
		perf, err := st.Performance(ctx, f, g)
		if err == nil {
			sortPerformance(perf)
		}
		must("performance/"+string(g), perf, err)
	}
	errs, err := st.ErrorBreakdown(ctx, f)
	sort.Slice(errs, func(i, j int) bool {
		a, b := errs[i], errs[j]
		return fmt.Sprint(a.Provider, a.Alias, a.Endpoint, a.Client, a.Tags, a.Outcome, a.ErrorKind, a.StatusCode) <
			fmt.Sprint(b.Provider, b.Alias, b.Endpoint, b.Client, b.Tags, b.Outcome, b.ErrorKind, b.StatusCode)
	})
	must("error breakdown", errs, err)
	count, err := st.CountRequests(ctx, f)
	must("count", count, err)
	pages := [][2]int64{{50, 0}, {7, 1}, {7, count / 2}, {7, count - 1}, {7, count}, {1, count + 3}}
	for _, p := range pages {
		if p[1] < 0 {
			continue
		}
		page, err := st.ListRequests(ctx, f, int(p[0]), int(p[1]))
		must(fmt.Sprintf("requests/%d/%d", p[0], p[1]), page, err)
	}
	if f.dimensions().isZero() {
		facets, err := st.RequestFacets(ctx, f.Since, f.Until)
		must("facets", facets, err)
	}
	return out
}

func sortPerformance(p *Performance) {
	sort.Slice(p.Buckets, func(i, j int) bool { return p.Buckets[i].Bucket < p.Buckets[j].Bucket })
	sort.Slice(p.Models, func(i, j int) bool {
		return p.Models[i].Provider+"|"+p.Models[i].Alias < p.Models[j].Provider+"|"+p.Models[j].Alias
	})
	for _, bins := range [][]LatencyBin{p.BucketLatency, p.ModelLatency} {
		sort.Slice(bins, func(i, j int) bool {
			return fmt.Sprint(bins[i].Key, bins[i].Alias, bins[i].Metric, bins[i].Bin) <
				fmt.Sprint(bins[j].Key, bins[j].Alias, bins[j].Metric, bins[j].Bin)
		})
	}
}

func (f UsageFilter) isZero() bool { return reflect.DeepEqual(f, UsageFilter{}) }

// approxEqual is reflect.DeepEqual with a relative tolerance on floats: the
// rollups sum costs in a different order than a scan of raw events.
func approxEqual(a, b reflect.Value) bool {
	if a.Kind() != b.Kind() {
		return false
	}
	switch a.Kind() {
	case reflect.Float32, reflect.Float64:
		x, y := a.Float(), b.Float()
		return math.Abs(x-y) <= 1e-9*math.Max(1, math.Abs(x))
	case reflect.Struct:
		for i := 0; i < a.NumField(); i++ {
			if !approxEqual(a.Field(i), b.Field(i)) {
				return false
			}
		}
		return true
	case reflect.Slice, reflect.Array:
		if a.Len() != b.Len() {
			return false
		}
		for i := 0; i < a.Len(); i++ {
			if !approxEqual(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	case reflect.Map:
		if a.Len() != b.Len() {
			return false
		}
		for _, k := range a.MapKeys() {
			bv := b.MapIndex(k)
			if !bv.IsValid() || !approxEqual(a.MapIndex(k), bv) {
				return false
			}
		}
		return true
	case reflect.Interface, reflect.Pointer:
		if a.IsNil() || b.IsNil() {
			return a.IsNil() == b.IsNil()
		}
		return approxEqual(a.Elem(), b.Elem())
	default:
		return reflect.DeepEqual(a.Interface(), b.Interface())
	}
}

// assertRollupsMatchRaw checks every aggregate against the same query
// computed from raw events: over all time and a window spanning every tier,
// and when thorough, over windows exercising each edge and under every filter.
func assertRollupsMatchRaw(t *testing.T, st *Store, thorough bool) {
	t.Helper()
	defer func(old int) { seekOffsetThreshold = old }(seekOffsetThreshold)
	seekOffsetThreshold = 0
	windows := [][2]string{
		{"", ""},
		{"2026-01-01T00:00:00.000000Z", "2026-04-01T00:00:00.000000Z"},
		{"2026-01-14T10:17:23.512000Z", "2026-03-02T16:40:05.000000Z"},
		{"2026-01-03T05:00:00.000000Z", "2026-02-17T05:00:00.000000Z"},
		{"2026-02-10T08:00:00.000000Z", "2026-02-10T20:00:00.000000Z"},
		{"2026-02-10T08:12:00.000000Z", "2026-02-10T08:47:00.000000Z"},
		{"2026-02-20T13:30:00.000000Z", ""},
		{"", "2026-02-02T02:02:02.000000Z"},
		{"2026-03-01T00:00:00.000000Z", "2026-02-01T00:00:00.000000Z"},
	}
	filters := []UsageFilter{
		{},
		{PrincipalID: "alice"},
		{Provider: "vllm"},
		{Provider: "(deleted)"},
		{Model: "m-large"},
		{Endpoint: "embeddings"},
		{Client: "claude-cli"},
		{Tags: []string{"app:beta"}},
		{AppTagged: true},
		{Outcome: "failed"},
		{Outcome: "cancelled"},
		{APIKeyID: "key-2"},
	}
	// Every window unfiltered, and every filter over the window that spans
	// all four tiers.
	cases := []UsageFilter{{}, {Since: windows[2][0], Until: windows[2][1]}}
	if thorough {
		cases = nil
		for _, w := range windows {
			cases = append(cases, UsageFilter{Since: w[0], Until: w[1]})
		}
	}
	for _, f := range filters[1:] {
		if !thorough {
			break
		}
		f.Since, f.Until = windows[2][0], windows[2][1]
		cases = append(cases, f)
	}
	for _, f := range cases {
		st.rawAggregates = false
		rolled := aggregates(t, st, f)
		st.rawAggregates = true
		raw := aggregates(t, st, f)
		st.rawAggregates = false
		for name, want := range raw {
			if !approxEqual(reflect.ValueOf(rolled[name]), reflect.ValueOf(want)) {
				t.Errorf("%s differs for window [%q, %q] filter %+v\nrollup: %+v\n   raw: %+v",
					name, f.Since, f.Until, f.dimensions(), rolled[name], want)
			}
		}
	}
}

func TestRollupsMatchRawAggregates(t *testing.T) {
	for name, st := range rollupStores(t) {
		t.Run(name, func(t *testing.T) {
			seedUsage(t, st, rand.New(rand.NewSource(1)), 150,
				time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 100*24*time.Hour)
			var n int
			if err := st.db.QueryRow(`SELECT count(*) FROM usage_rollup`).Scan(&n); err != nil || n == 0 {
				t.Fatalf("rollup rows = %d, %v: the triggers wrote nothing", n, err)
			}
			assertRollupsMatchRaw(t, st, true)
		})
	}
}

// The upgrade path on a live deployment: 014 backfills while an older
// replica, which knows nothing of the rollups, keeps writing; 015 must catch
// those writes up before its triggers take over.
func TestRollupMigrationCatchesUpConcurrentWrites(t *testing.T) {
	ctx := context.Background()
	for name, st := range rollupStores(t) {
		t.Run(name, func(t *testing.T) {
			rng := rand.New(rand.NewSource(2))
			start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

			// Back to a pre-rollup database holding history.
			drop := []string{`DROP TRIGGER IF EXISTS usage_rollup_event`, `DROP TRIGGER IF EXISTS usage_rollup_quantity`}
			if st.dialect == "postgres" {
				drop = []string{`DROP TRIGGER IF EXISTS usage_rollup_event ON usage_event`,
					`DROP TRIGGER IF EXISTS usage_rollup_quantity ON usage_quantity`}
			}
			for _, stmt := range append(drop,
				`DELETE FROM usage_rollup`, `DELETE FROM usage_rollup_quantity`,
				`DELETE FROM schema_migration WHERE version IN ('014_usage_rollup_backfill', '015_usage_rollup_triggers')`) {
				if _, err := st.db.ExecContext(ctx, stmt); err != nil {
					t.Fatal(err)
				}
			}
			seedUsage(t, st, rng, 120, start, 60*24*time.Hour)

			// The new replica runs 014 alone.
			var backfill migration
			for _, m := range migrations {
				if m.version == "014_usage_rollup_backfill" {
					backfill = m
				}
			}
			tx, err := st.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := backfill.apply(ctx, tx, st); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.ExecContext(ctx, st.q(`INSERT INTO schema_migration (version, applied_at) VALUES (?, ?)`),
				backfill.version, Now()); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}

			// The old replica keeps recording, a little behind the newest
			// backfilled event and after it.
			var last string
			if err := st.db.QueryRow(`SELECT MAX(ts) FROM usage_event`).Scan(&last); err != nil {
				t.Fatal(err)
			}
			at, _ := parseBound(last)
			seedUsage(t, st, rng, 60, at.Add(-10*time.Second), 3*time.Hour)

			if err := st.Init(ctx); err != nil {
				t.Fatal(err)
			}
			// Triggers are live again; later writes land too.
			seedUsage(t, st, rng, 40, at.Add(time.Hour), 48*time.Hour)
			assertRollupsMatchRaw(t, st, false)
		})
	}
}

// Several events land in one rollup row, out of time order: unpriced must
// stay null rather than sum to zero, and last_ts must keep the newest event.
func TestRollupUpsertKeepsNullCostAndNewestTimestamp(t *testing.T) {
	ctx := context.Background()
	for name, st := range rollupStores(t) {
		t.Run(name, func(t *testing.T) {
			event := func(alias, ts string, cost sql.NullFloat64, durationMs int64) {
				ev := &UsageEvent{TS: ts, PrincipalID: "alice", APIKeyID: "key-1", ProviderID: "gone",
					Alias: alias, Endpoint: "chat", Outcome: "ok", Cost: cost, Unpriced: !cost.Valid,
					DurationMs: durationMs, StatusCode: sql.NullInt64{Int64: 200, Valid: true}}
				if err := st.InsertUsageEvent(ctx, ev, []UsageQuantity{{Unit: "output_tokens", Quantity: 10}}); err != nil {
					t.Fatal(err)
				}
			}
			event("unpriced", "2026-05-01T10:20:00.000000Z", sql.NullFloat64{}, 500)
			event("unpriced", "2026-05-01T10:05:00.000000Z", sql.NullFloat64{}, 70000)
			event("mixed", "2026-05-01T10:30:00.000000Z", sql.NullFloat64{Float64: 0.5, Valid: true}, 2000)
			event("mixed", "2026-05-01T10:10:00.000000Z", sql.NullFloat64{}, 2000)

			breakdown, err := st.UsageBreakdown(ctx, UsageFilter{})
			if err != nil {
				t.Fatal(err)
			}
			costs := map[string]sql.NullFloat64{}
			for _, r := range breakdown {
				costs[r.Alias] = r.Cost
				if r.Requests != 2 || r.Units["output_tokens"] != 20 {
					t.Errorf("%s: requests %d, output tokens %v; want 2 and 20", r.Alias, r.Requests, r.Units["output_tokens"])
				}
			}
			if costs["unpriced"].Valid {
				t.Errorf("unpriced cost = %v, want null", costs["unpriced"].Float64)
			}
			if !costs["mixed"].Valid || costs["mixed"].Float64 != 0.5 {
				t.Errorf("mixed cost = %+v, want 0.5", costs["mixed"])
			}
			errs, err := st.ErrorBreakdown(ctx, UsageFilter{})
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range errs {
				if r.Alias == "unpriced" && (r.LastSeen != "2026-05-01T10:20:00.000000Z" || r.AvgMs != 35250 ||
					r.Bands != [DurationBands]int64{1, 0, 0, 0, 0, 1, 0}) {
					t.Errorf("unpriced errors row = %+v", r)
				}
			}
			assertRollupsMatchRaw(t, st, false)
		})
	}
}

// A request that ends just after a boundary is credited back to the bucket
// it started in, at every granularity that boundary closes.
func TestRollupBusyBeforeCrossesBoundaries(t *testing.T) {
	ctx := context.Background()
	for name, st := range rollupStores(t) {
		t.Run(name, func(t *testing.T) {
			for _, ts := range []string{
				"2026-01-15T10:00:30.000000Z", // crosses an hour
				"2026-01-16T00:00:30.000000Z", // crosses an hour and a day
				"2026-02-01T00:00:30.000000Z", // crosses an hour, a day and a month
				"2026-01-15T12:30:00.000000Z", // crosses nothing
			} {
				ev := &UsageEvent{TS: ts, PrincipalID: "alice", APIKeyID: "key-1", ProviderID: "gone",
					Alias: "m", Endpoint: "chat", Outcome: "ok", DurationMs: 60000}
				if err := st.InsertUsageEvent(ctx, ev, nil); err != nil {
					t.Fatal(err)
				}
			}
			want := map[Granularity]map[string]int64{
				GranularityHour:  {"2026-01-15T10": 30000, "2026-01-15T12": 0, "2026-01-16T00": 30000, "2026-02-01T00": 30000},
				GranularityDay:   {"2026-01-15": 0, "2026-01-16": 30000, "2026-02-01": 30000},
				GranularityMonth: {"2026-01": 0, "2026-02": 30000},
			}
			for g, buckets := range want {
				perf, err := st.Performance(ctx, UsageFilter{}, g)
				if err != nil {
					t.Fatal(err)
				}
				got := map[string]int64{}
				for _, b := range perf.Buckets {
					got[b.Bucket] = b.BusyBeforeMs
				}
				if !reflect.DeepEqual(got, buckets) {
					t.Errorf("%s busy before = %v, want %v", g, got, buckets)
				}
			}
			assertRollupsMatchRaw(t, st, false)
		})
	}
}
