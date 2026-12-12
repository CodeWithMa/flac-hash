# 0019. Use Go and Postgres in one repository

**Context.** The project needs an HTTP server, a CLI, and a database, under a GPL-2.0-only licence.

**Decision.** Both binaries are written in Go and live in one repository with a Postgres database. Go was chosen partly because its standard library, under BSD-3-Clause, covers HTTP, TLS, JSON, and MD5. That keeps the dependency list tiny under GPL-2.0-only.

**Rejected alternative.** None recorded.

**Consequences.** The binaries link only `github.com/jackc/pgx/v5` and its dependencies besides the standard library. `make licenses` prints the full list.
