# Legacy Config Bundle (for PG 9.1 - 9.6)

This directory contains the **legacy pg_exporter config bundle** for **PostgreSQL 9.1 - 9.6** (EOL).

- `pg_exporter.yml`: merged legacy config (ready to use)
- `config/`: separated collector definitions (source of truth)

The legacy bundle ships in the source tree. Binary archives and RPM/DEB packages omit it. Use the matching release tag for a reproducible installation.

Since v1.7.1, PostgreSQL 9.1 standbys report `NaN` for `pg_db_age` and `pg_table_age` while retaining other database and table statistics. Non-superusers see `NaN` for `pg_is_wal_replay_paused` on 9.1–9.3 standbys. The 9.6 branch uses the PostgreSQL 9.6 column names for `pg_control_recovery()`.

The v1.8.0 bundle reports `pg_lag` as `NaN` on 9.1–9.5 standbys because these servers lack WAL receiver statistics. On 9.6, ordinary monitoring roles also get `NaN` because PostgreSQL hides the state. Receive and replay positions remain available. [Standby lag](../docs/content/collectors.md#replica-lag)

Download the maintained bundle independently of the exporter binary:

```bash
curl -fSL https://raw.githubusercontent.com/pgsty/pg_exporter/v1.8.0/legacy/pg_exporter.yml -o pg_exporter-legacy.yml
pg_exporter --config=pg_exporter-legacy.yml --url='postgres://monitor@localhost:5432/postgres'
```

## Generate / Update

From the repository root:

```bash
make conf9
```

## Usage

Use the merged legacy config file:

```bash
PG_EXPORTER_CONFIG=legacy/pg_exporter.yml \
PG_EXPORTER_URL='postgres://user:pass@host:5432/postgres' \
pg_exporter --auto-discovery --exclude-database=template0,template1
```

Or load separated collectors directly (directory mode):

```bash
PG_EXPORTER_CONFIG=legacy/config \
PG_EXPORTER_URL='postgres://user:pass@host:5432/postgres' \
pg_exporter --auto-discovery --exclude-database=template0,template1
```

## Notes

- PostgreSQL **9.0 is not supported**.
- For PostgreSQL **10+**, use the default config in repo root: `pg_exporter.yml`.
