# Project: FLAC Hash Database

Build an open-source tool and potentially a public API service for identifying music using the MD5 checksum embedded in FLAC files.

## Core concept

FLAC's STREAMINFO block contains an MD5 checksum of the uncompressed audio samples. Use this checksum as the primary identifier to match tracks across different FLAC files, independent of tags, artwork and compression settings.

## Main features

- **CLI tool:** Scan local FLAC libraries, extract STREAMINFO MD5 checksums and relevant audio properties.
- **Lookup API:** Accept an MD5 checksum and return matching song information.
- **Crowdsourced database:** Allow users and tools to submit checksum-to-track associations.
- **Music metadata:** Store artist, title, album, track number, and MusicBrainz Recording/Release IDs where available.
- **Multiple matches:** One checksum may belong to multiple releases. Preserve all known associations rather than assuming one definitive match.
- **No audio uploads:** Only checksums, metadata and relevant technical properties are submitted.

## Important considerations

- Ignore unset STREAMINFO checksums (all zeros).
- Store sample rate, bit depth, channel count and total samples alongside the checksum.
- Validate submissions and prevent database spam.
- Design the API and database for efficient bulk lookups.
- Keep the service open, self-hostable and easy to contribute to.

## First milestone

Start with a well-designed technical architecture and a working MVP: database, checksum extraction CLI, submission endpoint and lookup API. Prioritize correctness, maintainability, extensive tests and a clear path to scaling the public service.

You have freedom to choose the implementation language, frameworks and architecture. Document important design decisions.
