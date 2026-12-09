---
title: "Design Records"
linkTitle: "Design"
description: "Architecture decisions, rejected alternatives, and implementation contracts for PG Exporter"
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

Design records explain PG Exporter’s architecture, alternatives, and tradeoffs. Each record states its status, source boundary, and last verification date.

[Snapshot Histograms](/design/snapshot-histograms/) shipped in v1.4.0. [Replication collector corrections](/design/replication-collector-contracts/) and [target state contracts](/design/target-state-contracts/) shipped in v1.5.0. [Scrape lifetime](/design/scrape-lifetime/), [progress database scope](/design/progress-database-scope/), [container trust](/design/container-trust/), and the health-probe amendment to [target state contracts](/design/target-state-contracts/) shipped in v1.6.0. In v1.7.0, [driver compatibility](/design/driver-compatibility/) retains Go `lib/pq`, [restricted pipeline](/design/restricted-pipeline/) and [lib/pq batching](/design/libpq-batching/) record the archived and rejected cross-collector batching studies, and [precheck and discovery scheduling](/design/precheck-and-discovery-scheduling/) plus the v1.7.0 amendments in [target state contracts](/design/target-state-contracts/) ship 1-RTT prechecks, staggered pool lifetimes, bounded 4-database concurrency, catalog-privilege tolerance, startup `application_name`, and PgBouncer 1.26+ login metrics. [Composite mode](/design/composite-exporter/), [cached pgBackRest metrics](/design/cached-pgbackrest-metrics/), and [PostgreSQL log metrics](/design/postgres-log-metrics/) remain on the `snort` development branch and are not in v{{< param version >}}. The separate [observability-product proposal](/design/observability-product-pivot/) was superseded.

The v1.7.1 candidate shares overlapping HTTP scrapes, retries failed long-TTL collectors and detects same-name database replacements. [Scrape lifetime](/design/scrape-lifetime/#shared-scrapes) · [Database identity](/design/target-state-contracts/#database-replacement)

Use the [manuals](/docs/) for operating procedures and the [release archive](/release/) for shipped changes.
