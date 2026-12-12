package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client calls a flac-hash server. It waits and retries when the server
// answers 429, as Retry-After asks.
type Client struct {
	// Base is the server's URL; the API's paths are appended to it.
	Base *url.URL
	// Key is the API key sent with submissions, or empty to send none.
	Key       string
	UserAgent string
	HTTP      *http.Client
	// OnRateLimit, when set, is called before each wait for a 429.
	OnRateLimit func(wait time.Duration)
}

// maxRateLimitWaits bounds how many times in a row one request waits for a
// 429. The server never asks a client to wait longer than its largest
// request takes to refill, so only other clients sharing the limit can use
// these up.
const maxRateLimitWaits = 30

// ParseBase parses a server URL given by a user.
func ParseBase(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("%q is not an http or https URL", s)
	}
	return u, nil
}

// Lookup sends one lookup of up to MaxItems items and returns one result per
// item, in order.
func (c *Client) Lookup(ctx context.Context, items []LookupItem) ([]Result, error) {
	var resp LookupResponse
	if err := c.post(ctx, "/v1/lookup", LookupRequest{Items: items}, false, &resp); err != nil {
		return nil, err
	}
	if len(resp.Results) != len(items) {
		return nil, fmt.Errorf("the server answered %d results for %d items", len(resp.Results), len(items))
	}
	return resp.Results, nil
}

// Submit sends one group of up to MaxItems tracks.
func (c *Client) Submit(ctx context.Context, tracks []Track) (SubmissionResponse, error) {
	var resp SubmissionResponse
	err := c.post(ctx, "/v1/submissions", SubmissionRequest{Tracks: tracks}, true, &resp)
	return resp, err
}

// post sends body as JSON and decodes a 2xx answer into out. Any other
// answer is returned as an *Error.
func (c *Client) post(ctx context.Context, path string, body any, withKey bool, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	endpoint := c.Base.JoinPath(path).String()
	for waits := 0; ; waits++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", c.UserAgent)
		if withKey && c.Key != "" {
			req.Header.Set("Authorization", "Bearer "+c.Key)
		}
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return err
		}
		if resp.StatusCode == http.StatusTooManyRequests && waits < maxRateLimitWaits {
			wait := retryAfter(resp.Header.Get("Retry-After"), time.Now())
			drain(resp)
			if c.OnRateLimit != nil {
				c.OnRateLimit(wait)
			}
			if err := sleep(ctx, wait); err != nil {
				return err
			}
			continue
		}
		defer drain(resp)
		return decodeResponse(resp, out)
	}
}

func decodeResponse(resp *http.Response, out any) error {
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 == 2 {
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("the server's answer is not the expected JSON: %w", err)
		}
		return nil
	}
	var e ErrorResponse
	if json.Unmarshal(body, &e) != nil || e.Error == nil {
		return &Error{Status: resp.StatusCode, Message: strings.ToLower(http.StatusText(resp.StatusCode))}
	}
	e.Error.Status = resp.StatusCode
	return e.Error
}

// retryAfter reads a Retry-After header in seconds or as a date. It waits
// at least a second and at most ten minutes.
func retryAfter(h string, now time.Time) time.Duration {
	wait := time.Second
	if secs, err := strconv.Atoi(strings.TrimSpace(h)); err == nil {
		wait = time.Duration(secs) * time.Second
	} else if t, err := http.ParseTime(h); err == nil {
		wait = t.Sub(now)
	}
	return min(max(wait, time.Second), 10*time.Minute)
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
}
