//go:build loadtest

// Loads a synthetic dataset and measures lookups and submits against it. Run
// it with scripts/bench-store.sh. It is not part of `make check`.
package store

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/model"
	"github.com/CodeWithMa/flac-hash/internal/pgtest"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	groupSize = 12
	passes    = 3 // each group is submitted by this many submitters
)

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return v
	}
	return def
}

func TestLoad(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	audioRows := envInt("LOAD_AUDIO", 2_000_000) / groupSize * groupSize
	load(t, pool, audioRows)
	s := New(pool, Options{})

	rng := rand.New(rand.NewPCG(42, 0))
	args := lookupArgs(t, rng, audioRows)
	explain(t, pool, "bulk lookup, 1000 items", lookupSQL, args...)
	explain(t, pool, "bulk lookup, 1000 items, again with the same items", lookupSQL, args...)

	timeLookups(t, s, rng, audioRows)
	explainSubmit(t, pool, rng, audioRows)
	timeSubmits(t, s, pool, rng, audioRows)

	start := time.Now()
	if err := s.RebuildClaims(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("RebuildClaims of the loaded history: %v", time.Since(start).Round(time.Millisecond))
}

// load writes audioRows audio rows, 1000 submitters, and passes submissions
// of every 12-track group, each pass by a different submitter. Pass 1 leaves
// out release and track on a third of the groups, and pass 2 reports another
// recording for a tenth of the tracks. Track i of the load has association
// i+1, i+1+audioRows without release and track, and i+1+2*audioRows with the
// other recording. Claims are derived with rebuildSQL.
func load(t *testing.T, pool *pgxpool.Pool, audioRows int) {
	ctx := context.Background()
	groups := audioRows / groupSize
	start := time.Now()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for _, step := range []struct{ name, sql string }{
		{"skip FK triggers", "SET session_replication_role = replica"},
		{"submitters", `INSERT INTO submitter (name, key_hash)
			SELECT 's' || i, sha256(('key' || i)::bytea) FROM generate_series(1, 1000) i`},
		{"audio", fmt.Sprintf(`INSERT INTO audio (md5, sample_rate, bits_per_sample, channels, total_samples)
			SELECT substr(sha256(('audio' || i)::bytea), 1, 16),
			       CASE WHEN i %% 10 = 0 THEN 96000 ELSE 44100 END,
			       CASE WHEN i %% 10 = 0 THEN 24 ELSE 16 END,
			       2, 1000000 + i
			FROM generate_series(1, %d) i`, audioRows)},
		{"submissions", fmt.Sprintf(`INSERT INTO submission (id, submitter_id, content_hash, created_at)
			OVERRIDING SYSTEM VALUE
			SELECT p * %[1]d + g + 1, 1 + (g * 7 + p * 131) %% 1000, sha256((p || ':' || g)::bytea),
			       now() - (p * 30 + g %% 30) * interval '1 day'
			FROM generate_series(0, %[2]d) p, generate_series(0, %[1]d - 1) g`, groups, passes-1)},
		{"submission sequence", "SELECT setval(pg_get_serial_sequence('submission', 'id'), (SELECT max(id) FROM submission))"},
		{"associations", fmt.Sprintf(`INSERT INTO association (id, recording_mbid, release_mbid, track_mbid)
			OVERRIDING SYSTEM VALUE
			SELECT i + 1, md5('rec' || i)::uuid, md5('rel' || i / %[2]d)::uuid, md5('trk' || i)::uuid
			FROM generate_series(0, %[1]d - 1) i
			UNION ALL
			SELECT %[1]d + i + 1, md5('rec' || i)::uuid, NULL, NULL
			FROM generate_series(0, %[1]d - 1) i WHERE i / %[2]d %% 3 = 0
			UNION ALL
			SELECT 2 * %[1]d + i + 1, md5('rec' || i || 'alt')::uuid, md5('rel' || i / %[2]d)::uuid, md5('trk' || i)::uuid
			FROM generate_series(0, %[1]d - 1) i WHERE i %% 10 = 0`, audioRows, groupSize)},
		{"association sequence", "SELECT setval(pg_get_serial_sequence('association', 'id'), (SELECT max(id) FROM association))"},
		{"observations", fmt.Sprintf(`INSERT INTO observation (submission_id, position, audio_id, association_id)
			SELECT p * %[1]d + g + 1, k, i + 1,
			       CASE WHEN p = 1 AND g %% 3 = 0 THEN %[4]d + i + 1
			            WHEN p = 2 AND i %% 10 = 0 THEN 2 * %[4]d + i + 1
			            ELSE i + 1 END
			FROM generate_series(0, %[3]d) p, generate_series(0, %[1]d - 1) g, generate_series(0, %[2]d - 1) k,
			     LATERAL (SELECT g * %[2]d + k AS i) t`,
			groups, groupSize, passes-1, audioRows)},
		{"claims", strings.Replace(rebuildSQL, "$1", strconv.Itoa(MaxClaimsPerAudio), 1)},
		{"restore FK triggers", "SET session_replication_role = DEFAULT"},
		{"vacuum analyze", "VACUUM (ANALYZE)"},
	} {
		stepStart := time.Now()
		if _, err := conn.Exec(ctx, step.sql); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		t.Logf("load %-20s %v", step.name, time.Since(stepStart).Round(time.Millisecond))
	}
	var associations, claims int
	if err := conn.QueryRow(ctx, "SELECT (SELECT count(*) FROM association), (SELECT count(*) FROM claim)").Scan(&associations, &claims); err != nil {
		t.Fatal(err)
	}
	t.Logf("loaded %d audio, %d associations, %d submissions, %d observations, %d claims in %v",
		audioRows, associations, groups*passes, audioRows*passes, claims, time.Since(start).Round(time.Second))

	rows, _ := pool.Query(ctx, `SELECT relname, pg_size_pretty(pg_relation_size(oid))
		FROM pg_class WHERE relnamespace = 'public'::regnamespace AND relkind IN ('r', 'i') ORDER BY pg_relation_size(oid) DESC`)
	sizes, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (string, error) {
		var name, size string
		err := r.Scan(&name, &size)
		return name + " " + size, err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("relation sizes: %s", strings.Join(sizes, ", "))
}

// loadedAudio returns the identity of the i-th loaded audio, 1-based.
func loadedAudio(t *testing.T, i int) model.Identity {
	sum := sha256.Sum256([]byte("audio" + strconv.Itoa(i)))
	rate, bits := uint32(44100), uint8(16)
	if i%10 == 0 {
		rate, bits = 96000, 24
	}
	id, err := model.NewIdentity(model.MD5(sum[:16]), rate, bits, 2, uint64(1000000+i))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// lookupBatch is 1000 random items: 45% full identities, 45% bare MD5s of
// loaded audio, and 10% unknown MD5s.
func lookupBatch(t *testing.T, rng *rand.Rand, audioRows int) []Query {
	queries := make([]Query, MaxLookupItems)
	for i := range queries {
		switch r := rng.IntN(20); {
		case r < 9:
			queries[i] = QueryIdentity(loadedAudio(t, 1+rng.IntN(audioRows)))
		case r < 18:
			queries[i] = QueryMD5(loadedAudio(t, 1+rng.IntN(audioRows)).MD5())
		default:
			var m model.MD5
			for j := range m {
				m[j] = byte(rng.Uint32())
			}
			queries[i] = QueryMD5(m)
		}
	}
	return queries
}

func lookupArgs(t *testing.T, rng *rand.Rand, audioRows int) []any {
	queries := lookupBatch(t, rng, audioRows)
	md5s := make([][]byte, len(queries))
	rates := make([]*int32, len(queries))
	bits := make([]*int16, len(queries))
	channels := make([]*int16, len(queries))
	samples := make([]*int64, len(queries))
	for i, q := range queries {
		md5s[i] = q.md5[:]
		if id := q.identity; id != (model.Identity{}) {
			r, b, c, s := int32(id.SampleRate()), int16(id.BitsPerSample()), int16(id.Channels()), int64(id.TotalSamples())
			rates[i], bits[i], channels[i], samples[i] = &r, &b, &c, &s
		}
	}
	return []any{md5s, rates, bits, channels, samples, MaxAudioPerQuery + 1, MaxAssociationsPerAudio + 1}
}

func explain(t *testing.T, db interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, title, sql string, args ...any) {
	rows, _ := db.Query(context.Background(), "EXPLAIN (ANALYZE, BUFFERS, SETTINGS) "+sql, args...)
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", title, err)
	}
	t.Logf("EXPLAIN %s\n%s", title, strings.Join(lines, "\n"))
}

func percentiles(d []time.Duration) string {
	slices.Sort(d)
	p := func(q float64) time.Duration { return d[int(q*float64(len(d)-1))].Round(10 * time.Microsecond) }
	return fmt.Sprintf("n=%d min=%v p50=%v p95=%v p99=%v max=%v", len(d), d[0], p(0.5), p(0.95), p(0.99), d[len(d)-1])
}

func timeLookups(t *testing.T, s *Store, rng *rand.Rand, audioRows int) {
	ctx := context.Background()
	batches := make([][]Query, 300)
	for i := range batches {
		batches[i] = lookupBatch(t, rng, audioRows)
	}
	// Warm the pool's connections and the statement cache.
	if _, err := s.Lookup(ctx, batches[0]); err != nil {
		t.Fatal(err)
	}
	var matched int
	durations := make([]time.Duration, len(batches))
	for i, b := range batches {
		start := time.Now()
		res, err := s.Lookup(ctx, b)
		durations[i] = time.Since(start)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range res {
			if len(r.Matches) > 0 {
				matched++
			}
		}
	}
	t.Logf("Lookup of 1000 items, one client: %s; %.1f%% of items matched",
		percentiles(durations), 100*float64(matched)/float64(len(batches)*MaxLookupItems))

	for _, clients := range []int{4, 8, 16} {
		var done atomic.Int64
		deadline := time.Now().Add(10 * time.Second)
		var wg sync.WaitGroup
		for c := range clients {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := c; time.Now().Before(deadline); i += clients {
					if _, err := s.Lookup(ctx, batches[i%len(batches)]); err != nil {
						t.Error(err)
						return
					}
					done.Add(1)
				}
			}()
		}
		wg.Wait()
		t.Logf("Lookup of 1000 items, %d clients for 10s: %.0f lookups/s", clients, float64(done.Load())/10)
	}
}

// submitGroup is 12 tracks: half already-loaded audio, half new audio.
func submitGroup(t *testing.T, rng *rand.Rand, audioRows int) []Observation {
	group := make([]Observation, groupSize)
	for i := range group {
		var audio model.Identity
		if i%2 == 0 {
			audio = loadedAudio(t, 1+rng.IntN(audioRows))
		} else {
			audio = loadedAudio(t, audioRows+1+rng.IntN(1<<30))
		}
		rec, err := model.MBIDFromBytes([16]byte{1, byte(rng.Uint32()), byte(rng.Uint32()), byte(rng.Uint32())})
		if err != nil {
			t.Fatal(err)
		}
		group[i] = Observation{Audio: audio, Recording: rec, Release: &rec}
	}
	return group
}

// explainSubmit shows the plans of Submit's statements for one group,
// inside a transaction that is rolled back.
func explainSubmit(t *testing.T, pool *pgxpool.Pool, rng *rand.Rand, audioRows int) {
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	group := submitGroup(t, rng, audioRows)
	hash := contentHash(group)
	explain(t, tx, "submit: lock submitter", submitLockSubmitterSQL, 1)
	explain(t, tx, "submit: submission", submitSubmissionSQL, 1, hash[:])
	var id int64
	if err := tx.QueryRow(ctx, "SELECT max(id) FROM submission").Scan(&id); err != nil {
		t.Fatal(err)
	}
	all := make([]model.Identity, len(group))
	for i, o := range group {
		all[i] = o.Audio
	}
	md5s, rates, bits, channels, samples := identityArrays(all)
	explain(t, tx, "submit: lock audio", submitLockAudioSQL, md5s, rates, bits, channels, samples)
	ids, err := lockAudio(ctx, tx, group)
	if err != nil {
		t.Fatal(err)
	}
	audio := make([]int64, len(group))
	recordings := make([]pgtype.UUID, len(group))
	releases := make([]pgtype.UUID, len(group))
	tracks := make([]pgtype.UUID, len(group))
	for i, o := range group {
		audio[i] = ids[o.Audio]
		recordings[i], releases[i], tracks[i] = uuid(&o.Recording), uuid(o.Release), uuid(o.Track)
	}
	explain(t, tx, "submit: associations", submitAssociationSQL, recordings, releases, tracks)
	explain(t, tx, "submit: observations and claims", submitClaimSQL,
		id, 1, audio, recordings, releases, tracks, MaxClaimsPerAudio)
}

func timeSubmits(t *testing.T, s *Store, pool *pgxpool.Pool, rng *rand.Rand, audioRows int) {
	ctx := context.Background()
	durations := make([]time.Duration, 300)
	for i := range durations {
		group := submitGroup(t, rng, audioRows)
		who := SubmitterID(1 + rng.IntN(1000))
		start := time.Now()
		res, err := s.Submit(ctx, who, group)
		durations[i] = time.Since(start)
		if err != nil || !res.Created {
			t.Fatalf("Submit = %+v, %v", res, err)
		}
	}
	t.Logf("Submit of 12 tracks (6 new audio), one client: %s", percentiles(durations))

	group := submitGroup(t, rng, audioRows)
	if _, err := s.Submit(ctx, 1, group); err != nil {
		t.Fatal(err)
	}
	for i := range durations {
		start := time.Now()
		res, err := s.Submit(ctx, 1, group)
		durations[i] = time.Since(start)
		if err != nil || res.Created {
			t.Fatalf("resubmit = %+v, %v", res, err)
		}
	}
	t.Logf("Resubmit of the same 12 tracks, one client: %s", percentiles(durations))
	var settings string
	_ = pool.QueryRow(ctx, "SELECT string_agg(name || '=' || setting, ' ') FROM pg_settings WHERE name IN ('shared_buffers', 'fsync', 'synchronous_commit', 'work_mem', 'effective_cache_size')").Scan(&settings)
	t.Logf("server settings: %s", settings)
}
