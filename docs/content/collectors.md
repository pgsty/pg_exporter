---
title: "Bundled Collectors"
linkTitle: "Collectors"
description: "Inventory, prerequisites, and operating guidance for all 58 collector definition files shipped with PG Exporter"
weight: 100
icon: fa-solid fa-table-list
categories: [Reference]
---

The PG Exporter v{{< param version >}} configuration contains **58 YAML files** (57 collector files and one schema reference) under [`config/`](https://github.com/pgsty/pg_exporter/tree/v{{< download-version >}}/config). They are merged in filename order into the default [`pg_exporter.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/pg_exporter.yml) by `make conf`.

The filename prefix is an ordering convention, not a metric name. A file can define multiple version- or role-specific branches with the same public metric namespace. On the first scrape, PG Exporter evaluates server facts and selects eligible branches; [`GET /explain`](/api/#get-explain) shows that plan for the connected target.

Across version branches, v1.8.0 defines **97 branches, 59 collector namespaces, and 462 distinct metric names** before histogram expansion. This count includes disabled collectors and two `HISTOGRAM` definitions. The number of series in a scrape depends on the selected branches, rows, labels, and histogram buckets.

Since v1.7.0, PgBouncer 1.26+ exposes the counter `pgbouncer_stat_total_client_login_count` for successful logins and the gauge `pgbouncer_stat_avg_client_login_count` for logins per second over the last statistics period, both labeled by `datname` (up from 96 branches and 460 distinct metric names in v1.6.1). Update the collector YAML and reload it; for custom configurations, merge both the new `pgbouncer_stat_126` branch and the `max_version: 12600` limit on `pgbouncer_stat_124`. In addition, `pg_table`, `pg_index`, and `pg_seq` read through PostgreSQL statistics views so restricted catalog ACLs on `pg_index` and `pg_sequence` do not drop relation metrics. [PgBouncer login statistics](/design/target-state-contracts/#pgbouncer-login-stats) · [Precheck and discovery scheduling](/design/precheck-and-discovery-scheduling/#decisions)

Before upgrading PostgreSQL or replacing the collector configuration, review the [metric compatibility and migration tables](/compatibility/#metric-compatibility). They distinguish v1.5.0 label/state corrections, PG19 additions and semantic changes, and metrics removed at earlier PostgreSQL version boundaries, with checks for missing-series alerts.

**Since v1.8.0.** With the updated YAML, `pg_meta_info` uses `N/A` for `primary_conninfo`, `pg_seq_last_value` becomes a Gauge, and `pg_wait_count` excludes the backend running the query. Groups with no other backends disappear. `pg_xact_xnum` counts XIDs listed in the snapshot, so a read-only transaction without an XID does not contribute. The updated binary treats a discovered database named `pgbouncer` as PostgreSQL. A direct connection to that name still selects the PgBouncer admin protocol. [Collector changes](/design/collector-results/#observations)

## Find the raw metric behind a dashboard {#find-a-metric}

Pigsty’s PGSQL Database dashboard uses `pg:db:xact_commit_rate1m` to show commits per second for the selected database. Look up that name in Pigsty’s metric index to find the recording rule `rate(pg_db_xact_commit[1m])`. Pigsty’s `vmalert` evaluates the rule and writes the result to VictoriaMetrics. [PGSQL Database dashboard](https://pigsty.io/docs/pgsql/dashboard/database/pgsql-database/) · [Recording metric index](https://pigsty.io/docs/pgsql/metric/#recording-metric-index)

On the exporter host, filter `/metrics` to see the raw counter’s help text, type, and current samples.

```bash
curl -fsS http://127.0.0.1:9630/metrics |
  grep -E '^(# (HELP|TYPE) )?pg_db_xact_commit[ {]'
```

The `pg_db` collector reads `pg_stat_database.xact_commit` and labels each database’s cumulative count with `datname`. Pigsty adds the `ins` target label at scrape time so the dashboard can select an instance. [Published collector definition](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0610-pg_db.yml#L4-L27)

## Numbering Map {#numbering-map}

| Range | Area | Typical scope |
|:---|:---|:---|
| `0000` | Authoring reference | YAML schema and examples; no executable collector |
| `0100` | Identity and settings | Server identity, metadata, configuration limits |
| `0200` | Replication | senders, receivers, slots, subscriptions, origins |
| `0300` | Instance internals | I/O, storage, checkpoints, recovery, SLRU, shared memory |
| `0400` | Workload | WAL, sessions, waits, transactions, locks, query statistics |
| `0500` | Progress | VACUUM, indexing, clustering, and backup progress |
| `0600` | Database and logical replication | database counters, conflicts, publication/subscription state |
| `0700` | Relations | tables, indexes, functions, sequences, partitions |
| `0800` | Expensive relation analysis | size and bloat collectors |
| `0900` | PgBouncer | lists, databases, statistics, pools |
| `1000+` | Optional integrations | wait sampling, TimescaleDB, Citus, heartbeat |
{.full-width .wide .expand}

## Complete Inventory {#complete-inventory}

The file links open the published v{{< download-version >}} bundle. Since v1.7.1, the fatal PgBouncer `SHOW LISTS` query has a one-second TTL. [Cache behavior](/config/#cache-control-ttl)

| File | Namespace | Scope and requirement |
|:---|:---|:---|
| [`0000-doc.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0000-doc.yml) | config reference | YAML schema and collector authoring guide; no executable collector |
| [`0110-pg.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0110-pg.yml) | `pg` | Basic server information, with primary and replica branches |
| [`0120-pg_meta.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0120-pg_meta.yml) | `pg_meta` | Cluster metadata. The v1.8.0 YAML sets the `primary_conninfo` label to `N/A`. See [credential handling](/security/#protect-configuration-files). |
| [`0130-pg_setting.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0130-pg_setting.yml) | `pg_setting` | Shared settings and capacity limits |
| [`0210-pg_repl.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0210-pg_repl.yml) | `pg_repl` | Replication sender statistics |
| [`0220-pg_sync_standby.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0220-pg_sync_standby.yml) | `pg_sync_standby` | Synchronous standby status |
| [`0230-pg_downstream.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0230-pg_downstream.yml) | `pg_downstream` | Downstream replication client counts |
| [`0240-pg_slot.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0240-pg_slot.yml) | `pg_slot` | Replication slots; standby-aware on PG16+, PG19 invalidation reason support |
| [`0250-pg_recv.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0250-pg_recv.yml) | `pg_recv` | Replica WAL receiver; PG19 `connecting` status support |
| [`0260-pg_sub.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0260-pg_sub.yml) | `pg_sub` | Subscription statistics; PG19 sync-error and conflict counters |
| [`0270-pg_origin.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0270-pg_origin.yml) | `pg_origin` | Replication origins; disabled by default, may need extra privileges |
| [`0300-pg_io.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0300-pg_io.yml) | `pg_io` | `pg_stat_io` on PG16+, with a PG18+ branch |
| [`0310-pg_size.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0310-pg_size.yml) | `pg_size` | Database, WAL, and log sizes |
| [`0320-pg_archiver.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0320-pg_archiver.yml) | `pg_archiver` | Archiver process statistics |
| [`0330-pg_bgwriter.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0330-pg_bgwriter.yml) | `pg_bgwriter` | Background writer statistics, with a PG17+ branch |
| [`0331-pg_checkpointer.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0331-pg_checkpointer.yml) | `pg_checkpointer` | Checkpointer statistics; PG18+ completion and SLRU counters |
| [`0340-pg_ssl.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0340-pg_ssl.yml) | `pg_ssl` | SSL client connection counts |
| [`0350-pg_checkpoint.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0350-pg_checkpoint.yml) | `pg_checkpoint` | Checkpoint control information |
| [`0355-pg_timeline.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0355-pg_timeline.yml) | `pg_timeline` | Current timeline ID on primary or replica |
| [`0360-pg_recovery.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0360-pg_recovery.yml) | `pg_recovery`, `pg_recovery_prefetch` | Replica recovery and recovery-prefetch statistics |
| [`0370-pg_recovery_state.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0370-pg_recovery_state.yml) | `pg_recovery_state` | PG19 replica recovery state from `pg_stat_recovery` |
| [`0380-pg_slru.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0380-pg_slru.yml) | `pg_slru` | SLRU cache statistics on PG13+ |
| [`0390-pg_shmem.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0390-pg_shmem.yml) | `pg_shmem` | PG13+ shared memory allocations. Disabled by default. Requires schema `monitor` and permission to call the helper function `monitor.pg_shmem()`. |
| [`0400-pg_wal.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0400-pg_wal.yml) | `pg_wal` | WAL statistics on PG14+; PG19 adds full-page-image byte counters |
| [`0410-pg_activity.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0410-pg_activity.yml) | `pg_activity` | Backend counts by database and state |
| [`0420-pg_wait.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0420-pg_wait.yml) | `pg_wait` | Backend waits by wait-event type |
| [`0430-pg_backend.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0430-pg_backend.yml) | `pg_backend` | Backend counts grouped by `backend_type` |
| [`0440-pg_xact.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0440-pg_xact.yml) | `pg_xact` | Snapshot bounds and the number of in-progress XIDs listed in the snapshot |
| [`0450-pg_xact_age.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0450-pg_xact_age.yml) | `pg_xact_age` | PG10+ per-database open and idle-in-transaction age snapshot histograms |
| [`0460-pg_lock.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0460-pg_lock.yml) | `pg_lock` | Lock distribution by database and mode |
| [`0470-pg_lock_stat.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0470-pg_lock_stat.yml) | `pg_lock_stat` | PG19 cluster-wide lock wait and fast-path overflow counters |
| [`0480-pg_query.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0480-pg_query.yml) | `pg_query` | Query statistics; requires `extension:pg_stat_statements` |
| [`0510-pg_vacuuming.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0510-pg_vacuuming.yml) | `pg_vacuuming` | Primary-only VACUUM progress; PG18+ includes `delay_time` |
| [`0520-pg_indexing.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0520-pg_indexing.yml) | `pg_indexing` | Primary-only `CREATE INDEX` progress |
| [`0530-pg_clustering.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0530-pg_clustering.yml) | `pg_clustering` | Primary-only `CLUSTER` and `VACUUM FULL` progress |
| [`0540-pg_backup.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0540-pg_backup.yml) | `pg_backup` | Base backup progress on PG13+ |
| [`0610-pg_db.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0610-pg_db.yml) | `pg_db` | Per-database statistics; PG18+ parallel-worker counters |
| [`0620-pg_db_confl.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0620-pg_db_confl.yml) | `pg_db_confl` | Replica database conflict counters |
| [`0640-pg_pubrel.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0640-pg_pubrel.yml) | `pg_pubrel` | Table entries per publication and database, emitted for nonempty table sets |
| [`0650-pg_subrel.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0650-pg_subrel.yml) | `pg_subrel` | Subscription relation counts grouped by state |
| [`0660-pg_vacuum_score.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0660-pg_vacuum_score.yml) | `pg_vacuum_score` | PG19 primary-only autovacuum score summary from `pg_stat_autovacuum_scores` |
| [`0700-pg_table.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0700-pg_table.yml) | `pg_table` | Per-table statistics. PG16+ adds new-page update counts and PG18+ adds cumulative vacuum and analyze times. |
| [`0710-pg_index.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0710-pg_index.yml) | `pg_index` | Per-index statistics |
| [`0720-pg_func.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0720-pg_func.yml) | `pg_func` | Function execution statistics |
| [`0730-pg_seq.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0730-pg_seq.yml) | `pg_seq` | Sequence metrics |
| [`0740-pg_relkind.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0740-pg_relkind.yml) | `pg_relkind` | Relation counts by kind |
| [`0750-pg_defpart.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0750-pg_defpart.yml) | `pg_defpart` | Up to 64 default partitions per database, ordered by the row estimate in `pg_class.reltuples` |
| [`0810-pg_table_size.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0810-pg_table_size.yml) | `pg_table_size` | Per-table sizes; can be slow on large schemas |
| [`0820-pg_table_bloat.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0820-pg_table_bloat.yml) | `pg_table_bloat` | Disabled by default; requires auxiliary view `pg_table_bloat` |
| [`0830-pg_index_bloat.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0830-pg_index_bloat.yml) | `pg_index_bloat` | Disabled by default; requires auxiliary view `pg_index_bloat` |
| [`0910-pgbouncer_list.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0910-pgbouncer_list.yml) | `pgbouncer_list` | PgBouncer list metrics from the admin database |
| [`0920-pgbouncer_database.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0920-pgbouncer_database.yml) | `pgbouncer_database` | PgBouncer database metrics with version-specific branches |
| [`0930-pgbouncer_stat.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0930-pgbouncer_stat.yml) | `pgbouncer_stat` | PgBouncer per-database statistics with version-specific branches |
| [`0940-pgbouncer_pool.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0940-pgbouncer_pool.yml) | `pgbouncer_pool` | PgBouncer pool metrics with version-specific branches |
| [`1000-pg_wait_event.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/1000-pg_wait_event.yml) | `pg_wait_event`, `pg_wait_event_1s` | Wait sampling; requires `extension:pg_wait_sampling` |
| [`1800-pg_tsdb_hypertable.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/1800-pg_tsdb_hypertable.yml) | `pg_tsdb_hypertable` | Disabled by default; requires TimescaleDB and its information schema |
| [`1900-pg_citus.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/1900-pg_citus.yml) | `pg_citus_node` | Citus worker/coordinator inventory; requires `extension:citus` |
| [`2000-pg_heartbeat.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/2000-pg_heartbeat.yml) | `pg_heartbeat` | Disabled by default; requires `monitor.heartbeat` in the `postgres` database |
{.full-width .wide .expand}

> [!NOTE]
> **Since v1.6.0:** VACUUM, index-build, and CLUSTER progress remains cluster-wide. `relname` resolves names in the connected database and for system catalogs, and uses numeric OIDs for other databases' relations; discovery filters do not remove this coverage. Existing installations must update their collector YAML. See [progress database scope](/design/progress-database-scope/).

## Plan Before Enabling {#plan-before-enabling}

The planner selects branches by target type, server version, recovery role, database, extensions, schemas, username, and tags. Predicates run later, when a collector refreshes its results. After the first scrape, inspect the current plan for the main target:

```bash
curl -fsS http://127.0.0.1:9630/metrics >/dev/null
curl -fsS http://127.0.0.1:9630/explain
```

`/explain` returns plain text for selected collectors. Use `--log.level=debug` to see why a branch was excluded.

`pg_origin`, `pg_shmem`, both bloat collectors, the TimescaleDB collector, and `pg_heartbeat` use `skip: true`. Prepare their required permissions and objects before setting `skip: false`. The heartbeat collector reads a table maintained by a separate heartbeat writer.

### Replication origin permissions {#replication-origin-permissions}

`pg_origin` remains disabled by default. On PostgreSQL 14+ with standard catalog ACLs, an administrator must grant access in the exporter's **main connection database**, substituting the actual monitoring role for `monitor`:

```sql
GRANT SELECT ON pg_catalog.pg_replication_origin_status TO monitor;
GRANT EXECUTE ON FUNCTION
  pg_catalog.pg_show_replication_origin_status() TO monitor;
```

Then explicitly set `skip: false` for this collector in the configuration you load, reload or restart the exporter, and check its query errors and expected origin samples. `pg_monitor` membership alone is insufficient. PostgreSQL 13 and older also check for superuser inside the function, so these grants alone cannot enable direct access for an ordinary monitoring role; keep this optional collector disabled there. The exporter does not grant privileges automatically.

### Publication and subscription counts {#publication-and-subscription-counts}

`pg_pubrel_count` counts table entries returned by `pg_get_publication_tables()`. It excludes sequences, including on PG19. Empty and sequence-only publications produce **no series**, rather than an explicit zero.

`pg_subrel_count` counts `pg_subscription_rel` entries grouped by subscription and synchronization state. On PG19 this includes both tables and sequences. Table states are `i` (initialize), `d` (data copy), `f` (finished table copy), `s` (synchronized), and `r` (ready); PG19 sequences use `i` or `r`.

Do not treat equal publication/subscription counts as a replication-health test: the two collectors count different sets. Publication overlap, partition handling, refresh, and synchronization progress also affect the counts.

### Subscription identity and receiver states {#subscription-identity-and-receiver-states}

The v1.5.0 configuration corrects subscription identity and receiver states. Review these upgrade requirements when replacing an older collector configuration:

- Every `pg_sub_*` sample gains a `datname` label for the database owning the subscription. Together with `subname`, this distinguishes equal names in different databases. The existing `pg_sub_id` gauge is retained. The label change creates new time series; check label-sensitive PromQL joins and aggregations before rollout.
- On PG10–13, before deploying the new configuration, an administrator must run `GRANT SELECT (oid) ON pg_catalog.pg_subscription TO monitor;` in each database used as the exporter's **main connection database**. Granting it only in a subscription's database is insufficient. This does not grant access to `subconninfo`. PG14+ needs no extra grant under the standard catalog ACLs. Without this prerequisite, subscription queries fail and their metrics are absent; HTTP 200 alone does not prove a successful scrape.
- `pg_recv_state` uses the dictionary below in both current and legacy configurations. Codes 1–3 are reserved. PG9.6–18 has no `connecting` state. A missing receiver row remains absent; it is not filled with zero or a synthetic stopped sample.
- The legacy receiver query uses PG9.6-compatible scalar `substring()` to extract the host and port. On PG9.6, PostgreSQL still hides receiver details from non-superusers: only the PID is visible and the collector reports state -1. This SQL correction does not change database privileges.

| State | Code | State | Code |
|:---|---:|:---|---:|
| streaming | 0 | starting | 6 |
| stopping | 4 | waiting | 7 |
| connecting (PG19+) | 5 | restarting | 8 |
| unknown / NULL | -1 | stopped | 9 |

### Standby lag with pg_lag {#replica-lag}

Primaries report zero. **Since v1.8.0**, a standby estimates lag only when the WAL receiver visibly reports `streaming`. Disconnected receivers, archive-only recovery and hidden state give `NaN`. The v1.8.0 YAML reports zero when the receive and replay LSNs match. Otherwise it reports the age in seconds of the last replayed transaction.

**Unreleased [restart fix](https://github.com/pgsty/pg_exporter/issues/119).** After a standby restarts, the receive LSN can be behind the replay LSN even when replay has caught up. With streaming confirmed, the updated query reports zero whenever `receive_lsn <= replay_lsn`. To apply the fix, update the active `0110-pg.yml` or merged `pg_exporter.yml` and [reload the configuration](/api/#get-reload--post-reload). Replacing the binary alone leaves the old SQL in place.

On PG10+, a login without `pg_read_all_stats` privileges may see `NaN` even while streaming because the receiver status is hidden. The built-in `pg_monitor` role includes these privileges. Standbys on PG9.1–9.5 and ordinary monitoring logins on PG9.6 always get `NaN`. Do not grant `SUPERUSER` just to obtain a lag estimate.

Zero only indicates that replay caught up with locally received WAL. The receiver may still be unaware of a network interruption. A threshold such as `pg_lag > 1` also misses unknown values. [Check the receiver separately](/compatibility/#missing-metric-alerts) where continuous streaming is expected. Neither `pg_up` nor `/replica` tests replication progress. [Design and verification](/design/replication-collector-contracts/#replica-lag)

PG9.6+ grants EXECUTE on `pg_catalog.pg_stat_get_wal_receiver()` by default. If system function permissions have been restricted, run `SELECT has_function_privilege('pg_catalog.pg_stat_get_wal_receiver()', 'EXECUTE')` as the monitoring login before rollout. A false result will cause the base query to fail. Replace the entire `CASE … END AS lag` in the standby branch with `NULL::float AS lag` to retain the other metrics. Revoking only read access to the receiver view still allows the base query to report unknown lag.

## Cardinality and Cost {#cardinality-and-cost}

Per-relation and per-query collectors are the main cardinality drivers. Review these before enabling them on a large estate:

- Per database, `pg_table` selects up to 256 relations by `relpages`, `pg_index` up to 512 indexes by `idx_tup_read`, and `pg_func` up to 128 schema-qualified function names by total time. Overloaded functions with the same name are grouped. `pg_seq` returns up to 128 sequences: since v1.7.0, `pg_table`, `pg_index`, and `pg_seq` break ties by ascending OID (`pg_seq` excludes other sessions' temporary schemas and reports `NaN` for `pg_seq_last_value` while keeping I/O counters when the role lacks `USAGE` or `SELECT` on a sequence).
- `pg_query` filters `pg_stat_statements` to `userid != 10` and `calls > 4`, then groups by database and query ID and returns the 128 groups with the most calls, or all groups if fewer qualify. Check [extension compatibility](/compatibility/#pg-stat-statements) after a major upgrade and [tracking on the monitoring login](/deploy/#monitoring-sql) if monitoring SQL dominates the ranking.
- `pg_table_size` returns up to 256 ordinary tables per database by total size. The optional table and index bloat queries each return up to 64 rows, ordered by the total size in bytes of the table or index, largest first. The row limits bound the output, while calculating and sorting the candidates can still be expensive.
- Wait-event sampling uses an extension and can emit dimensions that vary with workload.

Use `ttl` to limit how often expensive SQL runs. Set `timeout` from measured query duration. The scrape timeout must allow for the complete collection pass, including all discovered databases. Compare `pg_exporter_scrape_duration` and the series count before and after a change.

## Customize Collectors {#customize-collectors}

Start with a copy of the complete configuration directory. Put local definitions in a later file, such as `9990-local.yml`. To replace an existing branch, use its exact top-level key and provide the full definition; directory loading replaces the whole branch. Give new branches unique keys and keep version ranges for the same metric family separate.

Select that directory explicitly and validate it:

```bash
pg_exporter --config=/path/to/collectors --dry-run
# Run this command in one terminal.
PG_EXPORTER_CONFIG=/path/to/collectors pg_exporter

# In another terminal, scrape first, then inspect the plan.
curl -fsS http://127.0.0.1:9630/metrics >/dev/null
curl -fsS http://127.0.0.1:9630/explain
```

The complete collector schema, query-to-metric mapping, tags, predicates, cache behavior, timeout semantics, and histogram rules are documented in [Collector Configuration](/config/).
