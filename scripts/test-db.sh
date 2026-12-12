#!/usr/bin/env bash
# Runs the test suite against a throwaway Postgres container, then removes it.
# Usage: scripts/test-db.sh [go test args...]   (default: -race ./...)
set -euo pipefail

image=${KEIKUN_TEST_PG_IMAGE:-postgres:17.12-trixie}
name="kei-kun-test-$$-$RANDOM"
password=test

cleanup() { docker rm -f "$name" >/dev/null 2>&1 || true; }
trap cleanup EXIT INT TERM

# max_connections: parallel tests each hold a pool, and the default 100 runs out on many cores.
docker run -d --rm --name "$name" \
	-e POSTGRES_PASSWORD="$password" \
	-p 127.0.0.1::5432 \
	--tmpfs /var/lib/postgresql/data \
	"$image" -c fsync=off -c synchronous_commit=off -c full_page_writes=off -c max_connections=300 >/dev/null

# The image's init run starts a temporary server on the Unix socket only, so a TCP check
# answers only once the real server is up.
port=$(docker port "$name" 5432/tcp | head -n1 | sed 's/.*://')
for i in $(seq 1 60); do
	if docker exec "$name" pg_isready -h 127.0.0.1 -U postgres -q 2>/dev/null; then
		break
	fi
	if [ "$i" = 60 ]; then
		echo "postgres did not become ready" >&2
		docker logs "$name" >&2
		exit 1
	fi
	sleep 0.5
done

export KEIKUN_TEST_DATABASE_URL="postgres://postgres:${password}@127.0.0.1:${port}/postgres?sslmode=disable"
export KEIKUN_TEST_DB_REQUIRED=1
if [ $# -eq 0 ]; then
	set -- -race ./...
fi
go test "$@"
