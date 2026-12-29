// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"go.opentelemetry.io/otel/metric"

	collector "github.com/eshu-hq/eshu-collector-loki"
	"github.com/eshu-hq/eshu-collector-loki/loki"
)

// TestRunRedactsHostileProtocolVersionCanary proves an untrusted
// protocol_version fails closed with exit 1 and never leaks into stderr or
// stdout.
func TestRunRedactsHostileProtocolVersionCanary(t *testing.T) {
	t.Parallel()

	const canary = "HOSTILE-PROTO-CANARY-777"
	raw := strings.Replace(
		string(requestJSON(t, "https://loki.example.invalid")),
		sdk.ProtocolVersionV1Alpha1,
		canary,
		1,
	)

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), nil, strings.NewReader(raw), &stdout, &stderr, testDeps())
	if code != 1 || stdout.Len() != 0 {
		t.Fatalf("run() exit = %d stdout = %q, want exit 1 and empty stdout", code, stdout.String())
	}
	if strings.Contains(stderr.String(), canary) || strings.Contains(stdout.String(), canary) {
		t.Fatalf("hostile protocol_version canary leaked into output: stderr=%s", stderr.String())
	}
	records := decodeStderrRecords(t, stderr.Bytes())
	if records[0]["event_name"] != "collector.decode_request_failed" || records[0]["severity_text"] != "ERROR" {
		t.Fatalf("stderr record = %+v, want collector.decode_request_failed ERROR", records[0])
	}
	if errMsg, _ := records[0]["error"].(string); errMsg != "decode SDK request: unsupported protocol_version" {
		t.Fatalf("stderr error = %q, want constant redacted message", errMsg)
	}
}

// TestRunEnforcesMaxResultBytesAfterTelemetryAttachment proves max_result_bytes
// is enforced after Result.Telemetry is attached: when telemetry would push the
// payload over budget, telemetry is dropped with a bounded WARN so facts
// survive within budget, and logged result_bytes matches final stdout bytes.
func TestRunEnforcesMaxResultBytesAfterTelemetryAttachment(t *testing.T) {
	t.Parallel()

	server := lokiStub(t)
	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	makeDeps := func() deps {
		d := testDeps()
		d.now = func() time.Time { return fixedNow }
		return d
	}
	makeRequest := func(maxResultBytes int) []byte {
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
					"scope_id": "loki:tenant:synthetic-1", "instance_id": "synthetic-1",
					"base_url": server.URL, "enabled": true,
				}},
			},
		}
		if maxResultBytes > 0 {
			req.Config["limits"] = map[string]any{"max_result_bytes": maxResultBytes}
		}
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatalf("json.Marshal(req) error = %v", err)
		}
		return raw
	}

	// Baseline run to measure exact stdout bytes with and without Telemetry.
	var baseStdout, baseStderr bytes.Buffer
	if code := run(context.Background(), nil, bytes.NewReader(makeRequest(0)), &baseStdout, &baseStderr, makeDeps()); code != 0 {
		t.Fatalf("baseline run() exit = %d, stderr = %s", code, baseStderr.String())
	}
	baseResult := decodeSingleResult(t, baseStdout.Bytes())
	if baseResult.Telemetry == nil {
		t.Fatal("baseline result.Telemetry = nil, want live telemetry")
	}
	withTelemetryBytes := baseStdout.Len()
	baseRecords := decodeStderrRecords(t, baseStderr.Bytes())
	baseSummary := baseRecords[len(baseRecords)-1]
	if got := int(baseSummary["result_bytes"].(float64)); got != withTelemetryBytes {
		t.Fatalf("baseline logged result_bytes = %d, want final stdout bytes %d", got, withTelemetryBytes)
	}

	withoutTel := baseResult
	withoutTel.Telemetry = nil
	withoutTelEncoded, err := encodeResult(withoutTel)
	if err != nil {
		t.Fatalf("encodeResult(withoutTel) error = %v", err)
	}
	withoutTelemetryBytes := len(withoutTelEncoded)
	if withTelemetryBytes <= withoutTelemetryBytes {
		t.Fatalf("withTelemetryBytes=%d <= withoutTelemetryBytes=%d", withTelemetryBytes, withoutTelemetryBytes)
	}

	// Near-limit cases: facts fit, but attaching Result.Telemetry exceeds the budget.
	for name, limit := range map[string]int{
		"one byte under telemetry-included size": withTelemetryBytes - 1,
		"exact facts-only byte boundary":         withoutTelemetryBytes,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer
			code := run(context.Background(), nil, bytes.NewReader(makeRequest(limit)), &stdout, &stderr, makeDeps())
			if code != 0 {
				t.Fatalf("run() exit = %d, stderr = %s", code, stderr.String())
			}
			if stdout.Len() > limit {
				t.Fatalf("stdout len = %d exceeds max_result_bytes %d", stdout.Len(), limit)
			}
			result := decodeSingleResult(t, stdout.Bytes())
			if result.State != sdk.ResultComplete || len(result.Facts) == 0 {
				t.Fatalf("result state=%q facts=%d, want complete with surviving facts", result.State, len(result.Facts))
			}
			if result.Telemetry != nil {
				t.Fatalf("result.Telemetry = %+v, want nil when dropped to stay within budget", result.Telemetry)
			}
			if _, err := sdk.NewValidator(collector.Contract()).ValidateResult(result); err != nil {
				t.Fatalf("ValidateResult(result) error = %v", err)
			}

			records := decodeStderrRecords(t, stderr.Bytes())
			foundWarn := false
			for _, rec := range records {
				if rec["event_name"] == "collector.telemetry_dropped_over_budget" && rec["severity_text"] == "WARN" {
					foundWarn = true
					if got := int(rec["max_result_bytes"].(float64)); got != limit {
						t.Errorf("warn max_result_bytes = %d, want %d", got, limit)
					}
					if got := int(rec["result_bytes"].(float64)); got != stdout.Len() {
						t.Errorf("warn result_bytes = %d, want %d", got, stdout.Len())
					}
				}
			}
			if !foundWarn {
				t.Fatalf("stderr missing collector.telemetry_dropped_over_budget WARN: %s", stderr.String())
			}
			last := records[len(records)-1]
			if last["event_name"] != "collector.claim_completed" {
				t.Fatalf("last stderr record = %+v, want collector.claim_completed", last)
			}
			if got := int(last["result_bytes"].(float64)); got != stdout.Len() {
				t.Fatalf("logged result_bytes = %d, want final stdout bytes %d", got, stdout.Len())
			}
		})
	}
}

// TestRunLogsWarningWhenMetricsInitFails proves a metrics recorder construction
// error is logged as a canonical WARN instead of silently swallowed, and the
// claim still completes with facts intact.
func TestRunLogsWarningWhenMetricsInitFails(t *testing.T) {
	t.Parallel()

	server := lokiStub(t)
	d := testDeps()
	d.newMetrics = func(metric.Meter) (loki.MetricsRecorder, error) {
		return nil, errors.New("synthetic meter error")
	}

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), nil, bytes.NewReader(requestJSON(t, server.URL)), &stdout, &stderr, d)
	if code != 0 {
		t.Fatalf("run() exit = %d, stderr = %s", code, stderr.String())
	}
	result := decodeSingleResult(t, stdout.Bytes())
	if result.State != sdk.ResultComplete || len(result.Facts) == 0 {
		t.Fatalf("result state=%q facts=%d, want complete with facts", result.State, len(result.Facts))
	}
	records := decodeStderrRecords(t, stderr.Bytes())
	foundWarn := false
	for _, rec := range records {
		if rec["event_name"] == "collector.metrics_init_failed" && rec["severity_text"] == "WARN" {
			foundWarn = true
		}
	}
	if !foundWarn {
		t.Fatalf("stderr missing collector.metrics_init_failed WARN: %s", stderr.String())
	}
}
