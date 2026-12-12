---
title: "HTTP API"
linkTitle: "HTTP API"
description: "Metrics, health, role-routing, reload, explain, statistics, and version endpoints"
weight: 110
icon: fa-solid fa-plug
categories: [Reference]
---

`pg_exporter` serves metrics, health checks, and management endpoints on `:9630` by default. This reference describes **v{{< param version >}}**. Set the address with `--web.listen-address`; see [Command Reference](/cmd/).

| Endpoint | Method | Result |
|:---|:---|:---|
| [`/metrics`](#get-metrics) | GET | Prometheus metrics; change the path with `--web.telemetry-path` |
| [`/up`](#health-checks) | GET, HEAD | Main target availability; aliases `/health`, `/liveness`, `/readiness`, `/read` |
| [`/primary`](#traffic-routing) | GET, HEAD | Primary role; aliases `/leader`, `/master`, `/read-write`, `/rw` |
| [`/replica`](#traffic-routing) | GET, HEAD | Replica role; aliases `/standby`, `/slave`, `/read-only`, `/ro` |
| [`/reload`](#operational-endpoints) | GET, POST | Reload collector configuration |
| [`/explain`](#get-explain) | GET | Selected collectors for the main target, as plain text |
| [`/stat`](#get-stat) | GET | Collector statistics for the main target, as plain text |
| [`/version`](#get-version) | GET | Version and build information, as plain text |
| `/` | GET | HTML page with a link to metrics |
{.full-width}

The table lists the intended methods. Only `/reload` explicitly rejects other methods. Use the exact paths for probes. A misspelled path can return the HTML root page with HTTP 200.

On a host with the PIG CLI, run `pig pe list` to list the `pg_` metric families exposed at the default HTTP endpoint. `pig pe stat` reads `/stat`, and `pig pe reload` reloads collector configuration. [PIG CLI reference](https://pig.pgsty.com/pe/)

## Metrics Endpoint {#metrics-endpoint}

### GET /metrics {#get-metrics}

Each request collects metrics from the main target and any discovered databases. Collectors with a valid cache return their cached results.

Since v1.7.0, clients can request Prometheus text format 1.0.0 with `Accept: text/plain; version=1.0.0`. The default is 0.0.4.

```bash
curl -fsS http://127.0.0.1:9630/metrics
```

Example output:

```prometheus
# HELP pg_up last scrape was able to connect to the server: 1 for yes, 0 for no
# TYPE pg_up gauge
pg_up 1
# HELP pg_version server version number
# TYPE pg_version gauge
pg_version 180000
# HELP pg_in_recovery server is in recovery mode? 1 for yes 0 for no
# TYPE pg_in_recovery gauge
pg_in_recovery 0
```

A database failure can still produce HTTP 200 with `pg_up 0`. Check the metrics as well as the HTTP status. Non-fatal collector errors omit that collector’s results; other collectors continue. A fatal collector error stops further collection on that database. HTTP 500 indicates a gathering or encoding error, such as conflicting metric definitions.

Versions v1.6.0 through v1.7.0 admit two concurrent metrics requests per exporter. Each request runs its own collection pass. The default request budget is 30 seconds. A shorter positive, finite `X-Prometheus-Scrape-Timeout-Seconds` header sets the budget for that request.

In **v1.7.1**, up to 32 requests can wait, encode or write responses. Requests that overlap collection share one database pass. Each client keeps its own deadline, metric-name filter, response format and compression. A request arriving after collection finishes starts a fresh pass, even while older responses are being written. The shared pass stops when its last reader leaves or 30 seconds elapse from its start. HTTP counters count individual requests and the exporter scrape counter counts collection passes.

Since v1.7.0, the exporter scrapes the main database first, then up to four discovered databases concurrently. If the main metadata query times out or lacks a catalog privilege, the response can contain both `pg_up 0` and fresh samples from previously discovered databases. If the precheck fails to dial the shared endpoint or PostgreSQL cannot accept connections (`57P03`), the exporter skips those databases for the pass.

When a pass is interrupted, the exporter stops starting collectors and databases and cancels prechecks and unbounded SQL (negative timeout). A collector already running with a positive timeout finishes its predicates and main SQL under its own deadline and caches the result. An interrupted scrape returns 503 if the connection still permits a response. Driver and network delays can extend elapsed time. Use the DSN `connect_timeout` for connection handshakes.

An interrupted pass does not increment `pg_exporter_scrape_error_count` or `pg_exporter_server_scrape_error_count`; its summary log is INFO `interrupted`. Query errors and fatal-query ERROR logs remain observable. A real failure coinciding with a pass interruption can therefore be omitted from these two pass counters. In a completed pass, connection/precheck failures and fatal query failures, including their own timeouts, retain their error accounting. Non-fatal failures remain query-level errors.

A negative-timeout fatal collector interrupted by the scrape caches its error for the full result TTL. Subsequent passes can report `pg_up 0` until it refreshes successfully. Use a positive timeout for fatal collectors. For other long-TTL failures, see the [v1.7.1 retry policy](/design/scrape-lifetime/#failure-retry).

### Self-Monitoring Metrics {#self-monitoring-metrics}

The default built-in prefix is `pg` for PostgreSQL and `pgbouncer` for PgBouncer. `--namespace` changes this prefix. Invalid prefixes are rejected at startup. It does not change names defined in YAML.

| Metric | Type | Labels | Meaning |
|:---|:---|:---|:---|
| `pg_up` | Gauge | — | Main target availability from collection; see the interruption rule below |
| `pg_version` | Gauge | — | Main target’s version number |
| `pg_in_recovery` | Gauge | — | 1 for a replica, 0 for a primary; use when `pg_up = 1` |
| `pg_exporter_build_info` | Gauge | version, revision, branch, builddate, goversion, goos, goarch | Constant 1 with build metadata |
| `pg_exporter_up` | Gauge | — | Constant 1 |
| `pg_exporter_uptime` | Gauge | — | Seconds since exporter initialization |
| `pg_exporter_scrape_total_count` | Counter | — | Collection passes |
| `pg_exporter_scrape_error_count` | Counter | — | Passes where the main target had a connection or fatal collector error |
| `pg_exporter_scrape_duration` | Gauge | — | Elapsed time of the last collection pass, in seconds, including an interrupted pass |
| `pg_exporter_last_scrape_time` | Gauge | — | Unix timestamp at the end of the last collection |
| `pg_exporter_server_scrape_duration` | Gauge | datname | Last database scrape duration, in seconds |
| `pg_exporter_server_scrape_total_seconds` | Gauge | datname | Accumulated database scrape time, in seconds |
| `pg_exporter_server_scrape_total_count` | Gauge | datname | Database collection passes |
| `pg_exporter_server_scrape_error_count` | Gauge | datname | Database connection or fatal collector errors |
| `pg_exporter_query_scrape_total_count` | Gauge | datname, query | Collector calls, including cache hits and predicate skips |
| `pg_exporter_query_scrape_error_count` | Gauge | datname, query | Calls that returned an error, including reuse of a cached failure |
| `pg_exporter_query_scrape_hit_count` | Gauge | datname, query | Calls served from the result cache without an error, including cached predicate skips |
| `pg_exporter_query_scrape_metric_count` | Gauge | datname, query | Samples in the current collector result |
| `pg_exporter_query_scrape_duration` | Gauge | datname, query | Last actual execution duration, in seconds; retained on cache hits |
| `pg_exporter_query_scrape_predicate_skip_count` | Gauge | datname, query | Calls skipped by a false, NULL, or empty predicate result, including cached skips |
| `pg_exporter_query_cache_ttl` | Gauge | datname, query | Seconds remaining at the last collection, including the v1.7.1 failure retry delay |
{.full-width .wide .expand}

Configured constant labels are added to these series. On `pg_exporter_build_info`, the reserved `version`, `revision`, `branch`, `builddate`, `goversion`, `goos`, and `goarch` values take precedence over user labels. Invalid labels on per-database or per-query internal samples are warned about and skipped instead of causing a panic. Cumulative per-database and per-query counts are exposed as Gauges. Query statistics reset when the server is replanned, including after a reload. Database statistics reset when its connection object is recreated.

`--disable-intro` hides all built-in metrics in this table, including `pg_up`. YAML metrics, Go/process metrics, and HTTP health checks remain available.

During interruption, `pg_up` preserves the previous main-target availability, or 1 if this pass completed its precheck. On the first scrape, that previous state comes from the startup precheck. Child-database interruptions follow the same per-server rule and do not increment the main-target error counter.

## Health Checks {#health-checks}

### GET /up {#get-up}

After initialization, only the once-per-second background health probe updates the HTTP health snapshot. Slow collection does not hold the probe lock, and completing a scrape cannot overwrite a newer probe result. HTTP health requests read the snapshot without executing SQL. `pg_up` and `pg_in_recovery` remain scrape metrics: a fatal collector can make `pg_up` zero while `/up` still returns 200 for a reachable database. The main PostgreSQL pool allows three connections, PgBouncer two, and each discovered database one.

**Unreleased changes after v1.7.2.** A successful probe must finish before the effective `--connect-timeout` (100 ms by default) to refresh the role. The snapshot expires two seconds plus that timeout after its last publication (2.1 seconds by default). At expiry, `/up`, `/primary`, `/replica` and their aliases return `503 unknown` until a new observation is published. v1.7.2 continues serving the previous snapshot. [Probe expiry](/design/target-state-contracts/#probe-expiry)

| State in response body | HTTP status | Meaning |
|:---|:---|:---|
| `primary` | 200 | Target is reachable and is not in recovery |
| `replica` | 200 | Target is reachable and is in recovery |
| `starting` | 503 | PostgreSQL returned SQLSTATE `57P03` during the health probe |
| `down` | 503 | Target probe failed |
| `unknown` | 503 | No health snapshot is available or the snapshot has expired |

```bash
curl -i http://127.0.0.1:9630/up
```

`/health`, `/liveness`, `/readiness`, and `/read` use the same handler. They test the database target, not just the exporter process. For Kubernetes, use a TCP liveness probe and an HTTP readiness probe if database downtime should remove readiness without restarting the exporter:

```yaml
livenessProbe:
  tcpSocket: { port: 9630 }
  initialDelaySeconds: 5
  periodSeconds: 10
readinessProbe:
  httpGet: { path: /readiness, port: 9630 }
  initialDelaySeconds: 5
  periodSeconds: 5
```

## Traffic Routing {#traffic-routing}

Role checks use `pg_is_in_recovery()` from the main PostgreSQL target. They report role and reachability; they do not test application permissions or transaction read-only settings.

| Cached state | `/primary` | `/replica` | `/read` |
|:---|:---|:---|:---|
| `primary` | 200 | 404 | 200 |
| `replica` | 404 | 200 | 200 |
| `down`, `starting`, `unknown` | 503 | 503 | 503 |

The response body contains the state name. In PgBouncer mode, a successful `SHOW VERSION` probe maps to `primary`; it does not identify the role of PostgreSQL servers behind the pooler. Use exporters connected directly to PostgreSQL for role routing.

Each health response derives its HTTP code and body from one atomic status snapshot. This fixes contradictory responses during concurrent state changes; the state is still cached. Telemetry-path validation also verifies that requests reach the metrics handler under the active HTTP mux. Prefer an unescaped path such as `/metrics` for compatibility with the older mux.

### GET /primary {#get-primary}

Aliases: `/leader`, `/master`, `/read-write`, `/rw`.

### GET /replica {#get-replica}

Aliases: `/standby`, `/slave`, `/read-only`, `/ro`.

### GET /read {#get-read}

Alias of `/up`; accepts either PostgreSQL role.

### HAProxy Example {#haproxy-example}

Run an exporter beside each PostgreSQL instance. Send client traffic to port 5432 and health checks to port 9630:

```haproxy
backend pg_primary
  mode tcp
  option httpchk GET /primary
  http-check expect status 200
  server pg1 10.0.0.1:5432 check port 9630 inter 3000 fall 2 rise 2
  server pg2 10.0.0.2:5432 check port 9630 inter 3000 fall 2 rise 2

backend pg_replicas
  mode tcp
  balance roundrobin
  option httpchk GET /replica
  http-check expect status 200
  server pg1 10.0.0.1:5432 check port 9630 inter 3000 fall 2 rise 2
  server pg2 10.0.0.2:5432 check port 9630 inter 3000 fall 2 rise 2
```

Use `/read` to send read traffic to either role. In Pigsty’s default services, HAProxy checks the Patroni REST API on port 8008. See [PostgreSQL services in Pigsty](https://pigsty.io/docs/pgsql/service/).

## Operational Endpoints {#operational-endpoints}

**Unreleased changes after v1.7.2.** Startup and reload reject collector outputs that reuse built-in names such as `pg_up` for the selected mode. A rejected reload keeps the current plan and caches. The reserved names follow `--namespace` and are available with `--disable-intro`. A multi-statement query takes samples from its first result set, but a failure while closing the remaining results fails the collector. With the result cache disabled, `pg_exporter_query_cache_ttl` reports zero. Both `/explain` and `--dry-run` write `timeout: -1` for a disabled query deadline. [Collector results](/design/collector-results/#publication)

### GET /reload / POST /reload {#get-reload--post-reload}

Use POST to reload the selected configuration file or directory:

```bash
curl -fsS -X POST http://127.0.0.1:9630/reload
```

| HTTP status | Response | Meaning |
|:---|:---|:---|
| 200 | `server reloaded` | New definitions applied; queries are replanned on the next scrape |
| 500 | `fail to reload: ...` | Reload rejected; previous definitions remain active |
| 405 | `method not allowed` | Use GET or POST; response includes `Allow: GET, POST` |

Reload replaces collector definitions, clears their caches and query statistics, and invalidates plans. It does not execute the new SQL. An empty YAML file is valid and replaces the plan with zero configured collectors; built-in metrics remain. A rejected single-file reload preserves the previous definitions. Scrape `/metrics` after reloading and check collector errors. A configuration directory can skip invalid files while loading valid ones; inspect the log for `skip config` warnings.

On Unix, `SIGHUP` and `SIGUSR1` also reload configuration. `SIGTERM` terminates the process without waiting for active HTTP requests to finish. Restart the process to change the connection URL, labels, tags, or listen address. Restrict management access with a firewall, reverse proxy, or `--web.config.file`; see [Security](/security/).

Since v1.7.0, edits to `rate_limit` in `--web.config.file` take effect on the next HTTP request.

### GET /explain {#get-explain}

Returns plain-text definitions of the main target’s selected collectors, including SQL, tags, TTL, timeout, and metric mappings (since v1.7.0, equal-priority branches appear in deterministic branch-name order). The output is empty before the first plan and immediately after a reload. Scrape first:

```bash
curl -fsS http://127.0.0.1:9630/metrics >/dev/null
curl -fsS http://127.0.0.1:9630/explain
```

On a PostgreSQL primary, the bundled configuration includes this entry.

```text
##
# SYNOPSIS
#       pg.pg_primary_only_*
#
# DESCRIPTION
#       PostgreSQL basic information (on primary)
#
# OPTIONS
#       Tags       [cluster, primary]
#       TTL        1
```

`pg_primary_only` is the selected YAML branch. Its metrics use the `pg` prefix, as in `pg_timestamp`. `TTL 1` allows scrapes to reuse the result for one second.

This endpoint does not run PostgreSQL `EXPLAIN`, evaluate predicates, list rejected branches, or include discovered-database plans. Use debug logs for branch rejection reasons. To inspect a different database’s plan, run `pg_exporter --explain --fail-fast --url=...` against that database.

### GET /stat {#get-stat}

Returns a plain-text table for collectors selected for the main target:

```bash
curl -fsS http://127.0.0.1:9630/stat
```

Two rows from a first scrape of PostgreSQL 18.7 with the v1.6.1 default configuration:

```text
name                     total      hit        error      skip       metric     ttl/s  duration/ms
pg                       1          0          0          0          15         1      0.596459
pg_db                    1          0          0          0          148        10     4.563542
```

| Column | Meaning |
|:---|:---|
| `total` | Collector calls since the plan was built, including cache hits and predicate skips |
| `hit` | Successful calls served from the result cache |
| `error` | Calls that returned an error, including cached errors. The exporter log records the cause |
| `skip` | Calls skipped because a predicate returned false, NULL, or zero rows. Reusing a skipped result counts toward both `hit` and `skip` |
| `metric` | Number of samples in the current result |
| `ttl/s` | Whole seconds remaining at the last collection, including the v1.7.1 failure retry delay. Reading `/stat` again shows the same value until another collection or replan |
| `duration/ms` | Last refresh duration in milliseconds, including predicate checks. Cache hits retain this value |

To compare databases, use the `datname` label on `pg_exporter_query_*`. The `query` label and the `name` column in `/stat` use the collector’s `name` (for example, `pg_db`). If two active branches use that name in the same database, they share these statistics. Use `/explain` to identify the branch keys.

### GET /version {#get-version}

Returns version, revision, branch, Go version, build date, operating system, and architecture:

```bash
curl -fsS http://127.0.0.1:9630/version
```

Use this endpoint to identify the running binary when checking a deployment.
