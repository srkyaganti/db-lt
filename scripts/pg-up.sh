#!/usr/bin/env bash
# Start the Tier L PostgreSQL container, pinned by digest, and wait until it is
# genuinely serving the benchmark database.
set -euo pipefail

cd "$(dirname "$0")/.."
# shellcheck source=../infra/params/images.env
. infra/params/images.env

CONTAINER="${CONTAINER:-dblt-pg}"
PGPORT="${PGPORT:-55432}"
PGUSER="${PGUSER:-dblt}"
PGPASSWORD="${PGPASSWORD:-dblt}"
PGDATABASE="${PGDATABASE:-dblt}"

if [ "$(docker inspect -f '{{.State.Running}}' "$CONTAINER" 2>/dev/null || echo false)" = "true" ]; then
	echo "$CONTAINER already running"
else
	docker rm -f "$CONTAINER" >/dev/null 2>&1 || true
	# shared_preload_libraries is not optional: pg_stat_statements is the
	# SQL-equivalence gate, not diagnostics decoration.
	docker run -d --name "$CONTAINER" \
		-e POSTGRES_USER="$PGUSER" \
		-e POSTGRES_PASSWORD="$PGPASSWORD" \
		-e POSTGRES_DB="$PGDATABASE" \
		-p "${PGPORT}:5432" \
		"$POSTGRES_IMAGE" \
		-c shared_preload_libraries=pg_stat_statements \
		-c max_connections=200 >/dev/null
fi

# Poll a real query rather than pg_isready. During initdb the bootstrap server
# answers on the socket before the real server has restarted with our database,
# so pg_isready reports ready and the next command fails with "database does not
# exist" -- which looks like a migration bug and is not one.
for _ in $(seq 1 60); do
	if docker exec "$CONTAINER" psql -U "$PGUSER" -d "$PGDATABASE" -tAc 'select 1' >/dev/null 2>&1; then
		printf 'postgres ready: %s\n' \
			"$(docker exec "$CONTAINER" psql -U "$PGUSER" -d "$PGDATABASE" -tAc 'select version()' | cut -c1-46)"
		exit 0
	fi
	sleep 1
done

echo "postgres did not become ready within 60s" >&2
docker logs --tail 30 "$CONTAINER" >&2
exit 1
