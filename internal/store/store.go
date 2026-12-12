// Package store keeps submitters, audio and observations in Postgres and
// answers lookups by aggregating observations on read.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/model"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// MaxGroupSize bounds the tracks in one submission, and so the size of
	// one Submit transaction.
	MaxGroupSize = 1000
	// MaxLookupItems bounds the queries in one Lookup, and so the size of one
	// lookup statement.
	MaxLookupItems = 1000
)

var (
	ErrGroupSize    = fmt.Errorf("a group must hold 1 to %d tracks", MaxGroupSize)
	ErrTooManyItems = fmt.Errorf("a lookup takes at most %d items", MaxLookupItems)
	ErrUnauthorized = errors.New("unknown or disabled API key")
	ErrNotFound     = errors.New("no such submitter")
)

// SubmitterID is an opaque submitter number.
type SubmitterID int64

// Observation is one track of a submitted group: this audio is this
// recording, optionally on this release as this track.
type Observation struct {
	Audio     model.Identity
	Recording model.MBID
	Release   *model.MBID
	Track     *model.MBID
}

// Query asks for the audio with one full Identity, or for every audio that
// shares a bare MD5. Build one with QueryIdentity or QueryMD5.
type Query struct {
	md5      model.MD5
	identity *model.Identity
}

func QueryMD5(m model.MD5) Query { return Query{md5: m} }

func QueryIdentity(id model.Identity) Query { return Query{md5: id.MD5(), identity: &id} }

// Match is one audio that answers a Query, with its associations sorted by
// Submitters, highest first.
type Match struct {
	Audio        model.Identity
	Associations []Association
}

// Association is one distinct (recording, release, track) reported for an
// audio, with the number of distinct enabled submitters who reported it.
type Association struct {
	Recording  model.MBID
	Release    *model.MBID
	Track      *model.MBID
	Submitters int
	FirstSeen  time.Time
	LastSeen   time.Time
}

type Store struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Store { return &Store{pool} }

// CreateSubmitter adds a submitter and returns its API key. Only a hash of
// the key is stored, so this is the one time the key is available.
func (s *Store) CreateSubmitter(ctx context.Context, name string) (SubmitterID, string, error) {
	var raw [32]byte
	_, _ = rand.Read(raw[:])
	key := base64.RawURLEncoding.EncodeToString(raw[:])
	hash := sha256.Sum256([]byte(key))
	var id SubmitterID
	err := s.pool.QueryRow(ctx,
		"INSERT INTO submitter (name, key_hash) VALUES ($1, $2) RETURNING id",
		name, hash[:]).Scan(&id)
	if err != nil {
		return 0, "", err
	}
	return id, key, nil
}

// Authenticate returns the submitter that owns key. It returns
// ErrUnauthorized for an unknown key or a disabled submitter.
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

// DisableSubmitter stops the submitter's key from authenticating and their
// observations from counting in lookups. Nothing is deleted. Disabling twice
// keeps the first time.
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

const (
	submitSubmissionSQL = `
INSERT INTO submission (submitter_id, content_hash) VALUES ($1, $2)
ON CONFLICT (submitter_id, content_hash) DO NOTHING
RETURNING id`

	// Inserting in key order makes concurrent submitters that share audio
	// wait on each other in one order, so they cannot deadlock.
	submitAudioSQL = `
INSERT INTO audio (md5, sample_rate, bits_per_sample, channels, total_samples)
SELECT DISTINCT * FROM unnest($1::bytea[], $2::integer[], $3::smallint[], $4::smallint[], $5::bigint[])
ORDER BY 1, 2, 3, 4, 5
ON CONFLICT DO NOTHING`

	submitObservationSQL = `
INSERT INTO observation (submission_id, submitter_id, position, audio_id, recording_mbid, release_mbid, track_mbid)
SELECT $1, $2, g.ord - 1, a.id, g.recording, g.release, g.track
FROM unnest($3::bytea[], $4::integer[], $5::smallint[], $6::smallint[], $7::bigint[],
            $8::uuid[], $9::uuid[], $10::uuid[])
     WITH ORDINALITY AS g(md5, sample_rate, bits_per_sample, channels, total_samples,
                          recording, release, track, ord)
JOIN audio a USING (md5, sample_rate, bits_per_sample, channels, total_samples)`
)

// groupArrays holds a group column by column, as the submit statements take it.
type groupArrays struct {
	md5s                         [][]byte
	rates                        []int32
	bits, channels               []int16
	samples                      []int64
	recordings, releases, tracks []pgtype.UUID
}

func submitArgs(group []Observation) groupArrays {
	n := len(group)
	a := groupArrays{
		md5s:       make([][]byte, n),
		rates:      make([]int32, n),
		bits:       make([]int16, n),
		channels:   make([]int16, n),
		samples:    make([]int64, n),
		recordings: make([]pgtype.UUID, n),
		releases:   make([]pgtype.UUID, n),
		tracks:     make([]pgtype.UUID, n),
	}
	for i, o := range group {
		m := o.Audio.MD5()
		a.md5s[i] = m[:]
		a.rates[i] = int32(o.Audio.SampleRate())
		a.bits[i] = int16(o.Audio.BitsPerSample())
		a.channels[i] = int16(o.Audio.Channels())
		a.samples[i] = int64(o.Audio.TotalSamples())
		a.recordings[i] = uuid(&o.Recording)
		a.releases[i] = uuid(o.Release)
		a.tracks[i] = uuid(o.Track)
	}
	return a
}

// Submit records one group of observations, in order, for a submitter. The
// same submitter sending the same group again changes nothing and reports
// created false.
func (s *Store) Submit(ctx context.Context, submitter SubmitterID, group []Observation) (created bool, err error) {
	if len(group) == 0 || len(group) > MaxGroupSize {
		return false, ErrGroupSize
	}
	hash := contentHash(group)
	a := submitArgs(group)
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var submission int64
		err := tx.QueryRow(ctx, submitSubmissionSQL, submitter, hash[:]).Scan(&submission)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, submitAudioSQL, a.md5s, a.rates, a.bits, a.channels, a.samples); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, submitObservationSQL,
			submission, submitter, a.md5s, a.rates, a.bits, a.channels, a.samples, a.recordings, a.releases, a.tracks)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != int64(len(group)) {
			return fmt.Errorf("stored %d of %d observations", tag.RowsAffected(), len(group))
		}
		created = true
		return nil
	})
	return created, err
}

// contentHash is the SHA-256 of a canonical encoding of the ordered group.
// Changing the encoding makes old groups look new on resubmission, so it is
// versioned by its first byte.
func contentHash(group []Observation) [32]byte {
	buf := make([]byte, 0, 1+len(group)*(16+4+1+1+8+16+17+17))
	buf = append(buf, 1)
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

// lookupSQL answers every query of a batch in one statement. Each query row
// carries its 1-based input index; identity columns are NULL for a bare MD5.
// Only observations from enabled submitters count, and an audio with none
// does not match.
const lookupSQL = `
SELECT q.idx, a.md5, a.sample_rate, a.bits_per_sample, a.channels, a.total_samples,
       o.recording_mbid, o.release_mbid, o.track_mbid,
       count(DISTINCT o.submitter_id) AS submitters,
       min(o.created_at) AS first_seen,
       max(o.created_at) AS last_seen
FROM unnest($1::bytea[], $2::integer[], $3::smallint[], $4::smallint[], $5::bigint[])
     WITH ORDINALITY AS q(md5, sample_rate, bits_per_sample, channels, total_samples, idx)
JOIN audio a ON a.md5 = q.md5
     AND (q.sample_rate IS NULL
          OR (a.sample_rate, a.bits_per_sample, a.channels, a.total_samples)
           = (q.sample_rate, q.bits_per_sample, q.channels, q.total_samples))
JOIN observation o ON o.audio_id = a.id
JOIN submitter u ON u.id = o.submitter_id AND u.disabled_at IS NULL
GROUP BY q.idx, a.id, o.recording_mbid, o.release_mbid, o.track_mbid
ORDER BY q.idx, a.sample_rate, a.bits_per_sample, a.channels, a.total_samples,
         submitters DESC, first_seen, o.recording_mbid,
         o.release_mbid NULLS FIRST, o.track_mbid NULLS FIRST`

// Lookup answers each query with the audio it matches, one result per query
// in input order. An unknown query gets an empty result.
func (s *Store) Lookup(ctx context.Context, queries []Query) ([][]Match, error) {
	if len(queries) > MaxLookupItems {
		return nil, ErrTooManyItems
	}
	n := len(queries)
	md5s := make([][]byte, n)
	rates := make([]pgtype.Int4, n)
	bits := make([]pgtype.Int2, n)
	channels := make([]pgtype.Int2, n)
	samples := make([]pgtype.Int8, n)
	for i, q := range queries {
		md5s[i] = q.md5[:]
		if id := q.identity; id != nil {
			rates[i] = pgtype.Int4{Int32: int32(id.SampleRate()), Valid: true}
			bits[i] = pgtype.Int2{Int16: int16(id.BitsPerSample()), Valid: true}
			channels[i] = pgtype.Int2{Int16: int16(id.Channels()), Valid: true}
			samples[i] = pgtype.Int8{Int64: int64(id.TotalSamples()), Valid: true}
		}
	}

	results := make([][]Match, n)
	rows, _ := s.pool.Query(ctx, lookupSQL, md5s, rates, bits, channels, samples)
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
			matches := results[idx-1]
			if len(matches) == 0 || matches[len(matches)-1].Audio != audio {
				matches = append(matches, Match{Audio: audio})
			}
			last := &matches[len(matches)-1]
			last.Associations = append(last.Associations, a)
			results[idx-1] = matches
			return nil
		})
	if err != nil {
		return nil, err
	}
	return results, nil
}
