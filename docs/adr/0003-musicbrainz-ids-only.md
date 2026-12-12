# 0003. Store MusicBrainz IDs only

**Context.** The original brief asked to store artist, title, album, track number, and MusicBrainz IDs. MusicBrainz already keeps a curated catalogue, and Picard writes its IDs into the files it tags.

**Decision.** Submissions carry MusicBrainz IDs only. The recording ID is required. The release ID and the track ID are optional. They come from the tags Picard writes: `MUSICBRAINZ_TRACKID` for the recording, `MUSICBRAINZ_ALBUMID` for the release, and `MUSICBRAINZ_RELEASETRACKID` for the track. No artist, title, or album text is stored, and flac-hash keeps no catalogue of its own. The project owner chose this over the brief.

**Rejected alternative.** Storing free-text tags. That would cover untagged music, but it would collect messy data and duplicate the work of MusicBrainz.

**Consequences.** Files without MBIDs cannot be submitted. `flac-hash submit` skips them as `no_recording_mbid` and points to Picard.
