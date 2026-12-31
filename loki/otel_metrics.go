// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// MetricPrefix and the instrument names below match manifest.yaml
// telemetry.metricsPrefix and core's eshu_dp_loki_* metric vocabulary.
const (
	// MetricPrefix is the component-owned Prometheus/OTel metric prefix.
	MetricPrefix = "eshu_dp_loki_"

	// MetricFetchTotal counts bounded Loki metadata fetch attempts by status class.
	MetricFetchTotal = MetricPrefix + "fetch_total"
	// MetricFetchDurationSeconds observes bounded Loki metadata fetch duration in seconds.
	MetricFetchDurationSeconds = MetricPrefix + "fetch_duration_seconds"
	// MetricRateLimitedTotal counts provider rate-limited responses.
	MetricRateLimitedTotal = MetricPrefix + "rate_limited_total"
	// MetricFactsEmittedTotal counts emitted observability facts by kind.
	MetricFactsEmittedTotal = MetricPrefix + "facts_emitted_total"
	// MetricRedactionsTotal counts metadata-only redactions applied.
	MetricRedactionsTotal = MetricPrefix + "redactions_total"
	// MetricRetriesTotal counts provider HTTP retries.
	MetricRetriesTotal = MetricPrefix + "retries_total"
	// MetricStaleTotal counts stale Loki observations.
	MetricStaleTotal = MetricPrefix + "stale_total"
	// MetricHighCardinalityRejectedTotal counts rejected high-cardinality label values.
	MetricHighCardinalityRejectedTotal = MetricPrefix + "high_cardinality_rejected_total"
)

const (
	attrProvider       = "provider"
	attrStatusClass    = "status_class"
	attrFactKind       = "fact_kind"
	labelUnknown       = "unknown"
	statusClassSuccess = "success"
)

type otelMetrics struct {
	fetchTotal       metric.Int64Counter
	fetchDuration    metric.Float64Histogram
	rateLimited      metric.Int64Counter
	factsEmitted     metric.Int64Counter
	redactions       metric.Int64Counter
	retries          metric.Int64Counter
	stale            metric.Int64Counter
	highCardRejected metric.Int64Counter
}

// NewOTelMetrics builds a MetricsRecorder backed by an OpenTelemetry Meter so
// eshu_dp_loki_* counters and histograms are recorded onto the collector's
// MeterProvider and exported in collector.Result.Telemetry. A nil meter
// returns DiscardMetrics.
func NewOTelMetrics(meter metric.Meter) (MetricsRecorder, error) {
	if meter == nil {
		return DiscardMetrics(), nil
	}
	fetchTotal, err := meter.Int64Counter(
		MetricFetchTotal,
		metric.WithDescription("Total bounded Loki metadata fetch attempts by status class."),
		metric.WithUnit("{request}"),
	)
	if err != nil {
		return nil, fmt.Errorf("create %s counter: %w", MetricFetchTotal, err)
	}
	fetchDuration, err := meter.Float64Histogram(
		MetricFetchDurationSeconds,
		metric.WithDescription("Duration of bounded Loki metadata fetches in seconds."),
		metric.WithUnit("s"),
	)
	if err != nil {
		return nil, fmt.Errorf("create %s histogram: %w", MetricFetchDurationSeconds, err)
	}
	rateLimited, err := meter.Int64Counter(
		MetricRateLimitedTotal,
		metric.WithDescription("Total Loki provider rate-limited responses."),
		metric.WithUnit("{event}"),
	)
	if err != nil {
		return nil, fmt.Errorf("create %s counter: %w", MetricRateLimitedTotal, err)
	}
	factsEmitted, err := meter.Int64Counter(
		MetricFactsEmittedTotal,
		metric.WithDescription("Total Loki observability facts emitted by kind."),
		metric.WithUnit("{fact}"),
	)
	if err != nil {
		return nil, fmt.Errorf("create %s counter: %w", MetricFactsEmittedTotal, err)
	}
	redactions, err := meter.Int64Counter(
		MetricRedactionsTotal,
		metric.WithDescription("Total Loki metadata redactions applied."),
		metric.WithUnit("{redaction}"),
	)
	if err != nil {
		return nil, fmt.Errorf("create %s counter: %w", MetricRedactionsTotal, err)
	}
	retries, err := meter.Int64Counter(
		MetricRetriesTotal,
		metric.WithDescription("Total Loki provider request retries."),
		metric.WithUnit("{retry}"),
	)
	if err != nil {
		return nil, fmt.Errorf("create %s counter: %w", MetricRetriesTotal, err)
	}
	stale, err := meter.Int64Counter(
		MetricStaleTotal,
		metric.WithDescription("Total stale Loki observations."),
		metric.WithUnit("{observation}"),
	)
	if err != nil {
		return nil, fmt.Errorf("create %s counter: %w", MetricStaleTotal, err)
	}
	highCardRejected, err := meter.Int64Counter(
		MetricHighCardinalityRejectedTotal,
		metric.WithDescription("Total rejected high-cardinality Loki label values."),
		metric.WithUnit("{label}"),
	)
	if err != nil {
		return nil, fmt.Errorf("create %s counter: %w", MetricHighCardinalityRejectedTotal, err)
	}
	return &otelMetrics{
		fetchTotal:       fetchTotal,
		fetchDuration:    fetchDuration,
		rateLimited:      rateLimited,
		factsEmitted:     factsEmitted,
		redactions:       redactions,
		retries:          retries,
		stale:            stale,
		highCardRejected: highCardRejected,
	}, nil
}

func boundedProvider(provider string) string {
	switch strings.TrimSpace(provider) {
	case ProviderLoki:
		return ProviderLoki
	default:
		return labelUnknown
	}
}

func boundedStatusClass(statusClass string) string {
	switch strings.TrimSpace(statusClass) {
	case statusClassSuccess:
		return statusClassSuccess
	case FailureRetryable:
		return FailureRetryable
	case FailureRateLimited:
		return FailureRateLimited
	case FailureAuthDenied:
		return FailureAuthDenied
	case FailureTerminal:
		return FailureTerminal
	default:
		return labelUnknown
	}
}

func boundedFactKind(kind string) (string, bool) {
	trimmed := strings.TrimSpace(kind)
	if _, ok := emittedKinds[trimmed]; ok {
		return trimmed, true
	}
	return "", false
}

func (m *otelMetrics) RecordFetch(ctx context.Context, provider string, statusClass string, latency time.Duration) {
	if latency < 0 {
		latency = 0
	}
	attrs := metric.WithAttributes(
		attribute.String(attrProvider, boundedProvider(provider)),
		attribute.String(attrStatusClass, boundedStatusClass(statusClass)),
	)
	m.fetchTotal.Add(ctx, 1, attrs)
	m.fetchDuration.Record(ctx, latency.Seconds(), attrs)
}

func (m *otelMetrics) RecordRateLimited(ctx context.Context, provider string, count int) {
	if count <= 0 {
		return
	}
	m.rateLimited.Add(ctx, int64(count), metric.WithAttributes(
		attribute.String(attrProvider, boundedProvider(provider)),
	))
}

func (m *otelMetrics) RecordFactsEmitted(ctx context.Context, provider string, counts map[string]int64) {
	if len(counts) == 0 {
		return
	}
	prov := boundedProvider(provider)
	for kind, count := range counts {
		if count <= 0 {
			continue
		}
		allowedKind, ok := boundedFactKind(kind)
		if !ok {
			continue
		}
		m.factsEmitted.Add(ctx, count, metric.WithAttributes(
			attribute.String(attrProvider, prov),
			attribute.String(attrFactKind, allowedKind),
		))
	}
}

func (m *otelMetrics) RecordRedactions(ctx context.Context, provider string, count int) {
	if count <= 0 {
		return
	}
	m.redactions.Add(ctx, int64(count), metric.WithAttributes(
		attribute.String(attrProvider, boundedProvider(provider)),
	))
}

func (m *otelMetrics) RecordRetries(ctx context.Context, provider string, count int) {
	if count <= 0 {
		return
	}
	m.retries.Add(ctx, int64(count), metric.WithAttributes(
		attribute.String(attrProvider, boundedProvider(provider)),
	))
}

func (m *otelMetrics) RecordStale(ctx context.Context, provider string, count int) {
	if count <= 0 {
		return
	}
	m.stale.Add(ctx, int64(count), metric.WithAttributes(
		attribute.String(attrProvider, boundedProvider(provider)),
	))
}

func (m *otelMetrics) RecordHighCardinalityRejected(ctx context.Context, provider string, count int) {
	if count <= 0 {
		return
	}
	m.highCardRejected.Add(ctx, int64(count), metric.WithAttributes(
		attribute.String(attrProvider, boundedProvider(provider)),
	))
}
