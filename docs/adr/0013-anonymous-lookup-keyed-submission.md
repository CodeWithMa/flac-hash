# 0013. Allow anonymous lookups and require a key to submit

**Context.** Lookups reveal little and should be easy. Submissions change shared data.

**Decision.** Lookups are anonymous and rate limited per client address. Submissions need an API key, so every observation has an accountable submitter and a spammer's contribution can be removed. A self-hoster can switch the key requirement off. Submissions then go to one built-in anonymous submitter.

**Rejected alternative.** None recorded.

**Consequences.** `flac-hashd serve -require-key=false` turns the requirement off. Submissions are rate limited per key, or per client address without one. IPv6 addresses share a limit per /64.
