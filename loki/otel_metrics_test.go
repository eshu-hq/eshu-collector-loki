// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package loki

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/transport"
	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract/observability"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestNewOTelMetricsNilReturnsDiscard(t *testing.T) {
	t.Parallel()

	recorder, err := NewOTelMetrics(nil)
	if err != nil {
		t.Fatalf("NewOTelMetrics(nil) error = %v", err)
	}
	if recorder == nil {
		t.Fatal("NewOTelMetrics(nil) = nil, want DiscardMetrics")
	}
	recorder.RecordFetch(ProviderLoki, "success", time.Millisecond)
}

func TestNewOTelMetricsRecordsValidatedDeltas(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })

	recorder, err := NewOTelMetrics(mp.Meter("test"))
	if err != nil {
		t.Fatalf("NewOTelMetrics() error = %v", err)
	}

	// Exercise defaults and guards (blank provider/status, negative latency, non-positive counts).
	recorder.RecordFetch("", "", -5*time.Millisecond)
	recorder.RecordFetch(ProviderLoki, "success", 250*time.Millisecond)
	recorder.RecordRateLimited(ProviderLoki, 0)
	recorder.RecordRateLimited(ProviderLoki, 2)
	recorder.RecordFactsEmitted(ProviderLoki, nil)
	recorder.RecordFactsEmitted(ProviderLoki, map[string]int64{
		"":                    5,
		KindSourceInstance:    0,
		KindObservedLogSignal: 3,
		KindObservedRule:      2,
	})
	recorder.RecordRedactions(ProviderLoki, 0)
	recorder.RecordRedactions(ProviderLoki, 4)
	recorder.RecordRetries(ProviderLoki, -1)
	recorder.RecordRetries(ProviderLoki, 1)
	recorder.RecordStale(ProviderLoki, 0)
	recorder.RecordStale(ProviderLoki, 2)
	recorder.RecordHighCardinalityRejected(ProviderLoki, 0)
	recorder.RecordHighCardinalityRejected(ProviderLoki, 3)

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("ManualReader.Collect() error = %v", err)
	}
	tel, err := sdkotel.ConvertResourceMetrics(rm)
	if err != nil {
		t.Fatalf("ConvertResourceMetrics() error = %v", err)
	}
	if tel == nil {
		t.Fatal("ConvertResourceMetrics() = nil, want telemetry deltas")
	}
	if err := tel.Validate(); err != nil {
		t.Fatalf("Telemetry.Validate() error = %v", err)
	}

	gotCounters := map[string]float64{}
	for _, c := range tel.Counters {
		if !strings.HasPrefix(c.Name, MetricPrefix) {
			t.Errorf("counter %q does not start with %q", c.Name, MetricPrefix)
		}
		gotCounters[c.Name] += c.Value
	}
	wantCounters := map[string]float64{
		MetricFetchTotal:                   2,
		MetricRateLimitedTotal:             2,
		MetricFactsEmittedTotal:            5,
		MetricRedactionsTotal:              4,
		MetricRetriesTotal:                 1,
		MetricStaleTotal:                   2,
		MetricHighCardinalityRejectedTotal: 3,
	}
	for name, want := range wantCounters {
		if gotCounters[name] != want {
			t.Errorf("counter %q = %v, want %v", name, gotCounters[name], want)
		}
	}
	if len(tel.Histograms) != 2 {
		t.Fatalf("histograms = %+v, want 2 status_class series for %s", tel.Histograms, MetricFetchDurationSeconds)
	}
}

func TestClaimedSourceEmitsObserveAndFetchSpans(t *testing.T) {
	t.Parallel()

	t.Run("success", func(t *testing.T) {
		t.Parallel()

		exp := tracetest.NewInMemoryExporter()
		tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
		t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

		source, err := NewClaimedSource(SourceConfig{
			CollectorInstanceID: "collector-loki-parity",
			Targets: []TargetConfig{{
				ScopeID:    "loki:tenant:prod",
				InstanceID: "loki-prod",
				BaseURL:    "https://loki.example.test",
				Enabled:    true,
			}},
			ClientFactory: func(TargetConfig) (EvidenceClient, error) {
				return &stubEvidenceClient{result: stubSnapshot()}, nil
			},
			Now:    func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) },
			Tracer: tp.Tracer("test"),
		})
		if err != nil {
			t.Fatalf("NewClaimedSource() error = %v", err)
		}
		if _, err := source.Collect(context.Background(), testClaim(), testGrantAt(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))); err != nil {
			t.Fatalf("Collect() error = %v", err)
		}

		spans := map[string]tracetest.SpanStub{}
		for _, sp := range exp.GetSpans() {
			spans[sp.Name] = sp
		}
		obs, okObs := spans[observability.SpanLokiObserve]
		fetch, okFetch := spans[observability.SpanLokiFetch]
		if !okObs || !okFetch {
			t.Fatalf("spans = %v, want %q and %q", spans, observability.SpanLokiObserve, observability.SpanLokiFetch)
		}
		if obs.Status.Code != codes.Ok || fetch.Status.Code != codes.Ok {
			t.Fatalf("statuses = obs:%v fetch:%v, want Ok", obs.Status, fetch.Status)
		}
		if fetch.Parent.SpanID() != obs.SpanContext.SpanID() {
			t.Fatalf("loki.fetch parent = %s, want loki.observe %s", fetch.Parent.SpanID(), obs.SpanContext.SpanID())
		}
	})

	t.Run("provider failure records error spans without raw error text", func(t *testing.T) {
		t.Parallel()

		exp := tracetest.NewInMemoryExporter()
		tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
		t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

		source, err := NewClaimedSource(SourceConfig{
			CollectorInstanceID: "collector-loki-parity",
			Targets: []TargetConfig{{
				ScopeID:    "loki:tenant:prod",
				InstanceID: "loki-prod",
				BaseURL:    "https://loki.example.test",
				Enabled:    true,
			}},
			ClientFactory: func(TargetConfig) (EvidenceClient, error) {
				return &stubEvidenceClient{
					err: transport.NewProviderFailure("loki", transport.FailureRateLimited, false, errors.New("SECRET-PROVIDER-BODY")).WithOperation("list_labels"),
				}, nil
			},
			Now:    func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) },
			Tracer: tp.Tracer("test"),
		})
		if err != nil {
			t.Fatalf("NewClaimedSource() error = %v", err)
		}
		if _, err := source.Collect(context.Background(), testClaim(), testGrantAt(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))); err == nil {
			t.Fatal("Collect() error = nil, want provider failure")
		}

		for _, sp := range exp.GetSpans() {
			if sp.Status.Code != codes.Error || sp.Status.Description != FailureRateLimited {
				t.Errorf("span %q status = %v, want Error/%s", sp.Name, sp.Status, FailureRateLimited)
			}
			if strings.Contains(sp.Status.Description, "SECRET-PROVIDER-BODY") {
				t.Errorf("span %q leaked raw provider error", sp.Name)
			}
		}
	})

	t.Run("nil source spanTracer falls back safely", func(t *testing.T) {
		t.Parallel()

		var nilSource *ClaimedSource
		if nilSource.spanTracer() == nil {
			t.Fatal("nilSource.spanTracer() = nil, want noop tracer")
		}
	})

	t.Run("claim validation failure closes observe span with error", func(t *testing.T) {
		t.Parallel()

		exp := tracetest.NewInMemoryExporter()
		tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
		t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

		source := testSource(t, &stubEvidenceClient{result: stubSnapshot()})
		source.tracer = tp.Tracer("test")
		badClaim := testClaim()
		badClaim.Scope.ID = "loki:tenant:missing"
		if _, err := source.Collect(context.Background(), badClaim, testGrantAt(time.Now().UTC())); err == nil {
			t.Fatal("Collect(missing scope) = nil, want error")
		}
		if got := exp.GetSpans(); len(got) != 1 || got[0].Name != observability.SpanLokiObserve || got[0].Status.Code != codes.Error {
			t.Fatalf("spans = %+v, want single Error loki.observe span", got)
		}
		var _ collector.Result
	})
}
