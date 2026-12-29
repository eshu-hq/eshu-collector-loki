// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract"
	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract/observability"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	collector "github.com/eshu-hq/eshu-collector-loki"
	"github.com/eshu-hq/eshu-collector-loki/loki"
)

func decodeSingleResult(t *testing.T, stdout []byte) sdk.Result {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(stdout))
	dec.DisallowUnknownFields()
	var result sdk.Result
	if err := dec.Decode(&result); err != nil {
		t.Fatalf("stdout is not a valid collector.Result JSON: %v\nstdout=%s", err, string(stdout))
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Fatalf("stdout contains trailing output after collector.Result: extra=%v err=%v", extra, err)
	}
	return result
}

func decodeStderrRecords(t *testing.T, stderr []byte) []map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(string(stderr)), "\n")
	if len(lines) == 0 || (len(lines) == 1 && lines[0] == "") {
		t.Fatal("stderr produced no canonical JSON log lines")
	}
	records := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("stderr line is not valid JSON: %v\nline=%q", err, line)
		}
		records = append(records, rec)
	}
	return records
}

// TestRunExportsLiveLokiTelemetryDeltas proves a full CLI invocation records
// live eshu_dp_loki_* counters and histograms into Result.Telemetry while
// keeping stdout pure JSON collector.Result.
func TestRunExportsLiveLokiTelemetryDeltas(t *testing.T) {
	t.Parallel()

	var labelAttempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loki/api/v1/labels":
			if labelAttempts.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"success","data":["app","pod"]}`))
		case "/loki/api/v1/label/app/values":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"success","data":["v1","v2","v3"]}`))
		case "/loki/api/v1/series":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"success","data":[{"app":"checkout","pod":"secret-pod-123"}]}`))
		case "/loki/api/v1/rules":
			w.Header().Set("Content-Type", "application/yaml")
			_, _ = w.Write([]byte("ns:\n  - name: grp\n    lastEvaluation: \"2020-01-01T00:00:00Z\"\n    rules:\n      - alert: StaleAlert\n        expr: 'rate({app=\"checkout\"}[5m]) > 0'\n        lastEvaluation: \"2020-01-01T00:00:00Z\"\n"))
		case "/prometheus/api/v1/alerts":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"success","data":{"alerts":[]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	req := collector.Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim: sdk.Claim{
			ComponentID: collector.ComponentID, InstanceID: "loki-primary",
			CollectorKind: collector.CollectorKind, SourceSystem: collector.SourceSystem,
			Scope:       sdk.Scope{ID: "loki:tenant:synthetic-1", Kind: collector.ScopeKind},
			SourceRunID: "run-1", GenerationID: "generation-1", WorkItemID: "work-1",
			FencingToken: "7", Attempt: 1,
			Deadline:     time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC),
			ConfigHandle: "component-config:loki",
		},
		Contract: collector.Contract(),
		Config: map[string]any{
			"targets": []any{map[string]any{
				"scope_id":                   "loki:tenant:synthetic-1",
				"instance_id":                "synthetic-1",
				"base_url":                   server.URL,
				"enabled":                    true,
				"allowed_labels":             []any{"app"},
				"label_value_names":          []any{"app"},
				"max_label_values_per_label": 2,
				"stale_after":                "1h",
			}},
		},
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("json.Marshal(req) error = %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"--sdk-stdio"}, bytes.NewReader(raw), &stdout, &stderr, testDeps())
	if code != 0 {
		t.Fatalf("run() exit = %d, stderr = %s", code, stderr.String())
	}

	result := decodeSingleResult(t, stdout.Bytes())
	if _, err := sdk.NewValidator(collector.Contract()).ValidateResult(result); err != nil {
		t.Fatalf("ValidateResult(result) error = %v", err)
	}
	if result.Telemetry == nil {
		t.Fatal("result.Telemetry = nil, want live eshu_dp_loki_* metrics")
	}

	counterNames := map[string]float64{}
	for _, c := range result.Telemetry.Counters {
		if !strings.HasPrefix(c.Name, collector.MetricsPrefix) {
			t.Errorf("counter %q does not start with %q", c.Name, collector.MetricsPrefix)
		}
		counterNames[c.Name] += c.Value
	}
	for _, want := range []string{
		loki.MetricFetchTotal,
		loki.MetricFactsEmittedTotal,
		loki.MetricRedactionsTotal,
		loki.MetricRetriesTotal,
		loki.MetricRateLimitedTotal,
		loki.MetricStaleTotal,
		loki.MetricHighCardinalityRejectedTotal,
	} {
		if counterNames[want] <= 0 {
			t.Errorf("counter %q = %v, want > 0 (all counters: %+v)", want, counterNames[want], result.Telemetry.Counters)
		}
	}

	foundDuration := false
	for _, h := range result.Telemetry.Histograms {
		if !strings.HasPrefix(h.Name, collector.MetricsPrefix) {
			t.Errorf("histogram %q does not start with %q", h.Name, collector.MetricsPrefix)
		}
		if h.Name == loki.MetricFetchDurationSeconds && h.Count == 1 && h.Labels["status_class"] == "success" {
			foundDuration = true
		}
	}
	if !foundDuration {
		t.Fatalf("histograms = %+v, want %s with count=1 status_class=success", result.Telemetry.Histograms, loki.MetricFetchDurationSeconds)
	}
}

// TestRunCorrelatesW3CTraceparentFromRequest proves req.TraceContext is
// extracted by BootstrapCollector and correlated across canonical stderr JSON
// logs and collector.claimed_run / loki.observe / loki.fetch spans without
// leaking secrets or URLs.
func TestRunCorrelatesW3CTraceparentFromRequest(t *testing.T) {
	t.Parallel()

	const (
		wantTraceID  = "4bf92f3577b34da6a3ce929d0e0e4736"
		parentSpanID = "00f067aa0ba902b7"
		tokenCanary  = "TRACE-TOKEN-CANARY-991"
		tenantCanary = "TRACE-TENANT-CANARY-992"
	)

	server := lokiStub(t)
	req := collector.Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim: sdk.Claim{
			ComponentID: collector.ComponentID, InstanceID: "loki-primary",
			CollectorKind: collector.CollectorKind, SourceSystem: collector.SourceSystem,
			Scope:       sdk.Scope{ID: "loki:tenant:synthetic-1", Kind: collector.ScopeKind},
			SourceRunID: "run-1", GenerationID: "generation-1", WorkItemID: "work-1",
			FencingToken: "7", Attempt: 1,
			Deadline:     time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC),
			ConfigHandle: "component-config:loki",
		},
		Contract: collector.Contract(),
		Config: map[string]any{
			"targets": []any{map[string]any{
				"scope_id":      "loki:tenant:synthetic-1",
				"instance_id":   "synthetic-1",
				"base_url":      server.URL,
				"token_env":     "LOKI_TRACE_TOKEN",
				"tenant_id_env": "LOKI_TRACE_TENANT",
				"enabled":       true,
			}},
		},
		TraceContext: &sdk.TraceContext{
			Traceparent: "00-" + wantTraceID + "-" + parentSpanID + "-01",
			Tracestate:  "eshu=1",
		},
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("json.Marshal(req) error = %v", err)
	}

	spanRec := tracetest.NewSpanRecorder()
	d := testDeps()
	d.spanProcessor = spanRec
	d.getenv = func(k string) string {
		switch k {
		case "LOKI_TRACE_TOKEN":
			return tokenCanary
		case "LOKI_TRACE_TENANT":
			return tenantCanary
		default:
			return ""
		}
	}

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), nil, bytes.NewReader(raw), &stdout, &stderr, d)
	if code != 0 {
		t.Fatalf("run() exit = %d, stderr = %s", code, stderr.String())
	}

	_ = decodeSingleResult(t, stdout.Bytes())
	records := decodeStderrRecords(t, stderr.Bytes())
	claimRec := records[len(records)-1]
	if claimRec["trace_id"] != wantTraceID {
		t.Fatalf("stderr trace_id = %v, want %s (record=%+v)", claimRec["trace_id"], wantTraceID, claimRec)
	}
	if claimRec["span_id"] == "" || claimRec["span_id"] == parentSpanID {
		t.Fatalf("stderr span_id = %v, want child span distinct from parent %s", claimRec["span_id"], parentSpanID)
	}
	if claimRec["severity_text"] != "INFO" || claimRec["severity_number"] != float64(9) {
		t.Fatalf("stderr severity = %v/%v, want INFO/9", claimRec["severity_text"], claimRec["severity_number"])
	}

	spansByName := map[string]tracetest.SpanStub{}
	for _, sp := range tracetest.SpanStubsFromReadOnlySpans(spanRec.Ended()) {
		spansByName[sp.Name] = sp
		if sp.SpanContext.TraceID().String() != wantTraceID {
			t.Errorf("span %q trace_id = %s, want %s", sp.Name, sp.SpanContext.TraceID(), wantTraceID)
		}
		if sp.Status.Code != codes.Ok {
			t.Errorf("span %q status = %v, want Ok", sp.Name, sp.Status)
		}
		for _, attr := range sp.Attributes {
			val := attr.Value.String()
			for _, secret := range []string{tokenCanary, tenantCanary, server.URL} {
				if strings.Contains(val, secret) {
					t.Errorf("span %q attr %s leaked %q", sp.Name, attr.Key, secret)
				}
			}
		}
	}
	claimed, okClaim := spansByName[telemetrycontract.SpanCollectorClaimedRun]
	observe, okObserve := spansByName[observability.SpanLokiObserve]
	fetch, okFetch := spansByName[observability.SpanLokiFetch]
	if !okClaim || !okObserve || !okFetch {
		t.Fatalf("spans = %v, want %q, %q, and %q", spansByName, telemetrycontract.SpanCollectorClaimedRun, observability.SpanLokiObserve, observability.SpanLokiFetch)
	}
	if claimed.Parent.SpanID().String() != parentSpanID {
		t.Errorf("claimed_run parent = %s, want %s", claimed.Parent.SpanID(), parentSpanID)
	}
	if observe.Parent.SpanID() != claimed.SpanContext.SpanID() {
		t.Errorf("loki.observe parent = %s, want claimed_run %s", observe.Parent.SpanID(), claimed.SpanContext.SpanID())
	}
	if fetch.Parent.SpanID() != observe.SpanContext.SpanID() {
		t.Errorf("loki.fetch parent = %s, want loki.observe %s", fetch.Parent.SpanID(), observe.SpanContext.SpanID())
	}
	for _, secret := range []string{tokenCanary, tenantCanary} {
		if strings.Contains(stderr.String(), secret) || strings.Contains(stdout.String(), secret) {
			t.Fatalf("process output leaked %q", secret)
		}
	}
	if strings.Contains(stderr.String(), server.URL) {
		t.Fatalf("stderr leaked base URL %q: %s", server.URL, stderr.String())
	}
}

// TestRunCorrelatesW3CTraceparentFromEnvFallback proves TRACEPARENT/TRACESTATE
// environment variables correlate stderr JSON logs and emitted spans when
// request.trace_context is absent.
func TestRunCorrelatesW3CTraceparentFromEnvFallback(t *testing.T) {
	// No t.Parallel: t.Setenv mutates process env.
	const (
		wantTraceID  = "11111111111111111111111111111111"
		parentSpanID = "2222222222222222"
	)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("TRACEPARENT", "00-"+wantTraceID+"-"+parentSpanID+"-01")
	t.Setenv("TRACESTATE", "vendor=env")

	server := lokiStub(t)
	spanRec := tracetest.NewSpanRecorder()
	d := testDeps()
	d.spanProcessor = spanRec

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), nil, bytes.NewReader(requestJSON(t, server.URL)), &stdout, &stderr, d)
	if code != 0 {
		t.Fatalf("run() exit = %d, stderr = %s", code, stderr.String())
	}

	_ = decodeSingleResult(t, stdout.Bytes())
	records := decodeStderrRecords(t, stderr.Bytes())
	claimRec := records[len(records)-1]
	if claimRec["trace_id"] != wantTraceID {
		t.Fatalf("stderr env-fallback trace_id = %v, want %s", claimRec["trace_id"], wantTraceID)
	}
	ended := tracetest.SpanStubsFromReadOnlySpans(spanRec.Ended())
	if len(ended) < 3 {
		t.Fatalf("ended spans = %d, want at least 3 (%+v)", len(ended), ended)
	}
	for _, sp := range ended {
		if sp.SpanContext.TraceID().String() != wantTraceID {
			t.Errorf("span %q trace_id = %s, want %s", sp.Name, sp.SpanContext.TraceID(), wantTraceID)
		}
	}
}

// TestRunRecordsErrorSpansAndTelemetryOnProviderFailure proves provider
// failures record bounded error status on spans and status_class telemetry
// deltas while still writing only a valid JSON Result to stdout.
func TestRunRecordsErrorSpansAndTelemetryOnProviderFailure(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)

	spanRec := tracetest.NewSpanRecorder()
	d := testDeps()
	d.spanProcessor = spanRec

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), nil, bytes.NewReader(requestJSON(t, server.URL)), &stdout, &stderr, d)
	if code != 0 {
		t.Fatalf("run() exit = %d, want 0 (stderr=%s)", code, stderr.String())
	}
	result := decodeSingleResult(t, stdout.Bytes())
	if result.State != sdk.ResultRetryable {
		t.Fatalf("result.State = %q, want retryable", result.State)
	}
	if result.Telemetry == nil || len(result.Telemetry.Counters) == 0 {
		t.Fatalf("result.Telemetry = %+v, want retryable fetch metrics", result.Telemetry)
	}
	foundRetryableFetch := false
	for _, c := range result.Telemetry.Counters {
		if c.Name == loki.MetricFetchTotal && c.Labels["status_class"] == "retryable" {
			foundRetryableFetch = true
		}
	}
	if !foundRetryableFetch {
		t.Fatalf("counters = %+v, want %s with status_class=retryable", result.Telemetry.Counters, loki.MetricFetchTotal)
	}
	ended := tracetest.SpanStubsFromReadOnlySpans(spanRec.Ended())
	if len(ended) < 3 {
		t.Fatalf("ended spans = %d, want at least 3", len(ended))
	}
	for _, sp := range ended {
		if sp.Status.Code != codes.Error || sp.Status.Description != "retryable" {
			t.Errorf("span %q status = %v, want Error/retryable", sp.Name, sp.Status)
		}
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("broken pipe")
}

// TestRunLogsCanonicalErrorOnStdoutWriteFailure proves an I/O failure on
// stdout exits 1 and emits a canonical JSON error record on stderr.
func TestRunLogsCanonicalErrorOnStdoutWriteFailure(t *testing.T) {
	t.Parallel()

	server := lokiStub(t)
	var stderr bytes.Buffer
	code := run(context.Background(), nil, bytes.NewReader(requestJSON(t, server.URL)), failingWriter{}, &stderr, testDeps())
	if code != 1 {
		t.Fatalf("run() exit = %d, want 1", code)
	}
	records := decodeStderrRecords(t, stderr.Bytes())
	last := records[len(records)-1]
	if last["event_name"] != "collector.result_write_failed" || last["severity_text"] != "ERROR" {
		t.Fatalf("stderr error record = %+v, want collector.result_write_failed ERROR", last)
	}
}

// TestRunLogsCanonicalErrorOnInvalidOTLPConfig proves an invalid OTLP
// bootstrap environment fails closed with exit 1 and a canonical stderr log.
func TestRunLogsCanonicalErrorOnInvalidOTLPConfig(t *testing.T) {
	// No t.Parallel: t.Setenv mutates process env.
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:4318")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "bogus-proto")

	server := lokiStub(t)
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), nil, bytes.NewReader(requestJSON(t, server.URL)), &stdout, &stderr, testDeps())
	if code != 1 || stdout.Len() != 0 {
		t.Fatalf("run() exit = %d stdout = %q, want exit 1 and empty stdout", code, stdout.String())
	}
	records := decodeStderrRecords(t, stderr.Bytes())
	if records[0]["event_name"] != "collector.telemetry_bootstrap_failed" {
		t.Fatalf("stderr record = %+v, want collector.telemetry_bootstrap_failed", records[0])
	}
}
