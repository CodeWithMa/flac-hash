package server_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/api"
	"github.com/CodeWithMa/flac-hash/internal/pgtest"
	"github.com/CodeWithMa/flac-hash/internal/server"
	"github.com/CodeWithMa/flac-hash/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

const peer = "198.51.100.7:40000"

type harness struct {
	t     *testing.T
	pool  *pgxpool.Pool
	store *store.Store
	h     http.Handler
	logs  *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newHarness(t *testing.T, configure ...func(*server.Config)) *harness {
	t.Helper()
	pool := pgtest.NewPool(t)
	if err := store.Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	st := store.New(pool, store.Options{})
	logs := &syncBuffer{}
	cfg := server.Config{
		Store:      st,
		Ping:       pool.Ping,
		RequireKey: true,
		Logger:     slog.New(slog.NewJSONHandler(logs, nil)),
	}
	for _, c := range configure {
		c(&cfg)
	}
	return &harness{t, pool, st, server.New(cfg), logs}
}

// do sends a request from peer. headers alternate names and values.
func (h *harness) do(method, path, body string, headers ...string) *httptest.ResponseRecorder {
	h.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = peer
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i < len(headers); i += 2 {
		if headers[i+1] == "" {
			r.Header.Del(headers[i])
			continue
		}
		r.Header.Add(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.h.ServeHTTP(w, r)
	return w
}

func (h *harness) key(name string) string {
	h.t.Helper()
	_, key, err := h.store.CreateSubmitter(context.Background(), name)
	if err != nil {
		h.t.Fatal(err)
	}
	return key
}

func (h *harness) submit(key, body string) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.do("POST", "/v1/submissions", body, "Authorization", "Bearer "+key)
}

func md5Of(s string) string {
	h := sha256.Sum256([]byte("md5:" + s))
	return hex.EncodeToString(h[:16])
}

func mbidOf(s string) string {
	h := hex.EncodeToString(func() []byte { b := sha256.Sum256([]byte("mbid:" + s)); return b[:16] }())
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func today() string { return time.Now().UTC().Format(time.DateOnly) }

func wantStatus(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status %d, want %d; body %s", w.Code, status, w.Body)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q, want application/json", ct)
	}
}

// wantJSON checks the body equals want as JSON values.
func wantJSON(t *testing.T, w *httptest.ResponseRecorder, status int, want string) {
	t.Helper()
	wantStatus(t, w, status)
	var got, exp any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("body is not JSON: %v: %s", err, w.Body)
	}
	if err := json.Unmarshal([]byte(want), &exp); err != nil {
		t.Fatalf("bad expectation: %v", err)
	}
	if !reflect.DeepEqual(got, exp) {
		t.Fatalf("body\n%s\nwant\n%s", w.Body, want)
	}
}

func wantError(t *testing.T, w *httptest.ResponseRecorder, status int, code, path string) {
	t.Helper()
	wantStatus(t, w, status)
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Path    string `json:"path"`
		} `json:"error"`
	}
	dec := json.NewDecoder(w.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		t.Fatalf("error body: %v", err)
	}
	if body.Error.Code != code || body.Error.Path != path || body.Error.Message == "" {
		t.Fatalf("error %+v, want code %q path %q and a message", body.Error, code, path)
	}
}

func identityJSON(label string, rate int) string {
	return fmt.Sprintf(`"md5":%q,"sample_rate":%d,"bits_per_sample":16,"channels":2,"total_samples":1000`, md5Of(label), rate)
}

func TestSubmitThenLookupRoundTrip(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	key := h.key("alice")
	w := h.submit(key, fmt.Sprintf(`{"tracks":[
		{%s,"recording_mbid":%q,"release_mbid":%q,"track_mbid":%q},
		{%s,"recording_mbid":%q}]}`,
		identityJSON("a", 44100), mbidOf("rec-a"), mbidOf("rel"), mbidOf("trk-a"),
		identityJSON("b", 48000), mbidOf("rec-b")))
	wantJSON(t, w, http.StatusCreated, `{"created":true,"dropped_claims":0}`)

	w = h.do("POST", "/v1/lookup", fmt.Sprintf(`{"items":[{"md5":%q},{%s},{"md5":%q}]}`,
		md5Of("b"), identityJSON("a", 44100), md5Of("unknown")))
	wantJSON(t, w, http.StatusOK, fmt.Sprintf(`{"results":[
		{"matches":[{%s,"associations":[
			{"recording_mbid":%q,"release_mbid":null,"track_mbid":null,"submitters":1,"first_seen":%q,"last_seen":%q}],
			"associations_truncated":false}],"matches_truncated":false},
		{"matches":[{%s,"associations":[
			{"recording_mbid":%q,"release_mbid":%q,"track_mbid":%q,"submitters":1,"first_seen":%q,"last_seen":%q}],
			"associations_truncated":false}],"matches_truncated":false},
		{"matches":[],"matches_truncated":false}]}`,
		identityJSON("b", 48000), mbidOf("rec-b"), today(), today(),
		identityJSON("a", 44100), mbidOf("rec-a"), mbidOf("rel"), mbidOf("trk-a"), today(), today()))

	w = h.do("GET", "/v1/audio/"+md5Of("b"), "")
	wantJSON(t, w, http.StatusOK, fmt.Sprintf(`{"matches":[{%s,"associations":[
		{"recording_mbid":%q,"release_mbid":null,"track_mbid":null,"submitters":1,"first_seen":%q,"last_seen":%q}],
		"associations_truncated":false}],"matches_truncated":false}`,
		identityJSON("b", 48000), mbidOf("rec-b"), today(), today()))

	w = h.do("GET", "/v1/audio/"+md5Of("unknown"), "")
	wantJSON(t, w, http.StatusOK, `{"matches":[],"matches_truncated":false}`)
}

func TestResubmittingIsIdempotent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	key := h.key("alice")
	body := fmt.Sprintf(`{"tracks":[{%s,"recording_mbid":%q}]}`, identityJSON("a", 44100), mbidOf("r"))
	wantJSON(t, h.submit(key, body), http.StatusCreated, `{"created":true,"dropped_claims":0}`)
	wantJSON(t, h.submit(key, body), http.StatusOK, `{"created":false,"dropped_claims":0}`)

	w := h.do("GET", "/v1/audio/"+md5Of("a"), "")
	if got := countSubmitters(t, w); got != 1 {
		t.Fatalf("resubmission counted %d submitters, want 1", got)
	}
	wantJSON(t, h.submit(h.key("bob"), body), http.StatusCreated, `{"created":true,"dropped_claims":0}`)
	if got := countSubmitters(t, h.do("GET", "/v1/audio/"+md5Of("a"), "")); got != 2 {
		t.Fatalf("a second submitter counted %d submitters, want 2", got)
	}
}

func countSubmitters(t *testing.T, w *httptest.ResponseRecorder) int {
	t.Helper()
	var body struct {
		Matches []struct {
			Associations []struct{ Submitters int } `json:"associations"`
		} `json:"matches"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Matches) != 1 || len(body.Matches[0].Associations) != 1 {
		t.Fatalf("want one match with one association: %s", w.Body)
	}
	return body.Matches[0].Associations[0].Submitters
}

func TestDroppedClaimsAreReported(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var tracks []string
	for i := range store.MaxClaimsPerAudio + 2 {
		tracks = append(tracks, fmt.Sprintf(`{%s,"recording_mbid":%q}`, identityJSON("a", 44100), mbidOf(fmt.Sprint(i))))
	}
	w := h.submit(h.key("alice"), `{"tracks":[`+strings.Join(tracks, ",")+`]}`)
	wantJSON(t, w, http.StatusCreated, `{"created":true,"dropped_claims":2}`)
}

// matchedRates returns, for each result, the sample rates of its matches.
func matchedRates(t *testing.T, w *httptest.ResponseRecorder) [][]int {
	t.Helper()
	wantStatus(t, w, http.StatusOK)
	var body struct {
		Results []struct {
			Matches []struct {
				SampleRate int `json:"sample_rate"`
			} `json:"matches"`
		} `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	out := make([][]int, len(body.Results))
	for i, r := range body.Results {
		out[i] = []int{}
		for _, m := range r.Matches {
			out[i] = append(out[i], m.SampleRate)
		}
	}
	return out
}

func TestBulkLookupKeepsOrderAndDuplicates(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	key := h.key("alice")
	wantStatus(t, h.submit(key, fmt.Sprintf(`{"tracks":[{%s,"recording_mbid":%q},{%s,"recording_mbid":%q}]}`,
		identityJSON("a", 44100), mbidOf("r"), identityJSON("b", 48000), mbidOf("r"))), http.StatusCreated)

	w := h.do("POST", "/v1/lookup", fmt.Sprintf(`{"items":[{"md5":%q},{"md5":%q},{"md5":%q},{"md5":%q},{"md5":%q}]}`,
		md5Of("b"), md5Of("x"), md5Of("a"), md5Of("b"), md5Of("a")))
	got := matchedRates(t, w)
	want := [][]int{{48000}, {}, {44100}, {48000}, {44100}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("results %v, want %v", got, want)
	}

	wantJSON(t, h.do("POST", "/v1/lookup", `{"items":[]}`), http.StatusOK, `{"results":[]}`)
}

func TestBareMD5MatchesEveryIdentityFullMatchesOne(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	key := h.key("alice")
	wantStatus(t, h.submit(key, fmt.Sprintf(`{"tracks":[{%s,"recording_mbid":%q}]}`, identityJSON("a", 44100), mbidOf("r"))), http.StatusCreated)
	wantStatus(t, h.submit(h.key("bob"), fmt.Sprintf(`{"tracks":[{%s,"recording_mbid":%q},{%s,"recording_mbid":%q}]}`,
		identityJSON("a", 44100), mbidOf("r"), identityJSON("a", 48000), mbidOf("r"))), http.StatusCreated)

	w := h.do("POST", "/v1/lookup", fmt.Sprintf(`{"items":[{"md5":%q},{%s},{%s},{%s}]}`,
		md5Of("a"), identityJSON("a", 48000), identityJSON("a", 44100), identityJSON("a", 96000)))
	got := matchedRates(t, w)
	// The bare MD5 lists the audio with the most submitters first.
	want := [][]int{{44100, 48000}, {48000}, {44100}, {}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("results %v, want %v", got, want)
	}
}

func TestValidationErrors(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	key := h.key("alice")
	zero := strings.Repeat("0", 32)
	full := identityJSON("a", 44100)
	rec := fmt.Sprintf(`"recording_mbid":%q`, mbidOf("r"))
	many := `{"items":[` + strings.Repeat(`{"md5":"`+md5Of("a")+`"},`, store.MaxLookupItems) + `{"md5":"` + md5Of("a") + `"}]}`
	manyTracks := `{"tracks":[` + strings.Repeat(`{`+full+`,`+rec+`},`, store.MaxGroupSize) + `{` + full + `,` + rec + `}]}`
	for _, c := range []struct {
		name, path, body string
		code, at         string
	}{
		{"not json", "/v1/lookup", `{"items":`, "malformed_json", ""},
		{"trailing data", "/v1/lookup", `{"items":[]} {}`, "malformed_json", ""},
		{"trailing garbage", "/v1/lookup", `{"items":[]}x`, "malformed_json", ""},
		{"not an object", "/v1/lookup", `[]`, "malformed_json", ""},
		{"wrong type", "/v1/lookup", `{"items":[{"md5":5}]}`, "malformed_json", "/items/0/md5"},
		{"fractional number", "/v1/lookup", `{"items":[{"md5":"` + md5Of("a") + `","sample_rate":1.5}]}`, "malformed_json", "/items/0/sample_rate"},
		{"unknown field", "/v1/lookup", `{"items":[],"extra":1}`, "unknown_field", ""},
		{"unknown item field", "/v1/lookup", `{"items":[{"md5":"` + md5Of("a") + `","sha1":"x"}]}`, "unknown_field", ""},
		{"missing items", "/v1/lookup", `{}`, "missing_field", "/items"},
		{"null items", "/v1/lookup", `{"items":null}`, "missing_field", "/items"},
		{"missing md5", "/v1/lookup", `{"items":[{"md5":"` + md5Of("a") + `"},{}]}`, "missing_field", "/items/1/md5"},
		{"short md5", "/v1/lookup", `{"items":[{"md5":"abc"}]}`, "invalid_md5", "/items/0/md5"},
		{"uppercase md5", "/v1/lookup", `{"items":[{"md5":"` + strings.ToUpper(md5Of("a")) + `"}]}`, "invalid_md5", "/items/0/md5"},
		{"non-hex md5", "/v1/lookup", `{"items":[{"md5":"` + strings.Repeat("g", 32) + `"}]}`, "invalid_md5", "/items/0/md5"},
		{"zero md5", "/v1/lookup", `{"items":[{"md5":"` + zero + `"}]}`, "unset_md5", "/items/0/md5"},
		{"partial identity", "/v1/lookup", `{"items":[{"md5":"` + md5Of("a") + `","sample_rate":44100}]}`, "incomplete_identity", "/items/0"},
		{"zero samples", "/v1/lookup", `{"items":[{"md5":"` + md5Of("a") + `","sample_rate":44100,"bits_per_sample":16,"channels":2,"total_samples":0}]}`, "invalid_identity", "/items/0"},
		{"too many channels", "/v1/lookup", `{"items":[{"md5":"` + md5Of("a") + `","sample_rate":44100,"bits_per_sample":16,"channels":9,"total_samples":1}]}`, "invalid_identity", "/items/0"},
		{"negative rate", "/v1/lookup", `{"items":[{"md5":"` + md5Of("a") + `","sample_rate":-1,"bits_per_sample":16,"channels":2,"total_samples":1}]}`, "invalid_identity", "/items/0"},
		{"huge bits", "/v1/lookup", `{"items":[{"md5":"` + md5Of("a") + `","sample_rate":44100,"bits_per_sample":272,"channels":2,"total_samples":1}]}`, "invalid_identity", "/items/0"},
		{"too many items", "/v1/lookup", many, "too_many_items", "/items"},

		{"missing tracks", "/v1/submissions", `{}`, "missing_field", "/tracks"},
		{"empty group", "/v1/submissions", `{"tracks":[]}`, "empty_group", "/tracks"},
		{"too many tracks", "/v1/submissions", manyTracks, "too_many_items", "/tracks"},
		{"bare md5 track", "/v1/submissions", `{"tracks":[{"md5":"` + md5Of("a") + `",` + rec + `}]}`, "incomplete_identity", "/tracks/0"},
		{"zero md5 track", "/v1/submissions", `{"tracks":[{"md5":"` + zero + `","sample_rate":44100,"bits_per_sample":16,"channels":2,"total_samples":1,` + rec + `}]}`, "unset_md5", "/tracks/0/md5"},
		{"missing recording", "/v1/submissions", `{"tracks":[{` + full + `}]}`, "missing_field", "/tracks/0/recording_mbid"},
		{"bad recording", "/v1/submissions", `{"tracks":[{` + full + `,"recording_mbid":"nope"}]}`, "invalid_mbid", "/tracks/0/recording_mbid"},
		{"nil recording", "/v1/submissions", `{"tracks":[{` + full + `,"recording_mbid":"00000000-0000-0000-0000-000000000000"}]}`, "invalid_mbid", "/tracks/0/recording_mbid"},
		{"uppercase release", "/v1/submissions", `{"tracks":[{` + full + `,` + rec + `,"release_mbid":"` + strings.ToUpper(mbidOf("x")) + `"}]}`, "invalid_mbid", "/tracks/0/release_mbid"},
		{"unhyphenated track", "/v1/submissions", `{"tracks":[{` + full + `,` + rec + `,"track_mbid":"` + strings.ReplaceAll(mbidOf("x"), "-", "") + `"}]}`, "invalid_mbid", "/tracks/0/track_mbid"},
		{"second track bad", "/v1/submissions", `{"tracks":[{` + full + `,` + rec + `},{` + full + `,"recording_mbid":"x"}]}`, "invalid_mbid", "/tracks/1/recording_mbid"},
	} {
		t.Run(c.name, func(t *testing.T) {
			wantError(t, h.do("POST", c.path, c.body, "Authorization", "Bearer "+key), http.StatusBadRequest, c.code, c.at)
		})
	}

	t.Run("path md5", func(t *testing.T) {
		wantError(t, h.do("GET", "/v1/audio/"+zero, ""), http.StatusBadRequest, "unset_md5", "")
		wantError(t, h.do("GET", "/v1/audio/xyz", ""), http.StatusBadRequest, "invalid_md5", "")
	})
	t.Run("nothing was stored", func(t *testing.T) {
		var n int
		if err := h.pool.QueryRow(context.Background(), "SELECT count(*) FROM submission").Scan(&n); err != nil || n != 0 {
			t.Fatalf("rejected submissions stored %d rows, %v", n, err)
		}
	})
}

func TestMediaTypeAndBodySize(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	key := h.key("alice")
	auth := "Bearer " + key
	for _, path := range []string{"/v1/lookup", "/v1/submissions"} {
		for _, ct := range []string{"", "text/plain", "application/x-www-form-urlencoded", "application/jsonx"} {
			w := h.do("POST", path, `{}`, "Content-Type", "", "Content-Type", ct, "Authorization", auth)
			wantError(t, w, http.StatusUnsupportedMediaType, "unsupported_media_type", "")
		}
		w := h.do("POST", path, `{"items":[]}`, "Content-Type", "", "Content-Type", "application/json; charset=utf-8", "Authorization", auth)
		if w.Code == http.StatusUnsupportedMediaType {
			t.Errorf("%s refused application/json with a charset", path)
		}

		// Declared too large, and too large with no declared length.
		big := `{"items":[` + strings.Repeat(" ", 2<<20) + `]}`
		wantError(t, h.do("POST", path, big, "Authorization", auth), http.StatusRequestEntityTooLarge, "body_too_large", "")
		r := httptest.NewRequest("POST", path, io.MultiReader(strings.NewReader(big)))
		r.ContentLength = -1
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", auth)
		r.RemoteAddr = peer
		w = httptest.NewRecorder()
		h.h.ServeHTTP(w, r)
		wantError(t, w, http.StatusRequestEntityTooLarge, "body_too_large", "")
	}
}

// TestFullSizeRequestsFitTheCap sends the largest valid requests, indented,
// with every value at its longest, and expects them under the body cap.
func TestFullSizeRequestsFitTheCap(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	type item struct {
		MD5           string `json:"md5"`
		SampleRate    int64  `json:"sample_rate"`
		BitsPerSample int64  `json:"bits_per_sample"`
		Channels      int64  `json:"channels"`
		TotalSamples  int64  `json:"total_samples"`
		RecordingMBID string `json:"recording_mbid,omitempty"`
		ReleaseMBID   string `json:"release_mbid,omitempty"`
		TrackMBID     string `json:"track_mbid,omitempty"`
	}
	items := make([]item, store.MaxLookupItems)
	tracks := make([]item, store.MaxGroupSize)
	for i := range items {
		items[i] = item{md5Of(fmt.Sprint(i)), 1<<20 - 1, 32, 8, 1<<36 - 1, "", "", ""}
	}
	for i := range tracks {
		tracks[i] = item{md5Of(fmt.Sprint(i)), 1<<20 - 1, 32, 8, 1<<36 - 1, mbidOf("rec"), mbidOf("rel"), mbidOf(fmt.Sprint(i))}
	}
	lookup, _ := json.MarshalIndent(map[string]any{"items": items}, "\t\t\t\t", "\t\t\t\t")
	submission, _ := json.MarshalIndent(map[string]any{"tracks": tracks}, "\t\t\t\t", "\t\t\t\t")
	wantStatus(t, h.do("POST", "/v1/lookup", string(lookup)), http.StatusOK)
	wantStatus(t, h.submit(h.key("alice"), string(submission)), http.StatusCreated)
}

func TestSubmissionAuth(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	id, key, err := h.store.CreateSubmitter(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"tracks":[{%s,"recording_mbid":%q}]}`, identityJSON("a", 44100), mbidOf("r"))
	for _, c := range []struct {
		name, header, code string
	}{
		{"missing", "", "missing_api_key"},
		{"unknown key", "Bearer nope", "invalid_api_key"},
		{"wrong scheme", "Basic " + key, "invalid_api_key"},
		{"bare key", key, "invalid_api_key"},
		{"empty bearer", "Bearer ", "invalid_api_key"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := h.do("POST", "/v1/submissions", body, "Authorization", c.header)
			wantError(t, w, http.StatusUnauthorized, c.code, "")
			if w.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Errorf("WWW-Authenticate %q, want Bearer", w.Header().Get("WWW-Authenticate"))
			}
		})
	}
	w := h.do("POST", "/v1/submissions", body, "Authorization", "bearer "+key)
	wantStatus(t, w, http.StatusCreated)
	if v := w.Header().Values("WWW-Authenticate"); len(v) != 0 {
		t.Errorf("a successful submission has WWW-Authenticate %q", v)
	}

	if err := h.store.DisableSubmitter(ctx, id); err != nil {
		t.Fatal(err)
	}
	wantError(t, h.submit(key, body), http.StatusUnauthorized, "invalid_api_key", "")
	// Lookups need no key, and ignore one.
	wantStatus(t, h.do("POST", "/v1/lookup", `{"items":[]}`, "Authorization", "Bearer nope"), http.StatusOK)
}

func TestNoKeyRequiredMode(t *testing.T) {
	t.Parallel()
	var anonymous store.SubmitterID
	h := newHarness(t, func(c *server.Config) {
		c.RequireKey = false
		id, err := c.Store.AnonymousSubmitter(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		anonymous = id
		c.Anonymous = id
	})
	body := fmt.Sprintf(`{"tracks":[{%s,"recording_mbid":%q}]}`, identityJSON("a", 44100), mbidOf("r"))
	wantJSON(t, h.do("POST", "/v1/submissions", body), http.StatusCreated, `{"created":true,"dropped_claims":0}`)
	wantJSON(t, h.do("POST", "/v1/submissions", body), http.StatusOK, `{"created":false,"dropped_claims":0}`)
	// A keyed submitter still counts as a distinct submitter.
	wantStatus(t, h.submit(h.key("alice"), body), http.StatusCreated)
	if n := countSubmitters(t, h.do("GET", "/v1/audio/"+md5Of("a"), "")); n != 2 {
		t.Fatalf("%d submitters, want anonymous and alice", n)
	}
	// A key that is given is still checked.
	wantError(t, h.submit("nope", body), http.StatusUnauthorized, "invalid_api_key", "")

	var credited store.SubmitterID
	err := h.pool.QueryRow(context.Background(), "SELECT submitter_id FROM submission ORDER BY id LIMIT 1").Scan(&credited)
	if err != nil || credited != anonymous {
		t.Fatalf("first submission credited to %d, %v; want the anonymous submitter %d", credited, err, anonymous)
	}
}

func lookupItems(n int) string {
	items := make([]string, n)
	for i := range items {
		items[i] = fmt.Sprintf(`{"md5":%q}`, md5Of(fmt.Sprint(i)))
	}
	return `{"items":[` + strings.Join(items, ",") + `]}`
}

func TestLookupRateLimitChargesPerItemPerClient(t *testing.T) {
	t.Parallel()
	h := newHarness(t, func(c *server.Config) { c.Lookup = server.Limit{Rate: 0.01, Burst: 10} })
	wantStatus(t, h.do("POST", "/v1/lookup", lookupItems(6)), http.StatusOK)
	wantStatus(t, h.do("POST", "/v1/lookup", lookupItems(4)), http.StatusOK)
	w := h.do("POST", "/v1/lookup", lookupItems(1))
	wantError(t, w, http.StatusTooManyRequests, "rate_limited", "")
	if ra := w.Header().Get("Retry-After"); ra != "100" {
		t.Errorf("Retry-After %q, want 100 for one token at 0.01 per second", ra)
	}
	wantError(t, h.do("GET", "/v1/audio/"+md5Of("a"), ""), http.StatusTooManyRequests, "rate_limited", "")

	other := httptest.NewRequest("GET", "/v1/audio/"+md5Of("a"), nil)
	other.RemoteAddr = "203.0.113.9:1"
	w = httptest.NewRecorder()
	h.h.ServeHTTP(w, other)
	wantStatus(t, w, http.StatusOK)
}

func TestIPv6ClientsShareALimitPer64(t *testing.T) {
	t.Parallel()
	h := newHarness(t, func(c *server.Config) { c.Lookup = server.Limit{Rate: 0.01, Burst: 1} })
	get := func(addr string) int {
		r := httptest.NewRequest("GET", "/v1/audio/"+md5Of("a"), nil)
		r.RemoteAddr = addr
		w := httptest.NewRecorder()
		h.h.ServeHTTP(w, r)
		return w.Code
	}
	if c := get("[2001:db8:1:2::1]:1"); c != http.StatusOK {
		t.Fatalf("first request: %d", c)
	}
	if c := get("[2001:db8:1:2:ffff::9]:1"); c != http.StatusTooManyRequests {
		t.Fatalf("same /64: %d, want 429", c)
	}
	if c := get("[2001:db8:1:3::1]:1"); c != http.StatusOK {
		t.Fatalf("other /64: %d, want 200", c)
	}
}

func TestForwardedHeaderIsTrustedOnlyWhenNamed(t *testing.T) {
	t.Parallel()
	limit := func(c *server.Config) { c.Lookup = server.Limit{Rate: 0.01, Burst: 1} }

	direct := newHarness(t, limit)
	wantStatus(t, direct.do("GET", "/v1/audio/"+md5Of("a"), "", "X-Forwarded-For", "192.0.2.1"), http.StatusOK)
	// Without opting in, a different forwarded address is the same peer.
	wantStatus(t, direct.do("GET", "/v1/audio/"+md5Of("a"), "", "X-Forwarded-For", "192.0.2.2"), http.StatusTooManyRequests)

	proxied := newHarness(t, limit, func(c *server.Config) { c.ClientIPHeader = "X-Forwarded-For" })
	wantStatus(t, proxied.do("GET", "/v1/audio/"+md5Of("a"), "", "X-Forwarded-For", "192.0.2.1"), http.StatusOK)
	wantStatus(t, proxied.do("GET", "/v1/audio/"+md5Of("a"), "", "X-Forwarded-For", "192.0.2.2"), http.StatusOK)
	// The proxy appends the address it saw, so only the last entry counts;
	// a client cannot escape its limit by prepending addresses.
	wantStatus(t, proxied.do("GET", "/v1/audio/"+md5Of("a"), "", "X-Forwarded-For", "10.9.9.9, 192.0.2.1"), http.StatusTooManyRequests)
	wantStatus(t, proxied.do("GET", "/v1/audio/"+md5Of("a"), "", "X-Forwarded-For", "10.9.9.9", "X-Forwarded-For", "192.0.2.2"), http.StatusTooManyRequests)
}

func TestSubmitRateLimitIsPerKey(t *testing.T) {
	t.Parallel()
	h := newHarness(t, func(c *server.Config) { c.Submit = server.Limit{Rate: 0.01, Burst: 2} })
	alice, bob := h.key("alice"), h.key("bob")
	two := fmt.Sprintf(`{"tracks":[{%s,"recording_mbid":%q},{%s,"recording_mbid":%q}]}`,
		identityJSON("a", 44100), mbidOf("r"), identityJSON("b", 44100), mbidOf("r"))
	one := fmt.Sprintf(`{"tracks":[{%s,"recording_mbid":%q}]}`, identityJSON("c", 44100), mbidOf("r"))
	wantStatus(t, h.submit(alice, two), http.StatusCreated)
	w := h.submit(alice, one)
	wantError(t, w, http.StatusTooManyRequests, "rate_limited", "")
	if w.Header().Get("Retry-After") != "100" {
		t.Errorf("Retry-After %q, want 100", w.Header().Get("Retry-After"))
	}
	// Same address, different key.
	wantStatus(t, h.submit(bob, two), http.StatusCreated)
}

func TestLookupTimeoutIs503(t *testing.T) {
	t.Parallel()
	pool := pgtest.NewPool(t)
	ctx := context.Background()
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	h := server.New(server.Config{
		Store:  store.New(pool, store.Options{LookupTimeout: 200 * time.Millisecond}),
		Ping:   pool.Ping,
		Logger: slog.New(slog.DiscardHandler),
	})
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "LOCK TABLE claim IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/v1/audio/"+md5Of("a"), nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	wantError(t, w, http.StatusServiceUnavailable, "lookup_timeout", "")
}

func TestRoutingErrors(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	wantError(t, h.do("GET", "/nope", ""), http.StatusNotFound, "not_found", "")
	wantError(t, h.do("GET", "/v1/audio/", ""), http.StatusNotFound, "not_found", "")
	w := h.do("GET", "/v1/lookup", "")
	wantError(t, w, http.StatusMethodNotAllowed, "method_not_allowed", "")
	if w.Header().Get("Allow") != "POST" {
		t.Errorf("Allow %q, want POST", w.Header().Get("Allow"))
	}
	w = h.do("DELETE", "/v1/audio/"+md5Of("a"), "")
	wantError(t, w, http.StatusMethodNotAllowed, "method_not_allowed", "")
	if w.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("Allow %q, want GET, HEAD", w.Header().Get("Allow"))
	}
}

func TestHealthz(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	wantJSON(t, h.do("GET", "/healthz", ""), http.StatusOK, `{"status":"ok"}`)

	down := newHarness(t, func(c *server.Config) {
		c.Ping = func(context.Context) error { return fmt.Errorf("connection refused") }
	})
	wantError(t, down.do("GET", "/healthz", ""), http.StatusServiceUnavailable, "database_unavailable", "")
}

func TestPanicIs500WithErrorBody(t *testing.T) {
	t.Parallel()
	h := newHarness(t, func(c *server.Config) {
		c.Ping = func(context.Context) error { panic("boom") }
	})
	wantError(t, h.do("GET", "/healthz", ""), http.StatusInternalServerError, "internal_error", "")
	if !strings.Contains(h.logs.String(), `"status":500`) {
		t.Errorf("the panic was not logged as a 500: %s", h.logs)
	}
}

func TestLogsHaveRouteAndStatus(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.do("GET", "/v1/audio/"+md5Of("a"), "")
	h.do("GET", "/nope", "")
	var lines []map[string]any
	for line := range strings.Lines(h.logs.String()) {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line is not JSON: %q", line)
		}
		lines = append(lines, m)
	}
	if len(lines) != 2 {
		t.Fatalf("%d log lines, want 2", len(lines))
	}
	for i, want := range []struct {
		route  string
		status float64
	}{{"GET /v1/audio/{md5}", 200}, {"/", 404}} {
		l := lines[i]
		if l["method"] != "GET" || l["route"] != want.route || l["status"] != want.status {
			t.Errorf("log line %v, want route %q status %v", l, want.route, want.status)
		}
		if _, ok := l["duration_ms"].(float64); !ok {
			t.Errorf("log line %v has no duration_ms", l)
		}
	}
}

// TestNothingIdentifiesClients runs every kind of request with a distinctive
// address, key and submitter name, and looks for them, or any submitter
// identifier, in every response and log line.
func TestNothingIdentifiesClients(t *testing.T) {
	t.Parallel()
	h := newHarness(t, func(c *server.Config) {
		c.Lookup = server.Limit{Rate: 0.01, Burst: 2}
		c.Submit = server.Limit{Rate: 0.01, Burst: 2}
		c.ClientIPHeader = "X-Real-IP"
	})
	const ip, forwarded, name = "198.51.100.7", "203.0.113.201", "Zebedee Quux"
	id, key, err := h.store.CreateSubmitter(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"tracks":[{%s,"recording_mbid":%q}]}`, identityJSON("a", 44100), mbidOf("r"))
	var responses []*httptest.ResponseRecorder
	for range 3 {
		responses = append(responses,
			h.submit(key, body),
			h.submit(key+"x", body),
			h.do("POST", "/v1/lookup", lookupItems(1), "X-Real-IP", forwarded),
			h.do("GET", "/v1/audio/"+md5Of("a"), "", "X-Real-IP", forwarded),
			h.do("POST", "/v1/lookup", `{"items":[{"md5":"bad"}]}`),
			h.do("GET", "/nope", ""),
		)
	}
	ids := regexp.MustCompile(`"(id|submitter|submitter_id|name|ip|key|api_key)"\s*:`)
	idValue := fmt.Sprintf(`:%d[,}]`, id)
	for _, w := range responses {
		all := fmt.Sprint(w.Header()) + w.Body.String()
		for _, secret := range []string{ip, forwarded, key, name} {
			if strings.Contains(all, secret) {
				t.Errorf("response holds %q: %s", secret, all)
			}
		}
		if ids.MatchString(w.Body.String()) {
			t.Errorf("response names a submitter field: %s", w.Body)
		}
	}
	logs := h.logs.String()
	for _, secret := range []string{ip, forwarded, key, name, md5Of("a")} {
		if strings.Contains(logs, secret) {
			t.Errorf("logs hold %q:\n%s", secret, logs)
		}
	}
	if ids.MatchString(logs) || regexp.MustCompile(idValue).MatchString(strings.ReplaceAll(logs, `"status":`, "")) {
		t.Errorf("logs name a submitter:\n%s", logs)
	}
}

func TestClientItemLimitIsTheStoreLimit(t *testing.T) {
	for name, limit := range map[string]int{"lookup items": store.MaxLookupItems, "group tracks": store.MaxGroupSize} {
		if limit != api.MaxItems {
			t.Errorf("the store allows %d %s, the client sends up to api.MaxItems = %d", limit, name, api.MaxItems)
		}
	}
}
