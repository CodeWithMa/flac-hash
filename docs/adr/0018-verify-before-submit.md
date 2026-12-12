# 0018. Trust the header for lookups and decode before submitting

**Context.** Reading the header is fast. A damaged file can carry a header MD5 that its audio no longer matches, and a submission of it would pollute the shared database.

**Decision.** Lookup trusts the header checksum. Submission first decodes each file with the external `flac` binary (`flac --test`) to check the audio against the MD5. `-no-verify` skips the check. `flac --test` exits 0 with only a warning when the MD5 is unset, so the client checks the header itself first.

**Rejected alternative.** None recorded.

**Consequences.** `flac-hash submit` needs `flac` on `PATH` unless `-no-verify` is given. Files that fail are reported as `verify_failed` and are not sent.
