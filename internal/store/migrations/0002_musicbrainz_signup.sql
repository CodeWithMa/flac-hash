ALTER TABLE submitter
	ADD COLUMN musicbrainz_key bytea UNIQUE CHECK (octet_length(musicbrainz_key) = 32);
