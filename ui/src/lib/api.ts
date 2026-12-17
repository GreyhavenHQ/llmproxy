// Thin client for the proxy's JSON APIs. Errors are the OpenAI-shaped
// envelope; ApiError surfaces the stable machine code alongside the message.

export class ApiError extends Error {
  code: string
  status: number

  constructor(message: string, code: string, status: number) {
    super(message)
    this.code = code
    this.status = status
  }
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const resp = await fetch(path, {
    method,
    headers: body !== undefined ? { 'Content-Type': 'application/json' } : undefined,
    body: body !== undefined ? JSON.stringify(body) : undefined,
    credentials: 'same-origin',
  })
  const text = await resp.text()
  let data: unknown = null
  try {
    data = text ? JSON.parse(text) : null
  } catch {
    // non-JSON body; fall through to status handling
  }
  if (!resp.ok) {
    const err = (data as { error?: { message?: string; code?: string } } | null)?.error
    throw new ApiError(err?.message ?? `HTTP ${resp.status}`, err?.code ?? 'http_error', resp.status)
  }
  return data as T
}

export const api = {
  get: <T>(path: string) => request<T>('GET', path),
  post: <T>(path: string, body?: unknown) => request<T>('POST', path, body),
  patch: <T>(path: string, body?: unknown) => request<T>('PATCH', path, body),
  del: <T>(path: string) => request<T>('DELETE', path),
}

export interface Me {
  authenticated: boolean
  name?: string
  role?: string
  sso_enabled: boolean
  password_enabled: boolean
}

export interface KeyInfo {
  id: string
  key_suffix: string
  label: string
  created_at: string
  last_used_at: string | null
  key?: string // present only in the creation response
  principal?: string // present only on the admin endpoints
}

// A principal is anything that can own keys and usage: a person (kind
// "user") or a service account (kind "service").
export interface Principal {
  id: string
  name: string
  kind: string
  role: string
}

export interface RelayTokenInfo {
  id: string
  token_suffix: string
  label: string
  created_at: string
  last_used_at: string | null
  token?: string // present only in the creation response
}

export interface UsageRow {
  model: string
  endpoint: string
  requests: number
  cancelled: number
  cost: number | null
  units: Record<string, number>
  principal?: string
}

// One cell of /stats/summary: the window aggregated over every recorded
// dimension. The dashboard rolls these up per dimension and derives its
// filter options from the distinct values.
export interface StatsRow {
  principal: string
  provider: string
  model: string
  endpoint: string
  client: string
  // tags is the canonical "key:value,key:value" list from the request's
  // x-llmproxy-tags header; empty when the caller sent none.
  tags: string
  requests: number
  cancelled: number
  cost: number | null
  units: Record<string, number>
}

// tagValue reads one key out of a stored tag list ("app:x,context:y").
// Returns '' when the key is absent.
export function tagValue(tags: string, key: string): string {
  for (const pair of tags.split(',')) {
    const at = pair.indexOf(':')
    if (at > 0 && pair.slice(0, at) === key) return pair.slice(at + 1)
  }
  return ''
}

// tagPairs splits a stored tag list into its pairs, dropping the empty case.
export function tagPairs(tags: string): string[] {
  return tags ? tags.split(',').filter(Boolean) : []
}

// clientProduct reduces a stored User-Agent to its versioned product token
// ("claude-cli/2.0.13 (external, cli)" -> "claude-cli/2.0.13");
// clientFamily drops the version too ("claude-cli"). These are the
// dashboard's two grouping levels; the exact string stays visible in
// tooltips and the request log. The server's client filter is a prefix
// match, so both are valid filter values.
export function clientProduct(client: string): string {
  return client.trim().split(' ')[0] || 'unknown'
}

export function clientFamily(client: string): string {
  const token = client.trim().split(' ')[0].split('/')[0]
  return token || 'unknown'
}

export interface Provider {
  name: string
  base_url: string
  has_credential: boolean
  verify_tls: boolean
  timeout_connect: number
  // timeout_read caps the wait for response headers, and bounds whole
  // non-streaming requests.
  timeout_read: number
  // null means unlimited.
  max_concurrency: number | null
  enabled: boolean
  rate_limit_headers: Record<string, string> | null
}

export interface RateLimitSnapshot {
  provider: string
  provider_id: string
  observed_at: string
  stale: boolean
  limit_requests?: number
  remaining_requests?: number
  min_remaining_requests?: number
  limit_tokens?: number
  remaining_tokens?: number
  min_remaining_tokens?: number
  reset_requests_at?: string
  reset_tokens_at?: string
}

export interface AliasTarget {
  alias: string
  provider?: string
  weight: number
}

// What an admin declared about a model for clients to read: limits and the
// capabilities a coding client asks about. A missing key means "not declared",
// which is different from false or zero. The proxy enforces none of it.
export interface ModelInfo {
  limit?: { context?: number; input?: number; output?: number }
  capabilities?: {
    tools?: boolean
    temperature?: boolean
    reasoning?: {
      supported: boolean
      toggle?: boolean
      effort?: string[]
      budget?: { min?: number; max?: number }
    }
    input?: string[]
    output?: string[]
    freeform?: string[]
  }
  family?: string
  release_date?: string
}

export interface Model {
  alias: string
  // provider, upstream_name and capabilities are always the resolved ones:
  // for an alias they are the target's. target names the model pointed at,
  // and is null for a model that routes to a provider directly.
  provider: string
  upstream_name: string
  capabilities: string[]
  target: string | null
  // targets lists an alias with several targets in order; it is empty
  // otherwise, and strategy is null.
  targets: AliasTarget[]
  strategy: string | null
  origin: string
  created_at: string
  // Prices per million units, keyed by unit; a unit without an entry is
  // unpriced. Inherited means they are keyed on the upstream model name
  // rather than on this alias.
  pricing: Record<string, number>
  pricing_inherited: boolean
  // Hidden keeps the model out of the caller-facing list. It still answers
  // calls, and hiding one model says nothing about the aliases pointing at it.
  hidden: boolean
  // Resolved like capabilities: an alias reports its target's, or what holds
  // for every target when it has several. Null when nothing is declared.
  model_info: ModelInfo | null
}

// One time bucket of the usage series. cost is null when nothing in the
// bucket had a price: unpriced is a state, never zero.
export interface UsageBucket {
  start: string
  // requests is the total; ok, cancelled and failed partition it.
  requests: number
  ok: number
  cancelled: number
  failed: number
  unpriced_requests: number
  cost: number | null
  units: Record<string, number>
}

// An entry of the public model list (GET /v1/models). capabilities and
// alias_of are the proxy's additions to the OpenAI shape, and like Model they
// are always resolved: an alias reports its target's capabilities.
export interface CatalogModel {
  id: string
  owned_by: string
  capabilities: string[]
  alias_of: string | null
  // targets and strategy are set on an alias with several targets.
  targets: string[] | null
  strategy: string | null
  // Only ever true on a list fetched with include_hidden=1; the plain list
  // leaves hidden models out.
  hidden: boolean
  model_info: ModelInfo | null
}

export interface DiscoveredModel {
  upstream_name: string
  bound_alias: string | null
}

export interface RequestRow {
  id: string
  ts: string
  principal: string
  provider: string
  model: string
  endpoint: string
  client: string
  tags: string
  // key_label and key_suffix are empty when the request carried no API key:
  // relay traffic, or a key deleted since.
  key_id: string
  key_label: string
  key_suffix: string
  outcome: string
  // error_kind classifies a failure: the transport class on unreachable, the
  // upstream's error code token on upstream_error. Empty on ok rows and on
  // rows recorded before the proxy captured it.
  error_kind: string
  status_code: number | null
  streamed: boolean
  cancelled: boolean
  // failed_over marks an attempt given up on before another target was tried.
  failed_over: boolean
  cost: number | null
  unpriced: boolean
  duration_ms: number
  // ttft_ms is the time to the first content event; null on unary requests.
  ttft_ms: number | null
  units: Record<string, number>
}

export interface RequestPage {
  requests: RequestRow[]
  limit: number
  offset: number
  total: number
}

export interface FacetKey {
  id: string
  label: string
  key_suffix: string
  principal: string
}

// The distinct values present in the selected window, for the request
// explorer's dropdowns.
export interface RequestFacets {
  principals: string[]
  providers: string[]
  models: string[]
  clients: string[]
  tags: string[]
  keys: FacetKey[]
}

// One time bucket of /stats/errors: request counts split by outcome.
export interface ErrorBucket {
  start: string
  requests: number
  ok: number
  upstream_error: number
  unreachable: number
  cancelled: number
}

// One cell of the /stats/errors breakdown: the window grouped by every
// dimension a failure can be blamed on. Rows with outcome ok are included so
// error rates have their denominator. bands counts the cell's requests by
// time-to-outcome: <1s, 1-5s, 5-15s, 15-30s, 30-60s, 60-120s, >=120s.
export interface ErrorCell {
  provider: string
  model: string
  endpoint: string
  client: string
  tags: string
  outcome: string
  error_kind: string
  status_code: number | null
  requests: number
  avg_ms: number
  last_seen: string
  bands: number[]
}

export interface ErrorsResponse {
  bucket: string
  series: ErrorBucket[]
  breakdown: ErrorCell[]
}

// A latency figure of /stats/performance. Every field is null when no
// request in the slice qualified.
export interface PerfFigure {
  mean: number | null
  p50: number | null
  p95: number | null
}

// peak is null when the range holds too many requests to sweep.
export interface PerfConcurrency {
  average: number
  peak: number | null
}

// requests counts every request; measured counts the ok, uncancelled ones
// behind the latency figures.
export interface PerfStats {
  requests: number
  measured: number
  duration_ms: PerfFigure
  ttft_ms: PerfFigure
  tokens_per_second: PerfFigure
}

export interface PerfBucket extends PerfStats {
  start: string
  concurrency: PerfConcurrency
}

export interface PerfModel extends PerfStats {
  provider: string
  model: string
}

export interface PerformanceResponse {
  bucket: string
  summary: PerfStats & { concurrency: PerfConcurrency }
  series: PerfBucket[]
  models: PerfModel[]
}

// formatDuration humanizes a request duration: milliseconds under a second,
// one decimal of seconds under a minute, minutes and seconds past that.
export function formatDuration(ms: number): string {
  if (ms < 1000) return `${ms} ms`
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`
  // Round to whole seconds first, then split: rounding the remainder alone
  // can carry to 60 and print "1m 60s".
  const total = Math.round(ms / 1000)
  const m = Math.floor(total / 60)
  const s = total % 60
  return `${m}m ${String(s).padStart(2, '0')}s`
}

export function formatCost(cost: number | null): string {
  if (cost === null || cost === undefined) return 'unpriced'
  return `$${cost.toFixed(6)}`
}

// formatMoney is the readable form for headline figures and axes: enough
// precision to see small amounts, not enough to read as a ledger.
export function formatMoney(cost: number | null): string {
  if (cost === null || cost === undefined) return 'unpriced'
  if (cost === 0) return '$0'
  if (cost < 0.01) return `$${cost.toFixed(5)}`
  if (cost < 1000) return `$${cost.toFixed(2)}`
  return `$${new Intl.NumberFormat(undefined, { maximumFractionDigits: 0 }).format(cost)}`
}

export function formatTokens(n: number | undefined): string {
  if (!n) return ''
  return new Intl.NumberFormat().format(n)
}

export function formatNumber(n: number): string {
  return new Intl.NumberFormat().format(n)
}

// formatCompact keeps big token counts short enough for a stat tile or an axis.
export function formatCompact(n: number): string {
  if (Math.abs(n) < 1000) return new Intl.NumberFormat().format(n)
  return new Intl.NumberFormat(undefined, {
    notation: 'compact',
    maximumFractionDigits: 1,
  }).format(n)
}

export function formatDate(ts: string | null): string {
  if (!ts) return ''
  const d = new Date(ts)
  return isNaN(d.getTime()) ? ts : d.toLocaleString()
}

export function formatDay(ts: string | null): string {
  if (!ts) return ''
  const d = new Date(ts)
  return isNaN(d.getTime()) ? ts : d.toLocaleDateString()
}
