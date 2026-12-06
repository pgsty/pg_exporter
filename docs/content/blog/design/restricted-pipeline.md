---
title: "Where a PostgreSQL Pipeline can shorten a scrape"
linkTitle: "Restricted Pipeline"
date: "2026-12-05T00:00:00+08:00"
lastmod: "2026-12-06T00:00:00+08:00"
authors: [Vonng]
description: "Protocol boundaries, connection budgets and measured latency for a restricted collector pipeline."
summary: "Archived experiment: measures bounded extended-protocol pipelining while retaining serial per-collector execution and Go lib/pq on main."
categories: [design]
tags: [Design, PostgreSQL, PgBouncer]
---

> **Status:** Archived experiment (not adopted on `main`).<br>
> **Decision / Last verification:** 2026-12-05.<br>
> **Scope:** Extended-protocol pipeline study (`60253bf:research/pgx` and an unmerged `pgx` v5.13.0 prototype branch) compared against `main` (`cd85e6e`) with Go 1.27.4.<br>
> **Delivery:** Design record merged on `main`; wire fixture archived in commit `60253bf` (`research/pgx`). No pipeline code was merged into the exporter binary, tagged, packaged, or deployed. [Accepted driver decision](/design/driver-compatibility/)

## One failed query and one lost connection have different scopes {#error-and-disconnect-scope}

The subsequent Go lib/pq study tests the same collector boundaries with the retained driver, including separate simple Query messages and a fixed precheck. [Batching collectors with Go lib/pq](/design/libpq-batching/)

For known single-statement queries, queue the following **for each collector**, then flush the bounded window once. Sync is a wire message. It does not require a client round trip before queuing the next message.

| Queued extended queries | Response required |
| --- | --- |
| BEGIN, set_config('statement_timeout', …, true), Sync | Successful setup, ReadyForQuery **T** (inside the transaction) |
| Business query, Sync | Drain rows and late errors. A successful query leaves **T**, a statement error leaves **E** (failed transaction). Keep decoded samples private. |
| COMMIT, Sync | Require the COMMIT command tag and ReadyForQuery **I** (idle) before publishing successful samples or updating their TTL. For a failed statement, COMMIT returns ROLLBACK. A deferred commit error also invalidates the samples. |

On PG10.21, the reference layout set a 60 ms local timeout and ran a 300 ms sleep in the same extended command cycle. The query returned its row after 322 ms. With the setup Sync it returned `57014` in 75 ms, the transaction rolled back and the next query succeeded on the same connection. On PG18.7 the two layouts returned `57014` in 62 and 64 ms. PG10 arms its timer at `start_xact_command` and disarms it at `finish_xact_command`. Sync ends the current command while the explicit transaction stays open. The next command starts with the local setting already in effect. The original reference integration test with a 100 ms limit and 800 ms sleep passed on 18 and failed on 10 with a roughly one-second scrape. [PG10 command lifecycle](https://github.com/postgres/postgres/blob/REL_10_21/src/backend/tcop/postgres.c#L2457) · [PostgreSQL protocol flow](https://www.postgresql.org/docs/current/protocol-flow.html)

On both servers the corrected window returned 11, `22012`, 22, `23505`, `42P01`, 33 in order. The divide-by-zero occurred **after a row**, and the duplicate violated a deferred unique constraint **at commit**, after INSERT RETURNING had succeeded. Only 11, 22 and 33 were published. The session timeout returned to its previous value. Terminating the fixture’s own backend also retained only the acknowledged prefix and a new connection succeeded. A FATAL response can carry a SQLSTATE while ending the session. Cutting the reply stream on transaction two, either before its COMMIT tag or after that tag but before idle ReadyForQuery, retained only the acknowledged first result. Discard the connection and all unconfirmed work on transport failure, including the unsynchronized tail. The server may already have executed it.

In the reference branch, `runPipelineBatch` calls `commitResult` while processing the business ResultReader, discards a SQL error from the commit step and can emit before accounting for a transport abort there. On PG18 an exporter scrape emitted the row from the failed deferred insert. A relay forwarded COMMIT for a nonfatal collector, then withheld its idle ReadyForQuery and closed the socket. The reference exposed value 74831 and `pg_up 1`, dropped the later sample and recovered on the next scrape. A fatal window with the same cut returned `pg_up 0` when the tail failed. A locally valid DataRow or COMMIT tag alone cannot settle the cache entry.

## Serial barriers {#serial-barriers}

* **Fatal and cancellation.** Serial collection runs fatal collectors in priority order and stops at the first failure. With a failing first fatal and `nextval` in a later fatal, the baseline left the test sequence untouched. The reference advanced it, although both scrapes showed `pg_up 0` and HTTP health stayed 200. With a 160 ms request budget, a started bounded 400 ms collector finished under its own deadline. The baseline left the next collector untouched. The reference executed its pre-sent neighbor. Both HTTP requests returned 503. The reference's existing live test also confirmed that an unbounded query responds to request cancellation. A window may complete work already sent. Preserving the exact per-collector cancellation contract requires serial admission for those queries, or a separate explicit contract allowing the whole window to start.
* **Custom SQL and predicates.** For `SELECT 41 AS v; SELECT 42 AS v`, the baseline collector emitted 41. The reference's late simple-query fallback emitted 42. With a true predicate, or with an unbounded timeout, its serial ExecParams rejected the same SQL and emitted neither value. A false predicate suppressed the collector. A quoted semicolon worked in both implementations. Keep opaque custom SQL, multi-statement text, predicates (including their TTL), and unbounded work on their original serial path in plan order. A syntax-error retry or splitting on `;` cannot establish equivalence. Keep scalar, label, histogram and error decoding identical through the public Go Collector as well as the scrape path.
* **Deadlines and cache.** `statement_timeout` covers a server command. Acquisition, reading large results, decoding, committing, and slow or lost transport also consume time. A bounded scheduler needs an independent transport deadline, cancellation before acquisition/submission, a cap on rows/bytes as well as queries, and shutdown tied to the owning exporter. Charge TTLs and query statistics at the existing scrape clock. Serve valid cached results through their usual path. The performance branch also changes caching, parallelism, precheck and encoding. This experiment isolates the wire change.

## Which health signal moved {#health-signal}

The baseline runs a serial scrape per server and probes the primary target independently every second. `/up` reads the probe snapshot. Prometheus `pg_up` describes the primary scrape. Failed precheck or fatal collection sets it to zero. An individual nonfatal SQL failure after successful precheck/fatal collection can coexist with one. An interrupted scrape preserves the last established reachability. HTTP 200 on a returned metrics payload can contain `pg_up 0`. [Target health](/design/target-state-contracts/) · [Scrape lifetime](/design/scrape-lifetime/)

With four real bounded sleeps and discovery disabled, the reference occupied two PostgreSQL connections concurrently. A third session executed the recovery probe, all sampled `/up` responses were 200 and the scrape emitted all four samples with `pg_up 1`. The negative control leased pool slots explicitly while the database stayed online. The probe used a 140 ms budget.

| Target, capacity | Slots held | Query probe | HTTP /up after a probe tick | HTTP /metrics |
| --- | ---: | --- | ---: | --- |
| PostgreSQL, 3 | 2 | Successful | 200 | 200, pg_up 1 |
| PostgreSQL, 3 | 3 | Acquisition deadline | 503 | 200, pg_up 0 |
| PgBouncer admin, 2 | 1 | SHOW VERSION succeeds | 200 | 200, pgbouncer_up 1 |
| PgBouncer admin, 2 | 2 | Acquisition deadline | 503 | 200, pgbouncer_up 0 |

Releasing the leases restored both signals. Sharing the pool also shares its limits with any background refresh. Leave one slot available for the main target's probe across **all** consumers. Discovered databases have one slot and no independent HTTP probe. The restricted timeout/cleanup test also passed through PgBouncer session and transaction business aliases. An explicit transaction keeps the backend until the idle boundary. Admin uses serial simple SHOW on its own pool. The admin trace and health remain independent of upstream PostgreSQL availability.

## Cost of a round trip {#round-trip-cost}

Go 1.27.4, PostgreSQL 18.7, one monitoring login and one active collection connection, with a pool limit of three in every arm. The workload returned the same 24 integer samples in the same order. One case expired all 24 entries (TTL zero). The other expired four and served 20 real cached samples (TTL 60 s). A warm-up scrape filled each cache. The serial arms used database/sql and simple Query. Both window arms used the same stdlib pool, unnamed extended queries, transactions, three Syncs per collector and a single Flush per window. The one-collector window controls for the cost of wrapping each query. Timings include query execution, result checks and cache handling. Precheck, HTTP encoding, SWR and parallel workers are outside the timing fixture.

Table entries are **median / p95 milliseconds**, from 20 measured rounds per arm in rotating order. The loopback relay adds half the specified delay in each direction while preserving byte order. Its zero-delay row measures relay overhead. Host scheduling contributes to the observed spread.

| Path, added RTT | SQL executed | pq serial | pgx serial | pgx window 1 | pgx window 8 |
| --- | ---: | ---: | ---: | ---: | ---: |
| Direct | 24 | 9.0 / 34.8 | 7.9 / 45.6 | 19.0 / 94.6 | 12.7 / 53.4 |
| Direct | 4 | 1.5 / 3.3 | 1.6 / 5.2 | 3.1 / 6.5 | 2.0 / 4.0 |
| Relay, 0 ms | 24 | 24.9 / 160.8 | 30.9 / 74.2 | 45.2 / 141.7 | 10.2 / 21.7 |
| Relay, 0 ms | 4 | 4.1 / 22.0 | 3.6 / 19.4 | 5.8 / 11.8 | 2.7 / 9.7 |
| Relay, 5 ms | 24 | 235.3 / 336.4 | 249.2 / 342.0 | 267.1 / 450.3 | 38.8 / 72.6 |
| Relay, 5 ms | 4 | 36.6 / 88.7 | 32.3 / 56.7 | 35.7 / 83.0 | 10.3 / 35.7 |
| Relay, 20 ms | 24 | 651.9 / 838.4 | 681.2 / 807.2 | 662.6 / 751.4 | 88.6 / 127.6 |
| Relay, 20 ms | 4 | 113.0 / 177.1 | 111.7 / 182.1 | 110.5 / 175.7 | 26.5 / 54.6 |

With 24 misses and 20 ms of added RTT, widening the same transaction protocol from one to eight reduced the median from 663 to 89 ms. This changes 24 exchanges to three. Simply switching serial drivers gave 652 ms with pq and 681 ms with pgx. On the direct loopback path the eight-query window took 12.7 ms against 9.0 and 7.9 ms for the two serial paths. These data support batching short queries on a latency-bound path. They give no consistent independent driver advantage or production scrape-latency estimate.

To reproduce, use Go 1.27.4 in `research/pgx` at archived commit `60253bf`. Set `PGX_STUDY_DSN` to an explicitly created plaintext loopback database with temporary-table privileges. Run `go test -count=1 -v` on PG10 and a current server. Set `PGX_STUDY_TIMING=1` and run `go test -count=1 -v -run TestRoundTrips`. For the delayed arms run `python3 rtt_relay.py --upstream-port PORT --rtt-ms 20` (Python 3.11+) and point the same DSN at the printed loopback port.

## Minimum integration boundary {#integration-boundary}

Consider an opt-in path only after the connection/decoder contracts pass. Start with one borrowed connection, a small finite window and a reviewed set of bounded, read-only, single-statement nonfatal PostgreSQL collectors with no predicates. SQL beginning with SELECT can still invoke volatile functions. Custom or modified definitions need their serial path. Keep initial/fatal checks, fallback barriers and admin outside the window. A working protocol path needs all three Sync boundaries, per-query staging, terminal transport handling, and a single pool budget shared with the probe. No automatic replay after dispatch. If a scrape must guarantee that no later collector runs after cancellation, keep its window at one. The research module implements the wire experiment only. Release acceptance would additionally require a complete exporter path with cache, overlap, reload, shutdown, discovery, role changes, metric parity and bounded resource use.
