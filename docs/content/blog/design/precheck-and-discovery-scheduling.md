---
title: "Single-RTT Precheck, Connection Lifetime, and Bounded Multi-Database Collection"
linkTitle: "Precheck & Discovery Scheduling"
date: "2026-12-06T00:00:00+08:00"
lastmod: "2026-12-06T00:00:00+08:00"
authors: [Vonng]
categories: [design]
tags: [Design, PostgreSQL, Reliability]
summary: "Shipped in v1.7.0: one-round-trip prechecks, staggered connection recycling, and up to four concurrent database scrapes. Known databases keep collecting through a main database catalog error."
---

> **Status:** Shipped in v1.7.0.<br>
> **Decision / Last verification:** 2026-12-06.<br>
> **Scope:** v1.7.0 at source `364287d` on `main` with Go 1.27.4 and `github.com/lib/pq` v1.12.3. Covers PostgreSQL prechecks, connection lifetime, scheduling of discovered databases, and sampling and privileges for the bundled table, index, and sequence collectors.<br>
> **Delivery:** Tag `v1.7.0` points to `364287d`; [CI](https://github.com/pgsty/pg_exporter/actions/runs/47618555358) and the [Release workflow](https://github.com/pgsty/pg_exporter/actions/runs/47618725301) passed, and the GitHub Release, archives, RPM/DEB packages, checksums, and multi-arch Docker images are published. Production deployment and production-load verification remain separate.

## Context {#context}

After deciding to [retain Go `lib/pq`](/design/driver-compatibility/) and [reject cross-collector SQL batching](/design/libpq-batching/), four practical bottlenecks remained on multi-database, large-schema, and higher-RTT PostgreSQL targets:

1. **Two round trips per database per scrape in `postgresPrecheck`.** Every scrape issued `SHOW server_version_num;` followed by `postgresMetadataSQL` on the main target and on every auto-discovered database, even when every collector hit its TTL cache. Forked peripheral servers also queried `pg_database` on every scrape despite never running database auto-discovery.
2. **Synchronized one-minute pool recycling.** `connMaxLifeTime` was fixed at `1m`. Auto-discovered pools created together reconnected in lockstep every 60 seconds, amplifying TLS/SCRAM handshakes under the default 100 ms `--connect-timeout`. Because `pg_table_size` runs on a 300-second TTL, every refresh also landed on a brand-new backend with a cold relcache.
3. **Outage timeout multiplication across discovered databases.** All auto-discovered databases live on the same PostgreSQL instance. When the instance became unreachable and the main precheck failed, the exporter still attempted every discovered database serially, multiplying connection timeouts across the whole scrape.
4. **Serial accumulation across discovered databases.** Collecting 10–30 databases one by one over a remote link serialized every database's precheck and expired collectors even though each peripheral `Server` already owns an independent single-connection pool.

## Decisions {#decisions}

### 1. Single-RTT precheck and forked-DB metadata narrowing {#single-rtt-precheck}

`postgresPrecheck` now reads `pg_catalog.current_setting('server_version_num')::int` in the same `SELECT` as `current_catalog`, `current_user`, `pg_catalog.pg_is_in_recovery()`, `pg_namespace`, and `pg_extension`.

- On the primary target (or any `Server` with an `onDatabaseChange` callback), the query retains the `pg_database` subquery (`postgresMetadataSQL`).
- On auto-discovered peripheral databases (`Forked == true` and `onDatabaseChange == nil`), the precheck runs `postgresForkedMetadataSQL`, omitting the `pg_database` subquery and discovery diff and recording only the server's own database in `s.Databases`.

In the v1.7.1 candidate, a discovered database looks up its own OID in `pg_database` during that same round trip. Only the primary enumerates the other databases under normal auto-discovery. [Same-name database replacement](/design/target-state-contracts/#database-replacement)

**Partial-failure and timeout contract:**

- One `s.GetConnectTimeout()` context budget covers the single precheck query.
- If the precheck fails (for example, `42501` when `pg_extension` access is revoked), `s.UP` is set to `false` and `s.Version` and `s.Planned` keep their previous values (`0` and `false` on a first failed check). The exporter no longer publishes a newly fetched `pg_version` from a failed initial precheck.
- `pg_catalog.current_setting('server_version_num')::int` is supported across PostgreSQL 9.1–19 and PgBouncer session/transaction forwarded databases. PgBouncer admin precheck (`SHOW VERSION;`) is unchanged.

### 2. Staggered 10–12 minute connection lifetime {#staggered-connection-lifetime}

`connMaxLifeTime` increases from `1m` to `10m`, plus a deterministic FNV-64a per-DSN jitter in `[0, 2m)` (`connLifetime()`).

- Distinct database pools stagger their recycling across a 2-minute window instead of reconnecting simultaneously.
- Connections stay warm across 300-second collectors such as `pg_table_size`, while still recycling every 10–12 minutes to bound PostgreSQL backend `CacheMemoryContext` growth and pick up graceful DNS/VIP updates.
- On a disposable PostgreSQL 18.7 instance with 2,000 tables and 4,000 indexes, keeping the backend warm cut `pg_table_size` shared buffer hits from **127,808 (168.7 ms)** on a cold backend to **279 (109.4 ms)** on a warm backend.

### 3. Keep failures within the affected database {#database-local-failures}

Discovery keeps the database list from the last successful main precheck. If the main database loses access to a catalog such as `pg_extension` (`42501`), the main scrape reports `pg_up 0`. Previously discovered databases still get their own prechecks and collectors. The same rule applies to a database-specific login error, a metadata query timeout, or a fatal collector error. Newly created databases join the list on the next successful precheck. At startup the list is empty until discovery first succeeds.

The exporter skips the remaining databases for the pass if the main precheck failed to dial the shared endpoint or PostgreSQL reported that it cannot accept connections (`57P03`). On a multi-host DSN, every reported host failure must meet that condition. A canceled request stops queued work as usual. This decision uses the precheck error and adds no probe to the scrape path.

### 4. Bounded concurrency (4) for auto-discovered databases {#bounded-concurrency}

`Exporter.collectPeripheralServers` scrapes auto-discovered databases with a fixed worker bound of **4** (`peripheralScrapeConcurrency = 4`).

- With 0 or 1 peripheral databases, no worker goroutines are spawned.
- With 2 or more peripheral databases, up to 4 databases collect concurrently. Each peripheral `Server` has its own `MaxConn = 1` pool and `Server.lock`, so parallel peripheral work never contends with the main target's 3-slot pool or independent 1-second health probe.
- Within each database, fatal collectors run first. Each group runs serially in deterministic `(Priority, Branch)` order.
- Under request cancellation or budget expiry, workers stop picking up queued databases immediately. Up to 4 already-started peripheral databases obey the existing [scrape lifetime](/design/scrape-lifetime/) rule: a started positive-timeout collector finishes within its own deadline and caches its result, while a negative-timeout collector cancels with the request.

### 5. Catalog permissions and stable sampling {#catalog-permissions}

The main configuration reads PostgreSQL statistics views for table, index, and sequence metrics. Direct reads of `pg_index` or `pg_sequence` made otherwise readable metrics disappear on installations with restricted catalog grants. Table statistics are looked up by OID after selecting the 256 tables with the most pages. The 512 indexes with the most entries read use the same ascending OID tie-breaker. At upgrade, ties at either cutoff can change which objects appear. Sequences are sampled in OID order up to the existing limit of 128. The role needs `USAGE` or `SELECT` on a sequence to read its last value. Without either, the exporter publishes `NaN` for that value and still reports its I/O counters.

The table shows median SQL execution times in milliseconds on a warm PostgreSQL 18.7 backend with 2,000 tables, 4,000 indexes, and 300 sequences.

| Collector | Before optimization | Direct catalog reads (`921755f`) | With statistics views |
|---|---:|---:|---:|
| `pg_table` | 12.52 | 1.45 | 2.37 |
| `pg_index` | 13.68 | 3.23 | 5.45 |
| `pg_seq` | 0.28 | 0.15 | 0.13 |

## Alternatives and Non-Goals {#alternatives-and-non-goals}

- **Two-result-set precheck (`SHOW server_version_num; SELECT …` via `Rows.NextResultSet()`):** Achieves the same 1 RTT and preserves `s.Version` when `pg_extension` fails on the first check, as tested in [libpq-batching](/design/libpq-batching/). Rejected because maintaining multi-result-set scanning in precheck adds complexity for a marginal benefit when `pg_up` is already `0`.
- **Unbounded peripheral concurrency or a new CLI concurrency flag:** Unbounded concurrency risks connection and CPU bursts on 50–100 database instances; a fixed small cap of 4 captures most multi-database latency gains without adding another public CLI flag and environment variable.
- **Caching forked-database prechecks across scrapes:** Adding a precheck TTL on peripheral servers would delay detection of schema/extension changes or per-database `CONNECT` revocations and require cross-server invalidation hooks. Keeping a 1-RTT `pg_database`-free precheck per scrape preserves full freshness.
- **Rewriting `0810-pg_table_size.yml`:** Live `EXPLAIN (ANALYZE, BUFFERS)` verification on PostgreSQL 18.7 (2,000 tables) showed the planner already defers `pg_relation_size`, `pg_indexes_size`, and `pg_total_relation_size(reltoastrelid)` to a `Result` node above `Sort` + `Limit 256` (153.7 ms original vs 146.2 ms subquery). Over 90% of runtime is the $O(N)$ `pg_total_relation_size(rel.oid)` filesystem `stat()` work needed for exact Top-256 ranking. Pre-filtering by `relpages` is approximate and can miss unanalyzed or index-bloated tables, so the exact query is retained.
- **Raising default `--connect-timeout` (100 ms) or YAML default `timeout` (0.1 s):** Retained to preserve fast failure on local deployments; operators targeting high-RTT instances should continue to configure `-T` and DSN `connect_timeout` explicitly.
- **No driver migration, no cross-collector pipelining, no primary multi-worker pool, and no background stale-while-revalidate refresh.**

## Invariants and Verification {#verification}

- Existing lock ordering (`Exporter.lock` → `Exporter.sLock` → `Server.lock` → `Server.dbMu`) and AST architecture guards (`arch_test.go`) remain intact.
- Deterministic unit and `-race` tests cover:
  - 1-query primary precheck, version/eligibility replanning, and partial-failure state preservation (`TestPrecheckReplansOnEligibilityChanges`);
  - `pg_database`-free forked precheck and explicit `onDatabaseChange` fallback (`TestForkedPrecheckSkipsDatabaseList`);
  - deterministic staggered connection lifetimes in `[10m, 12m)` (`TestServerConnLifetimeStaggered`);
  - discovered database samples and main error accounting across catalog errors, deadlines, failed dials, multi-host errors, fatal collector errors, and recovery (`TestPrimaryFailureScope`);
  - bounded concurrency capped at 4, cancellation stopping queued databases, and `RemoveServer` teardown safety while all 4 worker slots are occupied (`TestPeripheralServersBoundedConcurrencyAndCancellation`, `TestExporterCollectMetricsAndLifecycle`).
- Live disposable PostgreSQL 18.7 verification exercises real auto-discovery across multiple databases, bounded concurrent scrapes, primary stop/restart recovery, and full default bundle collection.
- The Docker CI test scrapes the bundled configuration after revoking catalog privileges. It checks the exact 256 tables, 512 indexes, and 128 sequences, including a restricted sequence. A new sequence value in the child database must reach `/metrics` while the main database reports `pg_up 0`.
- Under a monitoring login, all published columns of the affected collectors matched the pre-optimization SQL for fixtures below the limits. This was checked on PostgreSQL 9.1–9.6 with the legacy configuration, each PostgreSQL major from 10 to 19 with the main configuration, and a PostgreSQL 18.7 physical standby.

## Related Design Records {#related}

- [Why PgBouncer Forced the pgx Rollback](/design/driver-compatibility/)
- [Batching Collectors with Go lib/pq](/design/libpq-batching/)
- [Scrape Lifetime and Client Cancellation](/design/scrape-lifetime/)
- [Target Identity and Consistent Health Responses](/design/target-state-contracts/)
