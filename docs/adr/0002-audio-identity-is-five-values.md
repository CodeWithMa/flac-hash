# 0002. Identify audio by five values together

**Context.** Two different streams can share an MD5 only by collision, but the MD5 alone does not say what the stream is. STREAMINFO also gives the sample rate, the bits per sample, the channel count, and the total samples.

**Decision.** An audio identity is the MD5, the sample rate, the bits per sample, the channel count, and the total samples together. A lookup by bare MD5 is allowed and returns every audio that shares the MD5. An all-zero MD5 means the encoder did not set it, so it is never usable. A file whose total samples are unknown is rejected the same way, because its identity is incomplete.

**Rejected alternative.** None recorded.

**Consequences.** `flac-hash scan` reports such files as `md5_unset` or `length_unknown`, and lookup and submit skip them. The `audio` table has a unique key over all five values, and its checks refuse an all-zero MD5. The CLI always sends the full identity. `GET /v1/audio/{md5}` and a lookup item with only `md5` set do the bare-MD5 lookup.
