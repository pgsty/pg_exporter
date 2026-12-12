---
title: "When a collector can publish a sample"
linkTitle: "Collector results"
date: "2026-12-12T00:00:00+08:00"
authors: [Vonng]
categories: [design]
tags: [Design, PostgreSQL, Prometheus]
summary: "Late SQL errors, built-in metric names, four bundled collector corrections and how pg_stat_statements compatibility affects pg_query selection."
---

> **Shipped in [v1.8.0](/release/v1.8.0/).** Decided and verified on 2026-12-12. The implementation landed on `main` at `c105e17`. The release tag points to `3149aaa`. Binary archives, RPMs, DEBs and container images are published. Production deployment and live traffic verification remain outside this scope.

## Publication and reload {#publication}

In a multi-statement query, the first result set can finish successfully while the driver still has an error to report. Keep the [first-result convention](/design/libpq-batching/#batch-invariants), then check `Rows.Close` before publishing or caching any samples. A late error follows the same fatal and [retry rules](/design/scrape-lifetime/#failure-retry) as a scan error. Splitting SQL on semicolons would change execution and transaction boundaries.

The built-in metrics own their emitted family names in the effective namespace. Reject a collision at startup or before replacing the active configuration. Ignore skipped definitions and branches for the other target protocol. With `--disable-intro`, these names are available to YAML. Branches may still share names with each other, for example across PostgreSQL versions. Only the result of a query can establish whether its rows have unique label sets.

With `--disable-cache`, the result cache has zero remaining lifetime. Predicate TTLs remain independent. Calling `FinalizeQueries` again must preserve a disabled deadline. Export it as `timeout: -1` because loading zero or an omitted value would restore the 100 ms default.

## Bundled observations {#observations}

| Collector | Decision | Consequence |
|---|---|---|
| `pg_meta` | Select the constant `N/A` for `primary_conninfo` in every branch. | The label key stays. The value changes series identity where it previously contained connection details. Omitting the setting in SQL avoids copying credentials or maintaining a partial DSN parser. |
| `pg_seq` | Publish the last stored sequence position as a Gauge. | Descending and cycling sequences can move backwards. The I/O counters keep their types. |
| `pg_wait` | Exclude the backend executing this query, as `pg_activity` does. | A group with no other backends disappears. Other sessions, including those using the same login, still count. |
| `pg_xact` | Describe the snapshot bounds and the number of in-progress XIDs listed in the snapshot. | Values stay the same. An open read-only transaction can have no assigned XID. |

These changes require loading the updated YAML. They do not rewrite existing user configurations or historical samples.

## Retaining pg_query selection {#pg-query}

On 2026-12-12 we installed each available version of `pg_stat_statements` in the PostgreSQL 9.1–9.6 and 10–19 test images and ran the matching YAML query as the monitoring role. Of 68 combinations, 31 worked directly and 37 lacked columns. Failures occurred on PG13+ with tested versions through 1.7 and on PG17+ with 1.8–1.10. All 52 non-default installs worked after updating to their respective defaults in isolated databases. These tests cover extension scripts and query interfaces. A production major upgrade involves additional dependencies and data.

Keep selecting SQL by server version. An extension can work even when its version differs from the default. Silently skipping an incompatible branch would hide a missed update. Substituting older columns could change the meaning of execution and I/O time. On PG18.7, updating 1.10 to 1.11 restored samples on the next refresh of the same exporter while the cumulative error count retained the earlier failure. Updates can affect dependent views, so administrators should review the [compatibility table](/compatibility/#pg-stat-statements) and [diagnostics](/troubleshooting/#pg-query).

Monitoring calls can dominate the ranking. Keeping the current filter preserves application queries that share a login. When we [disabled tracking for a dedicated login](/deploy/#monitoring-sql), existing connections continued to add calls. Across three scrapes after reconnecting, monitoring calls stayed flat and application calls increased. The test retained historical entries.

## Verification {#verification}

On PostgreSQL 18.7 a fatal collector that returned 42 in the first statement and divided by zero in the third emitted no samples and set `pg_up` to zero. Reloading a definition that reused `pg_up` returned 500 and the next scrape hit the prior cache. A query with no deadline still completed a 250 ms wait after separate round trips through `--dry-run` and `/explain`. The physical standby exposed only the placeholder for a connection setting containing a test marker. A descending sequence reported a negative last value as a Gauge.
