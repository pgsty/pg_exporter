---
title: "用 Go lib/pq 批量执行采集查询"
date: "2026-12-05T00:00:00+08:00"
lastmod: "2026-12-05T00:00:00+08:00"
description: "用真实采集、断线和受控往返延迟检验批处理的错误隔离与性能。"
categories: [design]
tags: [PostgreSQL, PgBouncer]
---

**决策及最后核验日期为 2026-12-05。** 在本地 main 的 `d19ef52` 上，继续用 Go 1.27.4 和 `github.com/lib/pq` v1.12.3 按采集器串行调度。**已否决跨独立采集器预发 SQL。** 单个采集器内部可把一同成功、一同失败的字段放入同一条 SQL。固定预检的两种合并方式已完成本地实验，仍有超时与部分失败的兼容条件。交付范围为本地 main 上的设计记录，复测代码与脚本归档在 `bc229c6`。跨采集器批处理未进入产品代码、发行版本、部署或生产验证。[驱动决策](/zh/design/driver-compatibility/) · [此前的协议实验](/zh/design/restricted-pipeline/)

## B 出错时，A 和 C 应该怎样

假设 A 正常，B 返回了一行才除零，C 正常。三个普通采集器的预期结果是发布 A 和 C，丢弃 B 的所有样本，B 的查询错误计数增加。主库完成预检和 fatal 阶段后，`pg_up` 为 1。换成 fatal 采集器时，首个失败终止该数据库本轮采集，已成功的前项仍可见。主目标失败时 `pg_up` 为 0，`/metrics` 可以返回 HTTP 200。其他已发现数据库有各自的采集状态，`/up` 读取独立健康探针。

以自建 PostgreSQL 9.6.24、10.21 和 18.7 实测。为了区分“已经看到行”和“已经提交”，A、C 分别向临时表写入 11 和 33 并使用 `RETURNING`。B 执行 `SELECT 1/0`。

| 发给数据库的内容 | 客户端看到什么 | 表中最终留下什么 |
| --- | --- | --- |
| 三次独立调用，B 失败后继续 C | 11、`22012`、33 | 11、33 |
| 一次 `QueryContext("A; B; C")` | 能先读到 11，随后 `Rows.Err()` 报 `22012` | 空。三条 SQL 共用隐式事务，C 被跳过 |
| 同一消息内显式提交 A，B 之前设保存点，B 之后写回滚和 C | B 报错后，消息的剩余命令被跳过。下一次请求返回事务失败 `25P02`，另发 `ROLLBACK` 才恢复 | 11 |
| 在驱动内部一次写入独立的 `Q(A)`、`Q(B)`、`Q(C)` | 每条有自己的空闲 `ReadyForQuery`，依次为 11、`22012`、33 | 11、33 |

`sql.Rows.NextResultSet()` 可读同一条简单 Query 的多个结果集。它没有为每个结果建立提交边界。错误甚至可以出现在读完上一个结果集的过程中。末尾语法错误会让整个字符串在执行 A 前解析失败。延迟唯一约束则让测试读到了 11、11、33 三行，最终收到 `23505`，三行全部回滚。独立 `Q` 的实验证实 PostgreSQL 协议可以隔离普通 SQL 错误。Go lib/pq v1.12.3 的公开 API 缺少在同一条连接上预发多个独立 Query 的入口。复测使用驱动自身的编码和接收函数。[PostgreSQL 简单查询流程](https://www.postgresql.org/docs/current/protocol-flow.html#PROTOCOL-FLOW-SIMPLE-QUERY) · [lib/pq 结果集实现](https://github.com/lib/pq/blob/v1.12.3/rows.go)

## 为什么错误隔离还不够

- **Fatal 可以在 Go 里发生。** 两行使用相同标签的标量指标，SQL 执行成功，exporter 在解码时报重复标签。真实 `/metrics` 处理器先跑 fatal，遇到该错误时返回 `pg_up 0`，前一项的值 7 可见，后续 fatal 和普通项的序列调用次数均为零。把后续 SQL 拼进出错项，`pg_up` 一样为 0，数据库却执行了后续调用。用 PL/pgSQL 异常块可以捕获除零、运行下一条，服务端无法据此判定 Go 里的解码结果。
- **跳过有两层。** `skip: true` 在计划阶段移除采集器。谓词返回 false、NULL 或零行时跳过主查询。实测用假谓词保护一个不存在的表，抓取成功，跳过计数增加。直接给访问该表的 SQL 加 `WHERE false` 仍会在分析时报 `42P01`。自定义多语句采集器 `SELECT 41; SELECT 42` 在串行路径发布第一个结果集的 41。
- **错误也有 TTL。** 普通查询在一行之后除零，整项样本缺失，后项正常发布。连续两轮抓取，坏查询的错误计数从 1 变为 2。第二轮复用了失败缓存。假谓词的跳过计数也按两轮记录。收集器共享同一抓取起始时钟，各自决定缓存、指标、日志和计数。把失败窗口拆半重跑会改变这些行为。实验中失败前的 `nextval` 已推进序列，重跑前缀又推进了一次。
- **请求取消是启动下一项的边界。** 用咨询锁确证 A 已开始，取消 HTTP 请求，再放行 A。原路径让已启动的有界 A 成功并缓存，B 的执行次数为零。拼接 A、B 后，B 的执行次数为一。两者都返回 503。无界 A 随请求取消，下一次抓取在 TTL 内仍看不到 A，B 可以正常运行。锁等待期间，独立数据库探测和 `/up` 均成功。多个池连接并发派发也会提前启动工作。[抓取生命周期](/zh/design/scrape-lifetime/) · [健康状态契约](/zh/design/target-state-contracts/)
- **超时属于采集器。** 两条各睡眠 250 ms 的语句，服务端 `statement_timeout` 为 400 ms，逐条发均成功。拼成一次简单 Query 后，9.6 和 10 返回 `57014`，18 完成两条。服务端从 PG13 起对一个简单 Query 里的各条语句分别计时。再关闭服务端超时，给这次 Go 调用 400 ms，三个版本均在第二条完成前取消。现行有界采集器从开始执行时取得自己的时间预算，谓词和主查询共享该预算。[PostgreSQL 超时设置](https://www.postgresql.org/docs/current/runtime-config-client.html#GUC-STATEMENT-TIMEOUT)

在服务端已经发出最终 `ReadyForQuery` 时截断连接，驱动收到了两行，再把 EOF 报为 `driver.ErrBadConn`。观察连接确认该组两次序列调用都已执行，下一次查询换连接成功。另一次测试让无结果集的 `DO` 在同一位置丢失确认，`database/sql` 在拿到 `*sql.Rows` 之前收到 `ErrBadConn`，透明重试导致命令执行两次。重放整批会扩大这个已有的重试范围。[lib/pq 错误处理](https://github.com/lib/pq/blob/v1.12.3/error.go)

PgBouncer 1.26.1 的 session 和 transaction 业务别名都复现了批内 `22012`，下一次独立查询成功。管理库接受单独的 `SHOW VERSION` 和默认 bundle 的 `SHOW STATS`，抓取为 `pgbouncer_up 1`，1.26 的登录计数指标可见。拼成 `SHOW VERSION; SHOW VERSION;` 会报 `08P01` 并记一条 invalid command。管理库应继续逐条执行 SHOW。

## 节省了多少往返

PG18.7，同一监控角色，同一条预热的物理连接，24 个相同顺序的整数查询。两组都校验全部样本。分别测全刷和四项刷新、其余 20 项命中 60 秒 TTL。宽度 8 的实验把连续待执行 SQL 拼进一个简单 Query。每种条件轮换执行 20 轮。表中是中位数 / p95，单位毫秒，包含读取结果与处理缓存。代理在两个方向各增加半个 RTT。此次计时只覆盖成功查询，未计预检、HTTP 编码或其他采集器。

| 路径 | 24 项串行 | 24 项每批 8 条 | 4 项串行 | 4 项一批 |
| --- | ---: | ---: | ---: | ---: |
| 回环直连 | 1.40 / 1.77 | 0.23 / 0.32 | 0.19 / 0.27 | 0.06 / 0.06 |
| 代理附加 0 ms | 6.77 / 7.07 | 0.92 / 1.02 | 1.11 / 1.32 | 0.30 / 0.38 |
| 代理附加 5 ms | 148.26 / 164.76 | 18.51 / 30.09 | 23.47 / 23.81 | 5.94 / 6.16 |
| 代理附加 20 ms | 517.31 / 553.50 | 64.44 / 70.70 | 85.35 / 89.22 | 21.50 / 22.40 |

24 次往返减为 3 次，在高 RTT 下收益明显。空的 18.7 主库用真实默认配置，首轮安装并刷新了 38 项，其中 1 项 fatal，启用谓词的为零。紧接着的第二轮刷新了 **0 项**，仍需预检。10.21 默认配置和 9.6.24 legacy 配置分别为首轮 30、24 项，第二轮也全命中。实际收益取决于抓取间隔、到期的查询数、数据库负载和网络。基准中的 8 倍不可用作整轮抓取的加速承诺。

## 可以落地的边界

保留既有调度顺序，每个独立采集器分别确认是否开始、是否成功及如何更新缓存。天然同属一项的字段可以共用一条 SQL，例如现有 `pg_setting` 一次读取多项设置。把两个已有名字和失败策略的采集器合成一项，会改变指标缺失范围和自监控计数。

固定预检是一个有实际往返成本的例子。用 20 ms 附加 RTT 读取相同的版本、角色、库名、用户、数据库、模式与扩展列表，原先两次调用中位数 **48.84 ms**，把版本加进同一行的方案为 **24.44 ms**，同一条 Query 返回两个结果集的原型为 **24.17 ms**。三种办法在健康实例得到的字段全部一致。

在专用数据库里撤销监控角色对 `pg_extension` 的读取权限，实际运行 `Server.Check()`。`d19ef52` 和单行方案 `e2ce514` 都报元数据错误 `42501` 且目标 down。首次检查时前者已记住版本 **180007**，后者仍为 **0**。两个结果集的原型能在收到第二条运行错误前读出版本。原路径为版本和元数据各授予一次连接超时，单次调用只有一个客户端预算。任何预检优化都应明确部分失败时的版本、重新规划和超时归属；该后续决策见[预检与多库调度](/zh/design/precheck-and-discovery-scheduling/)。

### 复测

从归档提交 `bc229c6` 复测：在一次性回环实例上创建 `study_monitor` 登录角色，给予 TEMP 权限并创建其拥有的 `pq_batch_study` 模式。PG10+ 授予 `pg_monitor`。PG10–13 按手册授予 `pg_subscription.oid` 的 SELECT 权限。设置 `PQ_BATCH_PORT` 指向该实例的 `postgres` 数据库。PgBouncer 用 `PQ_BATCH_ADMIN_PORT`、stats 用户和分别转发到该库的 `sessiondb`、`txdb` 别名。可另建 `pq_batch_meta` 数据库，撤销 PUBLIC 对 `pg_catalog.pg_extension` 的 SELECT，设置 `PQ_BATCH_ACL_PORT` 运行权限反例。[监控角色授权](/zh/start/)

```sh
go test -race -tags pqbatchstudy -count=1 -v -run '^TestPQBatch' -skip 'Timing$' ./exporter
go test -tags pqbatchstudy -count=1 -v -run '^TestPQBatch.*Timing$' ./exporter
```

延迟实验使用 Python 3.11+ 的 TCP 转发脚本 `research/libpq/rtt_relay.py`，以 `--upstream-port PORT --rtt-ms 20` 启动，把计时用端口指向脚本输出的回环端口。独立 Query 消息实验使用一个仓库外的 lib/pq v1.12.3 源码副本，复制时排除上游的 `*_test.go`，再放入 `research/libpq/testdata/simple_messages_test.go`。在副本内使用同一 `PQ_BATCH_PORT` 运行 `go test -race -run '^TestSeparateSimpleQueries$'`。
