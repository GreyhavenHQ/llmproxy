package store

import (
	"encoding/json"
	"strings"
	"testing"
)

const fullModelInfo = `{
	"limit": {"context": 200000, "input": 180000, "output": 16384},
	"capabilities": {
		"tools": true,
		"temperature": false,
		"reasoning": {"supported": true, "toggle": true, "effort": ["low", "medium", "high"], "budget": {"min": 1024, "max": 32000}},
		"input": ["text", "image", "pdf"],
		"output": ["text"],
		"freeform": ["text", "regex"]
	},
	"family": "qwen",
	"release_date": "2026-03-01"
}`

func mustParseInfo(t *testing.T, raw string) *ModelInfo {
	t.Helper()
	info, err := ParseModelInfo([]byte(raw))
	if err != nil {
		t.Fatalf("parse %s: %v", raw, err)
	}
	return info
}

func infoJSON(t *testing.T, info *ModelInfo) string {
	t.Helper()
	out, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestParseModelInfoRoundTrip(t *testing.T) {
	info := mustParseInfo(t, fullModelInfo)
	var want, got any
	if err := json.Unmarshal([]byte(fullModelInfo), &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(infoJSON(t, info)), &got); err != nil {
		t.Fatal(err)
	}
	if infoJSON(t, nil) != "null" {
		t.Fatalf("nil info = %s, want null", infoJSON(t, nil))
	}
	wantJSON, _ := json.Marshal(want)
	gotJSON, _ := json.Marshal(got)
	if string(wantJSON) != string(gotJSON) {
		t.Fatalf("round trip\n got %s\nwant %s", gotJSON, wantJSON)
	}
	stored := encodeModelInfo(info)
	if !stored.Valid {
		t.Fatal("declared info stored as NULL")
	}
	if back := decodeModelInfo(stored); infoJSON(t, back) != infoJSON(t, info) {
		t.Fatalf("stored round trip = %s", infoJSON(t, back))
	}
}

func TestParseModelInfoKeepsFalseAndOmitsUndeclared(t *testing.T) {
	info := mustParseInfo(t, `{"capabilities": {"tools": false, "reasoning": {"supported": false}}}`)
	if got := infoJSON(t, info); got != `{"capabilities":{"tools":false,"reasoning":{"supported":false}}}` {
		t.Fatalf("got %s", got)
	}
}

func TestParseModelInfoEmptyIsNil(t *testing.T) {
	for _, raw := range []string{`null`, `{}`, `{"limit": {}}`, `{"capabilities": {}, "limit": null}`,
		`{"capabilities": {"input": []}, "family": ""}`} {
		info, err := ParseModelInfo([]byte(raw))
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if info != nil {
			t.Fatalf("%s parsed to %s, want nil", raw, infoJSON(t, info))
		}
	}
	if encodeModelInfo(nil).Valid || encodeModelInfo(&ModelInfo{}).Valid {
		t.Fatal("empty info must be stored as NULL")
	}
}

func TestParseModelInfoDedupesLists(t *testing.T) {
	info := mustParseInfo(t, `{"capabilities": {"input": ["text", "image", "text"]}}`)
	if got := infoJSON(t, info); got != `{"capabilities":{"input":["text","image"]}}` {
		t.Fatalf("got %s", got)
	}
}

func TestParseModelInfoRejects(t *testing.T) {
	cases := map[string]string{
		"unknown top-level key":     `{"limits": {"context": 1}}`,
		"unknown nested key":        `{"limit": {"contxt": 1}}`,
		"unknown capability":        `{"capabilities": {"tool": true}}`,
		"not an object":             `[1]`,
		"trailing data":             `{} {}`,
		"zero limit":                `{"limit": {"context": 0}}`,
		"negative limit":            `{"limit": {"output": -1}}`,
		"fractional limit":          `{"limit": {"context": 1.5}}`,
		"string limit":              `{"limit": {"context": "200000"}}`,
		"input over context":        `{"limit": {"context": 100, "input": 101}}`,
		"unknown input modality":    `{"capabilities": {"input": ["text", "smell"]}}`,
		"unknown output modality":   `{"capabilities": {"output": ["hologram"]}}`,
		"unknown freeform":          `{"capabilities": {"freeform": ["json"]}}`,
		"toggle without support":    `{"capabilities": {"reasoning": {"supported": false, "toggle": true}}}`,
		"effort without support":    `{"capabilities": {"reasoning": {"supported": false, "effort": ["low"]}}}`,
		"budget without support":    `{"capabilities": {"reasoning": {"supported": false, "budget": {"min": 1}}}}`,
		"reasoning without support": `{"capabilities": {"reasoning": {"effort": ["low"]}}}`,
		"budget min over max":       `{"capabilities": {"reasoning": {"supported": true, "budget": {"min": 10, "max": 5}}}}`,
		"negative budget":           `{"capabilities": {"reasoning": {"supported": true, "budget": {"min": -1}}}}`,
		"effort not an identifier":  `{"capabilities": {"reasoning": {"supported": true, "effort": ["very high!"]}}}`,
		"effort too long":           `{"capabilities": {"reasoning": {"supported": true, "effort": ["` + strings.Repeat("a", 33) + `"]}}}`,
		"too many efforts":          `{"capabilities": {"reasoning": {"supported": true, "effort": ["a","b","c","d","e","f","g","h","i","j","k","l","m","n","o","p","q"]}}}`,
		"family too long":           `{"family": "` + strings.Repeat("f", 101) + `"}`,
		"release date format":       `{"release_date": "March 2026"}`,
		"release date not a date":   `{"release_date": "2026-13-01"}`,
	}
	for name, raw := range cases {
		if info, err := ParseModelInfo([]byte(raw)); err == nil {
			t.Errorf("%s: accepted %s as %s", name, raw, infoJSON(t, info))
		}
	}
}

func TestParseModelInfoAcceptsMonthReleaseDate(t *testing.T) {
	if info := mustParseInfo(t, `{"release_date": "2026-03"}`); info.ReleaseDate != "2026-03" {
		t.Fatalf("got %+v", info)
	}
}

func TestMergeModelInfo(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want string
	}{
		{"single target is unchanged", []string{fullModelInfo}, strings.Join(strings.Fields(fullModelInfo), "")},
		{"limits take the minimum",
			[]string{`{"limit": {"context": 200, "input": 150, "output": 50}}`, `{"limit": {"context": 100, "input": 90, "output": 80}}`},
			`{"limit":{"context":100,"input":90,"output":50}}`},
		{"a limit one target omits is undeclared",
			[]string{`{"limit": {"context": 200, "output": 50}}`, `{"limit": {"context": 100}}`},
			`{"limit":{"context":100}}`},
		{"a target declaring nothing undeclares everything",
			[]string{`{"limit": {"context": 10}, "capabilities": {"tools": true, "input": ["text"]}, "family": "x"}`, `null`}, `null`},
		{"a target declaring nothing keeps another target's false",
			[]string{fullModelInfo, `null`}, `{"capabilities":{"temperature":false}}`},
		{"booleans are true only when all are",
			[]string{`{"capabilities": {"tools": true, "temperature": true}}`, `{"capabilities": {"tools": true, "temperature": false}}`},
			`{"capabilities":{"tools":true,"temperature":false}}`},
		{"false wins over undeclared, true does not",
			[]string{`{"capabilities": {"tools": false, "temperature": true}}`, `{"capabilities": {"input": ["text"]}}`},
			`{"capabilities":{"tools":false}}`},
		{"lists intersect in the first target's order",
			[]string{`{"capabilities": {"input": ["text", "image", "pdf"], "output": ["text"]}}`, `{"capabilities": {"input": ["pdf", "text"]}}`},
			`{"capabilities":{"input":["text","pdf"]}}`},
		{"an empty intersection stays declared",
			[]string{`{"capabilities": {"freeform": ["text"]}}`, `{"capabilities": {"freeform": ["lark"]}}`},
			`{"capabilities":{"freeform":[]}}`},
		{"reasoning is unsupported when any target says so",
			[]string{`{"capabilities": {"reasoning": {"supported": true, "effort": ["low"]}}}`, `{"capabilities": {"reasoning": {"supported": false}}}`, `null`},
			`{"capabilities":{"reasoning":{"supported":false}}}`},
		{"reasoning is undeclared when a target omits it and none refuses",
			[]string{`{"capabilities": {"reasoning": {"supported": true}}, "family": "x"}`, `{"family": "x"}`},
			`{"family":"x"}`},
		{"reasoning detail merges",
			[]string{
				`{"capabilities": {"reasoning": {"supported": true, "toggle": true, "effort": ["low", "medium", "high"], "budget": {"min": 1024, "max": 32000}}}}`,
				`{"capabilities": {"reasoning": {"supported": true, "toggle": false, "effort": ["medium", "high", "max"], "budget": {"min": 2048, "max": 64000}}}}`},
			`{"capabilities":{"reasoning":{"supported":true,"toggle":false,"effort":["medium","high"],"budget":{"min":2048,"max":32000}}}}`},
		{"budgets that do not overlap are dropped",
			[]string{
				`{"capabilities": {"reasoning": {"supported": true, "budget": {"min": 1, "max": 10}}}}`,
				`{"capabilities": {"reasoning": {"supported": true, "budget": {"min": 20, "max": 30}}}}`},
			`{"capabilities":{"reasoning":{"supported":true}}}`},
		{"family and release date need agreement",
			[]string{`{"family": "qwen", "release_date": "2026-03"}`, `{"family": "qwen", "release_date": "2026-04"}`},
			`{"family":"qwen"}`},
	}
	for _, tc := range cases {
		infos := make([]*ModelInfo, len(tc.in))
		for i, raw := range tc.in {
			infos[i] = mustParseInfo(t, raw)
		}
		before := make([]string, len(infos))
		for i, info := range infos {
			before[i] = infoJSON(t, info)
		}
		if got := infoJSON(t, MergeModelInfo(infos)); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, tc.want)
		}
		for i, info := range infos {
			if infoJSON(t, info) != before[i] {
				t.Errorf("%s: merge changed input %d", tc.name, i)
			}
		}
	}
	if MergeModelInfo(nil) != nil {
		t.Fatal("merging nothing must be nil")
	}
}
