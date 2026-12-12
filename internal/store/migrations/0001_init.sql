-- A submitter authenticates with an API key. Only the SHA-256 of the key is
-- stored. A disabled submitter's observations stop counting in lookups.
CREATE TABLE submitter (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	name text NOT NULL,
	key_hash bytea NOT NULL UNIQUE CHECK (octet_length(key_hash) = 32),
	created_at timestamptz NOT NULL DEFAULT now(),
	disabled_at timestamptz
);

-- One audio stream. The checks mirror the limits of model.Identity.
CREATE TABLE audio (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	md5 bytea NOT NULL
		CHECK (octet_length(md5) = 16 AND md5 <> '\x00000000000000000000000000000000'::bytea),
	sample_rate integer NOT NULL CHECK (sample_rate BETWEEN 1 AND 1048575),
	bits_per_sample smallint NOT NULL CHECK (bits_per_sample BETWEEN 4 AND 32),
	channels smallint NOT NULL CHECK (channels BETWEEN 1 AND 8),
	total_samples bigint NOT NULL CHECK (total_samples BETWEEN 1 AND 68719476735),
	-- Leading md5 column also serves lookups by bare MD5. INCLUDE (id) lets
	-- lookups and submits find the id without reading the table.
	UNIQUE (md5, sample_rate, bits_per_sample, channels, total_samples) INCLUDE (id)
);

-- One group of tracks sent together, such as one directory. content_hash
-- covers the whole ordered group, so a resubmission conflicts and is skipped.
CREATE TABLE submission (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	submitter_id bigint NOT NULL REFERENCES submitter,
	content_hash bytea NOT NULL CHECK (octet_length(content_hash) = 32),
	created_at timestamptz NOT NULL DEFAULT now(),
	UNIQUE (submitter_id, content_hash),
	-- Target of observation's composite foreign key.
	UNIQUE (id, submitter_id)
);

-- One track of a submission: the audio at this position is this recording,
-- optionally on this release as this track. Rows are never updated.
-- submitter_id and created_at copy the submission's, which never change, so
-- lookups need not join submission. The composite foreign key keeps
-- submitter_id equal to the submission's; created_at is the same transaction's
-- now().
CREATE TABLE observation (
	submission_id bigint NOT NULL,
	submitter_id bigint NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now(),
	position integer NOT NULL CHECK (position >= 0),
	audio_id bigint NOT NULL REFERENCES audio,
	recording_mbid uuid NOT NULL
		CHECK (recording_mbid <> '00000000-0000-0000-0000-000000000000'),
	release_mbid uuid
		CHECK (release_mbid <> '00000000-0000-0000-0000-000000000000'),
	track_mbid uuid
		CHECK (track_mbid <> '00000000-0000-0000-0000-000000000000'),
	PRIMARY KEY (submission_id, position),
	FOREIGN KEY (submission_id, submitter_id) REFERENCES submission (id, submitter_id)
);

CREATE INDEX observation_audio_id ON observation (audio_id);
