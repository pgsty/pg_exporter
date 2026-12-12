---
title: "故障排查"
linkTitle: "故障排查"
description: "按症状定位启动、连接、指标缺失、慢抓取、重载与软件包问题"
weight: 70
icon: fa-solid fa-stethoscope
categories: [指南]
---

按进程、HTTP 访问、数据库连接、单个采集器的顺序检查。`pg_up 1` 表示上次抓取成功连接主目标，并完成了标记为 `fatal` 的采集器；其他采集器或自动发现库仍可能出错。

## 初步检查 {#initial-checks}

```bash
# 进程与日志
systemctl status pg_exporter --no-pager
journalctl -u pg_exporter -n 100 --no-pager

# HTTP 响应与版本
curl -fsS http://127.0.0.1:9630/version
curl -i http://127.0.0.1:9630/up

# 核心指标
curl -fsS http://127.0.0.1:9630/metrics \
  | grep -E '^(pg|pgbouncer)_(up|version|in_recovery)(\{| )'

# 采集计划与运行统计
curl -fsS http://127.0.0.1:9630/explain
curl -fsS http://127.0.0.1:9630/stat
```

| 现象 | 优先检查的层面 |
|:---|:---|
| 单元立即退出 | 参数、配置路径、指标路径、监听地址、文件权限 |
| 端口可访问但 `/up` 为 503 | 目标 URL、网络、认证、`pg_hba.conf`、TLS、启动探测状态 |
| `/up` 为 200，但某指标族缺失 | 动态规划、版本/角色/标签/谓词、自动发现、关闭的采集器 |
| `/metrics` 报错或 Prometheus 超时 | 慢查询、抓取超时、重复或无效的指标样本 |
| exporter 健康但 Prometheus Target Down | Prometheus 地址、协议、认证、TLS、防火墙、指标路径 |
{.full-width}

## 进程无法启动 {#process-will-not-start}

### `no valid config path` {#no-valid-config-path}

配置搜索顺序为 `--config`、`PG_EXPORTER_CONFIG`、`./pg_exporter.yml`、`/etc/pg_exporter.yml`、`/etc/pg_exporter`。确认运行用户可以读取文件：

```bash
sudo -u prometheus test -r /etc/pg_exporter.yml
sudo -u prometheus /usr/bin/pg_exporter \
  --config=/etc/pg_exporter.yml \
  --dry-run >/dev/null
```

`--dry-run` 不需要在线数据库，会解析并解释原始配置。配置目录忽略普通子目录，按字母顺序加载 `.yaml` / `.yml` 条目（自 v1.7.0 起，支持跟随指向采集器目录的 `.yml` / `.yaml` 符号链接，遇到指回祖先目录的环路时记录警告并跳过）；后加载文件中的同名顶层分支会覆盖前一个定义。

### 指标路径非法 {#invalid-telemetry-path}

自 v1.4.0 起，`--web.telemetry-path` 必须是以 `/` 开头的规范字面路径，不能包含查询串、Fragment、Go ServeMux 通配符，也不能与 `/up`、`/reload`、`/version` 等内置端点冲突。

没有明确需求时保持 `/metrics`，修改后还要同步调整 Prometheus 的 `metrics_path`。

### 地址已被占用 {#address-already-in-use}

```bash
lsof -nP -iTCP:9630 -sTCP:LISTEN
```

停止冲突服务或更换 `--web.listen-address`。

## `pg_up` 为 0 或 `/up` 返回 503 {#pg_up-is-0-or-up-returns-503}

用 `curl -i http://127.0.0.1:9630/up` 查看响应正文。v1.8.0 返回 `503 unknown` 时，当前没有有效的健康观测。如果之前角色正常，请检查健康探测是否阻塞、建连是否延迟。[健康快照](/zh/api/#get-up)默认有效期为 2.1 秒。抓取 `/metrics` 不会刷新快照。

软件包服务可在 `/etc/default/pg_exporter` 的 `PG_EXPORTER_OPTS` 中设置 `--log.level=debug`，再重启服务。这样会保留原来的运行用户与连接设置：

```bash
sudo systemctl restart pg_exporter
sudo journalctl -u pg_exporter -f
```

前台运行时，使用实际目标 URL，通过 `.pgpass` 或密钥文件提供密码：

```bash
PG_EXPORTER_URL='postgres://monitor@db.example.com:5432/postgres?sslmode=verify-full&sslrootcert=/etc/pg_exporter/ca.crt' \
pg_exporter --config=/etc/pg_exporter.yml --log.level=debug
```

依次检查：

1. DNS 与目标主机端口的 TCP 可达性。
2. 数据库名与登录角色。
3. `pg_hba.conf` 的来源地址、认证方式与重载状态。
4. 密码来源：URL、`.pgpass` 或 `PG_EXPORTER_URL_FILE`。
5. `.pgpass` 是否为 `0600`、主机名是否匹配、运行用户 HOME 是否正确。
6. TLS CA 路径、主机名与 `sslmode`。
7. 监控角色的连接上限与实例的剩余连接数。监控 N 个额外 PostgreSQL 数据库的 exporter 访问完这些库后可持有 `3 + N` 个连接，子库的空闲连接也算在内。还要计入同一实例上共用该角色的其他 exporter。[自动发现与连接预算](/zh/deploy/#auto-discovery)
8. 每次元数据预检和健康探测的默认超时为 100 毫秒，由 `--connect-timeout` 设置。若建连握手过慢，可在数据库 URL 中设置 `connect_timeout`，单位为秒。

排查后恢复 `--log.level=info` 并重启服务。

软件包服务以 `prometheus` 用户运行；用当前 Shell 用户测试成功，并不能证明服务用户也能成功。

导出器先检查一次目标，再开始监听 HTTP。默认情况下，即使首次预检失败，HTTP 服务也会启动，后续健康探测和指标抓取会重试。如果首次预检失败就应退出，使用 `--fail-fast`。要从命令行检查连接后退出，使用 `--explain --fail-fast`。自 v1.7.0 起，只要此前已成功完成过一次库发现，主库后续发生目录权限错误、登录失败、元数据超时或 fatal 采集器失败时，`/metrics` 会报告 `pg_up 0` 并继续返回已发现子库的新样本；仅当共享端点拨号失败或服务器返回 `57P03` 时跳过子库。

## 指标缺失 {#metrics-are-missing}

先抓取一次 `/metrics` 以生成计划。`/explain` 只显示主目标上选中的采集器。采集器缺失时，对照 YAML 检查服务器版本、角色与标签；调试日志会记录分支未被选中的原因。重点检查：

- 服务器版本不在 `[min_version, max_version)`；
- 主库/从库角色不匹配；
- `extension:`、`schema:`、`dbname:` 或 `username:` 事实缺失；
- 自定义正标签缺失，或命中了 `not:` 标签；
- 谓词查询返回 false；
- `skip: true`；
- 数据库被自动发现排除。

包含/排除名单只影响额外发现的数据库。连接 URL 指定的数据库始终会被监控，即使它在默认排除名单 `template0,template1,postgres` 中。选中的采集器也可能被谓词跳过，或者查询成功但返回零行；结合 `/stat` 与 SQL 结果检查。

## 单个采集器失败 {#one-collector-fails}

通过 `/stat` 检查主目标。全部监控库的采集器状态由带 `datname`、`query` 标签的自监控指标提供：

```promql
pg_exporter_query_scrape_error_count > 0
```

该值统计自上次生成计划以来的错误，非零值可能来自历史故障。再次抓取，检查数值是否增长，并从日志读取错误内容。

`duplicate label set` 表示标量查询为同一组标签返回了多行。应在 SQL 中聚合，或添加能区分对象的标签。自 v1.6.1 起，会在指标汇总前丢弃该采集器结果；非致命失败时其他采集器仍可输出。只有直方图指标的采集器仍会合并同标签多行；不同采集器输出重复时序仍属于需要另行修正的配置问题。

常见原因：

- 监控角色无权访问可选视图或函数；
- 扩展/Schema 安装在另一个数据库；
- 自定义 SQL 结果列与 YAML `metrics` 清单不一致；
- 配置声明的 `LABEL` 列没有返回（本次不会输出该采集器的任何指标）；
- 查询超过超时；
- 扩展或预发布 PostgreSQL 视图结构变化。

请在相同数据库中以监控用户手工执行采集器 SQL，并确保即使返回零行，结果列名也完整一致。

同名换库后，先确认指标来自哪条连接。从 v1.7.1 起，替换库首次预检成功后就会刷新该库的表指标。`pg_size` 等实例级采集器在主连接上运行，按各自的 TTL 刷新对其他库的观测。[同名数据库替换](/zh/design/target-state-contracts/#database-replacement)

### `pg_query` 缺失或只剩监控 SQL {#pg-query}

`pg_query` 失败时，HTTP 仍可返回 200，`pg_up` 仍可为 1。先检查 `/explain` 是否选中[对应分支](/zh/compatibility/#pg-stat-statements)。用监控账号登录导出器的主连接数据库，核对安装位置。第二条查询无行表示该库未安装扩展。

```sql
SELECT current_database(), current_user, current_setting('search_path');
SELECT e.extversion, n.nspname, a.default_version
FROM pg_catalog.pg_extension e
JOIN pg_catalog.pg_namespace n ON n.oid = e.extnamespace
LEFT JOIN pg_catalog.pg_available_extensions a ON a.name = e.extname
WHERE e.extname = 'pg_stat_statements';
```

只执行匹配服务器版本的一条语句。以下检查会实际读取统计，不显示 SQL 文本。`LIMIT 0` 可以检查列名，但无法确认模块已经预加载。

```sql
-- PG17+
SELECT queryid, total_exec_time, wal_bytes, shared_blk_read_time, shared_blk_write_time
FROM pg_stat_statements(false) LIMIT 1;
-- PG13–16
SELECT queryid, total_exec_time, wal_bytes, blk_read_time, blk_write_time
FROM pg_stat_statements(false) LIMIT 1;
-- PG9.4–12
SELECT queryid, total_time, blk_read_time, blk_write_time
FROM pg_stat_statements(false) LIMIT 1;
-- PG9.1–9.3
SELECT md5(query), total_time FROM pg_stat_statements LIMIT 1;
```

| 现象 | 下一步 |
|---|---|
| `42703` 缺列 | 核对扩展定义。PG13–16 用到 1.8 引入的 `total_exec_time` 和 `wal_bytes`。PG17+ 用到 1.11 引入的共享块计时列。升级服务器二进制不会自动更新库内定义。 |
| `42883` 找不到函数，或 `42501` 权限不足 | 核对布尔参数签名、扩展所在模式是否在有效的 `search_path` 中，以及监控账号的模式 USAGE 和函数 EXECUTE 权限。 |
| `55000` 提示必须预加载 | 由管理员核对 `shared_preload_libraries`，保留现有模块并添加 `pg_stat_statements`，安排重启 PostgreSQL。 |
| 能读取但没有业务查询 | 检查业务会话的跟踪设置、PG14+ 的查询 ID 计算以及筛选条件。仅 `userid <> 10 AND calls > 4` 的条目参与分组，整个实例按调用次数取前 128 组。[专用监控账号的设置、验证与撤销](/zh/deploy/#monitoring-sql) |
| 不同用户的查询合并为 `query=""` | 普通账号看不到其他用户的 `queryid` 时，NULL 会按库归到同一组。PG10+ 核对 `pg_read_all_stats` 权限（`pg_monitor` 包含它）。PG9.4–9.6 普通账号存在此限制。更早的分支对被遮蔽的查询文本取哈希也无法区分这些语句。 |

确认需要升级后，由管理员核对升级路径和依赖对象，再在可写主库的对应数据库中执行 `ALTER EXTENSION pg_stat_statements UPDATE`。例如 1.10 升至 1.11 会重建视图，依赖该视图的自建对象可能阻止升级（`2BP01`）。先规划这些对象的迁移，避免直接级联删除。等待下一次实际刷新（默认 TTL 10 秒），确认预期的 `pg_query_calls` 样本恢复，错误计数 `pg_exporter_query_scrape_error_count{query="pg_query"}` 不再增长。[上游模块说明](https://www.postgresql.org/docs/18/pgstatstatements.html) · [扩展升级](https://www.postgresql.org/docs/18/sql-alterextension.html)

## 抓取缓慢或超时 {#scrapes-are-slow-or-time-out}

`/metrics` 返回 HTTP 503 时，用 `curl -i` 查看响应正文。自 v1.6.0 起，只要连接仍能返回响应，就可以从以下两条消息判断原因。

- `exporter busy; retry later` 表示所有 HTTP 名额已满。v1.6.0 至 v1.7.0 有两个名额，从 v1.7.1 起有 32 个。检查同时到达的抓取方数量，以及客户端是否长时间占用写回名额。
- `scrape canceled or timed out` 表示请求被取消或采集预算耗尽。默认预算为 30 秒，可用有限正数 `X-Prometheus-Scrape-Timeout-Seconds` 缩短。在共享采集实现中，接近整轮 30 秒期限才加入的读者也可能收到此响应。单个读者提前超时，其他有效读者仍可继续等待。

采集轮次中断时，exporter 停止启动后续采集器和数据库，并取消预检和无界查询（负数 timeout）。已经开始且 timeout 为正数的采集器在自身期限内完成谓词与主 SQL，结果照常缓存。连接仍允许响应时，中断的抓取返回 503。驱动与网络阻塞可能拉长实际耗时，建连握手的期限可用 DSN 的 `connect_timeout` 设置。

中断轮次不增加 `pg_exporter_scrape_error_count` 和 `pg_exporter_server_scrape_error_count`，轮次汇总日志为 INFO `interrupted`；查询错误计数与 fatal 查询的 ERROR 日志仍然保留。因此，恰好与轮次中断重叠的真实失败可能不计入这两个轮次计数。轮次正常完成时，连接／预检失败和 fatal 查询失败（包括自身超时）仍按错误计数；非 fatal 失败仍体现在查询级计数中。

容量或膨胀指标在查询超时后消失时，查看 `pg_exporter_query_cache_ttl` 和 `/stat` 中该查询的 `error` 列。每个观察到错误的轮次都会增加这个计数，退避期间跳过 SQL 的轮次也计入。从 v1.7.1 起，结果 TTL 大于 10 秒的采集器下轮可立即重试一次。连续失败后进入退避，TTL 指标显示上轮采集时剩余的等待秒数。v1.7.0 及以前会按完整的结果 TTL 缓存错误。[失败重试策略](/zh/design/scrape-lifetime/#failure-retry)

负数 timeout 的 fatal 采集器若被抓取取消，会按完整结果 TTL 缓存失败，后续抓取可能持续报告 `pg_up 0`。建议 fatal 采集器使用正数 timeout。

`/stat` 以毫秒显示主目标各查询的耗时；`pg_exporter_query_scrape_duration` 按 `datname`、`query` 标签以秒报告耗时。两者都提供错误次数，具体错误内容在日志中。

常见处理顺序：

1. 优化或缩小 SQL 范围。
2. 增加 `ttl`，让昂贵结果在多次抓取之间复用。
3. 将合理的逐查询 `timeout` 设置在 Prometheus 抓取超时以内。
4. 用 `skip: true` 关闭可选高开销采集器。
5. 通过 `include-database` / `exclude-database` 缩小自动发现范围。
6. 控制拥有数千张表/索引数据库上的逐对象指标基数。

v1.6.x 按顺序抓取各个库。自 v1.7.0 起，先采集主连接库，随后最多同时采集 4 个已发现的数据库，每个库内的查询仍然串行。为这两段耗时预留预算，完整抓取应短于 Prometheus 的 `scrape_timeout` 与 `scrape_interval`。HTTP 服务另有 30 秒写超时。

## 重载失败 {#reload-fails}

```bash
curl -i -X POST http://127.0.0.1:9630/reload
```

- `200`：新配置已加载并通过校验，下次抓取将重新生成采集计划。
- `500`：响应包含解析、Schema、Label 冲突或配置路径错误；旧活动查询集仍然保留。
- `405`：只能使用 GET 或 POST，推荐 POST。

从目录重载返回 200 后，如果采集器指标消失，先检查配置目录下是否有 `.yml` 或 `.yaml` 文件。目录下没有这两类文件时，会成功加载零个配置采集器。有 YAML 文件、但合计读不到任何有效定义时，重载返回 500 并保留旧配置。如果只少了部分采集器，查看日志中的 `skip config` 警告。

目标 URL、监听地址、日志、命名空间、发现参数或 `--web.config.file` 路径改变后，需要重启服务。exporter-toolkit 会动态读取 Web 配置文件内容；同一路径下更新证书、Basic Auth 或（自 v1.7.0 起）`rate_limit` 设置不使用 `/reload`。

采集器 YAML 也可以通过 `SIGHUP` 重载；Unix 构建还支持 `SIGUSR1`。重载后，下次抓取重建计划，逐查询统计随之清零。

## Docker 与软件包常见坑 {#docker-and-package-pitfalls}

| 现象 | 可能原因与修复 |
|:---|:---|
| Docker 中 TLS 校验失败 | v1.6.0 起包含公共 CA 根证书；检查主机名与信任链，私有 CA 仍需挂载并设置 `sslrootcert` |
| 软件包服务忽略 `.pgpass` | 检查 `prometheus` 的主目录或 `PGPASSFILE`，将文件归属服务用户并设为 `0600` |
| RPM 自动化找不到 v1.4.1 产物 | 产物前缀从 `pg_exporter` 改为 `pg-exporter` |
| 容器替换后配置修改消失 | 将 `/etc/pg_exporter.yml` 从持久配置挂载 |
| 容器无法访问宿主机 PostgreSQL | `localhost` 指容器自身；使用数据库服务 DNS 或明确的宿主机路由 |
{.full-width}

## Bug 报告应包含的证据 {#evidence-to-include-in-a-bug-report}

- `pg_exporter --version` 或 `curl http://127.0.0.1:9630/version` 输出，以及安装方式
- 操作系统与体系结构
- PostgreSQL 或 PgBouncer 精确版本
- 脱敏目标 URL（保留协议、主机类别、端口、数据库与 `sslmode`）
- 相关采集器 YAML 与 SQL，并移除密钥
- 故障附近的 Debug 日志
- 该采集器对应的 `/explain` 与 `/stat` 内容
- 使用 v{{< param version >}} 内置配置是否可以复现

移除密码、私钥、客户标识与敏感 SQL 后，将上述信息提交到 [pgsty/pg_exporter Issues](https://github.com/pgsty/pg_exporter/issues)。
