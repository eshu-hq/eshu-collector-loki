// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector/transport"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
)

type metricContextKey struct{}

type ctxCapturingMeter struct {
	metricnoop.Meter
	seen map[string][]context.Context
}

func (m *ctxCapturingMeter) record(name string, ctx context.Context) {
	if m.seen == nil {
		m.seen = map[string][]context.Context{}
	}
	m.seen[name] = append(m.seen[name], ctx)
}

func (m *ctxCapturingMeter) Int64Counter(name string, _ ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	return &ctxCapturingInt64Counter{meter: m, name: name}, nil
}

func (m *ctxCapturingMeter) Float64Histogram(name string, _ ...metric.Float64HistogramOption) (metric.Float64Histogram, error) {
	return &ctxCapturingFloat64Histogram{meter: m, name: name}, nil
}

type ctxCapturingInt64Counter struct {
	metricnoop.Int64Counter
	meter *ctxCapturingMeter
	name  string
}

func (c *ctxCapturingInt64Counter) Add(ctx context.Context, _ int64, _ ...metric.AddOption) {
	c.meter.record(c.name, ctx)
}

type ctxCapturingFloat64Histogram struct {
	metricnoop.Float64Histogram
	meter *ctxCapturingMeter
	name  string
}

func (h *ctxCapturingFloat64Histogram) Record(ctx context.Context, _ float64, _ ...metric.RecordOption) {
	h.meter.record(h.name, ctx)
}

func TestNewOTelMetricsPropagatesCallerContext(t *testing.T) {
	t.Parallel()

	t.Run("all instruments receive caller context", func(t *testing.T) {
		t.Parallel()

		meter := &ctxCapturingMeter{}
		recorder, err := NewOTelMetrics(meter)
		if err != nil {
			t.Fatalf("NewOTelMetrics() error = %v", err)
		}

		const marker = "direct-caller-ctx"
		ctx := context.WithValue(context.Background(), metricContextKey{}, marker)

		recorder.RecordFetch(ctx, ProviderLoki, statusClassSuccess, 10*time.Millisecond)
		recorder.RecordRateLimited(ctx, ProviderLoki, 1)
		recorder.RecordFactsEmitted(ctx, ProviderLoki, map[string]int64{KindSourceInstance: 1})
		recorder.RecordRedactions(ctx, ProviderLoki, 1)
		recorder.RecordRetries(ctx, ProviderLoki, 1)
		recorder.RecordStale(ctx, ProviderLoki, 1)
		recorder.RecordHighCardinalityRejected(ctx, ProviderLoki, 1)

		wantInstruments := []string{
			MetricFetchTotal,
			MetricFetchDurationSeconds,
			MetricRateLimitedTotal,
			MetricFactsEmittedTotal,
			MetricRedactionsTotal,
			MetricRetriesTotal,
			MetricStaleTotal,
			MetricHighCardinalityRejectedTotal,
		}
		for _, name := range wantInstruments {
			ctxs := meter.seen[name]
			if len(ctxs) != 1 {
				t.Fatalf("instrument %q recordings = %d, want 1", name, len(ctxs))
			}
			if got := ctxs[0].Value(metricContextKey{}); got != marker {
				t.Errorf("instrument %q ctx value = %v, want %q", name, got, marker)
			}
		}
	})

	t.Run("Collect propagates caller context on success and failure", func(t *testing.T) {
		t.Parallel()

		fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		for _, tc := range []struct {
			name            string
			client          EvidenceClient
			wantErr         bool
			wantInstruments []string
		}{
			{
				name: "success",
				client: &stubEvidenceClient{result: func() CollectionResult {
					snap := stubSnapshot()
					snap.Stats.Redactions = 1
					snap.Stats.RateLimits = 1
					snap.Stats.Retries = 1
					snap.Stats.Stale = 1
					snap.Stats.HighCardinalityRejected = 1
					return snap
				}()},
				wantInstruments: []string{
					MetricFetchTotal,
					MetricFetchDurationSeconds,
					MetricRateLimitedTotal,
					MetricFactsEmittedTotal,
					MetricRedactionsTotal,
					MetricRetriesTotal,
					MetricStaleTotal,
					MetricHighCardinalityRejectedTotal,
				},
			},
			{
				name: "failure",
				client: &stubEvidenceClient{
					result: CollectionResult{Stats: CollectionStats{Retries: 1}},
					err:    transport.NewProviderFailure("loki", transport.FailureRateLimited, false, errors.New("throttled")),
				},
				wantErr: true,
				wantInstruments: []string{
					MetricFetchTotal,
					MetricFetchDurationSeconds,
					MetricRateLimitedTotal,
					MetricRetriesTotal,
				},
			},
		} {
			meter := &ctxCapturingMeter{}
			recorder, err := NewOTelMetrics(meter)
			if err != nil {
				t.Fatalf("%s: NewOTelMetrics() error = %v", tc.name, err)
			}
			source, err := NewClaimedSource(SourceConfig{
				CollectorInstanceID: "collector-loki-parity",
				Targets: []TargetConfig{{
					ScopeID:    "loki:tenant:prod",
					InstanceID: "loki-prod",
					BaseURL:    "https://loki.example.test",
					Enabled:    true,
				}},
				ClientFactory: func(TargetConfig) (EvidenceClient, error) { return tc.client, nil },
				Now:           func() time.Time { return fixedNow },
				Metrics:       recorder,
			})
			if err != nil {
				t.Fatalf("%s: NewClaimedSource() error = %v", tc.name, err)
			}
			marker := "collect-" + tc.name
			ctx := context.WithValue(context.Background(), metricContextKey{}, marker)
			_, err = source.Collect(ctx, testClaim(), testGrantAt(fixedNow))
			if (err != nil) != tc.wantErr {
				t.Fatalf("%s: Collect() error = %v, wantErr %v", tc.name, err, tc.wantErr)
			}
			for _, name := range tc.wantInstruments {
				ctxs := meter.seen[name]
				if len(ctxs) == 0 {
					t.Errorf("%s: instrument %q recorded 0 times, want >= 1", tc.name, name)
					continue
				}
				for i, gotCtx := range ctxs {
					if got := gotCtx.Value(metricContextKey{}); got != marker {
						t.Errorf("%s: instrument %q call %d ctx value = %v, want %q", tc.name, name, i, got, marker)
					}
				}
			}
		}
	})
}
