package store

import "database/sql"

type Principal struct {
	ID          string
	Name        string
	Kind        string // user | service
	Role        string // member | admin
	ExternalSub sql.NullString
	Email       sql.NullString
	CreatedAt   string
	// SessionsRevokedBefore invalidates browser sessions issued before it;
	// API keys are unaffected.
	SessionsRevokedBefore sql.NullString
}

type APIKey struct {
	ID          string
	PrincipalID string
	// Suffix is the plaintext's last characters, kept for display ("***xxxx").
	Suffix     string
	Label      string
	CreatedAt  string
	LastUsedAt sql.NullString
	// PrincipalName is populated by joined queries.
	PrincipalName string
}

// RelayToken attributes transparent-relay traffic to a principal. Same
// lifecycle mechanics as an API key (keyed hash, shown once, deletion is
// revocation) but structurally a different object: it authenticates nothing.
type RelayToken struct {
	ID          string
	PrincipalID string
	Suffix      string
	Label       string
	CreatedAt   string
	LastUsedAt  sql.NullString
	// PrincipalName is populated by joined queries.
	PrincipalName string
}

type Provider struct {
	ID                   string
	Name                 string
	WireFormat           string
	BaseURL              string
	CredentialCiphertext sql.NullString
	VerifyTLS            bool
	CAPEM                sql.NullString
	TimeoutConnect       float64
	TimeoutRead          float64
	MaxConcurrency       sql.NullInt64
	Enabled              bool
	CreatedAt            string
	RateLimitHeaders     string
}

type RateLimitSample struct {
	ID                   string
	ProviderID           string
	Bucket               string
	ObservedAt           string
	Observations         int64
	LimitRequests        sql.NullInt64
	RemainingRequests    sql.NullInt64
	MinRemainingRequests sql.NullInt64
	LimitTokens          sql.NullInt64
	RemainingTokens      sql.NullInt64
	MinRemainingTokens   sql.NullInt64
	ResetRequestsAt      sql.NullString
	ResetTokensAt        sql.NullString
}

// ModelBinding is one caller-facing name. It either routes directly to a
// provider's model or is an alias for another binding (TargetID). Reads
// resolve the alias, so ProviderID, ProviderName, UpstreamName and
// CapabilitySet always describe where a call actually goes; TargetAlias says
// whether that came from this row or from the one it points at.
type ModelBinding struct {
	ID            string
	Alias         string
	ProviderID    string
	UpstreamName  string
	CapabilitySet string
	Origin        string
	DiscoveredAt  sql.NullString
	CreatedAt     string
	// TargetID points at the binding this one aliases; invalid when direct.
	TargetID sql.NullString
	// Hidden keeps the row out of the caller-facing model list. It is per row
	// and never inherited: hiding a target says nothing about its aliases.
	// Routing ignores it, so a hidden model stays callable by name.
	Hidden bool
	// TargetAlias and ProviderName are populated by joined queries.
	// TargetAlias is empty for a direct binding.
	TargetAlias  string
	ProviderName string
	// Strategy is set only on an alias with two or more targets.
	Strategy string
	// Targets lists an alias's targets in order, empty for a direct binding.
	// On write, two or more targets use the target table, one sets TargetID.
	Targets []BindingTarget
	// ModelInfo is the resolved declared metadata: the row's own, its
	// target's, or the merge over several targets. Nil when undeclared.
	ModelInfo *ModelInfo
}

type BindingTarget struct {
	ID       string
	Alias    string
	Provider string
	Weight   int
}

// ResolvedTarget is one servable target of an alias, or the binding itself
// when it routes directly.
type ResolvedTarget struct {
	Binding   *ModelBinding
	Provider  *Provider
	Overrides map[string]string
	Weight    int
}

type UsageEvent struct {
	ID           string
	TS           string
	PrincipalID  string
	APIKeyID     string
	ProviderID   string
	Alias        string
	UpstreamName string
	Endpoint     string
	// Client is the caller's User-Agent header, truncated at capture time.
	// Header metadata only, never content.
	Client string
	// Tags is the caller's x-llmproxy-tags header, normalised at capture time
	// into a canonical "key:value,key:value" string. Header metadata only.
	Tags       string
	StatusCode sql.NullInt64
	Outcome    string
	// ErrorKind classifies a failure: the transport class on unreachable
	// (timeout, connection_error, ...), the upstream's error type/code token on
	// upstream_error. Empty on ok and cancelled rows, and on rows recorded
	// before the column existed. Never an error message.
	ErrorKind  string
	Cancelled  bool
	Streamed   bool
	Cost       sql.NullFloat64
	Unpriced   bool
	DurationMs int64
	// TTFTMs is the time to the first content event of a stream. Null on
	// unary requests and on streams that ended before any content.
	TTFTMs     sql.NullInt64
	FailedOver bool
}

type UsageQuantity struct {
	Unit        string
	Quantity    float64
	UnitPrice   sql.NullFloat64
	Priced      bool
	Measurement string
}

type AdminEvent struct {
	TS               string
	ActorPrincipalID string
	Action           string
	TargetKind       string
	TargetRef        string
}

// Audit describes the metadata-only admin_event row written inside the same
// transaction as a mutation.
type Audit struct {
	Actor      string
	Action     string
	TargetKind string
	TargetRef  string
}

type AuthResult struct {
	KeyID         string
	PrincipalID   string
	PrincipalName string
	Role          string
	LastUsedAt    sql.NullString
}

// RequestLogRow is one usage event with its per-unit quantities and the
// principal name resolved, for the request log (metadata only). KeyLabel and
// KeySuffix are empty when the event's api_key_id names no API key row: a
// deleted key, or a relay token (the relay stores its own token id there).
type RequestLogRow struct {
	ID            string
	TS            string
	PrincipalName string
	Provider      string
	Alias         string
	Endpoint      string
	Client        string
	Tags          string
	APIKeyID      string
	KeyLabel      string
	KeySuffix     string
	Outcome       string
	ErrorKind     string
	StatusCode    sql.NullInt64
	Streamed      bool
	Cancelled     bool
	FailedOver    bool
	Cost          sql.NullFloat64
	Unpriced      bool
	DurationMs    int64
	TTFTMs        sql.NullInt64
	Units         map[string]float64
}

// RequestFacets are the distinct values available in a time window, feeding
// the request explorer's filter dropdowns. Derived from every event, not just
// the completed ones the usage breakdown keeps: the explorer exists to find
// failures, so a user or key that has only ever failed must still be
// selectable. Each list is capped, so a high-cardinality dimension (clients,
// above all) cannot inflate the response.
type RequestFacets struct {
	Principals []string
	Providers  []string
	Models     []string
	Clients    []string
	// Tags are the distinct "key:value" pairs seen in the window, split out
	// of the stored per-event lists.
	Tags []string
	Keys []FacetKey
}

// FacetKey is one API key offered as a filter option. Labels and suffixes are
// team-visible here, as the rest of the stats surface already is.
type FacetKey struct {
	ID        string
	Label     string
	Suffix    string
	Principal string
}

type UsageSummaryRow struct {
	PrincipalID string
	Alias       string
	Endpoint    string
	Requests    int64
	Cancelled   int64
	Cost        sql.NullFloat64
	Units       map[string]float64
}

// UsageFilter narrows usage queries. Empty fields disable that filter.
// Provider matches the resolved provider name (the relay sentinel included);
// Model matches the alias the caller used. Client is a prefix match on the
// stored User-Agent, so a product token like "claude-cli" covers every
// version. APIKeyID matches the key the request authenticated with; relay
// traffic carries a relay token id there and so never matches. Tags holds
// exact "key:value" pairs, each matched against the event's stored tag list;
// several entries narrow together. AppTagged, when set, keeps only events that
// carry an "app:" tag, dropping untagged traffic from per-app views.
type UsageFilter struct {
	PrincipalID string
	APIKeyID    string
	Provider    string
	Model       string
	Endpoint    string
	Client      string
	Tags        []string
	AppTagged   bool
	// Outcome matches the stored outcome exactly, or every non-ok outcome
	// when set to the meta value "failed".
	Outcome string
	Since   string
	Until   string
}

// UsageBreakdownRow is one cell of the full-dimensional aggregate: usage for
// the filter window grouped by principal, provider, model, endpoint, client
// and tags. The UI rolls these up into whichever dimension it displays.
type UsageBreakdownRow struct {
	PrincipalID string
	Provider    string
	Alias       string
	Endpoint    string
	Client      string
	Tags        string
	Requests    int64
	Cancelled   int64
	Cost        sql.NullFloat64
	Units       map[string]float64
}

// ErrorSeriesRow is one time bucket of request counts split by outcome, for
// the errors dashboard. Counts only; no units or cost ride along.
type ErrorSeriesRow struct {
	Bucket        string
	Requests      int64
	OK            int64
	UpstreamError int64
	Unreachable   int64
	Cancelled     int64
}

// DurationBands is the number of fixed time-to-outcome bands; see
// durationBandBounds for the boundaries.
const DurationBands = 7

// ErrorBreakdownRow is one cell of the errors aggregate: the filter window
// grouped by every dimension a failure can be blamed on, with the duration
// distribution alongside. Rows with outcome ok are included so error rates
// per dimension can be computed from the same response.
type ErrorBreakdownRow struct {
	Provider   string
	Alias      string
	Endpoint   string
	Client     string
	Tags       string
	Outcome    string
	ErrorKind  string
	StatusCode sql.NullInt64
	Requests   int64
	AvgMs      float64
	LastSeen   string
	// Bands counts the rows by duration: <1s, 1-5s, 5-15s, 15-30s, 30-60s,
	// 60-120s, >=120s.
	Bands [DurationBands]int64
}

// UsageSeriesRow is one time bucket of aggregated usage. Bucket is the
// truncated timestamp key ("2006-01-02" by day, "2006-01-02T15" by hour);
// coarser granularities are rolled up from days by the caller.
type UsageSeriesRow struct {
	Bucket string
	// Requests is the total; OK, Cancelled and Failed partition it.
	Requests  int64
	OK        int64
	Cancelled int64
	Failed    int64
	Unpriced  int64
	Cost      sql.NullFloat64
	Units     map[string]float64
}

// Performance is the performance view's data for a filter window: request
// counts and busy time per bucket and per model, and latency histograms.
type Performance struct {
	Buckets       []PerformanceBucket
	Models        []PerformanceModel
	BucketLatency []LatencyBin // Key is the bucket
	ModelLatency  []LatencyBin // Key is the provider and Alias the model
}

// PerformanceBucket is one rollup bucket: every request that ended in it,
// their summed duration, and the part of it before the bucket started.
type PerformanceBucket struct {
	Bucket       string
	Requests     int64
	DurationMs   int64
	BusyBeforeMs int64
}

type PerformanceModel struct {
	Provider string
	Alias    string
	Requests int64
}

// LatencyBin is one histogram bin of a latency metric: the number of samples
// in it and their sum.
type LatencyBin struct {
	Key     string
	Alias   string
	Metric  string
	Bin     int64
	Samples int64
	Total   float64
}

// PerformanceSpan is the end and length of one request, for peak
// concurrency.
type PerformanceSpan struct {
	TS         string
	DurationMs int64
}
