# Repository instructions

This repository contains `eshu-collector-loki`, a standalone Eshu component-extension collector that observes bounded Grafana Loki metadata and emits `collector-sdk/v1alpha1` facts.

## Architecture and dependency boundaries

- Keep this module strictly standalone. `go.mod` must have zero `replace` directives and may depend only on published `github.com/eshu-hq/eshu-sdk/*` modules, `go.opentelemetry.io/otel`, `gopkg.in/yaml.v3`, and the Go standard library.
- Never import Eshu core (`github.com/eshu-hq/eshu/...`), another collector repository, or any Postgres, graph, queue, or lease package. `boundary_test.go` enforces both import and `go.mod` boundaries.
- Core owns admission, projection, persistence, claim mutation, and fencing. This binary reads one `Request` on `stdin`, writes one `collector.Result` on `stdout`, and logs structured JSON to `stderr`.

## Protocol, telemetry, and redaction invariants

- `stdout` must contain only a single valid JSON `collector.Result` (with optional `Result.Telemetry`). Never write logs, warnings, or diagnostics to `stdout`.
- Operational logging during claim serving must use the canonical `telemetrycontract.NewLogger` (`rt.Logger` from `eshu-sdk/otel` `BootstrapCollector`) writing to `stderr`, never unstructured `fmt.Fprintf` output.
- Preserve metadata-only collection: structurally block raw log-query endpoints (`/loki/api/v1/query`, `/loki/api/v1/query_range`, `/loki/api/v1/tail`) before any network call.
- Never leak bearer tokens, tenant IDs, target base URLs (in logs/spans/metrics), query bodies, raw log lines, provider HTTP response bodies, or non-allowlisted high-cardinality label values into facts, `Result.Telemetry`, span attributes, or `stderr` logs.
- Keep metric names under the manifest-declared `eshu_dp_loki_` prefix with closed, low-cardinality labels only.

## Manifest and documentation parity

- Keep `manifest.yaml`, `collector.go`, `grant/grant.go`, `docs/reference/facts.md`, and `docs/reference/telemetry.md` synchronized whenever fact kinds, versions, or telemetry contracts change.
- Keep `manifest.yaml` pinned with a valid `@sha256:<64-hex>` GHCR digest (pinned to the published tag digest after release; deployments may also stamp a pulled digest via `collector seed --image-ref`).
- Every non-test Go package must include a `doc.go` package comment.

## Code quality and verification

- Every `.go` file (including tests) must start with the MIT SPDX header (`// SPDX-License-Identifier: MIT` and `// Copyright (c) 2025-2026 eshu-hq`).
- Keep every `.go` file at or under 500 lines.
- Do not add linter or formatter exclusions to `.golangci.yml`.
- Do not lower `COVERAGE_FLOOR` (`90.1%`) in `Makefile` or `.github/workflows/ci.yml`, and do not weaken redaction, conformance, or boundary tests.
- Run `make ci` before pushing (and `make actionlint` if `.github/workflows/*.yml` changed).
- Never include attribution notices or automated-tool trailers in commits, code comments, or documentation.
