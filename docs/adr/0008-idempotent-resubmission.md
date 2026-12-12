# 0008. Make resubmission idempotent and store the release per track

**Context.** Users rerun `submit` on the same library. A directory can hold tracks from more than one release.

**Decision.** A resubmission changes nothing. The server hashes the content of each group and keeps one submission per submitter and hash. The release ID is stored per track, not per group.

**Rejected alternative.** None recorded.

**Consequences.** A second identical submit answers 200 with `created: false`, and `flac-hash submit` reports the group as `already sent with this key, nothing new`. Lookup counts stay the same. A group with a changed track is a new submission.
