---
title: "采集器配置"
linkTitle: "配置参考"
description: "声明式 YAML 采集器格式与执行模型的完整参考"
weight: 90
icon: fa-solid fa-code
categories: [参考]
---

YAML **采集器** 定义 SQL 查询、输出指标和执行条件。本页适用于 **v{{< param version >}}**。进程参数和环境变量见[命令参考](/zh/cmd/)。

配置可以是单个 YAML 文件或一个目录。默认 `pg_exporter.yml` 由 [`config/`](https://github.com/pgsty/pg_exporter/tree/v{{< download-version >}}/config) 目录下的 57 个采集器文件和 1 个配置参考文件合并而成。

## 配置加载 {#configuration-loading}

PG Exporter 按以下顺序搜索配置：

1. 命令行参数：`--config=/path/to/config`
2. 环境变量：`PG_EXPORTER_CONFIG=/path/to/config`
3. 当前目录：`./pg_exporter.yml`
4. 系统配置文件：`/etc/pg_exporter.yml`
5. 系统配置目录：`/etc/pg_exporter/`

目录模式说明：

- 仅加载该目录下的 `.yml` / `.yaml` 条目，忽略普通子目录。自 v1.7.0 起，支持跟随指向采集器目录的 `.yml` / `.yaml` 符号链接，并在检测到指回祖先目录的符号链接环路时记录警告并跳过
- 按文件名字典序加载。后面的文件若使用相同的顶层键，会替换该采集器分支的完整定义
- 没有 YAML 文件的目录会成功加载零个采集器。目录中有 YAML 文件时，至少要有一个文件提供有效采集器，其余无效文件会被跳过并记录警告。重载时也采用此规则
- 选中的文件或目录就是完整配置，不会叠加其他标准路径。显式指定的路径加载失败时不会回退

同一文件中的所有分支应写在一个 YAML 文档里。用 `---` 分隔多个文档时，PG Exporter 仅读取第一个。同一映射中出现重复键会使该文件无效。加载器会忽略未知字段，因此可选字段拼错也可能通过 `--dry-run`。

## 简单的 Gauge 采集器 {#simple-gauge-collector}

将下面的 PostgreSQL 10+ 采集器保存为 `connections.yml`。它统计整个实例的客户端连接数，并排除执行查询的连接。`pg_stat_activity` 已覆盖所有数据库，因此加上 `tags: [cluster]`，只在主连接上执行。连接地址 `PG_EXPORTER_URL` 的设置见[快速上手](/zh/start/#run-and-verify)。

```yaml
pg_connections:
  desc: "实例客户端连接数"
  query: |
    SELECT
      count(*) as total,
      count(*) FILTER (WHERE state = 'active') as active,
      count(*) FILTER (WHERE state = 'idle') as idle,
      count(*) FILTER (WHERE state = 'idle in transaction') as idle_in_transaction
    FROM pg_stat_activity
    WHERE backend_type = 'client backend' AND pid <> pg_backend_pid()
  min_version: 100000
  tags: [cluster]
  ttl: 1
  metrics:
    - total: {usage: GAUGE, description: "客户端连接总数"}
    - active: {usage: GAUGE, description: "活跃连接数"}
    - idle: {usage: GAUGE, description: "空闲连接数"}
    - idle_in_transaction: {usage: GAUGE, description: "事务中空闲连接数"}
```

先校验配置，再以前台进程运行：

```bash
pg_exporter --dry-run --config=./connections.yml
pg_exporter --config=./connections.yml
```

在另一个终端检查输出：

```bash
curl -fsS http://127.0.0.1:9630/metrics | grep '^pg_connections_'
```

例如，其余客户端中有 1 个活跃连接、4 个空闲连接，还有 1 个处于 `idle in transaction (aborted)` 状态，总数为 6。

```text
pg_connections_active 1
pg_connections_idle 4
pg_connections_idle_in_transaction 0
pg_connections_total 6
```

此文件只包含示例采集器。要在默认指标上增加自己的指标，见[自定义采集器](#custom-collectors)。

## 采集器结构 {#collector-structure}

每个顶层键标识一个采集器分支。下面展示可用字段，使用时将 SQL 和列名替换为实际查询：

```yaml
collector_branch_name:           # 此采集器的唯一标识符
  name: metric_namespace         # 指标前缀（默认为分支名称）
  desc: "采集器描述"             # 人类可读的描述
  query: |                       # 要执行的 SQL 查询
    SELECT column1, column2
    FROM table

  # 执行控制
  priority: 100                  # 致命/非致命分组内，数值越小越先执行
  ttl: 10                        # 缓存生存时间（秒）
  timeout: 0.1                   # 查询超时（秒）
  fatal: false                   # 为 true 时，错误会停止该数据库的后续采集
  skip: false                    # 如果为 true，禁用此采集器

  # 版本兼容性
  min_version: 100000            # 最小 PostgreSQL 版本（包含）
  max_version: 999999            # 最大 PostgreSQL 版本（不包含）

  # 执行标签
  tags: [cluster, primary]       # 执行条件

  # 谓词查询（可选）
  predicate_queries:
    - name: "check_function"
      ttl: 60                    # 谓词结果的独立缓存时间，单位秒
      predicate_query: |
        SELECT EXISTS (...)

  # 指标定义
  metrics:
    - column_name:
        usage: GAUGE             # GAUGE、COUNTER、HISTOGRAM、LABEL 或 DISCARD
        rename: metric_name      # 可选：重命名指标
        description: "帮助文本"   # 指标描述
        default: 0               # NULL 时的默认值
        scale: 1000              # 值的缩放因子
        # usage 为 HISTOGRAM 时，还需配置 bucket: [1, 10, 100]
```

配置校验约束：

- `query` 和每个 `predicate_query` 都必须包含 SQL；主查询和谓词的 TTL 必须大于或等于零
- 每个 `metrics` 列表项必须且只能定义一个列映射，源列名不能重复
- 每个采集器至少要有一个 `GAUGE` / `COUNTER` / `HISTOGRAM` 列
- `usage` 支持 `GAUGE` / `COUNTER` / `HISTOGRAM` / `LABEL` / `DISCARD`，不区分大小写
- `HISTOGRAM` 列必须定义 `bucket`：有限、严格递增的桶上界列表，`+Inf` 桶自动追加
- 指标名、标签名会在加载阶段进行 Prometheus 规则校验，非法配置会直接报错
- 启动和重载时会检查固定标签与查询标签的冲突。开启内置指标时，`datname` 和 `query` 也是保留名称。任一已配置采集器使用 `HISTOGRAM` 时，固定标签不能叫 `le`
- SQL 结果必须包含所有 `LABEL` 和 `HISTOGRAM` 列，即使返回零行也一样。缺少这些列会拒绝整个采集器结果。缺失的 `GAUGE` 或 `COUNTER` 列会被记录到日志并略过（自 v1.7.0 起，每次查询执行只解析一次结果列，缺失标量列在单次查询中只记录一条警告）
- 返回 `GAUGE` 或 `COUNTER` 列的查询必须保证标签元组唯一；重复时拒绝整个采集器结果，未设置 `fatal: true` 时其他采集器继续工作。只有直方图指标的查询会聚合同标签多行。不同采集器仍须避免输出相同指标和标签组合
- `scale` 与 `default` 必须为有限数，加载时拒绝 NaN 与无穷值
- 如果使用单行内联 `metrics` 写法，`description` 建议始终使用双引号包裹，避免 YAML 歧义

## 核心配置元素 {#core-configuration-elements}

### 采集器分支名称 {#collector-branch-name}

顶层键标识分支，`name` 设置指标前缀：

```yaml
pg_stat_database:  # 必须唯一
  name: pg_db      # 实际的指标命名空间
```

不同服务器版本的分支可以使用相同 `name`，但版本范围和标签应保证同一指标序列只由一个分支生成。规划器会选中所有符合条件的分支，不会按名称自动选出一个。

`priority` 控制执行顺序，数值越小越先执行。致命采集器先于非致命采集器执行。目录模式中，未指定的优先级为 `100 +` 成功加载文件的序号；单文件中则保留为零。有顺序要求时，请设置不同的优先级；自 v1.7.0 起，对优先级相同的采集器在规划、执行、`--dry-run` 与 `/explain` 中统一按分支名排序。

### 查询定义 {#query-definition}

检索指标的 SQL 查询：

```yaml
query: |
  SELECT
    datname,
    numbackends,
    xact_commit,
    xact_rollback,
    blks_read,
    blks_hit
  FROM pg_stat_database
  WHERE datname NOT IN ('template0', 'template1')
```

### 指标类型 {#metric-types}

在 `metrics` 中将 SQL 列映射为数值或标签，用 `DISCARD` 显式标记要忽略的列。SQL 额外返回的列不会生成时序。标量指标名为 `<采集器名称>_<列名>`。列的 `name` 指定要读取的 SQL 源列，`rename` 指定输出的指标后缀或标签名。

| 用途          | 描述                                        | 示例     |
|-------------|-------------------------------------------|--------|
| `GAUGE`     | 可上下波动的瞬时值                                 | 当前连接数  |
| `COUNTER`   | 累计值；源统计重置时可归零                                  | 总事务数   |
| `HISTOGRAM` | 快照直方图，派生 `_bucket` / `_count` / `_sum` 序列 | 事务年龄分布 |
| `LABEL`     | 用作 Prometheus 标签                          | 数据库名称  |
| `DISCARD`   | 忽略此列                                      | 内部值    |

### 直方图列（HISTOGRAM） {#histogram-columns-histogram}

`HISTOGRAM` 从 v1.4.0 起可用，按标签值将观测分组，每个非 NULL 值贡献一次观测。
输出为三组 Gauge 指标：`<采集器>_<列名>_bucket`、`_count` 和 `_sum`。
桶在当前快照内累计计数，并包含 `le="+Inf"`：

```yaml
pg_xact_age:
  name: pg_xact_age
  desc: "开放事务年龄分布直方图"
  query: |
    SELECT datname,
           greatest(0, extract(epoch FROM now() - xact_start)) AS seconds
    FROM pg_stat_activity
    WHERE pid <> pg_backend_pid() AND backend_type = 'client backend'
      AND datname IS NOT NULL AND xact_start IS NOT NULL;
  ttl: 10
  min_version: 100000
  tags: [cluster]
  metrics:
    - datname: {usage: LABEL, description: "数据库名称"}
    - seconds:
        usage: HISTOGRAM
        bucket: [1, 3, 10, 30, 100, 300, 1000, 3000, 10000, 30000, 100000]
        description: "开放事务年龄快照（秒）"
```

使用注意：

- 采集器刷新缓存时重建分布。三组指标的类型均为 `gauge`，值都可以下降。
  对桶直接使用 `histogram_quantile()`，用当前 `_sum / _count` 计算均值。
  不要对这些快照序列使用 `rate()` 或 `increase()`
- SQL `NULL` 默认不计入观测，配置 `default` 后按默认值计入。没有观测的标签组不输出直方图序列。无法转换的值、NaN 或无穷值会使整个采集器结果失败
- `scale` 在分桶前应用于观测值；与标量列一致，时间戳与布尔值不受 `scale` 影响
- 默认配置包中的 [`pg_xact_age`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0450-pg_xact_age.yml) 采集器即为参考实现

上例的 95 分位数可以这样计算：

```promql
histogram_quantile(0.95, pg_xact_age_seconds_bucket)
```

### 缓存控制（TTL） {#cache-control-ttl}

`ttl` 参数控制结果缓存：

```yaml
# 快速查询 - 最小缓存
pg_stat_activity:
  ttl: 1  # 缓存 1 秒

# 昂贵查询 - 较长缓存
pg_table_bloat:
  ttl: 3600  # 缓存 1 小时
```

`ttl` 默认为 0，每次抓取都会刷新。需要减少 SQL 执行次数时，将 TTL 设为大于抓取间隔的值；具体取值取决于能接受多旧的指标。`--disable-cache` 会强制刷新主查询结果。

v1.7.0 及以前要求结果年龄严格超过 TTL 才刷新。从 v1.7.1 起，恰好达到 TTL 时就刷新。即使配置每 10 秒抓取，两次数据库采集开始时间也可能只相隔 9.999 秒，此时 `ttl: 10` 仍会复用上一轮结果。设为 8 或 9 秒可以容纳小幅抖动。若要求每个满足执行条件的轮次都刷新主查询，使用 `ttl: 0`。多个读者共享一轮采集时，也共享这次刷新。

刷新失败就清除旧样本。v1.7.0 及以前会将该错误缓存完整的结果 TTL。从 v1.7.1 起，`ttl > 10` 的采集器首次失败后，下一轮执行到该采集器即可重试。如果再次失败，从执行结束起等待 5 秒，之后每次重试失败都将等待时间翻倍，直到配置的 TTL 封顶。命中缓存不会推迟截止时间。长时间故障解除后，最晚仍可能要等一个完整 TTL，再等一次抓取才能恢复指标。

刷新成功或谓词正常跳过时，重新按完整结果 TTL 缓存。每条谓词仍可设置独立的 TTL。结果 TTL 不超过 10 秒的采集器按原有间隔重试。[失败重试策略](/zh/design/scrape-lifetime/#failure-retry)

v1.7.0 的随包配置为 PgBouncer 的 `SHOW LISTS` 采集器设置了 10 秒 TTL，v1.7.1 改为 1 秒。该采集器设有 `fatal: true`，命中缓存错误的轮次会报告 `pgbouncer_up 0` 并跳过后续 PgBouncer 采集器。TTL 到期后的首次抓取会重试。抓取密集时，正常结果也可能每秒刷新一次。

### 超时控制 {#timeout-control}

从 v1.8.0 起，关闭查询超时时，`--dry-run` 和 `/explain` 会输出 `timeout: -1`。重新加载这份配置后，查询超时仍保持关闭。

防止查询运行时间过长：

```yaml
timeout: 0.1   # 100 ms；未配置或设置为 0 时也使用此值
timeout: 1.0   # 1 秒
timeout: -1    # 关闭该采集器的查询超时
```

超时覆盖所有谓词和主查询的总执行时间。将其设为高于正常查询耗时、低于抓取时间预算的值。连接预检查使用独立的 `--connect-timeout` 参数，单位为毫秒。

缓存 TTL 和超时配置拒绝 NaN、无穷大以及会使 Go `time.Duration` 溢出的正数。缓存 TTL 仍须非负；有限的负超时仍表示关闭查询期限。

### 请求生命周期 {#request-lifetime}

v1.6.0 至 v1.7.0 每个 exporter 最多同时接纳两个指标请求，每个请求各运行一轮采集。请求预算默认为 30 秒，可以通过 `X-Prometheus-Scrape-Timeout-Seconds` 为单个请求设置更短的有限正数时限。

自 **v1.7.1** 起，最多接纳 32 个请求，等待、编码和写回都占名额。采集期间到达的请求共享本轮结果，各自使用自己的期限、指标名过滤、响应格式和压缩方式。采集完成后到达的请求会开始新一轮，即使先前的客户端仍在读取响应。最后一个读者离开或整轮达到 30 秒预算时，中断采集。HTTP 按请求计数，exporter 按实际采集轮次计数。

自 v1.7.0 起，每个库内仍串行执行采集器。主连接库采集结束后，最多 4 个已发现的数据库可各用自己的单连接池并发采集。若主库元数据查询超时，已发现的子库仍可使用本轮请求的剩余预算。

采集轮次中断时，exporter 停止启动后续采集器和数据库，并取消预检和无界查询（负数 timeout）。已经开始且 timeout 为正数的采集器在自身期限内完成谓词与主 SQL，结果照常缓存。连接仍允许响应时，中断的抓取返回 503。驱动与网络阻塞可能拉长实际耗时，建连握手的期限可用 DSN 的 `connect_timeout` 设置。

中断轮次不增加 `pg_exporter_scrape_error_count` 和 `pg_exporter_server_scrape_error_count`，轮次汇总日志为 INFO `interrupted`；查询错误计数与 fatal 查询的 ERROR 日志仍然保留。因此，恰好与轮次中断重叠的真实失败可能不计入这两个轮次计数。轮次正常完成时，连接／预检失败和 fatal 查询失败（包括自身超时）仍按错误计数；非 fatal 失败仍体现在查询级计数中。

负数 timeout 的 fatal 采集器若被抓取取消，会按完整结果 TTL 缓存失败，后续抓取可能持续报告 `pg_up 0`。建议 fatal 采集器使用正数 timeout。

### 版本兼容性 {#version-compatibility}

控制哪些 PostgreSQL 版本可以运行此采集器：

```yaml
min_version: 100000  # PostgreSQL 10.0+
max_version: 140000  # 低于 PostgreSQL 14.0
```

`min_version` 包含边界，`max_version` 不包含边界。未配置或为零时，该端不设限制。`skip` 和 `fatal` 默认为 `false`。

版本号使用 PostgreSQL 内部 `server_version_num` 规则：

- `100000` 表示 10.0
- `130002` 表示 13.2
- `160001` 表示 16.1
- `190000` 表示 19.0
- `90600` 表示 9.6（Legacy 配置场景）

## 执行模型 {#execution-model}

| 判断条件 | 何时求值 | 适用场景 |
|:---|:---|:---|
| [`min_version` / `max_version`](#version-compatibility) | 生成计划时 | 某个视图或列只在部分 PostgreSQL 版本中存在 |
| [`tags`](#tag-system) | 生成计划时 | 目标必须是主库，或必须安装指定扩展 |
| [`predicate_queries`](#predicate-queries) | 刷新采集结果时，可按各谓词的 TTL 复用判断结果 | 条件需要用 SQL 检查，例如当前数据库是否有分区表 |

1. **规划**：首次抓取或计划失效后，检查目标类型、版本、标签和 `skip`，选中所有符合条件的分支。`/explain` 展示主连接上选中的采集器，调试日志记录分支被排除的原因。
2. **采集**：缓存有效时返回缓存结果；到期后执行谓词和主查询，共用一个超时。完整结果转换成功后才输出指标。
3. **处理失败**：普通采集器报错时不输出该组结果，并增加其查询错误计数。致命采集器报错后，停止该数据库的后续采集，并将该数据库本轮抓取记为失败。主连接目标失败时还会将 `pg_up` 设为 0，其他自动发现数据库仍可继续采集。

在 v1.7.0 及以前，schema 或扩展集合的任何成员变化都会使该库的采集计划失效。从 v1.7.1 起，这类变更仅在有已配置的查询分支入选或失去资格时触发重建。无关 schema 或扩展的变化会保留长 TTL 缓存和查询统计。版本、数据库名、用户名、主从角色变化及配置重载成功仍会使计划失效。[采集器选择](/zh/design/target-state-contracts/#metadata-eligibility)

从 v1.7.1 起，导出器还会通过 PostgreSQL 数据库 OID 识别同名替换。直连或自动发现的数据库被替换后，首次成功预检就会在采集前重建该库的采集器，同时清除旧查询结果、谓词缓存、失败退避与查询统计。[同名数据库替换](/zh/design/target-state-contracts/#database-replacement)

## 标签系统 {#tag-system}

标签控制采集器的执行时机和位置：

### 内置标签 {#built-in-tags}

| 标签                    | 描述                   |
|-----------------------|----------------------|
| `cluster`             | 只在主连接执行，不在自动发现数据库的额外连接执行 |
| `primary` / `master` / `leader`  | 仅在主服务器上执行            |
| `standby` / `replica` / `slave` | 仅在从服务器上执行            |
| `pgbouncer`           | 仅用于 PgBouncer 连接     |

`cluster` 不会协调不同 exporter 进程或 PostgreSQL 实例。采集器上的所有标签都必须满足。

### 前缀标签 {#prefixed-tags}

| 前缀 | 示例 | 描述 |
|------|------|------|
| `dbname:` | `dbname:postgres` | 仅在特定数据库上执行 |
| `username:` | `username:monitor` | 仅使用特定用户时执行 |
| `extension:` | `extension:pg_stat_statements` | 仅当扩展已安装时执行 |
| `schema:` | `schema:public` | 仅当模式存在时执行 |
| `not:` | `not:slow` | 排除通过 `--tag` 指定了自定义标签 `slow` 的服务器 |

`not:` 只检查运维人员传入的标签列表。按主备角色筛选时使用 `primary` 或 `replica`，判断某扩展是否缺失可使用谓词查询。

### 自定义标签 {#custom-tags}

向导出器传递自定义标签：

```bash
pg_exporter --tag="production,critical"
```

然后在配置中使用：

```yaml
expensive_metrics:
  tags: [critical]  # 仅在有 'critical' 标签时运行
```

## 谓词查询 {#predicate-queries}

下面的谓词检查当前数据库中是否存在分区表。

```yaml
predicate_queries:
  - name: "检查是否有分区表"
    ttl: 60
    predicate_query: |
      SELECT EXISTS (SELECT 1 FROM pg_class WHERE relkind = 'p')
```

每个谓词必须返回一个布尔类型列。一行 `true` 表示通过；`false`、NULL 或零行表示跳过主查询。多行结果、非布尔列或 SQL 错误会使采集器失败。所有谓词都通过后才执行主查询。

采集器只在刷新时检查谓词。假设采集器的 TTL 为 300 秒，即使上例的谓词 TTL 只有 60 秒，一次跳过的结果也可以复用 300 秒。谓词 TTL 默认为 0，每次刷新都执行谓词 SQL。谓词缓存只保存通过或跳过的结果。`--disable-cache` 强制刷新采集器，谓词缓存仍按自己的 TTL 生效。

## 指标定义 {#metric-definition}

### 基本定义 {#basic-definition}

```yaml
metrics:
  - numbackends:
      usage: GAUGE
      description: "已连接的后端进程数"
```

### 高级选项 {#advanced-options}

```yaml
metrics:
  - checkpoint_write_time:
      usage: COUNTER
      rename: write_time        # 重命名指标
      scale: 0.001              # 将毫秒转换为秒
      default: 0                # NULL 时使用 0
      description: "检查点写入时间（秒）"
```

对 `GAUGE` 和 `COUNTER`，SQL NULL 默认转换为 `NaN`，可用 `default` 指定替代值。数值和默认值都会乘以 `scale`（默认 1）。时间戳转换为 Unix 秒数，布尔值转换为 0 或 1，两者不受缩放影响。NULL 标签转换为空字符串。配置中的 `scale` 与 `default` 必须是有限数；未设置标量默认值时隐式输出 NaN 的行为保留。

## 采集器组织 {#collector-organization}

PG Exporter 自带预先组织好的采集器：

| 范围    | 类别        | 描述            |
|-------|-----------|---------------|
| 0000   | 文档        | 示例和文档         |
| 0100   | 基础        | 服务器信息、设置、元数据  |
| 0200   | 复制        | 复制、槽位、接收器     |
| 0300   | 持久化       | I/O、检查点、恢复   |
| 0400   | 活动        | WAL、连接、锁、查询       |
| 0500   | 进度        | Vacuum、索引创建进度 |
| 0600   | 数据库       | 每数据库统计        |
| 0700   | 对象        | 表、索引、函数       |
| 0800   | 可选        | 昂贵/可选指标       |
| 0900   | PgBouncer | 连接池指标         |
| 1000+ | 扩展        | 扩展特定指标        |
{.full-width .wide .expand}

## 实际示例 {#real-world-examples}

### 带标签的 Counter {#counter-with-labels}

`pg_stat_user_tables` 只包含当前数据库的表，省略 `cluster` 后，自动发现会在每个监控库中执行此查询。每张表产生三个 Counter 和两个 Gauge，标签 `datname`、`schemaname`、`tablename` 共同区分不同库或模式中的同名表。

```yaml
pg_table_stats:
  desc: "表统计信息"
  query: |
    SELECT
      current_database() AS datname,
      schemaname,
      relname AS tablename,
      n_tup_ins,
      n_tup_upd,
      n_tup_del,
      n_live_tup,
      n_dead_tup
    FROM pg_stat_user_tables
  ttl: 10
  metrics:
    - datname: {usage: LABEL}
    - schemaname: {usage: LABEL}
    - tablename: {usage: LABEL}
    - n_tup_ins: {usage: COUNTER, description: "插入的元组数"}
    - n_tup_upd: {usage: COUNTER, description: "更新的元组数"}
    - n_tup_del: {usage: COUNTER, description: "删除的元组数"}
    - n_live_tup: {usage: GAUGE, description: "活跃元组数"}
    - n_dead_tup: {usage: GAUGE, description: "死亡元组数"}
```

### 版本特定采集器 {#version-specific-collector}

此示例使用独立的键 `pg_wal_stats`，SQL 列别名沿用内置的 PostgreSQL 14–17 分支。例如，`wal_bytes AS bytes` 输出的指标名为 `pg_wal_stats_bytes`。

```yaml
pg_wal_stats:
  desc: "WAL 统计信息（PG 14–17）"
  min_version: 140000
  max_version: 180000
  query: |
    SELECT
      wal_records AS records,
      wal_bytes AS bytes,
      wal_buffers_full AS buffers_full,
      wal_write_time AS write_time,
      wal_sync_time AS sync_time
    FROM pg_stat_wal
  ttl: 10
  tags: [cluster]
  metrics:
    - records: {usage: COUNTER}
    - bytes: {usage: COUNTER}
    - buffers_full: {usage: COUNTER}
    - write_time: {usage: COUNTER, scale: 0.001}
    - sync_time: {usage: COUNTER, scale: 0.001}
```

如果要覆盖内置分支，请复制其完整定义，保留 `name: pg_wal` 和 SQL 列别名，让仪表盘继续收到 `pg_wal_bytes` 等标准指标。PostgreSQL 18 将 WAL 耗时统计移入 `pg_stat_io`。详见 [v1.7.0 的 WAL 分支](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0400-pg_wal.yml)与[指标迁移对照表](/zh/compatibility/#older-postgresql-metrics)。

### 扩展依赖采集器 {#extension-dependent-collector}

此示例要求 PostgreSQL 13+ 的 `pg_stat_statements` 结构，且扩展所在模式已加入搜索路径。

```yaml
pg_stat_statements_metrics:
  desc: "查询性能统计"
  min_version: 130000
  tags: [cluster, "extension:pg_stat_statements"]
  query: |
    SELECT
      sum(calls) as total_calls,
      sum(total_exec_time) as total_time,
      sum(total_exec_time) / NULLIF(sum(calls), 0) as mean_time
    FROM pg_stat_statements
  ttl: 60
  metrics:
    - total_calls: {usage: COUNTER}
    - total_time: {usage: COUNTER, scale: 0.001}
    - mean_time: {usage: GAUGE, scale: 0.001}
```

## 自定义采集器 {#custom-collectors}

### 创建自己的指标 {#creating-your-own-metrics}

1. 在默认配置的基础上增加指标时，先将完整配置复制到新目录：

```bash
sudo install -d -m 0755 /etc/pg_exporter
sudo cp -p /etc/pg_exporter.yml /etc/pg_exporter/0000-base.yml
```

已有配置目录时，直接在那里添加新文件。下面将应用采集器保存为 `/etc/pg_exporter/9990-app.yml`，假定应用表已经存在，且 `processing_time` 为以秒计的数值：

```yaml
# /etc/pg_exporter/9990-app.yml
app_metrics:
  desc: "应用特定指标"
  tags: ["dbname:app"]
  query: |
    SELECT
      (SELECT count(*) FROM users WHERE active = true) as active_users,
      (SELECT count(*) FROM orders WHERE created_at > NOW() - '1 hour'::interval) as recent_orders,
      (SELECT avg(processing_time) FROM jobs WHERE completed_at > NOW() - '5 minutes'::interval) as avg_job_time
  ttl: 30
  metrics:
    - active_users: {usage: GAUGE, description: "当前活跃用户数"}
    - recent_orders: {usage: GAUGE, description: "最近一小时的订单数"}
    - avg_job_time: {usage: GAUGE, description: "平均作业处理时间"}
```

2. 将 `PG_EXPORTER_URL` 中的数据库名改为 `app`，保留连接凭据。校验定义并选择采集器：

```bash
pg_exporter --dry-run --config=/etc/pg_exporter/
pg_exporter --explain --fail-fast --config=/etc/pg_exporter/
```

3. 用相同 URL 和配置运行 exporter，在另一个终端请求 `/metrics` 并检查 `/stat`。
   `--explain` 只选择采集器，不执行其 SQL。

软件包服务首次切换到此目录时，将 `/etc/default/pg_exporter` 中的 `PG_EXPORTER_CONFIG` 改为 `/etc/pg_exporter`，再重启服务。之后修改目录中的 YAML 文件，可用 `POST /reload` 重载。

### Pigsty 管理的 PostgreSQL 节点 {#custom-collectors-in-pigsty}

Pigsty 通过 Ansible 模板生成 `/etc/pg_exporter.yml`。将 `roles/pg_monitor/templates/pg_exporter.yml` 复制为模板搜索路径中的新文件，加入自己的采集器，再将新文件名填入配置清单的 [`pg_exporter_config`](https://pigsty.cc/docs/pgsql/param/#pg_exporter_config) 参数。

模板变量 `ttl_fast`、`ttl_norm`、`ttl_slow`、`ttl_slowest` 默认依次为 1、10、60、300 秒，可通过 [`pg_exporter_cache_ttls`](https://pigsty.cc/docs/pgsql/param/#pg_exporter_cache_ttls) 设置。

对目标集群执行 `pg_exporter` 标签，会重新生成配置并重启导出器。下例使用 `pg-test` 集群，标签说明见 [PGSQL 剧本](https://pigsty.cc/docs/pgsql/playbook/#pgsqlyml)。

```bash
./pgsql.yml -l pg-test -t pg_exporter
```

### 条件指标 {#conditional-metrics}

使用谓词查询实现条件指标：

```yaml
partition_metrics:
  desc: "分区表指标"
  predicate_queries:
    - name: "检查是否使用了分区"
      predicate_query: |
        SELECT EXISTS (
          SELECT 1 FROM pg_class
          WHERE relkind = 'p' LIMIT 1
        )
  query: |
    SELECT
      current_database() AS datname,
      ns.nspname AS schemaname,
      parent.relname AS parent_table,
      count(*) as partition_count,
      sum(pg_relation_size(child.oid)) as total_size
    FROM pg_inherits
    JOIN pg_class parent ON parent.oid = pg_inherits.inhparent
    JOIN pg_class child ON child.oid = pg_inherits.inhrelid
    JOIN pg_namespace ns ON ns.oid = parent.relnamespace
    WHERE parent.relkind = 'p'
    GROUP BY ns.nspname, parent.relname
  ttl: 300
  min_version: 100000
  metrics:
    - datname: {usage: LABEL}
    - schemaname: {usage: LABEL}
    - parent_table: {usage: LABEL}
    - partition_count: {usage: GAUGE}
    - total_size: {usage: GAUGE}
```

## 性能优化 {#performance-optimization}

用监控角色测量 SQL 耗时。为高开销采集器设置较长的 TTL，并给正常执行留足超时时间。不需要的采集器可设置 `skip: true`。实例级 SQL 加上 `tags: [cluster]`，避免被自动发现的数据库重复执行。

控制标签取值数量，同时保留能唯一标识结果行的列。例如，跨数据库采集表指标时，表名还需要配合数据库和模式名。不需要对象级序列时，优先在 SQL 中汇总。

### 监控采集器性能 {#monitoring-collector-performance}

检查采集器执行统计：

```bash
# 查看采集器统计（命中/错误/跳过计数与耗时）
curl http://localhost:9630/stat

# 按 datname/query 维度查看每个采集器的耗时与错误
curl -s http://localhost:9630/metrics | grep -E 'pg_exporter_query_scrape_(duration|error_count)'
```

## 配置故障排查 {#troubleshooting-configuration}

### 验证配置 {#validate-configuration}

```bash
# 干运行 - 显示解析后的配置
pg_exporter --dry-run

# 解释 - 显示计划的查询
pg_exporter --explain
```

### 常见问题 {#common-issues}

| 问题    | 解决方案               |
|-------|--------------------|
| 指标缺失  | 检查标签和版本兼容性         |
| 抓取缓慢  | 增加 TTL、添加超时、禁用昂贵查询 |
| 内存使用高 | 汇总结果或筛选明确的对象集合   |
| 权限错误  | 验证监控用户的查询权限        |

### 调试日志 {#debug-logging}

启用调试日志进行故障排查：

```bash
pg_exporter --log.level=debug
```
