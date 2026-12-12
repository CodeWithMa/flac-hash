package musicbrainz_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/model"
	"github.com/CodeWithMa/flac-hash/internal/musicbrainz"
)

const (
	releaseID   = "4e304316-386d-3409-af2e-78857eec5cfe"
	recordingID = "b1a9c0e9-d987-4042-ae91-78d6a3267d69"
	missingID   = "0d3c3c1c-5c4b-4d0a-9a39-3bb1b1d16b0b"
	agent       = "flac-hash/test ( https://github.com/CodeWithMa/flac-hash )"
)

const releaseJSON = `{"id":"` + releaseID + `","title":"Album","artist-credit":[{"name":"A","joinphrase":" & "},{"name":"B","joinphrase":""}],
"media":[{"position":1,"tracks":[{"id":"x","title":"Song (album version)","artist-credit":[],"recording":{"id":"` + recordingID + `","title":"Song","artist-credit":[{"name":"A","joinphrase":""}]}}]}]}`

// fakeMB serves canned answers per request path and records each request.
type fakeMB struct {
	mu       sync.Mutex
	requests []*http.Request
	times    []time.Time
	answer   func(n int, r *http.Request) (status int, header http.Header, body string)
}

func (f *fakeMB) start(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r)
		f.times = append(f.times, time.Now())
		n := len(f.requests)
		f.mu.Unlock()
		status, header, body := f.answer(n, r)
		for k, v := range header {
			w.Header()[k] = v
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (f *fakeMB) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func catalogue(_ int, r *http.Request) (int, http.Header, string) {
	switch r.URL.Path {
	case "/ws/2/release/" + releaseID:
		return http.StatusOK, nil, releaseJSON
	case "/ws/2/recording/" + recordingID:
		return http.StatusOK, nil, `{"id":"` + recordingID + `","title":"Song","artist-credit":[{"name":"A","joinphrase":""}]}`
	}
	return http.StatusNotFound, nil, `{"error":"Not Found"}`
}

func newClient(base, cache string) *musicbrainz.Client {
	return &musicbrainz.Client{
		BaseURL: base, UserAgent: agent, CacheDir: cache, CacheFor: time.Hour,
		Interval: 50 * time.Millisecond, HTTP: http.DefaultClient,
	}
}

func mbid(t *testing.T, s string) model.MBID {
	t.Helper()
	id, err := model.ParseMBID(s)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestReleaseNamesItsRecordings(t *testing.T) {
	f := &fakeMB{answer: catalogue}
	c := newClient(f.start(t).URL, "")
	r, err := c.Release(context.Background(), mbid(t, releaseID))
	if err != nil {
		t.Fatal(err)
	}
	if r.Title != "Album" || r.Artist != "A & B" {
		t.Errorf("release %q by %q, want \"Album\" by \"A & B\"", r.Title, r.Artist)
	}
	if got := r.Recordings[recordingID]; got != (musicbrainz.Recording{Title: "Song (album version)", Artist: "A"}) {
		t.Errorf("recording %+v, want the track's title and the recording's credit", got)
	}
	track := "x"
	if got, ok := r.Track(&track, missingID); !ok || got.Title != "Song (album version)" {
		t.Errorf("by track MBID with a merged recording: %+v, %v", got, ok)
	}
	if _, ok := r.Track(nil, missingID); ok {
		t.Error("found a recording that is not on the release")
	}
	req := f.requests[0]
	if req.Header.Get("User-Agent") != agent {
		t.Errorf("User-Agent %q, want %q", req.Header.Get("User-Agent"), agent)
	}
	if q := req.URL.Query(); q.Get("fmt") != "json" || !strings.Contains(q.Get("inc"), "recordings") {
		t.Errorf("query %q, want fmt=json and inc with recordings", req.URL.RawQuery)
	}
}

func TestCacheAnswersTheSecondClient(t *testing.T) {
	f := &fakeMB{answer: catalogue}
	base, cache := f.start(t).URL, t.TempDir()
	ctx := context.Background()
	for range 2 {
		c := newClient(base, cache)
		if _, err := c.Release(ctx, mbid(t, releaseID)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Recording(ctx, mbid(t, missingID)); !errors.Is(err, musicbrainz.ErrNotFound) {
			t.Errorf("missing recording: error %v, want ErrNotFound", err)
		}
	}
	if n := f.count(); n != 2 {
		t.Errorf("%d requests, want 2: the second client should answer from the cache", n)
	}

	stale := newClient(base, cache)
	stale.CacheFor = 0
	if _, err := stale.Release(ctx, mbid(t, releaseID)); err != nil {
		t.Fatal(err)
	}
	if n := f.count(); n != 3 {
		t.Errorf("%d requests, want 3: an expired entry should be fetched again", n)
	}
}

func TestRequestsAreSpacedByInterval(t *testing.T) {
	f := &fakeMB{answer: catalogue}
	c := newClient(f.start(t).URL, "")
	c.Interval = 200 * time.Millisecond
	for range 3 {
		_, _ = c.Recording(context.Background(), mbid(t, recordingID))
	}
	for i := 1; i < len(f.times); i++ {
		if gap := f.times[i].Sub(f.times[i-1]); gap < 190*time.Millisecond {
			t.Errorf("request %d came %v after the one before, want at least 200ms", i+1, gap)
		}
	}
}

func TestUnavailableIsRetriedThenGivenUp(t *testing.T) {
	busyOnce := &fakeMB{answer: func(n int, r *http.Request) (int, http.Header, string) {
		if n == 1 {
			return http.StatusServiceUnavailable, http.Header{"Retry-After": {"1"}}, ""
		}
		return catalogue(n, r)
	}}
	c := newClient(busyOnce.start(t).URL, "")
	start := time.Now()
	if _, err := c.Release(context.Background(), mbid(t, releaseID)); err != nil {
		t.Fatalf("after one 503: %v", err)
	}
	if waited := time.Since(start); waited < 900*time.Millisecond {
		t.Errorf("retried after %v, want Retry-After's 1s", waited)
	}

	down := &fakeMB{answer: func(int, *http.Request) (int, http.Header, string) {
		return http.StatusServiceUnavailable, http.Header{"Retry-After": {"1"}}, ""
	}}
	c = newClient(down.start(t).URL, t.TempDir())
	if _, err := c.Release(context.Background(), mbid(t, releaseID)); err == nil || errors.Is(err, musicbrainz.ErrNotFound) {
		t.Errorf("always 503: error %v, want a failure other than ErrNotFound", err)
	}
	if n := down.count(); n != 3 {
		t.Errorf("%d attempts, want 3", n)
	}
	if _, err := c.Release(context.Background(), mbid(t, releaseID)); err == nil {
		t.Error("a failure was cached")
	}
}
