# Getting started

Eshu's extension host normally runs this binary for you. Getting started means three things: seed the binary, write an activation, and know how to smoke-test it by hand.

## 1. Smoke-test the binary (one line)

```bash
go run ./cmd/collector --sdk-stdio < request.example.json > result.json
```

One request goes in on stdin, one result comes out on stdout. That is the only serving mode — no daemon, no HTTP server. The committed [request.example.json](../../request.example.json) uses placeholder values and `base_url: http://127.0.0.1:3100`; point it at a real Loki before expecting facts. Without a Loki there, the command still exits 0 with a bounded `retryable` result, which proves the request decodes cleanly.

## 2. Seed it for the host

The release image is `ghcr.io/eshu-hq/eshu-collector-loki`. An init container (the setup container that runs before the main one) installs the binary and manifest for the host:

```bash
/usr/local/bin/collector seed --dest DIR [--image-ref REPO@sha256:DIGEST]
```

The full seed contract lives in the [operations guide](../guides/operations.md).

## 3. Write the activation

Copy [config.example.yaml](../../config.example.yaml), name your Loki target under `targets`, and keep `host.sourceSystem: loki`. Secrets travel by environment-variable name only (`token_env` for the bearer token, sent as `Authorization: Bearer <value>`, and `tenant_id_env` for the tenant, sent as `X-Scope-OrgID`) — never write a value in the file. There is no basic-auth option; see [Configuration](../reference/configuration.md). Every key is in [Configuration](../reference/configuration.md).

## 4. Grants before activation

All five fact kinds belong to Eshu core, so the host wants a live producer grant per kind before it activates the component. [grant.example.json](../../grant.example.json) lists all five. Details sit in [Configuration](../reference/configuration.md).

## Where next

- How a claim becomes facts: [Architecture](../architecture/README.md).
- Running, signals, and trouble: the [operations guide](../guides/operations.md).
