# 0023. Pin the tools in Nix and test against real Postgres and FLAC

**Context.** Tests that mock the database or ship audio files prove little or cannot be committed.

**Decision.** A Nix flake dev shell pins Go, `flac`, and the lint and licence tools. Podman runs the test database. Tests use a real Postgres and FLAC files generated during the run, never database mocks or committed audio. Real music cannot be committed, so an optional test reads the directory named by `FLAC_HASH_TEST_FILES`.

**Rejected alternative.** None recorded.

**Consequences.** `make test` needs podman. `scripts/with-postgres.sh` starts a throwaway Postgres for each run and removes it afterwards.
