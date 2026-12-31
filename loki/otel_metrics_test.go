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
	recorder.RecordFetch(context.Background(), ProviderLoki, "success", time.Millisecond)
}

func TestNewOTelMetricsRecordsValidatedDeltas(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(ctx) })

	recorder, err := NewOTelMetrics(mp.Meter("test"))
	if err != nil {
		t.Fatalf("NewOTelMetrics() error = %v", err)
	}

	// Exercise defaults and guards (blank provider/status, negative latency, non-positive counts).
	recorder.RecordFetch(ctx, "", "", -5*time.Millisecond)
	recorder.RecordFetch(ctx, ProviderLoki, "success", 250*time.Millisecond)
	recorder.RecordRateLimited(ctx, ProviderLoki, 0)
	recorder.RecordRateLimited(ctx, ProviderLoki, 2)
	recorder.RecordFactsEmitted(ctx, ProviderLoki, nil)
	recorder.RecordFactsEmitted(ctx, ProviderLoki, map[string]int64{
		"":                    5,
		KindSourceInstance:    0,
		KindObservedLogSignal: 3,
		KindObservedRule:      2,
	})
	recorder.RecordRedactions(ctx, ProviderLoki, 0)
	recorder.RecordRedactions(ctx, ProviderLoki, 4)
	recorder.RecordRetries(ctx, ProviderLoki, -1)
	recorder.RecordRetries(ctx, ProviderLoki, 1)
	recorder.RecordStale(ctx, ProviderLoki, 0)
	recorder.RecordStale(ctx, ProviderLoki, 2)
	recorder.RecordHighCardinalityRejected(ctx, ProviderLoki, 0)
	recorder.RecordHighCardinalityRejected(ctx, ProviderLoki, 3)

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

func TestNewOTelMetricsEnforcesClosedLabelAllowlists(t *testing.T) {
	t.Parallel()

	const (
		hostileProvider = "HOSTILE-PROVIDER-CANARY-801"
		hostileStatus   = "HOSTILE-STATUS-CANARY-802"
		hostileFactKind = "HOSTILE-FACT-KIND-CANARY-803"
	)

	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })

	recorder, err := NewOTelMetrics(mp.Meter("test"))
	if err != nil {
		t.Fatalf("NewOTelMetrics() error = %v", err)
	}

	ctx := context.Background()
	// Hostile labels must be coerced to "unknown" (provider/status_class) or
	// skipped (fact_kind), never emitted into metric labels.
	recorder.RecordFetch(ctx, hostileProvider, hostileStatus, 10*time.Millisecond)
	recorder.RecordRateLimited(ctx, hostileProvider, 1)
	recorder.RecordRedactions(ctx, hostileProvider, 1)
	recorder.RecordRetries(ctx, hostileProvider, 1)
	recorder.RecordStale(ctx, hostileProvider, 1)
	recorder.RecordHighCardinalityRejected(ctx, hostileProvider, 1)
	recorder.RecordFactsEmitted(ctx, hostileProvider, map[string]int64{
		hostileFactKind:    9,
		KindSourceInstance: 1,
	})

	// All closed-set status_class and fact_kind values remain admitted.
	for _, sc := range []string{"success", FailureRetryable, FailureRateLimited, FailureAuthDenied, FailureTerminal} {
		recorder.RecordFetch(ctx, ProviderLoki, sc, 5*time.Millisecond)
	}
	recorder.RecordFactsEmitted(ctx, ProviderLoki, map[string]int64{
		KindSourceInstance:    1,
		KindObservedLogSignal: 1,
		KindObservedRule:      1,
		KindActiveAlert:       1,
		KindCoverageWarning:   1,
	})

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

	allowedProviders := map[string]bool{ProviderLoki: true, "unknown": true}
	allowedStatuses := map[string]bool{
		"success":          true,
		FailureRetryable:   true,
		FailureRateLimited: true,
		FailureAuthDenied:  true,
		FailureTerminal:    true,
		"unknown":          true,
	}
	seenUnknownFetch := false
	seenFactsByKind := map[string]float64{}

	for _, c := range tel.Counters {
		for k, v := range c.Labels {
			for _, canary := range []string{hostileProvider, hostileStatus, hostileFactKind} {
				if strings.Contains(k, canary) || strings.Contains(v, canary) {
					t.Fatalf("counter %q leaked hostile canary %q in label %s=%q", c.Name, canary, k, v)
				}
			}
		}
		if p := c.Labels[attrProvider]; !allowedProviders[p] {
			t.Errorf("counter %q provider = %q, not in closed allowlist", c.Name, p)
		}
		if c.Name == MetricFetchTotal {
			sc := c.Labels[attrStatusClass]
			if !allowedStatuses[sc] {
				t.Errorf("counter %q status_class = %q, not in closed allowlist", c.Name, sc)
			}
			if c.Labels[attrProvider] == "unknown" && sc == "unknown" {
				seenUnknownFetch = true
			}
		}
		if c.Name == MetricFactsEmittedTotal {
			fk := c.Labels[attrFactKind]
			if _, ok := emittedKinds[fk]; !ok {
				t.Errorf("counter %q fact_kind = %q, not in manifest emittedKinds", c.Name, fk)
			}
			seenFactsByKind[fk] += c.Value
		}
	}
	for _, h := range tel.Histograms {
		for k, v := range h.Labels {
			for _, canary := range []string{hostileProvider, hostileStatus, hostileFactKind} {
				if strings.Contains(k, canary) || strings.Contains(v, canary) {
					t.Fatalf("histogram %q leaked hostile canary %q in label %s=%q", h.Name, canary, k, v)
				}
			}
		}
		if p := h.Labels[attrProvider]; !allowedProviders[p] {
			t.Errorf("histogram %q provider = %q, not in closed allowlist", h.Name, p)
		}
		if sc := h.Labels[attrStatusClass]; !allowedStatuses[sc] {
			t.Errorf("histogram %q status_class = %q, not in closed allowlist", h.Name, sc)
		}
	}
	if !seenUnknownFetch {
		t.Fatalf("missing provider=unknown status_class=unknown series in %+v", tel.Counters)
	}
	if seenFactsByKind[KindSourceInstance] != 2 || len(seenFactsByKind) != len(emittedKinds) {
		t.Fatalf("facts_emitted_total by kind = %+v, want all 5 emittedKinds with hostile kind skipped", seenFactsByKind)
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
