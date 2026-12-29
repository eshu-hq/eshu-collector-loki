// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

// Package loki collects bounded live Loki metadata as observability source
// facts for the collector-sdk/v1alpha1 wire contract.
//
// The package reads configured Loki API targets and emits metadata-only
// observability facts: source_instance, observed_log_signal, observed_rule,
// active_alert, and coverage_warning. The emission edge checks the core-issued
// producer grant before any provider contact. It emits allowlisted
// low-cardinality structural stream labels, sanitized LogQL rule metadata,
// optional index volume summaries, and active alerts, while structurally
// refusing raw log-body endpoints (/query, /query_range) and never persisting
// log lines, high-cardinality/PII labels, tenant IDs, tenant headers,
// credentials, or provider response bodies. Core owns admission,
// projection, persistence, claim mutation, fencing, and declared/applied/
// observed comparison: this package returns a collector.Result per host
// claim and enforces the core-issued producer grant (see the grant
// package) at every emission.
//
// Contract payloads merge through the pinned
// github.com/eshu-hq/eshu-sdk/factschema module; HTTP transport and failure
// classification come from the pinned
// github.com/eshu-hq/eshu-sdk/collector/transport package; SHA-256
// fingerprinting comes from the pinned
// github.com/eshu-hq/eshu-sdk/collector/redact package. OpenTelemetry metrics
// (eshu_dp_loki_*) and bounded loki.observe/loki.fetch spans wire through
// SourceConfig.Metrics and SourceConfig.Tracer.
package loki
