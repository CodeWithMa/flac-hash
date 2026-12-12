// Package musicbrainz resolves MBIDs to names through the MusicBrainz web
// service. It sends at most one request per Interval, as MusicBrainz asks of
// every client, and keeps what it learns in an on-disk cache.
package musicbrainz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/model"
)

const DefaultBaseURL = "https://musicbrainz.org"

// ErrNotFound means MusicBrainz has no entity with the MBID.
var ErrNotFound = errors.New("not in MusicBrainz")

// Release is a release and its tracks, by track MBID and by recording MBID.
type Release struct {
	Title      string               `json:"title"`
	Artist     string               `json:"artist"`
	Tracks     map[string]Recording `json:"tracks"`
	Recordings map[string]Recording `json:"recordings"`
}

// Track finds a track by its track MBID, which a merge of its recording
// leaves alone, and else by its recording MBID.
func (r Release) Track(trackMBID *string, recordingMBID string) (Recording, bool) {
	if trackMBID != nil {
		if rec, ok := r.Tracks[*trackMBID]; ok {
			return rec, true
		}
	}
	rec, ok := r.Recordings[recordingMBID]
	return rec, ok
}

// Recording is a recording's title and artist credit. Read from a release,
// they are the track's, as printed on that release.
type Recording struct {
	Title  string `json:"title"`
	Artist string `json:"artist"`
}

type Client struct {
	// BaseURL is the web service's origin, such as DefaultBaseURL.
	BaseURL string
	// UserAgent names the application and how to reach its authors, as
	// MusicBrainz requires.
	UserAgent string
	// CacheDir holds cached answers; empty means no cache.
	CacheDir string
	// CacheFor is how long a cached answer is used.
	CacheFor time.Duration
	// Interval is the least time between two requests.
	Interval time.Duration
	HTTP     *http.Client

	mu   sync.Mutex
	next time.Time // when the next request may start
}

// maxAttempts bounds the requests for one entity when MusicBrainz answers
// 503, its answer to a client that is too fast or a server that is busy.
const maxAttempts = 3

// Release returns the release with its recordings, fetched in one request.
func (c *Client) Release(ctx context.Context, id model.MBID) (Release, error) {
	var r Release
	err := c.get(ctx, "release", id, "recordings+artist-credits", &r, func(body []byte) error {
		var w wireRelease
		if err := json.Unmarshal(body, &w); err != nil {
			return err
		}
		r = Release{Title: w.Title, Artist: w.ArtistCredit.String(), Tracks: map[string]Recording{}, Recordings: map[string]Recording{}}
		for _, m := range w.Media {
			for _, t := range m.Tracks {
				credit := t.ArtistCredit
				if len(credit) == 0 {
					credit = t.Recording.ArtistCredit
				}
				rec := Recording{Title: t.Title, Artist: credit.String()}
				r.Tracks[t.ID] = rec
				r.Recordings[t.Recording.ID] = rec
			}
		}
		return nil
	})
	return r, err
}

// Recording returns one recording.
func (c *Client) Recording(ctx context.Context, id model.MBID) (Recording, error) {
	var r Recording
	err := c.get(ctx, "recording", id, "artist-credits", &r, func(body []byte) error {
		var w wireRecording
		if err := json.Unmarshal(body, &w); err != nil {
			return err
		}
		r = Recording{Title: w.Title, Artist: w.ArtistCredit.String()}
		return nil
	})
	return r, err
}

// The web service's JSON, as much of it as is read.
type (
	wireCredit []struct {
		Name       string `json:"name"`
		JoinPhrase string `json:"joinphrase"`
	}
	wireRecording struct {
		ID           string     `json:"id"`
		Title        string     `json:"title"`
		ArtistCredit wireCredit `json:"artist-credit"`
	}
	wireRelease struct {
		Title        string     `json:"title"`
		ArtistCredit wireCredit `json:"artist-credit"`
		Media        []struct {
			Tracks []struct {
				ID           string        `json:"id"`
				Title        string        `json:"title"`
				ArtistCredit wireCredit    `json:"artist-credit"`
				Recording    wireRecording `json:"recording"`
			} `json:"tracks"`
		} `json:"media"`
	}
)

func (w wireCredit) String() string {
	var b strings.Builder
	for _, c := range w {
		b.WriteString(c.Name)
		b.WriteString(c.JoinPhrase)
	}
	return b.String()
}

// cached is a cache file: the entity, or that MusicBrainz does not have it.
type cached struct {
	Fetched  time.Time       `json:"fetched"`
	NotFound bool            `json:"not_found,omitempty"`
	Value    json.RawMessage `json:"value,omitempty"`
}

// get answers from the cache when it can, and otherwise fetches
// /ws/2/<entity>/<id>, parses the body with parse and caches the result,
// which parse has stored in out.
func (c *Client) get(ctx context.Context, entity string, id model.MBID, inc string, out any, parse func([]byte) error) error {
	path := c.cachePath(entity, id)
	if hit, err := c.readCache(path, out); hit && err != nil {
		return fmt.Errorf("%s %s: %w", entity, id, err)
	} else if hit {
		return nil
	}
	u := strings.TrimSuffix(c.BaseURL, "/") + "/ws/2/" + entity + "/" + id.String() + "?inc=" + inc + "&fmt=json"
	body, err := c.fetch(ctx, u)
	if errors.Is(err, ErrNotFound) {
		c.writeCache(path, cached{Fetched: time.Now(), NotFound: true})
		return fmt.Errorf("%s %s: %w", entity, id, err)
	}
	if err != nil {
		return fmt.Errorf("%s %s: %w", entity, id, err)
	}
	if err := parse(body); err != nil {
		return fmt.Errorf("%s %s: unexpected answer: %w", entity, id, err)
	}
	if v, err := json.Marshal(out); err == nil {
		c.writeCache(path, cached{Fetched: time.Now(), Value: v})
	}
	return nil
}

func (c *Client) fetch(ctx context.Context, u string) ([]byte, error) {
	for attempt := 1; ; attempt++ {
		if err := c.wait(ctx); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", c.UserAgent)
		req.Header.Set("Accept", "application/json")
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		_ = resp.Body.Close()
		switch {
		case err != nil:
			return nil, err
		case resp.StatusCode == http.StatusOK:
			return body, nil
		case resp.StatusCode == http.StatusNotFound:
			return nil, ErrNotFound
		case (resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusTooManyRequests) && attempt < maxAttempts:
			c.backOff(resp.Header.Get("Retry-After"), attempt)
		default:
			return nil, fmt.Errorf("MusicBrainz answered %s", resp.Status)
		}
	}
}

// wait blocks until the next request may start, and reserves that slot.
func (c *Client) wait(ctx context.Context) error {
	c.mu.Lock()
	now := time.Now()
	start := now
	if c.next.After(now) {
		start = c.next
	}
	c.next = start.Add(c.Interval)
	c.mu.Unlock()
	t := time.NewTimer(start.Sub(now))
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// backOff pushes the next request back by Retry-After seconds, or by a
// doubling number of seconds when there is none.
func (c *Client) backOff(retryAfter string, attempt int) {
	d := time.Duration(1<<attempt) * time.Second
	if secs, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && secs > 0 {
		d = min(time.Duration(secs)*time.Second, time.Minute)
	}
	c.mu.Lock()
	if later := time.Now().Add(d); later.After(c.next) {
		c.next = later
	}
	c.mu.Unlock()
}

func (c *Client) cachePath(entity string, id model.MBID) string {
	if c.CacheDir == "" {
		return ""
	}
	return filepath.Join(c.CacheDir, entity, id.String()+".json")
}

// readCache reports whether path holds a fresh answer, and decodes it into
// out or returns ErrNotFound.
func (c *Client) readCache(path string, out any) (bool, error) {
	if path == "" {
		return false, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return false, nil
	}
	var e cached
	if json.Unmarshal(b, &e) != nil || time.Since(e.Fetched) > c.CacheFor {
		return false, nil
	}
	if e.NotFound {
		return true, ErrNotFound
	}
	return json.Unmarshal(e.Value, out) == nil, nil
}

// writeCache stores e at path through a rename, so a reader never sees half
// a file. A cache that cannot be written only costs requests later.
func (c *Client) writeCache(path string, e cached) {
	if path == "" {
		return
	}
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(path), 0o755) != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return
	}
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(tmp.Name(), path) != nil {
		_ = os.Remove(tmp.Name())
	}
}
