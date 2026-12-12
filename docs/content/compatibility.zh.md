---
title: "兼容性"
linkTitle: "兼容性"
description: "支持的 PostgreSQL 与 PgBouncer 版本、发布产物、体系结构与部署约束"
weight: 40
icon: fa-solid fa-layer-group
categories: [参考]
---

按运行主机选择安装包，按数据库版本选择采集配置，再安装所需的视图或扩展。本页说明 v{{< param version >}} 随附的默认配置，以及单独维护的 legacy 配置的兼容范围。

## 数据库目标 {#database-targets}

| 目标 | 状态 | 配置 |
|:---|:---|:---|
| PostgreSQL 10-18 | 默认支持 | `pg_exporter.yml` / `config/` |
| PostgreSQL 19 | 已包含版本专用分支 | 默认配置；在实际服务器构建上检查查询结果 |
| PostgreSQL 9.1–9.6 | 旧版采集器 | 对应源码版本的 `legacy/pg_exporter.yml`。[安装说明](/zh/install/#compatibility) |
| PostgreSQL 9.0 及更早版本 | 不支持 | — |
| PgBouncer 1.8+ | 按版本选择采集器 | `0910`-`0940` 采集器文件；连接管理数据库 |
{.full-width .wide .expand}

PostgreSQL 19 使用新的恢复、锁统计、autovacuum 评分、WAL 与订阅采集分支。WAL 接收器与复制槽复用早期版本的分支。首次抓取后，可通过 `/stat` 检查查询在实际服务器上是否报错。

内置 PgBouncer 采集器要求 1.8 或更高版本。1.8 调整了查询所用的 `SHOW STATS` 字段。最新配置分支未设版本上限；升级 PgBouncer 后，结合[上游变更日志](https://www.pgbouncer.org/changelog.html)检查采集结果。

## 发布验证 {#release-validation}

v1.6.0 发布基线已以非超级用户通过 PostgreSQL 9.2–9.6（legacy 配置）、10–18 与 19 RC1（默认配置）的主库采集，以及 PgBouncer 1.26.1 实测。PG10–13 使用文档要求的订阅 OID 授权；另验证了物理备库晋升、断连恢复、并发采集／健康检查／重载、HTTPS 认证、软件包安装及从 1.5.0 升级。PG19 证据对应 RC1。后续使用 `282e19d` 的 legacy 配置（已包含在 v1.6.1 源码标签中）补充验证了 PostgreSQL 9.1–9.6 中有 TOAST 和无 TOAST 的表，获取方式见[安装说明](/zh/install/#compatibility)。

v1.6.1 维护版本通过了完整 race 测试与 Go 1.21 HTTP mux 测试、模块与生成配置一致性门禁、六平台交叉编译、RPM／DEB 软件包安装与校验和验证（Debian 12 与 Rocky Linux 9）、公开多架构 Docker 镜像的 CA／TLS／文件内容与流复制主库抓取验证，以及非超级用户 `monitor` 在 PostgreSQL 9.1–9.6（`legacy/pg_exporter.yml`）、PostgreSQL 10–18 与 19 RC1 主库（默认 `pg_exporter.yml`）、PostgreSQL 18 与 19 RC1 物理流复制备库及 PgBouncer 1.26.1 上的实机矩阵验收（全部零查询报错）。Windows、Linux ppc64le 与 Intel macOS 制品仅做构建与校验和检查，没有实际运行验收。CI 检查与发布时的实机验收分别列在 [v1.6.1 发布注记](/zh/release/v1.6.1/#verification-scope)中。

v1.7.0 正式版本通过了完整 race 测试与 Go 1.21 HTTP mux 测试、`golangci-lint`、AST 架构守卫、六平台交叉编译、RPM／DEB 软件包安装与校验和检查、公开多架构 Docker 镜像的 CA／TLS／文件内容验证、撤销 `pg_index`／`pg_sequence`／`pg_extension` 目录权限的 Docker CI 抓取测试，以及非超级用户 `monitor` 在 PostgreSQL 9.1–9.6（`legacy/pg_exporter.yml`）、PostgreSQL 10–19.0 主库、PostgreSQL 18 与 19 流复制备库及 PgBouncer 1.8 至 1.26.1 上的实机验收。CI 与实机验收范围详见 [v1.7.0 发布注记](/zh/release/v1.7.0/#verification-scope)。

## 指标、仪表盘与告警兼容性 {#metric-compatibility}

升级 Exporter 和升级 PostgreSQL 大版本，可能改变指标契约的不同部分。以下对照以 [`v1.4.1`](https://github.com/pgsty/pg_exporter/tree/v1.4.1/config)、[`v1.5.0`](https://github.com/pgsty/pg_exporter/tree/v1.5.0/config)、[`v1.6.0`](https://github.com/pgsty/pg_exporter/tree/v1.6.0/config)、[`v1.6.1`](https://github.com/pgsty/pg_exporter/tree/v1.6.1/config)、[`v1.7.0`](https://github.com/pgsty/pg_exporter/tree/v1.7.0/config)、[`v1.7.2`](https://github.com/pgsty/pg_exporter/tree/v1.7.2/config) 与 [`v1.8.0`](https://github.com/pgsty/pg_exporter/tree/v1.8.0/config) 标签中的内置 SQL 采集器为准，包含各列的 `rename` 映射；列出的是实际导出的指标名，不只是 PostgreSQL 视图列名或 YAML 文件名。自定义采集器与业务告警规则仍需单独检查。

### Exporter v1.7.2 → v1.8.0 {#exporter-180-metrics}

升级程序和更新采集器配置可以分步进行。新旧程序都能读取两版 YAML。使用软件包、本地模板或挂载文件时，请确认服务实际加载了新版 SQL。

| 变化 | 升级时检查 |
|---|---|
| `pg_lag` 无法确认流复制时返回 `NaN` | 对预期持续流复制的备库，另行检查 [WAL 接收器状态和样本缺失](#missing-metric-alerts)。普通阈值无法匹配 `NaN`。 |
| `pg_meta_info` 的 `primary_conninfo` 固定为 `N/A` | 更新使用旧标签值的筛选条件。历史时序仍保留原值。 |
| `pg_seq_last_value` 改为 Gauge | 检查使用 `rate()` 或 `increase()` 的面板。直接读取序列位置，计算净变化时可用 `delta()`。 |
| `pg_wait_count` 排除执行采集 SQL 的连接 | 组内没有其他连接时，该组不再产生样本。 |

程序升级后，过期的主备角色快照会返回 `503 unknown`。默认有效期为 2.1 秒。检查负载均衡器对 [HTTP 健康状态](/zh/api/#get-up) 的处理。[v1.8.0 升级说明](/zh/release/v1.8.0/#upgrade)

### Exporter v1.7.1 → v1.7.2 {#go-1275}

v1.7.2 的程序使用 Go 1.27.5 构建。默认和 PostgreSQL 9.x 采集器配置均与 v1.7.1 逐字节一致，现有启动参数、指标名、标签和抓取设置均可沿用。[v1.7.2 发布说明](/zh/release/v1.7.2/)

### Exporter v1.7.0 → v1.7.1 {#shared-scrapes}

v1.7.1 发布标签指向 `4a5d241`。发布前以 `2681679` 构建的程序使用普通监控角色在 PostgreSQL 9.1–9.6 和 10–19 共 16 个版本上通过主库、流复制备库及自动发现检查。指标名、标签键与指标类型沿用 v1.7.0。

采集期间到达的指标请求共享一轮采集。每个 exporter 最多接纳 32 个 HTTP 请求，包含仍在写回的请求。`promhttp_metric_handler_requests_total` 按状态码统计 HTTP 响应，`pg_exporter_scrape_total_count` 统计实际采集轮次。v1.6.0 至 v1.7.0 的已发布软件包均有两个请求名额。[采集生命周期](/zh/design/scrape-lifetime/#shared-scrapes)

结果 TTL 超过 10 秒的采集器刷新失败后，下轮即可重试，连续失败则逐步退回配置的 TTL。短 TTL、显式禁用结果缓存、无界查询被取消后沿用完整 TTL 的行为均与原版兼容。查询错误计数包括命中错误缓存的采集轮次。两套随包配置都将 PgBouncer 的 fatal 查询 `SHOW LISTS` 的 TTL 调为 1 秒，使用自管 YAML 的部署可同步这项设置。[缓存控制](/zh/config/#cache-control-ttl)

同名换库后，首次成功预检即使该库的旧采集状态失效。按列限制目录权限的部署，需允许监控角色在各目标库读取 `pg_catalog.pg_database` 的 `oid` 和 `datname`。[同名数据库替换](/zh/design/target-state-contracts/#database-replacement) · [监控角色权限](/zh/security/#use-a-dedicated-database-role)

PostgreSQL 9.x 备库请使用 v1.7.1 的 legacy YAML。9.1 备库的 `pg_db_age` 和 `pg_table_age` 输出 `NaN`，保留其余样本。普通监控角色在 9.1–9.3 备库读取的回放暂停状态为 `NaN`。在 9.6 备库上，`pg_recovery` 从 `*_location` 列读取恢复位点。

### Exporter v1.6.1 → v1.7.0 {#exporter-170-metrics}

既有 PostgreSQL 指标名、标签键、类型、直方图分桶、命令行参数与 HTTP 路由均无删除或改名。v1.7.0 默认配置包含 **58 个 YAML 文件、97 个分支、59 个命名空间和 462 个去重指标定义**（legacy 配置为 **39 个文件、61 个分支、38 个命名空间、299 个指标定义**）：

| 接口／指标 | 变化 | 升级处理 |
|:---|:---|:---|
| `pgbouncer_stat_total_client_login_count`、`pgbouncer_stat_avg_client_login_count` | `pgbouncer_stat_126`（`min_version: 12600`）新增按 `datname` 标记的 Counter 与 Gauge；`pgbouncer_stat_124` 补上 `max_version: 12600` | 更新 YAML；自定义 PgBouncer 配置需同时合入 `126` 分支与 `124` 的版本上限 |
| PgBouncer 1.8 `SHOW VERSION` | 识别两段式版本号（`1.8` → `10800`），修复 `/metrics` 返回 HTTP 500 | 升级二进制 |
| `pg_table_*`、`pg_index_*`、`pg_seq_*` | 改经 PostgreSQL 标准统计视图读取，无需直接访问 `pg_index` 或 `pg_sequence`；Top-256／512／128 截点按升序 OID 消歧；无权限序列的 `pg_seq_last_value` 输出 `NaN` 并保留块读写计数 | 更新 YAML；并列边界对象将按 OID 稳定选取，需要读取 `last_value` 时为监控角色授予序列 `USAGE` 或 `SELECT` |
| PostgreSQL 连接与预检 | 建连启动即发送 `lib/pq` 解析出的 `application_name`（默认 `pg_exporter`）；`postgresPrecheck` 合并为 1 次往返（子库跳过 `pg_database`）；连接池寿命在 `10m`–`12m` 间按 DSN 错峰 | 升级二进制；需自定义会话名时在 URL 设置 `application_name` 或配置 `PGAPPNAME` |
| 自动发现多库调度 | 最多 4 个外围子库并发采集（每库 `MaxConn = 1`）；主库单库局部错误保留已发现子库继续采集，仅全主机拨号失败或 `57P03` 时跳过子库 | 每个 PostgreSQL exporter 的连接预算为 `3 + N`，N 是已访问且仍监控的子库数。同一实例上共用监控角色的进程按总数叠加 |
| `/metrics`、`--web.config.file` 与配置目录 | 可选请求 `Accept: text/plain; version=1.0.0`（默认 `0.0.4`）；`rate_limit` 下次请求即生效；支持 `.yml`/`.yaml` 目录符号链接并跳过环路；同优先级分支按分支名排序 | 按需使用；嵌入内部包 `pg_exporter/exporter` 的 Go 代码需适配终态 `Close()` 与实例级 `Reload()` |
{.full-width .wide .expand}

### Exporter v1.6.0 → v1.6.1 {#exporter-161-metrics}

内置 SQL 指标名、标签键、类型、分桶、HTTP 路由与命令行参数均未改变。默认配置仍包含 58 个 YAML 文件、96 个分支、59 个命名空间和 460 个去重指标定义。v1.6.1 包含以下 SQL 取值与运行时边界修复：

| 接口／指标 | 变化 | 升级处理 |
|:---|:---|:---|
| `pg_table_age`、扫描汇总与行数估计 | 全部四个分支对 `relfrozenxid = 0` 输出零；空值不再吞掉有效的扫描／元组汇总，空行数估计默认为零 | 更新 YAML；检查分区父表冻结年龄告警及无索引表修正后的数值 |
| `pg_table_size_*` | 除系统目录外，排除 `pg_temp*` 与 `pg_toast*` 模式 | 更新 YAML，避免访问其他会话的临时表 |
| `pg_activity_max_*_duration` | 将状态、事务和会话的负耗时截断为零 | 更新 YAML |
| `pg_tsdb_hypertable_*` | 正确引用模式名与超表名 | 启用该可选采集器时更新 YAML |
| 重复标量行 | 重复标签使所属采集器失败；非致命失败不影响其他采集器继续执行。只有直方图指标的查询仍聚合同标签多行 | 标量查询须保证每组标签一行；不同采集器间的冲突仍需另行修正 |
| 数值选项与内置指标 | `scale`／`default` 必须有限；非法命名空间在启动时报错；构建信息字段不能被覆盖 | 检查自定义 YAML 与固定标签，升级二进制 |
| 子库连接池 | 移除或替换目标时安全关闭旧池；重载复用池并清空采集计划 | 升级二进制；重载不是连接池重置操作 |
| systemd 重载 | 软件包单元增加 `ExecReload` | 用 `daemon-reload` 更新单元；更换二进制需 restart，只改 YAML 可 reload |
{.full-width .wide .expand}

### Exporter v1.5.0 → v1.6.0 {#exporter-160-metrics}

在相同 PostgreSQL 版本上，内置 SQL 指标名、标签键、类型与单位不变，仍有 460 个去重指标定义。以下行为与标签取值发生变化：

| 接口／指标 | 变化 | 升级处理 |
|:---|:---|:---|
| `pg_vacuuming_*`、`pg_indexing_*`、`pg_clustering_*` | 其他数据库的用户关系在 `relname` 中使用数字 OID；当前库与系统目录仍解析名称 | 更新 YAML；面板保留 `datname`、`pid`，接受新的标签取值 |
| `/up` 与角色路由 | 初始化后只由健康探测更新 HTTP 状态 | 数据库可达时可能返回 200，而 fatal 采集器让 `pg_up` 为 0；按告警目的选择信号 |
| 抓取错误计数 | 中断轮次不计作目标错误 | 单个查询失败查看查询级计数与日志，详见 [API](/zh/api/) |
| `/metrics` 并发 | 最多接纳两个请求，等待可取消，超额或采集预算耗尽返回 503 | 控制并发抓取者数量并检查时间预算 |
| PgBouncer 连接池 | 最大连接数由一个增为两个 | 为串行采集与后台探测各留一个连接 |
{.full-width .wide .expand}

从更早版本升级时，上文 v1.6.0 以及下文 v1.5.0 和 PostgreSQL 大版本迁移规则仍然适用。v1.7.0 不包含 `snort` 的实验组件。

### Exporter v1.4.1 → v1.5.0 {#exporter-150-metrics}

保持 PostgreSQL 版本不变时，**内置 SQL 指标没有新增、删除或改名**，指标类型和单位也不变。不过，以下变化仍需检查仪表盘与告警：

| 指标 | v1.5.0 配置的变化 | 迁移操作 |
|:---|:---|:---|
| `pg_sub_*` | 每条样本增加订阅归属数据库的 `datname` 标签；`pg_sub_id` 仍为 Gauge。 | 连接与按订阅聚合时，保留 `datname`、`subname` 及目标身份。仅按 `subname` 连接可能因跨库同名订阅产生歧义。新标签集会产生新时序，也可能重置告警的 pending 计时。 |
| `pg_recv_state` | 保留 `streaming=0`、`stopping=4`、`connecting=5`（PG19+）及未知／NULL `=-1`；新增 `starting=6`、`waiting=7`、`restarting=8`、`stopped=9`。这四种状态此前落入 `-1`。 | 更新 Grafana 值映射，以及只识别 `-1` 或旧 0–5 范围的规则。编码 1–3 保留；旧说明中的 `startup`、`catchup`、`backup` 是误用于接收器的发送端状态。没有接收器行时仍不输出样本。 |
| `pg_subrel_count`、`pg_pubrel_count` | HELP 文本澄清已有的表／序列统计口径；本版未改变它们的 SQL、标签或数值。 | 不要将两者当作同一对象集合来比较；PG19 的行为见下表。 |
{.full-width .wide .expand}

这些修正需要同时部署新版 YAML 和二进制。PG10–13 的订阅采集器还需要[订阅 OID 授权](/zh/collectors/#subscription-identity-and-receiver-states)，否则查询失败，指标会缺失。兼容性决策详见[复制采集器设计记录](/zh/design/replication-collector-contracts/)。

### 使用 v1.5.0 配置，PostgreSQL 18 → 19 {#postgresql-19-metrics}

**从 PG18 分支切换到 PG19 分支，不会删除或改名 PG18 分支已有的指标。** PostgreSQL 19 采集器支持最早随 [Exporter v1.3.0](/zh/release/v1.3.0/) 发布，以下行为由 v1.5.0 继承，与上面的标签和接收器修正属于不同变化。PostgreSQL 验收证据对应 19 RC1。

| 指标或指标族 | PG19 行为 | 对仪表盘／告警的影响 |
|:---|:---|:---|
| `pg_sub_sync_error_count` | 保留旧名，值为 `sync_table_error_count + sync_seq_error_count`；PG15–18 只统计表的初始同步错误。 | 原有“所有同步错误”告警仍有指标可查，但现在也包含序列同步错误。需要复核阈值：名称未变，统计范围扩大。 |
| `pg_sub_sync_table_error_count`、`pg_sub_sync_seq_error_count` | 新增两个 Counter，分别统计表和序列同步错误。 | PG19 上只关注表同步错误时，使用表计数器。不要再将这两个指标加到 `pg_sub_sync_error_count` 上，否则重复计数。 |
| `pg_sub_confl_*`、`pg_sub_reset_time`、`pg_sub_has_worker` | 新增八个冲突 Counter、统计重置时间戳 Gauge 和 apply leader worker 存在标记 Gauge。PG19 查询以订阅统计为起点，即使没有 apply worker 也保留订阅行。 | PG19 上对预期运行的订阅可检查 `pg_sub_has_worker == 0`；仍有 `pg_sub_id` 不代表 worker 正常运行。须排除主动禁用的订阅。 |
| `pg_subrel_count` | 同时统计表和序列，按 `datname`、`subname`、`state` 分组。序列状态为 `i`／`r`，表状态为 `i`／`d`／`f`／`s`／`r`。 | 原来标作“表数量”的面板可能混入序列，且没有关系类型标签可用于拆分。`pg_pubrel_count` 仍只统计表；空发布或仅含序列的发布没有时序。 |
| `pg_wal_fpi_bytes` | 新增全页镜像 WAL 字节数 Counter。 | 属于新增指标。`pg_wal_bytes` 和 `pg_wal_fpi` 的名称与含义保持不变，新指标不替代它们。 |
| `pg_lock_stat_waits`、`pg_lock_stat_wait_time`、`pg_lock_stat_fastpath_exceeded` | 新增按 `locktype` 分组的 Counter；等待时间导出为秒。等待统计只计入超过 `deadlock_timeout` 的等待。 | 补充当前锁分布指标 `pg_lock_count`，不替代它，也不统计所有短暂锁等待。 |
| `pg_recovery_state_*` | 新增九个恢复状态指标，只在备库选择该采集器。 | 补充原有 `pg_recovery_*`；主库没有这些指标属于正常情况。使用 `rate()` 前须确认具体指标类型。 |
| `pg_vacuum_score_*` | 新增十一个 Gauge，按数据库汇总 autovacuum 评分和候选数量，只在主库选择该采集器。 | 属于新增指标；备库或旧版本缺失属于正常情况。这些是当前评分／数量，不是累计事件 Counter。 |
{.full-width .wide .expand}

精确定义见发布标签中的[订阅](https://github.com/pgsty/pg_exporter/blob/v1.5.0/config/0260-pg_sub.yml)、[订阅关系](https://github.com/pgsty/pg_exporter/blob/v1.5.0/config/0650-pg_subrel.yml)、[WAL](https://github.com/pgsty/pg_exporter/blob/v1.5.0/config/0400-pg_wal.yml)、[锁](https://github.com/pgsty/pg_exporter/blob/v1.5.0/config/0470-pg_lock_stat.yml)、[恢复](https://github.com/pgsty/pg_exporter/blob/v1.5.0/config/0370-pg_recovery_state.yml)与[自动清理](https://github.com/pgsty/pg_exporter/blob/v1.5.0/config/0660-pg_vacuum_score.yml)采集器。

对于使用 v1.5.0 配置的 PG15–19 混合环境，以下表达式保持 **只统计表同步错误** 的速率口径。PG19 指标存在时优先使用左侧；两侧标签和目标选择条件须一致：

```promql
rate(pg_sub_sync_table_error_count[5m])
or
rate(pg_sub_sync_error_count[5m])
```

### 从 PG17 或更早版本升级 {#older-postgresql-metrics}

直接升到 PG19 还会跨越较早 PostgreSQL 版本的指标变化。下列旧名在 v1.5.0 配置采集 PG19 时已不存在，但它们的消失 **并非 Exporter v1.5.0 或 PostgreSQL 19 新引入**。

| 旧指标 | 首次不再输出的 PG 版本 | 替代指标或处理方式 |
|:---|:---|:---|
| `pg_bgwriter_checkpoints_timed` | PG17 | `pg_checkpointer_timed` |
| `pg_bgwriter_checkpoints_req` | PG17 | `pg_checkpointer_req` |
| `pg_bgwriter_checkpoint_write_time` | PG17 | `pg_checkpointer_write_time`（秒） |
| `pg_bgwriter_checkpoint_sync_time` | PG17 | `pg_checkpointer_sync_time`（秒） |
| `pg_bgwriter_buffers_checkpoint` | PG17 | `pg_checkpointer_buffers_written` |
| `pg_bgwriter_buffers_backend`、`pg_bgwriter_buffers_backend_fsync` | PG17 | 按所需后端 `type`、`object`、`context` 检查 `pg_io_writes`／`pg_io_fsyncs`。它们不是直接改名：I/O 操作数与缓冲区数量的范围、单位未必相同。 |
| `pg_wal_write` | PG18 | `pg_io_writes{object="wal"}` |
| `pg_wal_sync` | PG18 | `pg_io_fsyncs{object="wal"}` |
| `pg_wal_write_time` | PG18 | `pg_io_write_time{object="wal"}`（秒） |
| `pg_wal_sync_time` | PG18 | `pg_io_fsync_time{object="wal"}`（秒） |
{.full-width .wide .expand}

v1.5.0 配置在 PG10–16 上也通过旧 SQL 列的别名提供上述 `pg_checkpointer_*` 指标，混合版本仪表盘可优先使用这些名称。PG18+ 还提供表示已完成检查点的 `pg_checkpointer_done`；`timed`、`req` 统计计划／请求量，不应当作已完成总量。PG17+ 的检查点统计按各指标定义包含 restartpoint 活动。

WAL I/O 转到带有 `type`、`object`、`context` 维度的视图，不能只替换名字。例如，PG18+ 按目标汇总的 WAL 写操作速率为：

```promql
sum by (job, instance) (rate(pg_io_writes{object="wal"}[5m]))
```

按实际环境保留额外的集群／目标标签，核对后端范围与计时开关后再比较历史值。PG18+ 还新增 `pg_io_read_bytes`、`pg_io_write_bytes`、`pg_io_extend_bytes`；计算字节吞吐量时应使用这些指标，不再假定每次操作对应固定字节数。参见发布标签中的 [I/O](https://github.com/pgsty/pg_exporter/blob/v1.5.0/config/0300-pg_io.yml)、[后台写进程](https://github.com/pgsty/pg_exporter/blob/v1.5.0/config/0330-pg_bgwriter.yml)、[检查点进程](https://github.com/pgsty/pg_exporter/blob/v1.5.0/config/0331-pg_checkpointer.yml)定义与 [PostgreSQL 18 迁移说明](https://www.postgresql.org/docs/18/release-18.html)。

### 避免指标缺失让告警静默 {#missing-metric-alerts}

Prometheus 告警表达式返回空向量时，不会产生告警实例。HTTP 200、Prometheus `up == 1` 或 `pg_up == 1`，都不能证明每个采集器和告警表达式仍然正常。参见 [Prometheus 告警求值规则](https://prometheus.io/docs/prometheus/latest/configuration/alerting_rules/)。

1. 合并并部署配套 YAML，保留本地定制。对每种版本与角色选择代表性目标，抓取 `/metrics`，检查 `/explain`、`/stat`、`pg_exporter_query_scrape_error_count` 和日志中的查询错误。
2. 执行实际仪表盘、记录规则和告警表达式，检查名称、标签连接、单位、状态映射与返回时序，并等待 `rate()` 窗口积累足够样本。空结果不等于健康的零值。
3. 分别用正常数据和缺失时序测试告警规则（`promtool check rules` 检查语法，`promtool test rules` 可检查行为）。Exporter 测试通过不等于下游仪表盘已经验证。
4. 按目标检查预期存在的关键指标，同时限定服务器版本、角色与已配置对象。不要用无条件 `or vector(0)` 掩盖输入缺失。

例如，假设 `job="pg19"` 只包含预期启用内置 WAL 采集器的 PG19 目标，以下规则可逐个发现数据库健康但缺少 `pg_wal_bytes` 的目标：

```yaml
groups:
  - name: pg-exporter-compatibility
    rules:
      - alert: PgWalMetricMissing
        expr: (pg_up{job="pg19"} == 1) unless on (job, instance) pg_wal_bytes{job="pg19"}
        for: 5m
        labels:
          severity: warning
        annotations:
          summary: "Expected WAL metric is missing from a healthy PostgreSQL target"
```

按实际目标身份调整选择器与匹配标签，并分别监控 `up` 和 `pg_up` 故障。已知的单个目标也可使用 [`absent_over_time()`](https://prometheus.io/docs/prometheus/latest/querying/functions/#absent_over_time)。仅对整个集群执行 `absent(metric)`，无法发现其他目标仍有数据时的单目标缺失。同理，`pg_recv_state != 0` 无法发现已经消失的接收器行；预期持续流复制的备库还需要单独检查接收器是否存在。

例如，若 `job="pg-stream"` 中的备库都应持续流复制且监控账号能看到接收器状态，可按目标检查。下式同时覆盖状态异常和样本消失。应给接收器缓存刷新与短时重连留出时间，并排除仅从归档恢复的目标。

```promql
((pg_up{job="pg-stream"} == 1) and on (job, instance)
 (pg_in_recovery{job="pg-stream"} == 1))
unless on (job, instance) (pg_recv_state{job="pg-stream"} == 0)
```

## v{{< download-version >}} 发布产物 {#release-artifacts}

| 产物 | 操作系统 | 体系结构 |
|:---|:---|:---|
| Tarball | Linux | amd64、arm64、ppc64le |
| Tarball | macOS | amd64、arm64 |
| Tarball | Windows | amd64 |
| RPM | RHEL 兼容 Linux | x86_64、aarch64、ppc64le |
| DEB | Debian/Ubuntu 兼容 Linux | amd64、arm64、ppc64el（制品文件名使用 `ppc64le`） |
| Docker 镜像 | Linux 容器 | amd64、arm64 |
{.full-width .wide .expand}

发布压缩包包含二进制、合并后的默认配置、许可证、环境文件和 systemd 单元。压缩包和 RPM／DEB 随附 PostgreSQL 10 及以上版本的默认配置。使用 PostgreSQL 9.1–9.6 时，需从对应版本的源码中单独取得 legacy YAML。软件包提供的 systemd 服务适用于 Linux。[安装说明](/zh/install/#compatibility)

> [!NOTE] v1.4.1 起的 RPM 包名
> GitHub RPM 使用包名和文件名前缀 `pg-exporter`，并为旧包名 `pg_exporter` 声明 `Provides` 和 `Obsoletes`。可执行文件仍为 `pg_exporter`，配置路径为 `/etc/pg_exporter.yml`。`pigsty-infra` 的打包差异见[软件包对照](/zh/install/#file-layout)。

## 容器约束 {#container-constraints}

镜像基于 `scratch`，包含系统 CA 证书包与许可证，但没有 shell。公共受信任证书可使用内置根证书；使用私有 CA 且启用 `sslmode=verify-ca` 或 `verify-full` 时，仍需挂载私有 CA 并设置 `sslrootcert`。

## 采集器级前置条件 {#collector-level-requirements}

采集器还会按目标数据库的实际条件选择：

- `primary` / `replica` 标签按恢复角色限制执行。
- `dbname:`、`extension:`、`schema:` 与 `username:` 标签要求对应事实匹配。
- 谓词查询可以执行额外的运行时检查。
- 默认关闭的采集器（`skip: true`）必须显式启用。
- 表/索引膨胀等辅助视图采集器需要相应视图与权限。

先抓取一次 `/metrics`，再通过 [`/explain`](/zh/api/#get-explain) 查看当前采集计划，通过 `/stat` 检查查询结果。每个文件的前置条件参见[内置采集器](/zh/collectors/)。

### 大版本升级后的 pg_stat_statements {#pg-stat-statements}

`pg_query` 只在导出器的主连接数据库执行一次。`extension:pg_stat_statements` 只检查该库是否已安装扩展。服务器版本决定 SQL 分支，库内扩展定义决定函数能返回哪些列。只在自动发现的子库安装扩展不会启用此采集器。

| PostgreSQL | 采集器 | 对应上游接口 | 关键字段 |
|---|---|---|---|
| 9.1–9.3 | legacy `pg_query_91` | 1.0–1.1，读取视图 | `md5(query)`、`total_time` |
| 9.4–9.6、10–12 | legacy `pg_query_94`、默认 `pg_query_10` | 1.2–1.7，调用 `pg_stat_statements(false)` | `queryid`、`total_time`、`blk_*_time` |
| 13–16 | `pg_query_13` | 1.8–1.10，同一函数 | `total_exec_time`、`wal_bytes`、`blk_*_time` |
| 17–19 | `pg_query_17` | 已验证 1.11–1.13，同一函数 | `total_exec_time`、`wal_bytes`、`shared_blk_*_time` |
{.wide .expand}

各行概括该组服务器自带的接口，不表示每个版本都能安装区间内的全部扩展版本。PG18 的 1.11 可以正常工作，即使默认版本为 1.12。PG18 的 1.10 则缺少共享块计时列。以[实际函数检查](/zh/troubleshooting/#pg-query)为准，避免仅凭版本字符串不一致就判为故障。上游升级脚本给出了[布尔参数与 queryid](https://github.com/postgres/postgres/blob/REL_18_STABLE/contrib/pg_stat_statements/pg_stat_statements--1.1--1.2.sql)、[执行时间与 WAL](https://github.com/postgres/postgres/blob/REL_18_STABLE/contrib/pg_stat_statements/pg_stat_statements--1.7--1.8.sql)和[共享块计时](https://github.com/postgres/postgres/blob/REL_18_STABLE/contrib/pg_stat_statements/pg_stat_statements--1.10--1.11.sql)的变更。
