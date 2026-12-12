---
title: "项目简介"
linkTitle: "项目简介"
description: "PG Exporter 如何采集指标，以及如何接入监控系统"
weight: 10
icon: fa-solid fa-lightbulb
categories: [概念]
---

PG Exporter 读取 PostgreSQL 或 PgBouncer 的统计信息，并将其转换为 Prometheus 指标。Prometheus 通过 HTTP 抓取并存储这些指标，用于查询、仪表盘和告警。

每个导出器进程监控一个 PostgreSQL 实例或一个 PgBouncer 实例。同时监控两者时，需要运行两个进程。

## 如何采集指标 {#how-collection-works}

一个采集器由一条 SQL 查询及其 YAML 定义组成。YAML 定义告诉导出器如何将查询结果列转换为指标和标签。

导出器根据 PostgreSQL 的版本、主备角色和已安装扩展选择查询。例如，PostgreSQL 17 将检查点统计从 `pg_stat_bgwriter` 移到了 `pg_stat_checkpointer`。同一份采集器配置在 PostgreSQL 16 和 17 上会自动查询各自的视图。

从 v1.7.1 起，采集期间到达的 `/metrics` 请求共享同一轮采集。每轮预检会读取目标库的 OID。同名换库后，导出器先重建该库的采集器，再执行查询。在同一个库上，入选的采集器可以复用 TTL 有效期内的结果。自动发现的其他数据库也遵循这套规则。

导出器提供 HTTP 指标端点，Prometheus 保存历史数据，Grafana 等仪表盘工具负责展示。

## 可以监控什么 {#what-you-can-monitor}

内置采集器覆盖活动会话、复制、WAL、锁、事务、数据库对象及部分扩展，数据来自 PostgreSQL 监控视图和 PgBouncer 管理命令。[内置采集器](/zh/collectors/)列出了指标及所需权限。

监控 PostgreSQL 时，`pg_up` 表示主连接数据库的抓取是否成功，`pg_version` 是数字形式的服务器版本号，`pg_in_recovery` 在备库为 `1`、在主库为 `0`。监控 PgBouncer 时，可通过 `pgbouncer_up` 和 `pgbouncer_version` 查看连接池本身的状态和版本。

## 自定义采集 {#customize-collection}

先使用内置配置 [`pg_exporter.yml`](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/pg_exporter.yml)，需要更多指标时再添加查询。每个采集器都可以单独设置选择条件、超时与缓存 TTL。

修改配置后，通过 `/reload` 重载。导出器先检查新配置，再替换当前配置，无需重新编译或重启程序。

[采集器配置](/zh/config/)介绍了 YAML 字段及用法示例。

## 检查采集结果 {#check-collection}

通过 `/explain` 查看主数据库选中的采集器，通过 `/stat` 查看查询次数、报错次数与耗时。[HTTP API](/zh/api/)还提供健康检查和主备角色端点。

遇到连接错误、指标缺失或查询缓慢时，按[故障排查](/zh/troubleshooting/)定位问题。

## 版本与下一步 {#versions-and-next-steps}

本文档对应 **v{{< param version >}}**。默认配置包含 PostgreSQL 10–19 和 PgBouncer 1.8+（含 1.26+）的采集分支；单独维护的 legacy 配置为 PostgreSQL 9.1–9.6 提供历史遗留支持。详情见[兼容性](/zh/compatibility/)。

[设计归档](/zh/design/)介绍了组合数据源、pgBackRest 指标和 PostgreSQL 日志指标等开发功能。这些功能尚未包含在 v{{< param version >}} 中。

首次使用请按[快速上手](/zh/start/)采集指标，部署长期运行的服务请看[生产部署](/zh/deploy/)。
