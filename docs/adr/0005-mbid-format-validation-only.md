# 0005. Validate MBIDs for format only

**Context.** A submitted MBID may be well formed and still not exist in MusicBrainz.

**Decision.** The server checks that each MBID is a hyphenated UUID and not the nil UUID. It does not check that the MBID exists in MusicBrainz.

**Rejected alternative.** None recorded.

**Consequences.** A typo that is still a valid UUID is stored. Checking existence in a background job is future work.
