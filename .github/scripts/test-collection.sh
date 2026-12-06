#!/usr/bin/env bash
# Scrape the bundled collectors as a monitoring role in a disposable cluster.
set -euo pipefail

image=${1:?usage: test-collection.sh IMAGE}
metrics=$(mktemp)
postgres_id=
exporter_id=
cleanup() {
  if [[ -n "$exporter_id" ]]; then docker rm -fv "$exporter_id" >/dev/null; fi
  if [[ -n "$postgres_id" ]]; then docker rm -fv "$postgres_id" >/dev/null; fi
  rm -f "$metrics"
}
trap cleanup EXIT

postgres_id=$(docker run -d --network none -e POSTGRES_HOST_AUTH_METHOD=trust postgres:18-alpine)
sql() { docker exec -i "$postgres_id" psql -Xq -v ON_ERROR_STOP=1 -h 127.0.0.1 -U postgres "$@"; }
scrape() { docker exec "$postgres_id" wget -qO- http://127.0.0.1:9630/metrics >"$metrics"; }
sample() { grep -Fx -- "$1" "$metrics" || { echo "missing sample: $1" >&2; return 1; }; }

for ((i=0; i<60; i++)); do
  if docker exec "$postgres_id" pg_isready -h 127.0.0.1 -U postgres >/dev/null; then break; fi
  sleep 1
done
sql -d postgres <<'SQL'
CREATE ROLE monitor LOGIN IN ROLE pg_monitor;
CREATE DATABASE app;
\connect app
REVOKE SELECT ON pg_catalog.pg_index, pg_catalog.pg_sequence FROM PUBLIC;
-- One table beyond the cap, all tied on pages and index entries read.
DO $$
BEGIN
  FOR i IN 1..257 LOOP
    EXECUTE format('CREATE TABLE t%s (v int)', i);
    EXECUTE format('CREATE INDEX i%s ON t%s (v)', 2*i-1, i);
    EXECUTE format('CREATE INDEX i%s ON t%s (v)', 2*i, i);
  END LOOP;
  FOR i IN 1..129 LOOP
    EXECUTE format('CREATE SEQUENCE s%s', i);
  END LOOP;
END $$;
GRANT USAGE ON SEQUENCE s1 TO monitor;
SELECT setval('s1', 41), setval('s2', 99);
SQL

exporter_id=$(docker run -d --network "container:$postgres_id" "$image" \
  --url 'postgres://monitor@127.0.0.1/postgres?sslmode=disable' --disable-cache -T 2000)
for ((i=0; i<30; i++)); do
  if scrape; then break; fi
  sleep 1
done
sample 'pg_up 1'
diff -u <(seq 1 256) <(sed -n 's/^pg_table_relid{datname="app",relname="public\.t\([0-9]*\)"} .*/\1/p' "$metrics" | sort -n)
diff -u <(seq 1 512) <(sed -n 's/^pg_index_relpages{datname="app",idxname="public\.i\([0-9]*\)",.*/\1/p' "$metrics" | sort -n)
diff -u <(seq 1 128) <(sed -n 's/^pg_seq_last_value{datname="app",seqname="public\.s\([0-9]*\)"} .*/\1/p' "$metrics" | sort -n)
for query in pg_table pg_index pg_seq; do
  sample "pg_exporter_query_scrape_error_count{datname=\"app\",query=\"$query\"} 0"
done
sample 'pg_seq_last_value{datname="app",seqname="public.s1"} 41'
sample 'pg_seq_last_value{datname="app",seqname="public.s2"} NaN'
grep -E '^pg_seq_blks_hit\{datname="app",seqname="public\.s2"\} [0-9]' "$metrics"

# Make the main database's metadata precheck fail. A new value proves a fresh child scrape.
sql -d postgres -c 'REVOKE SELECT ON pg_catalog.pg_extension FROM PUBLIC'
sql -d postgres -c 'CREATE DATABASE later'
sql -d app -c "SELECT nextval('s1')"
scrape
sample 'pg_up 0'
sample 'pg_seq_last_value{datname="app",seqname="public.s1"} 42'

sql -d postgres -c 'GRANT SELECT ON pg_catalog.pg_extension TO PUBLIC'
scrape
sample 'pg_up 1'
sample 'pg_seq_last_value{datname="app",seqname="public.s1"} 42'
sample 'pg_exporter_server_scrape_total_count{datname="later"} 1'
