# 0001. Identify exact audio only

**Context.** The FLAC STREAMINFO block holds an MD5 of the decoded audio. It matches only bit-identical audio. Two rips with different drive offsets, a remaster, or a resample of the same recording have different MD5s.

**Decision.** flac-hash identifies exact audio and nothing else. Fuzzy matching is out of scope. The project complements AcoustID and does not replace it. It is fast, because it reads a header and decodes nothing. It is precise, because a match names the exact master.

**Rejected alternative.** Positioning flac-hash as a general "what song is this" service. The MD5 cannot answer that question for audio that differs by one sample.

**Consequences.** A file that nobody has submitted bit-identical audio for is unknown, even when the recording is well known. Users who need fuzzy identification use AcoustID.
