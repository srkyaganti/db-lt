#!/usr/bin/env bash
# Apply or unwind every migration, in order. Usage: migrate.sh up|down
set -euo pipefail

cd "$(dirname "$0")/.."

CONTAINER="${CONTAINER:-dblt-pg}"
PGUSER="${PGUSER:-dblt}"
PGDATABASE="${PGDATABASE:-dblt}"
direction="${1:-up}"

case "$direction" in
	up)   files=$(ls migrations/*.up.sql | sort) ;;
	down) files=$(ls migrations/*.down.sql | sort -r) ;;
	*) echo "usage: $0 up|down" >&2; exit 2 ;;
esac

for f in $files; do
	printf '%-42s' "$(basename "$f")"
	docker exec -i "$CONTAINER" psql -U "$PGUSER" -d "$PGDATABASE" -v ON_ERROR_STOP=1 -q < "$f"
	echo ' ok'
done
