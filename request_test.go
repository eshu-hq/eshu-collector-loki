// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
)

// TestDecodeRequestRoundTripsTheHostDocument proves a Request the host would
// write decodes back to the same claim and config.
func TestDecodeRequestRoundTripsTheHostDocument(t *testing.T) {
	t.Parallel()

	want := testRequest(testConfig("https://loki.example.invalid", map[string]any{"resource_limit": 25}))
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("json.Marshal(request) error = %v", err)
	}
	got, err := DecodeRequest(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("DecodeRequest() error = %v", err)
	}
	if !reflect.DeepEqual(got.Claim, want.Claim) || got.ProtocolVersion != want.ProtocolVersion {
		t.Fatalf("claim = %+v, want %+v", got.Claim, want.Claim)
	}
	targets, ok := got.Config["targets"].([]any)
	if !ok || len(targets) != 1 {
		t.Fatalf("config targets = %v, want one target", got.Config["targets"])
	}
	target, ok := targets[0].(map[string]any)
	if !ok || target["resource_limit"] != float64(25) {
		t.Fatalf("config target = %v, want resource_limit 25", targets[0])
	}
}

// TestDecodeRequestRejectsHostileDocuments proves unknown fields, trailing
// values, oversized input, and protocol skew are refused without echoing the
// input.
func TestDecodeRequestRejectsHostileDocuments(t *testing.T) {
	t.Parallel()

	valid, _ := json.Marshal(testRequest(testConfig("https://loki.example.invalid", nil)))
	tests := map[string]string{
		"unknown top-level field": strings.Replace(string(valid), `{"protocol_version"`, `{"extra":"HOSTILE-VALUE","protocol_version"`, 1),
		"trailing value":          string(valid) + " {}",
		"trailing garbage":        string(valid) + " HOSTILE-VALUE",
		"truncated":               string(valid)[:len(valid)/2],
		"wrong protocol":          strings.Replace(string(valid), "collector-sdk/v1alpha1", "collector-sdk/v2", 1),
		"missing protocol":        `{"claim":{}}`,
		"oversized":               `{"protocol_version":"` + strings.Repeat("x", maxRequestBytes) + `"}`,
		"wrong type":              `{"protocol_version":"collector-sdk/v1alpha1","claim":"HOSTILE-VALUE"}`,
	}
	for name, input := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := DecodeRequest(strings.NewReader(input))
			if err == nil {
				t.Fatal("DecodeRequest() error = nil, want a rejection")
			}
			if strings.Contains(err.Error(), "HOSTILE-VALUE") {
				t.Fatalf("error echoes input: %v", err)
			}
		})
	}
}

// TestDecodeRequestKeepsCauseOnTheChain proves the redacted decode message still
// lets a caller match the underlying JSON error type with errors.As.
func TestDecodeRequestKeepsCauseOnTheChain(t *testing.T) {
	t.Parallel()

	_, err := DecodeRequest(strings.NewReader(`{"protocol_version":42}`))
	var typeErr *json.UnmarshalTypeError
	if !errors.As(err, &typeErr) {
		t.Fatalf("DecodeRequest() error = %v, want *json.UnmarshalTypeError on the chain", err)
	}
	_, err = DecodeRequest(strings.NewReader(`{"protocol_version":`))
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("DecodeRequest() truncated error = %v, want io.ErrUnexpectedEOF on the chain", err)
	}
}

// TestDecodeRequestTraceContextRoundTripAndValidation proves valid W3C
// trace_context fields decode cleanly and malformed trace_context values fail
// closed without echoing untrusted input.
func TestDecodeRequestTraceContextRoundTripAndValidation(t *testing.T) {
	t.Parallel()

	want := testRequest(testConfig("https://loki.example.invalid", nil))
	want.TraceContext = &sdk.TraceContext{
		Traceparent: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		Tracestate:  "eshu=1",
	}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("json.Marshal(request) error = %v", err)
	}
	got, err := DecodeRequest(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("DecodeRequest() error = %v", err)
	}
	if !reflect.DeepEqual(got.TraceContext, want.TraceContext) {
		t.Fatalf("TraceContext = %+v, want %+v", got.TraceContext, want.TraceContext)
	}
	if !reflect.DeepEqual(got.SDKRequest().TraceContext, want.TraceContext) {
		t.Fatalf("SDKRequest().TraceContext = %+v, want %+v", got.SDKRequest().TraceContext, want.TraceContext)
	}

	invalid := testRequest(testConfig("https://loki.example.invalid", nil))
	invalid.TraceContext = &sdk.TraceContext{Traceparent: "HOSTILE-BAD-TRACEPARENT"}
	badRaw, _ := json.Marshal(invalid)
	_, err = DecodeRequest(strings.NewReader(string(badRaw)))
	if err == nil {
		t.Fatal("DecodeRequest(bad traceparent) error = nil, want rejection")
	}
	if strings.Contains(err.Error(), "HOSTILE-BAD-TRACEPARENT") {
		t.Fatalf("error echoes trace_context input: %v", err)
	}
}

// TestDecodeRequestRedactsHostileProtocolVersion proves an unsupported
// protocol_version fails closed with a constant redacted message while keeping
// the underlying RequireProtocol cause on the error chain.
func TestDecodeRequestRedactsHostileProtocolVersion(t *testing.T) {
	t.Parallel()

	const canary = "HOSTILE-PROTO-CANARY-777"
	req := testRequest(testConfig("https://loki.example.invalid", nil))
	req.ProtocolVersion = canary
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("json.Marshal(request) error = %v", err)
	}

	_, err = DecodeRequest(strings.NewReader(string(raw)))
	if err == nil {
		t.Fatal("DecodeRequest(hostile protocol_version) error = nil, want rejection")
	}
	if strings.Contains(err.Error(), canary) {
		t.Fatalf("error echoes hostile protocol_version: %v", err)
	}
	if got, want := err.Error(), "decode SDK request: unsupported protocol_version"; got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
	var redacted redactedError
	if !errors.As(err, &redacted) || redacted.Unwrap() == nil {
		t.Fatalf("error chain = %v, want redactedError preserving underlying RequireProtocol cause", err)
	}
}
