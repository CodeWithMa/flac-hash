# 0020. License the code GPL-2.0-only and gate dependencies

**Context.** The project owner chose GPL-2.0-only, like the Linux kernel.

**Decision.** The code is GPL-2.0-only. `make check` runs `go-licenses check` with an allowlist of licences that can be linked into a GPL-2.0-only program. Apache-2.0, GPL-3.0, and LGPL-3.0 are not on it.

**Rejected alternative.** The FLAC decoder library `github.com/mewkiz/flac`. The gate rejected it because it depends on `github.com/icza/bitio`, which is Apache-2.0. The project therefore parses FLAC metadata itself with the standard library and runs the `flac` binary for verification.

**Consequences.** Apache-2.0-only code cannot be linked in. GPL-2.0 has no network clause, so a hosted fork need not publish its changes. `go-licenses` reports GPL-2.0 for both GPL-2.0-only and GPL-2.0-or-later, so the gate cannot tell them apart.
