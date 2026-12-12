# 0006. Keep submissions append-only and derive lookups

**Context.** Many submitters report associations for the same audio, and they can disagree.

**Decision.** A submission is an ordered group of tracks, usually one directory, from one submitter. Nothing is edited in place. A lookup derives its answer: every distinct association for the audio, with the number of distinct submitters and the first and last seen dates, highest count first. No confidence threshold hides results with low counts. The server reports the evidence and the client decides.

**Rejected alternative.** A wiki-style editable record per checksum. It needs moderation tooling.

**Consequences.** One wrong submission shows up as an association with a count of 1 next to the others. The caps in [0009](0009-bounded-claim-table.md) limit how many associations a response holds. They are a limit on response size and not a confidence threshold.
