# 0014. Mint keys by operator command

**Context.** Submitters need API keys. A public service needs sign-up.

**Decision.** In the MVP an operator mints keys with `flac-hashd submitter create -name N`. Self-service sign-up through MusicBrainz OAuth is the planned path for a public service. Submitters already need a MusicBrainz account to have tagged files, and OAuth avoids storing emails or passwords.

**Rejected alternative.** None recorded.

**Consequences.** Each key is printed once and cannot be shown again. There was no sign-up until [0027](0027-musicbrainz-oauth-signup.md) added it through MusicBrainz OAuth. The command stays for self-hosters.
