// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"context"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector/transport"
	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
	"go.opentelemetry.io/otel/trace"
)

const (
	// CollectorKind is the durable collector family identifier for live Loki
	// log-signal metadata.
	CollectorKind = "loki"
	// ProviderLoki identifies Grafana Loki API evidence.
	ProviderLoki = "loki"
	// ScopeKindLogSource identifies one configured Loki API target.
	ScopeKindLogSource = "log_source"

	// SourceClassObserved marks live provider evidence.
	SourceClassObserved = "observed"
	// SourceKindLoki marks Loki provider evidence.
	SourceKindLoki = "loki"

	// RedactionVersion is the metadata-only Loki redaction policy.
	RedactionVersion = "observability-live-loki-v1"
)

// FailureClass is the bounded provider failure label stored in workflow status
// and telemetry.
type FailureClass = string

const (
	// FailureAuthDenied marks missing or unauthorized Loki credentials.
	FailureAuthDenied FailureClass = string(transport.FailureAuthDenied)
	// FailureRateLimited marks Loki rate limiting as retryable.
	FailureRateLimited FailureClass = string(transport.FailureRateLimited)
	// FailureRetryable marks transport or server-side failures as retryable.
	FailureRetryable FailureClass = string(transport.FailureRetryable)
	// FailureTerminal marks malformed provider responses or unsupported setup.
	FailureTerminal FailureClass = string(transport.FailureTerminal)
)

// ProviderFailure carries a bounded failure class without provider response
// bodies or credential-bearing request details.
type ProviderFailure = transport.ProviderFailure

// HTTPError describes a bounded non-success HTTP response.
type HTTPError = transport.HTTPError

const (
	// ResourceClassLogSignal marks a Loki log-signal observation.
	ResourceClassLogSignal = "log_signal"
	// ResourceClassRule marks a Loki ruler rule observation.
	ResourceClassRule = "rule"
	// ResourceClassActiveAlert marks a Loki active alert observation.
	ResourceClassActiveAlert = "active_alert"
	// SignalKindLabelSet marks a set of label names observed from Loki.
	SignalKindLabelSet = "label_set"
	// SignalKindSeries marks bounded Loki series metadata.
	SignalKindSeries = "series"
	// RuleTypeAlerting marks an alerting rule.
	RuleTypeAlerting = "alerting"
	// RuleTypeRecording marks a recording rule.
	RuleTypeRecording = "recording"
)

const (
	// FreshnessCurrent marks a live response observed during the current scan.
	FreshnessCurrent = "current"
	// FreshnessUnknown marks a source-local freshness gap.
	FreshnessUnknown = "unknown"
	// FreshnessStale marks live evidence older than the configured freshness window.
	FreshnessStale = "stale"
	// FreshnessPermissionHidden marks provider data hidden by credentials.
	FreshnessPermissionHidden = "permission_hidden"
)

const (
	// OutcomeObserved marks live provider evidence that was accepted.
	OutcomeObserved = "observed"
	// OutcomePartial marks an incomplete source-local read.
	OutcomePartial = "partial"
	// OutcomePermissionHidden marks evidence hidden by provider permissions.
	OutcomePermissionHidden = "permission_hidden"
	// OutcomeUnsupported marks a provider endpoint outside the supported API.
	OutcomeUnsupported = "unsupported"
	// OutcomeRejected marks malformed or unsafe source data.
	OutcomeRejected = "rejected"
	// OutcomeStale marks accepted evidence outside the configured freshness window.
	OutcomeStale = "stale"
)

const (
	// MatchStateNotCompared means reducer comparison has not run.
	MatchStateNotCompared = "not_compared"
	// MatchStateMatchedDeclared means a live identity has a declared counterpart.
	MatchStateMatchedDeclared = "matched_declared"
)

const (
	// WarningManualProviderResource marks manual provider-only resources.
	WarningManualProviderResource = "manual_provider_resource"
	// WarningPermissionHidden marks permission-hidden provider data.
	WarningPermissionHidden = "permission_hidden"
	// WarningRateLimited marks provider rate limiting.
	WarningRateLimited = "rate_limited"
	// WarningUnsupported marks an unsupported provider endpoint.
	WarningUnsupported = "unsupported"
	// WarningPartial marks a partial read.
	WarningPartial = "partial"
	// WarningStale marks provider evidence older than the freshness window.
	WarningStale = "stale"
	// WarningHighCardinality marks rejected high-cardinality label values.
	WarningHighCardinality = "high_cardinality_rejected"
	// WarningTruncated marks a resource class where the client-side
	// resource_limit cap dropped records the provider actually returned.
	WarningTruncated = "truncated"
)

// EnvelopeContext carries durable fact-envelope identity for Loki facts.
// Fencing stays host-enforced from claim.fencing_token at cutover: there is
// intentionally no fencing counterpart in this emission half.
// SourceURI carries the target base URL because the collector-sdk Fact wire
// shape requires source_ref.uri; the in-tree envelope has no URI counterpart.
type EnvelopeContext struct {
	ScopeID             string
	GenerationID        string
	CollectorInstanceID string
	ObservedAt          time.Time
	SourceURI           string
	SourceInstanceID    string
	AllowedLabels       []string
}

// SourceInstance is one bounded Loki source observation.
type SourceInstance struct {
	Provider          string
	SourceInstanceID  string
	TenantPresent     bool
	TenantFingerprint string
	TenantRedacted    bool
}

// LogSignal is one bounded live Loki label or series observation.
type LogSignal struct {
	ProviderObjectID      string
	SignalKind            string
	LabelKeys             []string
	LabelValueCounts      map[string]int
	LabelValueHashes      map[string][]string
	StreamLabels          map[string]string
	DiscoveredLabelValues []observabilityv1.LabelValueSet
	VolumeBytes           *int64
	VolumeStreams         *int64
	VolumeEntries         *int64
	SeriesFingerprint     string
	LastSeenAt            time.Time
	LastEvaluationAt      time.Time
	DeclaredMatchState    string
	FreshnessState        string
	Outcome               string
	ManuallyCreated       bool
}

// Rule is one bounded live Loki ruler rule observation.
type Rule struct {
	ProviderObjectID   string
	Namespace          string
	GroupName          string
	RuleName           string
	Title              string
	RuleType           string
	Query              string
	Expression         string
	QueryRedacted      bool
	For                string
	State              string
	LabelKeys          []string
	AnnotationKeys     []string
	Labels             map[string]string
	Annotations        map[string]string
	ReferencedLabels   []observabilityv1.LabelValueSet
	ActiveAlertCount   *int
	SanitizedURL       string
	LastEvaluationAt   time.Time
	DeclaredMatchState string
	FreshnessState     string
	Outcome            string
	ManuallyCreated    bool
}

// ActiveAlert is one bounded live Loki firing or pending alert observation.
type ActiveAlert struct {
	AlertUID              string
	Fingerprint           string
	RuleUID               string
	RuleName              string
	GroupName             string
	State                 string
	Severity              string
	Labels                map[string]string
	Annotations           map[string]string
	ActiveAt              time.Time
	UpdatedAt             time.Time
	SanitizedGeneratorURL string
	Value                 string
}

// Warning is one bounded coverage or redaction warning.
type Warning struct {
	ResourceClass string
	ResourceID    string
	Reason        string
}

// CollectionStats carries bounded counters for telemetry and tests.
type CollectionStats struct {
	PagesFetched            int
	Signals                 int
	Rules                   int
	ActiveAlerts            int
	Warnings                int
	Redactions              int
	RateLimits              int
	Retries                 int
	Stale                   int
	HighCardinalityRejected int
	Partial                 bool
	// Truncated is true when any resource class hit its client-side
	// resource_limit cap and dropped provider-returned records.
	Truncated bool
}

// CollectionResult is one bounded Loki metadata snapshot.
type CollectionResult struct {
	Source       SourceInstance
	Signals      []LogSignal
	Rules        []Rule
	ActiveAlerts []ActiveAlert
	Warnings     []Warning
	ObservedAt   time.Time
	Stats        CollectionStats
}

// EvidenceClient fetches bounded Loki metadata for one target.
type EvidenceClient interface {
	CollectObservedMetadata(context.Context, TargetConfig) (CollectionResult, error)
}

// ClientFactory builds a Loki evidence client for a validated target.
type ClientFactory func(TargetConfig) (EvidenceClient, error)

// SourceConfig configures one claim-driven Loki source.
type SourceConfig struct {
	CollectorInstanceID string
	Targets             []TargetConfig
	ClientFactory       ClientFactory
	Now                 func() time.Time
	Metrics             MetricsRecorder
	Tracer              trace.Tracer
}

// TargetConfig describes one Loki API target. Token and TenantID carry
// values the host resolved from the operator's token_env and
// tenant_id_env references; this package never reads the environment
// itself. Instance selection and env resolution stay core-owned.
type TargetConfig struct {
	ScopeID                string
	InstanceID             string
	BaseURL                string
	PathPrefix             string
	Token                  string
	TenantID               string
	ResourceLimit          int
	AllowedLabels          []string
	LabelValueNames        []string
	MaxLabelValuesPerLabel int
	SeriesMatchers         []string
	CollectVolume          bool
	CollectActiveAlerts    *bool
	StaleAfter             time.Duration
	// SeriesLookback bounds the /loki/api/v1/series query window's `start`
	// parameter. It is an independent knob: when zero it falls back to the
	// generous defaultSeriesLookback and never inherits StaleAfter. Series
	// last active before this window are not observed in the current
	// generation, and Loki reports no coverage warning for a time-window
	// exclusion, so widen this when full historical series visibility is
	// required.
	SeriesLookback   time.Duration
	Enabled          bool
	DeclaredIDs      map[string]struct{}
	ObservedOnlyHint bool
}

// HTTPClientConfig configures the bounded Loki REST client.
type HTTPClientConfig struct {
	BaseURL string
	Client  HTTPDoer
	Now     func() time.Time
}

// HTTPDoer is the subset of *http.Client used by HTTPClient.
type HTTPDoer = transport.HTTPDoer
