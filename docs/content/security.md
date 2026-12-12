---
title: "Security"
linkTitle: "Security"
description: "Least-privilege database access, secret handling, TLS, HTTP authentication, and network exposure"
weight: 60
icon: fa-solid fa-shield-halved
categories: [Guide]
---

Configure database access and HTTP access separately. Use a dedicated monitoring role for SQL, protect its credentials, and restrict the HTTP listener to monitoring clients.

## Access to Protect {#access-to-protect}

| Access | What it permits or reveals | Control |
|:---|:---|:---|
| PostgreSQL connection | Read monitoring views and execute collector SQL | Dedicated login, `pg_monitor`, `pg_hba.conf`, TLS |
| Target URL | Contains host, user, and often a password | `.pgpass`, secret file, file permissions, secret manager |
| `/metrics` | Reveals topology, object names, workload, and capacity | Private network, firewall, TLS/auth |
| `/explain` and `/stat` | Reveal collector definitions, selected branches, timing, and errors | Restrict or authenticate HTTP access |
| `/reload` | Reloads collector configuration | Restrict or authenticate HTTP access |
| Collector SQL | Consumes database resources and may expose labels | Query review, least privilege, timeout, TTL, cardinality review |
{.full-width .wide .expand}

## Use a Dedicated Database Role {#use-a-dedicated-database-role}

For PostgreSQL 10+, start with a login that inherits the built-in `pg_monitor` role:

```sql
CREATE ROLE monitor
  WITH LOGIN
       PASSWORD 'replace-this-secret'
       CONNECTION LIMIT 10;

GRANT pg_monitor TO monitor;
```

In v1.7.1, the monitoring role reads `datname` and `oid` from `pg_catalog.pg_database` on every PostgreSQL target. Standard catalog permissions allow this. If you restrict catalog access by column, grant any missing column in each monitored database. For example, a role already allowed to read `datname` can use `GRANT SELECT (oid) ON pg_catalog.pg_database TO monitor;`. The primary connection also reads `datallowconn` and `datistemplate` to list databases. [Same-name database replacement](/design/target-state-contracts/#database-replacement)

On PostgreSQL 10–13, the bundled subscription collector (since v1.5.0) also needs this column grant in the exporter’s **main connection database**, not merely in the databases owning subscriptions:

```sql
GRANT SELECT (oid) ON pg_catalog.pg_subscription TO monitor;
```

It does not expose `subconninfo`. PostgreSQL 14+ needs no extra grant under the standard catalog ACLs. See [subscription identity and receiver states](/collectors/#subscription-identity-and-receiver-states) for the upgrade contract.

Grant `CONNECT` on each monitored database if your cluster has revoked it from `PUBLIC`. Grant access to optional views, functions, and schemas as needed; the exporter does not require a superuser. Since v1.7.0, `pg_table`, `pg_index`, and `pg_seq` query PostgreSQL statistics views rather than `pg_index` or `pg_sequence` directly, and sequences without `USAGE` or `SELECT` privilege report `pg_seq_last_value` as `NaN` while retaining I/O counters.

A PostgreSQL exporter can hold `3 + N` connections in steady state. Its main pool can hold three, and each of N additional databases visited and still monitored can hold one. This includes idle connections. With six child databases, budget nine slots for that process. Sum the budgets of exporters using the same role on the same instance, and include other sessions using that account. Limit the database scope with `--include-database` or `--exclude-database`. A PgBouncer admin exporter uses a separate two-slot pool on its admin endpoint.

For PgBouncer, add the monitoring account to `stats_users` and connect to the `pgbouncer` admin database. The bundled collectors use `SHOW` commands and do not need `admin_users` privileges.

## Keep Passwords Out of Process Arguments {#keep-passwords-out-of-process-arguments}

Command arguments may be visible in process listings. Prefer one of these patterns:

### `.pgpass` {#pgpass}

First save the password in `./pgpass`:

```bash
umask 077
printf '%s\n' 'db.example.com:5432:*:monitor:replace-this-secret' > ./pgpass
```

For a foreground process, install the file in your home directory:

```bash
install -m 0600 ./pgpass ~/.pgpass
export PG_EXPORTER_URL='postgres://monitor@db.example.com:5432/postgres?sslmode=verify-full'
```

RPM/DEB services run as `prometheus`. The package creates new accounts with HOME `/var/lib/prometheus`; it leaves existing accounts unchanged and does not create the home directory. Check `getent passwd prometheus`, then install the password file in that account's home. For the package default:

```bash
sudo install -d -o prometheus -g prometheus -m 0750 /var/lib/prometheus
sudo install -o prometheus -g prometheus -m 0600 ./pgpass /var/lib/prometheus/.pgpass
```

### Secret file {#secret-file}

`PG_EXPORTER_URL_FILE` is convenient for systemd credentials, Docker/Kubernetes Secret mounts, and other file-based secret delivery:

```bash
unset PG_EXPORTER_URL PGURL
export PG_EXPORTER_URL_FILE=/run/secrets/pg_exporter_url
pg_exporter --config=/etc/pg_exporter.yml
```

The file must contain one connection URL and be readable by the runtime user. Surrounding whitespace is removed. When this source is selected, an unreadable file stops startup. Clear higher-priority URL settings first; for the packaged service, remove `PG_EXPORTER_URL` from `/etc/default/pg_exporter`.

Logs mask passwords in valid URLs and the values of `password=` and `sslpassword=` parameters. Malformed-URL diagnostics omit the original connection string. Keep the source file restricted to the service account and its administrator.

Malformed URLs and invalid query escaping stop startup. Decoded query parameter names must be nonempty and contain neither Unicode whitespace nor `=`. Diagnostics use fixed text without the connection string or offending name. Rejecting these inputs prevents explicit TLS settings from being silently dropped during URL normalization. When `PG_EXPORTER_URL_FILE` is selected, empty or whitespace-only contents are also rejected; this check concerns the connection URL file, not TLS private-key files.

## Secure the Database Connection {#secure-the-database-connection}

If the URL omits `sslmode`, pg_exporter adds `sslmode=disable`. For a database connection across a network, set the TLS mode and CA path explicitly:

```bash
export PG_EXPORTER_URL='postgres://monitor@db.example.com:5432/postgres?sslmode=verify-full&sslrootcert=/etc/pg_exporter/ca.crt'
```

`verify-full` checks both the certificate chain and the hostname. Use a hostname listed in the server certificate. `require` encrypts the connection but does not check the hostname.

The `scratch` image includes the system CA bundle and license, but no shell. Publicly trusted certificates can use the bundled roots; mount your private CA and set `sslrootcert` when using a private PKI with `sslmode=verify-ca` or `verify-full`.

## Minimize HTTP Exposure {#minimize-http-exposure}

If Prometheus runs on the same host, bind only to loopback:

```bash
pg_exporter --web.listen-address=127.0.0.1:9630
```

For remote scraping, allow only monitoring networks at the firewall or service-mesh layer. The same listener serves metrics and management endpoints.

### TLS and Basic Auth {#tls-and-basic-auth}

`--web.config.file` uses the Prometheus exporter-toolkit format and is re-read on every HTTP request. A minimal example:

```yaml
tls_server_config:
  cert_file: /etc/pg_exporter/web.crt
  key_file: /etc/pg_exporter/web.key
  min_version: TLS12

basic_auth_users:
  prometheus: "$2y$10$replace_with_a_bcrypt_hash"
```

```bash
pg_exporter --web.config.file=/etc/pg_exporter/web.yml
```

Generate a bcrypt hash without placing the cleartext password in the file, for example with `htpasswd -nBC 10 prometheus`. See the authoritative [exporter-toolkit web configuration](https://github.com/prometheus/exporter-toolkit/blob/v0.21.0/docs/web-configuration.md) for mTLS, headers, and rate limiting (since v1.7.0, `rate_limit` edits apply on the next HTTP request).

With Basic Auth enabled, configure the Prometheus scrape job accordingly:

```yaml
scrape_configs:
  - job_name: postgresql
    scheme: https
    basic_auth:
      username: prometheus
      password_file: /etc/prometheus/secrets/pg_exporter_password
    tls_config:
      ca_file: /etc/prometheus/ca/pg_exporter-ca.crt
    static_configs:
      - targets: ['db.example.com:9630']
```

## Protect Configuration Files {#protect-configuration-files}

On Linux, preserve the permissions set by your package. GitHub v1.7.2 packages install both `/etc/pg_exporter.yml` and `/etc/default/pg_exporter` as `0700 prometheus:prometheus`. The `1.6.1-1PGSTY` packages use `0640` for both, with `root:prometheus` for the collector YAML and `root:root` for the environment file read by systemd. Keep the database password in a password or credentials file. [Package file locations](/install/#file-layout)

On PG13+, the default `pg_meta_info` metric includes the value of `primary_conninfo` as a label. Keep the replication password in a passfile readable by PostgreSQL’s operating-system account. To omit the connection setting from metrics, set the `primary_conninfo` column to `usage: DISCARD` in the active `pg_meta` branch and reload the YAML. This changes the metric’s label set. [Tagged collector definition](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/config/0120-pg_meta.yml)

**Unreleased changes after v1.7.2.** The updated YAML preserves the label key and selects a constant `N/A` without reading the connection string. An existing configuration keeps exporting its original SQL result after a binary upgrade. To keep the key, replace the expression with `'N/A' AS primary_conninfo` in the active branch and reload. A changed label value creates a new series. Historical samples retain the old value. Rotate any password previously exposed.

Review custom labels before deployment. Database names, customer identifiers, tenant names, and SQL fingerprints can reach remote storage, alerts, and dashboards as Prometheus labels.

## Verify Access {#verify-access}

After starting the exporter, test the authenticated endpoint from the Prometheus host:

```bash
curl --cacert /etc/prometheus/ca/pg_exporter-ca.crt \
  --user prometheus https://db.example.com:9630/metrics
```

`curl` prompts for the HTTP password. Confirm that the certificate is accepted, the response contains `pg_up 1`, and the Prometheus target is up. A request without credentials should return `401` when Basic Auth is enabled.

See [Production Deployment](/deploy/) for service examples and [Troubleshooting](/troubleshooting/) for connection and collector errors.

## Toolchain security updates {#toolchain-security-updates}

v1.7.2 embeds the Go 1.27.5 runtime in the exporter binary. Its module manifest pins `x/crypto` v0.60.0 and `x/net` v0.64.0. To upgrade from v1.7.1, install the rebuilt binary, package or image and keep your existing collector configuration. [v1.7.2 release notes](/release/v1.7.2/)

v1.6.1 uses Go 1.27.4 and refreshed modules, including `x/net` 0.62.0; v1.7.0 builds with Go 1.27.4 and updates `x/net` to 0.63.0, `x/crypto` to 0.59.0, `exporter-toolkit` to 0.21.0, and `prometheus/common` to 0.74.0. Both retain the security fixes documented for v1.5.0. The [release security notes](/release/v1.5.0/#security-updates) list the fixed CVEs and distinguish static symbol/package matches from unimported module advisories.
