# 0009. Answer lookups from a bounded claim table

**Context.** An independent review proved that one API key could make lookups of one audio arbitrarily slow. With 50,000 observations on one audio, a lookup of 1000 items took 27.5 s.

**Decision.** Lookups read a `claim` table with one row per audio, submitter, and association. The submit transaction maintains it, and `Store.RebuildClaims` rebuilds it from the submission history. One submitter holds at most 8 associations per audio. A response holds at most 20 audio rows per bare MD5 and 50 associations per audio, highest count first, with truncation flags. Each lookup runs under a statement timeout, 5 s by default. The three MBIDs live in their own `association` table, so later MusicBrainz merge and clean-up features do not rewrite the large tables. This refines [0006](0006-append-only-submissions-derived-lookups.md).

**Rejected alternative.** Reading the observation history on every lookup. The review measured how slow that gets.

**Consequences.** Submissions over the cap of 8 are stored in the history but add no claim, and the response reports them as `dropped_claims`. Responses set `matches_truncated` and `associations_truncated` when the caps cut rows. The caps limit response size and are not a confidence threshold. `flac-hashd` has no command that runs `Store.RebuildClaims` yet.
