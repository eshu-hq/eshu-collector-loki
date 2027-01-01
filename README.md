# eshu-collector-loki

This collector reads a live Loki target and reports its metadata as facts, the checked records Eshu stores as evidence. It reads labels, series shape, ruler rules, active alerts, and optional index volume; log lines never leave Loki through this code.

Inside Eshu's context graph, this collector links live Loki log streams, label topologies, ruler alert rules, and active alerts to the services they observe so impact and ownership questions stay grounded in current observability state.

```mermaid
flowchart LR
    A["Loki API"] --> B["This collector"]
    B --> C["Eshu extension host"]
    C --> D["Eshu core"]
```

Loki answers metadata queries, this collector translates them into facts, the extension host validates the result, and Eshu core decides what gets stored. The host invokes the collector one claim (one bounded unit of work) at a time.

## When to use this collector

Use this collector when you want Eshu to observe which log labels, series, ruler rules, and active alerts a Loki target currently serves, rather than relying only on static configuration.

Do not use it to search logs, export log content, or run arbitrary LogQL queries. It reads metadata endpoints only and writes nothing back to Loki.

## Quickest path to a running collector

Eshu's extension host runs the binary for you, but you can smoke-test it locally with the committed example request. Replace the `base_url` in [request.example.json](request.example.json) with your Loki endpoint first (it points at `http://127.0.0.1:3100` as a placeholder):

```bash
go run ./cmd/collector --sdk-stdio < request.example.json > result.json
```

One request goes in on stdin, one result comes out on stdout, and that's the only serving mode. Without a Loki listening at that address the command still exits 0 with a bounded `retryable` result, which proves the request and config decode cleanly. For a real deployment you'll seed the binary from the release image and copy `config.example.yaml` into an activation. Both steps sit in [docs/guides/operations.md](docs/guides/operations.md) and [docs/reference/configuration.md](docs/reference/configuration.md).

## Required permissions and least-privilege token scopes

Use the smallest read-only credential your Loki deployment supports. The HTTP transport (`loki/transport.go`) issues only `GET` requests, writes nothing to Loki, and structurally blocks raw log-query endpoints (`/loki/api/v1/query`, `/loki/api/v1/query_range`, `/loki/api/v1/tail`) before any network call.

| Requirement | Config key | Header / behavior |
| --- | --- | --- |
| Read-only API token (optional) | `targets[].token_env` | Env var name resolved at claim time; sent as `Authorization: Bearer <token>`. Fails closed with `credential_missing` if unset. |
| Tenant header (multi-tenant Loki) | `targets[].tenant_id_env` or `targets[].tenant_id` | Sent as `X-Scope-OrgID: <tenant>` (`tenant_id_env` wins when both are set; fails closed with `credential_missing` if a named env var is unset). |
| Allowed read-only endpoints | — | Labels and series metadata (`GET /loki/api/v1/labels`, `GET /loki/api/v1/label/{name}/values`, `GET /loki/api/v1/series`, optional `GET /loki/api/v1/index/volume` when `collect_volume: true`) and ruler/alerts (`GET /loki/api/v1/rules`, `GET /prometheus/api/v1/alerts` unless `collect_active_alerts: false`). |

- **No Basic Auth in code:** There is no username/password, HTTP Basic Auth, API-key header, or client-certificate option. An in-cluster or self-managed Loki (`auth_enabled: false`) that requires no credentials works with `token_env`, `tenant_id`, and `tenant_id_env` unset.
- **Grafana Cloud:** Create a Cloud Access Policy token scoped only to `logs:read` for the target tenant and pass the tenant via `tenant_id_env` or `tenant_id` (`X-Scope-OrgID`). Because Grafana Cloud's direct `logs-prod-*.grafana.net` endpoints expect HTTP Basic Auth (`<instance_id>:<token>`), front them with an auth-terminating gateway/proxy that accepts bearer tokens; sending a bare `Bearer` token directly returns `401`.
- **Partial permissions:** `401`/`403` responses on individual endpoints degrade to `permission_hidden` coverage warnings (`partial` result) rather than failing the claim.

Full credential and target details live in [docs/reference/configuration.md](docs/reference/configuration.md).

## CLI modes and runtime environment

The binary supports two modes:

- **Serve one claim (default / `--sdk-stdio`)**: reads one `collector-sdk/v1alpha1` `Request` JSON document from `stdin`, writes one `collector.Result` JSON document to `stdout`, and logs structured JSON to `stderr`.
- **Stage binary and manifest (`seed`)**: copies the binary (`0755`) and embedded `manifest.yaml` (`0644`) into the host directory for init-container deployments:
  ```bash
  /usr/local/bin/collector seed --dest DIR [--image-ref REPO@sha256:DIGEST]
  ```
  - `--dest DIR`: target directory where `collector` and `manifest.yaml` are written atomically and idempotently.
  - `--image-ref REPO@sha256:DIGEST`: optional digest-pinned image reference stamped into `manifest.yaml` (takes precedence over `COLLECTOR_IMAGE_REF`).

| Environment variable | Purpose |
| --- | --- |
| `COLLECTOR_IMAGE_REF` | Fallback digest-pinned `REPO@sha256:DIGEST` for `seed` when `--image-ref` is not passed. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Optional OTLP collector endpoint for bounded span export (`collector.claimed_run`, `loki.observe`, `loki.fetch`); disabled when unset. |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | OTLP transport protocol: `grpc` (default) or `http/protobuf`. |
| `OTEL_EXPORTER_OTLP_INSECURE` | Set `true` to disable TLS for bare `host:port` OTLP endpoints (`http://` endpoints disable TLS automatically). |
| `TRACEPARENT` | Fallback W3C `traceparent` header when `request.trace_context` is absent. |
| `TRACESTATE` | Optional fallback W3C `tracestate` header used alongside `TRACEPARENT`. |

See [docs/reference/telemetry.md](docs/reference/telemetry.md) and [docs/guides/operations.md](docs/guides/operations.md) for the full telemetry and seeding contracts.

## Where to read next

| You're trying to… | Open |
| --- | --- |
| get started with smoke testing, seeding, and activation | [docs/getting-started/README.md](docs/getting-started/README.md) |
| understand what a claim turns into | [docs/architecture/README.md](docs/architecture/README.md) |
| inspect emitted fact kinds and SDK pins | [docs/reference/facts.md](docs/reference/facts.md) |
| fill in an activation file | [docs/reference/configuration.md](docs/reference/configuration.md) |
| inspect metrics, spans, and stderr logs | [docs/reference/telemetry.md](docs/reference/telemetry.md) |
| run, deploy, or troubleshoot the collector | [docs/guides/operations.md](docs/guides/operations.md) |
| browse diagrams and auth flow | [docs/diagrams/README.md](docs/diagrams/README.md) |
| browse decisions (ADRs) | [docs/decisions/README.md](docs/decisions/README.md) |
| browse central Eshu platform docs | [Eshu documentation](https://github.com/eshu-hq/eshu/blob/main/docs/public/index.md) |

The files the docs keep pointing at: [config.example.yaml](config.example.yaml), [grant.example.json](grant.example.json), [request.example.json](request.example.json), [manifest.yaml](manifest.yaml), and the [Dockerfile](Dockerfile).

## Related repos and central docs

- [Eshu documentation](https://github.com/eshu-hq/eshu/blob/main/docs/public/index.md): central documentation hub for Eshu (see [Start Here](https://github.com/eshu-hq/eshu/blob/main/docs/public/start-here.md) and [Collector and Reducer Readiness](https://github.com/eshu-hq/eshu/blob/main/docs/public/reference/collector-reducer-readiness.md)).
- [eshu](https://github.com/eshu-hq/eshu): core and the extension host that runs this collector (see the [Repository Map](https://github.com/eshu-hq/eshu/blob/main/REPOSITORIES.md)).
- [eshu-sdk](https://github.com/eshu-hq/eshu-sdk): the collector and fact-schema modules this repo pins.
- [eshu-deploy](https://github.com/eshu-hq/eshu-deploy): deployment wiring for Eshu components.

## A 30-second mental model

If you remember one thing, make it this: shape, not content. The collector tells Eshu which labels, series, ruler rules, and active alerts exist, and it leaves log lines, raw LogQL, and tenant details out of every fact. When its view gets clipped, you'll see a coverage warning instead of silence. That's the contract, and the docs pages above fill in the how.

Manifest version today is `0.2.1` for collector kind `loki`.
You'll find the exact SDK pins and release flow in [docs/guides/operations.md](docs/guides/operations.md).
If a fact kind ever changes, the manifest and [docs/architecture/README.md](docs/architecture/README.md) change together.

## Developing

Run `make ci` before you push, and run `go test -v -count=1 -run TestProducerFixtureConformance ./...` to verify the committed producer fixture and digest pin against live loopback collection. See [docs/guides/operations.md](docs/guides/operations.md) for the full local build and release workflow.

## Contributing, security, license

Start with [CONTRIBUTING.md](CONTRIBUTING.md). The license is MIT, see [LICENSE](LICENSE). Report security problems privately through [GitHub Private Vulnerability Reporting](https://github.com/eshu-hq/eshu/security/advisories/new); see the [organization security policy](https://github.com/eshu-hq/.github/blob/main/SECURITY.md). Do not open a public issue for a vulnerability.
