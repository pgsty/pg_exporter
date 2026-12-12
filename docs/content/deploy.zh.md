---
title: "生产部署"
linkTitle: "部署指南"
description: "使用 Pigsty、systemd、Docker 或 Kubernetes 部署 PG Exporter，监控本机或远端数据库"
weight: 50
icon: fa-solid fa-server
categories: [参考]
---

每个 exporter 进程监控一个 PostgreSQL 或 PgBouncer 实例。可按数据库主机的访问权限选择部署方式。

- 在 **Pigsty PGSQL 节点** 上，通过 Pigsty 配置清单管理[导出器服务](#pigsty)。如果是已有集群，且具备 SSH 和 sudo 权限，先准备监控角色，再按[监控现有集群](https://pigsty.cc/docs/pgsql/monitor/#监控现有集群)的说明仅执行监控任务。
- **独立部署** 时，先[安装 PG Exporter](/zh/install/) 并创建[监控角色](#create-the-monitoring-user)。可以在数据库主机上用 [systemd](#systemd-deployment-rpmdeb-packages) 管理进程，也可以用 [Docker](#docker-deployment) 或 [Kubernetes](#kubernetes-deployment) 运行。
- 监控 **远端 PostgreSQL 或 RDS** 时，如果只有数据库账号，可在能访问目标库的监控主机上运行 exporter，通过 [TLS](#tls-for-the-database-connection) 连接。主机和 PgBouncer 指标需要单独接入。使用 Pigsty 时，参见[监控 RDS](https://pigsty.cc/docs/pgsql/monitor/#监控rds)。

## Pigsty {#pigsty}

Pigsty v4.6.0 随附 PG Exporter v1.6.1。PGSQL 剧本按配置清单中的开关启动服务。两个服务使用同一个 `pg_exporter` 二进制，操作系统用户由 `pg_dbsu` 指定，默认为 `postgres`。[Pigsty v4.6.0 发布说明](https://pigsty.cc/docs/about/release/#v460) · [PGSQL 剧本](https://pigsty.cc/docs/pgsql/playbook/#pgsqlyml)

| 设置 | PostgreSQL | PgBouncer |
|:---|:---|:---|
| systemd 服务 | `pg_exporter` | `pgbouncer_exporter` |
| 启用条件 | `pg_exporter_enabled` | 同时启用 `pgbouncer_enabled` 和 `pgbouncer_exporter_enabled` |
| 监听端口 | `pg_exporter_port`（9630） | `pgbouncer_exporter_port`（9631） |
| 采集器配置 | `/etc/pg_exporter.yml` | `/etc/pgbouncer_exporter.yml` |
| 环境文件 | `/etc/default/pg_exporter` | `/etc/default/pgbouncer_exporter` |
| 覆盖目标 URL | `pg_exporter_url` | `pgbouncer_exporter_url` |
{.full-width}

Pigsty 默认通过本机 Unix 套接字连接，使用 `pg_monitor_username` 和 `pg_monitor_password` 生成连接 URL，写入权限为 `0600` 的服务环境文件。`pg_exporter_config` 选择 PostgreSQL 采集器模板，`pg_exporter_cache_ttls` 设置模板的四档 TTL（默认 1、10、60、300 秒）。在配置清单中修改 [PG_MONITOR 参数](https://pigsty.cc/docs/pgsql/param/#pg_monitor)，再对目标集群执行剧本。

```bash
./pgsql.yml -l pg-meta -t pg_exporter,pgbouncer_exporter
./pgsql.yml -l pg-meta -t add_metrics    # 改动端口后更新抓取目标
```

`add_metrics` 将已启用的端点写入 INFRA 节点的 `/infra/targets/pgsql/`，VictoriaMetrics 的 `pgsql` 任务通过这些文件发现抓取目标，每个目标带有 `cls`、`ins` 和 `ip` 标签。启用 `grafana_enabled` 和 `pg_provision` 时，`add_ds` 将允许注册的数据库添加为 Grafana 的 PostgreSQL 数据源。导出器自身的[自动发现](#auto-discovery)用于选择同一实例内的数据库。

接入远端实例时，在 INFRA 节点的 `pg_exporters` 中为每个实例添加一项，以空闲的本地端口为键。以集群 `pg-rds` 为例，执行 `bin/pgmon-add pg-rds` 会调用 `pgsql-monitor.yml`，以 `prometheus` 用户为每个目标启动一个 exporter。VictoriaMetrics 的 `pgrds` 任务抓取 INFRA 节点上的这些端口。

## 进程设置 {#process-settings}

[命令参考](/zh/cmd/)列出进程设置，[采集器 YAML](/zh/config/) 定义 SQL 与指标。以下前台运行示例通过 `.pgpass` 提供数据库密码。

```bash
pg_exporter \
  --url='postgres://monitor@localhost:5432/postgres' \
  --config=/etc/pg_exporter.yml \
  --web.listen-address=:9630 \
  --log.level=info
```

自动发现默认启用。进程先执行一次数据库预检，再开启 HTTP 监听。默认情况下，预检失败会记录错误，HTTP 服务仍会启动。设置 `--fail-fast` 后，首次预检失败即退出。

### 连接 URL 的来源 {#connection-url-sources}

使用 `--url` 或 `PG_EXPORTER_URL` 指定目标，也可通过 `PG_EXPORTER_URL_FILE` 读取密钥文件。完整[优先级规则](/zh/cmd/#target-and-configuration-precedence)见命令参考。URL 未指定 `sslmode` 时会使用 `disable`；远程 TLS 连接需显式设置该参数。

使用 URL 文件时，清除 `PG_EXPORTER_URL`、`PGURL`，并省略 `--url`。软件包服务还需删除 `/etc/default/pg_exporter` 中默认的 `PG_EXPORTER_URL` 行。导出器在启动时读取 URL 文件，轮换后需重启服务或重建容器。使用下文的 Kubernetes 清单时，更新 Secret 后执行 `kubectl rollout restart deployment/pg-exporter`。

## 监控用户与凭据 {#monitoring-user-and-credentials}

### 创建监控用户 {#create-the-monitoring-user}

```sql
CREATE ROLE monitor WITH LOGIN PASSWORD 'replace-this-secret' CONNECTION LIMIT 10;
GRANT pg_monitor TO monitor;   -- PostgreSQL 10+
```

在 PostgreSQL 10–13 上，内置订阅采集器还要求在 exporter 主连接数据库中授予 `pg_catalog.pg_subscription` 的 `SELECT (oid)` 权限。PG14+ 的默认权限已满足要求。授予各监控库的 `CONNECT` 权限，并按同一实例上使用该账号的所有 exporter 设置角色连接上限。[数据库权限](/zh/security/#use-a-dedicated-database-role)

### 避免监控 SQL 占满 Top 128 {#monitoring-sql}

`pg_query` 在整个实例中按调用次数排序。自动发现的每个数据库都会执行采集 SQL，这些语句可能挤掉业务查询。若需要保留监控开销统计，沿用原设置。如果导出器使用专用登录账号，管理员可以只关闭该账号新会话的语句记录。该账号仍能读取[已有的查询统计](/zh/compatibility/#pg-stat-statements)。

先确认实际登录账号及其原有设置。以下示例使用 `monitor`。不要修改共享业务账号、权限组 `pg_monitor` 或全局设置。

```sql
ALTER ROLE monitor SET pg_stat_statements.track = 'none';
```

重建 exporter 的数据库连接，例如重启进程。通过连接池时也要更新实际的 PostgreSQL 后端连接。用相同账号新登录目标库后执行 `SHOW pg_stat_statements.track`，应返回 `none`。仅执行 `SET ROLE` 不会加载登录默认值。[角色设置](https://www.postgresql.org/docs/18/sql-alterrole.html)

在数轮抓取前后比较监控账号的累计调用次数。PG9.4+ 可用下列 SQL。原有条目仍可能位居前列，观察调用数是否停止增长，并确认业务查询仍在更新。无需重置实例统计。

```sql
SELECT coalesce(sum(calls), 0) FROM pg_stat_statements(false)
WHERE userid = (SELECT oid FROM pg_catalog.pg_roles WHERE rolname = 'monitor');
```

撤销时，若原先没有角色级设置，执行 `ALTER ROLE monitor RESET pg_stat_statements.track`。否则恢复原值。再次重连后验证。[排查查询指标缺失](/zh/troubleshooting/#pg-query)

### 使用 .pgpass 管理密码 {#manage-passwords-with-pgpass}

把密码从 URL 中拿掉，交给 libpq 的 `.pgpass` 机制：

```bash
# 以运行 exporter 的操作系统用户身份创建
umask 077
printf '%s\n' 'localhost:5432:*:monitor:replace-this-secret' > ~/.pgpass
chmod 600 ~/.pgpass

# URL 中不再携带密码
export PG_EXPORTER_URL='postgres://monitor@localhost:5432/postgres'
```

软件包服务使用 `prometheus` 用户。先用 `getent passwd prometheus` 检查主目录，再把 `.pgpass` 安装到该目录。软件包新建账号的主目录为 `/var/lib/prometheus`，目录与文件的安装命令见[安全指南](/zh/security/#pgpass)。

### 数据库连接 TLS {#tls-for-the-database-connection}

```bash
export PG_EXPORTER_URL='postgres://monitor@db.example.com:5432/postgres?sslmode=verify-full&sslrootcert=/etc/pg_exporter/ca.crt'
```

### HTTP 端口侧的保护 {#protecting-the-http-port}

`/metrics` 之外，`/reload`、`/explain`、`/stat` 属于管理端点：能访问该端口的任何人都可以读取配置与运行态信息、触发重载。如果 exporter 暴露在共享网络中，请通过 `--web.config.file`（[exporter-toolkit web 配置](https://github.com/prometheus/exporter-toolkit/blob/v0.21.0/docs/web-configuration.md)）启用 TLS/Basic Auth，或在防火墙/反向代理层限制来源。

## Systemd 部署（RPM/DEB 包） {#systemd-deployment-rpmdeb-packages}

**从 v1.7.x 升级。** 更新程序时，请同时核对服务实际加载的采集器 YAML。RPM 会为修改过的配置保留新版 `.rpmnew` 文件。DEB 可能要求选择保留哪一份配置，保留本地版本时可在 `.dpkg-dist` 中查看新版。合并采集器改动后重启服务，核对 `/version` 和 `/metrics`。[升级检查](/zh/release/v1.8.0/#upgrade)

软件包服务以 `prometheus` 用户运行 `/usr/bin/pg_exporter`，从 `/etc/pg_exporter.yml` 加载采集器。GitHub 发布的 v1.8.0 DEB 将服务单元安装到 `/lib/systemd/system/`，RPM 使用 `/usr/lib/systemd/system/`。`pigsty-infra` 仓库的 `1.6.1-1PGSTY` 两种包均使用 `/usr/lib/systemd/system/`。执行 `systemctl show -p FragmentPath pg_exporter` 可查看实际加载的单元，详见[软件包文件布局](/zh/install/#file-layout)。

编辑 `/etc/default/pg_exporter`，设置目标 URL 以及 `PG_EXPORTER_INCLUDE_DATABASE` 等环境变量。`--log.level`、`--web.config.file` 等命令行参数通过 `PG_EXPORTER_OPTS` 传给程序。升级软件包时，环境文件与采集器配置的本地修改会保留。

启动并验证服务：

```bash
sudo systemctl enable --now pg_exporter
sudo systemctl status pg_exporter --no-pager
curl -fsS http://127.0.0.1:9630/metrics
sudo journalctl -u pg_exporter -n 50 --no-pager
```

确认指标中有 `pg_up 1`。持续查看日志可运行 `sudo journalctl -u pg_exporter -f`。

| 改动内容 | 执行命令 |
|:---|:---|
| 采集器 YAML | `sudo systemctl reload pg_exporter`（v1.6.1 起）或 [`POST /reload`](/zh/api/#get-reload--post-reload) |
| 二进制、环境文件或连接 URL 密钥 | `sudo systemctl restart pg_exporter` |
| 服务单元或其覆盖配置 | 先执行 `sudo systemctl daemon-reload`，再执行 `sudo systemctl restart pg_exporter` |

## Docker 部署 {#docker-deployment}

将实际数据库连接 URL 写入 `pg_exporter.url`。此例要求数据库证书与 `db.example.com` 匹配，并准备 CA 文件 `ca.crt`：

```text
postgres://monitor:replace-this-secret@db.example.com:5432/postgres?sslmode=verify-full&sslrootcert=/run/secrets/pg-ca.crt
```

限制 URL 文件权限，再将它与 CA 挂载到容器：

```bash
chmod 600 pg_exporter.url
docker run -d \
  --name pg_exporter \
  --restart unless-stopped \
  -p 9630:9630 \
  -v "$PWD/pg_exporter.url:/run/secrets/pg_exporter_url:ro" \
  -v "$PWD/ca.crt:/run/secrets/pg-ca.crt:ro" \
  -e PG_EXPORTER_URL_FILE=/run/secrets/pg_exporter_url \
  pgsty/pg_exporter:{{< download-version >}}
```

Docker Compose:

```yaml
services:
  pg_exporter:
    image: pgsty/pg_exporter:{{< download-version >}}
    restart: unless-stopped
    ports:
      - "9630:9630"
    environment:
      PG_EXPORTER_URL_FILE: /run/secrets/pg_exporter_url
    volumes:
      - ./pg_exporter.url:/run/secrets/pg_exporter_url:ro
      - ./ca.crt:/run/secrets/pg-ca.crt:ro
```

镜像已内置默认采集配置。需要替换时，将自定义文件只读挂载到 `/etc/pg_exporter.yml`。镜像基于 `scratch`，包含系统 CA 证书包与许可证，但没有 shell。公共受信任证书可使用内置根证书；使用私有 CA 且启用 `sslmode=verify-ca` 或 `verify-full` 时，仍需挂载私有 CA 并设置 `sslrootcert`。

检查容器：

```bash
docker logs pg_exporter
curl -fsS http://127.0.0.1:9630/metrics
```

将 9630 端口发布到 Prometheus 可达的地址，并限制网络来源。如果 Prometheus 就在 Docker 宿主机上，使用 `-p 127.0.0.1:9630:9630`。

## Kubernetes 部署 {#kubernetes-deployment}

在 exporter 所在命名空间中，用上述 URL 与 CA 文件创建 Secret：

```bash
kubectl create secret generic pg-exporter-connection \
  --from-file=connection-url=./pg_exporter.url \
  --from-file=pg-ca.crt=./ca.crt
```

将下面的清单保存为 `pg-exporter.yaml`：

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: pg-exporter
spec:
  replicas: 1
  selector:
    matchLabels: { app: pg-exporter }
  template:
    metadata:
      labels: { app: pg-exporter }
    spec:
      containers:
      - name: pg-exporter
        image: pgsty/pg_exporter:{{< download-version >}}
        ports:
        - { name: metrics, containerPort: 9630 }
        env:
        - name: PG_EXPORTER_URL_FILE
          value: /run/secrets/connection-url
        volumeMounts:
        - name: connection
          mountPath: /run/secrets
          readOnly: true
        livenessProbe:
          httpGet: { path: /version, port: metrics }
          initialDelaySeconds: 10
          periodSeconds: 10
        readinessProbe:
          httpGet: { path: /version, port: metrics }
          periodSeconds: 5
        resources:
          requests: { cpu: 100m, memory: 128Mi }
          limits: { cpu: 200m, memory: 256Mi }
      volumes:
      - name: connection
        secret:
          secretName: pg-exporter-connection
---
apiVersion: v1
kind: Service
metadata:
  name: pg-exporter
spec:
  ports:
  - { port: 9630, targetPort: metrics, name: metrics }
  selector: { app: pg-exporter }
```

两个探针都用 `/version` 检查 exporter 是否能响应 HTTP。`/liveness`、`/readiness` 实际上是 `/up` 的别名，反映数据库健康状态。将它们用于此处，会在数据库故障时重启 exporter 或移除 Service 端点，反而失去故障期间需要的指标。

应用清单并检查部署结果：

```bash
kubectl apply -f pg-exporter.yaml
kubectl rollout status deployment/pg-exporter
kubectl logs deployment/pg-exporter
kubectl port-forward service/pg-exporter 9630:9630
```

保持端口转发运行，在另一个终端检查 `/metrics`。按实际采集负载调整资源请求与上限；若启用 HTTP 认证，探针也需要相应凭据。

## 自动发现 {#auto-discovery}

自动发现会将同一 PostgreSQL 实例中的数据库加入监控。可用包含名单限定范围：

```bash
pg_exporter --auto-discovery \
  --exclude-database="template0,template1,postgres" \
  --include-database="app,analytics"
```

URL 指定的数据库始终会被监控。自动发现从 `pg_database` 中选取 `datallowconn` 为真且 `datistemplate` 为假的其他数据库，再应用包含与排除名单。包含名单为空时，所有符合其他条件的库都可入选。两份名单都有的名称会被排除。监控角色需要对每个选中的数据库拥有 `CONNECT` 权限。

每个 PostgreSQL exporter 的连接预算为 `3 + N`，主池最多 3 个，已访问且仍监控的 N 个额外数据库各 1 个。子库数超过 worker 数时，各子库仍可在两次采集之间保留空闲连接。同一实例上共用监控角色的 exporter 需合计预算，并为使用该角色的其他会话留出余量。可用 `--include-database` 或 `--exclude-database` 控制 N。

- 集群级采集器（`tags: [cluster]`）只在主连接上执行一次。
- 数据库级采集器也在发现的数据库上执行。内置采集器用 `datname` 标签区分结果，自定义 SQL 需返回声明的标签列。
- 自 v1.7.0 起，最多同时采集 4 个已发现的数据库。主库每次预检成功都会更新数据库列表。如果主库缺少目录权限或元数据查询超时，导出器沿用上次成功发现的列表继续采集。如果建立网络连接失败或服务器以 `57P03` 拒绝连接，本轮跳过这些数据库。多主机配置要求驱动报告的所有错误都满足此条件。
- `--no-auto-discovery` 将采集范围限定在 URL 指定的数据库。

## 监控 PgBouncer {#monitoring-pgbouncer}

将 URL 的数据库名设为 `pgbouncer` 即可切换到 PgBouncer 模式（以此触发自动检测）：

```bash
PG_EXPORTER_URL='postgres://stats_user@localhost:6432/pgbouncer' \
pg_exporter --namespace=pgbouncer --web.listen-address=:9631
```

在 PgBouncer 中配置该账号的认证，并将其加入 `stats_users`，密码存入 `.pgpass`。此模式运行 PgBouncer 的 `SHOW` 采集器。分别为 PostgreSQL 与 PgBouncer 启动 exporter，使用不同端口。

未指定命名空间时，自监控指标默认使用 `pgbouncer` 前缀。软件包环境文件设置了 `PG_EXPORTER_NAMESPACE=pg`，部署 PgBouncer 服务时应改为 `pgbouncer`。该设置只影响内置自监控指标，不改变 YAML 定义的指标名。

## Prometheus 抓取与告警 {#prometheus-scraping-and-alerting}

### 抓取配置 {#scrape-configuration}

```yaml
scrape_configs:
  - job_name: 'postgresql'
    scrape_interval: 15s
    scrape_timeout: 10s
    static_configs:
      - targets: ['pg-1:9630', 'pg-2:9630', 'pg-3:9630']
```

Kubernetes 服务发现：

```yaml
scrape_configs:
  - job_name: 'postgresql'
    kubernetes_sd_configs:
      - role: pod
    relabel_configs:
      - source_labels: [__meta_kubernetes_pod_label_app]
        regex: pg-exporter
        action: keep
      - source_labels: [__meta_kubernetes_pod_container_port_name]
        regex: metrics
        action: keep
```

可先使用 15 秒抓取间隔与 10 秒超时。采集结果在 `ttl` 到期前可以复用，内置采集器常用 10 秒 TTL。缩短间隔或增加监控库之前，先测量完整抓取的耗时。

### 告警规则 {#alert-rules}

以下示例使用默认的 `pg` 自监控指标命名空间：

```yaml
groups:
  - name: pg_exporter
    rules:
      # 导出器进程失联
      - alert: PgExporterDown
        expr: up{job="postgresql"} == 0
        for: 1m
        labels: { severity: critical }
        annotations:
          summary: "pg_exporter 宕机 ({{ $labels.instance }})"

      # 主目标连接或 fatal 采集器失败
      - alert: PostgreSQLDown
        expr: pg_up{job="postgresql"} == 0
        for: 1m
        labels: { severity: critical }
        annotations:
          summary: "PostgreSQL 抓取失败 ({{ $labels.instance }})"

      # 整体抓取耗时异常（单位：秒）
      - alert: PgExporterSlowScrape
        expr: pg_exporter_scrape_duration{job="postgresql"} > 8
        for: 5m
        labels: { severity: warning }
        annotations:
          summary: "pg_exporter 抓取缓慢 ({{ $labels.instance }})"
```

### 基于角色的流量路由 {#role-based-traffic-routing}

`/primary`、`/replica`、`/read` 等健康检查端点可以直接充当 HAProxy 等负载均衡器的健康检查探针，实现主从读写分离。端点语义与完整的 HAProxy 配置示例见 [API 参考](/zh/api/#traffic-routing)。
