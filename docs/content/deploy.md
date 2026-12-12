---
title: "Production Deployment"
linkTitle: "Deployment"
description: "Deploy PG Exporter with Pigsty, systemd, Docker, or Kubernetes to monitor local or remote databases"
weight: 50
icon: fa-solid fa-boxes-packing
categories: [Reference]
---

Run one exporter process per PostgreSQL or PgBouncer instance. Where you run it depends on how you access the database host.

- **Pigsty PGSQL node.** Manage the [exporter services](#pigsty) in the Pigsty inventory. For an existing cluster where you have SSH access and sudo, prepare the monitoring role and apply the [monitoring tasks for existing clusters](https://pigsty.io/docs/pgsql/monitor/#monitor-existing-cluster).
- **Standalone service.** [Install PG Exporter](/install/) and create a [monitoring role](#create-the-monitoring-user). Use [systemd](#systemd-deployment-rpmdeb-packages) on the database host, or run the exporter with [Docker](#docker-deployment) or [Kubernetes](#kubernetes-deployment).
- **Remote PostgreSQL or RDS.** With only a database login, run the exporter on a monitoring host that can reach the database and connect over [TLS](#tls-for-the-database-connection). Host and PgBouncer metrics require separate access to those components. For Pigsty, follow [Monitor RDS](https://pigsty.io/docs/pgsql/monitor/#monitor-rds).

## Pigsty {#pigsty}

Pigsty v4.6.0 ships PG Exporter v1.6.1. The PGSQL playbook starts the services enabled in the inventory. Both use the same `pg_exporter` binary and run as the database OS account (`pg_dbsu`, default `postgres`). [Pigsty v4.6.0 release notes](https://pigsty.io/docs/about/release/#v460) · [PGSQL playbook](https://pigsty.io/docs/pgsql/playbook/#pgsqlyml)

| Setting | PostgreSQL | PgBouncer |
|:---|:---|:---|
| systemd service | `pg_exporter` | `pgbouncer_exporter` |
| Enable when | `pg_exporter_enabled` | Both `pgbouncer_enabled` and `pgbouncer_exporter_enabled` |
| Listen port | `pg_exporter_port` (9630) | `pgbouncer_exporter_port` (9631) |
| Collector file | `/etc/pg_exporter.yml` | `/etc/pgbouncer_exporter.yml` |
| Environment file | `/etc/default/pg_exporter` | `/etc/default/pgbouncer_exporter` |
| Target URL override | `pg_exporter_url` | `pgbouncer_exporter_url` |
{.full-width}

By default, Pigsty connects through the local Unix socket using `pg_monitor_username` and `pg_monitor_password`. It writes the connection URL to the service's environment file with mode `0600`. Set `pg_exporter_config` to select the PostgreSQL collector template and `pg_exporter_cache_ttls` to change its four TTLs (1, 10, 60, and 300 seconds). Edit the [PG_MONITOR parameters](https://pigsty.io/docs/pgsql/param/#pg_monitor) in the inventory and apply them to your cluster.

```bash
./pgsql.yml -l pg-meta -t pg_exporter,pgbouncer_exporter
./pgsql.yml -l pg-meta -t add_metrics    # refresh scrape targets after a port change
```

The VictoriaMetrics `pgsql` job discovers enabled endpoints from the files that `add_metrics` writes under `/infra/targets/pgsql/` on the INFRA nodes. Each target carries the `cls`, `ins`, and `ip` labels. When `grafana_enabled` and `pg_provision` are enabled, `add_ds` registers eligible databases as PostgreSQL data sources in Grafana. The exporter's own [auto-discovery](#auto-discovery) selects databases within one instance.

For remote instances, define one `pg_exporters` entry per instance on an INFRA node, using a free local port as the key. For a cluster named `pg-rds`, run `bin/pgmon-add pg-rds`. It calls `pgsql-monitor.yml` to start an exporter for each target as `prometheus`. The `pgrds` job scrapes those ports on the INFRA node.

## Process Settings {#process-settings}

The [command reference](/cmd/) lists process settings. [Collector YAML](/config/) defines the SQL and metrics. This foreground example uses `.pgpass` for the database password.

```bash
pg_exporter \
  --url='postgres://monitor@localhost:5432/postgres' \
  --config=/etc/pg_exporter.yml \
  --web.listen-address=:9630 \
  --log.level=info
```

Auto-discovery is enabled by default. Startup attempts a database precheck before opening the HTTP listener. If the check fails, the exporter logs the error and starts serving HTTP. `--fail-fast` makes that initial failure terminate the process.

### Connection URL Sources {#connection-url-sources}

Set the target with `--url` or `PG_EXPORTER_URL`, or read a secret file through `PG_EXPORTER_URL_FILE`. See the command reference for the complete [precedence rules](/cmd/#target-and-configuration-precedence). A URL without `sslmode` uses `disable`; set it explicitly for remote TLS connections.

To use a URL file, clear `PG_EXPORTER_URL` and `PGURL`, and omit `--url`. For a packaged service, also remove the default `PG_EXPORTER_URL` line from `/etc/default/pg_exporter`. The exporter reads the URL file at startup. After rotating it, restart the service or recreate the container. For the Kubernetes example below, update the Secret and run `kubectl rollout restart deployment/pg-exporter`.

## Monitoring User and Credentials {#monitoring-user-and-credentials}

### Create the Monitoring User {#create-the-monitoring-user}

```sql
CREATE ROLE monitor WITH LOGIN PASSWORD 'replace-this-secret' CONNECTION LIMIT 10;
GRANT pg_monitor TO monitor;   -- PostgreSQL 10+
```

On PostgreSQL 10–13, also grant `SELECT (oid)` on `pg_catalog.pg_subscription` in the exporter’s main database for the bundled subscription collector. PostgreSQL 14+ grants the required access by default. Grant `CONNECT` on each monitored database. Size the role’s connection limit for every exporter using it on the same instance. [Database permissions](/security/#use-a-dedicated-database-role)

### Keep monitoring SQL out of the top 128 {#monitoring-sql}

`pg_query` ranks statements by call count across the instance. Each discovered database runs monitoring queries that can crowd out application queries. Keep tracking enabled if you need to measure that overhead. For a **dedicated exporter login**, an administrator can instead disable tracking for new sessions of that role. The login can still read [existing query statistics](/compatibility/#pg-stat-statements).

Check the actual PostgreSQL login and record any previous role setting. The example uses `monitor`. Leave shared application logins, the `pg_monitor` group and the global setting alone.

```sql
ALTER ROLE monitor SET pg_stat_statements.track = 'none';
```

Reconnect the exporter, for example by restarting the process. If using a pooler, recycle the actual PostgreSQL server connections too. Log in to the target database again with the same account and check that `SHOW pg_stat_statements.track` returns `none`. Running `SET ROLE` alone does not apply login defaults. [Role settings](https://www.postgresql.org/docs/18/sql-alterrole.html)

Compare cumulative calls for that login before and after several scrapes. On PG9.4+ use the query below. Old entries may still rank highly. Verify that their calls stop increasing while application counts continue to grow. There is no need to reset instance statistics.

```sql
SELECT coalesce(sum(calls), 0) FROM pg_stat_statements(false)
WHERE userid = (SELECT oid FROM pg_catalog.pg_roles WHERE rolname = 'monitor');
```

To undo the change, run `ALTER ROLE monitor RESET pg_stat_statements.track` if there was no previous role setting. Otherwise restore the previous value. Reconnect and verify again. [Troubleshoot missing query metrics](/troubleshooting/#pg-query)

### Manage Passwords with .pgpass {#manage-passwords-with-pgpass}

Take the password out of the URL and let libpq's `.pgpass` provide it:

```bash
# Create as the OS user that runs the exporter
umask 077
printf '%s\n' 'localhost:5432:*:monitor:replace-this-secret' > ~/.pgpass
chmod 600 ~/.pgpass

# URL without password
export PG_EXPORTER_URL='postgres://monitor@localhost:5432/postgres'
```

The package runs the service as `prometheus`. Check its home with `getent passwd prometheus` and install `.pgpass` there. Newly created package accounts use `/var/lib/prometheus`; [Security](/security/#pgpass) gives the directory and file installation commands.

### TLS for the Database Connection {#tls-for-the-database-connection}

```bash
export PG_EXPORTER_URL='postgres://monitor@db.example.com:5432/postgres?sslmode=verify-full&sslrootcert=/etc/pg_exporter/ca.crt'
```

### Protecting the HTTP Port {#protecting-the-http-port}

Beyond `/metrics`, the `/reload`, `/explain`, and `/stat` management endpoints let anyone with port access read configuration and runtime state, or trigger reloads. If the exporter is reachable from a shared network, enable TLS / Basic Auth via `--web.config.file` ([exporter-toolkit web configuration](https://github.com/prometheus/exporter-toolkit/blob/v0.21.0/docs/web-configuration.md)), or restrict access at the firewall / reverse-proxy layer.

## Systemd Deployment (RPM/DEB packages) {#systemd-deployment-rpmdeb-packages}

**Upgrading from v1.7.x.** Check which collector YAML the service loads. For a modified file, RPM can leave the new definitions in `.rpmnew`. Debian can prompt you to choose a version. If you keep the local file, check `.dpkg-dist`. Merge the collector changes, restart the service, and check `/version` and `/metrics`. [Upgrade checks](/release/v1.8.0/#upgrade)

The packaged service runs `/usr/bin/pg_exporter` as `prometheus` and loads collectors from `/etc/pg_exporter.yml`. In the v1.8.0 GitHub release, the DEB installs the unit under `/lib/systemd/system/` and the RPM uses `/usr/lib/systemd/system/`. The `1.6.1-1PGSTY` packages in `pigsty-infra` use `/usr/lib/systemd/system/` for both formats. Run `systemctl show -p FragmentPath pg_exporter` to find the loaded unit. See the [package file layout](/install/#file-layout).

Edit `/etc/default/pg_exporter` to set the target URL and any environment settings, such as `PG_EXPORTER_INCLUDE_DATABASE`. The unit passes `PG_EXPORTER_OPTS` to the binary for command-line flags such as `--log.level` and `--web.config.file`. Package upgrades preserve local edits to the environment and collector files.

Start and verify the service:

```bash
sudo systemctl enable --now pg_exporter
sudo systemctl status pg_exporter --no-pager
curl -fsS http://127.0.0.1:9630/metrics
sudo journalctl -u pg_exporter -n 50 --no-pager
```

Check that the metrics include `pg_up 1`. To follow new log entries, run `sudo journalctl -u pg_exporter -f`.

| What changed | Command |
|:---|:---|
| Collector YAML | `sudo systemctl reload pg_exporter` (since v1.6.1) or [`POST /reload`](/api/#get-reload--post-reload) |
| Binary, environment file, or connection URL secret | `sudo systemctl restart pg_exporter` |
| Unit or drop-in | `sudo systemctl daemon-reload`, then `sudo systemctl restart pg_exporter` |

## Docker Deployment {#docker-deployment}

Create `pg_exporter.url` with your database connection URL. This example expects a TLS certificate for `db.example.com` and a CA file named `ca.crt`:

```text
postgres://monitor:replace-this-secret@db.example.com:5432/postgres?sslmode=verify-full&sslrootcert=/run/secrets/pg-ca.crt
```

Keep the URL file private, then mount it and the CA into the container:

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

The image includes the default collector configuration. To replace it, add a read-only mount at `/etc/pg_exporter.yml`. The `scratch` image includes the system CA bundle and license, but no shell. Publicly trusted certificates can use the bundled roots; mount your private CA and set `sslrootcert` when using a private PKI with `sslmode=verify-ca` or `verify-full`.

Check the running container:

```bash
docker logs pg_exporter
curl -fsS http://127.0.0.1:9630/metrics
```

Publish port 9630 on an address reachable by Prometheus and restrict its network access. If Prometheus runs on the Docker host, use `-p 127.0.0.1:9630:9630`.

## Kubernetes Deployment {#kubernetes-deployment}

Create a Secret from the URL and CA files above, in the namespace where the exporter will run:

```bash
kubectl create secret generic pg-exporter-connection \
  --from-file=connection-url=./pg_exporter.url \
  --from-file=pg-ca.crt=./ca.crt
```

Save this manifest as `pg-exporter.yaml`:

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

Both probes use `/version` to check that the exporter can serve HTTP. `/liveness` and `/readiness` are aliases of `/up`: they report database health. Using them here would restart the exporter or remove its Service endpoint during a database outage, when its metrics are most useful.

Apply the manifest and check the rollout:

```bash
kubectl apply -f pg-exporter.yaml
kubectl rollout status deployment/pg-exporter
kubectl logs deployment/pg-exporter
kubectl port-forward service/pg-exporter 9630:9630
```

While port forwarding runs, check `/metrics` from another terminal. Adjust the resource requests and limits after measuring your collector workload. If HTTP authentication is enabled, configure the probes to authenticate as well.

## Auto-Discovery {#auto-discovery}

Auto-discovery adds eligible databases from the same PostgreSQL instance. Use an include list to limit it to selected databases:

```bash
pg_exporter --auto-discovery \
  --exclude-database="template0,template1,postgres" \
  --include-database="app,analytics"
```

The URL database is always monitored. Discovery considers other databases with `datallowconn` set and `datistemplate` clear in `pg_database`, then applies the include and exclude lists. An empty include list accepts all otherwise eligible databases. Exclusion wins if a name is in both lists. The monitoring role needs `CONNECT` on each selected database.

Budget `3 + N` connections per PostgreSQL exporter. The main pool can use three, and each of the N additional databases visited and still monitored can use one. A child can keep its connection idle between scrapes even with more children than workers. For a limited monitoring role, sum these budgets on the same instance and leave room for any other sessions using the role. Use `--include-database` or `--exclude-database` to control N.

- Cluster-level collectors (`tags: [cluster]`) run once on the main connection.
- Database-level collectors also run on discovered databases. Bundled collectors use `datname` labels to identify results. Custom SQL must supply its declared labels.
- Since v1.7.0, up to four discovered databases collect concurrently. Each successful main precheck updates the database list. If the main precheck lacks catalog access or its query times out, collection continues using the last successful list. A failed dial or a server refusing connections with `57P03` skips the discovered databases for that pass. With multiple hosts, all reported failures must meet this condition.
- `--no-auto-discovery` restricts collection to the URL database.

## Monitoring PgBouncer {#monitoring-pgbouncer}

Set the database name in the URL to `pgbouncer` to switch to PgBouncer mode (this is what triggers the detection):

```bash
PG_EXPORTER_URL='postgres://stats_user@localhost:6432/pgbouncer' \
pg_exporter --namespace=pgbouncer --web.listen-address=:9631
```

Supply this account through PgBouncer authentication and add it to `stats_users`. Store its password in `.pgpass`. In this mode, the exporter runs the PgBouncer `SHOW` collectors. Run separate exporter processes for PostgreSQL and PgBouncer, with separate ports.

The default self-metric namespace is `pgbouncer` when no namespace is set. The package environment file sets `PG_EXPORTER_NAMESPACE=pg`; change it to `pgbouncer` for a packaged PgBouncer service. This setting affects built-in self-metrics, not YAML-defined metric names.

## Prometheus Scraping and Alerting {#prometheus-scraping-and-alerting}

### Scrape Configuration {#scrape-configuration}

```yaml
scrape_configs:
  - job_name: 'postgresql'
    scrape_interval: 15s
    scrape_timeout: 10s
    static_configs:
      - targets: ['pg-1:9630', 'pg-2:9630', 'pg-3:9630']
```

Kubernetes service discovery:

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

Start with a 15-second interval and a 10-second scrape timeout. A collector result can be reused until its `ttl` expires; many bundled collectors use 10 seconds. Measure total scrape duration before reducing the interval or increasing the number of databases.

### Alert Rules {#alert-rules}

These examples use the default `pg` self-metric namespace:

```yaml
groups:
  - name: pg_exporter
    rules:
      # Exporter process unreachable
      - alert: PgExporterDown
        expr: up{job="postgresql"} == 0
        for: 1m
        labels: { severity: critical }
        annotations:
          summary: "pg_exporter down ({{ $labels.instance }})"

      # Main target connection or a fatal collector failed
      - alert: PostgreSQLDown
        expr: pg_up{job="postgresql"} == 0
        for: 1m
        labels: { severity: critical }
        annotations:
          summary: "PostgreSQL scrape failed ({{ $labels.instance }})"

      # Overall scrape duration abnormal (unit: seconds)
      - alert: PgExporterSlowScrape
        expr: pg_exporter_scrape_duration{job="postgresql"} > 8
        for: 5m
        labels: { severity: warning }
        annotations:
          summary: "pg_exporter slow scrape ({{ $labels.instance }})"
```

### Role-Based Traffic Routing {#role-based-traffic-routing}

The `/primary`, `/replica`, and `/read` health-check endpoints can serve directly as health probes for HAProxy and similar load balancers, enabling primary/replica read-write splitting. Endpoint semantics and a complete HAProxy example are in the [API Reference](/api/#traffic-routing).
