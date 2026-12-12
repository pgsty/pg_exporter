---
title: "HTTP API"
linkTitle: "HTTP API"
description: "指标、健康检查、角色路由、重载、解释、统计与版本端点"
weight: 110
icon: fa-solid fa-plug
categories: [参考]
---

`pg_exporter` 默认在 `:9630` 提供指标、健康检查和管理端点。本页适用于 **v{{< param version >}}**。用 `--web.listen-address` 设置监听地址，详见[命令参考](/zh/cmd/)。

| 端点 | 方法 | 结果 |
|:---|:---|:---|
| [`/metrics`](#get-metrics) | GET | Prometheus 指标；用 `--web.telemetry-path` 修改路径 |
| [`/up`](#health-checks) | GET、HEAD | 主连接目标的可用状态；别名 `/health`、`/liveness`、`/readiness`、`/read` |
| [`/primary`](#traffic-routing) | GET、HEAD | 主库角色；别名 `/leader`、`/master`、`/read-write`、`/rw` |
| [`/replica`](#traffic-routing) | GET、HEAD | 从库角色；别名 `/standby`、`/slave`、`/read-only`、`/ro` |
| [`/reload`](#operational-endpoints) | GET、POST | 重载采集器配置 |
| [`/explain`](#get-explain) | GET | 主连接选中的采集器的纯文本说明 |
| [`/stat`](#get-stat) | GET | 主连接采集器运行统计，纯文本格式 |
| [`/version`](#get-version) | GET | 版本与构建信息，纯文本格式 |
| `/` | GET | 含指标链接的 HTML 页面 |
{.full-width}

表中列出各端点的常用方法，只有 `/reload` 会明确拒绝其他方法。配置探针时请核对路径。路径拼错后可能命中 HTML 首页，仍返回 HTTP 200。

装有 PIG 命令行工具时，运行 `pig pe list` 可列出默认 HTTP 端点上以 `pg_` 开头的指标族。`pig pe stat` 读取 `/stat`，`pig pe reload` 重新加载采集器配置。[PIG 命令参考](https://pig.pgsty.com/zh/pe/)

## 指标端点 {#metrics-endpoint}

### GET /metrics {#get-metrics}

每次请求都会采集主目标及自动发现数据库的指标。采集器缓存有效时，直接返回缓存结果。

自 v1.7.0 起，支持用 `Accept: text/plain; version=1.0.0` 请求 Prometheus 1.0.0 文本格式，默认格式为 0.0.4。

```bash
curl -fsS http://127.0.0.1:9630/metrics
```

响应示例：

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

数据库故障时，端点仍可能返回 HTTP 200，正文中 `pg_up` 为 0。检查 HTTP 状态时也要检查指标。普通采集器出错后，本轮不输出该采集器的结果，其他采集器继续执行。致命采集器出错后，停止该数据库的后续采集。HTTP 500 表示指标汇总或编码失败，例如指标定义冲突。

v1.6.0 至 v1.7.0 每个 exporter 最多同时接纳两个指标请求，每个请求各运行一轮采集。请求预算默认为 30 秒，可以通过 `X-Prometheus-Scrape-Timeout-Seconds` 为单个请求设置更短的有限正数时限。

自 **v1.7.1** 起，最多接纳 32 个请求，等待、编码和写回都占名额。采集期间到达的请求共享本轮结果，各自使用自己的期限、指标名过滤、响应格式和压缩方式。采集完成后到达的请求会开始新一轮，即使先前的客户端仍在读取响应。最后一个读者离开或整轮达到 30 秒预算时，中断采集。HTTP 按请求计数，exporter 按实际采集轮次计数。

自 v1.7.0 起，先采集主连接库，再并发采集已发现的数据库，最多同时采集 4 个。主库元数据查询超时或缺少目录权限时，同一响应可以同时包含 `pg_up 0` 和已发现子库的新样本。如果预检在建立网络连接时失败，或 PostgreSQL 暂时无法接受连接（`57P03`），本轮跳过子库。

采集轮次中断时，exporter 停止启动后续采集器和数据库，并取消预检和无界查询（负数 timeout）。已经开始且 timeout 为正数的采集器在自身期限内完成谓词与主 SQL，结果照常缓存。连接仍允许响应时，中断的抓取返回 503。驱动与网络阻塞可能拉长实际耗时，建连握手的期限可用 DSN 的 `connect_timeout` 设置。

中断轮次不增加 `pg_exporter_scrape_error_count` 和 `pg_exporter_server_scrape_error_count`，轮次汇总日志为 INFO `interrupted`；查询错误计数与 fatal 查询的 ERROR 日志仍然保留。因此，恰好与轮次中断重叠的真实失败可能不计入这两个轮次计数。轮次正常完成时，连接／预检失败和 fatal 查询失败（包括自身超时）仍按错误计数；非 fatal 失败仍体现在查询级计数中。

负数 timeout 的 fatal 采集器若被抓取取消，会按完整结果 TTL 缓存失败，后续抓取可能持续报告 `pg_up 0`。建议 fatal 采集器使用正数 timeout。其他长 TTL 查询失败后按 v1.7.1 的退避规则重试。[v1.7.1 失败重试](/zh/design/scrape-lifetime/#failure-retry)

### 自监控指标 {#self-monitoring-metrics}

PostgreSQL 的内置指标前缀默认为 `pg`，PgBouncer 默认为 `pgbouncer`。`--namespace` 可以修改此类前缀，非法前缀会在启动时被拒绝；它不会改变 YAML 中定义的指标名。

| 指标 | 类型 | 标签 | 含义 |
|:---|:---|:---|:---|
| `pg_up` | Gauge | — | 采集所见的主目标可用状态；中断规则见下文 |
| `pg_version` | Gauge | — | 主目标的版本号 |
| `pg_in_recovery` | Gauge | — | 从库为 1，主库为 0；在 `pg_up = 1` 时使用 |
| `pg_exporter_build_info` | Gauge | version、revision、branch、builddate、goversion、goos、goarch | 恒为 1，标签记录构建信息 |
| `pg_exporter_up` | Gauge | — | 恒为 1 |
| `pg_exporter_uptime` | Gauge | — | exporter 初始化以来的秒数 |
| `pg_exporter_scrape_total_count` | Counter | — | 采集轮数 |
| `pg_exporter_scrape_error_count` | Counter | — | 主目标出现连接错误或致命采集器错误的轮数 |
| `pg_exporter_scrape_duration` | Gauge | — | 最近一轮采集的耗时，单位为秒，也计入中断的轮次 |
| `pg_exporter_last_scrape_time` | Gauge | — | 最近一轮采集结束时的 Unix 时间戳 |
| `pg_exporter_server_scrape_duration` | Gauge | datname | 数据库最近一轮采集的耗时，单位秒 |
| `pg_exporter_server_scrape_total_seconds` | Gauge | datname | 数据库累计采集耗时，单位秒 |
| `pg_exporter_server_scrape_total_count` | Gauge | datname | 数据库采集轮数 |
| `pg_exporter_server_scrape_error_count` | Gauge | datname | 数据库连接错误或致命采集器错误次数 |
| `pg_exporter_query_scrape_total_count` | Gauge | datname、query | 采集器调用次数，含缓存命中和谓词跳过 |
| `pg_exporter_query_scrape_error_count` | Gauge | datname、query | 返回错误的调用次数，含复用已缓存错误的调用 |
| `pg_exporter_query_scrape_hit_count` | Gauge | datname、query | 从结果缓存成功返回的调用次数，含复用谓词跳过结果的调用 |
| `pg_exporter_query_scrape_metric_count` | Gauge | datname、query | 采集器当前结果中的样本数 |
| `pg_exporter_query_scrape_duration` | Gauge | datname、query | 最近一次实际执行耗时，单位秒；缓存命中时保留原值 |
| `pg_exporter_query_scrape_predicate_skip_count` | Gauge | datname、query | 因谓词返回 false、NULL 或零行而跳过的调用次数，含复用缓存的跳过结果 |
| `pg_exporter_query_cache_ttl` | Gauge | datname、query | 最近一次采集该数据库时记录的剩余秒数，包含 v1.7.1 的失败退避 |
{.full-width .wide .expand}

这些序列也会附加配置的固定标签。在 `pg_exporter_build_info` 上，`version`、`revision`、`branch`、`builddate`、`goversion`、`goos` 与 `goarch` 的构建信息值优先于用户标签。数据库或查询级内置样本的标签无效时，会记录警告并跳过该样本，避免 panic。数据库和采集器级别的累计计数以 Gauge 暴露。服务器重新规划时会重置采集器统计，配置重载也会触发这一过程。数据库连接对象重建时会重置该数据库的统计。

`--disable-intro` 会隐藏表中所有内置指标，包括 `pg_up`。YAML 指标、Go/进程指标和 HTTP 健康检查仍然可用。

中断时，`pg_up` 保留主目标此前的可用状态；若本轮预检已成功，则保留为 1。若首次抓取的预检被中断，沿用启动预检记录的状态。子数据库中断采用相同的单库规则，不增加主目标的错误计数。

## 健康检查 {#health-checks}

### GET /up {#get-up}

初始化后，HTTP 健康状态只由每秒一次的后台探测更新。慢采集不再占用探测所需的锁，采集完成也不会覆盖更新的探测结果。HTTP 健康请求只读取快照，不执行 SQL。`pg_up` 与 `pg_in_recovery` 仍属于采集指标：fatal 采集器失败可能使 `pg_up` 为 0，而数据库可达时 `/up` 仍返回 200。PostgreSQL 主连接池最多三个连接，PgBouncer 最多两个，每个发现数据库最多一个。

**自 v1.8.0 起**，只有在生效的 `--connect-timeout`（默认 100 毫秒）到期前成功的探测才能刷新角色。快照从上次发布时起算，有效期为两秒加上该超时（默认共 2.1 秒）。过期后，`/up`、`/primary`、`/replica` 及其别名均返回 `503 unknown`，直到发布新的探测结果。在相同情况下，v1.7.2 会继续返回旧快照。[探测有效期](/zh/design/target-state-contracts/#probe-expiry)

| 响应正文 | HTTP 状态 | 含义 |
|:---|:---|:---|
| `primary` | 200 | 目标可达，且未处于恢复模式 |
| `replica` | 200 | 目标可达，且处于恢复模式 |
| `starting` | 503 | PostgreSQL 在健康探测时返回 SQLSTATE `57P03` |
| `down` | 503 | 目标探测失败 |
| `unknown` | 503 | 尚无健康快照或快照已过期 |

```bash
curl -i http://127.0.0.1:9630/up
```

`/health`、`/liveness`、`/readiness` 和 `/read` 使用同一处理器，检查的是数据库目标，而非 exporter 进程本身。在 Kubernetes 中，如果希望数据库故障只影响就绪状态、不重启 exporter，可使用 TCP 存活探针和 HTTP 就绪探针：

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

## 流量路由 {#traffic-routing}

角色检查使用主连接 PostgreSQL 目标的 `pg_is_in_recovery()`。它们判断角色和连通性，不检查应用权限或事务只读设置。

| 缓存状态 | `/primary` | `/replica` | `/read` |
|:---|:---|:---|:---|
| `primary` | 200 | 404 | 200 |
| `replica` | 404 | 200 | 200 |
| `down`、`starting`、`unknown` | 503 | 503 | 503 |

响应正文为状态名称。在 PgBouncer 模式下，`SHOW VERSION` 探测成功会被映射为 `primary`，并不代表连接池后端 PostgreSQL 的角色。按角色路由时，应使用直接连接 PostgreSQL 的 exporter。

每个健康响应从同一个原子状态快照生成 HTTP 状态码与正文，修复并发状态变化时可能出现的矛盾响应；状态仍然来自缓存。指标路径校验还会确认请求在当前 HTTP mux 下确实进入指标处理器。为兼容旧版 mux，优先使用 `/metrics` 这样的未转义路径。

### GET /primary {#get-primary}

别名：`/leader`、`/master`、`/read-write`、`/rw`。

### GET /replica {#get-replica}

别名：`/standby`、`/slave`、`/read-only`、`/ro`。

### GET /read {#get-read}

`/up` 的别名，主库和从库均可返回成功。

### HAProxy 示例 {#haproxy-example}

在每个 PostgreSQL 实例旁运行 exporter。客户端流量发送到 5432 端口，健康检查发送到 9630 端口：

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

使用 `/read` 可将读流量发往主库或从库。Pigsty 的默认服务由 HAProxy 检查 8008 端口上的 Patroni REST API，详见 [Pigsty 的 PostgreSQL 服务](https://pigsty.cc/docs/pgsql/service/)。

## 运维端点 {#operational-endpoints}

**自 v1.8.0 起**，启动和重载会拒绝与当前模式的内置指标同名的采集器输出，例如默认命名空间中的 `pg_up`。重载被拒绝时保留旧计划及缓存。`--namespace` 决定保留哪些名称，`--disable-intro` 解除保留。多语句查询只取第一个结果集，关闭结果集时收到错误会使整个采集器失败。关闭结果缓存后，`pg_exporter_query_cache_ttl` 报告零。`/explain` 与 `--dry-run` 用 `timeout: -1` 表示已关闭查询超时。[采集结果](/zh/design/collector-results/#publication)

### GET /reload / POST /reload {#get-reload--post-reload}

用 POST 重载当前选择的配置文件或目录：

```bash
curl -fsS -X POST http://127.0.0.1:9630/reload
```

| HTTP 状态 | 响应 | 含义 |
|:---|:---|:---|
| 200 | `server reloaded` | 新定义已生效，下次抓取时重新规划 |
| 500 | `fail to reload: ...` | 重载被拒绝，继续使用之前的定义 |
| 405 | `method not allowed` | 请用 GET 或 POST；响应头包含 `Allow: GET, POST` |

重载会替换采集器定义，清除其缓存和查询统计，使旧计划失效。重载不会执行新 SQL。空 YAML 文件属于有效配置，会将计划替换为零个配置采集器，内置指标仍保留；单文件重载被拒绝时保留旧定义。完成后抓取 `/metrics`，检查采集器错误。目录加载可以跳过无效文件并加载其他有效文件，应检查日志中的 `skip config` 警告。

Unix 上还可以发送 `SIGHUP` 或 `SIGUSR1` 重载。`SIGTERM` 会结束进程，不等待活跃 HTTP 请求完成。修改连接 URL、固定标签、Tag 或监听地址需要重启进程。通过防火墙、反向代理或 `--web.config.file` 限制管理访问，详见[安全指南](/zh/security/)。

自 v1.7.0 起，会在下一个 HTTP 请求时应用 `--web.config.file` 中修改后的 `rate_limit` 设置。

### GET /explain {#get-explain}

返回主连接选中的采集器的纯文本定义，包括 SQL、标签、TTL、超时和指标映射（自 v1.7.0 起，对优先级相同的分支按分支名稳定排序）。首次规划前和刚完成重载时，输出为空。先执行一次抓取：

```bash
curl -fsS http://127.0.0.1:9630/metrics >/dev/null
curl -fsS http://127.0.0.1:9630/explain
```

使用内置配置采集 PostgreSQL 主库时，可以看到以下片段。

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

`pg_primary_only` 是选中的 YAML 分支，其指标使用 `pg` 前缀，例如 `pg_timestamp`。`TTL 1` 表示抓取时可以复用一秒内的缓存结果。

此端点不执行 PostgreSQL `EXPLAIN` 或谓词查询，不列出被排除的分支，也不包含自动发现数据库的计划。分支排除原因见调试日志。查看其他数据库的计划时，用 `pg_exporter --explain --fail-fast --url=...` 直接连接该数据库。

### GET /stat {#get-stat}

返回主连接选中的采集器的纯文本统计表：

```bash
curl -fsS http://127.0.0.1:9630/stat
```

以下两行取自 v1.6.1 默认配置首次抓取 PostgreSQL 18.7 后的输出：

```text
name                     total      hit        error      skip       metric     ttl/s  duration/ms
pg                       1          0          0          0          15         1      0.596459
pg_db                    1          0          0          0          148        10     4.563542
```

| 列 | 含义 |
|:---|:---|
| `total` | 自本次计划建立以来的采集器调用次数，包括缓存命中和因谓词跳过的调用 |
| `hit` | 成功从结果缓存返回的次数 |
| `error` | 返回错误的调用次数，包含缓存的错误。具体原因见导出器日志 |
| `skip` | 因谓词返回 false、NULL 或零行而跳过的次数。复用已跳过的采集结果时，`hit` 与 `skip` 各加一 |
| `metric` | 当前结果中的样本数 |
| `ttl/s` | 上次采集时剩余的秒数，取整数，包含 v1.7.1 的失败退避。下次采集或重新规划前，反复读取 `/stat` 会看到同一个值 |
| `duration/ms` | 最近一次刷新结果的耗时，单位为毫秒，包含谓词检查。命中缓存时保留该值 |

跨数据库比较时，使用 `pg_exporter_query_*` 的 `datname` 标签。`query` 标签和 `/stat` 的 `name` 列都取采集器的 `name`（如 `pg_db`）。同一数据库中同时选中的同名分支共用这组统计，可在 `/explain` 中查看分支键。

### GET /version {#get-version}

返回版本、提交、分支、Go 版本、构建日期、操作系统和架构：

```bash
curl -fsS http://127.0.0.1:9630/version
```

验证部署时，用此端点确认正在运行的二进制版本。
