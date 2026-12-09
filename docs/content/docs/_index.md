---
title: "PG Exporter Documentation"
linkTitle: "Docs"
description: "Install, deploy, secure, operate, and extend pg_exporter."
weight: 1
type: docs
icon: fa-solid fa-book
toc_root: true
search_keywords: [pg_exporter, postgres exporter, PostgreSQL monitoring, PgBouncer, Prometheus, metrics]
search_boost: 1.6
---

PG Exporter collects PostgreSQL and PgBouncer metrics for Prometheus. These manuals cover **v{{< param version >}}**, currently a release candidate. The latest published binaries are **v{{< download-version >}}**. [Architecture overview](/) · [Changes in v1.7.1](/compatibility/#shared-scrapes) · [Downloads](/download/)

## Start here {#start-here}

- [Introduction](/intro/) — How the exporter fits into your monitoring system.
- [Quick start](/start/) — Install the exporter and collect your first metrics.
- [Download](/download/) — Choose a package, binary archive, or container image.
{.cards}

## Run in production {#run-it-in-production}

- [Deployment](/deploy/) — Run a service and connect Prometheus.
- [Security](/security/) — Configure database permissions, credentials, and TLS.
- [Troubleshooting](/troubleshooting/) — Diagnose connection errors, missing metrics, and slow scrapes.
{.cards}

## Configure the exporter {#understand-and-extend-it}

- [Collector configuration](/config/) — Define SQL queries, metrics, and collection settings.
- [Bundled collectors](/collectors/) — Find available metrics and their prerequisites.
- [Command reference](/cmd/) — Look up flags, environment variables, and defaults.
- [HTTP API](/api/) — Check health, inspect collection, and reload configuration.
- [Compatibility](/compatibility/) — Check database versions, platforms, and architectures.
{.cards}

## Development and releases {#development-and-releases}

- [Development](/development/) — Build the exporter, change collectors, and run tests.
- [Design records](/design/) — Read architecture decisions and plans for unreleased features.
- [Release notes](/release/) — Find changes and artifacts for each version.
{.cards}

Open search with {{< kbd "Ctrl" "K" >}} on Windows/Linux or {{< kbd "⌘" "K" >}} on macOS.

## Live demo {#live-demo}

Select a PostgreSQL instance to see its scrape duration, collector errors, and cache hits in the [PGSQL Exporter dashboard](https://demo.pigsty.io/ui/d/pgsql-exporter).

## Community and support {#community-and-support}

Ask usage questions in [GitHub Discussions](https://github.com/pgsty/pg_exporter/discussions) and report defects in [Issues](https://github.com/pgsty/pg_exporter/issues).

### License {#license}

PG Exporter uses the [Apache License 2.0](https://github.com/pgsty/pg_exporter/blob/main/LICENSE). The original documentation on this site uses [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/).

The deployment and collector guides include examples adapted from the [Pigsty project’s documentation](https://pigsty.io/docs/about/license/).
