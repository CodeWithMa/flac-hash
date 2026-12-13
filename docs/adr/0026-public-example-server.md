# 0026. Run a public example server on an Oracle Cloud free VM

**Context.** [0025](0025-mvp-scope.md) left public hosting out of the MVP. A public example server lets people try the client without running their own server. It must cost nothing, and its data is only an example. flac-hashd needs Postgres, and the migration runner in [0012](0012-in-repo-migration-runner.md) holds a session advisory lock while it migrates.

**Decision.** The example server runs the compose stack on an Oracle Cloud Always Free Arm VM, with Postgres on the same VM. The VM runs Oracle Linux 9 with rootless podman and podman-compose. Its name is a DuckDNS subdomain.

`deploy/compose.public.yaml` is an override file that adds Traefik in front of the base stack. Traefik serves HTTPS with a Let's Encrypt certificate, which it gets through the HTTP-01 challenge. The override also sets `FLAC_HASHD_CLIENT_IP_HEADER=X-Forwarded-For` on `flac-hashd`. It turns on sign-up through MusicBrainz ([0027](0027-musicbrainz-oauth-signup.md)): it sets `FLAC_HASHD_PUBLIC_URL` to `https://` and `PUBLIC_HOSTNAME`, and passes `FLAC_HASHD_MUSICBRAINZ_CLIENT_ID`, `FLAC_HASHD_MUSICBRAINZ_CLIENT_SECRET`, and `FLAC_HASHD_SIGNUP_SECRET` from `.env`. Traefik reads its one router from a file through its file provider. No container socket is mounted.

Traefik runs on the host network and proxies to the base file's publish on `127.0.0.1:8080`. In a rootless podman bridge network, port forwarding replaces each client's address with an address of podman's own. Every client then shares one rate-limit bucket.

**Rejected alternatives.**

- The Layerbase Free plan for Postgres. Its [database lifecycle policy](https://layerbase.com/docs/database-lifecycle) requires a Free database to be asleep for at least 25% of any rolling 7-day window, and it names an app that serves traffic day and night as a violation. Its default connection also goes through a transaction pooler, which cannot hold the migration runner's session advisory lock, so migrations would need its separate direct connection.
- A compose profile in `compose.yaml`. The client address header is safe only behind a proxy that sets it. Without the proxy, any client could name any address and escape its rate limit. A separate override file keeps the header out of the base stack.
- Traefik's container provider. It reads the podman socket. Access to the rootless socket lets Traefik run code as the user that runs podman and control every container of that user, the database included.

**Consequences.** Oracle may reclaim an idle Always Free VM. If it does, the operator creates a new VM, deploys the stack again, and seeds the data again. The data is disposable. The server must keep `PUBLISH_ADDRESS` at its default, because Traefik reaches `flac-hashd` there. The README lists the example server's address when it is live.
