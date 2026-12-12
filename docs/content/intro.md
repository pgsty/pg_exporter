---
title: "Introduction"
linkTitle: "Introduction"
description: "How PG Exporter collects metrics and fits into a monitoring system"
weight: 10
icon: fa-solid fa-lightbulb
categories: [Concept]
---

PG Exporter reads PostgreSQL or PgBouncer statistics and exposes them as Prometheus metrics. Prometheus collects these metrics through HTTP and stores them for queries, dashboards, and alerts.

Each exporter process monitors one PostgreSQL instance or one PgBouncer instance. To monitor both, run two processes.

## How collection works {#how-collection-works}

A collector is a SQL query with a YAML definition. The definition tells the exporter how to convert result columns into metrics and labels.

The exporter selects queries for the PostgreSQL version, role, and installed extensions. For example, PostgreSQL 17 moved checkpoint statistics from `pg_stat_bgwriter` to `pg_stat_checkpointer`. The same collector configuration reads the appropriate view on PostgreSQL 16 and 17.

Since v1.7.1, overlapping `/metrics` requests share a collection pass. Each pass checks the target, including its database OID. Replacing a database under the same name rebuilds its collectors before they run. On the same database, eligible collectors reuse cached results until their TTL expires. Auto-discovery applies these rules to the other databases in the instance.

The exporter provides the HTTP endpoint. Prometheus stores the history; Grafana or another dashboard tool displays it.

## What you can monitor {#what-you-can-monitor}

The bundled collectors cover activity, replication, WAL, locks, transactions, database objects, and selected extensions. They use PostgreSQL monitoring views and PgBouncer administration commands. [Bundled collectors](/collectors/) lists their metrics and required permissions.

For a PostgreSQL target, `pg_up` reports the outcome of the main database scrape. `pg_version` gives the numeric server version, and `pg_in_recovery` is `1` on a standby and `0` on a primary. For a PgBouncer target, check `pgbouncer_up` and `pgbouncer_version` for the pooler’s status and version.

## Customize collection {#customize-collection}

Start with the bundled configuration, [`pg_exporter.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/pg_exporter.yml). Add queries when you need more metrics. Each collector can have its own selection conditions, timeout, and cache TTL.

After you change the configuration, reload it through `/reload`. The exporter checks the new configuration before it replaces the current configuration. You do not need to compile or restart the program.

[Collector configuration](/config/) explains the YAML fields and gives examples.

## Check collection {#check-collection}

Use `/explain` to see the selected collectors for the main database. Use `/stat` to see their query counts, error counts, and durations. The [HTTP API](/api/) also provides health checks and primary/replica endpoints.

For connection errors, missing metrics, or slow queries, follow [troubleshooting](/troubleshooting/).

## Versions and next steps {#versions-and-next-steps}

These manuals describe **v{{< param version >}}**. The default configuration contains PostgreSQL 10–19 and PgBouncer 1.8+ (including 1.26+) branches. A separately maintained legacy configuration provides historical support for PostgreSQL 9.1–9.6. See [compatibility](/compatibility/) for details.

The [Design archive](/design/) describes development features, including combined sources, pgBackRest metrics, and PostgreSQL log metrics. These features are not included in v{{< param version >}}.

Follow the [quick start](/start/) to collect your first metrics. For an existing service, use [production deployment](/deploy/).
