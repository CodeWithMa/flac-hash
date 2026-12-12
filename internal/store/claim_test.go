package store_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/model"
	"github.com/CodeWithMa/flac-hash/internal/store"
	"github.com/jackc/pgx/v5/pgconn"
)

func labels(prefix string, n int) []string {
	l := make([]string, n)
	for i := range l {
		l[i] = fmt.Sprint(prefix, i)
	}
	return l
}

func associationCount(results []store.Result) int {
	n := 0
	for _, r := range results {
		for _, m := range r.Matches {
			n += len(m.Associations)
		}
	}
	return n
}

// One key sends the same popular audio at every position of many groups,
// with a different recording each time, and then 1000 fake identities that
// share its MD5. Before claims, lookups read every one of those
// observations: a 1000-item lookup of the audio took 27.5 s, and 1000 bare
// MD5 items returned 2,001,000 associations.
func TestHostileSubmitterIsBounded(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	honest := submitter(t, s, "honest")
	evil := submitter(t, s, "evil")
	popular := identity(t, md5Of("popular"), 44100, 12345)
	submit(t, s, honest, store.Observation{Audio: popular, Recording: mbidOf("true")})

	group := make([]store.Observation, store.MaxGroupSize)
	for k := range 50 {
		for i := range group {
			group[i] = store.Observation{Audio: popular, Recording: mbidOf(fmt.Sprint("junk", k, ".", i))}
		}
		res := submitCounting(t, s, evil, group...)
		wantDropped := store.MaxGroupSize
		if k == 0 {
			wantDropped -= store.MaxClaimsPerAudio
		}
		if !res.Created || res.DroppedClaims != wantDropped {
			t.Fatalf("hostile submit %d = %+v, want created with %d dropped", k, res, wantDropped)
		}
	}

	queries := make([]store.Query, store.MaxLookupItems)
	for i := range queries {
		queries[i] = store.QueryIdentity(popular)
	}
	start := time.Now()
	res := lookup(t, s, queries...)
	elapsed := time.Since(start)
	t.Logf("1000-item lookup of the hammered audio took %v", elapsed)
	if elapsed > 2*time.Second {
		t.Errorf("1000-item lookup of the hammered audio took %v", elapsed)
	}
	if got, want := associationCount(res), store.MaxLookupItems*(1+store.MaxClaimsPerAudio); got != want {
		t.Errorf("lookup returned %d associations, want %d", got, want)
	}
	as := res[0].Matches[0].Associations
	wantAssociations(t, as[:1], []assoc{{"true", "-", "-", 1}}, "true")
	if as[0].Submitters != 1 || len(as) != 1+store.MaxClaimsPerAudio {
		t.Errorf("hammered audio has %d associations, want the honest one and %d of the hostile key's",
			len(as), store.MaxClaimsPerAudio)
	}

	for i := range group {
		fake := identity(t, md5Of("popular"), 44100, uint64(20000+i))
		group[i] = store.Observation{Audio: fake, Recording: mbidOf(fmt.Sprint("fake", i))}
	}
	submit(t, s, evil, group...)
	for i := range queries {
		queries[i] = store.QueryMD5(md5Of("popular"))
	}
	start = time.Now()
	res = lookup(t, s, queries...)
	elapsed = time.Since(start)
	t.Logf("1000 bare-MD5 items of the hammered MD5 took %v and returned %d associations", elapsed, associationCount(res))
	if elapsed > 2*time.Second {
		t.Errorf("1000 bare-MD5 items of the hammered MD5 took %v", elapsed)
	}
	for i, r := range res {
		if len(r.Matches) != store.MaxAudioPerQuery || !r.Truncated {
			t.Fatalf("item %d: %d matches, truncated %v; want %d, true", i, len(r.Matches), r.Truncated, store.MaxAudioPerQuery)
		}
	}
	if top := res[0].Matches[0]; top.Audio != popular {
		t.Errorf("first match %v, want the audio with the most submitters %v", top.Audio, popular)
	}
	perItem := 1 + store.MaxClaimsPerAudio + (store.MaxAudioPerQuery - 1)
	if got := associationCount(res); got != store.MaxLookupItems*perItem {
		t.Errorf("lookup returned %d associations, want %d", got, store.MaxLookupItems*perItem)
	}
}

func TestClaimCap(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	alice := submitter(t, s, "alice")
	bob := submitter(t, s, "bob")
	x := identity(t, md5Of("x"), 44100, 10)
	y := identity(t, md5Of("y"), 44100, 20)

	// The same audio at several positions is legitimate: two silent tracks
	// can share their audio and still be different recordings. rec0 repeats
	// at the end, so it is one pair.
	var group []store.Observation
	for _, l := range append(labels("rec", 10), "rec0") {
		group = append(group, store.Observation{Audio: x, Recording: mbidOf(l)})
	}
	group = append(group, store.Observation{Audio: y, Recording: mbidOf("y")})
	if res := submitCounting(t, s, alice, group...); !res.Created || res.DroppedClaims != 2 {
		t.Fatalf("submit of 10 associations for one audio = %+v, want created with 2 dropped", res)
	}
	if got := rowCounts(t, pool)[2]; got != len(group) {
		t.Errorf("observations = %d, want all %d positions kept as history", got, len(group))
	}
	// The first eight in group order are kept. They tie on count and first
	// seen, so they come back in MBID order; byLabel ignores that order.
	all := append(labels("rec", 11), "y")
	byLabel := func(as []store.Association) map[string]store.Association {
		m := map[string]store.Association{}
		for i, d := range describe(as, all...) {
			if d.submitters != 1 {
				t.Errorf("%v: want 1 submitter", d)
			}
			m[d.recording] = as[i]
		}
		return m
	}
	kept := byLabel(associations(t, s, x))
	for i, l := range labels("rec", 10) {
		if _, ok := kept[l]; ok != (i < store.MaxClaimsPerAudio) {
			t.Errorf("%s claimed %v, want %v", l, ok, i < store.MaxClaimsPerAudio)
		}
	}
	wantAssociations(t, associations(t, s, y), []assoc{{"y", "-", "-", 1}}, all...)

	// A later group keeps alice's claims; a pair she holds is seen again,
	// and a new one is over the cap.
	res := submitCounting(t, s, alice,
		store.Observation{Audio: x, Recording: mbidOf("rec10")},
		store.Observation{Audio: x, Recording: mbidOf("rec0")})
	if !res.Created || res.DroppedClaims != 1 {
		t.Fatalf("submit over the cap = %+v, want created with 1 dropped", res)
	}
	got := byLabel(associations(t, s, x))
	if _, ok := got["rec10"]; ok || len(got) != store.MaxClaimsPerAudio {
		t.Errorf("after a submit over the cap, claims are %v", got)
	}
	if before, after := kept["rec0"], got["rec0"]; !after.FirstSeen.Equal(before.FirstSeen) || !after.LastSeen.After(before.LastSeen) {
		t.Errorf("rec0 seen %v..%v after being seen again, was %v..%v; want same first, later last",
			after.FirstSeen, after.LastSeen, before.FirstSeen, before.LastSeen)
	}

	// The cap is per submitter.
	if res := submitCounting(t, s, bob, store.Observation{Audio: x, Recording: mbidOf("rec9")}); res.DroppedClaims != 0 {
		t.Errorf("another submitter's claim dropped: %+v", res)
	}
	wantAssociations(t, associations(t, s, x)[store.MaxClaimsPerAudio:], []assoc{{"rec9", "-", "-", 1}}, all...)
}

// everything looks up every audio by identity and every MD5 bare.
func everything(t *testing.T, s *store.Store, audio []model.Identity) []store.Result {
	t.Helper()
	var queries []store.Query
	for _, a := range audio {
		queries = append(queries, store.QueryIdentity(a), store.QueryMD5(a.MD5()))
	}
	return lookup(t, s, queries...)
}

func TestRebuildClaimsMatchesSubmit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, pool := newStore(t)
	rng := rand.New(rand.NewPCG(7, 7))
	audio := make([]model.Identity, 6)
	for i := range audio {
		audio[i] = identity(t, md5Of(fmt.Sprint("a", i%4)), 44100, uint64(1+i))
	}
	ids := make([]store.SubmitterID, 5)
	for i := range ids {
		ids[i] = submitter(t, s, fmt.Sprint("s", i))
	}
	// Small label sets so groups repeat pairs, overlap between submitters
	// and run into the cap.
	var dropped int
	for range 60 {
		group := make([]store.Observation, 1+rng.IntN(12))
		for i := range group {
			group[i] = store.Observation{Audio: audio[rng.IntN(len(audio))], Recording: mbidOf(fmt.Sprint("r", rng.IntN(12)))}
			if rng.IntN(2) == 0 {
				group[i].Release = ptr(mbidOf(fmt.Sprint("l", rng.IntN(2))))
			}
		}
		dropped += submitCounting(t, s, ids[rng.IntN(len(ids))], group...).DroppedClaims
	}
	if dropped == 0 {
		t.Fatal("the workload never hit the claim cap, so it does not test the cap's rule")
	}
	if err := s.DisableSubmitter(ctx, ids[0]); err != nil {
		t.Fatal(err)
	}
	incremental := everything(t, s, audio)
	history := rowCounts(t, pool)

	if err := s.RebuildClaims(ctx); err != nil {
		t.Fatal(err)
	}
	if rebuilt := everything(t, s, audio); !reflect.DeepEqual(rebuilt, incremental) {
		t.Errorf("lookups after rebuild differ from lookups after Submit:\nrebuilt     %+v\nincremental %+v", rebuilt, incremental)
	}
	if got := rowCounts(t, pool); got != history {
		t.Errorf("history after rebuild = %v, want %v unchanged", got, history)
	}
}

func TestPurgeClaims(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, pool := newStore(t)
	alice := submitter(t, s, "alice")
	spammer := submitter(t, s, "spammer")
	x := identity(t, md5Of("x"), 44100, 10)
	y := identity(t, md5Of("y"), 44100, 20)
	submit(t, s, alice, store.Observation{Audio: x, Recording: mbidOf("real")})
	submit(t, s, spammer,
		store.Observation{Audio: x, Recording: mbidOf("spam")},
		store.Observation{Audio: x, Recording: mbidOf("real")},
		store.Observation{Audio: y, Recording: mbidOf("spam")})
	submit(t, s, spammer, store.Observation{Audio: x, Recording: mbidOf("spam")})

	if _, err := s.PurgeClaims(ctx, spammer); !errors.Is(err, store.ErrNotDisabled) {
		t.Errorf("purging an enabled submitter: error = %v, want ErrNotDisabled", err)
	}
	if _, err := s.PurgeClaims(ctx, spammer+1000); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("purging an unknown submitter: error = %v, want ErrNotFound", err)
	}
	if err := s.DisableSubmitter(ctx, spammer); err != nil {
		t.Fatal(err)
	}
	disabled := everything(t, s, []model.Identity{x, y})
	history := rowCounts(t, pool)

	purged, err := s.PurgeClaims(ctx, spammer)
	if err != nil || purged != 3 {
		t.Errorf("PurgeClaims = %d, %v; want 3 claims", purged, err)
	}
	if got := everything(t, s, []model.Identity{x, y}); !reflect.DeepEqual(got, disabled) {
		t.Errorf("lookups after purge = %+v, want %+v as after disabling", got, disabled)
	}
	wantAssociations(t, associations(t, s, x), []assoc{{"real", "-", "-", 1}}, "real")
	if got := rowCounts(t, pool); got != history {
		t.Errorf("history after purge = %v, want %v unchanged", got, history)
	}
	if purged, err := s.PurgeClaims(ctx, spammer); err != nil || purged != 0 {
		t.Errorf("second PurgeClaims = %d, %v; want 0", purged, err)
	}
	var left int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM claim WHERE submitter_id = $1", spammer).Scan(&left); err != nil || left != 0 {
		t.Errorf("claims left for the purged submitter = %d, %v; want 0", left, err)
	}
}

func TestLookupAnswersEqualQueriesAlike(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	alice := submitter(t, s, "alice")
	x := identity(t, md5Of("x"), 44100, 10)
	y := identity(t, md5Of("y"), 44100, 20)
	submit(t, s, alice,
		store.Observation{Audio: x, Recording: mbidOf("X")},
		store.Observation{Audio: y, Recording: mbidOf("Y")})

	qx, qy, qm := store.QueryIdentity(x), store.QueryIdentity(y), store.QueryMD5(x.MD5())
	unknown := store.QueryMD5(md5Of("unknown"))
	res := lookup(t, s, qx, qy, qx, unknown, qm, qy, qx, qm)
	want := []string{"X", "Y", "X", "", "X", "Y", "X", "X"}
	for i, r := range res {
		var got string
		if len(r.Matches) == 1 {
			got = describe(r.Matches[0].Associations, "X", "Y")[0].recording
		}
		if got != want[i] || len(r.Matches) > 1 {
			t.Errorf("item %d matched %+v, want %q", i, r.Matches, want[i])
		}
	}
}

func TestLookupTruncates(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	m := md5Of("shared")
	audio := make([]model.Identity, store.MaxAudioPerQuery+5)
	group := make([]store.Observation, len(audio))
	for i := range audio {
		audio[i] = identity(t, m, 44100, uint64(1+i))
		group[i] = store.Observation{Audio: audio[i], Recording: mbidOf("R")}
	}
	submit(t, s, submitter(t, s, "everything"), group...)
	// The last three audio have one more submitter, so they come first.
	popular := audio[len(audio)-3:]
	for _, a := range popular {
		submit(t, s, submitter(t, s, "fan"), store.Observation{Audio: a, Recording: mbidOf("R")})
	}
	// Another audio has more associations than a Match returns.
	busy := identity(t, md5Of("busy"), 44100, 1)
	var many []store.Observation
	submitters := (store.MaxAssociationsPerAudio + store.MaxClaimsPerAudio) / store.MaxClaimsPerAudio
	for i := range submitters * store.MaxClaimsPerAudio {
		many = append(many, store.Observation{Audio: busy, Recording: mbidOf(fmt.Sprint("many", i))})
		if len(many) == store.MaxClaimsPerAudio {
			submit(t, s, submitter(t, s, "many"), many...)
			many = nil
		}
	}

	res := lookup(t, s, store.QueryMD5(m), store.QueryIdentity(busy), store.QueryIdentity(audio[0]))
	bare := res[0]
	if len(bare.Matches) != store.MaxAudioPerQuery || !bare.Truncated {
		t.Fatalf("bare MD5 shared by %d audio: %d matches, truncated %v; want %d, true",
			len(audio), len(bare.Matches), bare.Truncated, store.MaxAudioPerQuery)
	}
	for i, a := range popular {
		if got := bare.Matches[i].Audio; got != a {
			t.Errorf("match %d is %v, want %v, which has more submitters", i, got, a)
		}
	}
	if got := res[1].Matches[0]; len(got.Associations) != store.MaxAssociationsPerAudio || !got.Truncated || res[1].Truncated {
		t.Errorf("audio with %d associations: %d returned, truncated %v; want %d, true",
			submitters*store.MaxClaimsPerAudio, len(got.Associations), got.Truncated, store.MaxAssociationsPerAudio)
	}
	if quiet := res[2]; quiet.Truncated || quiet.Matches[0].Truncated || len(quiet.Matches[0].Associations) != 1 {
		t.Errorf("audio with one association: %+v, want it whole", quiet)
	}
}

func TestLookupTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, pool := newStore(t)
	x := identity(t, md5Of("x"), 44100, 10)
	submit(t, s, submitter(t, s, "alice"), store.Observation{Audio: x, Recording: mbidOf("R")})
	impatient := store.New(pool, store.Options{LookupTimeout: 200 * time.Millisecond})

	// A table lock makes the lookup wait; the timeout counts the wait.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "LOCK TABLE claim IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = impatient.Lookup(ctx, []store.Query{store.QueryIdentity(x)})
	if !errors.Is(err, store.ErrLookupTimeout) {
		t.Fatalf("lookup behind a lock: error = %v, want ErrLookupTimeout", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("lookup with a 200ms timeout returned after %v", elapsed)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := lookup(t, impatient, store.QueryIdentity(x)); len(got[0].Matches) != 1 {
		t.Errorf("lookup after the lock was released matched %+v", got)
	}
}

// A job that deletes unreferenced audio runs while submitters send groups of
// that audio. Submit must lock the audio it references, so that none is
// deleted between finding its id and storing the observation.
func TestSubmitHoldsAudioAgainstConcurrentDelete(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, pool := newStore(t)
	const submits, groupSize = 100, 3
	ids := make([]store.SubmitterID, 4)
	// Each audio is used by one Submit only, so it is unreferenced, and a
	// deletion candidate, right up to that Submit.
	audio := make([]model.Identity, len(ids)*submits*groupSize)
	for i := range audio {
		audio[i] = identity(t, md5Of(fmt.Sprint("gc", i)), 44100, uint64(1+i))
	}
	for i := range ids {
		ids[i] = submitter(t, s, fmt.Sprint("s", i))
	}

	var stop atomic.Bool
	var deletes atomic.Int64
	deleterDone := make(chan error)
	go func() {
		md5s := make([][]byte, len(audio))
		samples := make([]int64, len(audio))
		for i, a := range audio {
			m := a.MD5()
			md5s[i], samples[i] = m[:], int64(a.TotalSamples())
		}
		rng := rand.New(rand.NewPCG(3, 3))
		for !stop.Load() {
			// Put the audio back as unreferenced rows, then delete a batch
			// that no observation or claim references, locking in Submit's
			// order.
			_, err := pool.Exec(ctx, `INSERT INTO audio (md5, sample_rate, bits_per_sample, channels, total_samples)
				SELECT m, 44100, 16, 2, n FROM unnest($1::bytea[], $2::bigint[]) AS u(m, n) ORDER BY 1, 5
				ON CONFLICT DO NOTHING`, md5s, samples)
			if err != nil {
				deleterDone <- err
				return
			}
			from := make([]byte, 16)
			from[0] = byte(rng.Uint32())
			tag, err := pool.Exec(ctx, `DELETE FROM audio WHERE id IN (
				SELECT id FROM audio a
				WHERE md5 >= $1
				  AND NOT EXISTS (SELECT FROM observation o WHERE o.audio_id = a.id)
				  AND NOT EXISTS (SELECT FROM claim c WHERE c.audio_id = a.id)
				ORDER BY md5, sample_rate, bits_per_sample, channels, total_samples
				LIMIT 10
				FOR UPDATE)`, from)
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23503" {
				continue // a Submit referenced the row after the job chose it
			}
			if err != nil {
				deleterDone <- err
				return
			}
			deletes.Add(tag.RowsAffected())
		}
		deleterDone <- nil
	}()

	var wg sync.WaitGroup
	errs := make([]error, len(ids))
	for i, who := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := range submits {
				group := make([]store.Observation, groupSize)
				for j := range group {
					group[j] = store.Observation{Audio: audio[(i*submits+k)*groupSize+j], Recording: mbidOf("R")}
				}
				if _, err := s.Submit(ctx, who, group); err != nil {
					errs[i] = err
					return
				}
			}
		}()
	}
	wg.Wait()
	stop.Store(true)
	if err := <-deleterDone; err != nil {
		t.Fatalf("deleter: %v", err)
	}
	for i, err := range errs {
		if err != nil {
			t.Errorf("submitter %d: %v", i, err)
		}
	}
	if deletes.Load() == 0 {
		t.Error("the deleter never deleted anything, so the test raced nothing")
	}
	t.Logf("deleter removed %d audio rows during the submits", deletes.Load())
}
