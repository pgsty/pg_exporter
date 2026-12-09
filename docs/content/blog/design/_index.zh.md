---
title: "设计归档"
linkTitle: "设计"
description: "PG Exporter 的架构决策、被否决方案与实现契约"
weight: 20
icon: fa-solid fa-pen-ruler
sidebar_expanded: true
blog_index: list
outputs: [HTML, RSS, print, markdown]
images: [img/pg_exporter-design.webp]
cascade:
  outputs: [HTML, print, markdown]
  images: [img/pg_exporter-design.webp]
---

设计记录解释 PG Exporter 的架构、备选方案与取舍。每篇注明状态、源码边界和最后核验日期。

[快照直方图](/zh/design/snapshot-histograms/)已随 v1.4.0 发布。[复制采集器修正](/zh/design/replication-collector-contracts/)与[目标状态约定](/zh/design/target-state-contracts/)已随 v1.5.0 发布。[采集生命周期](/zh/design/scrape-lifetime/)、[进度数据库范围](/zh/design/progress-database-scope/)、[容器信任根](/zh/design/container-trust/)及[目标状态约定](/zh/design/target-state-contracts/)的健康探测修订已随 v1.6.0 发布。在 v1.7.0 中，[驱动兼容决策](/zh/design/driver-compatibility/)确认继续采用 Go `lib/pq`，[受限 Pipeline 实验](/zh/design/restricted-pipeline/)与 [lib/pq 批量查询研究](/zh/design/libpq-batching/)记录了已归档和否决的跨采集器批处理方案，[预检与多库调度](/zh/design/precheck-and-discovery-scheduling/)及[目标状态约定](/zh/design/target-state-contracts/)的 v1.7.0 修订正式交付单往返预检、连接池错峰回收、最多四库受控并发、目录权限降级容错、建连启动 `application_name` 与 PgBouncer 1.26+ 登录统计。[Composite 模式](/zh/design/composite-exporter/)、[缓存 pgBackRest 指标](/zh/design/cached-pgbackrest-metrics/)和 [PostgreSQL 日志指标](/zh/design/postgres-log-metrics/)仍在 `snort` 开发分支上，不包含在 v{{< param version >}} 中。[独立可观测性产品提案](/zh/design/observability-product-pivot/)已被取代。

v1.7.1 候选版支持并发抓取共享一轮采集、长 TTL 查询失败重试，以及同名换库识别。[采集生命周期](/zh/design/scrape-lifetime/#shared-scrapes) · [数据库身份](/zh/design/target-state-contracts/#database-replacement)

操作方法见[使用手册](/zh/docs/)，已发布变更见[发布归档](/zh/release/)。
