# 0007. Preserve the group of each submission

**Context.** A set of checksums from one directory identifies a release far better than one track does. Once tracks are stored one by one, the grouping cannot be reconstructed.

**Decision.** The server stores each submission as an ordered group. In the MVP it answers lookups per track. The CLI works out per directory which release the files agree on.

**Rejected alternative.** None recorded.

**Consequences.** `flac-hash lookup` prints lines such as `3 of 3 files match release ...`. A server endpoint that matches a set of checksums to a release is future work, and the stored groups make it possible.
