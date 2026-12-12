package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/flactest"
	"github.com/CodeWithMa/flac-hash/internal/pgtest"
	"github.com/CodeWithMa/flac-hash/internal/server"
	"github.com/CodeWithMa/flac-hash/internal/store"
)

// world is one test's library, server and MusicBrainz. The library lives in
// a temporary directory that is the working directory, so paths in output
// are relative to it.
type world struct {
	t    *testing.T
	key  string
	env  map[string]string
	mb   *fakeMB
	mu   sync.Mutex
	sent [][]byte // bodies of POST /v1/submissions, in order
}

type worldOptions struct {
	lookup server.Limit
}

func newWorld(t *testing.T, opts worldOptions) *world {
	t.Helper()
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	st := store.New(pool, store.Options{})
	_, key, err := st.CreateSubmitter(ctx, "test")
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, key: key, mb: newFakeMB(t)}
	h := server.New(server.Config{
		Store: st, Ping: pool.Ping, RequireKey: true, Lookup: opts.lookup,
		Logger: slog.New(slog.DiscardHandler),
	})
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/submissions" {
			body, _ := io.ReadAll(r.Body)
			w.mu.Lock()
			w.sent = append(w.sent, body)
			w.mu.Unlock()
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		h.ServeHTTP(rw, r)
	}))
	t.Cleanup(srv.Close)
	w.env = map[string]string{
		"FLAC_HASH_SERVER":          srv.URL,
		"FLAC_HASH_API_KEY":         key,
		"FLAC_HASH_CACHE_DIR":       t.TempDir(),
		"FLAC_HASH_MUSICBRAINZ_URL": w.mb.srv.URL,
	}
	t.Chdir(t.TempDir())
	return w
}

func (w *world) submissions() [][]byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([][]byte(nil), w.sent...)
}

// run runs one flac-hash command with the world's environment and returns
// its output and exit status, as main would print and exit with. It fails
// the test if the command changed any file under the working directory or
// printed the API key.
func (w *world) run(args ...string) (stdout, stderr string, code int) {
	w.t.Helper()
	before := snapshot(w.t)
	var out, errOut bytes.Buffer
	err := run(context.Background(), args, func(k string) string { return w.env[k] }, &out, &errOut)
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(&errOut, "flac-hash:", err)
	}
	if after := snapshot(w.t); !mapsEqual(before, after) {
		w.t.Errorf("flac-hash %s changed files:\nbefore %v\nafter  %v", strings.Join(args, " "), before, after)
	}
	for _, s := range []string{out.String(), errOut.String()} {
		if strings.Contains(s, w.key) {
			w.t.Errorf("flac-hash %s printed the API key", strings.Join(args, " "))
		}
	}
	return out.String(), errOut.String(), exitCode(err)
}

// mustRun runs a command that must exit with want.
func (w *world) mustRun(want int, args ...string) (stdout, stderr string) {
	w.t.Helper()
	stdout, stderr, code := w.run(args...)
	if code != want {
		w.t.Fatalf("flac-hash %s: exit %d, want %d\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), code, want, stdout, stderr)
	}
	return stdout, stderr
}

// runJSON runs a command with -json and decodes its output into v.
func (w *world) runJSON(want int, v any, args ...string) string {
	w.t.Helper()
	args = append(args[:1:1], append([]string{"-json"}, args[1:]...)...)
	stdout, stderr := w.mustRun(want, args...)
	dec := json.NewDecoder(strings.NewReader(stdout))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		w.t.Fatalf("flac-hash %s: output is not the documented JSON: %v\n%s", strings.Join(args, " "), err, stdout)
	}
	return stderr
}

// fileState is what a command must leave alone: bytes, size, mode and
// modification time.
type fileState struct {
	sum   [32]byte
	size  int64
	mode  fs.FileMode
	mtime time.Time
}

func snapshot(t *testing.T) map[string]fileState {
	t.Helper()
	files := map[string]fileState{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		s := fileState{size: fi.Size(), mode: fi.Mode(), mtime: fi.ModTime()}
		if b, err := os.ReadFile(path); err == nil {
			s.sum = sha256.Sum256(b)
		}
		files[path] = s
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func mapsEqual(a, b map[string]fileState) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || !v.mtime.Equal(w.mtime) || v.sum != w.sum || v.size != w.size || v.mode != w.mode {
			return false
		}
	}
	return true
}

// MBIDs for generated tracks and releases.
func recordingMBID(seed uint64) string { return fmt.Sprintf("%08x-0000-4000-8000-000000000001", seed) }
func trackMBID(seed uint64) string     { return fmt.Sprintf("%08x-0000-4000-8000-000000000002", seed) }
func releaseMBID(n int) string         { return fmt.Sprintf("%08x-0000-4000-8000-000000000003", n) }

// track is a FLAC file to generate: its audio comes from seed, and its tags
// are set with metaflac after encoding.
type track struct {
	path  string
	seed  uint64
	tags  []string
	noMD5 bool
}

// tagged is a track with the recording, release and track MBIDs Picard
// would write.
func tagged(path string, seed uint64, release int) track {
	return track{path: path, seed: seed, tags: []string{
		"MUSICBRAINZ_TRACKID=" + recordingMBID(seed),
		"MUSICBRAINZ_ALBUMID=" + releaseMBID(release),
		"MUSICBRAINZ_RELEASETRACKID=" + trackMBID(seed),
		"TITLE=generated",
	}}
}

func untagged(path string, seed uint64) track {
	return track{path: path, seed: seed, tags: []string{"TITLE=no MusicBrainz tags"}}
}

func (w *world) write(tracks ...track) {
	w.t.Helper()
	for _, tr := range tracks {
		if err := os.MkdirAll(filepath.Dir(tr.path), 0o755); err != nil {
			w.t.Fatal(err)
		}
		var extra []string
		if tr.noMD5 {
			extra = append(extra, "--no-md5-sum")
		}
		flactest.EncodeTo(w.t, tr.path, flactest.Stream{Rate: 44100, Bits: 16, Channels: 2, Frames: 4410, Seed: tr.seed}, extra...)
		if len(tr.tags) > 0 {
			args := []string{"--no-utf8-convert"}
			for _, tag := range tr.tags {
				args = append(args, "--set-tag="+tag)
			}
			flactest.Run(w.t, "metaflac", append(args, tr.path)...)
		}
	}
}

func writeFile(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// corruptAudio flips bytes in the middle of a file's audio frames, leaving
// its metadata intact.
func corruptAudio(t *testing.T, path string) {
	t.Helper()
	b := flactest.ReadBytes(t, path)
	for i := len(b) / 2; i < len(b)/2+64; i++ {
		b[i] ^= 0x5a
	}
	writeFile(t, path, b)
}

// fakeMB is a MusicBrainz web service serving bodies by request path. It
// answers 404 for anything else, or status for everything when status is
// set.
type fakeMB struct {
	srv      *httptest.Server
	mu       sync.Mutex
	bodies   map[string]string
	status   int
	requests []*http.Request
}

func newFakeMB(t *testing.T) *fakeMB {
	f := &fakeMB{bodies: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r)
		body, ok := f.bodies[r.URL.Path]
		status := f.status
		f.mu.Unlock()
		switch {
		case status != 0:
			w.WriteHeader(status)
		case ok:
			_, _ = io.WriteString(w, body)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeMB) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

type mbCredit struct {
	Name       string `json:"name"`
	JoinPhrase string `json:"joinphrase"`
}

type mbRecording struct {
	ID           string     `json:"id"`
	Title        string     `json:"title"`
	ArtistCredit []mbCredit `json:"artist-credit"`
}

// addRelease serves a release titled title by artist, whose tracks are the
// tracks and recordings of seeds, each titled "Track <seed>". A seed in
// merged lists its track with another recording MBID, as after MusicBrainz
// merged the tagged recording into another.
func (f *fakeMB) addRelease(n int, title, artist string, seeds []uint64, merged ...uint64) {
	type trackJSON struct {
		ID        string      `json:"id"`
		Title     string      `json:"title"`
		Recording mbRecording `json:"recording"`
	}
	var tracks []trackJSON
	for _, s := range seeds {
		title := fmt.Sprintf("Track %d", s)
		rec := recordingMBID(s)
		if slices.Contains(merged, s) {
			rec = recordingMBID(s + 1000)
		}
		tracks = append(tracks, trackJSON{trackMBID(s), title, mbRecording{rec, title, []mbCredit{{artist, ""}}}})
	}
	f.set("/ws/2/release/"+releaseMBID(n), map[string]any{
		"id": releaseMBID(n), "title": title,
		"artist-credit": []mbCredit{{artist, ""}},
		"media":         []any{map[string]any{"position": 1, "tracks": tracks}},
	})
}

// addRecording serves the recording of seed, titled "Recording <seed>".
func (f *fakeMB) addRecording(seed uint64, artist string) {
	f.set("/ws/2/recording/"+recordingMBID(seed), mbRecording{recordingMBID(seed), fmt.Sprintf("Recording %d", seed), []mbCredit{{artist, ""}}})
}

func (f *fakeMB) set(path string, v any) {
	b, _ := json.Marshal(v)
	f.mu.Lock()
	f.bodies[path] = string(b)
	f.mu.Unlock()
}

func (f *fakeMB) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.requests {
		out = append(out, r.URL.Path)
	}
	return out
}

// The JSON output as documented, decoded with unknown fields rejected so a
// test fails when the shape changes.
type (
	identityJSON struct {
		MD5           string `json:"md5"`
		SampleRate    int    `json:"sample_rate"`
		BitsPerSample int    `json:"bits_per_sample"`
		Channels      int    `json:"channels"`
		TotalSamples  int    `json:"total_samples"`
	}
	tagsJSON struct {
		RecordingMBID *string `json:"recording_mbid"`
		ReleaseMBID   *string `json:"release_mbid"`
		TrackMBID     *string `json:"track_mbid"`
	}
	fileJSON struct {
		Path     string        `json:"path"`
		Status   string        `json:"status"`
		Error    *string       `json:"error"`
		Identity *identityJSON `json:"identity"`
		Tags     *tagsJSON     `json:"tags"`
		Warnings []string      `json:"warnings"`
	}
	scanJSON struct {
		Directories []struct {
			Path  string     `json:"path"`
			Files []fileJSON `json:"files"`
		} `json:"directories"`
		Summary struct {
			Files   int            `json:"files"`
			Usable  int            `json:"usable"`
			Skipped map[string]int `json:"skipped"`
		} `json:"summary"`
	}
	nameJSON struct {
		Title  string `json:"title"`
		Artist string `json:"artist"`
	}
	associationJSON struct {
		RecordingMBID string    `json:"recording_mbid"`
		ReleaseMBID   *string   `json:"release_mbid"`
		TrackMBID     *string   `json:"track_mbid"`
		Submitters    int       `json:"submitters"`
		FirstSeen     string    `json:"first_seen"`
		LastSeen      string    `json:"last_seen"`
		Recording     *nameJSON `json:"recording"`
		Release       *nameJSON `json:"release"`
	}
	releaseMatchJSON struct {
		ReleaseMBID string    `json:"release_mbid"`
		Release     *nameJSON `json:"release"`
		Files       int       `json:"files"`
		Of          int       `json:"of"`
	}
	lookupJSON struct {
		Directories []struct {
			Path     string             `json:"path"`
			Releases []releaseMatchJSON `json:"releases"`
			Files    []struct {
				fileJSON
				Result                string            `json:"result"`
				Associations          []associationJSON `json:"associations"`
				AssociationsTruncated bool              `json:"associations_truncated"`
			} `json:"files"`
		} `json:"directories"`
		Summary struct {
			Files   int `json:"files"`
			Known   int `json:"known"`
			Unknown int `json:"unknown"`
			Skipped int `json:"skipped"`
		} `json:"summary"`
	}
	submitJSON struct {
		Directories []struct {
			Path  string `json:"path"`
			Files []struct {
				fileJSON
				Submit      string  `json:"submit"`
				SubmitError *string `json:"submit_error"`
			} `json:"files"`
			Groups []struct {
				Files         []string        `json:"files"`
				Result        string          `json:"result"`
				DroppedClaims int             `json:"dropped_claims"`
				Request       json.RawMessage `json:"request"`
			} `json:"groups"`
		} `json:"directories"`
		Summary struct {
			DryRun          bool           `json:"dry_run"`
			Files           int            `json:"files"`
			Sent            int            `json:"sent"`
			Skipped         map[string]int `json:"skipped"`
			GroupsCreated   int            `json:"groups_created"`
			GroupsUnchanged int            `json:"groups_unchanged"`
			DroppedClaims   int            `json:"dropped_claims"`
		} `json:"summary"`
	}
)

// results maps each file of a lookup to its result.
func (l lookupJSON) results() map[string]string {
	out := map[string]string{}
	for _, d := range l.Directories {
		for _, f := range d.Files {
			out[f.Path] = f.Result
		}
	}
	return out
}

// outcomes maps each file of a submission to its submit outcome.
func (s submitJSON) outcomes() map[string]string {
	out := map[string]string{}
	for _, d := range s.Directories {
		for _, f := range d.Files {
			out[f.Path] = f.Submit
		}
	}
	return out
}

func wantMap(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s: got %v, want %v", what, got, want)
		return
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %s is %q, want %q (all: %v)", what, k, got[k], v, got)
		}
	}
}

func wantContains(t *testing.T, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			t.Errorf("output lacks %q:\n%s", sub, s)
		}
	}
}
