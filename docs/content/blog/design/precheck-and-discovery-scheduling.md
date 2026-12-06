---
title: "Single-RTT Precheck, Connection Lifetime, and Bounded Multi-Database Collection"
linkTitle: "Precheck & Discovery Scheduling"
date: "2026-12-06T00:00:00+08:00"
lastmod: "2026-12-06T00:00:00+08:00"
authors: [Vonng]
categories: [design]
tags: [Design, PostgreSQL, Reliability]
summary: "v1.7.0: 1-RTT PostgreSQL prechecks, staggered 10–12 minute connection lifetimes, unreachable short-circuiting, and bounded 4-worker peripheral database scrapes."
---

> **Status:** Implemented, unreleased (pending v1.7.0).<br>
> **Decision / Last verification:** 2026-12-06.<br>
> **Scope:** Local `main` targeting v1.7.0 with Go 1.27.4 and `github.com/lib/pq` v1.12.3, covering PostgreSQL precheck queries, connection-pool lifetime, primary-unreachable fallback for auto-discovered databases, and peripheral database scrape scheduling.<br>
> **Delivery:** Implemented and verified locally with Go race tests, `make check`, live disposable PostgreSQL 18.7 multi-database scrapes, and `make docs-check`. Not yet pushed, tagged, packaged, deployed, or verified under production load.

## Context {#context}

After deciding to [retain Go `lib/pq`](/design/driver-compatibility/) and [reject cross-collector SQL batching](/design/libpq-batching/), four practical bottlenecks remained on multi-database, large-schema, and higher-RTT PostgreSQL targets:

1. **Two round trips per database per scrape in `postgresPrecheck`.** Every scrape issued `SHOW server_version_num;` followed by `postgresMetadataSQL` on the main target and on every auto-discovered database, even when every collector hit its TTL cache. Forked peripheral servers also queried `pg_database` on every scrape despite never running database auto-discovery.
2. **Synchronized one-minute pool recycling.** `connMaxLifeTime` was fixed at `1m`. Auto-discovered pools created together reconnected in lockstep every 60 seconds, amplifying TLS/SCRAM handshakes under the default 100 ms `--connect-timeout`. Because `pg_table_size` runs on a 300-second TTL, every refresh also landed on a brand-new backend with a cold relcache.
3. **Outage timeout multiplication across discovered databases.** All auto-discovered databases live on the same PostgreSQL instance. When the instance became unreachable and the main precheck failed, the exporter still attempted every discovered database serially, multiplying connection timeouts across the whole scrape.
4. **Serial accumulation across discovered databases.** Collecting 10–30 databases one by one over a remote link serialized every database's precheck and expired collectors even though each peripheral `Server` already owns an independent single-connection pool.

## Decisions {#decisions}

### 1. Single-RTT precheck and forked-DB metadata narrowing

`postgresPrecheck` now reads `pg_catalog.current_setting('server_version_num')::int` in the same `SELECT` as `current_catalog`, `current_user`, `pg_catalog.pg_is_in_recovery()`, `pg_namespace`, and `pg_extension`.

- On the primary target (or any `Server` with an `onDatabaseChange` callback), the query retains the `pg_database` subquery (`postgresMetadataSQL`).
- On auto-discovered peripheral databases (`Forked == true` and `onDatabaseChange == nil`), the precheck runs `postgresForkedMetadataSQL`, omitting the `pg_database` subquery and discovery diff and recording only the server's own database in `s.Databases`.

**Partial-failure and timeout contract:**

- One `s.GetConnectTimeout()` context budget covers the single precheck query.
- If the precheck fails (for example, `42501` when `pg_extension` access is revoked), `s.UP` is set to `false` and `s.Version` and `s.Planned` keep their previous values (`0` and `false` on a first failed check). The exporter no longer publishes a newly fetched `pg_version` from a failed initial precheck.
- `pg_catalog.current_setting('server_version_num')::int` is supported across PostgreSQL 9.1–19 and PgBouncer session/transaction forwarded databases. PgBouncer admin precheck (`SHOW VERSION;`) is unchanged.

### 2. Staggered 10–12 minute connection lifetime

`connMaxLifeTime` increases from `1m` to `10m`, plus a deterministic FNV-64a per-DSN jitter in `[0, 2m)` (`connLifetime()`).

- Distinct database pools stagger their recycling across a 2-minute window instead of reconnecting simultaneously.
- Connections stay warm across 300-second collectors such as `pg_table_size`, while still recycling every 10–12 minutes to bound PostgreSQL backend `CacheMemoryContext` growth and pick up graceful DNS/VIP updates.
- On a disposable PostgreSQL 18.7 instance with 2,000 tables and 4,000 indexes, keeping the backend warm cut `pg_table_size` shared buffer hits from **127,808 (168.7 ms)** on a cold backend to **279 (109.4 ms)** on a warm backend.

### 3. Short-circuit peripheral databases when primary precheck fails

`Server.collect` returns whether the target passed its precheck (`answered`). In `Exporter.collect`, peripheral databases run only when the primary target passed precheck and the request context is still live.

- **Primary unreachable (`beforeScrape` fails):** peripheral databases are skipped immediately for that pass, preventing `N × connect_timeout` stalls during an instance outage and allowing `/metrics` to report `pg_up 0` promptly.
- **Primary reachable, fatal collector fails:** `answered` is `true`, so peripheral databases still collect while the main target reports `pg_up 0`.

### 4. Bounded concurrency (4) for auto-discovered databases

`Exporter.collectPeripheralServers` scrapes auto-discovered databases with a fixed worker bound of **4** (`peripheralScrapeConcurrency = 4`).

- With 0 or 1 peripheral databases, no worker goroutines are spawned.
- With 2 or more peripheral databases, up to 4 databases collect concurrently. Each peripheral `Server` has its own `MaxConn = 1` pool and `Server.lock`, so parallel peripheral work never contends with the main target's 3-slot pool or independent 1-second health probe.
- Within each database (primary and every peripheral database), collectors remain strictly serial in deterministic `(Priority, Branch)` order.
- Under request cancellation or budget expiry, workers stop picking up queued databases immediately. Up to 4 already-started peripheral databases obey the existing [scrape lifetime](/design/scrape-lifetime/) rule: a started positive-timeout collector finishes within its own deadline and caches its result, while a negative-timeout collector cancels with the request.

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
  - primary precheck failure short-circuiting vs reachable primary fatal-query continuation (`TestPrimaryUnreachableSkipsPeripheralDatabases`);
  - bounded concurrency capped at 4, cancellation stopping queued databases, and `RemoveServer` teardown safety while all 4 worker slots are occupied (`TestPeripheralServersBoundedConcurrencyAndCancellation`, `TestExporterCollectMetricsAndLifecycle`).
- Live disposable PostgreSQL 18.7 verification exercises real auto-discovery across multiple databases, bounded concurrent scrapes, primary stop/restart recovery, and full default bundle collection.

## Related Design Records {#related}

- [Why PgBouncer Forced the pgx Rollback](/design/driver-compatibility/)
- [Batching Collectors with Go lib/pq](/design/libpq-batching/)
- [Scrape Lifetime and Client Cancellation](/design/scrape-lifetime/)
- [Target Identity and Consistent Health Responses](/design/target-state-contracts/)
