# Diagrams

Sequence and auth diagrams for `eshu-collector-loki`, each with a caption and a plain-text version. The system-context flowchart lives in the [root README](../../README.md).

## One claim, start to finish

```mermaid
sequenceDiagram
    participant Host as Extension host
    participant Col as Collector
    participant Loki as Loki API
    Host->>Col: Request on stdin (one claim)
    Col->>Col: parse config, resolve env credentials, check grant
    Col->>Col: find the target for the claim scope
    Col->>Loki: GET labels, label values, series
    Col->>Loki: GET ruler rules
    Col->>Col: normalize, fingerprint, mark declared matches
    Col-->>Host: Result on stdout (facts plus any warnings)
    Host->>Host: validate, envelope, commit
```

Caption: the sequence inside a single claim — config and credentials resolve before any network call, provider reads run in order within their bounds, and one result goes back on stdout.

Text version: request in on stdin → parse config, resolve env-named credentials, check grant/scope → pick the target for the claim scope → bounded provider GET reads → normalize and fingerprint → one result out on stdout → host validates and commits.

## Auth and permissions

```mermaid
flowchart LR
    Env["token_env / tenant_id_env"] -->|"Bearer + X-Scope-OrgID"| Col["loki/transport.go"]
    Col -->|"GET metadata only"| Proxy["Optional auth proxy (Grafana Cloud)"]
    Proxy -->|"Basic auth upstream"| Loki["Loki API (logs:read)"]
    Col -.->|"blocks /query, /query_range, /tail"| Deny["Fail closed"]
```

Caption: the collector sends only `Authorization: Bearer <token>` and optional `X-Scope-OrgID`. Direct Grafana Cloud endpoints require HTTP Basic Auth (`<instance_id>:<token>`), so place an auth-terminating proxy in front of them; raw log-query endpoints are blocked before any network call.

Text version: `token_env` and `tenant_id_env` resolve to Bearer auth and `X-Scope-OrgID` → optional auth-terminating proxy translates Bearer to Basic Auth for Grafana Cloud (`logs:read`) → Loki serves metadata GETs only; raw log queries fail closed.
