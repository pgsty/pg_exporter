---
title: "快速上手"
linkTitle: "快速上手"
description: "安装 PG Exporter，连接 PostgreSQL 并验证首次抓取"
weight: 20
icon: fa-solid fa-rocket
categories: [参考]
search_keywords: [快速上手, 安装, 监控用户, pg_monitor, pg_up, 抓取, Prometheus, explain, stat]
search_boost: 1.5
---

本例使用一台运行 PostgreSQL 10 或更高版本的 Linux amd64 主机。你需要 sudo 权限和 PostgreSQL 管理员账号。
如果这台主机已由 [Pigsty 部署导出器](/zh/deploy/#pigsty)，可以直接在配置的端口（默认 `9630`）上[检查指标](#output)。
也可以在 [PGSQL Exporter 仪表盘](https://pigsty.cc/docs/pgsql/dashboard/instance/pgsql-exporter/)上查看指标。

## 安装 PG Exporter {#install}

下载 Linux 压缩包，校验后安装可执行文件和采集器配置。其他平台、软件包和 Docker 的安装方式见[下载页](/zh/download/)。

```bash {copy="all"}
VERSION={{< param version >}}
ARCHIVE="pg_exporter-${VERSION}.linux-amd64.tar.gz"
RELEASE="https://github.com/pgsty/pg_exporter/releases/download/v${VERSION}"
curl -fLO "$RELEASE/$ARCHIVE" &&
curl -fLO "$RELEASE/checksums.txt" &&
grep "  $ARCHIVE$" checksums.txt | sha256sum -c - &&
mkdir -p "pg_exporter-${VERSION}" &&
tar -xzf "$ARCHIVE" -C "pg_exporter-${VERSION}" &&
sudo install -m 0755 "pg_exporter-${VERSION}/pg_exporter" /usr/local/bin/pg_exporter &&
sudo install -m 0644 "pg_exporter-${VERSION}/pg_exporter.yml" /etc/pg_exporter.yml &&
pg_exporter --version
```

校验成功时会显示 `OK`。以 v1.6.1 为例，Linux amd64 版本会输出 `pg_exporter v1.6.1 (built with go1.27.4 on linux/amd64)`。

## 创建监控用户 {#create-monitoring-user}

运行 `sudo -u postgres psql -d postgres`，以数据库管理员身份连接 PostgreSQL。将下面的 `change-me` 替换为自己的密码。

```sql
CREATE USER monitor WITH PASSWORD 'change-me';
GRANT pg_monitor TO monitor;
```

PostgreSQL 10–13 还需要在主连接数据库（本例为 `postgres`）中授予以下权限。该授权只允许读取订阅的 OID。
PostgreSQL 14 及以上版本使用默认系统目录权限即可。

```sql
GRANT SELECT (oid) ON pg_catalog.pg_subscription TO monitor;
```

输入 `\q` 返回终端。

## 启动并验证 {#run-and-verify}

在连接串中填入刚才的密码。密码中的保留字符需要进行百分号编码，例如将 `#` 写为 `%23`。
在前台启动导出器，让 HTTP 端口仅监听本机。

```bash {copy="all"}
export PG_EXPORTER_URL='postgres://monitor:change-me@127.0.0.1:5432/postgres?sslmode=disable'
pg_exporter --config=/etc/pg_exporter.yml --web.listen-address=127.0.0.1:9630
```

### 检查指标 {#output}

在另一个终端请求指标端点。

```bash
curl -fsS http://127.0.0.1:9630/metrics | grep -E '^pg_(up|version|in_recovery)[ {]'
```

成功抓取 PostgreSQL 17.0 主库时，可以看到以下指标。如果是备库，`pg_in_recovery` 的值为 `1`。

```prometheus
pg_in_recovery 0
pg_up 1
pg_version 170000
```

## 加入 Prometheus 抓取目标 {#hook-into-prometheus}

在 `prometheus.yml` 的 `scrape_configs` 下添加任务。本例中 Prometheus 与导出器运行在同一台主机上。如果两者位于不同主机，请先[配置 Prometheus 可访问的地址](/zh/deploy/#prometheus-scraping-and-alerting)。

```yaml {title="prometheus.yml" copy="all"}
scrape_configs:
  - job_name: 'postgresql'
    scrape_interval: 15s
    static_configs:
      - targets: ['127.0.0.1:9630']
```

重载 Prometheus，打开 **Status → Targets**。状态为 **UP** 表示 Prometheus 可以抓取导出器的指标端点。
再查询 `pg_up{job="postgresql"}`，值为 `1` 表示主连接数据库本次采集没有致命错误。

## 故障排查 {#troubleshoot}

- **`pg_up` 为 `0`。** 查看导出器日志中的连接或采集器错误，核对主机、端口、数据库、凭据与 `pg_hba.conf`。
- **缺少某个指标。** 打开 [`/explain`](/zh/api/#get-explain)，检查哪些采集器匹配当前数据库的版本和标签。通过 `/stat` 查看查询错误次数和指标数量，再到日志中查看具体原因。

## 下一步 {#next}

要将导出器作为服务运行，请参阅[生产部署](/zh/deploy/)。密码与 TLS 配置见[安全指南](/zh/security/)，自定义查询见[采集器配置](/zh/config/)。[在线演示面板](https://demo.pigsty.cc/ui/d/pgsql-exporter)可以查看抓取耗时和查询错误。
