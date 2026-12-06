---
title: "Batching collectors with Go lib/pq"
linkTitle: "lib/pq Collector Batching"
date: "2026-12-05T00:00:00+08:00"
lastmod: "2026-12-06T00:00:00+08:00"
authors: [Vonng]
description: "What survives a failed or canceled batch, and how many round trips a fixed precheck can save."
summary: "Rejected: sending SQL for independent collectors ahead of time breaks per-collector failure, cache, and cancellation invariants under Go lib/pq; single-RTT precheck adopted separately."
categories: [design]
tags: [Design, PostgreSQL, PgBouncer]
---

> **Status:** Rejected (cross-collector SQL batching); single-RTT precheck adopted separately in [precheck and discovery scheduling](/design/precheck-and-discovery-scheduling/).<br>
> **Decision / Last verification:** 2026-12-05.<br>
> **Scope:** `main` (`d19ef52`) with Go 1.27.4 and `github.com/lib/pq` v1.12.3 across PostgreSQL 9.6, 10, and 18.7 plus PgBouncer 1.26.1.<br>
> **Delivery:** Decision record merged on `main`. Cross-collector batching was never merged into `main`, tagged, packaged, or deployed; the exploratory study harness was kept on a separate unmerged study branch outside `main`. [Driver decision](/design/driver-compatibility/) · [Earlier protocol study](/design/restricted-pipeline/)

## What should happen to A and C when B fails? {#partial-failure}

Suppose three ordinary collectors run in order. A succeeds, B returns a row and then divides by zero, and C succeeds. A and C should publish. B should discard its entire result and record a query error. The main target can report `pg_up 1` after passing its precheck and fatal collectors. A fatal failure stops the rest of that database's pass. Earlier successful samples can remain visible. A fatal failure on the main target gives `pg_up 0` and an HTTP 200 response is possible. Discovered databases have their own passes. An independent probe supplies `/up`.

On disposable PostgreSQL 9.6.24, 10.21 and 18.7, A and C inserted 11 and 33 into a temporary table with `RETURNING`. B divided by zero. Reading the table after the call distinguished a received row from a committed result.

| Requests | What the client observed | Committed rows |
| --- | --- | --- |
| Three independent calls, continue after B | 11, `22012`, 33 | 11 and 33 |
| One `QueryContext("A; B; C")` | Row 11 followed by `22012` in `Rows.Err()` | None. B aborted the implicit transaction and PostgreSQL skipped C |
| Commit A explicitly, set a savepoint before B, put recovery and C after B in the same message | PostgreSQL skipped the remaining commands after B. The next request got `25P02` until a separate `ROLLBACK` | 11 |
| One driver write holding separate `Q(A)`, `Q(B)` and `Q(C)` messages | 11, `22012`, 33, each followed by its own idle `ReadyForQuery` | 11 and 33 |

`sql.Rows.NextResultSet()` traverses result sets in a simple Query. The message still has one final acknowledgement. An error can surface while draining the preceding set. A syntax error anywhere in the string prevented A from starting. Conversely, a deferred unique constraint let the client see 11, 11 and 33 before a final `23505` rolled back all three inserts. Separate Query messages demonstrate that PostgreSQL can isolate ordinary SQL errors. Go lib/pq v1.12.3 has no public API to queue them on one connection. The test used the driver's own message encoder and reader. [PostgreSQL simple query flow](https://www.postgresql.org/docs/current/protocol-flow.html#PROTOCOL-FLOW-SIMPLE-QUERY) · [lib/pq result handling](https://github.com/lib/pq/blob/v1.12.3/rows.go)

## What else a batch must preserve {#batch-invariants}

- **Go can detect a fatal error after SQL succeeds.** Two scalar rows with the same labels caused a duplicate-series error in the exporter. The real metrics handler ran fatal collectors first, returned `pg_up 0`, retained the earlier value 7 and left both the later fatal and ordinary sequence calls unexecuted. Joining the later SQL to the failing collector still produced `pg_up 0` but advanced the sequence. A PL/pgSQL exception block caught division by zero and ran its next statement. The server cannot catch a subsequent Go decoding error.
- **Skip decisions happen at different times.** The plan excluded `skip: true`. Predicate false, NULL or zero rows skips the main SQL. A false predicate protected a missing table and incremented the skip counter. Adding `WHERE false` to a query referencing that table still failed analysis with `42P01`. A custom multi-statement collector `SELECT 41; SELECT 42` published the first set's 41 on the serial path.
- **A failed refresh also has a TTL.** Division by zero after a row yielded no samples for that collector. The next collector published normally. Two scrapes took the failed collector's error count from one to two, with the second scrape using its cached failure. Predicate skips were also counted on both passes. Collectors use the same scrape clock but make their own cache, publication and accounting decisions. Splitting and replaying a failed window can duplicate effects. Retrying the prefix containing `nextval` advanced the sequence a second time.
- **Cancellation limits which collectors may start.** An advisory lock established that bounded collector A was running. The request was canceled and the lock released. Serial A completed and cached its value. B had zero calls. With A and B in one Query, B ran once. Both requests returned HTTP 503. Unbounded serial A was canceled and remained absent on the next scrape within its TTL. B ran on that next scrape. The direct database probe and `/up` both succeeded while A was blocked. Dispatching collectors concurrently on additional pool connections also starts work ahead of this decision. [Scrape lifetime](/design/scrape-lifetime/) · [Target state contract](/design/target-state-contracts/)
- **Each collector gets its own deadline.** Two 250 ms sleeps passed separately with `statement_timeout` at 400 ms. In one simple Query, 9.6 and 10 returned `57014` and 18 completed both. Since PG13, the server times each statement within a simple Query separately. With server timeout disabled and a 400 ms Go context around one call, all three versions canceled before both sleeps could finish. Each bounded serial collector starts its own clock and shares that budget with its predicates. [PostgreSQL timeout settings](https://www.postgresql.org/docs/current/runtime-config-client.html#GUC-STATEMENT-TIMEOUT)

A connection cut replaced the server's final `ReadyForQuery` with EOF. The driver delivered both rows and then reported `driver.ErrBadConn`. An observer confirmed both sequence calls had executed. The next query used a fresh connection successfully. A rowless `DO` lost the same acknowledgement before `database/sql` received a `*sql.Rows`. Its transparent retry executed the command twice. Replaying a window would enlarge this existing retry scope. [lib/pq error handling](https://github.com/lib/pq/blob/v1.12.3/error.go)

On PgBouncer 1.26.1, the session and transaction business aliases both reproduced the in-message `22012`. The next independent query succeeded. The admin console accepted a single `SHOW VERSION` and the standard bundle's `SHOW STATS`, yielding `pgbouncer_up 1` and the 1.26 client-login counter. The joined `SHOW VERSION; SHOW VERSION;` produced `08P01` and an invalid-command log entry. Admin collection uses individual SHOW commands.

## The cost of the round trips {#round-trip-cost}

Both methods used the same monitoring role, one warmed physical connection and the same 24 ordered integer queries on PG18.7. Each method checked all 24 values. One scenario refreshed every entry. The other refreshed four and served 20 from a 60 s cache. Width eight joined consecutive due statements in a simple Query. Method order alternated over 20 measured passes. Numbers are median / p95 in milliseconds including row consumption and cache processing. The loopback relay added half the indicated RTT in each direction. The measurements cover successful queries and exclude precheck, HTTP encoding and other collectors.

| Path | 24 serial | 24 in groups of 8 | 4 serial | 4 in one group |
| --- | ---: | ---: | ---: | ---: |
| Direct loopback | 1.40 / 1.77 | 0.23 / 0.32 | 0.19 / 0.27 | 0.06 / 0.06 |
| Relay, 0 ms added | 6.77 / 7.07 | 0.92 / 1.02 | 1.11 / 1.32 | 0.30 / 0.38 |
| Relay, 5 ms added | 148.26 / 164.76 | 18.51 / 30.09 | 23.47 / 23.81 | 5.94 / 6.16 |
| Relay, 20 ms added | 517.31 / 553.50 | 64.44 / 70.70 | 85.35 / 89.22 | 21.50 / 22.40 |

At high RTT, reducing 24 exchanges to three paid off. A real first scrape on the empty 18.7 primary installed and refreshed 38 collectors, including one fatal collector and none with predicates. The immediate second scrape refreshed **zero** collectors and still ran the precheck. The PG10.21 default and PG9.6.24 legacy bundles refreshed 30 and 24 on their first passes and zero on their second. Scrape interval, actual expired entries, load and network path determine how much of a real scrape can benefit.

## Minimum implementation boundary {#implementation-boundary}

Give each independent collector its own start, success and cache decisions. Fields that already belong to one atomic result can share a query, as `pg_setting` does for several settings. Combining two existing named collectors would change which samples disappear together and how self-monitoring accounts for them.

The fixed precheck has a measurable round trip. At 20 ms added RTT, both approaches read the same version, recovery status, database, user, database list, schemas and extensions. The existing two calls took **48.84 ms** at the median. Adding the version to the metadata row took **24.44 ms**. A single Query with two result sets took **24.17 ms**. All three produced identical facts on a healthy instance.

On a dedicated database that denied the monitoring role access to `pg_extension`, the two-query `Server.Check()` on `d19ef52` and the single-row precheck prototype both returned the metadata error `42501` and marked the target down. On the first check the two-query baseline retained version **180007**, while the single-row prototype retained **0**. The two-result prototype recovered the version before receiving the second statement's execution error. The baseline also grants version and metadata each a connection timeout, whereas one call has a single client budget. Accepting a precheck optimization requires resolving version publication, plan invalidation and timeout ownership on partial failure as a separate decision — subsequently adopted in [precheck and discovery scheduling](/design/precheck-and-discovery-scheduling/).

### Study setup {#reproduction}

The timing and fault-injection measurements above ran against disposable loopback clusters with login role `study_monitor` (`pg_monitor` on PG10+ and `SELECT (oid)` on `pg_subscription` on PG10–13, plus TEMP privilege on a dedicated study schema). The PgBouncer fixture used a `stats_users` login and business aliases `sessiondb` and `txdb` forwarding to the test database; the permissions fixture revoked `PUBLIC` `SELECT` on `pg_catalog.pg_extension` in a dedicated database. [Monitoring role grants](/start/)

The unmerged `pqbatchstudy` harness exercised both correctness (`^TestPQBatch` excluding `Timing$`, under `-race`) and latency (`^TestPQBatch.*Timing$`) arms against `lib/pq` v1.12.3:

- Simulated WAN latency used a local Python 3.11+ TCP relay adding half of `--rtt-ms` in each direction while preserving TCP byte order.
- The independent-`Q` wire test used an external copy of `lib/pq` v1.12.3's message encoder and reader (`TestSeparateSimpleQueries`) to send separate `Query` frames in one write without changing the shipped exporter dependency.
