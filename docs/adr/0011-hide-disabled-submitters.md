# 0011. Hide audio known only from disabled submitters

**Context.** An operator disables a submitter whose data is spam.

**Decision.** Claims of disabled submitters do not count in lookups. An audio known only from disabled submitters is not returned.

**Rejected alternative.** None recorded.

**Consequences.** `flac-hashd submitter disable ID` takes effect at once without deleting data. `flac-hashd submitter purge ID` then deletes the disabled submitter's claims, so lookups stop reading them.
