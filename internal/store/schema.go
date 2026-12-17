package store

// Schema is portable across SQLite and Postgres: TEXT ids and timestamps,
// INTEGER 0/1 booleans, DOUBLE PRECISION floats.
//
// Deliberate property: no table has a column that can hold request or
// response content. Usage is recorded as (unit, quantity) pairs only; a test
// rejects content-shaped column names in this DDL.
const Schema = `
CREATE TABLE IF NOT EXISTS principal (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    kind TEXT NOT NULL DEFAULT 'user',
    role TEXT NOT NULL DEFAULT 'member',
    external_sub TEXT,
    email TEXT,
    owning_group TEXT,
    created_at TEXT NOT NULL,
    sessions_revoked_before TEXT
);
-- A browser session is a server-side row. The cookie holds an opaque token
-- stored here only as a keyed hash. Logout and revocation delete rows, same
-- philosophy as api_key: delete, don't flag. (No semicolons in comments:
-- Init splits this DDL on them.)
CREATE TABLE IF NOT EXISTS session (
    id TEXT PRIMARY KEY,
    principal_id TEXT NOT NULL REFERENCES principal(id),
    token_hash TEXT NOT NULL UNIQUE,
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    last_used_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_session_principal ON session(principal_id);
CREATE TABLE IF NOT EXISTS api_key (
    id TEXT PRIMARY KEY,
    principal_id TEXT NOT NULL REFERENCES principal(id),
    key_hash TEXT NOT NULL UNIQUE,
    key_suffix TEXT NOT NULL DEFAULT '',
    label TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    last_used_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_api_key_principal ON api_key(principal_id);
-- A relay token identifies a principal on the transparent relay only. It is
-- deliberately not an api_key row: it grants no access to the proxy's own
-- API surface, and API keys are not accepted on the relay.
CREATE TABLE IF NOT EXISTS relay_token (
    id TEXT PRIMARY KEY,
    principal_id TEXT NOT NULL REFERENCES principal(id),
    token_hash TEXT NOT NULL UNIQUE,
    token_suffix TEXT NOT NULL DEFAULT '',
    label TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    last_used_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_relay_token_principal ON relay_token(principal_id);
CREATE TABLE IF NOT EXISTS provider (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    wire_format TEXT NOT NULL DEFAULT 'openai',
    base_url TEXT NOT NULL,
    credential_ciphertext TEXT,
    verify_tls INTEGER NOT NULL DEFAULT 1,
    ca_pem TEXT,
    timeout_connect DOUBLE PRECISION NOT NULL DEFAULT 10,
    timeout_read DOUBLE PRECISION NOT NULL DEFAULT 300,
    max_concurrency INTEGER,
    enabled INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL,
    rate_limit_headers TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS provider_endpoint (
    id TEXT PRIMARY KEY,
    provider_id TEXT NOT NULL REFERENCES provider(id),
    endpoint TEXT NOT NULL,
    url_override TEXT,
    enabled INTEGER NOT NULL DEFAULT 1,
    UNIQUE (provider_id, endpoint)
);
-- A binding is either direct (provider_id + upstream_name) or an alias for
-- another binding (target_id). One hop only: a target must itself be direct,
-- which is enforced at write time. An alias row inherits its target's
-- provider, upstream name and capabilities, so its own upstream_name and
-- capability_set are empty and provider_id only satisfies the reference.
-- An alias with several targets leaves target_id empty, lists them in
-- model_binding_target, and sets strategy. One target means no strategy.
CREATE TABLE IF NOT EXISTS model_binding (
    id TEXT PRIMARY KEY,
    alias TEXT NOT NULL UNIQUE,
    provider_id TEXT NOT NULL REFERENCES provider(id),
    upstream_name TEXT NOT NULL,
    capability_set TEXT NOT NULL DEFAULT 'chat,chat_stream',
    origin TEXT NOT NULL DEFAULT 'declared',
    discovered_at TEXT,
    created_at TEXT NOT NULL,
    target_id TEXT REFERENCES model_binding(id),
    hidden INTEGER NOT NULL DEFAULT 0,
    strategy TEXT NOT NULL DEFAULT '',
    model_info TEXT
);
CREATE TABLE IF NOT EXISTS model_binding_target (
    binding_id TEXT NOT NULL REFERENCES model_binding(id),
    target_id TEXT NOT NULL REFERENCES model_binding(id),
    position INTEGER NOT NULL,
    weight INTEGER NOT NULL DEFAULT 1,
    PRIMARY KEY (binding_id, target_id)
);
CREATE INDEX IF NOT EXISTS idx_model_binding_target_target ON model_binding_target(target_id);
-- client is the caller's User-Agent header, truncated. tags is the caller's
-- x-llmproxy-tags header, normalised to a canonical comma-separated
-- "key:value" list. Both are header metadata only, never request or response
-- content. error_kind is a classification token: the proxy's transport error
-- class on unreachable, the upstream's error type/code (sanitised to a short
-- identifier charset) on upstream_error. Never an error message: provider
-- messages can echo request content. failed_over marks an attempt that failed
-- before another alias target was tried. Request counts exclude it.
CREATE TABLE IF NOT EXISTS usage_event (
    id TEXT PRIMARY KEY,
    ts TEXT NOT NULL,
    principal_id TEXT NOT NULL,
    api_key_id TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    alias TEXT NOT NULL,
    upstream_name TEXT NOT NULL,
    endpoint TEXT NOT NULL,
    client TEXT NOT NULL DEFAULT '',
    tags TEXT NOT NULL DEFAULT '',
    status_code INTEGER,
    outcome TEXT NOT NULL,
    error_kind TEXT NOT NULL DEFAULT '',
    cancelled INTEGER NOT NULL DEFAULT 0,
    streamed INTEGER NOT NULL DEFAULT 0,
    cost DOUBLE PRECISION,
    unpriced INTEGER NOT NULL DEFAULT 0,
    duration_ms INTEGER NOT NULL DEFAULT 0,
    ttft_ms INTEGER,
    failed_over INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_usage_event_ts ON usage_event(ts);
CREATE INDEX IF NOT EXISTS idx_usage_event_principal ON usage_event(principal_id);
CREATE INDEX IF NOT EXISTS idx_usage_event_key ON usage_event(api_key_id);
CREATE TABLE IF NOT EXISTS usage_quantity (
    id TEXT PRIMARY KEY,
    usage_event_id TEXT NOT NULL REFERENCES usage_event(id),
    unit TEXT NOT NULL,
    quantity DOUBLE PRECISION NOT NULL,
    unit_price DOUBLE PRECISION,
    priced INTEGER NOT NULL DEFAULT 0,
    measurement TEXT NOT NULL DEFAULT 'upstream_reported'
);
CREATE INDEX IF NOT EXISTS idx_usage_quantity_event ON usage_quantity(usage_event_id);
-- Rollups of usage_event and usage_quantity, maintained by database triggers
-- (see rollup.go) and read by every usage aggregate. granularity is hour, day
-- or month, and bucket is the matching prefix of the UTC timestamp. Every column
-- an aggregate groups or filters by is part of the key, so a rollup row sums
-- events that no query can tell apart. status_code -1 stands for none. The
-- band columns count events by duration, with the boundaries of
-- durationBandBounds. busy_before_ms is the part of those durations that fell
-- before the bucket started (see busyBeforeSQL). usage_rollup_latency holds
-- histograms of the ok, uncancelled requests: per metric (duration_ms,
-- ttft_ms, tokens_per_second), the number and sum of samples in each 3% bin.
CREATE TABLE IF NOT EXISTS usage_rollup (
    granularity TEXT NOT NULL,
    bucket TEXT NOT NULL,
    principal_id TEXT NOT NULL,
    api_key_id TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    alias TEXT NOT NULL,
    endpoint TEXT NOT NULL,
    client TEXT NOT NULL,
    tags TEXT NOT NULL,
    outcome TEXT NOT NULL,
    error_kind TEXT NOT NULL,
    status_code INTEGER NOT NULL,
    cancelled INTEGER NOT NULL,
    failed_over INTEGER NOT NULL,
    requests INTEGER NOT NULL,
    unpriced INTEGER NOT NULL,
    cost DOUBLE PRECISION,
    duration_ms BIGINT NOT NULL,
    busy_before_ms BIGINT NOT NULL,
    last_ts TEXT NOT NULL,
    band_0 INTEGER NOT NULL,
    band_1 INTEGER NOT NULL,
    band_2 INTEGER NOT NULL,
    band_3 INTEGER NOT NULL,
    band_4 INTEGER NOT NULL,
    band_5 INTEGER NOT NULL,
    band_6 INTEGER NOT NULL,
    PRIMARY KEY (granularity, bucket, principal_id, api_key_id, provider_id, alias, endpoint,
        client, tags, outcome, error_kind, status_code, cancelled, failed_over)
);
CREATE TABLE IF NOT EXISTS usage_rollup_quantity (
    granularity TEXT NOT NULL,
    bucket TEXT NOT NULL,
    principal_id TEXT NOT NULL,
    api_key_id TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    alias TEXT NOT NULL,
    endpoint TEXT NOT NULL,
    client TEXT NOT NULL,
    tags TEXT NOT NULL,
    outcome TEXT NOT NULL,
    error_kind TEXT NOT NULL,
    status_code INTEGER NOT NULL,
    cancelled INTEGER NOT NULL,
    failed_over INTEGER NOT NULL,
    unit TEXT NOT NULL,
    quantity DOUBLE PRECISION NOT NULL,
    PRIMARY KEY (granularity, bucket, principal_id, api_key_id, provider_id, alias, endpoint,
        client, tags, outcome, error_kind, status_code, cancelled, failed_over, unit)
);
CREATE TABLE IF NOT EXISTS usage_rollup_latency (
    granularity TEXT NOT NULL,
    bucket TEXT NOT NULL,
    principal_id TEXT NOT NULL,
    api_key_id TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    alias TEXT NOT NULL,
    endpoint TEXT NOT NULL,
    client TEXT NOT NULL,
    tags TEXT NOT NULL,
    metric TEXT NOT NULL,
    bin INTEGER NOT NULL,
    samples INTEGER NOT NULL,
    total DOUBLE PRECISION NOT NULL,
    PRIMARY KEY (granularity, bucket, principal_id, api_key_id, provider_id, alias, endpoint,
        client, tags, metric, bin)
);
CREATE TABLE IF NOT EXISTS pricing_feed (
    id TEXT PRIMARY KEY,
    version TEXT NOT NULL,
    origin TEXT NOT NULL DEFAULT '',
    loaded_at TEXT NOT NULL,
    active INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE IF NOT EXISTS pricing_entry (
    id TEXT PRIMARY KEY,
    feed_id TEXT NOT NULL REFERENCES pricing_feed(id),
    model TEXT NOT NULL,
    unit TEXT NOT NULL,
    price_per_unit DOUBLE PRECISION NOT NULL,
    UNIQUE (feed_id, model, unit)
);
CREATE TABLE IF NOT EXISTS admin_event (
    id TEXT PRIMARY KEY,
    ts TEXT NOT NULL,
    actor_principal_id TEXT NOT NULL,
    action TEXT NOT NULL,
    target_kind TEXT NOT NULL,
    target_ref TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_admin_event_ts ON admin_event(ts);
CREATE TABLE IF NOT EXISTS provider_rate_limit_sample (
    id TEXT PRIMARY KEY,
    provider_id TEXT NOT NULL REFERENCES provider(id),
    bucket TEXT NOT NULL,
    observed_at TEXT NOT NULL,
    observations INTEGER NOT NULL DEFAULT 0,
    limit_requests INTEGER,
    remaining_requests INTEGER,
    min_remaining_requests INTEGER,
    limit_tokens INTEGER,
    remaining_tokens INTEGER,
    min_remaining_tokens INTEGER,
    reset_requests_at TEXT,
    reset_tokens_at TEXT,
    UNIQUE (provider_id, bucket)
);
CREATE INDEX IF NOT EXISTS idx_prl_sample_bucket ON provider_rate_limit_sample(bucket)
`
