---
title: "Quick Start"
linkTitle: "Quick Start"
description: "Install PG Exporter, connect to PostgreSQL, and verify your first Prometheus scrape"
weight: 20
icon: fa-solid fa-rocket
categories: [Reference]
search_keywords: [quick start, install, monitoring user, pg_monitor, pg_up, scrape, Prometheus, explain, stat]
search_boost: 1.5
---

This walkthrough uses a Linux amd64 host running PostgreSQL 10 or later. You need sudo access and a PostgreSQL administrator account.
If [Pigsty already manages the exporter](/deploy/#pigsty), go straight to [checking its metrics](#output) on the configured port (default `9630`).
You can also view the metrics in the [PGSQL Exporter dashboard](https://pigsty.io/docs/pgsql/dashboard/instance/pgsql-exporter/).

## Install PG Exporter {#install}

Download the Linux archive, verify its checksum, and install the binary and collector configuration. For other platforms, packages, or Docker, use the [download page](/download/).

```bash {copy="all"}
VERSION={{< download-version >}}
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

The checksum check should print `OK`. The version banner should start with `pg_exporter v{{< download-version >}}` and identify the platform as `linux/amd64`.

## Create a monitoring user {#create-monitoring-user}

Connect as the PostgreSQL administrator with `sudo -u postgres psql -d postgres`. Replace `change-me` with your own password.

```sql
CREATE USER monitor WITH PASSWORD 'change-me';
GRANT pg_monitor TO monitor;
```

On PostgreSQL 10–13, grant access to the subscription OID in the main connection database (`postgres` in this example).
This grant exposes only the OID column. PostgreSQL 14 and later already grants the required access under the default catalog permissions.

```sql
GRANT SELECT (oid) ON pg_catalog.pg_subscription TO monitor;
```

Type `\q` to return to the shell.

## Run and verify {#run-and-verify}

Use the same password in the connection URL. Percent-encode reserved characters in the password, such as `%23` for `#`.
Run the exporter in the foreground and bind its HTTP endpoint to localhost.

```bash {copy="all"}
export PG_EXPORTER_URL='postgres://monitor:change-me@127.0.0.1:5432/postgres?sslmode=disable'
pg_exporter --config=/etc/pg_exporter.yml --web.listen-address=127.0.0.1:9630
```

### Check the metrics {#output}

In another terminal, request the metrics endpoint.

```bash
curl -fsS http://127.0.0.1:9630/metrics | grep -E '^pg_(up|version|in_recovery)[ {]'
```

A successful scrape of a PostgreSQL 17.0 primary includes these samples. On a standby, `pg_in_recovery` is `1`.

```prometheus
pg_in_recovery 0
pg_up 1
pg_version 170000
```

## Add the Prometheus target {#hook-into-prometheus}

Add a job to `scrape_configs` in `prometheus.yml`. This example runs Prometheus on the same host. For a remote Prometheus server, [configure a reachable address](/deploy/#prometheus-scraping-and-alerting).

```yaml {title="prometheus.yml" copy="all"}
scrape_configs:
  - job_name: 'postgresql'
    scrape_interval: 15s
    static_configs:
      - targets: ['127.0.0.1:9630']
```

Reload Prometheus and open **Status → Targets**. **UP** confirms that Prometheus can scrape the endpoint.
Query `pg_up{job="postgresql"}`. A value of `1` confirms the main database scrape completed without a fatal error.

## Troubleshooting {#troubleshoot}

- **`pg_up` is `0`.** Check the exporter log for a connection or collector error. Verify the host, port, database, credentials, and `pg_hba.conf`.
- **A metric is missing.** Open [`/explain`](/api/#get-explain) to see which collectors matched the database version and tags. Check `/stat` for query error and metric counts, then read the exporter log for details.

## Next steps {#next}

See [Production deployment](/deploy/) to run a service, [Security](/security/) for passwords and TLS, or [Configuration](/config/) to add your own queries. The [live dashboard](https://demo.pigsty.io/ui/d/pgsql-exporter) shows scrape times and query errors.
