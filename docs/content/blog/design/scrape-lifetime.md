---
title: "Bounded SQL Scrapes and Client Cancellation"
linkTitle: "Scrape Lifetime"
date: "2026-11-09T00:00:00+08:00"
lastmod: "2026-12-09T00:00:00+08:00"
authors: [Vonng]
categories: [design]
tags: [Design, Reliability]
summary: "SQL cancellation in v1.6.0, shared HTTP scrapes and long-TTL failure retries in the v1.7.1 candidate."
---

> **Status:** The original cancellation contract shipped in v1.6.0. Shared HTTP scrapes and failure retries are implemented in the v1.7.1 candidate on local `main`. Last verified on 2026-12-09.<br>
> **Original decision and verification:** 2026-11-09.<br>
> **Scope:** v1.6.0 at source `6bee809` on main, addressing [#116](https://github.com/pgsty/pg_exporter/issues/116). Not shipped in v1.5.0.<br>
> **Delivery:** Tag v1.6.0 points to `6bee809`; the GitHub Release, versioned archives, RPM/DEB packages, and checksums are published. Source CI, artifact acceptance, and amd64/arm64 container TLS checks passed. Software publication does not establish production deployment or production-load verification. For the v1.7.0 update adding bounded peripheral database concurrency and unreachable short-circuiting, see [precheck and discovery scheduling](/design/precheck-and-discovery-scheduling/).

## Overlapping HTTP scrapes in the v1.7.1 candidate {#shared-scrapes}

**Decided and verified on 2026-12-09. Merged into local `main`, awaiting release.** Commit `f03c474` changes the HTTP metrics handler for PostgreSQL and PgBouncer. The candidate passed a temporary test-cluster deployment. Tagging, package publication, production deployment and production verification are pending.

Seven synchronized scrapers can reach an exporter in the same millisecond. In v1.6.0 through v1.7.0 only two requests could enter. Increasing the limit alone let each admitted request repeat the database precheck and any uncached SQL. With a 120 ms uncached collector and a 350 ms request budget, five waves of seven requests produced only ten successful responses even with sixteen slots.

Admit up to 32 HTTP requests per exporter, including waiting, encoding and writing. Requests arriving during a gather share its metric families or error. Each client negotiates its own format, compression and name filter. A gather error is logged once. The next request after collection completes starts a fresh pass, even if an older client is still writing. HTTP counters count requests and exporter scrape counters count database passes. Collector TTLs continue to apply between passes.

Each reader has its own deadline. The shared pass has a 30-second budget from its start. Before admitting a database or collector, check for a live reader. When all readers leave or the pass budget expires, cancel prechecks and unbounded queries. A bounded collector already running finishes under its own timeout and can populate its cache. A new reader arriving during that cleanup waits within its own budget for a fresh pass. A short-lived first reader can therefore leave without interrupting other readers.

The request bound leaves room for overlapping waves and slow writes while keeping the number of encoders and retained snapshots finite. There is no background refresh or cross-pass response cache. Using promhttp coalescing at the encoding stage would miss the database work and could keep a completed snapshot available to later requests until the last writer finishes.

PostgreSQL 18.7 and PgBouncer 1.26.1 each returned 35 successful responses across five waves of seven clients using the bundled configuration. With a separate uncached 120 ms PostgreSQL query, all 35 requests succeeded under both 350 ms and 5 s reader budgets. PostgreSQL logged five executions in each run.

Seven clock-synchronized VictoriaMetrics servers scraped seven targets on their existing ten-second schedules. Over five minutes, successful PostgreSQL scrapes rose from 420 of 1,470 to 1,470 of 1,470, and PgBouncer scrapes from 615 of 1,470 to 1,470 of 1,470. All seven servers had fresh `pg:ins:buf_write_rate1m` series for every target. The original binaries were restored and all fourteen services passed their health checks.

### Recovery after a failed PgBouncer collector {#pgbouncer-list-ttl}

**Decided and verified on 2026-12-09. Implemented on local `main`, awaiting release.** In both the current and legacy collector bundles, the fatal `pgbouncer_list` query now caches success and failure for one second. A ten-second cached error could suppress all later PgBouncer collectors through several otherwise healthy scrapes. Only `SHOW LISTS` changes its configured TTL.

On PgBouncer 1.26.1, a test injected a single SQL error into the first `SHOW LISTS` request. With a scrape every 1.2 seconds, the ten-second TTL delayed recovery until 10.8 seconds. The one-second TTL restored the metrics on the next scrape at 1.2 seconds. With scrapes 10.05 seconds apart, both configurations recovered on the second scrape. Across ten scrapes 1.2 seconds apart, the shorter TTL increased query attempts from two to ten, both for a healthy target and for a persistent query failure. Tagging, package publication, production deployment and production verification are pending.

## Retrying long-TTL collectors in v1.7.1 {#failure-retry}

**Decided and verified on 2026-12-09. Implemented on local `main` for the v1.7.1 candidate.** This decision revises the v1.6.0 failure-cache rule for individual collectors with a result TTL above ten seconds.

A single failed refresh used to suppress a five-minute collector for another five minutes. Give the next eligible database pass one immediate retry. If that attempt fails, wait five seconds after it finishes. Double the delay after each further failed attempt up to the configured TTL. Only an incoming scrape can start another attempt. Overlapping readers share the pass, and hits on a cached error leave its deadline in place. Each database and collector tracks its own failures.

A successful refresh or an ordinary predicate skip clears the retry delay and starts the normal result TTL. Errors from predicates, SQL or sample conversion discard the entire result. A request that ends before a collector starts consumes no attempt. An unbounded refresh interrupted by its scrape context still caches the failure for its normal TTL, as in v1.6.0. TTLs of ten seconds or less and explicit cache bypass retain their existing behavior. Reloading the configuration or rebuilding the database plan creates fresh collectors.

At the start of an outage, two consecutive passes can each pay the full query timeout. A fixed five-second failure TTL would allow a persistently failing five-minute query to run sixty times as often. Returning straight to five minutes after the second failure would hide recovery from an outage spanning two scrapes. With the chosen cap, a query that recovers after many failures can still wait a full TTL and the next scrape before its metrics return.

On PostgreSQL 18.7, a table lock exhausted the bundled `pg_table_size` collector’s two-second timeout. After unlocking, a scrape at three seconds recovered the samples. With a ten-second scrape interval they returned at ten seconds. PostgreSQL logged two attempts for each schedule. A deterministic test with a five-minute TTL and one scrape per second recorded attempts at 0, 1, 6, 16, 36, 76, 156, 316 and 616 seconds. Success at 616 seconds restored the full TTL. On a live PostgreSQL target with a 12-second TTL, repeated SQL errors produced delays of 0, 5, 10, 12 and 12 seconds. Reloading during a cooldown allowed a repaired query to run on the next pass. Tagging, publication and production verification are pending.

## v1.6.0 decision {#decision}

Queries previously derived their contexts from `context.Background()`, allowing work to continue after the metrics client disconnected. More HTTP requests could wait indefinitely for the exporter lock. Bound this work while preserving failure isolation and cache reuse.

Admit at most two metrics requests, including collection, waiting, and response writing. One request collects at a time; a second scraper can wait for the same collection lock within its remaining request budget. Further requests receive HTTP 503. Waiting is cancelable without starting another goroutine or executing SQL. This supports two Prometheus scrapers without an unbounded queue or shared cancellation ownership.

Derive the request budget from the existing 30-second HTTP write timeout, shortened by a valid positive finite `X-Prometheus-Scrape-Timeout-Seconds` header. Queueing consumes this same budget. Prechecks inherit the context; collection checks it before each database and collector and starts no further collector once it expires. A collector already running with a timeout finishes its predicates and main query, which share that one deadline, even if the request ends, and its result is cached normally for later scrapers. A negative query timeout removes the per-query deadline, so only such a query is canceled with the request.

Keep the existing failure-cache policy: a refresh that fails, including a canceled unbounded query, clears that collector's result and records its attempt for the normal TTL, so the next request does not immediately repeat it. A departing client never turns a healthy bounded refresh into a failure: a fatal collector does not report `pg_up 0` to other scrapers, and 60- or 300-second size and bloat collectors do not disappear for their TTL. A fatal collector with a negative timeout is the exception: canceling it caches a fatal failure for its TTL, so fatal collectors should keep a timeout. A pass ended by the client or the request budget has an INFO summary log and is not counted in `pg_exporter_scrape_error_count` or `pg_exporter_server_scrape_error_count`, which keep counting connection and fatal collector errors. Other collectors' caches remain intact. No partial result from the interrupted collector is published, and no expired value is silently served as fresh. TTL zero and `--disable-cache` still explicitly request refreshes on every scrape. A long TTL therefore also delays recovery from a failed refresh; this is the existing tradeoff, not a new retry scheduler.

After gathering produces the response snapshot, release the collection lock before encoding and writing. The request still occupies an admission slot until its response finishes, bounding both waiting and slow responses. Keep Prometheus encoding, compression, Go/process metrics, and handler instrumentation. The normal collector interface remains usable without storing request context on the exporter.

## Alternatives and boundaries {#alternatives-and-boundaries}

Immediate rejection of every overlapping request causes avoidable gaps for two scrapers. Clearing the retry timestamp on cancellation repeatedly runs expensive queries and churns connections. Both were rejected during review. Canceling bounded queries with the request was also rejected: one client's disconnect became a failure cached for every scraper, and each lib/pq cancellation closes its connection. Letting the running collector finish normally costs up to its own timeout (2 seconds in the default configuration) of collection-lock time after the budget expires. Stopping between that collector's predicates and main query was rejected: it needs a separate not-attempted state and rollback, while saving only work bounded by the same deadline. Serving old results indefinitely would conceal stale measurements and needs a separate freshness contract. Background refresh, shared gathers, a parallel scheduler, new flags, and driver migration are outside this correction.

The budget stops collection and cancels unbounded SQL. A running bounded collector can extend the response past the budget, normally by up to its own timeout. A stalled network can hold the driver longer, as in v1.5.0, so neither the budget nor a query timeout is a hard wall-clock limit, and no fixed encoding margin is reserved. The HTTP write deadline remains the transport limit. In particular, lib/pq connection handshakes need an appropriate DSN `connect_timeout`; a query context alone does not bound every network phase. See the [target-state record](/design/target-state-contracts/) for independent health probes.

## Error Accounting {#error-accounting}

An interrupted pass does not increment `pg_exporter_scrape_error_count` or `pg_exporter_server_scrape_error_count`; its summary log is INFO `interrupted`. Query errors and fatal-query ERROR logs remain observable. A real failure coinciding with request cancellation can therefore be omitted from these two pass counters. Without request cancellation, connection/precheck failures and fatal query failures, including their own timeouts, retain their error accounting. Non-fatal failures remain query-level errors.

## Acceptance {#acceptance}

Verify repeated cancellation does not bypass TTL; healthy collectors and valid caches remain usable; retry resumes after TTL expiry. Exercise two overlapping scrapers, a canceled waiter, a full admission limit, cancellation of unbounded SQL, a client leaving during bounded SQL whose result must stay cached, an interrupted pass that must not increment error counters, and a slow response that must not hold the collection lock. Real PostgreSQL checks must confirm cancellation, bounded SQL attempts, and successful later scrapes. Validate PgBouncer separately. Local acceptance does not establish a release or production-load guarantee.

## Local verification {#local-verification}

The full race suite and ten repeated runs of the focused concurrency tests passed. On PostgreSQL 18.6, a canceled refresh executed once during its TTL, while six following requests returned healthy metrics without repeating the failed SQL; expiry allowed a successful retry. Five rounds of two overlapping scrapers both returned HTTP 200, with one SQL refresh per round. Tests also cover canceled waiters, admission exhaustion, partial rows, predicate/precheck cancellation, and releasing the collection lock before a slow response finishes. No background refresh or stale-value fallback was added.

These cancellation runs predate a review adjustment that changes only queries with a positive timeout. Afterward, on PostgreSQL 18.6, a client leaving or a 0.3-second budget during a 0.8-second bounded query let that query finish; the expired budget returned 503 after 0.8 seconds, and the next scrape reused the result without executing it again. A 3-second unbounded query was canceled by PostgreSQL (SQLSTATE 57014) when the client left at 1.5 seconds, left no active backend, and stayed absent within its TTL. Before the adjustment, the same bounded query was canceled and disappeared for its TTL. A regression test confirms that a client leaving during a fatal collector no longer gives the next scraper `pg_up 0`.

A second review found that the running collector's later predicates and main query also continue after cancellation, and that interrupted passes incremented both error counters with an error log. The contract above now states the collector-level behavior, and interrupted passes are no longer counted. On PostgreSQL 18.6, a client leaving during a 0.8-second fatal bounded query previously left both counters at 1 with an error log; afterward both stayed at 0 and the pass was logged at info level, while the next scrape returned `pg_up 1` and the cached metric. Regression tests now use explicit synchronization instead of sleeps, and a real connection failure is still counted; the full suite passed 20 race-detector runs.
