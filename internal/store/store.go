package store

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/model"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	MaxGroupSize            = 1000
	MaxLookupItems          = 1000
	MaxClaimsPerAudio       = 8
	MaxAudioPerQuery        = 20
	MaxAssociationsPerAudio = 50
	DefaultLookupTimeout    = 5 * time.Second
)

var (
	ErrGroupSize     = fmt.Errorf("a group must hold 1 to %d tracks", MaxGroupSize)
	ErrTooManyItems  = fmt.Errorf("a lookup takes at most %d items", MaxLookupItems)
	ErrUnauthorized  = errors.New("unknown or disabled API key")
	ErrNotFound      = errors.New("no such submitter")
	ErrNotDisabled   = errors.New("submitter is not disabled")
	ErrDisabled      = errors.New("submitter is disabled")
	ErrLookupTimeout = errors.New("lookup timed out")
)

type SubmitterID int64

type Observation struct {
	Audio     model.Identity
	Recording model.MBID
	Release   *model.MBID
	Track     *model.MBID
}

type Query struct {
	md5      model.MD5
	identity model.Identity
	full     bool
}

func QueryMD5(m model.MD5) Query { return Query{md5: m} }

func QueryIdentity(id model.Identity) Query { return Query{md5: id.MD5(), identity: id, full: true} }

type Result struct {
	Matches   []Match
	Truncated bool
}

type Match struct {
	Audio        model.Identity
	Associations []Association
	Truncated    bool
}

type Association struct {
	Recording  model.MBID
	Release    *model.MBID
	Track      *model.MBID
	Submitters int
	FirstSeen  time.Time
	LastSeen   time.Time
}

type SubmitResult struct {
	Created       bool
	DroppedClaims int
}

type Options struct {
	LookupTimeout time.Duration
}

type Store struct {
	pool          *pgxpool.Pool
	lookupTimeout time.Duration
}

func New(pool *pgxpool.Pool, opts Options) *Store {
	return &Store{pool, cmp.Or(opts.LookupTimeout, DefaultLookupTimeout)}
}

func newKey() (key string, hash [32]byte) {
	var raw [32]byte
	_, _ = rand.Read(raw[:])
	key = base64.RawURLEncoding.EncodeToString(raw[:])
	return key, sha256.Sum256([]byte(key))
}

func (s *Store) CreateSubmitter(ctx context.Context, name string) (SubmitterID, string, error) {
	key, hash := newKey()
	var id SubmitterID
	err := s.pool.QueryRow(ctx,
		"INSERT INTO submitter (name, key_hash) VALUES ($1, $2) RETURNING id",
		name, hash[:]).Scan(&id)
	if err != nil {
		return 0, "", err
	}
	return id, key, nil
}

const signUpSQL = `
INSERT INTO submitter (name, key_hash, musicbrainz_key) VALUES ('musicbrainz', $1, $2)
ON CONFLICT (musicbrainz_key) DO UPDATE SET key_hash = excluded.key_hash
WHERE submitter.disabled_at IS NULL
RETURNING id`

func (s *Store) SignUp(ctx context.Context, musicbrainzKey [32]byte) (SubmitterID, string, error) {
	key, hash := newKey()
	var id SubmitterID
	err := s.pool.QueryRow(ctx, signUpSQL, hash[:], musicbrainzKey[:]).Scan(&id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, "", ErrDisabled
	case err != nil:
		return 0, "", err
	}
	return id, key, nil
}

func (s *Store) AnonymousSubmitter(ctx context.Context) (SubmitterID, error) {
	var id SubmitterID
	err := s.pool.QueryRow(ctx, `
INSERT INTO submitter (name, anonymous) VALUES ('anonymous', true)
ON CONFLICT (anonymous) WHERE anonymous DO UPDATE SET name = submitter.name
RETURNING id`).Scan(&id)
	return id, err
}

func (s *Store) Authenticate(ctx context.Context, key string) (SubmitterID, error) {
	hash := sha256.Sum256([]byte(key))
	var id SubmitterID
	err := s.pool.QueryRow(ctx,
		"SELECT id FROM submitter WHERE key_hash = $1 AND disabled_at IS NULL",
		hash[:]).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrUnauthorized
	}
	return id, err
}

func (s *Store) DisableSubmitter(ctx context.Context, id SubmitterID) error {
	tag, err := s.pool.Exec(ctx,
		"UPDATE submitter SET disabled_at = coalesce(disabled_at, now()) WHERE id = $1", id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

const purgeSQL = `
DELETE FROM claim c
USING (SELECT DISTINCT o.audio_id
       FROM submission s JOIN observation o ON o.submission_id = s.id
       WHERE s.submitter_id = $1) x
WHERE c.audio_id = x.audio_id AND c.submitter_id = $1`

func (s *Store) PurgeClaims(ctx context.Context, id SubmitterID) (int64, error) {
	var purged int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var disabled bool
		err := tx.QueryRow(ctx, "SELECT disabled_at IS NOT NULL FROM submitter WHERE id = $1", id).Scan(&disabled)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return err
		case !disabled:
			return ErrNotDisabled
		}
		tag, err := tx.Exec(ctx, purgeSQL, id)
		purged = tag.RowsAffected()
		return err
	})
	return purged, err
}

const rebuildSQL = `
INSERT INTO claim (audio_id, submitter_id, association_id, first_seen, last_seen)
SELECT audio_id, submitter_id, association_id, first_seen, last_seen
FROM (
	SELECT o.audio_id, s.submitter_id, o.association_id,
	       min(s.created_at) AS first_seen, max(s.created_at) AS last_seen,
	       row_number() OVER (PARTITION BY o.audio_id, s.submitter_id
	                          ORDER BY min(ARRAY[s.id, o.position])) AS rank
	FROM observation o
	JOIN submission s ON s.id = o.submission_id
	JOIN submitter u ON u.id = s.submitter_id AND u.disabled_at IS NULL
	GROUP BY o.audio_id, s.submitter_id, o.association_id
) pairs
WHERE rank <= $1`

// Lookups keep reading the old claims until RebuildClaims commits, and
// Submits wait for it.
func (s *Store) RebuildClaims(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "LOCK TABLE claim IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM claim"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, rebuildSQL, MaxClaimsPerAudio)
		return err
	})
}

const (
	// Locking the submitter row serialises one submitter's Submits, which
	// keeps the claim cap exact, and makes DisableSubmitter wait for them.
	submitLockSubmitterSQL = `SELECT disabled_at IS NULL FROM submitter WHERE id = $1 FOR NO KEY UPDATE`

	submitSubmissionSQL = `
INSERT INTO submission (submitter_id, content_hash) VALUES ($1, $2)
ON CONFLICT (submitter_id, content_hash) DO NOTHING
RETURNING id`

	submitLockAudioSQL = `
SELECT a.id, a.md5, a.sample_rate, a.bits_per_sample, a.channels, a.total_samples
FROM audio a
JOIN unnest($1::bytea[], $2::integer[], $3::smallint[], $4::smallint[], $5::bigint[])
     AS g(md5, sample_rate, bits_per_sample, channels, total_samples)
     USING (md5, sample_rate, bits_per_sample, channels, total_samples)
ORDER BY a.md5, a.sample_rate, a.bits_per_sample, a.channels, a.total_samples
FOR KEY SHARE OF a`

	// Inserting in key order makes concurrent submitters that share audio
	// wait on each other in one order, so they cannot deadlock. A row
	// inserted here is locked by this transaction until it ends.
	submitAudioSQL = `
INSERT INTO audio (md5, sample_rate, bits_per_sample, channels, total_samples)
SELECT * FROM unnest($1::bytea[], $2::integer[], $3::smallint[], $4::smallint[], $5::bigint[])
ORDER BY 1, 2, 3, 4, 5
ON CONFLICT DO NOTHING
RETURNING id, md5, sample_rate, bits_per_sample, channels, total_samples`

	submitAssociationSQL = `
INSERT INTO association (recording_mbid, release_mbid, track_mbid)
SELECT DISTINCT * FROM unnest($1::uuid[], $2::uuid[], $3::uuid[])
ORDER BY 1, 2, 3
ON CONFLICT DO NOTHING`

	submitClaimSQL = `
WITH g AS (
	SELECT g.ord - 1 AS position, g.audio_id, r.id AS association_id
	FROM unnest($3::bigint[], $4::uuid[], $5::uuid[], $6::uuid[])
	     WITH ORDINALITY AS g(audio_id, recording, release, track, ord)
	JOIN association r
	  ON r.recording_mbid = g.recording
	 AND coalesce(r.release_mbid, '00000000-0000-0000-0000-000000000000')
	   = coalesce(g.release, '00000000-0000-0000-0000-000000000000')
	 AND coalesce(r.track_mbid, '00000000-0000-0000-0000-000000000000')
	   = coalesce(g.track, '00000000-0000-0000-0000-000000000000')
),
stored AS (
	INSERT INTO observation (submission_id, position, audio_id, association_id)
	SELECT $1, position, audio_id, association_id FROM g
	RETURNING 1
),
pairs AS (
	SELECT audio_id, association_id, min(position) AS first_position
	FROM g GROUP BY audio_id, association_id
),
ranked AS (
	SELECT p.audio_id, p.association_id, c.audio_id IS NOT NULL AS held,
	       row_number() OVER (PARTITION BY p.audio_id, c.audio_id IS NULL
	                          ORDER BY p.first_position) AS rank
	FROM pairs p
	LEFT JOIN claim c
	  ON c.audio_id = p.audio_id AND c.submitter_id = $2 AND c.association_id = p.association_id
),
claimed AS (
	INSERT INTO claim (audio_id, submitter_id, association_id, first_seen, last_seen)
	SELECT r.audio_id, $2, r.association_id, now(), now()
	FROM ranked r
	WHERE r.held
	   OR r.rank + (SELECT count(*) FROM claim c WHERE c.audio_id = r.audio_id AND c.submitter_id = $2) <= $7
	ON CONFLICT (audio_id, submitter_id, association_id) DO UPDATE
	SET first_seen = least(claim.first_seen, excluded.first_seen),
	    last_seen = greatest(claim.last_seen, excluded.last_seen)
	RETURNING 1
)
SELECT (SELECT count(*) FROM stored), (SELECT count(*) FROM pairs) - (SELECT count(*) FROM claimed)`
)

func (s *Store) Submit(ctx context.Context, submitter SubmitterID, group []Observation) (SubmitResult, error) {
	if len(group) == 0 || len(group) > MaxGroupSize {
		return SubmitResult{}, ErrGroupSize
	}
	hash := contentHash(group)
	n := len(group)
	recordings := make([]pgtype.UUID, n)
	releases := make([]pgtype.UUID, n)
	tracks := make([]pgtype.UUID, n)
	for i, o := range group {
		recordings[i], releases[i], tracks[i] = uuid(&o.Recording), uuid(o.Release), uuid(o.Track)
	}

	var res SubmitResult
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var enabled bool
		err := tx.QueryRow(ctx, submitLockSubmitterSQL, submitter).Scan(&enabled)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !enabled {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		var submission int64
		err = tx.QueryRow(ctx, submitSubmissionSQL, submitter, hash[:]).Scan(&submission)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		ids, err := lockAudio(ctx, tx, group)
		if err != nil {
			return err
		}
		audio := make([]int64, n)
		for i, o := range group {
			audio[i] = ids[o.Audio]
		}
		if _, err := tx.Exec(ctx, submitAssociationSQL, recordings, releases, tracks); err != nil {
			return err
		}
		var stored int
		err = tx.QueryRow(ctx, submitClaimSQL, submission, submitter, audio, recordings, releases, tracks, MaxClaimsPerAudio).
			Scan(&stored, &res.DroppedClaims)
		if err != nil {
			return err
		}
		if stored != n {
			return fmt.Errorf("stored %d of %d observations", stored, n)
		}
		res.Created = true
		return nil
	})
	return res, err
}

func lockAudio(ctx context.Context, tx pgx.Tx, group []Observation) (map[model.Identity]int64, error) {
	ids := make(map[model.Identity]int64, len(group))
	scan := func(rows pgx.Rows) error {
		var (
			id      int64
			md5     []byte
			rate    int32
			bps, ch int16
			total   int64
		)
		_, err := pgx.ForEachRow(rows, []any{&id, &md5, &rate, &bps, &ch, &total}, func() error {
			audio, err := model.NewIdentity(model.MD5(md5), uint32(rate), uint8(bps), uint8(ch), uint64(total))
			ids[audio] = id
			return err
		})
		return err
	}
	unknown := func() []model.Identity {
		var missing []model.Identity
		listed := make(map[model.Identity]bool)
		for _, o := range group {
			if _, ok := ids[o.Audio]; !ok && !listed[o.Audio] {
				listed[o.Audio] = true
				missing = append(missing, o.Audio)
			}
		}
		return missing
	}
	for range 10 {
		missing := unknown()
		if len(missing) == 0 {
			return ids, nil
		}
		md5s, rates, bits, channels, samples := identityArrays(missing)
		rows, _ := tx.Query(ctx, submitLockAudioSQL, md5s, rates, bits, channels, samples)
		if err := scan(rows); err != nil {
			return nil, err
		}
		if missing = unknown(); len(missing) == 0 {
			return ids, nil
		}
		md5s, rates, bits, channels, samples = identityArrays(missing)
		rows, _ = tx.Query(ctx, submitAudioSQL, md5s, rates, bits, channels, samples)
		if err := scan(rows); err != nil {
			return nil, err
		}
	}
	return nil, errors.New("audio rows kept changing under Submit")
}

func identityArrays(ids []model.Identity) (md5s [][]byte, rates []int32, bits, channels []int16, samples []int64) {
	for _, id := range ids {
		m := id.MD5()
		md5s = append(md5s, m[:])
		rates = append(rates, int32(id.SampleRate()))
		bits = append(bits, int16(id.BitsPerSample()))
		channels = append(channels, int16(id.Channels()))
		samples = append(samples, int64(id.TotalSamples()))
	}
	return
}

const contentHashEncodingVersion byte = 1

func contentHash(group []Observation) [32]byte {
	buf := make([]byte, 0, 1+len(group)*(16+4+1+1+8+16+17+17))
	buf = append(buf, contentHashEncodingVersion)
	for _, o := range group {
		m := o.Audio.MD5()
		buf = append(buf, m[:]...)
		buf = binary.BigEndian.AppendUint32(buf, o.Audio.SampleRate())
		buf = append(buf, o.Audio.BitsPerSample(), o.Audio.Channels())
		buf = binary.BigEndian.AppendUint64(buf, o.Audio.TotalSamples())
		rec := o.Recording.Bytes()
		buf = append(buf, rec[:]...)
		for _, opt := range []*model.MBID{o.Release, o.Track} {
			if opt == nil {
				buf = append(buf, 0)
				continue
			}
			b := opt.Bytes()
			buf = append(buf, 1)
			buf = append(buf, b[:]...)
		}
	}
	return sha256.Sum256(buf)
}

func uuid(id *model.MBID) pgtype.UUID {
	if id == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: id.Bytes(), Valid: true}
}

func mbid(u pgtype.UUID) (*model.MBID, error) {
	if !u.Valid {
		return nil, nil
	}
	id, err := model.MBIDFromBytes(u.Bytes)
	return &id, err
}

const lookupSQL = `
WITH disabled AS (
	SELECT id FROM submitter WHERE disabled_at IS NOT NULL
),
q AS (
	SELECT * FROM unnest($1::bytea[], $2::integer[], $3::smallint[], $4::smallint[], $5::bigint[])
	       WITH ORDINALITY AS q(md5, sample_rate, bits_per_sample, channels, total_samples, idx)
),
matched AS (
	SELECT q.idx, a.id, a.md5, a.sample_rate, a.bits_per_sample, a.channels, a.total_samples,
	       row_number() OVER (PARTITION BY q.idx
	                          ORDER BY n.submitters DESC, a.sample_rate, a.bits_per_sample,
	                                   a.channels, a.total_samples) AS rank
	FROM q
	JOIN audio a ON a.md5 = q.md5
	     AND (q.sample_rate IS NULL
	          OR (a.sample_rate, a.bits_per_sample, a.channels, a.total_samples)
	           = (q.sample_rate, q.bits_per_sample, q.channels, q.total_samples))
	CROSS JOIN LATERAL (
		SELECT count(DISTINCT c.submitter_id) AS submitters
		FROM claim c
		WHERE c.audio_id = a.id AND c.submitter_id NOT IN (SELECT id FROM disabled)
	) n
	WHERE n.submitters > 0
)
SELECT m.idx, m.md5, m.sample_rate, m.bits_per_sample, m.channels, m.total_samples,
       x.recording_mbid, x.release_mbid, x.track_mbid, x.submitters, x.first_seen, x.last_seen
FROM matched m
CROSS JOIN LATERAL (
	SELECT r.recording_mbid, r.release_mbid, r.track_mbid,
	       count(*) AS submitters, min(c.first_seen) AS first_seen, max(c.last_seen) AS last_seen
	FROM claim c
	JOIN association r ON r.id = c.association_id
	WHERE c.audio_id = m.id AND c.submitter_id NOT IN (SELECT id FROM disabled)
	GROUP BY r.id
	ORDER BY submitters DESC, first_seen, r.recording_mbid,
	         r.release_mbid NULLS FIRST, r.track_mbid NULLS FIRST
	LIMIT $7
) x
WHERE m.rank <= $6
ORDER BY m.idx, m.rank, x.submitters DESC, x.first_seen, x.recording_mbid,
         x.release_mbid NULLS FIRST, x.track_mbid NULLS FIRST`

func (s *Store) Lookup(ctx context.Context, queries []Query) ([]Result, error) {
	if len(queries) > MaxLookupItems {
		return nil, ErrTooManyItems
	}
	if len(queries) == 0 {
		return []Result{}, nil
	}
	var unique []Query
	position := make([]int, len(queries))
	seen := make(map[Query]int, len(queries))
	for i, q := range queries {
		k, ok := seen[q]
		if !ok {
			k = len(unique)
			seen[q] = k
			unique = append(unique, q)
		}
		position[i] = k
	}

	n := len(unique)
	md5s := make([][]byte, n)
	rates := make([]pgtype.Int4, n)
	bits := make([]pgtype.Int2, n)
	channels := make([]pgtype.Int2, n)
	samples := make([]pgtype.Int8, n)
	for i, q := range unique {
		md5s[i] = q.md5[:]
		if q.full {
			id := q.identity
			rates[i] = pgtype.Int4{Int32: int32(id.SampleRate()), Valid: true}
			bits[i] = pgtype.Int2{Int16: int16(id.BitsPerSample()), Valid: true}
			channels[i] = pgtype.Int2{Int16: int16(id.Channels()), Valid: true}
			samples[i] = pgtype.Int8{Int64: int64(id.TotalSamples()), Valid: true}
		}
	}

	results := make([]Result, n)
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		timeout := strconv.FormatInt(s.lookupTimeout.Milliseconds(), 10)
		if _, err := tx.Exec(ctx, "SELECT set_config('statement_timeout', $1, true)", timeout); err != nil {
			return err
		}
		rows, _ := tx.Query(ctx, lookupSQL, md5s, rates, bits, channels, samples,
			onePastCap(MaxAudioPerQuery), onePastCap(MaxAssociationsPerAudio))
		return collectLookup(rows, results)
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "57014" && ctx.Err() == nil {
		return nil, fmt.Errorf("%w: %w", ErrLookupTimeout, err)
	}
	if err != nil {
		return nil, err
	}

	out := make([]Result, len(queries))
	for i, k := range position {
		out[i] = results[k]
	}
	return out, nil
}

func onePastCap(limit int) int { return limit + 1 }

func collectLookup(rows pgx.Rows, results []Result) error {
	var (
		idx           int64
		md5           []byte
		rate          int32
		bps, ch       int16
		total         int64
		rec, rel, trk pgtype.UUID
		a             Association
	)
	_, err := pgx.ForEachRow(rows,
		[]any{&idx, &md5, &rate, &bps, &ch, &total, &rec, &rel, &trk, &a.Submitters, &a.FirstSeen, &a.LastSeen},
		func() error {
			audio, err := model.NewIdentity(model.MD5(md5), uint32(rate), uint8(bps), uint8(ch), uint64(total))
			if err != nil {
				return err
			}
			r := &results[idx-1]
			if len(r.Matches) == 0 || r.Matches[len(r.Matches)-1].Audio != audio {
				if rowPastCap := len(r.Matches) == MaxAudioPerQuery; rowPastCap {
					r.Truncated = true
					return nil
				}
				r.Matches = append(r.Matches, Match{Audio: audio})
			}
			m := &r.Matches[len(r.Matches)-1]
			if rowPastCap := len(m.Associations) == MaxAssociationsPerAudio; rowPastCap {
				m.Truncated = true
				return nil
			}
			recording, err := mbid(rec)
			if err != nil {
				return err
			}
			a.Recording = *recording
			if a.Release, err = mbid(rel); err != nil {
				return err
			}
			if a.Track, err = mbid(trk); err != nil {
				return err
			}
			m.Associations = append(m.Associations, a)
			return nil
		})
	return err
}
