---
title: "Target Identity and Consistent Health Responses"
linkTitle: "Target State Contracts"
date: "2026-10-23T00:00:00+08:00"
lastmod: "2026-12-12T00:00:00+08:00"
authors: [Vonng]
categories: [design]
tags: [Design, PostgreSQL, Reliability]
summary: "Database identity, cache invalidation on replacement, and how v1.8.0 handles expired role snapshots and late probes."
---

> The original contract shipped in **v1.5.0**, the health-probe amendment in **v1.6.0**, and startup PostgreSQL application names plus PgBouncer 1.26+ login statistics in **v1.7.0**.<br>
> The original decision dates to 2026-10-23. The health-probe amendment was decided and verified on 2026-11-09, and the v1.7.0 amendments on 2026-12-04 (verified at release `364287d` on 2026-12-06).<br>
> **Scope:** v1.5.0 (`1891254`), v1.6.0 (`6bee809`), v1.7.0 (`364287d`), v1.7.1 (`4a5d241`), and v1.8.0 (`3149aaa`). Covers target URL handling and database identity, metadata-driven collector selection, HTTP health snapshots, YAML durations, metrics-route validation, startup `application_name`, and PgBouncer 1.26+ stats.<br>
> **Delivery:** Tags `v1.5.0`, `v1.6.0`, `v1.7.0`, `v1.7.1`, and `v1.8.0` and their GitHub Release packages, archives, checksums, and Docker images are published. Production deployment and production-load verification remain separate.

> The v1.7.1 amendments covering collector eligibility and database OIDs were verified at `2681679` and shipped on 2026-12-09. [v1.7.1 release](/release/v1.7.1/)

## Target identity {#target-identity}

Malformed URL syntax and malformed query escaping must fail startup without printing the original URL or a parser error that contains it. The shared URL parser also rejects decoded query parameter names that are empty or contain Unicode whitespace or `=`. This prevents unsafe names from reaching driver parsing or bypassing password masking. Diagnostics use fixed text without the URL or offending name. Dropping an invalid query parameter can discard an explicit TLS setting. Omitted `sslmode` still defaults to `disable`; valid explicit settings remain intact.

Use the existing `lib/pq` parser to determine the database name for the supported URL forms, including paths, explicit query parameters, and database aliases. Reimplementing their precedence in exporter code can select PostgreSQL mode for a PgBouncer target or misidentify a discovered database. When replacing the database for discovery, remove both `dbname` and `database` query parameters and write one escaped path. Preserve all unrelated parameters and exact database-name characters. Service-file target resolution and PgBouncer identity inferred only from connection defaults remain outside this correction.

When `PG_EXPORTER_URL_FILE` is selected, empty or whitespace-only contents must fail startup. This is the file containing the connection URL; it is not a TLS private-key check.

**Shipped in v1.7.0.** A PostgreSQL precheck previously ran `SET application_name` on one pooled session. A health probe could open another session with a different name, and the precheck overwrote names supplied by operators. Each PostgreSQL connection now sends the name resolved by `lib/pq` at startup, using `pg_exporter` if empty. This also covers discovery and reconnection and removes that `SET` round trip; [precheck and discovery scheduling](/design/precheck-and-discovery-scheduling/) further combines `server_version_num` into the metadata query for a single-RTT precheck. PgBouncer admin connections keep the driver's settings.

## Collector selection {#collector-selection}

**v1.5.0 through v1.7.0.** Successful metadata prechecks invalidate the query plan when username, schema membership, or extension membership changes, as they already do for version, database, and recovery state. Compare sets, not array order. The next collection rebuilds eligible collectors and their caches and resets query statistics through the existing planning path. Stable metadata retains the current plan and caches. This avoids requiring a manual reload after installing an extension without adding a poller or another metadata query.

### Preserve plans across unrelated catalog changes {#metadata-eligibility}

**Decided and verified on 2026-12-09. Shipped in v1.7.1.** Commit `78e6630` changes PostgreSQL prechecks for the main and discovered databases.

Creating the first temporary table in a backend can add namespaces to `pg_namespace`. Previously, that alone could discard a five-minute collector result and reset its call count on the next scrape. The same could happen after an unrelated business schema or extension was added or removed.

Each successful precheck still records the full schema and extension sets. When either set changes, evaluate the configured query branches against those facts using the planner’s existing eligibility rules. Keep the installed collectors, caches and query statistics if the same branches still qualify. If a branch becomes eligible or loses eligibility, rebuild the database’s plan. Two branches can have the same public metric name, so the comparison uses query definitions.

Filtering temporary schema names would still let unrelated business schemas or extensions evict the cache. The eligibility check reuses the existing precheck and runs only when membership changes under a valid plan. Version, recovery state, database, user and configuration reload keep their existing invalidation rules.

On PostgreSQL 18.7, the 300-second query ran once across seven scrapes that included creating a business schema, creating a first temporary table, installing and removing an unreferenced extension, and dropping the business schema. Its call count advanced from one to seven. Adding and removing a referenced schema or extension each rebuilt the plan, as did a configuration reload.

### Same-name database replacement {#database-replacement}

**Shipped in v1.7.1. Decided and verified on 2026-12-09.** Replacing a database between scrapes can preserve both its name and every eligible query branch. In that case a 300-second table-size collector could still report tables from the old database. A cached false predicate or a pending retry could also suppress metrics in the new database.

Each PostgreSQL precheck now reads the current database's OID from `pg_catalog.pg_database` in the existing metadata query. Only a completely decoded row updates the recorded identity. An OID change rebuilds the plan before collection in that same pass, discarding the old query results, predicate caches, failure backoff and per-query statistics. This works for a direct connection and for an already discovered database even when the primary sees the same list of database names. Discovered databases look up only their own OID and still skip database enumeration.

The OID identifies a database object within one cluster. An in-place restore into the same object keeps its identity. Collectors running on the primary connection, such as `pg_db` and `pg_size`, refresh observations of other databases on their own TTLs. On PostgreSQL 18.7, direct and discovered connections each returned only the new table on the first scrape for both identical and differing schema sets.

### PgBouncer 1.26 login statistics {#pgbouncer-login-stats}

**Shipped in v1.7.0.** Decision on 2026-12-04, verified against PgBouncer 1.24.1, 1.25.1, and 1.26.1 and shipped in v1.7.0 (`364287d`). Production deployment and production-load verification remain separate.

PgBouncer 1.26 added two columns to `SHOW STATS`. Select the 25-column branch from 1.26 onward and the 23-column branch for 1.24–1.25. A shared definition would warn about missing or extra columns on every refresh. Both bundles follow PgBouncer's existing naming and per-database labels. The total counts successful logins and the average reports logins per second over the last statistics period.

## Health snapshots {#health-snapshots}

Publish one atomic status enum: unknown, down, starting, primary, or replica. Derive `Up()` and `Recovery()` from that enum. Each health HTTP handler reads it once and derives both the response code and body from that value. Three separately atomic fields do not form one atomic snapshot, and repeated reads can combine different probe generations.

In v1.5.0, the existing routes, HTTP codes, background probe interval, and scrape-derived health updates remained. This guarantees internal response consistency; it does not make a cached probe a synchronous proof of database availability. A mutex is unnecessary because the entire state fits in one atomic integer.

## Health probe independence (v1.6.0, 2026-11-09) {#health-probe-independence-v160-2026-11-09}

This amendment addresses [#112](https://github.com/pgsty/pg_exporter/issues/112) and [#113](https://github.com/pgsty/pg_exporter/issues/113), based on main at `9d9804f`. It is included in v1.6.0 at `6bee809`, after v1.5.0. The v1.6.0 tag and published GitHub artifacts retain that source boundary. CI and local artifact acceptance passed; production deployment and production-load verification remain separate.

Before v1.6.0, the main server's collection lock delayed background probes, and a scrape that finishes collecting child databases can overwrite a newer probe with an older main-target observation. Keep a separate short lock for database-handle initialization. Probes share the existing pool without waiting for the collection lock. The main PostgreSQL pool remains at three connections and discovered pools at one. Increase the main PgBouncer pool from one to two, allowing one serial collection and one serial probe without falsely reporting down because the exporter occupied its own connection. This costs at most one additional PgBouncer connection. Probes pass a connection-timeout context, but handshake phases still need an appropriate DSN `connect_timeout`; this is not a hard termination deadline.

After the constructor's initial state, publish health only from serialized health probes. Scrape results continue to update `pg_up` and `pg_in_recovery`, but no longer write the HTTP health snapshot. Routes, response codes, and the one-second probe interval remain. Health describes the most recently completed reachability/role probe; a fatal collector failure is represented by scrape metrics rather than by a separate writer to health.

This avoids timestamp arbitration between two writers and a second connection pool. No new health flag, worker, or synchronous SQL in HTTP health handlers is needed. Regression tests must keep probes responsive during a blocked collector, preserve newer role/failure observations when a child scrape finishes, and cover initialization, concurrent explicit/background probes, and shutdown under the race detector.

## Expiring role observations and discovered targets {#probe-expiry}

> **Shipped in [v1.8.0](/release/v1.8.0/).** Decided and verified on 2026-12-12. The implementation landed on `main` at `c105e17`. The release tag points to `3149aaa`. Binary archives, RPMs, DEBs and container images are published. Production deployment and live traffic verification remain outside this scope.

An established connection can stop delivering responses while the driver is canceling a query. With the v1.7.2 probe loop blocked during a standby promotion, `/replica` still returned 200 seven seconds after PostgreSQL had left recovery. A router needs a limit on how long it can rely on a successful observation.

Publish the role and timestamp together. Measure the snapshot's age from publication. Allow one second for the next tick, the effective `--connect-timeout` for the probe, and one extra tick for scheduling jitter. At that age (2.1 seconds by default), the reader treats the snapshot as `unknown`. All health and role routes return 503 until a probe publishes a new observation. A missed tick alone does not eject a healthy node. A longer probe timeout also delays detection of a stalled connection.

The driver may receive the role before a promotion and finish reading the reply afterwards. Discard a success if the probe took at least `--connect-timeout` (100 ms by default). The previous snapshot keeps its original timestamp, so a late reply cannot extend its lifetime or restore an expired role. Probe failures still publish `down` or `starting` as usual.

The caller still reads a single atomic snapshot. No request starts a query or a replacement worker. This bounds the age of the response without forcing a network read to return. Collection and `pg_up` retain their own lifecycle.

Only the initial connection uses the database name `pgbouncer` to select the admin protocol. A database discovered in PostgreSQL's own catalog remains a PostgreSQL target even with that name. This avoids an extra protocol probe and leaves direct connections unchanged.

In a PostgreSQL 18.7 standby promotion with probe replies held back on an established connection, `/replica`, `/primary` and `/readiness` returned `503 unknown` after expiry. In a second run, we delayed only the end of a reply whose row already indicated a standby. Releasing it after promotion left both role routes at 503. The next timely probe changed `/primary` to 200 and `/replica` to 404. A discovered PostgreSQL database named `pgbouncer` and a separate PgBouncer 1.26.1 admin connection exercised both protocol choices.

## Metrics route {#metrics-route}

Startup validation must verify that a request for the configured path selects the metrics handler itself. A matching pattern string is insufficient: a mux redirect can report the same pattern without reaching that handler. Compare the returned handler with the registered metrics handler, reject paths that select a redirect or another endpoint, and retain escaped paths that reach metrics under the active mux. This does not require a blanket ban on percent-encoded paths.

## Validation and boundaries {#validation-and-boundaries}

Regression tests cover explicit database identity, special characters and conflicting parameters, malformed URLs, schema/extension/user eligibility changes, unchanged metadata ordering, concurrent health transitions, and reachable escaped paths and redirects under both HTTP mux implementations. New regression cases fail before the correction and pass afterward.

The final v1.5.0 pre-release checks add this evidence:

- Invalid TLS escaping is rejected before connecting; `verify-full` fails against a server without TLS. Logs omit connection passwords, and an empty selected URL file is rejected.
- Discovery with conflicting parameters and special characters returns the correct database samples. Adding and removing databases, schemas, and `hstore` changes the plan as metadata changes. Stable sets preserve caches.
- Invalid single-file reloads retain the previous definitions and caches. Health recovers after reconnecting. Physical standby promotion updates the role and tag selection. Concurrent scrape, health, and reload responses keep status codes and bodies consistent.
- Go race tests, both HTTP mux modes, `go vet`, Staticcheck, module and generated-config consistency, six target builds, RPM/DEB installation, and Docker builds pass. Short fuzz runs cover roughly 604,000 inputs, with valid UTF-8 URL identities and actual HTTP URL construction.
- Default primary collection was rerun as a non-superuser on PostgreSQL 9.1–9.6, 10–18, 19 RC1, plus PgBouncer 1.26.1. PostgreSQL 10–13 uses the documented subscription OID grant. This does not exhaust extension combinations, transient faults, or production workloads.

The full certificate-chain/hostname/mTLS matrix, a real SQLSTATE `57P03` startup transition, and production load are outside this verification scope. Docker certificate verification still requires a mounted CA. Directory loading can skip invalid files; empty YAML is a valid zero-collector configuration; `SIGTERM` does not wait for active HTTP requests. These existing behaviors are unchanged.

Related configuration validation rejects non-finite or positively overflowing YAML query TTL, query timeout, and predicate TTL seconds before conversion to `time.Duration`; zero/default and finite negative timeout semantics remain. No driver migration, optional-source integration, metric-name change, or general refactor is part of this decision.

The amendment passes deterministic race tests for blocked collectors, newer primary/replica/down observations, pool exhaustion, concurrent DB initialization, and stopping the health loop during collection. On PgBouncer 1.26.1, a deliberately delayed statistics response did not block version probes or cause false down responses; stopping and restarting the service was detected. These checks do not establish PostgreSQL failover or production-load acceptance.
