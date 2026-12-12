# 0022. Aim for 100 million audio rows on one modest server

**Context.** A public service would hold a large part of the world's FLAC libraries.

**Decision.** The target is about 100 million audio rows and a few hundred bulk lookups per second on one modest server.

**Rejected alternative.** None recorded.

**Consequences.** The target is not proven. On an 8-vCPU VM with 9 GB of RAM, with the client and the database on the same machine, at 1 million audio rows and 3 million claims: a warm lookup of 1000 items took 13.7 ms, one client measured p50 12.5 ms and p95 13.9 ms, 8 clients made 449 lookups of 1000 items per second, and a submit of 12 tracks took p50 2.4 ms. At 100 million rows the data will exceed RAM on a modest server, and performance will depend on RAM and on how skewed the lookups are. Rebuilding the claim table took about 2 minutes at 3 million claims. At public scale it would need a build-and-swap approach.
