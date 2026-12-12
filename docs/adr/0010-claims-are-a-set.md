# 0010. Keep claims as a set and never retract them

**Context.** A submitter may later send a corrected tag for audio they submitted before.

**Decision.** A submitter's claims for an audio are a set. A later submission adds to the set and does not replace an earlier claim.

**Rejected alternative.** "A submitter's latest statement per audio wins". The same bytes legitimately appear on several releases, and a collector who owns both would lose a claim.

**Consequences.** A corrected mistake keeps one stale vote. An explicit retract feature is future work and needs no schema change.
