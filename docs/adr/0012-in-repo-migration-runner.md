# 0012. Run migrations with a small in-repo runner

**Context.** The schema needs versioned migrations. Each dependency must pass the licence gate in [0020](0020-gpl-2-only-and-licence-gate.md).

**Decision.** A small runner in `internal/store/migrate.go` applies the embedded SQL files. It runs each file in its own transaction. A first line of `-- migrate:no-transaction` runs a file outside a transaction, as `CREATE INDEX CONCURRENTLY` needs. It records a checksum of each applied file and refuses a changed file. It holds an advisory lock, so concurrent runs wait.

**Rejected alternative.** A migration library. It would lengthen the dependency list under the licence constraint.

**Consequences.** An applied migration must never be edited. `flac-hashd serve` migrates at startup unless `-migrate=false`, and `flac-hashd migrate` runs the migrations alone.
