---
title: "单往返预检、连接寿命与受控多库采集"
linkTitle: "预检与多库调度"
date: "2026-12-06T00:00:00+08:00"
lastmod: "2026-12-06T00:00:00+08:00"
authors: [Vonng]
categories: [design]
tags: [Design, PostgreSQL, Reliability]
summary: "已随 v1.7.0 发布：采用单往返预检、连接错峰回收和最多四库并发采集；主连接库遇到目录权限错误时，已发现的子库仍然采集。"
---

> **状态：** 已随 v1.7.0 发布。<br>
> **决策／最后核验：** 2026-12-06。<br>
> **范围：** `main` 上的 v1.7.0（源码 `364287d`），Go 1.27.4、`github.com/lib/pq` v1.12.3。涵盖 PostgreSQL 预检、连接寿命、已发现子库的采集调度，以及内置表、索引和序列采集器的采样与权限。<br>
> **交付：** `v1.7.0` 标签指向 `364287d`；[CI](https://github.com/pgsty/pg_exporter/actions/runs/47618555358) 与 [Release 工作流](https://github.com/pgsty/pg_exporter/actions/runs/47618725301)通过，GitHub Release、压缩包、RPM／DEB、校验和及多架构 Docker 镜像已发布。生产部署与生产负载验证仍属独立步骤。

## 背景 {#context}

在决定[保留 Go `lib/pq`](/zh/design/driver-compatibility/)并[否决跨独立采集器预发 SQL](/zh/design/libpq-batching/)之后，多库、大 schema 及较高网络延迟环境下仍有四类实际瓶颈：

1. **每次抓取每库 2 次预检往返，且子库冗余扫描 `pg_database`。** 每轮抓取都在主库和全部自动发现子库上依次执行 `SHOW server_version_num;` 与 `postgresMetadataSQL`，即使所有采集器都命中缓存也不例外；同时，并不执行库发现的子库也在每轮全量查询并比对 `pg_database`。
2. **连接池 1 分钟齐步回收。** `connMaxLifeTime` 固定为 `1m`。同一轮发现的子库每 60 秒同时断连重连，在默认 100 ms `--connect-timeout` 下放大 TLS/SCRAM 冷握手抖动；同时 `pg_table_size` 的 TTL 为 300 秒，导致其每次刷新必然落在全新后端的冷 relcache 上。
3. **实例宕机时子库超时雪崩。** 自动发现的子库都位于同一 PostgreSQL 实例上。当主库预检已经连不上时，原有循环仍会逐个串行尝试所有子库，把连接超时放大为 $N$ 倍，容易耗尽抓取预算。
4. **多库串行累加耗时。** 跨网络监控 10–30 个数据库时，逐库串行执行会线性拉长整轮抓取，尽管每个子库 `Server` 原本就拥有独立的单连接池。

## 决策 {#decisions}

### 1. 预检合为单往返，子库免查 `pg_database` {#single-rtt-precheck}

`postgresPrecheck` 将 `pg_catalog.current_setting('server_version_num')::int` 并入元数据查询，与 `current_catalog`、`current_user`、`pg_catalog.pg_is_in_recovery()`、`pg_namespace` 和 `pg_extension` 一次取回。

- 主目标（或任何设置了 `onDatabaseChange` 回调的 `Server`）继续包含 `pg_database` 子查询（`postgresMetadataSQL`）。
- 自动发现子库（`Forked == true` 且 `onDatabaseChange == nil`）使用去掉 `pg_database` 子查询的 `postgresForkedMetadataSQL`，不再扫描 `pg_database` 或计算库列表 diff，仅在 `s.Databases` 记录自身库名。

在 v1.7.1 候选版中，自动发现的子库会在这次往返中从 `pg_database` 查自己的 OID。常规自动发现仍只在主连接上枚举其他数据库。[同名数据库替换](/zh/design/target-state-contracts/#database-replacement)

**部分失败与超时契约：**

- 整次 1-RTT 预检共用单个 `s.GetConnectTimeout()` 上下文期限。
- 预检失败（例如监控角色被撤销 `pg_extension` 权限报 `42501`）时，`s.UP` 置为 `false`，`s.Version` 与 `s.Planned` 保持原值（首次失败时仍为 `0` 和 `false`），不再在失败的首次预检中发布新版本号。
- `pg_catalog.current_setting('server_version_num')::int` 兼容 PostgreSQL 9.1–19 及 PgBouncer session/transaction 转发业务库。PgBouncer 管理库预检（`SHOW VERSION;`）保持不变。

### 2. 连接寿命延长至 10–12 分钟并错峰抖动 {#staggered-connection-lifetime}

`connMaxLifeTime` 从 `1m` 提高到 `10m`，并按 DSN 的 FNV-64a 哈希附加 `[0, 2m)` 范围内的确定性抖动（`connLifetime()`）。

- 不同数据库的连接池错开回收，消除多库 60 秒齐步重连毛刺。
- 300 秒 TTL 的 `pg_table_size` 得以命中热后端，同时 10–12 分钟回收仍可限制 PostgreSQL 后端 `CacheMemoryContext` 增长并及时适配 DNS/VIP 切流。
- 在一次性 PostgreSQL 18.7（2,000 张表、4,000 个索引）上实测，热后端使 `pg_table_size` 的 shared buffer 命中从冷连接的 **127,808（168.7 ms）** 降至 **279（109.4 ms）**。

### 3. 将故障限制在受影响的数据库 {#database-local-failures}

导出器保留主连接库上次成功预检时发现的数据库列表。如果主连接库失去对 `pg_extension` 等目录的读取权限（`42501`），本轮报告 `pg_up 0`，已发现的子库仍各自预检并采集。单库登录失败、元数据查询超时和主库 fatal 采集器失败也适用这一规则。新建的数据库在主库下次预检成功时加入列表。启动后首次发现成功前，子库列表为空。

如果主库预检在拨号阶段就无法连接公共端点，或 PostgreSQL 报告当前无法接受连接（`57P03`），本轮跳过其余数据库。对于多主机 DSN，驱动报告的每个主机错误都要满足此条件。请求取消时照常停止排队工作。判断直接使用预检错误，采集路径无需额外探测。

### 4. 自动发现子库 4 并发受控采集 {#bounded-concurrency}

`Exporter.collectPeripheralServers` 以固定上限 **4**（`peripheralScrapeConcurrency = 4`）并发采集自动发现子库。

- 0 或 1 个子库时不启动额外 goroutine。
- 2 个及以上子库时最多 4 个库并行；每个子库拥有独立的 `MaxConn = 1` 连接池与 `Server.lock`，绝不占用主目标的 3 槽连接池，也不影响每秒独立健康探针。
- 单库内部先执行 fatal 采集器，各组内均按 `(Priority, Branch)` 顺序串行执行。
- 请求取消或预算到期后，worker 不再领取队列中的后续子库；已启动的最多 4 个子库沿用既有[采集生命周期](/zh/design/scrape-lifetime/)规则：已开始的正数 `timeout` 采集器在其自身期限内完成并缓存，负数 `timeout` 采集器随请求取消。

### 5. 目录权限与稳定采样 {#catalog-permissions}

主配置通过 PostgreSQL 统计视图采集表、索引和序列指标。此前直接查询 `pg_index` 或 `pg_sequence`，会让收紧目录授权的安装丢失原本可读的指标。表采集器先按页数取前 256 张表，再按 OID 读取各表统计。索引按已读取的索引条目数取前 512 个。两者在排名相同时均按 OID 升序选取，因此升级时恰好卡在截点的并列对象可能更换。序列按 OID 升序取前 128 个。监控角色有序列的 `USAGE` 或 `SELECT` 权限时可以读取其值。两项权限都缺少时，序列值为 `NaN`，I/O 计数仍然上报。

在含 2,000 张表、4,000 个索引、300 个序列的 PostgreSQL 18.7 测试库中，热连接上测得的 SQL 执行时间中位数如下，单位为毫秒。

| 采集器 | 优化前 | 直接读目录（`921755f`） | 使用统计视图 |
|---|---:|---:|---:|
| `pg_table` | 12.52 | 1.45 | 2.37 |
| `pg_index` | 13.68 | 3.23 | 5.45 |
| `pg_seq` | 0.28 | 0.15 | 0.13 |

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
  - 目录权限错误、超时、拨号失败、多主机错误、fatal 采集器失败及恢复时的子库样本和主库错误计数（`TestPrimaryFailureScope`）；
  - 4 并发上限、请求取消阻断排队子库，以及 4 槽全满时并发 `RemoveServer` 不泄漏连接池（`TestPeripheralServersBoundedConcurrencyAndCancellation`、`TestExporterCollectMetricsAndLifecycle`）。
- 本机一次性 PostgreSQL 18.7 实测验证多库自动发现、受控并发抓取、停启库短路与恢复，以及完整默认配置采集。
- Docker CI 使用随镜像分发的配置，在撤销目录权限后核对入选的 256 张表、512 个索引及 128 个序列，并检查受限序列的值。主库报告 `pg_up 0` 时，同一轮 `/metrics` 必须返回子库刚刚更新的序列值。
- 以监控角色执行优化前后的 SQL，在未达到采样上限的测试库中逐列比对，三类采集器适用于各版本的已发布指标值全部一致。覆盖 PostgreSQL 9.1–9.6 的 legacy 配置、10–19 每个大版本的主配置，以及 PostgreSQL 18.7 物理备库。

## 相关设计记录 {#related}

- [PgBouncer 为什么导致 pgx 迁移回退](/zh/design/driver-compatibility/)
- [用 Go lib/pq 批量执行采集查询](/zh/design/libpq-batching/)
- [SQL 采集的总时限与客户端取消](/zh/design/scrape-lifetime/)
- [目标身份与一致的健康检查响应](/zh/design/target-state-contracts/)
