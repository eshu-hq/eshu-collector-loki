// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/transport"
	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract/observability"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/eshu-hq/eshu-collector-loki/grant"
)

type targetRuntime struct {
	config TargetConfig
	client EvidenceClient
}

// ClaimedSource resolves host workflow claims into observability source
// facts. It owns target validation, normalization, envelope construction,
// and source-local failure classification only: admission, projection,
// persistence, claim mutation, and fencing stay core-owned. Every Collect
// call enforces the core-issued producer grant first and fails closed
// without one.
//
// Telemetry note: when SourceConfig.Tracer is wired, Collect emits bounded
// loki.observe and loki.fetch spans with low-cardinality attributes only
// (never secrets, URLs, query bodies, or raw log lines). Per-signal
// eshu_dp_loki_* counters and histograms flow through SourceConfig.Metrics.
type ClaimedSource struct {
	collectorInstanceID string
	targets             map[string]targetRuntime
	now                 func() time.Time
	recorder            MetricsRecorder
	tracer              trace.Tracer
}

// NewClaimedSource validates configuration and builds a claim-driven Loki
// source. Disabled targets are ignored before client construction.
func NewClaimedSource(config SourceConfig) (*ClaimedSource, error) {
	collectorID := strings.TrimSpace(config.CollectorInstanceID)
	if collectorID == "" {
		return nil, fmt.Errorf("loki collector instance ID is required")
	}
	now := config.Now
	if now == nil {
		now = time.Now
	}
	factory := config.ClientFactory
	if factory == nil {
		factory = func(target TargetConfig) (EvidenceClient, error) {
			return NewHTTPClient(HTTPClientConfig{BaseURL: target.BaseURL, Now: now})
		}
	}
	targets := make(map[string]targetRuntime, len(config.Targets))
	for i, target := range config.Targets {
		if !target.Enabled {
			continue
		}
		validated, err := validateTarget(target)
		if err != nil {
			return nil, fmt.Errorf("target %d: %w", i, err)
		}
		if _, exists := targets[validated.ScopeID]; exists {
			return nil, fmt.Errorf("duplicate loki target scope_id %q", validated.ScopeID)
		}
		client, err := factory(validated)
		if err != nil {
			return nil, fmt.Errorf("target %d client: %w", i, err)
		}
		targets[validated.ScopeID] = targetRuntime{config: validated, client: client}
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("at least one enabled loki target is required")
	}
	tracer := config.Tracer
	if tracer == nil {
		tracer = noop.NewTracerProvider().Tracer("")
	}
	return &ClaimedSource{
		collectorInstanceID: collectorID,
		targets:             targets,
		now:                 now,
		recorder:            config.Metrics,
		tracer:              tracer,
	}, nil
}

func (s *ClaimedSource) spanTracer() trace.Tracer {
	if s == nil || s.tracer == nil {
		return noop.NewTracerProvider().Tracer("")
	}
	return s.tracer
}

// Collect binds one host claim to its configured target, fetches bounded
// live metadata, and returns a collector-sdk/v1alpha1 Result. The grant is
// enforced at every emission: without a usable core-issued grant Collect
// fails closed before any provider contact. Provider failures return a
// classified transport.ProviderFailure for host claim disposition; the
// producer never decides retryable-vs-terminal claim fate itself.
func (s *ClaimedSource) Collect(
	ctx context.Context,
	claim collector.Claim,
	g grant.Grant,
) (collector.Result, error) {
	tracer := s.spanTracer()
	observeCtx, observeSpan := tracer.Start(ctx, observability.SpanLokiObserve, trace.WithAttributes(
		attribute.String(attrProvider, ProviderLoki),
		attribute.String("collector_kind", CollectorKind),
	))
	defer observeSpan.End()

	if err := grant.Check(g, s.now().UTC()); err != nil {
		observeSpan.SetAttributes(attribute.String("failure_class", "grant_denied"))
		observeSpan.SetStatus(codes.Error, "grant_denied")
		return collector.Result{}, err
	}
	if strings.TrimSpace(claim.InstanceID) != s.collectorInstanceID {
		observeSpan.SetAttributes(attribute.String("failure_class", "invalid_claim"))
		observeSpan.SetStatus(codes.Error, "invalid_claim")
		return collector.Result{}, fmt.Errorf(
			"loki work item collector_instance_id %q does not match source %q",
			claim.InstanceID,
			s.collectorInstanceID,
		)
	}
	if claim.CollectorKind != "" && claim.CollectorKind != CollectorKind {
		observeSpan.SetAttributes(attribute.String("failure_class", "invalid_claim"))
		observeSpan.SetStatus(codes.Error, "invalid_claim")
		return collector.Result{}, fmt.Errorf("loki source cannot collect %q work items", claim.CollectorKind)
	}
	// Strict source_system binding: the SDK host validator requires every
	// fact's source_ref.source_system to equal the claim's, and this
	// producer only emits loki evidence. A foreign or blank value can
	// never be admitted, so it fails closed here instead of at commit.
	if claim.SourceSystem != CollectorKind {
		observeSpan.SetAttributes(attribute.String("failure_class", "invalid_claim"))
		observeSpan.SetStatus(codes.Error, "invalid_claim")
		return collector.Result{}, fmt.Errorf("loki source cannot collect %q source_system claims", claim.SourceSystem)
	}
	if strings.TrimSpace(claim.GenerationID) == "" {
		observeSpan.SetAttributes(attribute.String("failure_class", "invalid_claim"))
		observeSpan.SetStatus(codes.Error, "invalid_claim")
		return collector.Result{}, fmt.Errorf("loki work item generation_id is required")
	}
	target, ok := s.targets[strings.TrimSpace(claim.Scope.ID)]
	if !ok {
		observeSpan.SetAttributes(attribute.String("failure_class", FailureRetryable))
		observeSpan.SetStatus(codes.Error, FailureRetryable)
		err := fmt.Errorf("loki target scope_id is not configured")
		return collector.Result{}, transport.NewProviderFailure("loki", transport.FailureRetryable, false, err)
	}

	fetchCtx, fetchSpan := tracer.Start(observeCtx, observability.SpanLokiFetch, trace.WithAttributes(
		attribute.String(attrProvider, ProviderLoki),
	))
	startedAt := s.now()
	result, err := target.client.CollectObservedMetadata(fetchCtx, target.config)
	if err != nil {
		failure := classifiedProviderFailure(err)
		fetchAttrs := []attribute.KeyValue{
			attribute.String("failure_class", failure.FailureClass()),
			attribute.Int("retries", result.Stats.Retries),
		}
		if op := failure.FailureOperation(); op != "" {
			fetchAttrs = append(fetchAttrs, attribute.String("operation", op))
		}
		fetchSpan.SetAttributes(fetchAttrs...)
		fetchSpan.SetStatus(codes.Error, failure.FailureClass())
		fetchSpan.End()

		observeSpan.SetAttributes(attribute.String("failure_class", failure.FailureClass()))
		observeSpan.SetStatus(codes.Error, failure.FailureClass())

		s.recordFetch(observeCtx, target.config, failure.FailureClass(), startedAt)
		s.recordRateLimit(observeCtx, target.config, failure)
		s.recordRetries(observeCtx, target.config, result.Stats.Retries)
		return collector.Result{}, failure
	}
	fetchSpan.SetAttributes(
		attribute.Int("pages_fetched", result.Stats.PagesFetched),
		attribute.Int("signals", len(result.Signals)),
		attribute.Int("rules", len(result.Rules)),
		attribute.Int("active_alerts", len(result.ActiveAlerts)),
		attribute.Int("warnings", len(result.Warnings)),
		attribute.Int("retries", result.Stats.Retries),
		attribute.Int("rate_limits", result.Stats.RateLimits),
		attribute.Int("redactions", result.Stats.Redactions),
		attribute.Int("stale", result.Stats.Stale),
		attribute.Int("high_cardinality_rejected", result.Stats.HighCardinalityRejected),
		attribute.Bool("partial", result.Stats.Partial),
		attribute.Bool("truncated", result.Stats.Truncated),
	)
	fetchSpan.SetStatus(codes.Ok, "")
	fetchSpan.End()

	observedAt := result.ObservedAt.UTC()
	if observedAt.IsZero() {
		observedAt = s.now().UTC()
	}
	facts, err := s.envelopes(claim, target.config, result, observedAt)
	if err != nil {
		observeSpan.SetAttributes(attribute.String("failure_class", "fact_invalid"))
		observeSpan.SetStatus(codes.Error, "fact_invalid")
		return collector.Result{}, err
	}
	freshnessHint, err := contentFreshnessHint(facts)
	if err != nil {
		observeSpan.SetAttributes(attribute.String("failure_class", "fact_invalid"))
		observeSpan.SetStatus(codes.Error, "fact_invalid")
		return collector.Result{}, fmt.Errorf("loki freshness hint: %w", err)
	}
	s.recordFacts(observeCtx, target.config, facts)
	s.recordRedactions(observeCtx, target.config, result.Stats.Redactions)
	s.recordRateLimits(observeCtx, target.config, result.Stats.RateLimits)
	s.recordRetries(observeCtx, target.config, result.Stats.Retries)
	s.recordStale(observeCtx, target.config, result.Stats.Stale)
	s.recordHighCardinality(observeCtx, target.config, result.Stats.HighCardinalityRejected)
	s.recordFetch(observeCtx, target.config, "success", startedAt)
	wireResult := s.result(claim, observedAt, freshnessHint, result.Stats, len(result.Warnings), facts)
	observeSpan.SetAttributes(
		attribute.String("state", string(wireResult.State)),
		attribute.Int("fact_count", len(facts)),
		attribute.Int("warning_count", len(result.Warnings)),
		attribute.Bool("partial", result.Stats.Partial),
		attribute.Bool("truncated", result.Stats.Truncated),
	)
	observeSpan.SetStatus(codes.Ok, "")
	return wireResult, nil
}

// result assembles the wire Result. A partial or truncated read stays a
// partial Result with a warning status so the host never mistakes bounded
// evidence for complete evidence; the SDK validator requires that status.
func (s *ClaimedSource) result(
	claim collector.Claim,
	observedAt time.Time,
	freshnessHint string,
	stats CollectionStats,
	warningCount int,
	facts []collector.Fact,
) collector.Result {
	state := collector.ResultComplete
	var statuses []collector.Status
	if stats.Partial || stats.Truncated {
		state = collector.ResultPartial
		statuses = []collector.Status{{
			Class:        collector.StatusWarning,
			Partial:      true,
			WarningCount: warningCount,
			FactCount:    len(facts),
		}}
	}
	return collector.Result{
		ProtocolVersion: collector.ProtocolVersionV1Alpha1,
		State:           state,
		Claim:           claim,
		Generation: collector.Generation{
			ID:            claim.GenerationID,
			ObservedAt:    observedAt,
			FreshnessHint: freshnessHint,
		},
		Facts:    facts,
		Statuses: statuses,
	}
}

func classifiedProviderFailure(err error) ProviderFailure {
	var apiErr ProviderAPIError
	if errors.As(err, &apiErr) {
		class := FailureRetryable
		terminal := false
		if strings.TrimSpace(apiErr.ErrorType) == "bad_data" {
			class = FailureTerminal
			terminal = true
		}
		return transport.NewProviderFailure("loki", transport.FailureClass(class), terminal, err).WithOperation(apiErr.FailureOperation())
	}
	return transport.ClassifyProviderFailure("loki", err, transport.StatusPolicy{
		AuthDeniedClass:   transport.FailureAuthDenied,
		NotFoundClass:     transport.FailureTerminal,
		TerminalRedirects: true,
	}, transport.FailureRetryable)
}

func validateTarget(target TargetConfig) (TargetConfig, error) {
	target.ScopeID = strings.TrimSpace(target.ScopeID)
	target.InstanceID = strings.TrimSpace(target.InstanceID)
	target.BaseURL = strings.TrimRight(strings.TrimSpace(target.BaseURL), "/")
	target.PathPrefix = "/" + strings.Trim(strings.TrimSpace(target.PathPrefix), "/")
	if target.PathPrefix == "/" {
		target.PathPrefix = ""
	}
	target.Token = strings.TrimSpace(target.Token)
	target.TenantID = strings.TrimSpace(target.TenantID)
	target.AllowedLabels = cleanUniqueStringSlice(target.AllowedLabels)
	target.LabelValueNames = cleanStringSlice(target.LabelValueNames)
	target.SeriesMatchers = cleanStringSlice(target.SeriesMatchers)
	if target.ScopeID == "" {
		return TargetConfig{}, fmt.Errorf("scope_id is required")
	}
	if target.InstanceID == "" {
		return TargetConfig{}, fmt.Errorf("instance_id is required")
	}
	if target.BaseURL == "" {
		return TargetConfig{}, fmt.Errorf("base_url is required")
	}
	if target.ResourceLimit < 0 || target.ResourceLimit > maxResourceLimit {
		return TargetConfig{}, fmt.Errorf("resource_limit must be between 0 and %d", maxResourceLimit)
	}
	if target.ResourceLimit == 0 {
		target.ResourceLimit = defaultResourceLimit
	}
	if target.MaxLabelValuesPerLabel < 0 || target.MaxLabelValuesPerLabel > maxLabelValueLimit {
		return TargetConfig{}, fmt.Errorf("max_label_values_per_label must be between 0 and %d", maxLabelValueLimit)
	}
	if target.MaxLabelValuesPerLabel == 0 {
		target.MaxLabelValuesPerLabel = defaultLabelValueLimit
	}
	return target, nil
}

func (s *ClaimedSource) envelopes(
	claim collector.Claim,
	target TargetConfig,
	result CollectionResult,
	observedAt time.Time,
) ([]collector.Fact, error) {
	ctx := EnvelopeContext{
		ScopeID:             target.ScopeID,
		GenerationID:        claim.GenerationID,
		CollectorInstanceID: s.collectorInstanceID,
		ObservedAt:          observedAt,
		SourceURI:           target.BaseURL,
		SourceInstanceID:    target.InstanceID,
		AllowedLabels:       target.AllowedLabels,
	}
	stats := result.Stats
	stats.Signals = len(result.Signals)
	stats.Rules = len(result.Rules)
	stats.ActiveAlerts = len(result.ActiveAlerts)
	stats.Warnings = len(result.Warnings)
	envs := make([]collector.Fact, 0, 1+len(result.Signals)+len(result.Rules)+len(result.ActiveAlerts)+len(result.Warnings))
	source, err := NewSourceInstanceEnvelope(ctx, result.Source, stats)
	if err != nil {
		return nil, err
	}
	envs = append(envs, source)
	for _, signal := range result.Signals {
		env, err := NewObservedLogSignalEnvelope(ctx, signal)
		if err != nil {
			return nil, err
		}
		envs = append(envs, env)
	}
	for _, rule := range result.Rules {
		env, err := NewObservedRuleEnvelope(ctx, rule)
		if err != nil {
			return nil, err
		}
		envs = append(envs, env)
	}
	for _, alert := range result.ActiveAlerts {
		env, err := NewActiveAlertEnvelope(ctx, alert)
		if err != nil {
			return nil, err
		}
		envs = append(envs, env)
	}
	for _, warning := range result.Warnings {
		env, err := NewCoverageWarningEnvelope(ctx, warning)
		if err != nil {
			return nil, err
		}
		envs = append(envs, env)
	}
	return envs, nil
}
