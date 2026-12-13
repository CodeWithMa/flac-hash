# 0015. Store and expose as little about people as possible

**Context.** A submission reveals part of someone's music library.

**Decision.** No IP address is stored or logged. Rate limit state is in memory only. API keys are stored only as SHA-256 hashes. Submitter IDs are opaque numbers. The API exposes first and last seen as dates, not timestamps, and never exposes submitters.

**Rejected alternative.** None recorded.

**Consequences.** The request log holds the method, route, status, and duration of each request. The rate limiters key clients by a hash with a random secret that lives only in the process. A reverse proxy in front of `flac-hashd` keeps its own logs, which this decision does not cover. Sign-up through MusicBrainz, in [0027](0027-musicbrainz-oauth-signup.md), adds one value per submitter: a keyed hash of the MusicBrainz user ID.
