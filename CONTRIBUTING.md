# Contributing

The test suite is the product contract: the parity, golden, hostile-input,
and boundary tests must stay green. Never weaken them to land a change.

Credentials travel by env reference, never inline. The handler resolves
token and tenant variables through `Handler.Getenv`; tests inject a stub.
Never log a token, tenant ID, URL, or provider body.

## Local checks

You need Go (see `go.mod`), `golangci-lint` v2.13.0, and Docker for the
image lane.

```sh
make ci   # lint + test + race + conformance script, the whole local contract
```

`make lint` runs `go vet`, whole-repo `golangci-lint run` (config in
`.golangci.yml`, org lint set; no baselines, no exclusions), the gofumpt format check,
`go mod tidy -diff`, and the 500-line cap on `.go` files. `make race`
also enforces the statement-coverage floor (`COVERAGE_FLOOR`, at 90.1%
and may only rise). `make actionlint` mirrors the actionlint lane.

`bash scripts/loki-seed-matrix.sh` is a local runner (not a CI gate) that plants a
seeded defect for each of vet, lint, format, race, tidy, the 500-line cap, and the
coverage floor, asserts the lane turns red and names the seed, then asserts green
after removal and leaves the tree as it found it.

## CI lanes

`.github/workflows/ci.yml` is a thin caller. It runs a `changes` job
first, so a PR only pays for lanes its paths can affect, then calls the
pinned `eshu-hq/.github` `go-collector-ci` reusable workflow as the
`lanes` job (lane checks nest as `lanes / lint`, `lanes / test`, and so
on). Go sources run `lint`, `test`, `race`, `image` (the Dockerfile
builds the binary from them), `boundary`, `govulncheck`, and `gosec`;
fixtures and embedded config run `test`; shell scripts run `shell` and
`conformance`; `Dockerfile` and manifest changes run `image`; dependency
changes run `govulncheck`; workflow changes run `actionlint` plus the Go
lanes. `docs-check` runs on every PR, including docs-only ones. The `conformance` job runs `scripts/run-conformance.sh` on Go
sources, shell changes, and the catch-alls (not on fixture-only changes,
which the `test` lane covers), so a script-only PR still executes the
script.
`ci-complete` is the only required check: it fails when a needed job
fails and passes when lanes were legitimately skipped (docs-only PRs).

Weekly, `govulncheck` and `gosec` run on a schedule. `gosec` findings fail
both PR and scheduled runs (`gosec-fail-on-findings: true`), and scheduled
findings fail the run so the `scheduled-findings` job files or updates one
combined issue; its SARIF reaches the Security tab through the
`gosec-sarif` job on non-PR runs. Dependabot proposes weekly grouped
`gomod` and `github-actions` bumps. `make ci` runs the conformance script
too.
