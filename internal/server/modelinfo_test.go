package server_test

import (
	"encoding/json"
	"slices"
	"testing"
)

type obj = map[string]any

func compactJSON(t *testing.T, v any) string {
	t.Helper()
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func patchModel(t *testing.T, e *env, alias string, body obj) (int, obj, string) {
	t.Helper()
	resp, raw := e.request(t, "PATCH", "/admin/v1/models/"+alias, e.adminKey, body)
	if resp.StatusCode != 200 {
		return resp.StatusCode, nil, errorCode(t, raw)
	}
	return 200, decode(t, raw), ""
}

func mustPatchModel(t *testing.T, e *env, alias string, body obj) obj {
	t.Helper()
	status, view, code := patchModel(t, e, alias, body)
	if status != 200 {
		t.Fatalf("patch %s with %s: %d %s", alias, compactJSON(t, body), status, code)
	}
	return view
}

func hasCap(view obj, name string) bool {
	return slices.Contains(view["capabilities"].([]any), any(name))
}

func TestModelInfoCreateAndPatch(t *testing.T) {
	e := newEnv(t)
	info := obj{
		"limit": obj{"context": 200000, "input": 180000, "output": 16384},
		"capabilities": obj{
			"tools": true, "temperature": false,
			"reasoning": obj{"supported": true, "toggle": true, "effort": []any{"low", "high"},
				"budget": obj{"min": 1024, "max": 32000}},
			"input": []any{"text", "pdf"}, "output": []any{"text"}, "freeform": []any{"text"},
		},
		"family": "qwen", "release_date": "2026-03-01",
	}
	resp, raw := e.request(t, "POST", "/admin/v1/models", e.adminKey, obj{
		"alias": "coder", "provider": "fake", "upstream_name": "m-alpha", "model_info": info,
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create: %d %s", resp.StatusCode, raw)
	}
	if got := compactJSON(t, decode(t, raw)["model_info"]); got != compactJSON(t, info) {
		t.Fatalf("create echoed %s\nwant %s", got, compactJSON(t, info))
	}

	listed := false
	for _, m := range decode(t, mustList(t, e, "/admin/v1/models", e.adminKey))["models"].([]any) {
		view := m.(obj)
		switch view["alias"] {
		case "coder":
			listed = compactJSON(t, view["model_info"]) == compactJSON(t, info)
		case "alpha":
			if v, ok := view["model_info"]; !ok || v != nil {
				t.Fatalf("undeclared model_info = %v (present %v), want null", v, ok)
			}
		}
	}
	if !listed {
		t.Fatal("admin list did not return the declared model_info")
	}

	view := mustPatchModel(t, e, "coder", obj{"hidden": true})
	if got := compactJSON(t, view["model_info"]); got != compactJSON(t, info) {
		t.Fatalf("a patch without model_info changed it: %s", got)
	}
	view = mustPatchModel(t, e, "coder", obj{"model_info": obj{"limit": obj{"context": 64000}}})
	if got := compactJSON(t, view["model_info"]); got != `{"limit":{"context":64000}}` {
		t.Fatalf("patch must replace the whole object, got %s", got)
	}
	view = mustPatchModel(t, e, "coder", obj{"model_info": nil})
	if view["model_info"] != nil {
		t.Fatalf("null did not clear model_info: %v", view["model_info"])
	}
	mustPatchModel(t, e, "coder", obj{"model_info": obj{"family": "qwen"}})
	if view = mustPatchModel(t, e, "coder", obj{"model_info": obj{}}); view["model_info"] != nil {
		t.Fatalf("{} did not clear model_info: %v", view["model_info"])
	}
}

func TestModelInfoValidation(t *testing.T) {
	e := newEnv(t)
	for name, info := range map[string]any{
		"unknown key":        obj{"limits": obj{"context": 1}},
		"input over context": obj{"limit": obj{"context": 10, "input": 11}},
		"bad modality":       obj{"capabilities": obj{"input": []any{"smell"}}},
		"not an object":      "big",
	} {
		if status, _, code := patchModel(t, e, "alpha", obj{"model_info": info}); status != 400 || code != "invalid_model_info" {
			t.Errorf("patch %s: %d %s", name, status, code)
		}
		resp, raw := e.request(t, "POST", "/admin/v1/models", e.adminKey, obj{
			"alias": "new", "provider": "fake", "upstream_name": "m-alpha", "model_info": info,
		})
		if resp.StatusCode != 400 || errorCode(t, raw) != "invalid_model_info" {
			t.Errorf("create %s: %d %s", name, resp.StatusCode, raw)
		}
	}
}

func TestModelInfoOnAliases(t *testing.T) {
	e := newEnv(t)
	alpha := obj{"limit": obj{"context": 200000}, "capabilities": obj{"tools": true}}
	mustPatchModel(t, e, "alpha", obj{"model_info": alpha})

	resp, raw := e.request(t, "POST", "/admin/v1/models", e.adminKey, obj{
		"alias": "rejected", "target": "alpha", "model_info": obj{"family": "x"},
	})
	if resp.StatusCode != 400 || errorCode(t, raw) != "invalid_target" {
		t.Fatalf("create alias with model_info: %d %s", resp.StatusCode, raw)
	}
	resp, raw = e.request(t, "POST", "/admin/v1/models", e.adminKey, obj{"alias": "one", "target": "alpha"})
	if resp.StatusCode != 201 {
		t.Fatalf("create alias: %d %s", resp.StatusCode, raw)
	}
	if got := compactJSON(t, decode(t, raw)["model_info"]); got != compactJSON(t, alpha) {
		t.Fatalf("alias model_info = %s, want the target's", got)
	}
	if status, _, code := patchModel(t, e, "one", obj{"model_info": obj{"family": "x"}}); status != 400 || code != "invalid_target" {
		t.Fatalf("patch alias with model_info: %d %s", status, code)
	}
	if status, _, code := patchModel(t, e, "one", obj{"model_info": nil}); status != 400 || code != "invalid_target" {
		t.Fatalf("patch alias with null model_info: %d %s", status, code)
	}

	mustPatchModel(t, e, "slow", obj{"model_info": obj{"limit": obj{"context": 100000}, "capabilities": obj{"tools": false}}})
	resp, raw = e.request(t, "POST", "/admin/v1/models", e.adminKey, obj{"alias": "both", "targets": []any{"alpha", "slow"}})
	if resp.StatusCode != 201 {
		t.Fatalf("create multi-target alias: %d %s", resp.StatusCode, raw)
	}
	const merged = `{"capabilities":{"tools":false},"limit":{"context":100000}}`
	if got := compactJSON(t, decode(t, raw)["model_info"]); got != merged {
		t.Fatalf("merged model_info = %s", got)
	}
	if got := compactJSON(t, modelEntries(t, mustList(t, e, "/v1/models", ""))["both"]["model_info"]); got != merged {
		t.Fatalf("public merged model_info = %s", got)
	}
}

func TestModelInfoInputKeepsVisionInStep(t *testing.T) {
	e := newEnv(t)
	view := mustPatchModel(t, e, "alpha", obj{"model_info": obj{"capabilities": obj{"input": []any{"text", "image"}}}})
	if !hasCap(view, "vision") {
		t.Fatalf("declaring image input did not add vision: %v", view["capabilities"])
	}
	if !hasCap(view, "completions") {
		t.Fatalf("vision sync dropped other capabilities: %v", view["capabilities"])
	}
	if status, _, code := patchModel(t, e, "alpha", obj{"capabilities": []any{"chat", "chat_stream"}}); status != 400 || code != "invalid_model_info" {
		t.Fatalf("dropping vision against declared image input: %d %s", status, code)
	}
	view = mustPatchModel(t, e, "alpha", obj{"capabilities": []any{"chat", "vision"}})
	if got := compactJSON(t, view["capabilities"]); got != `["chat","vision"]` {
		t.Fatalf("consistent capabilities patch = %s", got)
	}
	view = mustPatchModel(t, e, "alpha", obj{"model_info": obj{"capabilities": obj{"input": []any{"text"}}}})
	if hasCap(view, "vision") {
		t.Fatalf("declaring text-only input did not clear vision: %v", view["capabilities"])
	}
	if status, _, code := patchModel(t, e, "alpha", obj{"capabilities": []any{"chat", "vision"}}); status != 400 || code != "invalid_model_info" {
		t.Fatalf("adding vision against declared text-only input: %d %s", status, code)
	}
	if status, _, code := patchModel(t, e, "alpha", obj{
		"capabilities": []any{"chat"}, "model_info": obj{"capabilities": obj{"input": []any{"image"}}},
	}); status != 400 || code != "invalid_model_info" {
		t.Fatalf("conflicting capabilities and model_info in one patch: %d %s", status, code)
	}

	view = mustPatchModel(t, e, "slow", obj{"capabilities": []any{"chat", "vision"}})
	view = mustPatchModel(t, e, "slow", obj{"model_info": obj{"limit": obj{"context": 1000}}})
	if !hasCap(view, "vision") {
		t.Fatalf("model_info without input changed vision: %v", view["capabilities"])
	}

	resp, raw := e.request(t, "POST", "/admin/v1/models", e.adminKey, obj{
		"alias": "seer", "provider": "fake", "upstream_name": "m-alpha",
		"model_info": obj{"capabilities": obj{"input": []any{"text", "image"}}},
	})
	if resp.StatusCode != 201 || !hasCap(decode(t, raw), "vision") {
		t.Fatalf("create with image input: %d %s", resp.StatusCode, raw)
	}
	resp, raw = e.request(t, "POST", "/admin/v1/models", e.adminKey, obj{
		"alias": "blind", "provider": "fake", "upstream_name": "m-alpha", "capabilities": []any{"chat", "vision"},
		"model_info": obj{"capabilities": obj{"input": []any{"text"}}},
	})
	if resp.StatusCode != 400 || errorCode(t, raw) != "invalid_model_info" {
		t.Fatalf("create with conflicting vision: %d %s", resp.StatusCode, raw)
	}
}

func TestPublicModelListCarriesModelInfo(t *testing.T) {
	e := newEnv(t)
	before := modelEntries(t, mustList(t, e, "/v1/models", ""))
	info := obj{"limit": obj{"context": 200000, "output": 8000}, "capabilities": obj{"tools": true, "reasoning": obj{"supported": false}}}
	mustPatchModel(t, e, "alpha", obj{"model_info": info})

	after := modelEntries(t, mustList(t, e, "/v1/models", ""))
	if got := compactJSON(t, after["alpha"]["model_info"]); got != compactJSON(t, info) {
		t.Fatalf("unauthenticated list model_info = %s", got)
	}
	if v, ok := after["slow"]["model_info"]; !ok || v != nil {
		t.Fatalf("undeclared model_info = %v (present %v), want null", v, ok)
	}
	for id, entry := range before {
		if _, ok := entry["model_info"]; !ok {
			t.Fatalf("%s has no model_info key before any is declared", id)
		}
		for key, want := range entry {
			if key == "model_info" {
				continue
			}
			if got := after[id][key]; compactJSON(t, got) != compactJSON(t, want) {
				t.Fatalf("%s.%s changed from %v to %v", id, key, want, got)
			}
		}
	}
	priced := modelEntries(t, mustList(t, e, "/v1/models?include_pricing=1", e.memberKey))
	if _, ok := priced["alpha"]["pricing"]; !ok {
		t.Fatal("include_pricing lost the pricing key")
	}
	if got := compactJSON(t, priced["alpha"]["model_info"]); got != compactJSON(t, info) {
		t.Fatalf("priced list model_info = %s", got)
	}
}
