# 0017. Keep the CLI read-only toward files

**Context.** Users may want lookup results written into their tags.

**Decision.** In the first version the CLI never changes a file. Tag writing is left to Picard. Possible later integrations are tag writing, calling Picard with the found MBID, or a Picard plugin. All of them can use the same lookup API.

**Rejected alternative.** None recorded.

**Consequences.** The CLI tests check that no command changes a file under the library.
