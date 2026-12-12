# 0016. Accept one known abuse case for bare-MD5 lookups

**Context.** One key can register many fake identities under many MD5s. The per-submitter cap in [0009](0009-bounded-claim-table.md) bounds the rows per audio, not the audio per MD5.

**Decision.** This case stays open in the MVP. A bare-MD5 lookup across such identities is bounded only by the statement timeout, the cap of 20 audio rows per MD5, and rate limiting. The CLI always sends the full identity, so it does not hit this case.

**Rejected alternative.** None recorded.

**Consequences.** An abuser can slow down bare-MD5 lookups. The operator can disable and purge the key.
