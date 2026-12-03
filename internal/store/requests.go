package store

import (
	"context"
	"sort"
	"strings"
	"time"
)

// The request log pages through raw events newest first. A deep page, or a
// selective filter over a long window, would make the database walk every
// newer event to find the page. The rollups count the matching events per
// bucket, so they locate the hours holding the page exactly, and the raw
// query then reads only those hours.

// seekOffsetThreshold is the offset from which an unfiltered page is located
// through the rollups. Below it the timestamp index reaches the page directly.
var seekOffsetThreshold = 10000

// seekSegment is a stretch of the window and the number of matching events
// in it, as counted by one tier.
type seekSegment struct {
	tier     Granularity
	from, to time.Time
	count    int64
}

// hasDimensions reports whether f narrows by anything but its window.
func (f UsageFilter) hasDimensions() bool {
	return f.PrincipalID != "" || f.APIKeyID != "" || f.Provider != "" || f.Model != "" || f.Endpoint != "" ||
		f.Client != "" || len(f.Tags) > 0 || f.AppTagged || f.Outcome != ""
}

// seekRequests narrows the window of f to the time ranges holding rows
// [offset, offset+limit) of the log, newest first, and returns the offset to
// use within them. No ranges means the page is past the end.
func (s *Store) seekRequests(ctx context.Context, f UsageFilter, limit, offset int) ([]seekSegment, int, error) {
	pieces, err := splitWindow(f.Since, f.Until, GranularityMonth)
	if err != nil {
		return nil, 0, err
	}
	var segs []seekSegment
	for _, p := range pieces {
		found, err := s.countSegments(ctx, f, p.tier, []windowPiece{p})
		if err != nil {
			return nil, 0, err
		}
		segs = append(segs, found...)
	}
	for {
		sort.Slice(segs, func(i, j int) bool { return segs[i].from.After(segs[j].from) })
		first, last, skipped := pageSegments(segs, int64(limit), int64(offset))
		if first < 0 {
			return nil, 0, nil
		}
		// Refine the coarsest segments the page touches until every one is an
		// hour or a raw edge, so the raw query reads no more than it needs.
		page := segs[first : last+1]
		tier := granularityRaw
		for _, seg := range page {
			if seg.tier == GranularityMonth || (seg.tier == GranularityDay && tier != GranularityMonth) {
				tier = seg.tier
			}
		}
		var coarse []windowPiece
		for _, seg := range page {
			if seg.tier == tier {
				from, to := seg.from, seg.to
				coarse = append(coarse, windowPiece{tier: tier, from: &from, to: &to})
			}
		}
		if tier == granularityRaw {
			return mergeSegments(page), offset - int(skipped), nil
		}
		finer := GranularityDay
		if tier == GranularityDay {
			finer = GranularityHour
		}
		refined, err := s.countSegments(ctx, f, finer, coarse)
		if err != nil {
			return nil, 0, err
		}
		replaced := make(map[time.Time]bool, len(coarse))
		for _, c := range coarse {
			replaced[*c.from] = true
		}
		kept := segs[:0]
		for _, seg := range segs {
			if seg.tier != tier || !replaced[seg.from] {
				kept = append(kept, seg)
			}
		}
		segs = append(kept, refined...)
	}
}

// pageSegments finds the segments, sorted newest first, holding rows
// [offset, offset+limit), and how many rows the segments before them hold.
// first is -1 when the page is past the end.
func pageSegments(segs []seekSegment, limit, offset int64) (first, last int, skipped int64) {
	first, last = -1, -1
	var seen int64
	for i, seg := range segs {
		if seen+seg.count > offset && seen < offset+limit {
			if first < 0 {
				first, skipped = i, seen
			}
			last = i
		}
		seen += seg.count
	}
	return first, last, skipped
}

// mergeSegments joins touching segments, sorted newest first, into ranges.
func mergeSegments(segs []seekSegment) []seekSegment {
	var out []seekSegment
	for _, seg := range segs {
		if n := len(out); n > 0 && out[n-1].from.Equal(seg.to) {
			out[n-1].from = seg.from
			continue
		}
		out = append(out, seg)
	}
	return out
}

// countSegments counts the events matching f's dimensions in each bucket of
// tier within the given pieces, or in each piece itself for raw. Empty
// buckets are left out.
func (s *Store) countSegments(ctx context.Context, f UsageFilter, tier Granularity, pieces []windowPiece) ([]seekSegment, error) {
	where, args := usageWhere(f.dimensions())
	if tier == granularityRaw {
		var out []seekSegment
		for _, p := range pieces {
			var n int64
			if err := s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM usage_event e`+providerJoin+where+
				` AND e.ts >= ? AND e.ts < ?`), append(append([]any{}, args...),
				p.from.Format(TimeFormat), p.to.Format(TimeFormat))...).Scan(&n); err != nil {
				return nil, err
			}
			if n > 0 {
				out = append(out, seekSegment{tier: tier, from: *p.from, to: *p.to, count: n})
			}
		}
		return out, nil
	}
	var ranges []string
	args = append(args, string(tier))
	for _, p := range pieces {
		conds := []string{"1 = 1"}
		if p.from != nil {
			conds = append(conds, "e.bucket >= ?")
			args = append(args, p.from.Format(tier.layout()))
		}
		if p.to != nil {
			conds = append(conds, "e.bucket < ?")
			args = append(args, p.to.Format(tier.layout()))
		}
		ranges = append(ranges, "("+strings.Join(conds, " AND ")+")")
	}
	var out []seekSegment
	err := s.scanRows(ctx, `SELECT e.bucket, `+sumInt("e.requests")+` FROM usage_rollup e`+providerJoin+where+`
		AND e.granularity = ? AND (`+strings.Join(ranges, " OR ")+`) GROUP BY e.bucket`, args,
		func(scan func(...any) error) error {
			var bucket string
			var n int64
			if err := scan(&bucket, &n); err != nil {
				return err
			}
			from, err := time.Parse(tier.layout(), bucket)
			if err != nil {
				return err
			}
			out = append(out, seekSegment{tier: tier, from: from, to: tier.ceil(from.Add(time.Nanosecond)), count: n})
			return nil
		})
	return out, err
}
