---
title: "Development"
linkTitle: "Development"
description: "Build and test pg_exporter, author collectors, regenerate configs, and understand the release pipeline"
weight: 120
icon: fa-solid fa-code-branch
categories: [Guide]
---

PG Exporter keeps SQL and metric definitions in YAML. The Go runtime loads those definitions, collects results, and serves HTTP requests. Start a change in the layer that owns the behavior.

The user manuals describe the **v{{< param version >}}** source. The separate `snort` development branch contains experimental Composite, Patroni, pgBackRest, and PostgreSQL log features. [Design records](/design/)

## Repository Layout {#repository-layout}

| Path | Purpose |
|:---|:---|
| `exporter/` | Application-internal Go package (`cli.go`, `config.go`, `schema.go`, `pgurl.go`, `exporter.go`, `server.go`, `collector.go`, `histogram.go`, `convert.go`, `metrics.go`, `health.go`, `http.go`, `log.go`, and AST guards in `arch_test.go`) |
| `config/` | 57 collector files and one schema reference for PostgreSQL 10–19 and PgBouncer |
| `pg_exporter.yml` | Generated monolithic default config (`make conf`) |
| `legacy/config/` | Collector definitions for PostgreSQL 9.1-9.6 |
| `legacy/pg_exporter.yml` | Generated legacy monolithic config (`make conf9`) |
| `docs/` | Bilingual Hugo + OINK documentation site (`exp.pgsty.com`), including manuals, [Design Records](/design/), and release notes |
| `monitor/` | Grafana dashboards and database initialization helper |
| `package/` | systemd environment/unit files and package scripts |
| `.goreleaser.yml` | Cross-platform archives, RPM/DEB packages, checksums, Docker images, and GitHub Release |
{.full-width}

## Toolchain {#toolchain}

The v1.7.1 source declares Go **1.27.4**. Use the toolchain in the checked-out revision’s `go.mod`. The following commands build the published tag.

```bash
git clone --branch v{{< download-version >}} https://github.com/pgsty/pg_exporter.git
cd pg_exporter
go mod download
make build
./pg_exporter --version
```

`make build` and GoReleaser both inject version, branch, revision, and build-date
metadata. Release artifacts disable CGO. A branch build can retain the fallback
release version, so check its revision as well as `--version`.

For a code change, choose the source revision first. Run `git status --short --branch` to check the current branch and local changes before editing.

## Test Before and After a Change {#test-before-and-after-a-change}

```bash
make check    # go mod tidy -diff, generated config parity, -race, go1.21 mux, and go vet
make lint     # golangci-lint (configured in .golangci.yml)
```

Or run the individual Go gates directly:

```bash
go mod tidy -diff
go test -race -count=1 ./...
GODEBUG=httpmuxgo121=1 go test -count=1 ./...
go vet ./...
```

Configuration tests cover PostgreSQL and PgBouncer branch selection, legacy
collectors, generated-file consistency, metric names, labels, predicates, and
snapshot histograms. Runtime tests cover concurrent scrapes, reloads, and HTTP
handlers. SQL compatibility also requires running the query as the monitoring
role on each affected database version.

For runtime changes, cross-build the six release targets: Linux amd64/arm64/ppc64le,
Darwin amd64/arm64, and Windows amd64. The existing helper is:

```bash
make goreleaser-build
```

This command installs GoReleaser if needed and cross-compiles the binaries under `dist/`. To build the archives and packages as well, use `make goreleaser-snapshot`. Both targets clean `dist/` before building. Keep build outputs outside Git.

## Change or Add a Collector {#change-or-add-a-collector}

1. Choose the numeric group and a unique top-level branch name.
2. Set `name` to the stable metric namespace when multiple version/role branches should emit one metric family.
3. Write SQL with an explicit result-column list.
4. Add `min_version` / `max_version`, role tags, fact tags, and predicates as narrowly as required.
5. Declare the result columns you want to export as metrics or labels under `metrics`. The exporter ignores extra SQL columns.
6. Pick `ttl`, `timeout`, `fatal`, and `skip` based on operational cost and failure impact.
7. Run config tests, regenerate the merged file, and inspect the diff.
8. Test the query as the monitoring role against every relevant server version and role.
9. Update [Bundled Collectors](/collectors/) and the affected manual for public metric changes. Add release notes when the version ships.

Read `config/0000-doc.yml` in the same source revision as the change. The current
[configuration manual](/config/) explains the stable schema.

Record public contract or architecture decisions in the bilingual
[Design Records](/design/) under `docs/content/blog/design/`. State the source
revision, decision, alternatives, and delivery status. Keep unreleased behavior
marked as such until a tag and artifacts ship. Small code-local fixes need tests
and the relevant manual update, not a new design article.

### Column rules {#column-rules}

- `LABEL` becomes a Prometheus label; avoid unbounded or sensitive values.
- `GAUGE` is for values that can move in either direction.
- `COUNTER` is for monotonically increasing source values (resets still occur on server restart/stat reset).
- `HISTOGRAM` builds a snapshot distribution from SQL rows. Its `_bucket`, `_count`, and `_sum` series are gauges that may decrease; do not apply `rate()` or `increase()`.
- `DISCARD` ignores a result column without exporting it.
- `rename`, `default`, and `scale` change the emitted name/value semantics and need compatibility review.

`le` is reserved when a collector contains a histogram. Metric and label names are validated while loading the configuration so invalid names fail before scraping.

## Regenerate Configs {#regenerate-configs}

```bash
make conf     # config/*.yml -> pg_exporter.yml
make conf9    # legacy/config/*.yml -> legacy/pg_exporter.yml

git diff -- pg_exporter.yml legacy/pg_exporter.yml
```

These two generated YAML files are tracked in Git. CI checks them against the
ordered source files. Edit the source fragments, regenerate the YAML, and include
both in the change.

## Exercise a Collector Locally {#exercise-a-collector-locally}

```bash
# Syntax/schema only; no target required
./pg_exporter --config=./config --dry-run

# Build a target-specific plan and exit
PG_EXPORTER_URL='postgres://monitor@localhost/postgres' \
  ./pg_exporter --config=./config --explain --fail-fast

# Run, inspect the plan and observe timing/errors
PG_EXPORTER_URL='postgres://monitor@localhost/postgres' \
  ./pg_exporter --config=./config --log.level=debug
# Run the following in another terminal.
curl -fsS localhost:9630/metrics >/dev/null
curl -fsS localhost:9630/explain
curl -fsS localhost:9630/stat
```

`--explain --fail-fast` runs the target metadata precheck and prints the selected collectors. Scrape `/metrics` to execute the predicates and collector SQL and to test the monitoring role’s permissions. Test populated and zero-row
results. A missing configured `LABEL` or `HISTOGRAM` column rejects the
whole collector result in either case.

When working on the experimental `snort` branch, test each optional component with collection disabled, during failures, on reload, and at shutdown. For its persistent log state, cover restart, rotation, truncation, partial records, and state-file permissions.

## Release Pipeline {#release-pipeline}

GoReleaser produces:

- Linux, macOS, and Windows archives;
- RPM and DEB packages;
- SHA256 `checksums.txt`;
- amd64/arm64 Docker images and multi-architecture manifests;
- a GitHub Release for the tag.

Before tagging, align `exporter.Version`, the Makefile, `Dockerfile` and standalone `package/nfpm-*.yaml` files, which are covered by `TestArchVersionSingleSourceOfTruth`. Update the manuals, the release-note draft, the homepage and its source version in `docs/hugo.yaml` (`params.version`).

After publication, verify the binary revision, container manifest and release checksums. Set the version and checksums together in `docs/data/download/pg-exporter.yaml`. The download page and installation examples read the published version from that record. Publish the release notes with the tag and publication date, then update the release counts and the delivery status in the relevant design records.

A local snapshot build checks packaging without publishing a release. Use the
release workflow for tagged artifacts and verify the installed version separately
after deployment.

## Documentation Workflow {#documentation-workflow}

PG Exporter’s documentation site lives in `docs/` as a Go submodule boundary (`docs/go.mod`) using Hugo Extended and the [OINK theme](https://github.com/pgsty/oink). Edit the English (`.md`) and Chinese (`.zh.md`) pages together. Note that the [v1.6.1 source tag](https://github.com/pgsty/pg_exporter/tree/v1.6.1) predates the integrated `docs/` tree on `main`.

Edit the manuals, design records, and release notes under `docs/content/` and run these commands from the repository root:

```bash
make docs-serve   # local production-mode preview
make docs-build   # clean minified build under docs/public
make docs-check   # verify Hugo modules and build both languages with path/i18n warnings
```

Review the rendered commands, tables, and section links in both languages before committing.

PG Exporter source uses [Apache 2.0](https://github.com/pgsty/pg_exporter/blob/main/LICENSE). Original site documentation under `docs/` uses [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/).
