---
title: "单往返预检、连接寿命与受控多库采集"
linkTitle: "预检与多库调度"
date: "2026-12-06T00:00:00+08:00"
lastmod: "2026-12-06T00:00:00+08:00"
authors: [Vonng]
categories: [design]
tags: [Design, PostgreSQL, Reliability]
summary: "v1.7.0：PostgreSQL 预检合为 1 RTT、连接池 10–12 分钟错峰回收、主库不可达短路子库，以及自动发现子库 4 并发受控采集。"
---

> **状态：** 已实现，待发布（计划随 v1.7.0 发布）。<br>
> **决策／最后核验：** 2026-12-06。<br>
> **范围：** 本地 `main`（v1.7.0 待发布），Go 1.27.4、`github.com/lib/pq` v1.12.3，涵盖 PostgreSQL 预检查询、连接池生命周期、主库不可达时的自动发现子库短路规则，以及自动发现子库的受控并发调度。<br>
> **交付：** 源码、race 单测、`make check`、本机一次性 PostgreSQL 18.7 多库实测及 `make docs-check` 均在本地完成；尚未推送、打标签、打包、部署或做生产负载验证。

## 背景 {#context}

在决定[保留 Go `lib/pq`](/zh/design/driver-compatibility/)并[否决跨独立采集器预发 SQL](/zh/design/libpq-batching/)之后，多库、大 schema 及较高网络延迟环境下仍有四类实际瓶颈：

1. **每次抓取每库 2 次预检往返，且子库冗余扫描 `pg_database`。** 每轮抓取都在主库和全部自动发现子库上依次执行 `SHOW server_version_num;` 与 `postgresMetadataSQL`，即使所有采集器都命中缓存也不例外；同时，并不执行库发现的子库也在每轮全量查询并比对 `pg_database`。
2. **连接池 1 分钟齐步回收。** `connMaxLifeTime` 固定为 `1m`。同一轮发现的子库每 60 秒同时断连重连，在默认 100 ms `--connect-timeout` 下放大 TLS/SCRAM 冷握手抖动；同时 `pg_table_size` 的 TTL 为 300 秒，导致其每次刷新必然落在全新后端的冷 relcache 上。
3. **实例宕机时子库超时雪崩。** 自动发现的子库都位于同一 PostgreSQL 实例上。当主库预检已经连不上时，原有循环仍会逐个串行尝试所有子库，把连接超时放大为 $N$ 倍，容易耗尽抓取预算。
4. **多库串行累加耗时。** 跨网络监控 10–30 个数据库时，逐库串行执行会线性拉长整轮抓取，尽管每个子库 `Server` 原本就拥有独立的单连接池。

## 决策 {#decisions}

### 1. 预检合为单往返，子库免查 `pg_database`

`postgresPrecheck` 将 `pg_catalog.current_setting('server_version_num')::int` 并入元数据查询，与 `current_catalog`、`current_user`、`pg_catalog.pg_is_in_recovery()`、`pg_namespace` 和 `pg_extension` 一次取回。

- 主目标（或任何设置了 `onDatabaseChange` 回调的 `Server`）继续包含 `pg_database` 子查询（`postgresMetadataSQL`）。
- 自动发现子库（`Forked == true` 且 `onDatabaseChange == nil`）使用去掉 `pg_database` 子查询的 `postgresForkedMetadataSQL`，不再扫描 `pg_database` 或计算库列表 diff，仅在 `s.Databases` 记录自身库名。

**部分失败与超时契约：**

- 整次 1-RTT 预检共用单个 `s.GetConnectTimeout()` 上下文期限。
- 预检失败（例如监控角色被撤销 `pg_extension` 权限报 `42501`）时，`s.UP` 置为 `false`，`s.Version` 与 `s.Planned` 保持原值（首次失败时仍为 `0` 和 `false`），不再在失败的首次预检中发布新版本号。
- `pg_catalog.current_setting('server_version_num')::int` 兼容 PostgreSQL 9.1–19 及 PgBouncer session/transaction 转发业务库。PgBouncer 管理库预检（`SHOW VERSION;`）保持不变。

### 2. 连接寿命延长至 10–12 分钟并错峰抖动

`connMaxLifeTime` 从 `1m` 提高到 `10m`，并按 DSN 的 FNV-64a 哈希附加 `[0, 2m)` 范围内的确定性抖动（`connLifetime()`）。

- 不同数据库的连接池错开回收，消除多库 60 秒齐步重连毛刺。
- 300 秒 TTL 的 `pg_table_size` 得以命中热后端，同时 10–12 分钟回收仍可限制 PostgreSQL 后端 `CacheMemoryContext` 增长并及时适配 DNS/VIP 切流。
- 在一次性 PostgreSQL 18.7（2,000 张表、4,000 个索引）上实测，热后端使 `pg_table_size` 的 shared buffer 命中从冷连接的 **127,808（168.7 ms）** 降至 **279（109.4 ms）**。

### 3. 主库预检不可达时短路跳过自动发现子库

`Server.collect` 返回本轮是否通过预检（`answered`）。`Exporter.collect` 仅在主库通过预检且请求未取消时执行自动发现子库采集。

- **主库不可达（`beforeScrape` 失败）：** 立即跳过本轮所有子库，避免宕机时出现 `N × connect_timeout` 级联等待，确保 `/metrics` 迅速返回 `pg_up 0`。
- **主库可达但 fatal 采集器报错：** `answered` 为 `true`，主库照常报告 `pg_up 0`，自动发现子库继续采集。

### 4. 自动发现子库 4 并发受控采集

`Exporter.collectPeripheralServers` 以固定上限 **4**（`peripheralScrapeConcurrency = 4`）并发采集自动发现子库。

- 0 或 1 个子库时不启动额外 goroutine。
- 2 个及以上子库时最多 4 个库并行；每个子库拥有独立的 `MaxConn = 1` 连接池与 `Server.lock`，绝不占用主目标的 3 槽连接池，也不影响每秒独立健康探针。
- 单库内部（主库及每个子库）的所有采集器继续严格按 `(Priority, Branch)` 顺序串行执行。
- 请求取消或预算到期后，worker 不再领取队列中的后续子库；已启动的最多 4 个子库沿用既有[采集生命周期](/zh/design/scrape-lifetime/)规则：已开始的正数 `timeout` 采集器在其自身期限内完成并缓存，负数 `timeout` 采集器随请求取消。

## 备选方案与非目标 {#alternatives-and-non-goals}

- **双结果集预检（`SHOW server_version_num; SELECT …` + `Rows.NextResultSet()`）：** 与单行方案同为 1 RTT，且在首次预检 `pg_extension` 报 `42501` 时可保住 `s.Version`（见[用 Go lib/pq 批量执行采集查询](/zh/design/libpq-batching/)）。鉴于预检失败时 `pg_up` 已为 `0`，引入多结果集读取状态机的收益不足以抵消复杂度，因而放弃。
- **无界子库并发或新增并发 CLI 参数：** 无界并发在 50–100 库实例上易造成连接与 CPU 尖峰；固定小上限 4 即可覆盖绝大多数多库提速收益，且避免扩增公开参数与环境变量契约。
- **为子库预检加跨抓取 TTL 缓存：** 会延迟感知子库 schema/扩展变化或单库 `CONNECT` 权限撤销，还需额外的拓扑漂移失效钩子。保留 1 RTT 且免查 `pg_database` 的逐轮预检更简单透明。
- **改写 `0810-pg_table_size.yml`：** 在 PostgreSQL 18.7（2,000 表）上的 `EXPLAIN (ANALYZE, BUFFERS)` 实测表明，优化器已自动把 `pg_relation_size`、`pg_indexes_size`、`pg_total_relation_size(reltoastrelid)` 推迟到 `Sort` + `Limit 256` 之上的 `Result` 节点（原 SQL 153.7 ms vs 子查询 146.2 ms）。90% 以上耗时来自精确排名所需的全表 `pg_total_relation_size(rel.oid)` `stat()`；用 `relpages` 预筛会静默漏掉未分析表或索引膨胀大表，因此保留精确 SQL。
- **修改默认 `--connect-timeout`（100 ms）或默认查询 `timeout`（0.1 s）：** 为保留本机部署下的快速失败语义，不改公开默认值；跨网络远程监控继续显式配置 `-T` 与 DSN `connect_timeout`。
- **不做驱动迁移、不做跨采集器 Pipeline、不做主库多 worker 池，也不引入后台异步刷新（SWR）。**

## 不变量与验证 {#verification}

- 保持既有锁序（`Exporter.lock` → `Exporter.sLock` → `Server.lock` → `Server.dbMu`）与 AST 架构守卫（`arch_test.go`）。
- 确定性单测与 `-race` 覆盖：
  - 主库 1-SQL 预检、版本/资格变化重规划及失败状态保留（`TestPrecheckReplansOnEligibilityChanges`）；
  - 子库免查 `pg_database` 与显式 `onDatabaseChange` 回退（`TestForkedPrecheckSkipsDatabaseList`）；
  - `[10m, 12m)` 确定性错峰连接寿命（`TestServerConnLifetimeStaggered`）；
  - 主库预检失败短路 vs 主库可达但 fatal 报错时子库继续采集（`TestPrimaryUnreachableSkipsPeripheralDatabases`）；
  - 4 并发上限、请求取消阻断排队子库，以及 4 槽全满时并发 `RemoveServer` 不泄漏连接池（`TestPeripheralServersBoundedConcurrencyAndCancellation`、`TestExporterCollectMetricsAndLifecycle`）。
- 本机一次性 PostgreSQL 18.7 实测验证多库自动发现、受控并发抓取、停启库短路与恢复，以及完整默认配置采集。

## 相关设计记录 {#related}

- [PgBouncer 为什么导致 pgx 迁移回退](/zh/design/driver-compatibility/)
- [用 Go lib/pq 批量执行采集查询](/zh/design/libpq-batching/)
- [SQL 采集的总时限与客户端取消](/zh/design/scrape-lifetime/)
- [目标身份与一致的健康检查响应](/zh/design/target-state-contracts/)
