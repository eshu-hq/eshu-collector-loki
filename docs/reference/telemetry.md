# Telemetry reference

This collector runs as a short-lived `--sdk-stdio` process invoked once per claim by the Eshu extension host. Because short-lived processes cannot host a Prometheus scrape endpoint reliably, telemetry uses a hybrid OpenTelemetry model powered by `github.com/eshu-hq/eshu-sdk/otel` (`BootstrapCollector`):

- **Metrics (`Result.Telemetry`)**: in-process OpenTelemetry counters and histograms recorded on an `sdkmetric.ManualReader`, snapshotted at claim completion, validated against `collector.Telemetry.Validate()`, and attached to `Result.Telemetry` on `stdout` for cumulative host-side replay.
- **Traces (optional OTLP)**: bounded spans (`collector.claimed_run`, `loki.observe`, `loki.fetch`) correlated to incoming W3C Trace Context and flushed over OTLP (`grpc` or `http/protobuf`) when `OTEL_EXPORTER_OTLP_ENDPOINT` is configured. Shutdown is bounded (`500ms` default) and non-fatal so an unreachable collector never stalls or fails a claim.
- **Logs (`stderr`)**: canonical structured JSON records emitted via `telemetrycontract.NewLogger` (`rt.Logger`) to `stderr`, keeping `stdout` strictly reserved for a single `collector.Result` JSON document.

## Metrics (`eshu_dp_loki_*`)

All collector metrics share the manifest-declared prefix `eshu_dp_loki_` (`manifest.yaml` `spec.telemetry.metricsPrefix`, mirrored by `collector.MetricsPrefix` and `loki.MetricPrefix`).

| Metric name | Type | Unit | Labels | Description |
| --- | --- | --- | --- | --- |
| `eshu_dp_loki_fetch_total` | `Int64Counter` | `{request}` | `provider`, `status_class` | Total bounded Loki metadata fetch attempts by status class (`success`, `retryable`, `rate_limited`, `auth_denied`, `terminal`). |
| `eshu_dp_loki_fetch_duration_seconds` | `Float64Histogram` | `s` | `provider`, `status_class` | Duration of bounded Loki metadata fetches in seconds. |
| `eshu_dp_loki_rate_limited_total` | `Int64Counter` | `{event}` | `provider` | Total Loki provider rate-limited responses (`429`). |
| `eshu_dp_loki_facts_emitted_total` | `Int64Counter` | `{fact}` | `provider`, `fact_kind` | Total emitted observability facts by manifest-owned fact kind. |
| `eshu_dp_loki_redactions_total` | `Int64Counter` | `{redaction}` | `provider` | Total metadata-only redactions applied across labels, rules, and alerts. |
| `eshu_dp_loki_retries_total` | `Int64Counter` | `{retry}` | `provider` | Total Loki provider HTTP retries performed. |
| `eshu_dp_loki_stale_total` | `Int64Counter` | `{observation}` | `provider` | Total stale Loki observations exceeding `stale_after`. |
| `eshu_dp_loki_high_cardinality_rejected_total` | `Int64Counter` | `{label}` | `provider` | Total rejected high-cardinality label values or non-allowlisted label-value targets. |

Label values belong exclusively to closed, low-cardinality vocabularies: `provider` (`loki`), `status_class` (bounded failure class or `success`), and `fact_kind` (the five manifest-owned fact kinds). Scope IDs, instance IDs, URLs, tenant IDs, and label values never appear as metric labels.

## Spans

Each claim emits a bounded three-level span hierarchy with `service.name=eshu-collector-loki` and `service.namespace=eshu`:

| Span name | Parent | Bounded attributes |
| --- | --- | --- |
| `collector.claimed_run` | Incoming W3C parent (if present) | `collector_kind`, `source_system`, `state`, `fact_count`, `warning_count`, and `failure_class` on error. |
| `loki.observe` | `collector.claimed_run` | `provider`, `collector_kind`, `state`, `fact_count`, `warning_count`, `partial`, `truncated`, and `failure_class` on error. |
| `loki.fetch` | `loki.observe` | `provider`, `pages_fetched`, `signals`, `rules`, `active_alerts`, `warnings`, `retries`, `rate_limits`, `redactions`, `stale`, `high_cardinality_rejected`, `partial`, `truncated`, plus bounded `operation` and `failure_class` on error. |

Error span status descriptions carry only bounded failure classes (for example `retryable`, `rate_limited`, `auth_denied`, `terminal`, `grant_denied`, `invalid_claim`, `fact_invalid`), never raw error messages, provider bodies, query strings, or URLs.

## Trace context propagation

`BootstrapCollector` extracts W3C Trace Context in priority order:

1. `request.trace_context` (`traceparent` and optional `tracestate`) on the stdin JSON `Request`. Malformed `trace_context` values fail closed at decode time without echoing the input.
2. `TRACEPARENT` and optional `TRACESTATE` process environment variables when `request.trace_context` is absent.

Extracted trace context links `collector.claimed_run`, `loki.observe`, `loki.fetch`, and canonical `stderr` log records (`trace_id`, `span_id`) directly to the host's parent span.

## Canonical `stderr` JSON log schema

All operational logs during claim serving write single-line JSON records to `stderr` using `telemetrycontract.NewLogger`:

| Field | Value / Notes |
| --- | --- |
| `timestamp` | UTC RFC3339Nano timestamp. |
| `severity_text` | `INFO`, `WARN`, or `ERROR`. |
| `severity_number` | OTEL severity number (`9`, `13`, `17`) when an active span context exists. |
| `message` | Static human-readable message. |
| `trace_id`, `span_id` | W3C hex IDs injected by `telemetrycontract.TraceHandler` when a span context is active. |
| `service_name` | `eshu-collector-loki`. |
| `service_namespace` | `eshu`. |
| `component` | `collector`. |
| `runtime_role` | `collector`. |
| `event_name` | Closed event identifier (`collector.claim_completed`, `collector.decode_request_failed`, `collector.metrics_init_failed`, `collector.telemetry_bootstrap_failed`, `collector.telemetry_collect_failed`, `collector.telemetry_dropped_over_budget`, `collector.result_write_failed`). |
| `pipeline_phase` | `emission` on claim completion records. |
| `collector_kind` | `loki`. |
| `state`, `fact_count`, `warning_count`, `result_bytes`, `duration_ms`, `health`, `resource` | Bounded claim and health monitor summary fields on `collector.claim_completed` (plus optional `failure_class`, `failure_operation`, `http_status`, `freshness_hint`, `facts_by_kind`). |

`stdout` is strictly reserved for the encoded `collector.Result` JSON payload; no log record or diagnostic text is ever written to `stdout`.

## Environment variables

| Variable | Default | Purpose |
| --- | --- | --- |
| `TRACEPARENT` | unset | Fallback W3C `traceparent` header when `request.trace_context` is absent. |
| `TRACESTATE` | unset | Optional fallback W3C `tracestate` header used with `TRACEPARENT`. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | unset | OTLP endpoint for span export (no-op when unset). |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `grpc` | OTLP transport protocol: `grpc` or `http/protobuf`. |
| `OTEL_EXPORTER_OTLP_INSECURE` | `false` | Set `true` to disable TLS for bare `host:port` OTLP endpoints (`http://` endpoints disable TLS automatically). |

## Redaction guarantees

- Bearer tokens (`token_env`), tenant IDs (`tenant_id` / `tenant_id_env`), target base URLs, LogQL query bodies, raw log lines, provider HTTP response bodies, and non-allowlisted high-cardinality label values are never recorded in metrics, span attributes, span status messages, or `stderr` logs.
- `collector.Telemetry.Validate()` rejects sensitive label keys, secret-shaped label values, unbounded series counts, and invalid histogram buckets before emission.
- Malformed stdin requests (including invalid `trace_context`) fail closed with redacted error messages that never echo untrusted input.
