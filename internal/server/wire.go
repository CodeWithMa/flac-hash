package server

import (
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/api"
	"github.com/CodeWithMa/flac-hash/internal/model"
	"github.com/CodeWithMa/flac-hash/internal/store"
)

// Requests arrive in the api package's JSON shapes and are parsed into model
// and store types here. Past this file only those types are used.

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
func parseMD5(s string) (model.MD5, *api.Error) {
	m, err := model.ParseMD5(s)
	if err != nil || !md5Pattern.MatchString(s) {
		return model.MD5{}, api.Errorf(http.StatusBadRequest, api.CodeInvalidMD5, "md5 must be 32 lowercase hex digits")
	}
	if m.IsUnset() {
		return model.MD5{}, api.Errorf(http.StatusBadRequest, api.CodeUnsetMD5, "an all-zero md5 means the encoder did not set it")
	}
	return m, nil
}

// parseMBID accepts the canonical form only: a hyphenated lowercase UUID,
// not the nil UUID.
func parseMBID(s string) (model.MBID, *api.Error) {
	id, err := model.ParseMBID(s)
	if err != nil || !mbidPattern.MatchString(s) {
		return model.MBID{}, api.Errorf(http.StatusBadRequest, api.CodeInvalidMBID, "an MBID must be a hyphenated lowercase UUID other than the nil UUID")
	}
	return id, nil
}

func parseOptionalMBID(s *string) (*model.MBID, *api.Error) {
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
func parseItem(it api.LookupItem, allowBare bool) (q store.Query, full model.Identity, e *api.Error) {
	if it.MD5 == nil {
		return q, full, api.Errorf(http.StatusBadRequest, api.CodeMissingField, "md5 is required").At("/md5")
	}
	m, e := parseMD5(*it.MD5)
	if e != nil {
		return q, full, e.At("/md5")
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
		return q, full, api.Errorf(http.StatusBadRequest, api.CodeIncompleteIdentity,
			"give md5, sample_rate, bits_per_sample, channels and total_samples together")
	}
	rate, bits, ch, total := *it.SampleRate, *it.BitsPerSample, *it.Channels, *it.TotalSamples
	if rate < 0 || rate > model.MaxSampleRate || bits < 0 || bits > 255 || ch < 0 || ch > 255 || total < 0 {
		return q, full, api.Errorf(http.StatusBadRequest, api.CodeInvalidIdentity, "stream parameters out of range")
	}
	full, err := model.NewIdentity(m, uint32(rate), uint8(bits), uint8(ch), uint64(total))
	if err != nil {
		return q, full, api.Errorf(http.StatusBadRequest, api.CodeInvalidIdentity, "%v", err)
	}
	return store.QueryIdentity(full), full, nil
}

func parseLookup(r api.LookupRequest) ([]store.Query, *api.Error) {
	if r.Items == nil {
		return nil, api.Errorf(http.StatusBadRequest, api.CodeMissingField, "items is required").At("/items")
	}
	if len(r.Items) > store.MaxLookupItems {
		return nil, api.Errorf(http.StatusBadRequest, api.CodeTooManyItems, "a lookup takes at most %d items", store.MaxLookupItems).At("/items")
	}
	queries := make([]store.Query, len(r.Items))
	for i, it := range r.Items {
		q, _, e := parseItem(it, true)
		if e != nil {
			e.Path = fmt.Sprintf("/items/%d%s", i, e.Path)
			return nil, e
		}
		queries[i] = q
	}
	return queries, nil
}

func parseSubmission(r api.SubmissionRequest) ([]store.Observation, *api.Error) {
	if r.Tracks == nil {
		return nil, api.Errorf(http.StatusBadRequest, api.CodeMissingField, "tracks is required").At("/tracks")
	}
	switch {
	case len(r.Tracks) == 0:
		return nil, api.Errorf(http.StatusBadRequest, api.CodeEmptyGroup, "a submission needs at least one track").At("/tracks")
	case len(r.Tracks) > store.MaxGroupSize:
		return nil, api.Errorf(http.StatusBadRequest, api.CodeTooManyItems, "a submission takes at most %d tracks", store.MaxGroupSize).At("/tracks")
	}
	group := make([]store.Observation, len(r.Tracks))
	for i, t := range r.Tracks {
		o, e := parseTrack(t)
		if e != nil {
			e.Path = fmt.Sprintf("/tracks/%d%s", i, e.Path)
			return nil, e
		}
		group[i] = o
	}
	return group, nil
}

func parseTrack(t api.Track) (store.Observation, *api.Error) {
	var o store.Observation
	_, audio, e := parseItem(t.LookupItem, false)
	if e != nil {
		return o, e
	}
	if t.RecordingMBID == nil {
		return o, api.Errorf(http.StatusBadRequest, api.CodeMissingField, "recording_mbid is required").At("/recording_mbid")
	}
	rec, e := parseMBID(*t.RecordingMBID)
	if e != nil {
		return o, e.At("/recording_mbid")
	}
	rel, e := parseOptionalMBID(t.ReleaseMBID)
	if e != nil {
		return o, e.At("/release_mbid")
	}
	trk, e := parseOptionalMBID(t.TrackMBID)
	if e != nil {
		return o, e.At("/track_mbid")
	}
	return store.Observation{Audio: audio, Recording: rec, Release: rel, Track: trk}, nil
}

func newResult(r store.Result) api.Result {
	out := api.Result{Matches: make([]api.Match, len(r.Matches)), MatchesTruncated: r.Truncated}
	for i, m := range r.Matches {
		a := m.Audio
		out.Matches[i] = api.Match{
			Identity: api.Identity{
				MD5:           a.MD5().String(),
				SampleRate:    a.SampleRate(),
				BitsPerSample: a.BitsPerSample(),
				Channels:      a.Channels(),
				TotalSamples:  a.TotalSamples(),
			},
			Associations:          make([]api.Association, len(m.Associations)),
			AssociationsTruncated: m.Truncated,
		}
		for j, as := range m.Associations {
			out.Matches[i].Associations[j] = api.Association{
				RecordingMBID: as.Recording.String(),
				ReleaseMBID:   api.MBIDString(as.Release),
				TrackMBID:     api.MBIDString(as.Track),
				Submitters:    as.Submitters,
				FirstSeen:     date(as.FirstSeen),
				LastSeen:      date(as.LastSeen),
			}
		}
	}
	return out
}

func date(t time.Time) string { return t.UTC().Format(time.DateOnly) }
