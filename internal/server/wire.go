package server

import (
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/model"
	"github.com/CodeWithMa/flac-hash/internal/store"
)

// The JSON shapes of the API. Requests are parsed into model and store types
// here, and nothing past this file sees the wire form.

type lookupRequest struct {
	Items []lookupItem `json:"items"`
}

// lookupItem is a bare MD5 when only md5 is set, and a full identity when all
// five fields are set. Numbers are decoded wide so that a value out of range
// is reported as an invalid identity rather than as malformed JSON.
type lookupItem struct {
	MD5           *string `json:"md5"`
	SampleRate    *int64  `json:"sample_rate"`
	BitsPerSample *int64  `json:"bits_per_sample"`
	Channels      *int64  `json:"channels"`
	TotalSamples  *int64  `json:"total_samples"`
}

type submissionRequest struct {
	Tracks []track `json:"tracks"`
}

type track struct {
	lookupItem
	RecordingMBID *string `json:"recording_mbid"`
	ReleaseMBID   *string `json:"release_mbid"`
	TrackMBID     *string `json:"track_mbid"`
}

type lookupResponse struct {
	Results []result `json:"results"`
}

type result struct {
	Matches          []match `json:"matches"`
	MatchesTruncated bool    `json:"matches_truncated"`
}

type identity struct {
	MD5           string `json:"md5"`
	SampleRate    uint32 `json:"sample_rate"`
	BitsPerSample uint8  `json:"bits_per_sample"`
	Channels      uint8  `json:"channels"`
	TotalSamples  uint64 `json:"total_samples"`
}

type match struct {
	identity
	Associations          []association `json:"associations"`
	AssociationsTruncated bool          `json:"associations_truncated"`
}

// association carries no submitter, only how many distinct submitters
// reported it, and its times as UTC calendar dates.
type association struct {
	RecordingMBID string  `json:"recording_mbid"`
	ReleaseMBID   *string `json:"release_mbid"`
	TrackMBID     *string `json:"track_mbid"`
	Submitters    int     `json:"submitters"`
	FirstSeen     string  `json:"first_seen"`
	LastSeen      string  `json:"last_seen"`
}

type submissionResponse struct {
	Created       bool `json:"created"`
	DroppedClaims int  `json:"dropped_claims"`
}

type errorResponse struct {
	Error *apiError `json:"error"`
}

// apiError is the one error body of the API. Code is stable and meant for
// programs; Message is for people. Path, a JSON Pointer into the request
// body, names the offending value when there is one.
type apiError struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Path    string `json:"path,omitempty"`
}

func (e *apiError) Error() string { return e.Code + ": " + e.Message }

func errorf(status int, code, format string, args ...any) *apiError {
	return &apiError{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

func (e *apiError) at(format string, args ...any) *apiError {
	e.Path = fmt.Sprintf(format, args...)
	return e
}

// Error codes.
const (
	codeMalformedJSON        = "malformed_json"
	codeUnknownField         = "unknown_field"
	codeMissingField         = "missing_field"
	codeInvalidMD5           = "invalid_md5"
	codeUnsetMD5             = "unset_md5"
	codeIncompleteIdentity   = "incomplete_identity"
	codeInvalidIdentity      = "invalid_identity"
	codeInvalidMBID          = "invalid_mbid"
	codeTooManyItems         = "too_many_items"
	codeEmptyGroup           = "empty_group"
	codeMissingAPIKey        = "missing_api_key"
	codeInvalidAPIKey        = "invalid_api_key"
	codeNotFound             = "not_found"
	codeMethodNotAllowed     = "method_not_allowed"
	codeBodyTooLarge         = "body_too_large"
	codeUnsupportedMediaType = "unsupported_media_type"
	codeRateLimited          = "rate_limited"
	codeLookupTimeout        = "lookup_timeout"
	codeDatabaseUnavailable  = "database_unavailable"
	codeInternal             = "internal_error"
)

// Body size caps. Each allows every item to take its largest compact form
// several times over, so whitespace and key order never push a request that
// is within the item limit over the byte limit.
const (
	maxLookupItemBytes = 512
	maxTrackBytes      = 1024
	maxEnvelopeBytes   = 4096
	maxLookupBody      = store.MaxLookupItems*maxLookupItemBytes + maxEnvelopeBytes
	maxSubmissionBody  = store.MaxGroupSize*maxTrackBytes + maxEnvelopeBytes
)

var (
	md5Pattern  = regexp.MustCompile(`^[0-9a-f]{32}$`)
	mbidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// parseMD5 accepts the canonical form only: 32 lowercase hex digits, not all
// zero.
func parseMD5(s string) (model.MD5, *apiError) {
	m, err := model.ParseMD5(s)
	if err != nil || !md5Pattern.MatchString(s) {
		return model.MD5{}, errorf(http.StatusBadRequest, codeInvalidMD5, "md5 must be 32 lowercase hex digits")
	}
	if m.IsUnset() {
		return model.MD5{}, errorf(http.StatusBadRequest, codeUnsetMD5, "an all-zero md5 means the encoder did not set it")
	}
	return m, nil
}

// parseMBID accepts the canonical form only: a hyphenated lowercase UUID,
// not the nil UUID.
func parseMBID(s string) (model.MBID, *apiError) {
	id, err := model.ParseMBID(s)
	if err != nil || !mbidPattern.MatchString(s) {
		return model.MBID{}, errorf(http.StatusBadRequest, codeInvalidMBID, "an MBID must be a hyphenated lowercase UUID other than the nil UUID")
	}
	return id, nil
}

func parseOptionalMBID(s *string) (*model.MBID, *apiError) {
	if s == nil {
		return nil, nil
	}
	id, err := parseMBID(*s)
	if err != nil {
		return nil, err
	}
	return &id, nil
}

// parse reads a lookup item, or the identity of a track. The four stream
// fields must all be set, or all unset when allowBare is true; full is the
// zero Identity for a bare MD5.
func (it lookupItem) parse(allowBare bool) (q store.Query, full model.Identity, e *apiError) {
	if it.MD5 == nil {
		return q, full, errorf(http.StatusBadRequest, codeMissingField, "md5 is required").at("/md5")
	}
	m, e := parseMD5(*it.MD5)
	if e != nil {
		return q, full, e.at("/md5")
	}
	fields := []*int64{it.SampleRate, it.BitsPerSample, it.Channels, it.TotalSamples}
	set := 0
	for _, f := range fields {
		if f != nil {
			set++
		}
	}
	switch {
	case set == 0 && allowBare:
		return store.QueryMD5(m), full, nil
	case set < len(fields):
		return q, full, errorf(http.StatusBadRequest, codeIncompleteIdentity,
			"give md5, sample_rate, bits_per_sample, channels and total_samples together")
	}
	rate, bits, ch, total := *it.SampleRate, *it.BitsPerSample, *it.Channels, *it.TotalSamples
	if rate < 0 || rate > model.MaxSampleRate || bits < 0 || bits > 255 || ch < 0 || ch > 255 || total < 0 {
		return q, full, errorf(http.StatusBadRequest, codeInvalidIdentity, "stream parameters out of range")
	}
	full, err := model.NewIdentity(m, uint32(rate), uint8(bits), uint8(ch), uint64(total))
	if err != nil {
		return q, full, errorf(http.StatusBadRequest, codeInvalidIdentity, "%v", err)
	}
	return store.QueryIdentity(full), full, nil
}

func (r lookupRequest) parse() ([]store.Query, *apiError) {
	if r.Items == nil {
		return nil, errorf(http.StatusBadRequest, codeMissingField, "items is required").at("/items")
	}
	if len(r.Items) > store.MaxLookupItems {
		return nil, errorf(http.StatusBadRequest, codeTooManyItems, "a lookup takes at most %d items", store.MaxLookupItems).at("/items")
	}
	queries := make([]store.Query, len(r.Items))
	for i, it := range r.Items {
		q, _, e := it.parse(true)
		if e != nil {
			e.Path = fmt.Sprintf("/items/%d%s", i, e.Path)
			return nil, e
		}
		queries[i] = q
	}
	return queries, nil
}

func (r submissionRequest) parse() ([]store.Observation, *apiError) {
	if r.Tracks == nil {
		return nil, errorf(http.StatusBadRequest, codeMissingField, "tracks is required").at("/tracks")
	}
	switch {
	case len(r.Tracks) == 0:
		return nil, errorf(http.StatusBadRequest, codeEmptyGroup, "a submission needs at least one track").at("/tracks")
	case len(r.Tracks) > store.MaxGroupSize:
		return nil, errorf(http.StatusBadRequest, codeTooManyItems, "a submission takes at most %d tracks", store.MaxGroupSize).at("/tracks")
	}
	group := make([]store.Observation, len(r.Tracks))
	for i, t := range r.Tracks {
		o, e := t.parse()
		if e != nil {
			e.Path = fmt.Sprintf("/tracks/%d%s", i, e.Path)
			return nil, e
		}
		group[i] = o
	}
	return group, nil
}

func (t track) parse() (store.Observation, *apiError) {
	var o store.Observation
	_, audio, e := t.lookupItem.parse(false)
	if e != nil {
		return o, e
	}
	if t.RecordingMBID == nil {
		return o, errorf(http.StatusBadRequest, codeMissingField, "recording_mbid is required").at("/recording_mbid")
	}
	rec, e := parseMBID(*t.RecordingMBID)
	if e != nil {
		return o, e.at("/recording_mbid")
	}
	rel, e := parseOptionalMBID(t.ReleaseMBID)
	if e != nil {
		return o, e.at("/release_mbid")
	}
	trk, e := parseOptionalMBID(t.TrackMBID)
	if e != nil {
		return o, e.at("/track_mbid")
	}
	return store.Observation{Audio: audio, Recording: rec, Release: rel, Track: trk}, nil
}

func newResult(r store.Result) result {
	out := result{Matches: make([]match, len(r.Matches)), MatchesTruncated: r.Truncated}
	for i, m := range r.Matches {
		a := m.Audio
		out.Matches[i] = match{
			identity: identity{
				MD5:           a.MD5().String(),
				SampleRate:    a.SampleRate(),
				BitsPerSample: a.BitsPerSample(),
				Channels:      a.Channels(),
				TotalSamples:  a.TotalSamples(),
			},
			Associations:          make([]association, len(m.Associations)),
			AssociationsTruncated: m.Truncated,
		}
		for j, as := range m.Associations {
			out.Matches[i].Associations[j] = association{
				RecordingMBID: as.Recording.String(),
				ReleaseMBID:   mbidString(as.Release),
				TrackMBID:     mbidString(as.Track),
				Submitters:    as.Submitters,
				FirstSeen:     date(as.FirstSeen),
				LastSeen:      date(as.LastSeen),
			}
		}
	}
	return out
}

func mbidString(id *model.MBID) *string {
	if id == nil {
		return nil
	}
	s := id.String()
	return &s
}

func date(t time.Time) string { return t.UTC().Format(time.DateOnly) }
