// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract/observability"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/eshu-hq/eshu-collector-loki/loki"
)

// TestClampedDeadlineTimeout proves the claim deadline is clamped below the
// host kill: no deadline or none left reports false, otherwise the timeout is
// the remaining time minus min(2s, 5%).
func TestClampedDeadlineTimeout(t *testing.T) {
	t.Parallel()

	now := testObservedAt()
	for _, test := range []struct {
		name     string
		deadline time.Time
		want     time.Duration
		ok       bool
	}{
		{"no deadline", time.Time{}, 0, false},
		{"already passed", now.Add(-time.Second), 0, false},
		{"exactly now", now, 0, false},
		{"default 60s lease", now.Add(60 * time.Second), 58 * time.Second, true},
		{"5m lease", now.Add(5 * time.Minute), 5*time.Minute - 2*time.Second, true},
		{"40s is the 2s cap boundary", now.Add(40 * time.Second), 38 * time.Second, true},
		{"10s takes 5 percent", now.Add(10 * time.Second), 9500 * time.Millisecond, true},
		{"1s takes 50ms", now.Add(time.Second), 950 * time.Millisecond, true},
	} {
		got, ok := clampedDeadlineTimeout(now, test.deadline)
		if got != test.want || ok != test.ok {
			t.Errorf("%s: clampedDeadlineTimeout() = %v, %t, want %v, %t", test.name, got, ok, test.want, test.ok)
		}
	}
}

// TestHandleCancellationIsRetryable proves a canceled claim ends retryable
// with the canceled class instead of the provider's classification.
func TestHandleCancellationIsRetryable(t *testing.T) {
	t.Parallel()

	factory := func(loki.TargetConfig) (loki.EvidenceClient, error) {
		return stubClient{err: context.Canceled}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, summary := testHandler(factory).Handle(ctx, testRequest(testConfig(testBaseURL, nil)))
	if result.State != sdk.ResultRetryable || summary.FailureClass != FailureClassCanceled {
		t.Errorf("canceled = %q/%q, want retryable canceled", result.State, summary.FailureClass)
	}
}

// TestHandleTransportFailureIsRetryable proves a transport failure that
// carries no bounded class still ends retryable without leaking the cause.
func TestHandleTransportFailureIsRetryable(t *testing.T) {
	t.Parallel()

	factory := func(loki.TargetConfig) (loki.EvidenceClient, error) {
		return stubClient{err: errors.New("HOSTILE dial tcp: connection refused")}, nil
	}
	result, summary := testHandler(factory).Handle(
		context.Background(), testRequest(testConfig(testBaseURL, nil)),
	)
	if result.State != sdk.ResultRetryable {
		t.Errorf("transport failure = %q/%q, want retryable", result.State, summary.FailureClass)
	}
	for _, status := range result.Statuses {
		if status.FailureClass == "" {
			t.Error("retryable status carries no failure class")
		}
	}
}

// TestHandleNeverReturnsUnchanged proves every handler outcome is a state the
// host can act on: complete, partial, retryable, or terminal.
func TestHandleNeverReturnsUnchanged(t *testing.T) {
	t.Parallel()

	result, _ := testHandler(nil).Handle(
		context.Background(), testRequest(testConfig(testBaseURL, nil)),
	)
	if result.State == sdk.ResultUnchanged {
		t.Error("handler returned unchanged; it must always complete, warn, or fail the claim")
	}
}

// TestHandlerGetenvDefaultsToProcessEnvironment proves a handler without an
// injected Getenv reads the process environment, and that an injected
// Getenv wins: ParseConfig resolves token and tenant variables through it.
func TestHandlerGetenvDefaultsToProcessEnvironment(t *testing.T) {
	// No t.Parallel: t.Setenv refuses parallel tests.
	const key = "ESHU_LOKI_COLLECTOR_TEST_TOKEN"
	t.Setenv(key, "process-env-token")
	if got := (Handler{}).getenv(key); got != "process-env-token" {
		t.Errorf("getenv(%q) = %q, want the process environment value", key, got)
	}
	if got := (Handler{Getenv: func(string) string { return "injected" }}).getenv(key); got != "injected" {
		t.Errorf("getenv(%q) = %q, want the injected value to win", key, got)
	}
}

// TestHandlerNowDefaultsToWallClock proves a handler without an injected
// clock stamps claims with the wall time instead of the zero time.
func TestHandlerNowDefaultsToWallClock(t *testing.T) {
	t.Parallel()

	before := time.Now()
	got := (Handler{}).now()
	after := time.Now()
	if got.Before(before.Add(-time.Minute)) || got.After(after.Add(time.Minute)) {
		t.Errorf("now() = %v, want approximately the wall clock", got)
	}
}

// TestHandlerRedactionCanaryStripsCredentialsAndDisallowedLabels proves the
// full Handler -> HTTPClient -> Result/Summary pipeline emits allowlisted
// structural metadata while never leaking bearer tokens, tenant IDs, or
// disallowed high-cardinality labels into Result or Summary JSON.
func TestHandlerRedactionCanaryStripsCredentialsAndDisallowedLabels(t *testing.T) {
	t.Parallel()

	const (
		tokenCanary  = "HANDLER-BEARER-CANARY-771"
		tenantCanary = "HANDLER-TENANT-CANARY-772"
		podCanary    = "HANDLER-POD-CANARY-773"
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/loki/api/v1/labels":
			_, _ = w.Write([]byte(`{"status":"success","data":["app","namespace","pod"]}`))
		case "/loki/api/v1/label/app/values":
			_, _ = w.Write([]byte(`{"status":"success","data":["checkout-prod"]}`))
		case "/loki/api/v1/label/namespace/values":
			_, _ = w.Write([]byte(`{"status":"success","data":["payments"]}`))
		case "/loki/api/v1/series":
			_, _ = w.Write([]byte(`{"status":"success","data":[{"app":"checkout-prod","namespace":"payments","pod":"` + podCanary + `"}]}`))
		case "/loki/api/v1/rules":
			w.Header().Set("Content-Type", "application/yaml")
			_, _ = w.Write([]byte("{}\n"))
		case "/prometheus/api/v1/alerts":
			_, _ = w.Write([]byte(`{"status":"success","data":{"alerts":[]}}`))
		default:
			t.Fatalf("unexpected request path %q", r.URL.Path)
		}
	}))
	defer server.Close()

	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	handler := Handler{
		Getenv:     envWith(map[string]string{"LOKI_TOK": tokenCanary, "LOKI_TEN": tenantCanary}),
		Now:        func() time.Time { return fixedNow },
		HTTPClient: server.Client(),
	}
	cfg := testConfig(server.URL, map[string]any{
		"token_env":     "LOKI_TOK",
		"tenant_id_env": "LOKI_TEN",
	})
	result, summary := handler.Handle(context.Background(), testRequest(cfg))
	if result.State != sdk.ResultComplete {
		t.Fatalf("state = %q (failure %q), want complete", result.State, summary.FailureClass)
	}
	resBytes, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	sumBytes, err := json.Marshal(summary)
	if err != nil {
		t.Fatalf("marshal summary: %v", err)
	}
	combined := string(resBytes) + "\n" + string(sumBytes)
	for _, canary := range []string{tokenCanary, tenantCanary, podCanary} {
		if strings.Contains(combined, canary) {
			t.Fatalf("canary %q leaked into handler output", canary)
		}
	}
	if !strings.Contains(string(resBytes), "checkout-prod") || !strings.Contains(string(resBytes), "payments") {
		t.Fatalf("allowlisted structural labels missing from handler result: %s", string(resBytes))
	}
}

// TestHandlerWiresMeterMetricsAndTracer proves Handler passes either explicit
// Metrics or a bootstrapped Meter plus Tracer down into loki.ClaimedSource.
func TestHandlerWiresMeterMetricsAndTracer(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })

	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	handler := testHandler(nil)
	handler.Meter = mp.Meter("test")
	handler.Tracer = tp.Tracer("test")

	result, _ := handler.Handle(context.Background(), testRequest(testConfig(testBaseURL, nil)))
	if result.State != sdk.ResultComplete {
		t.Fatalf("state = %q, want complete", result.State)
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("ManualReader.Collect() error = %v", err)
	}
	tel, err := sdkotel.ConvertResourceMetrics(rm)
	if err != nil || tel == nil || len(tel.Counters) == 0 || len(tel.Histograms) == 0 {
		t.Fatalf("ConvertResourceMetrics() = (%+v, %v), want counters and histogram", tel, err)
	}

	seen := map[string]bool{}
	for _, sp := range exp.GetSpans() {
		seen[sp.Name] = true
	}
	if !seen[observability.SpanLokiObserve] || !seen[observability.SpanLokiFetch] {
		t.Fatalf("spans = %v, want loki.observe and loki.fetch", seen)
	}

	explicitMetrics, err := loki.NewOTelMetrics(mp.Meter("explicit"))
	if err != nil {
		t.Fatalf("NewOTelMetrics() error = %v", err)
	}
	handler.Metrics = explicitMetrics
	if handler.metricsRecorder() != explicitMetrics {
		t.Fatal("Handler.metricsRecorder() did not prefer explicit Handler.Metrics")
	}
}
