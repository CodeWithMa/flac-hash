# flac-hash

flac-hash identifies music by the MD5 checksum in a FLAC file's STREAMINFO block and maps it to MusicBrainz IDs (MBIDs). It has two programs:

- `flac-hash`, a command-line client that scans a FLAC library, looks its files up on a server, and submits their MBIDs.
- `flac-hashd`, the server, which stores submissions in Postgres and answers lookups over HTTP.

flac-hash matches only bit-identical audio. Two rips of one CD with different drive offsets, a remaster, or a resample all have different checksums and do not match. flac-hash is not a general "what song is this" service. For that, use [AcoustID](https://acoustid.org/). flac-hash complements it. A lookup reads a file header and decodes no audio, and a match names the exact master.

flac-hash stores MBIDs only, no artist, title, or album text. To submit a file, tag it with [MusicBrainz Picard](https://picard.musicbrainz.org/) first.

The address of a public example server will be listed here. The example server is not live yet. To use flac-hash today, run your own server with the compose file in this repository.

The decisions behind the design are in [docs/adr](docs/adr/README.md).

## Build the client

Build both binaries from a clone in the Nix dev shell:

```sh
nix develop -c make build
```

The binaries are in `bin/`. Without Nix, you need Go 1.27.4 or later. Run `go build -o bin/ ./cmd/flac-hash ./cmd/flac-hashd`. `flac-hash submit` also needs the `flac` program on `PATH`, unless you pass `-no-verify`.

## Use the client

Each command takes one or more files or directories. Directories are walked recursively for files whose names end in `.flac`. flac-hash only reads your files and never changes them.

1. See what your files say about themselves. This uses no network.

	```sh
	flac-hash scan ~/Music/Album
	```

	Each file gets a status. `ok` files can be looked up and submitted. `md5_unset` files have an all-zero MD5, and `length_unknown` files do not state their total samples. Neither kind can be used.

2. Point the client at a server:

	```sh
	export FLAC_HASH_SERVER=http://127.0.0.1:8080
	```

3. Look the files up:

	```sh
	flac-hash lookup ~/Music/Album
	```

	For each file, lookup shows the recording that the most submitters reported and how many submitters reported it. For each directory, it shows which releases the files agree on, such as `3 of 3 files match release ...`. Names come from the MusicBrainz web service, at most one request a second, and are cached on disk for 30 days. Pass `-names=false` to show MBIDs only.

4. Submit the files' MBIDs. Submitting needs an API key, unless the server runs with `-require-key=false`. Get one from the server's operator, or, on a server that offers sign-up, by signing in with your MusicBrainz account at the server's `/signup` page.

	```sh
	export FLAC_HASH_API_KEY=...
	flac-hash submit ~/Music/Album
	```

	submit first decodes each file with `flac --test` to check its audio against its MD5. Files without a `MUSICBRAINZ_TRACKID` tag are skipped. Each directory is sent as one group of at most 1000 tracks. Sending the same group again changes nothing. `-dry-run` shows the requests without sending them.

If you send an API key over `http://` to a host other than `localhost` or a loopback address, submit prints a warning and still sends it. Use an `https://` server URL unless you trust the network.

Every command takes `-json` for machine-readable output. The exit status is 0 when every file was used, 1 when the command failed, 2 when it was called wrongly, and 3 when it finished but skipped some files.

## Run a server with compose

`compose.yaml` starts Postgres with its data on a named volume, and `flac-hashd` built from `Containerfile`. The image holds only the static `flac-hashd` binary and CA certificates, and runs as user 65532. You need podman and podman-compose.

1. Create the environment file with a password of your own. `.env` is not committed.

	```sh
	cp .env.example .env
	$EDITOR .env
	```

2. Build and start the services:

	```sh
	podman-compose up -d --build
	```

	`flac-hashd` waits until Postgres is healthy and then applies the database migrations.

3. Check that the server is up:

	```sh
	curl http://127.0.0.1:8080/healthz
	```

	It answers `{"status":"ok"}`. The compose health check runs `flac-hashd healthcheck` inside the container.

4. Create the first API key:

	```sh
	podman-compose exec -T flac-hashd /flac-hashd submitter create -name alice
	```

	The key is printed once on stdout. Only its SHA-256 hash is stored, so it cannot be shown again. The submitter's ID is printed on stderr.

The API is published on `127.0.0.1:8080`, so only the host can reach it. To publish it on another address, set `PUBLISH_ADDRESS` in `.env`, such as `PUBLISH_ADDRESS=0.0.0.0:8080`. `flac-hashd` serves plain HTTP. To serve it beyond your own network, put a reverse proxy with TLS in front of it. Behind a proxy, set `FLAC_HASHD_CLIENT_IP_HEADER` in the `flac-hashd` environment in `compose.yaml`, so that rate limits apply per client and not per proxy. [Run a public server with Traefik](#run-a-public-server-with-traefik) does both.

To stop the services, run `podman-compose down`. Add `--volumes` only if you want to delete the database.

`scripts/e2e.sh` starts this compose project from a fresh clone and submits and looks up an album against it. See [Development](#development).

## Run a public server with Traefik

`deploy/compose.public.yaml` adds [Traefik](https://traefik.io/traefik/) in front of the compose services. Traefik serves the API over HTTPS with a Let's Encrypt certificate and redirects HTTP to HTTPS. `flac-hashd` takes each client's address from the `X-Forwarded-For` header that Traefik sets, so rate limits apply per client. The override sets that header for `flac-hashd`, so never use the override without Traefik. The override also turns on [sign-up through MusicBrainz](#sign-up-through-musicbrainz).

Traefik runs on the host network, because rootless podman port forwarding hides each client's address. Traefik reaches `flac-hashd` on `127.0.0.1:8080`, so leave `PUBLISH_ADDRESS` at its default.

You need a DNS name that points at the host. Let's Encrypt connects to the name on port 80 to check it.

1. Create `.env` as in [Run a server with compose](#run-a-server-with-compose), and then add the public values:

	```sh
	PUBLIC_HOSTNAME=example.duckdns.org
	ACME_EMAIL=you@example.org
	```

	Traefik serves `PUBLIC_HOSTNAME` and gets its certificate. Let's Encrypt registers the account with `ACME_EMAIL`.

	Register an application at [musicbrainz.org/account/applications](https://musicbrainz.org/account/applications) with the callback URL `https://` followed by your `PUBLIC_HOSTNAME` and `/signup/callback`, such as `https://example.duckdns.org/signup/callback`. Add its client ID and secret and a sign-up secret to `.env`:

	```sh
	FLAC_HASHD_MUSICBRAINZ_CLIENT_ID=...
	FLAC_HASHD_MUSICBRAINZ_CLIENT_SECRET=...
	FLAC_HASHD_SIGNUP_SECRET=...
	```

	Make the sign-up secret once with `openssl rand -base64 32` and keep it. If it is lost or changed, every returning user becomes a new submitter.

2. Let rootless podman bind ports 80 and 443:

	```sh
	echo net.ipv4.ip_unprivileged_port_start=80 | sudo tee /etc/sysctl.d/90-unprivileged-ports.conf
	sudo sysctl --system
	```

3. Open ports 80 and 443. On a host with firewalld, run:

	```sh
	sudo firewall-cmd --permanent --add-service=http --add-service=https
	sudo firewall-cmd --reload
	```

	On a cloud VM, also allow the ports in the provider's network rules, such as an Oracle Cloud security list.

4. Build and start the services:

	```sh
	podman-compose -f compose.yaml -f deploy/compose.public.yaml up -d --build
	```

	Traefik keeps its certificate in `acme.json` on the `acme` volume. Pass both `-f` options to every `podman-compose` command for this project, including `exec` and `down`.

5. Check that the server answers over HTTPS. Replace `example.duckdns.org` with your `PUBLIC_HOSTNAME`:

	```sh
	curl https://example.duckdns.org/healthz
	```

6. Start the services again after a reboot:

	```sh
	systemctl --user enable podman-restart.service
	loginctl enable-linger
	```

	`podman-restart.service` starts the containers whose restart policy is `always` at boot, and the override sets that policy. `loginctl enable-linger` lets your user services run without a login session.

## Operator commands

All `flac-hashd` commands except `healthcheck` connect to the database named by `-database-url` or `FLAC_HASHD_DATABASE_URL`. In the compose setup, run them with `podman-compose exec -T flac-hashd /flac-hashd <command>`.

| Command | What it does |
| --- | --- |
| `serve` | Serves the HTTP API. Applies pending migrations first unless `-migrate=false`. |
| `migrate` | Applies pending migrations and exits. |
| `submitter create -name N` | Adds a submitter and prints its API key once. The name is for operators only. Submitters made through sign-up are named `musicbrainz`. |
| `submitter disable ID` | Stops the submitter's key from working and its claims from counting in lookups. Deletes nothing. |
| `submitter purge ID` | Deletes the claims of a disabled submitter. Its submission history stays. |
| `healthcheck` | Exits 0 if the server on `-listen` on this machine answers `GET /healthz` with 200. |

## Configuration

Every flag can also be set by an environment variable. A flag on the command line wins over the variable.

### flac-hash

The variable is `FLAC_HASH_` and the flag name in upper case, with `-` as `_`.

| Flag | Variable | Default | Commands | Meaning |
| --- | --- | --- | --- | --- |
| `-server` | `FLAC_HASH_SERVER` | none | lookup, submit | The server's URL. Required. The client has no default server. |
| `-api-key-file` | `FLAC_HASH_API_KEY_FILE` | none | submit | Read the API key from this file. Without it, submit reads `FLAC_HASH_API_KEY`. |
| none | `FLAC_HASH_API_KEY` | none | submit | The API key, when `-api-key-file` is not set. |
| `-no-verify` | `FLAC_HASH_NO_VERIFY` | `false` | submit | Do not decode each file with `flac` before submitting it. |
| `-dry-run` | `FLAC_HASH_DRY_RUN` | `false` | submit | Show each request that would be sent, and send nothing. Needs no server or key. |
| `-names` | `FLAC_HASH_NAMES` | `true` | lookup | Resolve MBIDs to names through MusicBrainz. |
| `-musicbrainz-url` | `FLAC_HASH_MUSICBRAINZ_URL` | `https://musicbrainz.org` | lookup | The MusicBrainz web service to ask for names. |
| `-cache-dir` | `FLAC_HASH_CACHE_DIR` | the user cache directory, then `flac-hash/musicbrainz` | lookup | Where to cache MusicBrainz answers. Empty for no cache. |
| `-json` | `FLAC_HASH_JSON` | `false` | all | Print JSON instead of a table. |
| `-jobs` | `FLAC_HASH_JOBS` | the number of CPUs | all | Files to read or verify at once. |

### flac-hashd

The variable is `FLAC_HASHD_` and the flag name in upper case, with `-` as `_`.

| Flag | Variable | Default | Commands | Meaning |
| --- | --- | --- | --- | --- |
| `-database-url` | `FLAC_HASHD_DATABASE_URL` | none | all but healthcheck | Postgres connection URL. Required. |
| `-listen` | `FLAC_HASHD_LISTEN` | `:8080` | serve, healthcheck | The address to listen on, or for healthcheck, the address serve listens on. |
| `-require-key` | `FLAC_HASHD_REQUIRE_KEY` | `true` | serve | Require an API key to submit. When false, a submission without a key is credited to a built-in anonymous submitter. |
| `-migrate` | `FLAC_HASHD_MIGRATE` | `true` | serve | Apply pending migrations at startup. |
| `-lookup-rate` | `FLAC_HASHD_LOOKUP_RATE` | `200` | serve | Lookup items per second per client address. 0 for no limit. |
| `-lookup-burst` | `FLAC_HASHD_LOOKUP_BURST` | `2000` | serve | Lookup items a client address may send at once. At least 1000 when a rate is set. |
| `-submit-rate` | `FLAC_HASHD_SUBMIT_RATE` | `100` | serve | Submitted tracks per second per API key, or per client address without a key. 0 for no limit. |
| `-submit-burst` | `FLAC_HASHD_SUBMIT_BURST` | `2000` | serve | Submitted tracks an API key may send at once. At least 1000 when a rate is set. |
| `-client-ip-header` | `FLAC_HASHD_CLIENT_IP_HEADER` | none | serve | Take the client address from the last entry of this header, such as `X-Forwarded-For`. Set it only behind a proxy that sets the header. |
| `-lookup-timeout` | `FLAC_HASHD_LOOKUP_TIMEOUT` | `5s` | serve | The longest one lookup may run in the database. |
| `-shutdown-timeout` | `FLAC_HASHD_SHUTDOWN_TIMEOUT` | `30s` | serve | The longest to wait for requests in flight after SIGINT or SIGTERM. |
| `-public-url` | `FLAC_HASHD_PUBLIC_URL` | none | serve | The URL that browsers reach the server at, such as `https://example.org`, with no path. It must be https, except on localhost. Sign-up needs it. |
| `-musicbrainz-client-id` | `FLAC_HASHD_MUSICBRAINZ_CLIENT_ID` | none | serve | The client ID of the server's MusicBrainz application. Sign-up needs it. |
| `-musicbrainz-client-secret` | `FLAC_HASHD_MUSICBRAINZ_CLIENT_SECRET` | none | serve | The client secret of the server's MusicBrainz application. Sign-up needs it. Set it in the environment, not on the command line. |
| `-signup-secret` | `FLAC_HASHD_SIGNUP_SECRET` | none | serve | At least 32 random characters that key the hash of each MusicBrainz user ID. Sign-up needs it. Losing or changing it makes every returning user a new submitter. Set it in the environment. |
| `-musicbrainz-url` | `FLAC_HASHD_MUSICBRAINZ_URL` | `https://musicbrainz.org` | serve | The MusicBrainz server that sign-up sends people to. |
| `-signup-rate` | `FLAC_HASHD_SIGNUP_RATE` | `5` | serve | Sign-ups per hour per client address. 0 for no limit. |
| `-signup-burst` | `FLAC_HASHD_SIGNUP_BURST` | `5` | serve | Sign-ups a client address may make at once. At least 1 when a rate is set. |

The Postgres driver also reads the libpq environment variables, such as `PGPASSWORD`. The compose file uses `PGPASSWORD`, so the password does not have to be escaped inside the URL.

The compose file reads these variables from `.env`:

| Variable | Default | Meaning |
| --- | --- | --- |
| `POSTGRES_PASSWORD` | none | The database password. Required. |
| `PUBLISH_ADDRESS` | `127.0.0.1:8080` | The host address and port of the API. |
| `FLAC_HASHD_IMAGE` | `localhost/flac-hashd:latest` | The name of the image that compose builds. |
| `PUBLIC_HOSTNAME` | none | The DNS name that Traefik serves. Only `deploy/compose.public.yaml` reads it. |
| `ACME_EMAIL` | none | The email address of the Let's Encrypt account. Only `deploy/compose.public.yaml` reads it. |
| `FLAC_HASHD_MUSICBRAINZ_CLIENT_ID`, `FLAC_HASHD_MUSICBRAINZ_CLIENT_SECRET`, `FLAC_HASHD_SIGNUP_SECRET` | none | The sign-up settings that `deploy/compose.public.yaml` passes to `flac-hashd`. It sets `FLAC_HASHD_PUBLIC_URL` from `PUBLIC_HOSTNAME`. |

## API

[api/openapi.yaml](api/openapi.yaml) describes the HTTP API in OpenAPI 3.1. A test checks that its routes are the routes the server serves and runs its examples against the server.

| Route | What it does |
| --- | --- |
| `POST /v1/lookup` | Looks up to 1000 items. An item is a full audio identity (MD5, sample rate, bits per sample, channels, total samples) or a bare MD5. Anonymous. |
| `GET /v1/audio/{md5}` | Looks up one bare MD5. Anonymous. |
| `POST /v1/submissions` | Submits one group of up to 1000 tracks. Needs an API key in an `Authorization: Bearer` header unless the server runs with `-require-key=false`. |
| `GET /healthz` | Answers 200 when the server can reach its database. |

A lookup answers, for each audio, every association of recording, release, and track MBIDs that submitters reported, with the number of distinct submitters and the first and last seen dates. The association with the most submitters comes first. A response holds at most 20 audio rows per bare MD5 and 50 associations per audio, and flags when it left rows out. The API never names or identifies a submitter.

## Sign up through MusicBrainz

A server can hand out API keys to anyone with a MusicBrainz account. Sign-up is on when `serve` has all four of `-public-url`, `-musicbrainz-client-id`, `-musicbrainz-client-secret`, and `-signup-secret`, and off when it has none of them. Some but not all of them is an error, and so is sign-up with `-require-key=false`.

| Route | What it does |
| --- | --- |
| `GET /signup` | A page that says what the server stores and has a button to sign in with MusicBrainz. |
| `POST /signup` | Sends the browser to MusicBrainz to sign in. |
| `GET /signup/callback` | Where MusicBrainz sends the browser back. Shows a new API key once. |

The server keeps one keyed hash of the MusicBrainz user ID and nothing else about the account. It revokes the MusicBrainz token as soon as it has read the ID. Signing in again with the same account gives a new key, stops the old one, and keeps the submissions. A disabled submitter gets no key. The callback is limited per client address by `-signup-rate` and `-signup-burst`. These pages are for browsers and are not part of the API in `api/openapi.yaml`.

## Development

The Nix flake pins Go, `flac`, `golangci-lint`, `go-licenses`, and the Postgres client tools. The tests also need podman, which the flake does not provide.

Run every check:

```sh
nix develop -c make check
```

`make check` builds both binaries, runs the tests, runs `golangci-lint`, runs the licence gate, and fails on any comment not listed in `comments.allow`. A new comment either goes, or its exact text goes into `comments.allow` in the same change so review sees it; `go run ./internal/tools/commentcheck -update` rewrites the file from the tree. `make test` starts a throwaway Postgres in podman through `scripts/with-postgres.sh` and removes it afterwards. The tests use that real database and FLAC files that they generate during the run. They use no database mocks and no committed audio. To run the tests against a database of your own, set `FLAC_HASH_TEST_DATABASE_URL`.

The licence gate runs `go-licenses check` with an allowlist of licences that can be linked into a GPL-2.0-only program. It fails on an Apache-2.0 dependency, such as `github.com/spf13/cobra`.

Real music cannot be committed. To check the FLAC parser against your own files, name a directory in `FLAC_HASH_TEST_FILES`:

```sh
FLAC_HASH_TEST_FILES=~/Music nix develop -c go test -count=1 -run TestRealWorldFiles -v ./internal/scan/
```

The test fails when the parser rejects a file that `flac --test` accepts, or reads an MD5 other than the one `metaflac` shows.

`scripts/e2e.sh` proves the whole system from a fresh clone of the committed HEAD. It runs `make check`, starts the compose project, generates and tags an album, submits it with the built `flac-hash`, looks it up, submits it again, and checks the licence gate with `github.com/spf13/cobra` imported. It needs podman, podman-compose, curl, and network access to pull images and Go modules. It removes the clone, the containers, the volume, and the image it built on every exit except SIGKILL.

```sh
nix develop -c ./scripts/e2e.sh
```

`scripts/bench-store.sh` loads a synthetic dataset into a Postgres on a podman volume and prints query plans and timings. `LOAD_AUDIO` sets the number of audio rows, 2,000,000 by default. The volume reached about 15 GB at 4,000,000 rows, and the need grows with `LOAD_AUDIO`. Have 20 GB free for 4,000,000 rows.

`.github/workflows/check.yml` runs `nix develop -c make check` on pushes to `main` and `mvp` and on pull requests. It is unverified that podman can start the test database on the GitHub-hosted runner.

## Licence

The code is licensed under GPL-2.0-only. See [LICENSE](LICENSE). The data that a flac-hash server collects is licensed CC0.

## Known limits

- Only bit-identical audio matches.
- Files without a `MUSICBRAINZ_TRACKID` tag cannot be submitted.
- MBIDs are checked for format only. An MBID that does not exist in MusicBrainz is stored.
- A claim is never retracted. A submitter who corrects a tag keeps one stale vote for the old one.
- One API key can register many fake identities under many MD5s. A bare-MD5 lookup across them is bounded only by the statement timeout, the cap of 20 audio rows, and rate limiting. The client always sends the full identity.
- The claim table can be rebuilt from the submission history only from Go code (`Store.RebuildClaims`). No `flac-hashd` command runs it. A rebuild took about 2 minutes at 3 million claims.
- The scale target of about 100 million audio rows is not proven. At 1 million audio rows and 3 million claims, on an 8-vCPU VM with 9 GB of RAM that also ran the client, a warm lookup of 1000 items took 13.7 ms, and 8 clients made 449 such lookups per second. At 100 million rows the data will exceed the RAM of a modest server.

## Future work

- A live public server.
- Public CC0 data dumps.
- A background job that checks that submitted MBIDs exist in MusicBrainz.
- A server endpoint that matches a set of checksums to a release.
- A way for a submitter to retract a claim.
- Writing tags, calling Picard with the found MBID, or a Picard plugin.
- A web UI.
