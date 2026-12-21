# Manage models

Three words used throughout:

- A **provider** is an upstream endpoint. See
  [providers.md](providers.md).
- A **model** binds a caller-facing name to one (provider, upstream model)
  pair, with a capability set and prices.
- A model can instead be a **name for another model**, inheriting everything
  from its target.

Caller-facing names are globally unique across all providers, so resolution is
never ambiguous. Everything here is also in the built-in UI under Admin,
Models.

Examples assume:

```bash
P=http://127.0.0.1:4000
ADMIN=lp_...        # an admin key
```

## Discover what a provider serves

```bash
curl -s $P/admin/v1/providers/vllm-1/discover -H "authorization: Bearer $ADMIN"
```

```json
{
  "provider": "vllm-1",
  "discovered_at": "2026-07-29T09:15:40.582211Z",
  "models": [
    {"upstream_name": "Qwen/Qwen2.5-VL-72B-Instruct", "bound_alias": null},
    {"upstream_name": "intfloat/e5-mistral-7b-instruct", "bound_alias": "e5-embed"}
  ]
}
```

Discovery asks the provider's `/models` endpoint and annotates each name with
any existing binding. It is read-only and creates nothing.

Failures: 502 `provider_unreachable` if the upstream cannot be reached, 502
`discovery_failed` if it answers with an error status or invalid JSON.

## Bind a model

```bash
curl -s $P/admin/v1/models -H "authorization: Bearer $ADMIN" \
  -H 'content-type: application/json' -d '{
    "alias": "qwen-72b",
    "provider": "vllm-1",
    "upstream_name": "Qwen/Qwen2.5-VL-72B-Instruct",
    "capabilities": ["chat", "chat_stream"],
    "pricing": {"input_tokens": 0.4, "output_tokens": 1.2}
  }'
```

```json
{
  "alias": "qwen-72b",
  "provider": "vllm-1",
  "upstream_name": "Qwen/Qwen2.5-VL-72B-Instruct",
  "capabilities": ["chat", "chat_stream"],
  "origin": "declared",
  "created_at": "2026-07-29T09:16:12.007843Z",
  "pricing": {"input_tokens": 0.4, "output_tokens": 1.2},
  "pricing_inherited": false
}
```

The binding serves callers as soon as it exists.

| Field | Required | Meaning |
|---|---|---|
| `alias` | no | Matches `^[A-Za-z0-9][A-Za-z0-9._:/-]*$`, max 200 chars. Omit it and the model serves under `upstream_name`, which is what you want when exposing a provider's catalogue as-is |
| `provider` | yes | Registered provider name (unless `target` is given) |
| `upstream_name` | yes | Model name as the upstream knows it (unless `target` is given) |
| `capabilities` | no | Defaults to `["chat", "chat_stream"]` |
| `model_info` | no | Context window and client-facing capabilities. See [Declare limits and capabilities](#declare-limits-and-capabilities) |
| `pricing` | no | Price per million units. See [pricing.md](pricing.md) |
| `target` | no | Another model to point at instead of a provider. See below |

Binding an already-used name gets 409 `alias_exists`.

### Capabilities

Capabilities are declared, never probed: state what the deployment actually
does. A request to an endpoint outside the set fails at the proxy with 400
`endpoint_not_supported` naming the supported set, instead of a confusing
upstream 404.

| Capability | Required for |
|---|---|
| `chat` | `POST /v1/chat/completions` |
| `chat_stream` | The same with `"stream": true` |
| `completions` | `POST /v1/completions` |
| `embeddings` | `POST /v1/embeddings` |
| `transcription` | Reserved. The capability and the `audio_seconds` unit exist; `/v1/audio/transcriptions` is not served yet |
| `vision` | Nothing. Declarative only: it tells callers the model reads image parts |

An embeddings model is `"capabilities": ["embeddings"]`.

## Declare limits and capabilities

`model_info` tells a client what a model can take and do: its context window
and the capabilities a coding client such as opencode reads. Send it when you
bind a model, or add it later:

```bash
curl -s -X PATCH $P/admin/v1/models/qwen-72b -H "authorization: Bearer $ADMIN" \
  -H 'content-type: application/json' -d '{
    "model_info": {
      "limit": {"context": 131072, "output": 16384},
      "capabilities": {
        "tools": true,
        "temperature": true,
        "reasoning": {"supported": false},
        "input": ["text", "image"],
        "output": ["text"]
      },
      "family": "qwen",
      "release_date": "2025-01-27"
    }
  }'
```

```json
{
  "alias": "qwen-72b",
  "provider": "vllm-1",
  "upstream_name": "Qwen/Qwen2.5-VL-72B-Instruct",
  "capabilities": ["chat", "chat_stream", "vision"],
  "model_info": {
    "limit": {"context": 131072, "output": 16384},
    "capabilities": {
      "tools": true,
      "temperature": true,
      "reasoning": {"supported": false},
      "input": ["text", "image"],
      "output": ["text"]
    },
    "family": "qwen",
    "release_date": "2025-01-27"
  },
  "origin": "declared",
  "created_at": "2026-07-29T09:16:12.007843Z",
  "pricing": {"input_tokens": 0.4, "output_tokens": 1.2},
  "pricing_inherited": false
}
```

Callers read it from the public model list, with no API key:

```bash
curl -s $P/v1/models
```

```json
{
  "object": "list",
  "data": [
    {
      "id": "qwen-72b",
      "object": "model",
      "owned_by": "vllm-1",
      "capabilities": ["chat", "chat_stream", "vision"],
      "model_info": {
        "limit": {"context": 131072, "output": 16384},
        "capabilities": {
          "tools": true,
          "temperature": true,
          "reasoning": {"supported": false},
          "input": ["text", "image"],
          "output": ["text"]
        },
        "family": "qwen",
        "release_date": "2025-01-27"
      }
    }
  ]
}
```

Every key is optional. A key you leave out is not declared, which is not the
same as `false` or `0`: a model with nothing declared reports
`"model_info": null`, and a client should then keep its own defaults.

| Key | Value |
|---|---|
| `limit.context` | Context window in tokens, a positive integer |
| `limit.input` | Largest input in tokens. Must not exceed `limit.context` |
| `limit.output` | Largest output in tokens |
| `capabilities.tools` | `true` or `false`: the model takes tool calls |
| `capabilities.temperature` | `true` or `false`: the model accepts `temperature` |
| `capabilities.reasoning` | `{"supported": false}`, or `{"supported": true}` with optional `toggle` (reasoning can be switched off), `effort` (the accepted levels, such as `["low", "high"]`, at most 16 identifiers of at most 32 characters) and `budget` (`{"min", "max"}` in tokens) |
| `capabilities.input`, `capabilities.output` | Modalities, from `text`, `image`, `audio`, `video`, `pdf`. An empty list is the same as leaving the key out |
| `capabilities.freeform` | Freeform tool input formats, from `text`, `regex`, `lark` |
| `family` | Model family, at most 100 characters |
| `release_date` | `YYYY-MM` or `YYYY-MM-DD` |

- The proxy stores and reports these values and enforces none of them: a
  request over the declared context window is still forwarded.
- An unknown key, or a value outside the table, is 400 `invalid_model_info`.
- In a `PATCH`, `model_info` replaces the whole object. `null` or `{}` clears
  it. Leave the key out to keep what is stored.
- Declaring `capabilities.input` sets the `vision` capability to match: on
  when the list contains `image`, off when it does not. A call that sends
  `capabilities` disagreeing with the declared input is 400
  `invalid_model_info`.
- A name that points at another model reports that model's `model_info`.
  Sending `model_info` to it is 400 `invalid_target`: set it on the target.
- A name with several targets reports what holds for all of them: the lowest
  of each limit, `true` only when every target says `true`, `false` when any
  says `false`, the modalities and effort levels common to all, and `family`
  or `release_date` only when all agree. A value one target leaves undeclared
  is undeclared for the name, except that one target's `false` is enough.

## Point a name at another model

Give `target` instead of `provider` and `upstream_name`:

```bash
curl -s $P/admin/v1/models -H "authorization: Bearer $ADMIN" \
  -H 'content-type: application/json' \
  -d '{"alias": "acme/smart", "target": "z-ai/glm-5.2"}'
```

```json
{
  "alias": "acme/smart",
  "target": "z-ai/glm-5.2",
  "provider": "tensorx",
  "upstream_name": "z-ai/glm-5.2",
  "capabilities": ["chat", "chat_stream"],
  "pricing": {"input_tokens": 0.6, "output_tokens": 2.2},
  "pricing_inherited": true
}
```

The name inherits its target's provider, upstream model, capabilities and
prices. Reads always report the resolved values, and `target` says where they
came from (`null` for a model that routes to a provider itself). Repoint or
reprice the target and every name pointing at it follows.

Three rules, enforced at write time:

- **One hop.** A target must route to a provider itself. Pointing at another
  name is 400 `invalid_target`, and the error names the right one to use. A
  model cannot point at itself.
- **A name owns its name and its price, nothing else.** Sending
  `capabilities`, `upstream_name` or `provider` for one is 400
  `invalid_target` rather than a silent no-op. Setting `pricing` overrides
  what it would inherit, per unit.
- **A target cannot be deleted out from under its names:** 409
  `model_in_use`, listing them. Deleting the provider takes both with it.

Usage is recorded against the name the caller passed, so two teams pointing at
one model stay distinguishable in the summaries.

## Point a name at several models

Give `targets` and a `strategy` to spread one name over several models, for
example the same model on two providers:

```bash
curl -s $P/admin/v1/models -H "authorization: Bearer $ADMIN" \
  -H 'content-type: application/json' \
  -d '{"alias": "acme/smart", "targets": ["glm-tensorx", "glm-vllm"], "strategy": "failover"}'
```

```json
{
  "alias": "acme/smart",
  "target": null,
  "targets": [
    {"alias": "glm-tensorx", "weight": 1},
    {"alias": "glm-vllm", "weight": 1}
  ],
  "strategy": "failover",
  "capabilities": ["chat", "chat_stream"]
}
```

The strategy picks the first target for each request:

| `strategy` | First target |
|---|---|
| `failover` (default) | The first in the list |
| `round_robin` | The next in the list, in turn |
| `weighted` | A random pick, in proportion to `weight` |
| `least_busy` | The one with the fewest requests in flight |

A target entry is a model name, or `{"alias": "...", "weight": 3}`. A weight
is used only by `weighted` and defaults to 1.

With every strategy, the proxy tries the next target when an attempt fails
before any byte reaches the caller:

- The upstream is unreachable.
- The upstream answers 429 or a 5xx status.

After the first byte, the response is the caller's, and an error after that
point is relayed as it is. A target that failed goes to the end of the order
for `LLMPROXY_FAILOVER_COOLDOWN` (30 seconds by default). The response header
`x-llmproxy-attempts` gives the number of targets tried. Each failed attempt
is recorded as a usage row flagged `failed_over`, which request counts leave
out.

The rules of [a single target](#point-a-name-at-another-model) apply to each
target. Two more apply to the list:

- **Capabilities are the intersection.** The name serves only what every
  target serves.
- **Prices come from the target that answered,** unless the name has a price
  of its own.

A `strategy` with one target, or an unknown one, is 400 `invalid_strategy`. A
name listed twice is 400 `invalid_target`.

## Edit a model

`PATCH /admin/v1/models/{alias}` takes any of `alias`, `provider`,
`capabilities`, `upstream_name`, `target`, `targets`, `strategy`, `pricing`,
`model_info` and `hidden`. `targets` replaces the whole list, and `strategy` alone keeps
the list. Everything
is editable in place; nothing here needs deleting and recreating.

```bash
# Retarget upstream and add a capability
curl -s -X PATCH $P/admin/v1/models/qwen-72b -H "authorization: Bearer $ADMIN" \
  -H 'content-type: application/json' \
  -d '{"upstream_name": "Qwen/Qwen3-72B", "capabilities": ["chat", "chat_stream", "completions"]}'

# Rename it, or move it to another provider
curl -s -X PATCH $P/admin/v1/models/qwen-72b -H "authorization: Bearer $ADMIN" \
  -H 'content-type: application/json' \
  -d '{"alias": "acme/smart", "provider": "vllm-2"}'
```

`capabilities`, `pricing` and `model_info` each replace the whole set when
present: a unit left out of `pricing` has no price afterwards.

A rename keeps the row, so the model stays one thing across the change. Its
prices follow the new name, names pointing at it keep pointing at it, and the
old name stops resolving at once (callers using it get `model_not_found`).
Renaming onto a name already bound is 409 `alias_exists`. Usage already
recorded keeps the name it was served under.

To turn a name back into a binding of its own, send an empty `target` with a
provider and upstream name in the same call:

```bash
curl -s -X PATCH $P/admin/v1/models/acme%2Fsmart -H "authorization: Bearer $ADMIN" \
  -H 'content-type: application/json' \
  -d '{"target": "", "provider": "vllm-1", "upstream_name": "Qwen/Qwen3-72B"}'
```

## Hide a model

`hidden` takes a model off `GET /v1/models`, and so out of the Playground
picker, without changing anything else:

```bash
curl -s -X PATCH $P/admin/v1/models/qwen-72b -H "authorization: Bearer $ADMIN" \
  -H 'content-type: application/json' -d '{"hidden": true}'
```

This is decluttering, not access control. A hidden model still serves requests
under its name, and any key or session holder can list hidden models with
`GET /v1/models?include_hidden=1`, which is what the Usage tab's Models subtab
does behind its "Show hidden" toggle.

The flag belongs to the row it is set on, so a name can be hidden while its
target stays listed. To stop a model serving, delete it or disable its
provider.

## Check what a name resolves to

`GET /admin/v1/resolve` answers "what would this request do" without calling
anything, using the same resolution logic and cache as the data plane:

```bash
curl -s "$P/admin/v1/resolve?model=qwen-72b&endpoint=chat&stream=true" \
  -H "authorization: Bearer $ADMIN"
```

```json
{
  "alias": "qwen-72b",
  "provider": "vllm-1",
  "upstream_name": "Qwen/Qwen2.5-VL-72B-Instruct",
  "url": "http://10.0.0.5:8000/v1/chat/completions",
  "capabilities": ["chat", "chat_stream", "completions"],
  "strategy": null,
  "targets": [
    {
      "alias": "qwen-72b",
      "provider": "vllm-1",
      "upstream_name": "Qwen/Qwen2.5-VL-72B-Instruct",
      "url": "http://10.0.0.5:8000/v1/chat/completions",
      "weight": 1,
      "cooling_down": false,
      "cooldown_until": null
    }
  ]
}
```

For a name with several targets, `targets` lists them in the order the
next request would try, and `cooling_down` marks a target that failed
recently. The order is per replica.

`endpoint` defaults to `chat`; `stream=true` additionally requires
`chat_stream`. `url` reflects any per-endpoint override. The failure modes are
the data-plane ones: 404 `model_not_found` (unknown name or disabled provider)
and 400 `endpoint_not_supported`.

## Delete a model

```bash
curl -s -X DELETE $P/admin/v1/models/qwen-72b -H "authorization: Bearer $ADMIN"
# {"deleted": "qwen-72b"}
```

Usage history survives deletion.

## Where next

- [pricing.md](pricing.md) to attach prices.
- [usage.md](usage.md) to see what the models cost.
- [providers.md](providers.md) for the upstream side.
