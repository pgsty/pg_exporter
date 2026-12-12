---
title: "Compatibility"
linkTitle: "Compatibility"
description: "Supported PostgreSQL and PgBouncer versions, release artifacts, architectures, and deployment constraints"
weight: 40
icon: fa-solid fa-layer-group
categories: [Reference]
---

Choose an artifact for the exporter host and a collector configuration for the database version. Then install any views or extensions required by the collectors you enable. This page describes the default configuration in v{{< param version >}} and the separately maintained legacy bundle.

## Database Targets {#database-targets}

| Target | Status | Configuration |
|:---|:---|:---|
| PostgreSQL 10-18 | Default support | `pg_exporter.yml` / `config/` |
| PostgreSQL 19 | Version-specific branches included | Default config; check queries against your server build |
| PostgreSQL 9.1–9.6 | Legacy collectors | `legacy/pg_exporter.yml` from the matching source version. [Installation](/install/#compatibility) |
| PostgreSQL 9.0 and older | Unsupported | — |
| PgBouncer 1.8+ | Version-specific collectors | `0910`-`0940` collector files; connect to the admin database |
{.full-width .wide .expand}

PostgreSQL 19 selects new branches for recovery, lock statistics, autovacuum scores, WAL, and subscriptions. The WAL receiver and replication slot collectors reuse branches shared with earlier versions. After the first scrape, check `/stat` for query errors on your server build.

The bundled PgBouncer collectors require 1.8 or later. That version changed the `SHOW STATS` fields used by these queries. The latest configured branches have no upper version bound. When you upgrade PgBouncer, check collector results against the [upstream changelog](https://www.pgbouncer.org/changelog.html).

## Release Validation {#release-validation}

The v1.6.0 release baseline passed primary collection as a non-superuser on PostgreSQL 9.2–9.6 with the legacy bundle, PostgreSQL 10–18 and 19 RC1 with the default bundle, and PgBouncer 1.26.1. PostgreSQL 10–13 used the documented subscription OID grant. Physical standby promotion, reconnect recovery, concurrent scrape/health/reload, HTTPS authentication, package installation, and upgrades from 1.5.0 were also tested. PostgreSQL 19 evidence refers to RC1. A follow-up verified PostgreSQL 9.1–9.6 with the legacy configuration at `282e19d` (included in the v1.6.1 source tag), covering tables with and without TOAST; see [installation](/install/#compatibility).

The v1.6.1 maintenance release passed the full race and Go 1.21 HTTP-mux test suites, module and generated-config gates, six-target cross-builds, RPM/DEB package installation and checksum checks (Debian 12 and Rocky Linux 9), published multi-arch Docker CA/TLS/payload and live streaming-primary verification, and non-superuser (`monitor`) live acceptance across PostgreSQL 9.1–9.6 (`legacy/pg_exporter.yml`), PostgreSQL 10–18 and 19 RC1 primaries (`pg_exporter.yml`), PostgreSQL 18 and 19 RC1 physical streaming standbys, and PgBouncer 1.26.1 with zero query errors. Windows, Linux ppc64le, and Intel macOS artifacts received build/checksum checks rather than runtime acceptance. The [v1.6.1 release note](/release/v1.6.1/#verification-scope) distinguishes CI from release-time tests on live targets.

The v1.7.0 release passes the full race and Go 1.21 HTTP-mux suites, `golangci-lint`, AST architecture guards, six-target cross-builds, RPM/DEB package installation and checksum checks, published multi-arch Docker CA/TLS/payload verification, Docker CI scraping with revoked `pg_index` / `pg_sequence` / `pg_extension` catalog grants, and non-superuser (`monitor`) live acceptance across PostgreSQL 9.1–9.6 (`legacy/pg_exporter.yml`), PostgreSQL 10–19.0 primaries, PostgreSQL 18 and 19 streaming standbys, and PgBouncer 1.8 through 1.26.1. See the [v1.7.0 release note](/release/v1.7.0/#verification-scope) for the exact CI and live target breakdown.

## Metric and Dashboard Compatibility {#metric-compatibility}

An exporter upgrade and a PostgreSQL major-version upgrade can change different parts of the metric contract. The comparisons below use the bundled SQL collectors at tags [`v1.4.1`](https://github.com/pgsty/pg_exporter/tree/v1.4.1/config), [`v1.5.0`](https://github.com/pgsty/pg_exporter/tree/v1.5.0/config), [`v1.6.0`](https://github.com/pgsty/pg_exporter/tree/v1.6.0/config), [`v1.6.1`](https://github.com/pgsty/pg_exporter/tree/v1.6.1/config), [`v1.7.0`](https://github.com/pgsty/pg_exporter/tree/v1.7.0/config), [`v1.7.2`](https://github.com/pgsty/pg_exporter/tree/v1.7.2/config), and [`v1.8.0`](https://github.com/pgsty/pg_exporter/tree/v1.8.0/config), including each column's `rename` setting. They describe exported metric names, not just PostgreSQL view columns or YAML filenames. Custom collectors and application-specific alert rules need their own review.

### Exporter v1.7.2 → v1.8.0 {#exporter-180-metrics}

You can upgrade the binary and collector configuration separately. Both binaries read either version of the YAML. Check which file the service loads, especially when using packages, templates or mounted files.

| Change | Upgrade check |
|---|---|
| `pg_lag` reports `NaN` when the standby cannot confirm streaming | For continuous replication, [check receiver state and missing samples](#missing-metric-alerts) separately. Numeric thresholds miss `NaN`. |
| `pg_meta_info` sets `primary_conninfo` to `N/A` | Update filters that match the old label value. Historical series retain their original values. |
| `pg_seq_last_value` becomes a Gauge | Review panels using `rate()` or `increase()`. Read the position directly or use `delta()` to show net change. |
| `pg_wait_count` excludes the collecting backend | A group disappears when it contains no other backends. |

After the binary upgrade, expired role snapshots return `503 unknown`. The default lifetime is 2.1 seconds. Check how your load balancer handles [HTTP health responses](/api/#get-up). [v1.8.0 upgrade guide](/release/v1.8.0/#upgrade)

### Exporter v1.7.1 → v1.7.2 {#go-1275}

v1.7.2 rebuilds the exporter with Go 1.27.5. The default and PostgreSQL 9.x collector bundles are byte-for-byte identical to v1.7.1. Existing CLI flags, metric names, labels and scrape settings carry over. [v1.7.2 release notes](/release/v1.7.2/)

### Exporter v1.7.0 → v1.7.1 {#shared-scrapes}

The v1.7.1 tag points to `4a5d241`. The pre-release build at `2681679` passed primary, streaming-standby and auto-discovery checks as a non-superuser on all 16 versions from PostgreSQL 9.1–9.6 and 10–19. Metric names, label keys and types carry over from v1.7.0.

During collection, concurrent metrics requests share one pass. Each exporter admits up to 32 HTTP requests, including slow writers. `promhttp_metric_handler_requests_total` counts responses by status and `pg_exporter_scrape_total_count` counts collection passes. Existing v1.6.0–v1.7.0 packages have the two-request limit. [Scrape lifetime](/design/scrape-lifetime/#shared-scrapes)

For result TTLs above ten seconds, the next eligible pass retries a failed refresh. Repeated failures back off to the configured TTL. Short TTLs, explicit cache bypass, and the full TTL for canceled unbounded queries retain their existing behavior. Query error counts include passes served from the error cache. Both collector bundles set the fatal PgBouncer `SHOW LISTS` TTL to one second. Sites maintaining their own YAML can copy that setting to pick up the shorter interval. [Cache control](/config/#cache-control-ttl)

A same-name database replacement invalidates that database’s collector state on the first successful precheck. If catalog privileges are restricted by column, grant read access to `pg_catalog.pg_database.oid` and `datname` on each monitored database. [Database replacement](/design/target-state-contracts/#database-replacement) · [Monitoring role](/security/#use-a-dedicated-database-role)

Use the v1.7.1 legacy YAML on PostgreSQL 9.x standbys. On 9.1, `pg_db_age` and `pg_table_age` report `NaN` and the remaining samples stay available. On 9.1–9.3, the replay-pause gauge reports `NaN` for a non-superuser. On 9.6, `pg_recovery` reads the recovery positions from the `*_location` columns.

### Exporter v1.6.1 → v1.7.0 {#exporter-170-metrics}

No existing PostgreSQL metric names, label keys, types, histogram buckets, CLI flags, or HTTP routes are removed or renamed. In v1.7.0, the default bundle defines **58 YAML files, 97 branches, 59 namespaces, and 462 distinct metric definitions** (legacy bundle: **39 files, 61 branches, 38 namespaces, 299 metric definitions**):

| Surface | Change | Upgrade action |
|:---|:---|:---|
| `pgbouncer_stat_total_client_login_count`, `pgbouncer_stat_avg_client_login_count` | New Counter and Gauge labeled by `datname` in `pgbouncer_stat_126` (`min_version: 12600`); `pgbouncer_stat_124` sets `max_version: 12600` | Deploy the new YAML; for custom PgBouncer configs, merge both the new `126` branch and the `124` upper bound |
| PgBouncer 1.8 `SHOW VERSION` | Two-part version strings (`1.8`) parse as `10800`, fixing HTTP 500 on `/metrics` | Upgrade the binary |
| `pg_table_*`, `pg_index_*`, `pg_seq_*` | Read through PostgreSQL statistics views without requiring direct `pg_index` or `pg_sequence` grants; Top-256 / Top-512 / Top-128 cutoffs break ties by ascending OID; unprivileged sequences emit `pg_seq_last_value` as `NaN` while keeping block I/O counters | Deploy the new YAML; expect deterministic boundary selection on tied relations and grant sequence `USAGE` or `SELECT` if `last_value` is required |
| PostgreSQL connections and precheck | Startup sends the `lib/pq`-resolved `application_name` (`pg_exporter` when empty); `postgresPrecheck` runs in 1 RTT (`postgresForkedMetadataSQL` skips `pg_database`); pool `connMaxLifeTime` staggers across `10m`–`12m` | Upgrade the binary; set `application_name` in the URL or `PGAPPNAME` if overriding the session name |
| Auto-discovered databases | Up to 4 peripheral databases collect concurrently (`MaxConn = 1` each); database-local errors on the main target preserve previously discovered databases, while dial failures and `57P03` across all hosts skip them | Budget `3 + N` connections per PostgreSQL exporter for the main pool and N visited child databases that remain monitored. Sum the budgets of processes sharing the role on the same instance |
| `/metrics`, `--web.config.file`, and directory configs | Optional `Accept: text/plain; version=1.0.0` (`0.0.4` default); live `rate_limit` reloads; `.yml`/`.yaml` directory symlinks followed (cycles skipped with warning); equal-priority branches ordered by branch name | Optional; keep `pg_exporter/exporter` Go callers updated for terminal `Close()` and instance-scoped `Reload()` |
{.full-width .wide .expand}

### Exporter v1.6.0 → v1.6.1 {#exporter-161-metrics}

No built-in SQL metric names, label keys, types, buckets, HTTP routes, or CLI flags change. The default bundle retains 58 YAML files, 96 branches, 59 namespaces, and 460 distinct metric definitions. The following SQL value and runtime edge-case fixes ship in v1.6.1:

| Surface | Change | Upgrade action |
|:---|:---|:---|
| `pg_table_age`, scan totals, and row estimates | All four branches report zero for `relfrozenxid = 0`; nullable terms no longer erase valid scan/tuple totals; nullable row estimates default to zero | Deploy the new YAML; review partitioned-parent freeze-age alerts and corrected indexless-table values |
| `pg_table_size_*` | Excludes `pg_temp*` and `pg_toast*` schemas as well as the catalog/information schemas | Deploy the new YAML to avoid querying another session's temporary tables |
| `pg_activity_max_*_duration` | Negative state, transaction, and session durations clamp to zero | Deploy the new YAML |
| `pg_tsdb_hypertable_*` | Quotes schema and hypertable names correctly | Deploy the new YAML if enabling this optional collector |
| Duplicate scalar rows | Repeated label tuples fail that collector; non-fatal failures allow other collectors to continue. Histogram-only queries still aggregate repeated tuples | Ensure scalar queries return one row per label tuple; fix cross-collector collisions separately |
| Numeric options and self-metrics | `scale` / `default` must be finite; invalid namespaces fail startup; build-info fields cannot be overwritten | Review custom YAML and constant labels; upgrade the binary |
| Child-database pools | Removed or replaced targets close old pools safely; reload reuses pools and invalidates plans | Upgrade the binary; reload is not a connection-pool reset |
| systemd reload | Packaged unit gains `ExecReload` | Refresh the unit with `daemon-reload`; restart for binary changes, reload for YAML-only changes |
{.full-width .wide .expand}

### Exporter v1.5.0 → v1.6.0 {#exporter-160-metrics}

No built-in SQL metric names, label keys, types, or units change on the same PostgreSQL version. The bundle still has 460 distinct metric definitions. The following behavior and label values do change:

| Surface | Change | Upgrade action |
|:---|:---|:---|
| `pg_vacuuming_*`, `pg_indexing_*`, `pg_clustering_*` | Foreign-database user relations use numeric OIDs in `relname`; connected-database and system-catalog names still resolve | Deploy the new YAML; retain `datname` and `pid` in dashboards and expect new label values |
| `/up` and role routes | Only health probes update HTTP state after initialization | A reachable target can return 200 even when a fatal collector makes `pg_up 0`; choose the signal appropriate to the alert |
| Scrape error counters | Interrupted passes do not add target errors | Use query-level errors and logs for individual query failures; see [API](/api/) |
| `/metrics` overlap | Two admitted requests; cancelable waiting; excess or expired collection returns 503 | Keep scrapers within the admission limit and check their time budgets |
| PgBouncer pool | Maximum connections increase from one to two | Allow one collection connection and one probe connection |
{.full-width .wide .expand}

The historical v1.6.0, v1.5.0, and PostgreSQL-version migrations still apply when upgrading from older versions. v1.7.0 does not add the experimental `snort` components.

### Exporter v1.4.1 → v1.5.0 {#exporter-150-metrics}

With the same PostgreSQL version, **no bundled SQL metric names are added, removed, or renamed**, and metric types and units remain unchanged. The following changes still require dashboard and alert review:

| Metric | Change in the v1.5.0 configuration | Migration action |
|:---|:---|:---|
| `pg_sub_*` | Every sample adds the owning database's `datname` label; `pg_sub_id` remains a Gauge. | Preserve `datname` and `subname`, plus target identity, in joins and per-subscription aggregations. A join using only `subname` can become ambiguous across databases. New label sets create new series and can restart an alert's pending period. |
| `pg_recv_state` | Keeps `streaming=0`, `stopping=4`, `connecting=5` (PG19+), and unknown/NULL `=-1`; adds `starting=6`, `waiting=7`, `restarting=8`, `stopped=9`. These four states previously fell through to `-1`. | Update Grafana value mappings and rules that only recognize `-1` or the old 0–5 range. Codes 1–3 are reserved; `startup`, `catchup`, and `backup` were sender states mistakenly listed for this receiver metric. No receiver row still means no sample. |
| `pg_subrel_count`, `pg_pubrel_count` | HELP text clarifies existing table/sequence counting; this release does not change their SQL, labels, or values. | Do not compare these counts as if they represented the same set of objects. See the PG19 behavior below. |
{.full-width .wide .expand}

These corrections require deploying the updated YAML as well as the binary. On PG10–13, the subscription collector also needs the [subscription OID grant](/collectors/#subscription-identity-and-receiver-states); otherwise its metrics disappear because the query fails. See the [replication design record](/design/replication-collector-contracts/) for the compatibility decisions.

### PostgreSQL 18 → 19 with the v1.5.0 configuration {#postgresql-19-metrics}

**No metric names from the PG18 branches are removed or renamed by switching to the PG19 branches.** PostgreSQL 19 collector support first shipped in [Exporter v1.3.0](/release/v1.3.0/); the behavior below is inherited by v1.5.0. It is separate from the label and receiver corrections above. PostgreSQL acceptance evidence is for 19 RC1.

| Metric or family | PG19 behavior | Dashboard / alert impact |
|:---|:---|:---|
| `pg_sub_sync_error_count` | Retained as `sync_table_error_count + sync_seq_error_count`; on PG15–18 it counts initial table synchronization errors only. | Existing all-sync-error alerts keep a metric to query, but now include sequence synchronization errors. Review thresholds; this is a broader meaning under the same name. |
| `pg_sub_sync_table_error_count`, `pg_sub_sync_seq_error_count` | Separate new Counters for table and sequence synchronization errors. | Use the table counter to retain table-only semantics on PG19. Do not add these counters to `pg_sub_sync_error_count`, which already includes both. |
| `pg_sub_confl_*`, `pg_sub_reset_time`, `pg_sub_has_worker` | Adds eight conflict Counters, a statistics-reset timestamp Gauge, and a leader-apply-worker presence Gauge. The PG19 query starts from subscription statistics and keeps a subscription row even without an apply worker. | Use `pg_sub_has_worker == 0` for an expected-running subscription on PG19; the continued presence of `pg_sub_id` does not prove that a worker is running. Account for intentionally disabled subscriptions. |
| `pg_subrel_count` | Counts both tables and sequences, grouped by `datname`, `subname`, and `state`. Sequences use `i` or `r`; tables use `i`, `d`, `f`, `s`, or `r`. | A table-only panel can now include sequences. There is no relation-kind label to separate them. `pg_pubrel_count` still counts tables only and emits no series for an empty or sequence-only publication. |
| `pg_wal_fpi_bytes` | New Counter for full-page-image WAL bytes. | Additive. Existing `pg_wal_bytes` and `pg_wal_fpi` retain their names and meanings; the new metric is not a replacement for either. |
| `pg_lock_stat_waits`, `pg_lock_stat_wait_time`, `pg_lock_stat_fastpath_exceeded` | New Counters by `locktype`; wait time is exported in seconds. Wait statistics count waits longer than `deadlock_timeout`. | These complement the current lock distribution in `pg_lock_count`; they do not replace it or measure every short lock wait. |
| `pg_recovery_state_*` | Nine new recovery-state metrics, selected only on replicas. | Additive to `pg_recovery_*`; absence on a primary is expected. Review the metric's type before applying `rate()`. |
| `pg_vacuum_score_*` | Eleven new Gauges summarizing autovacuum scores and candidate counts per database, selected only on primaries. | Additive; absence on replicas or older servers is expected. These are current scores/counts, not cumulative event Counters. |
{.full-width .wide .expand}

Exact definitions are in the tagged [subscription](https://github.com/pgsty/pg_exporter/blob/v1.5.0/config/0260-pg_sub.yml), [subscription relation](https://github.com/pgsty/pg_exporter/blob/v1.5.0/config/0650-pg_subrel.yml), [WAL](https://github.com/pgsty/pg_exporter/blob/v1.5.0/config/0400-pg_wal.yml), [lock](https://github.com/pgsty/pg_exporter/blob/v1.5.0/config/0470-pg_lock_stat.yml), [recovery](https://github.com/pgsty/pg_exporter/blob/v1.5.0/config/0370-pg_recovery_state.yml), and [autovacuum](https://github.com/pgsty/pg_exporter/blob/v1.5.0/config/0660-pg_vacuum_score.yml) collectors.

For a mixed PG15–19 fleet using the v1.5.0 configuration, this expression preserves **table-only** synchronization-error rates. The left side takes precedence where the PG19 metric exists; labels and target selectors must agree:

```promql
rate(pg_sub_sync_table_error_count[5m])
or
rate(pg_sub_sync_error_count[5m])
```

### Upgrading from PG17 or earlier {#older-postgresql-metrics}

An upgrade straight to PG19 also crosses earlier PostgreSQL metric boundaries. The following names are absent on PG19 with the v1.5.0 bundle; their disappearance is **not new in Exporter v1.5.0 or PostgreSQL 19**.

| Old metric | First absent on | Replacement or action |
|:---|:---|:---|
| `pg_bgwriter_checkpoints_timed` | PG17 | `pg_checkpointer_timed` |
| `pg_bgwriter_checkpoints_req` | PG17 | `pg_checkpointer_req` |
| `pg_bgwriter_checkpoint_write_time` | PG17 | `pg_checkpointer_write_time` (seconds) |
| `pg_bgwriter_checkpoint_sync_time` | PG17 | `pg_checkpointer_sync_time` (seconds) |
| `pg_bgwriter_buffers_checkpoint` | PG17 | `pg_checkpointer_buffers_written` |
| `pg_bgwriter_buffers_backend`, `pg_bgwriter_buffers_backend_fsync` | PG17 | Review `pg_io_writes` / `pg_io_fsyncs` with the intended backend `type`, `object`, and `context`. These are not direct renames: I/O operations and buffer counts need not have identical scope or units. |
| `pg_wal_write` | PG18 | `pg_io_writes{object="wal"}` |
| `pg_wal_sync` | PG18 | `pg_io_fsyncs{object="wal"}` |
| `pg_wal_write_time` | PG18 | `pg_io_write_time{object="wal"}` (seconds) |
| `pg_wal_sync_time` | PG18 | `pg_io_fsync_time{object="wal"}` (seconds) |
{.full-width .wide .expand}

The `pg_checkpointer_*` names above are already provided by the v1.5.0 configuration on PG10–16, using aliases for the old SQL columns. Prefer those names for a mixed-version dashboard. PG18+ also exposes `pg_checkpointer_done` for completed checkpoints; `timed` and `req` count scheduled/requested checkpoints and should not be treated as a completed-work total. Checkpointer statistics on PG17+ include restartpoint activity where documented.

WAL I/O moves to a view with `type`, `object`, and `context` dimensions, so replacing a name alone is insufficient. For example, a per-target WAL write rate on PG18+ is:

```promql
sum by (job, instance) (rate(pg_io_writes{object="wal"}[5m]))
```

Keep any additional cluster/target labels required by your setup, review the chosen backend scope, and check timing settings before comparing historical values. PG18+ also adds `pg_io_read_bytes`, `pg_io_write_bytes`, and `pg_io_extend_bytes`; use these for byte throughput rather than assuming a fixed byte count per operation. See the tagged [I/O](https://github.com/pgsty/pg_exporter/blob/v1.5.0/config/0300-pg_io.yml), [background-writer](https://github.com/pgsty/pg_exporter/blob/v1.5.0/config/0330-pg_bgwriter.yml), and [checkpointer](https://github.com/pgsty/pg_exporter/blob/v1.5.0/config/0331-pg_checkpointer.yml) definitions and [PostgreSQL 18 migration notes](https://www.postgresql.org/docs/18/release-18.html).

### Detect missing metrics before alerts go silent {#missing-metric-alerts}

A Prometheus alert whose expression returns an empty vector has no active alert instances. HTTP 200, Prometheus `up == 1`, or `pg_up == 1` does not establish that every collector or alert expression still works. See [Prometheus alert evaluation](https://prometheus.io/docs/prometheus/latest/configuration/alerting_rules/).

1. Merge and deploy the matching YAML, preserving local customizations. On a representative target of each version and role, scrape `/metrics`, inspect `/explain` and `/stat`, and check `pg_exporter_query_scrape_error_count` and the logs for collector failures.
2. Evaluate the actual dashboard, recording-rule, and alert expressions. Check names, label joins, units, state mappings, and returned series; wait for enough samples to fill `rate()` windows. An empty result is not a healthy zero.
3. Test alert rules with both expected data and missing-series input (`promtool check rules` checks syntax; `promtool test rules` can check behavior). A successful exporter test does not validate downstream dashboards.
4. Add per-target missing-metric checks only where that metric is expected for the server version, role, and configured objects. Do not hide missing input with a blanket `or vector(0)`.

For example, if `job="pg19"` contains only PG19 targets expected to expose the bundled WAL collector, this rule detects a missing `pg_wal_bytes` on each otherwise healthy target:

```yaml
groups:
  - name: pg-exporter-compatibility
    rules:
      - alert: PgWalMetricMissing
        expr: (pg_up{job="pg19"} == 1) unless on (job, instance) pg_wal_bytes{job="pg19"}
        for: 5m
        labels:
          severity: warning
        annotations:
          summary: "Expected WAL metric is missing from a healthy PostgreSQL target"
```

Adapt the selector and matching labels to your target identity; monitor `up` and `pg_up` failures separately. For a known individual target, [`absent_over_time()`](https://prometheus.io/docs/prometheus/latest/querying/functions/#absent_over_time) is another option. A fleet-wide `absent(metric)` alone cannot detect one missing target while others still emit the metric. Likewise, `pg_recv_state != 0` cannot detect a receiver row that has disappeared; streaming-standby monitoring needs a separate expected-receiver presence check.

For example, suppose every standby in `job="pg-stream"` should stream continuously and the login can see receiver state. The expression below detects both unhealthy states and missing samples per target. Allow time for receiver cache refresh and brief reconnects. Exclude archive-only recovery.

```promql
((pg_up{job="pg-stream"} == 1) and on (job, instance)
 (pg_in_recovery{job="pg-stream"} == 1))
unless on (job, instance) (pg_recv_state{job="pg-stream"} == 0)
```

## v{{< download-version >}} Release Artifacts {#release-artifacts}

| Artifact | Operating system | Architectures |
|:---|:---|:---|
| Tarball | Linux | amd64, arm64, ppc64le |
| Tarball | macOS | amd64, arm64 |
| Tarball | Windows | amd64 |
| RPM | RHEL-compatible Linux | x86_64, aarch64, ppc64le |
| DEB | Debian/Ubuntu-compatible Linux | amd64, arm64, ppc64el (asset filename uses `ppc64le`) |
| Docker image | Linux container | amd64, arm64 |
{.full-width .wide .expand}

Release archives include the binary, merged default configuration, license, environment file, and systemd unit. The archives and RPM/DEB packages carry the default configuration for PostgreSQL 10 and later. For PostgreSQL 9.1–9.6, obtain the legacy YAML from the matching source version. The packaged systemd service is for Linux. [Installation instructions](/install/#compatibility)

> [!NOTE] RPM name since v1.4.1
> The GitHub RPM uses the package name and filename prefix `pg-exporter`. It provides and obsoletes the former package name `pg_exporter`. The executable is still `pg_exporter` and the configuration is `/etc/pg_exporter.yml`. See the [package comparison](/install/#file-layout) for `pigsty-infra` builds.

## Container Constraints {#container-constraints}

The `scratch` image includes the system CA bundle and license, but no shell. Publicly trusted certificates can use the bundled roots; mount your private CA and set `sslrootcert` when using a private PKI with `sslmode=verify-ca` or `verify-full`.

## Collector-Level Requirements {#collector-level-requirements}

Collector selection also depends on the target database:

- `primary` / `replica` tags restrict execution by recovery role.
- `dbname:`, `extension:`, `schema:`, and `username:` tags require matching facts.
- Predicate queries can perform additional runtime checks.
- Disabled-by-default collectors (`skip: true`) must be intentionally enabled.
- Auxiliary-view collectors such as table/index bloat require their views and privileges.

Scrape `/metrics` once, then use [`/explain`](/api/#get-explain) to inspect the current plan and `/stat` to check query results. [Bundled Collectors](/collectors/) lists the prerequisites for each file.

### pg_stat_statements after a major upgrade {#pg-stat-statements}

`pg_query` runs once in the exporter's **main connection database**. The `extension:pg_stat_statements` tag checks only for installation there. The server version selects the SQL branch, while the extension definitions in that database determine the available result columns. Installing the extension only in an auto-discovered database leaves this collector inactive.

| PostgreSQL | Collector | Upstream interface | Key fields |
|---|---|---|---|
| 9.1–9.3 | Legacy `pg_query_91` | 1.0–1.1, view | `md5(query)`, `total_time` |
| 9.4–9.6, 10–12 | Legacy `pg_query_94`, default `pg_query_10` | 1.2–1.7, `pg_stat_statements(false)` | `queryid`, `total_time`, `blk_*_time` |
| 13–16 | `pg_query_13` | 1.8–1.10, same function | `total_exec_time`, `wal_bytes`, `blk_*_time` |
| 17–19 | `pg_query_17` | 1.11–1.13 verified, same function | `total_exec_time`, `wal_bytes`, `shared_blk_*_time` |
{.wide .expand}

Each row summarizes interfaces shipped across that group of servers. Individual servers may offer only part of the range. On PG18, version 1.11 works even though the default is 1.12, while 1.10 lacks the shared block timing columns. [Check the function itself](/troubleshooting/#pg-query) before acting on a version mismatch. The upstream upgrade scripts show the changes to the [Boolean argument and queryid](https://github.com/postgres/postgres/blob/REL_18_STABLE/contrib/pg_stat_statements/pg_stat_statements--1.1--1.2.sql), [execution time and WAL](https://github.com/postgres/postgres/blob/REL_18_STABLE/contrib/pg_stat_statements/pg_stat_statements--1.7--1.8.sql) and [shared block timing](https://github.com/postgres/postgres/blob/REL_18_STABLE/contrib/pg_stat_statements/pg_stat_statements--1.10--1.11.sql).
