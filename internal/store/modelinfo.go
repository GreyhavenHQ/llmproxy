package store

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ModelInfo is the declared client-facing metadata of a model. A nil pointer
// or nil list means "not declared", which is distinct from false or empty.
type ModelInfo struct {
	Limit        *ModelLimit        `json:"limit,omitempty"`
	Capabilities *ModelCapabilities `json:"capabilities,omitempty"`
	Family       string             `json:"family,omitempty"`
	ReleaseDate  string             `json:"release_date,omitempty"`
}

type ModelLimit struct {
	Context *int64 `json:"context,omitempty"`
	Input   *int64 `json:"input,omitempty"`
	Output  *int64 `json:"output,omitempty"`
}

type ModelCapabilities struct {
	Tools       *bool           `json:"tools,omitempty"`
	Temperature *bool           `json:"temperature,omitempty"`
	Reasoning   *ModelReasoning `json:"reasoning,omitempty"`
	Input       []string        `json:"input,omitzero"`
	Output      []string        `json:"output,omitzero"`
	Freeform    []string        `json:"freeform,omitzero"`
}

type ModelReasoning struct {
	Supported *bool            `json:"supported"`
	Toggle    *bool            `json:"toggle,omitempty"`
	Effort    []string         `json:"effort,omitzero"`
	Budget    *ReasoningBudget `json:"budget,omitempty"`
}

type ReasoningBudget struct {
	Min *int64 `json:"min,omitempty"`
	Max *int64 `json:"max,omitempty"`
}

var (
	ModelModalities    = []string{"text", "image", "audio", "video", "pdf"}
	ModelFreeformKinds = []string{"text", "regex", "lark"}

	effortRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,31}$`)
	releaseDateRe = regexp.MustCompile(`^\d{4}-\d{2}(-\d{2})?$`)
)

const (
	maxEffortLevels = 16
	maxFamilyLen    = 100
)

// ParseModelInfo strictly decodes and validates a model_info object. JSON null
// and an object declaring nothing both return nil.
func ParseModelInfo(raw []byte) (*ModelInfo, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var info *ModelInfo
	if err := dec.Decode(&info); err != nil {
		var typeErr *json.UnmarshalTypeError
		switch {
		case errors.As(err, &typeErr) && typeErr.Field != "":
			return nil, fmt.Errorf("%s has the wrong type", typeErr.Field)
		case errors.As(err, &typeErr):
			return nil, errors.New("model_info must be an object")
		case strings.HasPrefix(err.Error(), "json: unknown field "):
			return nil, errors.New(strings.TrimPrefix(err.Error(), "json: "))
		}
		return nil, errors.New("model_info is not valid JSON")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("model_info must be a single object")
	}
	if info == nil {
		return nil, nil
	}
	if c := info.Capabilities; c != nil {
		c.Input, c.Output, c.Freeform = cleanList(c.Input), cleanList(c.Output), cleanList(c.Freeform)
		if c.Reasoning != nil {
			c.Reasoning.Effort = cleanList(c.Reasoning.Effort)
		}
	}
	if err := info.Validate(); err != nil {
		return nil, err
	}
	return info.compact(), nil
}

// cleanList drops duplicates and turns an empty list into "not declared".
func cleanList(in []string) []string {
	var out []string
	for _, v := range in {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

func (m *ModelInfo) Validate() error {
	if m == nil {
		return nil
	}
	if l := m.Limit; l != nil {
		for name, v := range map[string]*int64{"context": l.Context, "input": l.Input, "output": l.Output} {
			if v != nil && *v <= 0 {
				return fmt.Errorf("limit.%s must be a positive integer", name)
			}
		}
		if l.Input != nil && l.Context != nil && *l.Input > *l.Context {
			return errors.New("limit.input must not exceed limit.context")
		}
	}
	if c := m.Capabilities; c != nil {
		for name, list := range map[string][]string{"input": c.Input, "output": c.Output} {
			if err := checkList("capabilities."+name, list, ModelModalities); err != nil {
				return err
			}
		}
		if err := checkList("capabilities.freeform", c.Freeform, ModelFreeformKinds); err != nil {
			return err
		}
		if err := c.Reasoning.validate(); err != nil {
			return err
		}
	}
	if len(m.Family) > maxFamilyLen {
		return fmt.Errorf("family must be at most %d characters", maxFamilyLen)
	}
	if m.ReleaseDate != "" {
		err := errors.New("release_date must be YYYY-MM or YYYY-MM-DD")
		if !releaseDateRe.MatchString(m.ReleaseDate) {
			return err
		}
		if _, perr := time.Parse("2006-01-02"[:len(m.ReleaseDate)], m.ReleaseDate); perr != nil {
			return err
		}
	}
	return nil
}

func checkList(field string, list, allowed []string) error {
	for _, v := range list {
		if !slices.Contains(allowed, v) {
			return fmt.Errorf("%s entries must be from %v", field, allowed)
		}
	}
	return nil
}

func (r *ModelReasoning) validate() error {
	const field = "capabilities.reasoning"
	if r == nil {
		return nil
	}
	if r.Supported == nil {
		return errors.New(field + ".supported is required")
	}
	if !*r.Supported {
		if r.Toggle != nil || r.Effort != nil || r.Budget != nil {
			return errors.New(field + ": toggle, effort and budget need supported: true")
		}
		return nil
	}
	if len(r.Effort) > maxEffortLevels {
		return fmt.Errorf("%s.effort takes at most %d entries", field, maxEffortLevels)
	}
	for _, e := range r.Effort {
		if !effortRe.MatchString(e) {
			return errors.New(field + ".effort entries must be identifiers of at most 32 characters")
		}
	}
	if b := r.Budget; b != nil {
		if b.Min != nil && *b.Min < 0 {
			return errors.New(field + ".budget.min must not be negative")
		}
		if b.Max != nil && *b.Max <= 0 {
			return errors.New(field + ".budget.max must be a positive integer")
		}
		if b.Min != nil && b.Max != nil && *b.Min > *b.Max {
			return errors.New(field + ".budget.min must not exceed budget.max")
		}
	}
	return nil
}

// compact drops sub-objects that declare nothing and returns nil when nothing
// is left.
func (m *ModelInfo) compact() *ModelInfo {
	if m == nil {
		return nil
	}
	if l := m.Limit; l != nil && l.Context == nil && l.Input == nil && l.Output == nil {
		m.Limit = nil
	}
	if c := m.Capabilities; c != nil {
		if r := c.Reasoning; r != nil {
			if b := r.Budget; b != nil && b.Min == nil && b.Max == nil {
				r.Budget = nil
			}
		}
		if c.Tools == nil && c.Temperature == nil && c.Reasoning == nil &&
			c.Input == nil && c.Output == nil && c.Freeform == nil {
			m.Capabilities = nil
		}
	}
	if m.Limit == nil && m.Capabilities == nil && m.Family == "" && m.ReleaseDate == "" {
		return nil
	}
	return m
}

// InputModalities returns the declared input modalities, nil when undeclared.
func (m *ModelInfo) InputModalities() []string {
	if m == nil || m.Capabilities == nil {
		return nil
	}
	return m.Capabilities.Input
}

func encodeModelInfo(m *ModelInfo) sql.NullString {
	if m == nil {
		return sql.NullString{}
	}
	raw, err := json.Marshal(m)
	if err != nil || string(raw) == "{}" {
		return sql.NullString{}
	}
	return sql.NullString{String: string(raw), Valid: true}
}

func decodeModelInfo(raw sql.NullString) *ModelInfo {
	if !raw.Valid || raw.String == "" {
		return nil
	}
	var m ModelInfo
	if err := json.Unmarshal([]byte(raw.String), &m); err != nil {
		return nil
	}
	return m.compact()
}

// MergeModelInfo returns what holds for every target of an alias: the lowest
// limits, the common capabilities, and nothing where any target is silent.
func MergeModelInfo(infos []*ModelInfo) *ModelInfo {
	if len(infos) == 0 {
		return nil
	}
	limits := make([]ModelLimit, len(infos))
	caps := make([]ModelCapabilities, len(infos))
	out := &ModelInfo{}
	for i, info := range infos {
		if info == nil {
			info = &ModelInfo{}
		}
		if info.Limit != nil {
			limits[i] = *info.Limit
		}
		if info.Capabilities != nil {
			caps[i] = *info.Capabilities
		}
		if i == 0 {
			out.Family, out.ReleaseDate = info.Family, info.ReleaseDate
		}
		if info.Family != out.Family {
			out.Family = ""
		}
		if info.ReleaseDate != out.ReleaseDate {
			out.ReleaseDate = ""
		}
	}
	out.Limit = &ModelLimit{
		Context: lowest(pluck(limits, func(l ModelLimit) *int64 { return l.Context })),
		Input:   lowest(pluck(limits, func(l ModelLimit) *int64 { return l.Input })),
		Output:  lowest(pluck(limits, func(l ModelLimit) *int64 { return l.Output })),
	}
	out.Capabilities = &ModelCapabilities{
		Tools:       allTrue(pluck(caps, func(c ModelCapabilities) *bool { return c.Tools })),
		Temperature: allTrue(pluck(caps, func(c ModelCapabilities) *bool { return c.Temperature })),
		Reasoning:   mergeReasoning(pluck(caps, func(c ModelCapabilities) *ModelReasoning { return c.Reasoning })),
		Input:       common(pluck(caps, func(c ModelCapabilities) []string { return c.Input })),
		Output:      common(pluck(caps, func(c ModelCapabilities) []string { return c.Output })),
		Freeform:    common(pluck(caps, func(c ModelCapabilities) []string { return c.Freeform })),
	}
	return out.compact()
}

func mergeReasoning(rs []*ModelReasoning) *ModelReasoning {
	yes, no := true, false
	declared := true
	for _, r := range rs {
		switch {
		case r == nil || r.Supported == nil:
			declared = false
		case !*r.Supported:
			return &ModelReasoning{Supported: &no}
		}
	}
	if !declared {
		return nil
	}
	budgets := pluck(rs, func(r *ModelReasoning) ReasoningBudget {
		if r.Budget == nil {
			return ReasoningBudget{}
		}
		return *r.Budget
	})
	out := &ModelReasoning{
		Supported: &yes,
		Toggle:    allTrue(pluck(rs, func(r *ModelReasoning) *bool { return r.Toggle })),
		Effort:    common(pluck(rs, func(r *ModelReasoning) []string { return r.Effort })),
		Budget: &ReasoningBudget{
			Min: highest(pluck(budgets, func(b ReasoningBudget) *int64 { return b.Min })),
			Max: lowest(pluck(budgets, func(b ReasoningBudget) *int64 { return b.Max })),
		},
	}
	if b := out.Budget; b.Min != nil && b.Max != nil && *b.Min > *b.Max {
		out.Budget = nil
	}
	return out
}

func pluck[T, V any](items []T, get func(T) V) []V {
	out := make([]V, len(items))
	for i, item := range items {
		out[i] = get(item)
	}
	return out
}

// extreme returns the lowest or highest value, nil when any is undeclared.
func extreme(vals []*int64, pick func(a, b int64) int64) *int64 {
	var out int64
	for i, v := range vals {
		if v == nil {
			return nil
		}
		if i == 0 {
			out = *v
		}
		out = pick(out, *v)
	}
	return &out
}

func lowest(vals []*int64) *int64  { return extreme(vals, func(a, b int64) int64 { return min(a, b) }) }
func highest(vals []*int64) *int64 { return extreme(vals, func(a, b int64) int64 { return max(a, b) }) }

// allTrue is false when any value is false, true when all are, else nil.
func allTrue(vals []*bool) *bool {
	out := true
	declared := true
	for _, v := range vals {
		switch {
		case v == nil:
			declared = false
		case !*v:
			out = false
			return &out
		}
	}
	if !declared {
		return nil
	}
	return &out
}

// common intersects the lists in the first one's order, nil when any is nil.
func common(lists [][]string) []string {
	out := []string{}
	for i, list := range lists {
		if list == nil {
			return nil
		}
		if i == 0 {
			out = append(out, list...)
			continue
		}
		out = slices.DeleteFunc(out, func(v string) bool { return !slices.Contains(list, v) })
	}
	return out
}
