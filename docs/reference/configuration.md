# Configuring the Loki collector

You configure this collector through an activation file the host reads. The `host` and `process` sections talk to the host, and everything under `config` reaches this collector as the request config. Start from [config.example.yaml](../../config.example.yaml), swap the placeholders for your own values, and please never commit real credentials. You won't need to, because secrets travel by name only (more on that below).

Two host values shape identity, so choose them once and keep them. `host.sourceSystem` must be `loki`, and `host.scope.kind` is `log_source` in the example. Scope IDs end up inside every stable fact key. Rename one later and Eshu will read the same Loki as a brand-new source.

## Targets

Each entry under `targets` describes one Loki API the collector may read. A claim matches a target by scope, so a claim for some other scope simply won't land here.

| Key | Notes from the field |
| --- | --- |
| `targets` | Required. Name at least one target, and at least one needs to stay enabled. |
| `targets[].scope_id` | Required. The claim's scope picks the target, so spell it exactly as the host will send it. |
| `targets[].instance_id` | Required. Recorded as the fact source instance. |
| `targets[].base_url` | Required. The Loki API origin. Requires `https://` for all non-loopback hosts (remote and in-cluster gateways); `http://` is permitted only for loopback hosts (`localhost`, `127.0.0.0/8`, `::1`, e.g., local development or a loopback sidecar proxy). |
| `targets[].path_prefix` | Optional path prefix, for gateways that mount Loki below the root. Commented out in the example. |
| `targets[].token_env` | Optional. The name of the environment variable holding the bearer token, sent as `Authorization: Bearer <value>`. The value itself never belongs in this file. No basic-auth option exists; see the credentials section below. |
| `targets[].tenant_id` | Optional literal tenant ID, sent as the `X-Scope-OrgID` header. |
| `targets[].tenant_id_env` | Optional. The name of the environment variable holding the tenant ID. When you set both, this one wins. |
| `targets[].resource_limit` | A bound on records read per target. The example uses `50`. Hitting the bound surfaces as a truncation warning, not silent loss. |
| `targets[].allowed_labels` | Optional list of low-cardinality structural label names allowed for plaintext emission across stream labels, discovered label values, LogQL rule references, and rule/alert labels. Defaults to `[app, cluster, container, job, namespace, service, service_name]`. Denied high-cardinality, PII, and credential labels (`pod`, `instance`, `trace_id`, `user_id`, `*secret*`, `*token*`, etc.) are always rejected even if listed here. |
| `targets[].label_value_names` | Optional. Restricts which allowlisted labels get their values read via `/loki/api/v1/label/{name}/values`. Non-allowlisted or denied entries emit a `high_cardinality_rejected` coverage warning. Commented out in the example. |
| `targets[].max_label_values_per_label` | Optional cap on values per label, so one chatty label can't crowd out the rest. |
| `targets[].series_matchers` | Optional matchers for `/loki/api/v1/series` (and `/loki/api/v1/index/volume` when volume collection is enabled). When omitted, the collector derives `{<label>=~".+"}` matchers from the allowlisted labels discovered via `/labels` (falling back to the full effective allowlist). Commented out in the example. |
| `targets[].series_lookback` | Optional window for the series and volume reads. Leave it alone unless series you expect keep falling outside the default window (`24h`). |
| `targets[].collect_volume` | Optional boolean (default `false`). When `true`, queries `/loki/api/v1/index/volume` across all effective series matchers with stream deduplication and attaches byte/stream/entry summaries to observed log signals. Degrades gracefully with a coverage warning if the endpoint is unsupported or denied. |
| `targets[].collect_active_alerts` | Optional boolean pointer (defaults to `true` when unset). Queries `GET /prometheus/api/v1/alerts`, emits `observability.active_alert` facts, and correlates unambiguous alerting rules. Set to `false` to skip active alert reads. |
| `targets[].stale_after` | The freshness window. The example uses `24h`, and evidence older than that reads as stale. |
| `targets[].enabled` | Disabled targets get ignored. Handy when you want to park a target without deleting it. |
| `targets[].declared_ids` | Optional list of exact identities you declare elsewhere. Entries are trimmed, blanks dropped, and duplicates removed (`config.go` `stringSet`, from `rawTarget.DeclaredIDs`); an empty list means no set at all. Matching happens only in `loki/normalize.go`, and only for two record types: a **series**, matched by its series fingerprint — the hash of its sorted label keys interleaved with their label *values*, so a human-readable label-set name will never match — and a **ruler rule**, matched by its `namespace/group:rule` identity (falling back to `group:rule`, then `rule:name`, then a fingerprint of the query). An exact hit earns `declared_match_state: matched_declared`. Everything else, including the label-set signal (which is never compared against this set), stays `not_compared`. |
| `targets[].observed_only_hint` | Optional boolean. Code behavior, exactly: in `loki/normalize.go`, when this is true and a series or ruler rule did **not** earn `matched_declared`, that record is flagged `ManuallyCreated`, which surfaces in the fact as `manually_created: true` plus `drift_candidate_reason: manual_provider_resource`. The record's match state stays `not_compared`, nothing is filtered out, and matched records are untouched. The label-set signal is never flagged. With `declared_ids` empty, turning this on flags every series and rule. |

Unknown keys fail closed, by design. A typo that quietly widened a bound would be a nasty surprise, so the parser would rather stop and tell you.

## Result size

| Key | Notes from the field |
| --- | --- |
| `limits.max_result_bytes` | Above this many encoded bytes the claim fails terminal with `result_too_large`. The example and the default both use `3500000`. Raise `process.stdout_limit_bytes` alongside it if you raise this. |

## Credentials, without the anxiety

Secrets travel by environment-variable name only. `token_env` and `tenant_id_env` name variables the collector process reads at claim time, so the file itself stays safe to share. If you name a variable and it resolves to nothing, the claim fails as `credential_missing` before any provider contact, and the error names the variable, never a value. Token and tenant values never appear in facts, logs, or statuses.

### What the collector actually sends

The HTTP transport (`loki/transport.go`) sends at most two auth-related headers, and only when the matching config is set:

| Header | Config | When to use it |
| --- | --- | --- |
| `Authorization: Bearer <value>` | `targets[].token_env` names the environment variable that holds the token | Your Loki endpoint or gateway accepts bearer tokens |
| `X-Scope-OrgID: <value>` | `targets[].tenant_id` (literal) or `targets[].tenant_id_env` (environment variable, wins when both are set) | Multi-tenant Loki, where every request must name its tenant |

There is no basic-auth, username, password, API-key-header, or TLS client-certificate option in the code. If your endpoint requires basic auth (some hosted Loki setups pair an instance or user ID with a token that way), terminate that auth at a gateway in front of the collector and let the collector use bearer auth or no auth against that gateway. Do not put a `user:token` pair in `token_env` and expect basic auth; the collector will send it verbatim as a bearer value.

If your target sits behind an in-cluster gateway that needs no credential at all, leave `token_env`, `tenant_id`, and `tenant_id_env` unset and the collector sends neither header.

### Minimum read-only access

Give the token only the read access the metadata `GET` endpoints need: `GET /loki/api/v1/labels`, `GET /loki/api/v1/label/{name}/values`, `GET /loki/api/v1/series`, optional `GET /loki/api/v1/index/volume`, `GET /loki/api/v1/rules`, and `GET /prometheus/api/v1/alerts`. The collector never writes to Loki and never calls the log-query endpoints (`/loki/api/v1/query`, `/loki/api/v1/query_range`, `/loki/api/v1/tail`), so the credential never needs write or log-read-by-content access beyond those metadata reads.

On Grafana Cloud, create a Cloud Access Policy token scoped to `logs:read` for the target Loki tenant only (`logs:read` on that tenant is the minimum scope), store the token in the environment variable named by `token_env`, and set `tenant_id_env` (or `tenant_id`) to that tenant so the collector sends `X-Scope-OrgID`. Grafana Cloud's direct `logs-prod-*.grafana.net` endpoints expect HTTP Basic Auth (`<instance_id>:<token>`), which this bearer-only collector never sends, so put an auth-terminating gateway/proxy that accepts bearer tokens in front of it; a bare `Bearer` against the direct endpoint returns 401. For self-managed Loki with `auth_enabled: false`, no token is needed; still set the tenant only if your deployment expects the header. For any other gateway, use its smallest read-only token that can call the six `GET` endpoints above.

## Grants you'll need before activation

All five fact kinds belong to core, so the host wants a live producer grant per kind before it activates the component or issues claims. A grant is core's permission slip for emitting a core-owned kind. [grant.example.json](../../grant.example.json) lists all five (scope `loki`, version `0.2.1`, schema `1.0.0`). The collector double-checks grant shape at emission and fails closed before provider contact, but issuance stays the host's job.

One cohabitation note: installing this collector next to the Tempo collector needs a host that supports grant-aware sharing of the shared observability kinds. On an older host the second install fails closed with a fact-kind collision. This repo proves the manifest side only. Host support lives in Eshu core.
