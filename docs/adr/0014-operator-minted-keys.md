# 0014. Mint keys by operator command

**Context.** Submitters need API keys. A public service needs sign-up.

**Decision.** In the MVP an operator mints keys with `flac-hashd submitter create -name N`. Self-service sign-up through MusicBrainz OAuth is the planned path for a public service. Submitters already need a MusicBrainz account to have tagged files, and OAuth avoids storing emails or passwords.

**Rejected alternative.** None recorded.

**Consequences.** There is no sign-up. Each key is printed once and cannot be shown again.
