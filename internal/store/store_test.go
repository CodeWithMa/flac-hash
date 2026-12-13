package store_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/model"
	"github.com/CodeWithMa/flac-hash/internal/pgtest"
	"github.com/CodeWithMa/flac-hash/internal/store"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func newStore(t *testing.T) (*store.Store, *pgxpool.Pool) {
	t.Helper()
	pool := pgtest.NewPool(t)
	if err := store.Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	return store.New(pool, store.Options{}), pool
}

func md5Of(s string) model.MD5 {
	h := sha256.Sum256([]byte("md5:" + s))
	return model.MD5(h[:16])
}

func mbidOf(s string) model.MBID {
	h := sha256.Sum256([]byte("mbid:" + s))
	id, err := model.MBIDFromBytes([16]byte(h[:16]))
	if err != nil {
		panic(err)
	}
	return id
}

func ptr(id model.MBID) *model.MBID { return &id }

func identity(t *testing.T, md5 model.MD5, rate uint32, samples uint64) model.Identity {
	t.Helper()
	id, err := model.NewIdentity(md5, rate, 16, 2, samples)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func submitter(t *testing.T, s *store.Store, name string) store.SubmitterID {
	t.Helper()
	id, _, err := s.CreateSubmitter(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func submit(t *testing.T, s *store.Store, who store.SubmitterID, group ...store.Observation) bool {
	t.Helper()
	return submitCounting(t, s, who, group...).Created
}

func submitCounting(t *testing.T, s *store.Store, who store.SubmitterID, group ...store.Observation) store.SubmitResult {
	t.Helper()
	res, err := s.Submit(context.Background(), who, group)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func lookup(t *testing.T, s *store.Store, queries ...store.Query) []store.Result {
	t.Helper()
	res, err := s.Lookup(context.Background(), queries)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != len(queries) {
		t.Fatalf("Lookup returned %d results for %d queries", len(res), len(queries))
	}
	return res
}

func associations(t *testing.T, s *store.Store, id model.Identity) []store.Association {
	t.Helper()
	res := lookup(t, s, store.QueryIdentity(id))[0].Matches
	switch len(res) {
	case 0:
		return nil
	case 1:
		if res[0].Audio != id {
			t.Fatalf("matched %v, want %v", res[0].Audio, id)
		}
		return res[0].Associations
	}
	t.Fatalf("identity lookup returned %d matches", len(res))
	return nil
}

type assoc struct {
	recording, release, track string
	submitters                int
}

func (a assoc) String() string {
	return fmt.Sprintf("{%s %s %s ×%d}", a.recording, a.release, a.track, a.submitters)
}

func describe(as []store.Association, labels ...string) []assoc {
	names := map[model.MBID]string{}
	for _, l := range labels {
		names[mbidOf(l)] = l
	}
	name := func(id *model.MBID) string {
		if id == nil {
			return "-"
		}
		if n, ok := names[*id]; ok {
			return n
		}
		return id.String()
	}
	out := make([]assoc, len(as))
	for i, a := range as {
		out[i] = assoc{name(&a.Recording), name(a.Release), name(a.Track), a.Submitters}
	}
	return out
}

func wantAssociations(t *testing.T, got []store.Association, want []assoc, labels ...string) {
	t.Helper()
	d := describe(got, labels...)
	if fmt.Sprint(d) != fmt.Sprint(want) {
		t.Errorf("associations = %v, want %v", d, want)
	}
}

func rowCounts(t *testing.T, pool *pgxpool.Pool) [3]int {
	t.Helper()
	var c [3]int
	err := pool.QueryRow(context.Background(), `SELECT
		(SELECT count(*) FROM audio), (SELECT count(*) FROM submission), (SELECT count(*) FROM observation)`,
	).Scan(&c[0], &c[1], &c[2])
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSubmitterKeys(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := newStore(t)
	alice, aliceKey, err := s.CreateSubmitter(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	bob, bobKey, err := s.CreateSubmitter(ctx, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if alice == bob || aliceKey == bobKey || len(aliceKey) < 40 {
		t.Fatalf("submitters %d %q and %d %q are not distinct high-entropy keys", alice, aliceKey, bob, bobKey)
	}

	for key, want := range map[string]store.SubmitterID{aliceKey: alice, bobKey: bob} {
		if got, err := s.Authenticate(ctx, key); err != nil || got != want {
			t.Errorf("Authenticate = %d, %v; want %d", got, err, want)
		}
	}
	for _, key := range []string{"", "nope", aliceKey + "x"} {
		if _, err := s.Authenticate(ctx, key); !errors.Is(err, store.ErrUnauthorized) {
			t.Errorf("Authenticate(%q) error = %v, want ErrUnauthorized", key, err)
		}
	}

	if err := s.DisableSubmitter(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if err := s.DisableSubmitter(ctx, alice); err != nil {
		t.Errorf("disabling twice: %v", err)
	}
	if _, err := s.Authenticate(ctx, aliceKey); !errors.Is(err, store.ErrUnauthorized) {
		t.Errorf("disabled key error = %v, want ErrUnauthorized", err)
	}
	if got, err := s.Authenticate(ctx, bobKey); err != nil || got != bob {
		t.Errorf("other key after disable = %d, %v; want %d", got, err, bob)
	}
	if err := s.DisableSubmitter(ctx, bob+1000); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("disabling unknown submitter error = %v, want ErrNotFound", err)
	}
}

func TestSignUpFindsCreatesOrRotates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := newStore(t)
	alice, bob := sha256.Sum256([]byte("alice")), sha256.Sum256([]byte("bob"))

	first, firstKey, err := s.SignUp(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Authenticate(ctx, firstKey); err != nil || got != first {
		t.Fatalf("Authenticate(first key) = %d, %v; want %d", got, err, first)
	}

	again, againKey, err := s.SignUp(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if again != first || againKey == firstKey {
		t.Fatalf("second SignUp = %d %q; want submitter %d with a new key", again, againKey, first)
	}
	if _, err := s.Authenticate(ctx, firstKey); !errors.Is(err, store.ErrUnauthorized) {
		t.Errorf("rotated-out key error = %v, want ErrUnauthorized", err)
	}
	if got, err := s.Authenticate(ctx, againKey); err != nil || got != first {
		t.Errorf("Authenticate(new key) = %d, %v; want %d", got, err, first)
	}

	other, _, err := s.SignUp(ctx, bob)
	if err != nil || other == first {
		t.Fatalf("SignUp(bob) = %d, %v; want a submitter other than %d", other, err, first)
	}
	operator := submitter(t, s, "operator")
	if operator == first || operator == other {
		t.Fatalf("operator-made submitter %d reused a signed-up one", operator)
	}

	if err := s.DisableSubmitter(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SignUp(ctx, alice); !errors.Is(err, store.ErrDisabled) {
		t.Errorf("SignUp of a disabled submitter error = %v, want ErrDisabled", err)
	}
	if _, err := s.Authenticate(ctx, againKey); !errors.Is(err, store.ErrUnauthorized) {
		t.Errorf("disabled key after a refused SignUp error = %v, want ErrUnauthorized", err)
	}
}

func TestAnonymousSubmitterIsOneSubmitterNoKeyReaches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := newStore(t)
	first, err := s.AnonymousSubmitter(ctx)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.AnonymousSubmitter(ctx)
	if err != nil || second != first {
		t.Fatalf("second AnonymousSubmitter = %d, %v; want %d", second, err, first)
	}
	for _, key := range []string{"", "anonymous", string(make([]byte, 32))} {
		if _, err := s.Authenticate(ctx, key); !errors.Is(err, store.ErrUnauthorized) {
			t.Errorf("Authenticate(%q) error = %v, want ErrUnauthorized", key, err)
		}
	}
	id := identity(t, md5Of("a"), 44100, 1000)
	if !submit(t, s, first, store.Observation{Audio: id, Recording: mbidOf("r")}) {
		t.Fatal("anonymous submission was not created")
	}
	wantAssociations(t, associations(t, s, id), []assoc{{"r", "-", "-", 1}}, "r")
}

func TestSameMD5DifferentParametersAreDifferentAudio(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	alice := submitter(t, s, "alice")
	m := md5Of("shared")
	cd := identity(t, m, 44100, 1000)
	hiRes := identity(t, m, 48000, 1000)
	longer := identity(t, m, 44100, 1001)
	submit(t, s, alice,
		store.Observation{Audio: cd, Recording: mbidOf("cd")},
		store.Observation{Audio: hiRes, Recording: mbidOf("hires")},
		store.Observation{Audio: longer, Recording: mbidOf("longer")},
	)
	if got := rowCounts(t, pool)[0]; got != 3 {
		t.Errorf("audio rows = %d, want 3", got)
	}

	res := lookup(t, s, store.QueryMD5(m), store.QueryIdentity(hiRes))
	var bare []model.Identity
	for _, match := range res[0].Matches {
		bare = append(bare, match.Audio)
	}
	if want := []model.Identity{cd, longer, hiRes}; fmt.Sprint(bare) != fmt.Sprint(want) {
		t.Errorf("bare MD5 matched %v, want %v", bare, want)
	}
	if got := res[1].Matches; len(got) != 1 || got[0].Audio != hiRes {
		t.Fatalf("identity lookup matched %+v, want only %v", got, hiRes)
	}
	wantAssociations(t, res[1].Matches[0].Associations, []assoc{{"hires", "-", "-", 1}}, "hires")
	if res[0].Truncated || res[1].Truncated || res[1].Matches[0].Truncated {
		t.Errorf("results under the caps marked truncated: %+v", res)
	}
}

func TestBulkLookupKeepsInputOrder(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	alice := submitter(t, s, "alice")
	known := make([]model.Identity, store.MaxGroupSize)
	group := make([]store.Observation, len(known))
	for i := range known {
		known[i] = identity(t, md5Of(fmt.Sprint("known", i)), 44100, uint64(1000+i))
		group[i] = store.Observation{Audio: known[i], Recording: mbidOf(fmt.Sprint("rec", i))}
	}
	if !submit(t, s, alice, group...) {
		t.Fatal("first submission reported not new")
	}

	rng := rand.New(rand.NewPCG(1, 2))
	queries := make([]store.Query, store.MaxLookupItems)
	want := make([]string, len(queries))
	for i := range queries {
		k := rng.IntN(len(known) / 4)
		switch i % 4 {
		case 0:
			queries[i], want[i] = store.QueryIdentity(known[k]), fmt.Sprint("rec", k)
		case 1:
			queries[i], want[i] = store.QueryMD5(known[k].MD5()), fmt.Sprint("rec", k)
		case 2:
			queries[i] = store.QueryMD5(md5Of(fmt.Sprint("unknown", i)))
		case 3:
			queries[i] = store.QueryIdentity(identity(t, known[k].MD5(), 96000, known[k].TotalSamples()))
		}
	}
	res := lookup(t, s, queries...)
	for i, r := range res {
		matches := r.Matches
		var got string
		switch len(matches) {
		case 0:
		case 1:
			got = describe(matches[0].Associations, want[i])[0].recording
		default:
			t.Fatalf("item %d matched %d audio", i, len(matches))
		}
		if got != want[i] {
			t.Errorf("item %d matched %q, want %q", i, got, want[i])
		}
	}

	if _, err := s.Lookup(context.Background(), make([]store.Query, store.MaxLookupItems+1)); !errors.Is(err, store.ErrTooManyItems) {
		t.Errorf("oversized lookup error = %v, want ErrTooManyItems", err)
	}
	if res := lookup(t, s); len(res) != 0 {
		t.Errorf("empty lookup returned %v", res)
	}
}

func TestGroupSizeLimit(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	alice := submitter(t, s, "alice")
	group := make([]store.Observation, store.MaxGroupSize+1)
	for i := range group {
		group[i] = store.Observation{Audio: identity(t, md5Of(fmt.Sprint(i)), 44100, 1), Recording: mbidOf("r")}
	}
	for _, g := range [][]store.Observation{nil, group} {
		if _, err := s.Submit(context.Background(), alice, g); !errors.Is(err, store.ErrGroupSize) {
			t.Errorf("Submit of %d tracks error = %v, want ErrGroupSize", len(g), err)
		}
	}
	if got := rowCounts(t, pool); got != [3]int{} {
		t.Errorf("rejected groups left rows %v", got)
	}
}

func TestResubmittingIsANoOp(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	alice := submitter(t, s, "alice")
	bob := submitter(t, s, "bob")
	x := identity(t, md5Of("x"), 44100, 10)
	y := identity(t, md5Of("y"), 44100, 20)
	group := []store.Observation{
		{Audio: x, Recording: mbidOf("rx"), Release: ptr(mbidOf("album"))},
		{Audio: y, Recording: mbidOf("ry"), Release: ptr(mbidOf("album")), Track: ptr(mbidOf("t2"))},
	}
	if !submit(t, s, alice, group...) {
		t.Fatal("first submission reported not new")
	}
	before := rowCounts(t, pool)
	if submit(t, s, alice, group...) {
		t.Error("resubmission reported new")
	}
	if got := rowCounts(t, pool); got != before {
		t.Errorf("rows after resubmission = %v, want %v", got, before)
	}
	wantAssociations(t, associations(t, s, y), []assoc{{"ry", "album", "t2", 1}}, "ry", "album", "t2")

	changed := []store.Observation{group[0], group[1]}
	changed[1].Track = nil
	if !submit(t, s, alice, changed...) {
		t.Error("group differing only in a track ID reported not new")
	}
	if !submit(t, s, alice, group[1], group[0]) {
		t.Error("reordered group reported not new")
	}
	if !submit(t, s, bob, group...) {
		t.Error("another submitter's identical group reported not new")
	}
	if got := rowCounts(t, pool); got != [3]int{2, 4, 8} {
		t.Errorf("rows = %v, want 2 audio, 4 submissions, 8 observations", got)
	}
}

func TestGroupOrderIsStored(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	alice := submitter(t, s, "alice")
	var group []store.Observation
	for _, label := range []string{"c", "a", "b"} {
		group = append(group, store.Observation{Audio: identity(t, md5Of(label), 44100, 1), Recording: mbidOf(label)})
	}
	submit(t, s, alice, group...)
	rows, err := pool.Query(context.Background(), `
		SELECT a.md5 FROM observation o JOIN audio a ON a.id = o.audio_id ORDER BY o.submission_id, o.position`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var i int
	for ; rows.Next(); i++ {
		var md5 []byte
		if err := rows.Scan(&md5); err != nil {
			t.Fatal(err)
		}
		if want := group[i].Audio.MD5(); model.MD5(md5) != want {
			t.Errorf("position %d holds %x, want %v", i, md5, want)
		}
	}
	if i != len(group) {
		t.Errorf("stored %d positions, want %d", i, len(group))
	}
}

func TestCountsDistinctSubmitters(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	alice := submitter(t, s, "alice")
	bob := submitter(t, s, "bob")
	carol := submitter(t, s, "carol")
	x := identity(t, md5Of("x"), 44100, 10)
	y := identity(t, md5Of("y"), 44100, 20)
	z := identity(t, md5Of("z"), 44100, 30)
	xAsA := store.Observation{Audio: x, Recording: mbidOf("A")}

	submit(t, s, alice, xAsA, store.Observation{Audio: y, Recording: mbidOf("Y")})
	submit(t, s, alice, xAsA, store.Observation{Audio: z, Recording: mbidOf("Z")})
	wantAssociations(t, associations(t, s, x), []assoc{{"A", "-", "-", 1}}, "A")

	submit(t, s, bob, xAsA)
	wantAssociations(t, associations(t, s, x), []assoc{{"A", "-", "-", 2}}, "A")

	submit(t, s, carol, store.Observation{Audio: x, Recording: mbidOf("B")})
	submit(t, s, carol, store.Observation{Audio: x, Recording: mbidOf("C")})
	submit(t, s, bob, store.Observation{Audio: x, Recording: mbidOf("C")})
	got := associations(t, s, x)
	wantAssociations(t, got, []assoc{{"A", "-", "-", 2}, {"C", "-", "-", 2}, {"B", "-", "-", 1}}, "A", "B", "C")
	if a := got[0]; !a.FirstSeen.Before(a.LastSeen) {
		t.Errorf("association A first seen %v, last seen %v; want first before last", a.FirstSeen, a.LastSeen)
	}
	if a := got[2]; !a.FirstSeen.Equal(a.LastSeen) {
		t.Errorf("single-report association B first seen %v, last seen %v; want equal", a.FirstSeen, a.LastSeen)
	}
}

func TestOptionalIDsGroupExactly(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	x := identity(t, md5Of("x"), 44100, 10)
	reports := []struct {
		release, track *model.MBID
	}{
		{nil, nil},
		{nil, nil},
		{ptr(mbidOf("L")), nil},
		{ptr(mbidOf("L")), nil},
		{ptr(mbidOf("L")), nil},
		{ptr(mbidOf("L")), ptr(mbidOf("T"))},
		{nil, ptr(mbidOf("T"))},
	}
	for i, r := range reports {
		who := submitter(t, s, fmt.Sprint("s", i))
		submit(t, s, who, store.Observation{Audio: x, Recording: mbidOf("R"), Release: r.release, Track: r.track})
	}
	wantAssociations(t, associations(t, s, x), []assoc{
		{"R", "L", "-", 3},
		{"R", "-", "-", 2},
		{"R", "L", "T", 1},
		{"R", "-", "T", 1},
	}, "R", "L", "T")
}

func TestDisabledSubmittersStopCounting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, pool := newStore(t)
	alice := submitter(t, s, "alice")
	bob := submitter(t, s, "bob")
	spammer := submitter(t, s, "spammer")
	x := identity(t, md5Of("x"), 44100, 10)
	only := identity(t, md5Of("only spam"), 44100, 10)
	submit(t, s, alice, store.Observation{Audio: x, Recording: mbidOf("real")})
	submit(t, s, bob, store.Observation{Audio: x, Recording: mbidOf("real")})
	submit(t, s, spammer, store.Observation{Audio: x, Recording: mbidOf("real")})
	submit(t, s, spammer,
		store.Observation{Audio: x, Recording: mbidOf("spam")},
		store.Observation{Audio: only, Recording: mbidOf("spam")})
	wantAssociations(t, associations(t, s, x), []assoc{{"real", "-", "-", 3}, {"spam", "-", "-", 1}}, "real", "spam")
	rows := rowCounts(t, pool)

	if err := s.DisableSubmitter(ctx, spammer); err != nil {
		t.Fatal(err)
	}
	wantAssociations(t, associations(t, s, x), []assoc{{"real", "-", "-", 2}}, "real")
	if got := lookup(t, s, store.QueryMD5(only.MD5()))[0].Matches; len(got) != 0 {
		t.Errorf("audio known only from a disabled submitter matched %+v", got)
	}
	if got := rowCounts(t, pool); got != rows {
		t.Errorf("rows after disable = %v, want %v unchanged", got, rows)
	}

	for who, name := range map[store.SubmitterID]string{spammer: "disabled", spammer + 1000: "unknown"} {
		_, err := s.Submit(ctx, who, []store.Observation{{Audio: x, Recording: mbidOf("more spam")}})
		if !errors.Is(err, store.ErrUnauthorized) {
			t.Errorf("Submit by %s submitter error = %v, want ErrUnauthorized", name, err)
		}
	}
	if got := rowCounts(t, pool); got != rows {
		t.Errorf("rows after refused submits = %v, want %v unchanged", got, rows)
	}
}

func TestConcurrentSubmissionsShareNewAudio(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	const submitters, tracks = 16, 200
	audio := make([]model.Identity, tracks)
	for i := range audio {
		audio[i] = identity(t, md5Of(fmt.Sprint("shared", i)), 44100, uint64(i+1))
	}
	ids := make([]store.SubmitterID, submitters)
	for i := range ids {
		ids[i] = submitter(t, s, fmt.Sprint("s", i))
	}

	start := make(chan struct{})
	errs := make([]error, submitters)
	var observations int
	var wg sync.WaitGroup
	for i, who := range ids {
		group := []store.Observation{{Audio: audio[0], Recording: mbidOf("R")}}
		for _, k := range rand.New(rand.NewPCG(uint64(i), 0)).Perm(tracks)[:tracks*3/4] {
			if k != 0 {
				group = append(group, store.Observation{Audio: audio[k], Recording: mbidOf("R")})
			}
		}
		observations += len(group)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = s.Submit(context.Background(), who, group)
		}()
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("submitter %d: %v", i, err)
		}
	}
	if got := rowCounts(t, pool); got != [3]int{tracks, submitters, observations} {
		t.Errorf("rows = %v, want %d audio, %d submissions, %d observations", got, tracks, submitters, observations)
	}
	wantAssociations(t, associations(t, s, audio[0]), []assoc{{"R", "-", "-", submitters}}, "R")
}

func TestCheckConstraintsRejectRawRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, pool := newStore(t)
	md5 := md5Of("x")
	nilUUID, realUUID := "00000000-0000-0000-0000-000000000000", mbidOf("R").String()
	insertAssociation := func(recording any, release, track any) error {
		_, err := pool.Exec(ctx, "INSERT INTO association (recording_mbid, release_mbid, track_mbid) VALUES ($1, $2, $3)",
			recording, release, track)
		return err
	}
	insertAudio := func(md5 []byte, rate, bps, ch int, samples int64) error {
		_, err := pool.Exec(ctx, `INSERT INTO audio (md5, sample_rate, bits_per_sample, channels, total_samples)
			VALUES ($1, $2, $3, $4, $5)`, md5, rate, bps, ch, samples)
		return err
	}
	if err := insertAudio(md5[:], model.MaxSampleRate, model.MaxBitsPerSample, model.MaxChannels, model.MaxTotalSamples); err != nil {
		t.Fatalf("row at the upper limits rejected: %v", err)
	}
	if err := insertAudio(md5[:], 1, model.MinBitsPerSample, model.MinChannels, 1); err != nil {
		t.Fatalf("row at the lower limits rejected: %v", err)
	}
	for name, err := range map[string]error{
		"short md5":     insertAudio(md5[:15], 44100, 16, 2, 1),
		"unset md5":     insertAudio(make([]byte, 16), 44100, 16, 2, 1),
		"zero rate":     insertAudio(md5[:], 0, 16, 2, 1),
		"rate too high": insertAudio(md5[:], model.MaxSampleRate+1, 16, 2, 1),
		"bps too low":   insertAudio(md5[:], 44100, model.MinBitsPerSample-1, 2, 1),
		"bps too high":  insertAudio(md5[:], 44100, model.MaxBitsPerSample+1, 2, 1),
		"zero channels": insertAudio(md5[:], 44100, 16, 0, 1),
		"channels high": insertAudio(md5[:], 44100, 16, model.MaxChannels+1, 1),
		"zero samples":  insertAudio(md5[:], 44100, 16, 2, 0),
		"samples high":  insertAudio(md5[:], 44100, 16, 2, model.MaxTotalSamples+1),
		"short key hash": func() error {
			_, err := pool.Exec(ctx, "INSERT INTO submitter (name, key_hash) VALUES ('x', '\\x00')")
			return err
		}(),
		"nil recording": insertAssociation(nilUUID, nil, nil),
		"nil release":   insertAssociation(realUUID, nilUUID, nil),
		"nil track":     insertAssociation(realUUID, nil, nilUUID),
	} {
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Errorf("%s: error = %v, want check_violation (23514)", name, err)
		}
	}
}

func TestLookupTimesAreServerTimes(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	alice := submitter(t, s, "alice")
	x := identity(t, md5Of("x"), 44100, 10)
	before := time.Now().Add(-time.Minute)
	submit(t, s, alice, store.Observation{Audio: x, Recording: mbidOf("R")})
	a := associations(t, s, x)[0]
	if a.FirstSeen.Before(before) || a.FirstSeen.After(time.Now().Add(time.Minute)) {
		t.Errorf("first seen %v is not near now", a.FirstSeen)
	}
}

func TestAbsentIDsAreEqualInAssociations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, pool := newStore(t)
	r, l := mbidOf("R").String(), mbidOf("L").String()
	insert := func(release, track any) error {
		_, err := pool.Exec(ctx, "INSERT INTO association (recording_mbid, release_mbid, track_mbid) VALUES ($1, $2, $3)",
			r, release, track)
		return err
	}
	for _, a := range [][2]any{{nil, nil}, {l, nil}, {nil, l}, {l, l}} {
		if err := insert(a[0], a[1]); err != nil {
			t.Fatalf("first association %v rejected: %v", a, err)
		}
		var pgErr *pgconn.PgError
		if err := insert(a[0], a[1]); !errors.As(err, &pgErr) || pgErr.Code != "23505" {
			t.Errorf("duplicate association %v: error = %v, want unique_violation (23505)", a, err)
		}
	}
}
