// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"context"
	"time"
)

// MetricsRecorder is the wired seam for collector telemetry. NewOTelMetrics
// adapts an OpenTelemetry Meter so eshu_dp_loki_* counters and histograms are
// recorded onto the collector's MeterProvider and exported in
// collector.Result.Telemetry. A nil recorder disables recording.
// DiscardMetrics returns the no-op recorder.
type MetricsRecorder interface {
	// RecordFetch records one bounded provider request and its latency.
	RecordFetch(ctx context.Context, provider string, statusClass string, latency time.Duration)
	// RecordRateLimited records provider-throttled requests.
	RecordRateLimited(ctx context.Context, provider string, count int)
	// RecordFactsEmitted records emitted facts by kind.
	RecordFactsEmitted(ctx context.Context, provider string, counts map[string]int64)
	// RecordRedactions records metadata-only redactions applied.
	RecordRedactions(ctx context.Context, provider string, count int)
	// RecordRetries records provider request retries.
	RecordRetries(ctx context.Context, provider string, count int)
	// RecordStale records stale evidence observations.
	RecordStale(ctx context.Context, provider string, count int)
	// RecordHighCardinalityRejected records rejected high-cardinality
	// label values.
	RecordHighCardinalityRejected(ctx context.Context, provider string, count int)
}

type discardMetrics struct{}

// DiscardMetrics returns the no-op MetricsRecorder.
func DiscardMetrics() MetricsRecorder {
	return discardMetrics{}
}

func (discardMetrics) RecordFetch(context.Context, string, string, time.Duration)   {}
func (discardMetrics) RecordRateLimited(context.Context, string, int)               {}
func (discardMetrics) RecordFactsEmitted(context.Context, string, map[string]int64) {}
func (discardMetrics) RecordRedactions(context.Context, string, int)                {}
func (discardMetrics) RecordRetries(context.Context, string, int)                   {}
func (discardMetrics) RecordStale(context.Context, string, int)                     {}
func (discardMetrics) RecordHighCardinalityRejected(context.Context, string, int)   {}

func (s *ClaimedSource) metrics() MetricsRecorder {
	if s == nil || s.recorder == nil {
		return DiscardMetrics()
	}
	return s.recorder
}

func (s *ClaimedSource) recordFetch(ctx context.Context, target TargetConfig, statusClass string, startedAt time.Time) {
	var latency time.Duration
	if s != nil && s.now != nil {
		latency = s.now().Sub(startedAt)
	} else {
		latency = time.Since(startedAt)
	}
	if latency < 0 {
		latency = 0
	}
	s.metrics().RecordFetch(ctx, ProviderLoki, statusClass, latency)
}

func (s *ClaimedSource) recordRateLimit(ctx context.Context, target TargetConfig, failure ProviderFailure) {
	if failure.FailureClass() != FailureRateLimited {
		return
	}
	s.recordRateLimits(ctx, target, 1)
}

func (s *ClaimedSource) recordRateLimits(ctx context.Context, target TargetConfig, count int) {
	if count <= 0 {
		return
	}
	s.metrics().RecordRateLimited(ctx, ProviderLoki, count)
}

func (s *ClaimedSource) recordFacts(ctx context.Context, target TargetConfig, facts []emittedFact) {
	if len(facts) == 0 {
		return
	}
	counts := map[string]int64{}
	for _, fact := range facts {
		counts[fact.Kind]++
	}
	s.metrics().RecordFactsEmitted(ctx, ProviderLoki, counts)
}

func (s *ClaimedSource) recordRedactions(ctx context.Context, target TargetConfig, count int) {
	if count <= 0 {
		return
	}
	s.metrics().RecordRedactions(ctx, ProviderLoki, count)
}

func (s *ClaimedSource) recordRetries(ctx context.Context, target TargetConfig, count int) {
	if count <= 0 {
		return
	}
	s.metrics().RecordRetries(ctx, ProviderLoki, count)
}

func (s *ClaimedSource) recordStale(ctx context.Context, target TargetConfig, count int) {
	if count <= 0 {
		return
	}
	s.metrics().RecordStale(ctx, ProviderLoki, count)
}

func (s *ClaimedSource) recordHighCardinality(ctx context.Context, target TargetConfig, count int) {
	if count <= 0 {
		return
	}
	s.metrics().RecordHighCardinalityRejected(ctx, ProviderLoki, count)
}

func recordObservationStats(freshness string, redacted bool, result *CollectionResult) {
	if freshness == FreshnessStale {
		result.Stats.Stale++
	}
	if redacted {
		result.Stats.Redactions++
	}
}
