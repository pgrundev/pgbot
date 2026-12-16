# How a finding goes from collect to the report

This page maps the path a finding takes through pgbot and lists the files and CI checks a new finding touches. It stays at package level. The rules every change must respect (read-only, never execute an inspected query, deterministic findings, no PII in a Context) are in [CONTRIBUTING.md](../CONTRIBUTING.md).

## The inspect pipeline

`pgbot inspect` runs these packages in this order:

| # | Package | What happens |
|---|---|---|
| 0 | `cmd/pgbot` | `inspect.go` validates the flags, resolves the connection string (argument, `$DATABASE_URL`, `$PGBOT_DATABASE_URL`, or a pg service file) and picks the path. `--all-databases` and `--all-instances` hand off to a fan-out path (`alldbs.go`) that computes findings per target and reports cluster-wide findings once. |
| 1 | `internal/conn` | Opens a read-only target, detects transaction poolers, and falls back to the simple wire protocol when a pooler rejects prepared statements. It also owns the redaction helpers for connection strings and query text. |
| 2 | `internal/collect` | `collect.Run` takes the target and returns a `*model.Context`. A fixed registry of collectors (health, activity, locks, queries, tables, indexes, and others) is sampled around the counter interval, and the wait-event sampler runs inside that window. A collector that fails or is unavailable marks its section unavailable and does not fail the run. `--profile=schema` skips every collector outside `schemaCollectors`. |
| 3 | `internal/model` | `model.Context` is the one struct the rest of the pipeline reads and writes, and it is the versioned `--json` contract. Its JSON Schema is generated from the Go types into `schema/`. |
| 4 | `internal/store`, with `internal/diff` and `internal/events` | Back in `inspect.go`, the run is fingerprinted, the previous run is loaded, events are derived, and deltas are computed unless a stats reset or restart is detected between runs. Then the run, its schema fingerprint, events and wait profile are saved. Store problems print a note and never stop the report. `--no-store` skips all of it. |
| 5 | `internal/findings`, with `internal/config` | `cmd/pgbot/pgconfig.go` loads `.pgbot.toml`, computes the deterministic findings with its thresholds, then applies severity and ignore rules (suppressed findings are kept and marked) and appends notes about expired or unused suppression rules. `--profile=schema` keeps only schema-scoped findings. `--fail-on-new` marks findings already present in a base report as preexisting. `catalog.go` supplies each finding's metadata and scope, and `scope.go` marks the cluster-wide ones. |
| 6 | `internal/render` | `inspect.go` picks the renderer from `--format`: terminal text, JSON, SARIF, JUnit or Prometheus. It then exits with a code built only from unsuppressed, non-preexisting findings at or above `--fail-on`: 0 clean, 1 warn, 2 critical. Exit 3 is a connection or execution failure and 64 is a usage error. |

Two things to note about the order:

- Findings are computed after the run is saved to the baseline store. Deltas and events come from the store. Findings come only from the Context and the configuration.
- The steps from collect to findings live in `collectAndAnalyze` in `cmd/pgbot/inspect.go`, which its comment describes as shared with `monitor`.

## Where ai fits

- `inspect` does not import `internal/ai`. Only `ask`, `explain` and `sql` in `cmd/pgbot` do.
- `explain` repeats the pipeline above (connect, collect, store, findings) in its own code instead of calling `collectAndAnalyze`. It prints the deterministic terminal report first and only then asks a model to explain it. If the model is unavailable or fails, the report above it still stands.
- The model receives a focused, PII-free view of the Context: the findings, a wait-profile summary, recent events and the deltas against the baseline. Its system prompt tells it to explain the findings and never add new ones.
- `internal/ai` depends on `internal/model`. Nothing in `internal/findings` imports it, so a finding is always computed in Go.

## Adding a finding

Files to touch:

| File | Change |
|---|---|
| `internal/findings/findings.go` | Write the emitter, call it from `ComputeWithTunables`, and add the ID to the `knownIDs` whitelist. The config layer validates `[severity]` and `[[ignore]]` rules against that whitelist. |
| `internal/findings/catalog.go` | Add the `Meta` entry (severity, when it escalates to critical, dimension, object class, scope, requires, thresholds, related) and the one-line summary. Scope is one of schema, workload, history or infra, and it decides whether `--profile=schema` keeps the finding. |
| `docs/findings/<id>.md` | Copy an existing page such as `docs/findings/sequence_exhaustion.md`, or `docs/findings/_template.md` plus a `scope:` line (the test compares scope with the catalog, but the template does not show it). The front-matter must agree with the catalog entry. The page needs the seven template sections, a runnable `sql` block with a SELECT, and a pasteable `[[ignore]]` block naming the finding. Unless the object class is cluster, that block needs an `object =` line. Pages are embedded in the binary (`docs/embed.go`), so they also serve `pgbot explain-finding`. |
| `docs/findings/README.md` | Generated index. Run `go run ./tools/schemagen` and commit the result. |
| `internal/findings/<topic>_test.go` | Your own unit test for the emitter, next to the existing per-topic tests. Also add a fixture for the new ID to `TestCatalog_matchesEmitted` in `catalog_test.go`. |
| `internal/findings/scope.go` | Only if the finding's source is cluster-wide (settings, pg_stat_activity, replication, the archiver). Add it to `clusterWide` so `--all-databases` reports it once. The comment at the top of that file explains how to decide from the finding's SQL. |

Only when the finding needs data the Context does not carry yet:

| File | Change |
|---|---|
| `internal/collect` | Add a collector with its SQL and register it in `registry` in `collector.go`. Add it to `schemaCollectors` if the finding is schema-scoped. Keep version-specific SQL behind the collector's `Available` check so it reports itself unavailable on older servers. Text from `pg_stat_activity` and `pg_stat_statements` must go through the scrubbers in `internal/conn`. |
| `internal/model` | Add the fields. `--json` is additive: use `omitempty`, or bump `model.SchemaVersion`. Then run `go run ./tools/schemagen` and commit the files under `schema/`. |

### What CI checks

Pull requests run every job in `.github/workflows/ci.yml`. Run `scripts/gate.sh` before pushing: it refuses a dirty tree, then builds, vets, lints and tests the committed HEAD in an isolated clone for all six release targets.

| CI job | Check | What it enforces |
|---|---|---|
| vet + unit tests | `TestDocsCoverage_bidirectional` (`internal/findings`) | Every ID in `knownIDs`, except the config-hygiene meta-findings, has a docs page, a catalog entry and a summary. Every page names a known ID, so a forgotten `knownIDs` entry fails here. |
| vet + unit tests | `TestDocsPages_structureAndFrontMatter` | The page id matches its file name and is known. Front-matter dimension, severity, object and scope equal the catalog. All seven sections exist, there is a `sql` block with a SELECT, an `[[ignore]]` block names the finding, and per-object findings show an `object =` line. |
| vet + unit tests | `TestCatalogIndex_matchesCommitted` | `docs/findings/README.md` equals a fresh generation. |
| vet + unit tests | `TestScope_everyFindingClassified` | Every known ID has a valid scope. |
| vet + unit tests | `TestCatalog_idsAreKnown` | Every catalog entry names a known ID. |
| vet + unit tests | `TestCatalog_matchesEmitted` | For IDs with a fixture in the test, Compute emits the dimension, object class and severity the catalog declares. IDs without a fixture are checked only structurally, so add one: it is also what fails if you forget to call the emitter. |
| vet + unit tests | `TestCompute_everyFindingHasStableObject` | Findings emitted from its fixtures carry a suppression-stable object and a known ID. Only IDs those fixtures trigger are covered. |
| vet + unit tests | `TestClusterWide_classification` | Pins the cluster-wide classification for a handful of IDs only. A new finding is not forced into or out of `clusterWide`, so check its SQL yourself. |
| vet + unit tests | `TestSchema_matchesModel` (`internal/model`) | The committed `schema/` files equal what the Go types generate. Matters when you change the model. |
| vet + unit tests | `go vet`, `gofmt -l`, `go test -race ./...`, scrubber fuzz | Formatting, vet, and every unit test under the race detector. Tests that need a database skip themselves without a DSN. A 30 second fuzz of the query scrubber also runs. |
| golangci-lint + govulncheck | both tools | Lint at a pinned version, and a vulnerability scan of the dependency tree. |
| no EXPLAIN ANALYZE | grep over `*.go` and `*.sql` | The phrase must not appear anywhere, so a finding's SQL can never execute an inspected query. `TestNoExplainAnalyze` in `internal/collect` is the same guard inside `go test`. |
| build | `CGO_ENABLED=0 go build` | Linux, darwin and windows on amd64 and arm64 all compile as static builds. |
| integration PG14 to PG19beta1 | Integration tests in `internal/collect` and `cmd/pgbot` | Runs the full pipeline against real servers. `TestIntegration_docVerifyQueries` executes every How to verify SQL block read-only against a fixture, so a wrong query on your page fails. It needs the superuser DSN that CI sets and runs only on PG18 and newer. Locally it skips without `PGBOT_TEST_SUPERUSER_DSN`. |

The other jobs (the GitHub Action smoke tests, the transaction pooler test, the npm wrapper and an informational nix build) are not specific to a new finding. The action smoke job does run the schema profile and the `--fail-on-new` flow end to end against PG17.
