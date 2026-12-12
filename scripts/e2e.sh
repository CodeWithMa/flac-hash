#!/usr/bin/env bash
# Proves the definition of done from a fresh clone of the committed HEAD:
#
#  1. make check passes.
#  2. podman-compose starts Postgres and flac-hashd, and /healthz answers ok.
#  3. The built flac-hash submits a generated, tagged album to that server,
#     lookup returns the submitted MBIDs, and a second identical submit
#     leaves the submitter counts unchanged.
#  4. The licence gate fails when an Apache-2.0 dependency is imported, and
#     passes again when it is removed.
#
# Run it from the dev shell: nix develop -c ./scripts/e2e.sh
# It needs podman, podman-compose and curl from the host, and network access
# to pull images and Go modules. Uncommitted changes are not tested.
#
# The clone, the compose project with its containers and volume, the image
# it builds and the untagged build-stage image are removed when the script
# exits, on success, failure or a signal. The pulled base images, golang and
# postgres, stay cached. Only SIGKILL skips that; then run
# `podman-compose -p flac-hash-e2e-<pid> down --volumes` and
# `podman rmi localhost/flac-hashd:e2e-<pid>` by hand.
set -euo pipefail

for tool in git go make flac metaflac podman podman-compose curl; do
	command -v "$tool" >/dev/null || {
		echo "e2e: $tool is not on PATH; run this from nix develop on a host with podman, podman-compose and curl" >&2
		exit 1
	}
done

repo=$(git -C "$(dirname "$0")/.." rev-parse --show-toplevel)
project="flac-hash-e2e-$$"
image="localhost/flac-hashd:e2e-$$"
work=$(mktemp -d)
src="$work/src"
compose=(podman-compose --project-name "$project")

child=
cleanup() {
	if [[ -n "$child" ]]; then
		kill "$child" 2>/dev/null || true
		wait "$child" 2>/dev/null || true
	fi
	if [[ -d "$src" ]]; then
		(cd "$src" && "${compose[@]}" down --volumes --timeout 5 >/dev/null 2>&1) || true
	fi
	podman rmi --force "$image" >/dev/null 2>&1 || true
	podman image prune --force --filter label=org.codewithma.flac-hash.stage=build >/dev/null 2>&1 || true
	chmod -R u+w "$work" 2>/dev/null || true
	rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

# Bash runs a trap only after a foreground command ends, so long commands run
# in the background and the script waits for them, which a signal interrupts.
run() {
	"$@" &
	child=$!
	wait "$child"
	child=
}

step() { printf '\n== %s\n' "$*"; }
fail() {
	echo "e2e: FAIL: $*" >&2
	exit 1
}

step "clone $(git -C "$repo" rev-parse --short HEAD) into $src"
git clone --quiet --no-hardlinks "$repo" "$src"
cd "$src"

step "1. make check"
run make check

step "2. podman-compose up"
export POSTGRES_PASSWORD="e2e-$RANDOM$RANDOM"
export FLAC_HASHD_IMAGE="$image"
# An empty host port lets podman pick a free one.
export PUBLISH_ADDRESS=127.0.0.1:
run "${compose[@]}" up --detach --build >"$work/compose-up.log" 2>&1 || {
	cat "$work/compose-up.log"
	fail "podman-compose up failed"
}
container=$(podman ps --filter "label=io.podman.compose.project=$project" \
	--filter "label=com.docker.compose.service=flac-hashd" --format '{{.Names}}')
[[ -n "$container" ]] || fail "no flac-hashd container in project $project"
port=$(podman port "$container" 8080/tcp)
server="http://127.0.0.1:${port##*:}"
for _ in $(seq 1 60); do
	[[ "$(podman inspect --format '{{.State.Health.Status}}' "$container")" == healthy ]] && break
	sleep 1
done
podman ps --filter "label=io.podman.compose.project=$project" --format '{{.Names}}  {{.Image}}  {{.Status}}'
health=$(curl --silent --show-error --fail "$server/healthz")
echo "GET $server/healthz: $health"
[[ "$health" == '{"status":"ok"}' ]] || fail "/healthz answered $health"

step "3. submit and look up an album with the built flac-hash"
key=$("${compose[@]}" exec -T flac-hashd /flac-hashd submitter create -name e2e 2>/dev/null)
[[ "$key" =~ ^[A-Za-z0-9_-]{20,}$ ]] || fail "submitter create printed no key"
echo "created a submitter; its key is not shown"
export FLAC_HASH_SERVER="$server" FLAC_HASH_API_KEY="$key"

album="$work/library/Generated Album"
mkdir -p "$album"
release=$(cat /proc/sys/kernel/random/uuid)
recordings=()
for n in 1 2 3; do
	recording=$(cat /proc/sys/kernel/random/uuid)
	recordings+=("$recording")
	head -c $((44100 * 4)) /dev/urandom >"$work/$n.raw"
	flac --silent --force-raw-format --endian=little --sign=signed --channels=2 --bps=16 \
		--sample-rate=44100 --output-name="$album/0$n.flac" "$work/$n.raw"
	metaflac --set-tag="TITLE=Track $n" --set-tag="MUSICBRAINZ_TRACKID=$recording" \
		--set-tag="MUSICBRAINZ_ALBUMID=$release" \
		--set-tag="MUSICBRAINZ_RELEASETRACKID=$(cat /proc/sys/kernel/random/uuid)" "$album/0$n.flac"
done
./bin/flac-hash scan "$album"

echo
./bin/flac-hash submit "$album"
# The MBIDs are random, so MusicBrainz would know none of them.
./bin/flac-hash lookup -names=false "$album" | tee "$work/lookup1.txt"
./bin/flac-hash lookup -names=false -json "$album" >"$work/lookup1.json"
grep -q "3 of 3 files match release $release" "$work/lookup1.txt" || fail "lookup does not agree on release $release"
for recording in "${recordings[@]}"; do
	grep -q "\"recording_mbid\": \"$recording\"" "$work/lookup1.json" || fail "lookup lacks recording $recording"
done
echo "lookup returned release $release and all 3 recording MBIDs"

echo
./bin/flac-hash submit "$album" | tee "$work/submit2.txt"
grep -q "0 new, 1 already sent" "$work/submit2.txt" || fail "the second submit was not reported as already sent"
./bin/flac-hash lookup -names=false -json "$album" >"$work/lookup2.json"
diff -u "$work/lookup1.json" "$work/lookup2.json" || fail "the second submit changed the lookup"
echo "submitter counts before and after the second submit: $(grep -o '"submitters": [0-9]*' "$work/lookup1.json" | tr '\n' ' ')/ $(grep -o '"submitters": [0-9]*' "$work/lookup2.json" | tr '\n' ' ')"

step "4. licence gate"
cat >cmd/flac-hash/apache_dependency.go <<'EOF'
package main

import _ "github.com/spf13/cobra"
EOF
run go get github.com/spf13/cobra@v1.10.1 >/dev/null 2>&1
if make licenses >"$work/licenses-bad.log" 2>&1; then
	cat "$work/licenses-bad.log"
	fail "the licence gate passed with an Apache-2.0 dependency"
fi
grep -E 'Forbidden|not allowed|cobra' "$work/licenses-bad.log" | head -n 5
echo "make licenses failed with github.com/spf13/cobra imported, as it must"
rm cmd/flac-hash/apache_dependency.go
run go mod tidy
git diff --quiet go.mod go.sum || fail "go.mod or go.sum still differ from HEAD after removing the import"
run make licenses >"$work/licenses-good.log" 2>&1 || {
	cat "$work/licenses-good.log"
	fail "the licence gate failed after the import was removed"
}
echo "make licenses passed again after the import was removed"

step "all four checks passed"
