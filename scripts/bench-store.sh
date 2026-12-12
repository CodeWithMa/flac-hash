#!/usr/bin/env bash
# Loads a synthetic dataset into a durable, disk-backed Postgres and prints
# EXPLAIN plans and timings for bulk lookups and submits.
# LOAD_AUDIO sets the number of audio rows (default 2000000).
#
# Disk: the database lives on a podman volume that is removed when the script
# exits. At LOAD_AUDIO=4000000 the tables and indexes take about 4.2 GB, and
# the final RebuildClaims step deletes and rewrites all 12M claims, so the
# volume peaked at about 15 GB with WAL (max_wal_size=8GB below) and sort
# spill. Have 20 GB free for 4M rows; it scales roughly with LOAD_AUDIO.
set -euo pipefail
cd "$(dirname "$0")/.."

export POSTGRES_ON_DISK=1
export POSTGRES_ARGS="${POSTGRES_ARGS:--c shared_buffers=1GB -c effective_cache_size=4GB -c max_wal_size=8GB -c maintenance_work_mem=512MB}"
exec ./scripts/with-postgres.sh \
	go test -tags loadtest -run '^TestLoad$' -count=1 -v -timeout 2h ./internal/store/
