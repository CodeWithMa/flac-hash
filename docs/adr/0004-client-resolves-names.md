# 0004. Resolve names in the client

**Context.** A lookup answers with MBIDs. People want to read titles and artists.

**Decision.** The client resolves names through the MusicBrainz web service. It caches answers on disk for 30 days and keeps to the limit of one request a second. The server has no MusicBrainz mirror.

**Rejected alternative.** None recorded.

**Consequences.** `flac-hash lookup` fetches each release with its tracks, so one request names a whole album. `-names=false` turns this off, and `-cache-dir` moves or disables the cache. A server-side join with MusicBrainz data can be added later without a change to stored data.
