#!/usr/bin/env bash
# Runs a command with FLAC_HASH_TEST_DATABASE_URL pointing at a throwaway
# Postgres in a podman container, and removes the container afterwards.
# If FLAC_HASH_TEST_DATABASE_URL is already set, runs the command against it.
#
# By default the data directory is on tmpfs and durability is off, which suits
# tests. POSTGRES_ARGS replaces the server options. POSTGRES_ON_DISK=1 keeps the
# data directory on a named podman volume instead of tmpfs. The container and
# the volume are removed when the script exits, on success, failure or a
# signal.
set -euo pipefail

if [[ -n "${FLAC_HASH_TEST_DATABASE_URL:-}" ]]; then
	exec "$@"
fi

image=docker.io/library/postgres:18-alpine
name="flac-hash-test-$$-$RANDOM"
password=test

args=${POSTGRES_ARGS--c fsync=off -c synchronous_commit=off -c full_page_writes=off -c max_connections=500}
storage=(--tmpfs /var/lib/postgresql:rw,size=1g)
volume=
if [[ "${POSTGRES_ON_DISK:-}" == 1 ]]; then
	volume=$name
	storage=(--volume "$volume:/var/lib/postgresql")
fi

# Remove the container and its volume however the script ends. INT, TERM and
# HUP exit through the EXIT trap. Only SIGKILL skips it; then remove them by
# hand with `podman rm -f flac-hash-test-...` and `podman volume rm
# flac-hash-test-...`.
child=
cleanup() {
	if [[ -n "$child" ]]; then
		kill "$child" 2>/dev/null || true
		wait "$child" 2>/dev/null || true
	fi
	podman rm --force --volumes --time 0 "$name" >/dev/null 2>&1 || true
	if [[ -n "$volume" ]]; then
		podman volume rm --force "$volume" >/dev/null 2>&1 || true
	fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

# shellcheck disable=SC2086
podman run --detach --name "$name" \
	--env POSTGRES_PASSWORD="$password" \
	--publish 127.0.0.1::5432 \
	"${storage[@]}" \
	"$image" $args >/dev/null

port=$(podman port "$name" 5432/tcp)
port=${port##*:}

# The image runs a temporary server on a Unix socket during initialisation,
# so readiness over TCP means the final server is up.
for _ in $(seq 1 120); do
	if pg_isready --quiet --host 127.0.0.1 --port "$port" --username postgres; then
		break
	fi
	sleep 0.25
done
pg_isready --host 127.0.0.1 --port "$port" --username postgres >/dev/null

export FLAC_HASH_TEST_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/postgres?sslmode=disable"
# Bash runs a trap only after a foreground command ends, so the command runs
# in the background and the script waits for it, which a signal interrupts.
"$@" &
child=$!
wait "$child"
child=
