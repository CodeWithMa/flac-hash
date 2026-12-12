CREATE TABLE submitter (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	name text NOT NULL,
	key_hash bytea UNIQUE CHECK (octet_length(key_hash) = 32),
	anonymous boolean NOT NULL DEFAULT false,
	created_at timestamptz NOT NULL DEFAULT now(),
	disabled_at timestamptz,
	CHECK ((key_hash IS NULL) = anonymous)
);

CREATE UNIQUE INDEX submitter_anonymous ON submitter (anonymous) WHERE anonymous;

CREATE INDEX submitter_disabled ON submitter (id) WHERE disabled_at IS NOT NULL;

CREATE TABLE audio (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	md5 bytea NOT NULL
		CHECK (octet_length(md5) = 16 AND md5 <> '\x00000000000000000000000000000000'::bytea),
	sample_rate integer NOT NULL CHECK (sample_rate BETWEEN 1 AND 1048575),
	bits_per_sample smallint NOT NULL CHECK (bits_per_sample BETWEEN 4 AND 32),
	channels smallint NOT NULL CHECK (channels BETWEEN 1 AND 8),
	total_samples bigint NOT NULL CHECK (total_samples BETWEEN 1 AND 68719476735),
	UNIQUE (md5, sample_rate, bits_per_sample, channels, total_samples) INCLUDE (id)
);

-- One distinct (recording, release, track). Absent IDs are NULL, and the
-- unique index maps NULL to the nil UUID, which the checks keep out of real
-- values. That makes absent IDs equal for uniqueness, like NULLS NOT DISTINCT,
-- and unlike NULLS NOT DISTINCT it lets an equality join find a row by index.
CREATE TABLE association (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	recording_mbid uuid NOT NULL
		CHECK (recording_mbid <> '00000000-0000-0000-0000-000000000000'),
	release_mbid uuid
		CHECK (release_mbid <> '00000000-0000-0000-0000-000000000000'),
	track_mbid uuid
		CHECK (track_mbid <> '00000000-0000-0000-0000-000000000000')
);

CREATE UNIQUE INDEX association_key ON association (
	recording_mbid,
	coalesce(release_mbid, '00000000-0000-0000-0000-000000000000'),
	coalesce(track_mbid, '00000000-0000-0000-0000-000000000000')
) INCLUDE (id);

CREATE TABLE submission (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	submitter_id bigint NOT NULL REFERENCES submitter,
	content_hash bytea NOT NULL CHECK (octet_length(content_hash) = 32),
	created_at timestamptz NOT NULL DEFAULT now(),
	UNIQUE (submitter_id, content_hash)
);

CREATE TABLE observation (
	submission_id bigint NOT NULL REFERENCES submission,
	position integer NOT NULL CHECK (position >= 0),
	audio_id bigint NOT NULL REFERENCES audio,
	association_id bigint NOT NULL REFERENCES association,
	PRIMARY KEY (submission_id, position)
);

CREATE TABLE claim (
	audio_id bigint NOT NULL REFERENCES audio,
	submitter_id bigint NOT NULL REFERENCES submitter,
	association_id bigint NOT NULL REFERENCES association,
	first_seen timestamptz NOT NULL,
	last_seen timestamptz NOT NULL,
	PRIMARY KEY (audio_id, submitter_id, association_id)
);
