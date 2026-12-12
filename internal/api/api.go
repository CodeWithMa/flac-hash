// Package api holds the JSON shapes of the flac-hash HTTP API, described in
// api/openapi.yaml. The server decodes requests into them and encodes
// responses from them; the client does the reverse.
package api

import (
	"fmt"

	"github.com/CodeWithMa/flac-hash/internal/model"
)

// MaxItems bounds the items of one lookup and the tracks of one submission.
const MaxItems = 1000

type LookupRequest struct {
	Items []LookupItem `json:"items"`
}

// LookupItem is a bare MD5 when only md5 is set, and a full identity when all
// five fields are set. Numbers are wide so that a value out of range reaches
// the server's validation rather than failing to decode.
type LookupItem struct {
	MD5           *string `json:"md5"`
	SampleRate    *int64  `json:"sample_rate,omitempty"`
	BitsPerSample *int64  `json:"bits_per_sample,omitempty"`
	Channels      *int64  `json:"channels,omitempty"`
	TotalSamples  *int64  `json:"total_samples,omitempty"`
}

// ItemOf returns the full-identity lookup item of id.
func ItemOf(id model.Identity) LookupItem {
	md5 := id.MD5().String()
	n := func(v int64) *int64 { return &v }
	return LookupItem{
		MD5:           &md5,
		SampleRate:    n(int64(id.SampleRate())),
		BitsPerSample: n(int64(id.BitsPerSample())),
		Channels:      n(int64(id.Channels())),
		TotalSamples:  n(int64(id.TotalSamples())),
	}
}

type SubmissionRequest struct {
	Tracks []Track `json:"tracks"`
}

type Track struct {
	LookupItem
	RecordingMBID *string `json:"recording_mbid"`
	ReleaseMBID   *string `json:"release_mbid,omitempty"`
	TrackMBID     *string `json:"track_mbid,omitempty"`
}

// TrackOf returns the submitted form of one file's audio and MBIDs.
func TrackOf(id model.Identity, recording model.MBID, release, track *model.MBID) Track {
	rec := recording.String()
	return Track{LookupItem: ItemOf(id), RecordingMBID: &rec, ReleaseMBID: MBIDString(release), TrackMBID: MBIDString(track)}
}

// MBIDString returns the canonical form of id, or nil for nil.
func MBIDString(id *model.MBID) *string {
	if id == nil {
		return nil
	}
	s := id.String()
	return &s
}

type LookupResponse struct {
	Results []Result `json:"results"`
}

type Result struct {
	Matches          []Match `json:"matches"`
	MatchesTruncated bool    `json:"matches_truncated"`
}

type Identity struct {
	MD5           string `json:"md5"`
	SampleRate    uint32 `json:"sample_rate"`
	BitsPerSample uint8  `json:"bits_per_sample"`
	Channels      uint8  `json:"channels"`
	TotalSamples  uint64 `json:"total_samples"`
}

type Match struct {
	Identity
	Associations          []Association `json:"associations"`
	AssociationsTruncated bool          `json:"associations_truncated"`
}

// Association carries no submitter, only how many distinct submitters
// reported it, and its times as UTC calendar dates.
type Association struct {
	RecordingMBID string  `json:"recording_mbid"`
	ReleaseMBID   *string `json:"release_mbid"`
	TrackMBID     *string `json:"track_mbid"`
	Submitters    int     `json:"submitters"`
	FirstSeen     string  `json:"first_seen"`
	LastSeen      string  `json:"last_seen"`
}

type SubmissionResponse struct {
	Created       bool `json:"created"`
	DroppedClaims int  `json:"dropped_claims"`
}

type ErrorResponse struct {
	Error *Error `json:"error"`
}

// Error is the one error body of the API. Code is stable and meant for
// programs; Message is for people. Path, a JSON Pointer into the request
// body, names the offending value when there is one. Status is the HTTP
// status it came with.
type Error struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Path    string `json:"path,omitempty"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func Errorf(status int, code, format string, args ...any) *Error {
	return &Error{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

// At sets the error's path and returns it.
func (e *Error) At(format string, args ...any) *Error {
	e.Path = fmt.Sprintf(format, args...)
	return e
}

// Error codes.
const (
	CodeMalformedJSON        = "malformed_json"
	CodeUnknownField         = "unknown_field"
	CodeMissingField         = "missing_field"
	CodeInvalidMD5           = "invalid_md5"
	CodeUnsetMD5             = "unset_md5"
	CodeIncompleteIdentity   = "incomplete_identity"
	CodeInvalidIdentity      = "invalid_identity"
	CodeInvalidMBID          = "invalid_mbid"
	CodeTooManyItems         = "too_many_items"
	CodeEmptyGroup           = "empty_group"
	CodeMissingAPIKey        = "missing_api_key"
	CodeInvalidAPIKey        = "invalid_api_key"
	CodeNotFound             = "not_found"
	CodeMethodNotAllowed     = "method_not_allowed"
	CodeBodyTooLarge         = "body_too_large"
	CodeUnsupportedMediaType = "unsupported_media_type"
	CodeRateLimited          = "rate_limited"
	CodeLookupTimeout        = "lookup_timeout"
	CodeDatabaseUnavailable  = "database_unavailable"
	CodeInternal             = "internal_error"
)
