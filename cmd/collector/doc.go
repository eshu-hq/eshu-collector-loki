// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

// Command collector is the Eshu Loki collector component.
//
// With no arguments (or --sdk-stdio) it reads one collector-sdk/v1alpha1
// Request from standard input, bootstraps OpenTelemetry via eshu-sdk/otel
// BootstrapCollector (extracting W3C trace context from request.trace_context
// or TRACEPARENT/TRACESTATE), runs the claim against the configured Loki
// target using env-named credentials, logs canonical structured JSON records
// to standard error, flushes optional OTLP spans within a bounded timeout,
// and writes one Result (with live eshu_dp_loki_* metric deltas in
// Result.Telemetry) to standard output. With the seed subcommand it copies
// itself and its embedded manifest into a --dest directory (optionally
// stamping --image-ref or COLLECTOR_IMAGE_REF) so an init container can hand
// them to the component home.
//
// Process exit codes: 0 for a written Result of any state or a completed seed,
// 1 for a protocol, seed-execution, or I/O failure, and 2 for a usage or
// image-reference validation error.
package main
