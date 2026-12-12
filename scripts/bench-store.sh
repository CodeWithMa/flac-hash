#!/usr/bin/env bash
# Loads a synthetic dataset into a durable, disk-backed Postgres and prints
# EXPLAIN plans and timings for bulk lookups and submits.
# LOAD_AUDIO sets the number of audio rows (default 2000000).
set -euo pipefail
cd "$(dirname "$0")/.."

export POSTGRES_ON_DISK=1
export POSTGRES_ARGS="${POSTGRES_ARGS:--c shared_buffers=1GB -c effective_cache_size=4GB -c max_wal_size=8GB -c maintenance_work_mem=512MB}"
exec ./scripts/with-postgres.sh \
	go test -tags loadtest -run '^TestLoad$' -count=1 -v -timeout 2h ./internal/store/
