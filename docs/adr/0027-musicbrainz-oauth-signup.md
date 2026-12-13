# 0027. Sign up through MusicBrainz OAuth

**Context.** [0014](0014-operator-minted-keys.md) left sign-up out and named MusicBrainz OAuth as the planned path for a public service. The public example server in [0026](0026-public-example-server.md) needs it, because its operator cannot mint a key for each stranger. MusicBrainz's userinfo endpoint answers `sub`, the user name, which the user can change, and `metabrainz_user_id`, a number that does not change.

**Decision.** `flac-hashd serve` offers sign-up when it has a MusicBrainz client ID and secret, a sign-up secret, and its public URL. A person opens `/signup`, signs in at MusicBrainz with the `profile` scope, and comes back to `/signup/callback`, which shows a new API key once. The server uses PKCE and a state, and carries both in a signed cookie that lasts 10 minutes. It keeps only `metabrainz_user_id` from userinfo and revokes the MusicBrainz token at once. If the revoke fails, it logs a warning and still shows the key. It stores no token, name, or email. It refuses a sign-in started from another site, so a page elsewhere cannot replace someone's key. The public URL must be https, except on localhost, because the cookie is Secure.

`submitter.musicbrainz_key` holds HMAC-SHA256 of the decimal user ID, keyed with the sign-up secret. One MusicBrainz account has one submitter. Signing in again gives that submitter a new key and stops the old one at once. Its claims stay. A disabled submitter gets no key. Sign-ups are limited per client address, 5 an hour by default, in memory and by a hashed address as in [0015](0015-privacy.md).

**Rejected alternatives.**

- Keying the submitter by `sub`. A renamed user would become a new submitter, and the name says more about the person.
- Storing the user ID in plain text. Without the sign-up secret, the database does not say which MusicBrainz account a submitter belongs to.
- Showing an existing key again. Keys are stored only as hashes, so the server can only make a new one.

**Consequences.** This replaces the consequence of 0014 that there is no sign-up. Sign-up is off unless configured, and `submitter create` stays for self-hosters. Sign-up needs `-require-key`. The operator registers an application at musicbrainz.org/account/applications with the callback URL `https://<host>/signup/callback`. Losing or changing `FLAC_HASHD_SIGNUP_SECRET` makes every returning user a new submitter. That splits their history: their old submitter keeps its claims, and the new one counts again for audio the old one claimed. The sign-up pages are HTML for people and are not in `api/openapi.yaml`. A person can get as many submitters as they have MusicBrainz accounts.
