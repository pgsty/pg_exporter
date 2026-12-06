---
title: "PgBouncer 为什么导致 pgx 迁移回退"
linkTitle: "驱动兼容决策"
date: "2026-12-05T00:00:00+08:00"
lastmod: "2026-12-06T00:00:00+08:00"
authors: [Vonng]
description: "以真实协议消息重查历史回退，明确统一驱动需要保留的部署契约。"
summary: "main 已采纳：PostgreSQL 与 PgBouncer 统一保留 database/sql + Go lib/pq，明确未来统一 pgx 必须满足的协议与安全契约。"
categories: [design]
tags: [Design, PostgreSQL, PgBouncer]
---

> **状态：** 已采纳（继续保留现有 `github.com/lib/pq` 驱动）。<br>
> **决策／最后核验：** 2026-12-05（2026-12-06 在 `main` 复核）。<br>
> **范围：** `main` 上的 v1.7.0（`364287d`，自 `cd85e6e` 起），`github.com/lib/pq` v1.12.3、Go 1.27.4，与 `pgx` v5.13.0 在 PostgreSQL 9.1–19 和 PgBouncer 1.8–1.26.1 上对照。<br>
> **交付：** 设计记录已合入 `main`（协议复测程序归档于 `60253bf:research/pgx`），并随 `v1.7.0`（`364287d`）完成打标、压缩包、RPM／DEB、校验和与 Docker 镜像发布。生产部署与生产负载验证仍属独立步骤。

## 回退的直接原因 {#why-reverted}

2024 年 6 月，PR #52 在 `155fdcc` 用 pgx v5.6.0 替换了 pq v1.10.9，仍通过 `database/sql` 执行查询。`8b11d2f` 合并了它。当时的 HTTP 健康检查调用服务预检，管理库预检执行 `SHOW VERSION;`，Scan 出错时只记警告。这条代码路径没有调用 Ping，也没有使用 pgxpool 或发出 `SELECT 1`。维护者在 PgBouncer 1.22/1.23 上报告了两个问题：默认 Query 尝试扩展协议，管理控制台拒绝 Parse；切换简单查询后，stdlib 的连接重用仍向管理库发送 `-- ping`，反复留下 invalid command 日志。维护者在 `e80a810` 回退了 PR，v0.7.0 标签使用 pq。[当时的报告和回退说明](https://github.com/pgsty/pg_exporter/issues/56) · [PR #52](https://github.com/pgsty/pg_exporter/pull/52) · [回退提交](https://github.com/pgsty/pg_exporter/commit/e80a810)

用 2024 年实际合并的预检代码和依赖连接 1.22.1，默认设置下两次都返回 nil 错误、版本为零。开启简单协议后两次都得到版本 12201；第二次调用依次观察到 `Q "-- ping"`、08P01、断开、新建连接以及成功的 `Q "SHOW VERSION;"`。原始代码可直接复现当年的日志噪声。

2026 年 2 月，`abfdab2` 在 pq 管理库健康路径调用 `sql.DB.PingContext`。pq 的 Ping 发送 `;`，`9a7acf7` 将其替换为 `SHOW VERSION;`。同年 10 月未合并的实验原型分支（`M1`）探索了 pgx v5.10.0、管理库简单协议、NOTICE 回调和 `OptionShouldPing(false)`，未进入发布。[健康检查修复](https://github.com/pgsty/pg_exporter/commit/9a7acf7) · [目标状态契约](/zh/design/target-state-contracts/)

## 实际发出的消息 {#wire-evidence}

在回环地址上启动 PostgreSQL 18.7 和 PgBouncer，以 stats 用户连接。代理逐帧记录明文前后端协议。session 和 transaction 两个业务别名转发到同一 PostgreSQL 库。分别测试新建、立即重用、空闲 1.1 秒后重用、断开后的第一次和第二次获取连接。历史组合为 pgx v5.6.0、pq v1.10.9、PgBouncer 1.22.1，当前组合为 pgx v5.13.0、pq v1.12.3、PgBouncer 1.26.1。历史 pq 还会发送启动参数 `extra_float_digits`，当时的 PgBouncer 需要接受或忽略它。

| 简单 Query 消息 | 直连 PostgreSQL、session 和 transaction 业务库 | PgBouncer 管理库 |
| --- | --- | --- |
| 空字符串、`;`、仅注释的 `-- ping` | EmptyQueryResponse，随后 ReadyForQuery | `08P01`，随后 ReadyForQuery，记录 invalid command |
| `SELECT 1` | 返回一行 1 | 同样拒绝 |
| `SHOW VERSION;` | 未知参数 `version`，SQLSTATE `42704` | 1.22.1、1.26.1 返回版本行；1.11.0 通过 NOTICE 返回版本，命令成功、零行 |

上游从 **1.12.0** 起将 SHOW VERSION 的响应从 NOTICE 改为普通结果行。早期注释曾把 NOTICE 对应的版本方向反写成“1.12+”（已在 `main` 修正），实际的行／NOTICE 双路径可以兼容两代响应。[PgBouncer 1.12 发布记录](https://www.pgbouncer.org/changelog.html)

普通配置下，首次建连经过 Startup、认证和 ReadyForQuery。创建池本身是惰性的。pgx stdlib 默认的第一次 Query 尝试命名语句的 Parse/Describe/Sync，管理库拒绝 Parse。简单模式直接发送 Query。基线在 PostgreSQL 路径通过 `SELECT pg_catalog.pg_is_in_recovery();` 同时确认可达性和主从角色。管理库的预检从行或 NOTICE 取版本，健康查询把 `sql.ErrNoRows` 视为可达。经 PgBouncer 转发的业务库使用 PostgreSQL 路径。

* **显式 Ping。** pq 发 `Q ";"`，pgx 发 `Q "-- ping"`。两种 stdlib 驱动在健康的管理库上都向调用者报告 `driver.ErrBadConn`。原生 pgx Ping 则返回管理库的 SQLSTATE。把显式 Ping 直接用作管理库健康判定，会产生假宕机。
* **连接重用。** 单个 pgx.Conn 没有从池取连接这一层。stdlib ResetSession 比较两次 reset 的间隔，初值为零，因此第一次立即重用也可能 Ping。pgxpool Acquire 按实际空闲时间判断，超过一秒才 Ping。v5.6.0 两处均有隐式探测。当前 stdlib 和 pgxpool 分别有自己的 ShouldPing 钩子。[v5.6.0 stdlib](https://github.com/jackc/pgx/blob/v5.6.0/stdlib/sql.go) · [v5.13.0 stdlib](https://github.com/jackc/pgx/blob/v5.13.0/stdlib/sql.go) · [v5.13.0 pgxpool](https://github.com/jackc/pgx/blob/v5.13.0/pgxpool/pool.go)
* **错误可被重连掩盖。** 健康的管理库拒绝隐式 Ping 后，池丢弃连接、新建连接，调用者请求的 SHOW 仍可成功。实际损失是服务端报错和重复登录。业务别名能重用简单协议连接。在 1.22.1 的 transaction 池关闭命名预备语句支持时，默认 pgx 还在重连后遇到过预备语句名称冲突。
* **静默丢线。** 禁用 Ping 能消除日志，池仍可能取出已有 EOF 的连接。v5.10.0 的仅关闭 Ping 实验中，stdlib 的下一次查询成功，原生池的第一次查询报连接关闭，再次查询恢复。另一个原型在 stdlib ResetSession 或 pgxpool PrepareConn 中执行被动的 `PgConn.CheckConn()`，以 `driver.ErrBadConn` 或 `false, nil` 淘汰死连接，四种目标切线后的第一次查询均成功。正常连接上的读检查约有 1 ms 的等待成本。无响应的网络仍需超时；只允许在发送业务 SQL 前安全重试。

## 统一前必须满足的契约 {#driver-contracts}

| 契约 | 实测差异与验收条件 |
| --- | --- |
| 目标身份与自动发现 | 基线用 pq 判库名并用 pq 连接。M1 自行读取 URL 路径。性能分支用 pq 判模式，却用 pgx 连业务库。pq 会对包含路径与 `dbname` 的键值排序，`database` 别名还可覆盖 `dbname`。pgx v5.13.0 按 URI 顺序处理。两个别名冲突的实测中，基线连到了业务库，性能分支却向管理库发 PostgreSQL 预检，报 `08P01`。单一配置应同时决定模式、预检、探活、重连和发现子库，同时保留既有优先级、特殊库名及清除子库冲突参数的规则。 |
| 空格、加号、应用名 | 规范化 URL 用 Go 表单编码，空格成为 `+`。pq 将其还原为空格，当前 pgx 将其当作加号。含空格的密码认证失败；应用名和自定义 GUC 中的 `a%20b%2Bc` 变成 `a+b+c`。仅将查询串输出的空格编码为 `%20` 可同时保留空格和原始加号。保留 URL 转义错误的脱敏行为。每条 PostgreSQL 物理连接都应保留 URL/PGAPPNAME 和 fallback 名，解析后为空才填 `pg_exporter`。管理库不注入此默认值。M1 每次预检执行 SET 会覆盖用户命名。 |
| 地址与 Unix socket | 显式 socket 目录两者均可连接。省略 host 时，pq 默认 TCP localhost，pgx 在实验主机选择系统 socket 目录。pgx 将 `hostaddr` 发作启动 GUC，后端拒绝（42704）。单主机原型保留用于 TLS 的 host、定向拨号到 IP 后通过 verify-full。完整适配还需保留多主机的地址和端口配对、回退顺序、环境变量和密码匹配身份。 |
| 密码文件 | TCP 认证时，两者都能读取 0600 的 PGPASSFILE。改为 0644 后，pq 忽略文件并认证失败，pgx 仍登录成功。pq 的 socket 条目既能匹配目录，又能匹配 localhost；pgx 仅匹配后者。轮换文件后，同一个池重新物理建连时，pq 读到新值，已解析的 pgx 配置继续用旧值。适配必须逐次建连校验权限、按实际目标取密码，并保留显式密码的优先级。 |
| TLS 与证书 | 两者均通过 require、verify-ca、验证正确主机名和私有 CA 的 verify-full、客户端证书认证；均拒绝错误 CA、证书主机名不符和缺少必需的客户端证书。将客户端私钥改为 0644 后，pq 拒绝，pgx 仍可登录。pq 接受 `ssl_min_protocol_version`，pgx 将它转交后端，得到 `55P02`。所有回退端点都要保留证书信任、文件权限、主机名和协议版本约束。M1 的拒绝清单会要求用户迁改既有部署。 |
| 类型与公开 Go 入口 | stdlib 保留 int64、float64、bool、time.Time 和解码后的 bytea。numeric、text[] 在 pq 下是字节，在 pgx 下是字符串。现有转换器及 pgtype 的数组扫描器能处理本次样例。日期标签为 Unix 秒，bytea 标签为 `abc`，缩放后的 numeric 为 7，时间戳为 1577934245，NULL 默认值为 3，直方图 sum 为 2.25。性能分支的原生字节解码输出日期字面量与十六进制标签；成功 `s.Check()` 后直接调用 `NewCollector(q,s).Collect(ch)` 还会报数据库未初始化、产出零样本。保留一条 stdlib 执行路径的原型通过了这两个公开入口。 |

## 支持范围与交付边界 {#live-comparison}

用监控角色对每个 9.1–9.6 主版本运行 legacy 配置，对每个 10–19 主版本运行默认配置，并在 18.7 物理备库上对照基线与 stdlib 原型。PG10–13 使用已记录的订阅 OID 列授权。预检、独立探活、Go Collector、抓取 up 值以及指标族名和标签键摘要相符。16、17 的 pq 首轮各出现一次孤立采集错误，随后颠倒运行顺序各重复两轮，两个驱动均为零错误。健康的空实例和相同的指标名无法证明所有数据分布下样本值等价。PgBouncer 1.8.1、1.11.0、1.16.1、1.22.1、1.23.1、1.24.1、1.25.1、1.26.1 的实际管理库均可采集。保留现有下限 1.8。M1 的原有集成测试也在三种管理库版本、TCP、TLS 和 socket 上通过。

停止 PostgreSQL 时，直连和两种转发业务库的 HTTP 健康检查均变为 503，抓取返回 `pg_up 0`，管理库仍为 200、`pgbouncer_up 1`。只停止 PgBouncer 时，直连仍健康，三个 PgBouncer 入口都报告不可达。两次重启后各自恢复，重连后的 PostgreSQL 会话保留配置的应用名。

启动状态也须能识别 pgx 的 SQLSTATE 57P03，基线通过 errors.As 判断的是 pq 的具体错误类型。单独为管理库保留 pq 也解决不了 PostgreSQL 的密码文件、URL 和 TLS 差异。重新考虑统一迁移的条件是兼容适配器通过这些正反用例，并有足以承担维护成本的独立驱动收益。复测程序归档在 `60253bf:research/pgx`，协议测试使用 `PGX_STUDY_DSN` 和 `PGX_STUDY_ADMIN_DSN`，Unix 密码轮换测试另用要求密码认证的 `PGX_STUDY_PASSWORD_DSN`。研究模块与发布二进制独立。[受限 Pipeline 的实验](/zh/design/restricted-pipeline/)
