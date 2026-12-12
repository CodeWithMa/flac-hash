// Package flacmeta reads the identity and MusicBrainz IDs of a FLAC file from
// its metadata blocks. It never reads the audio frames.
package flacmeta

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/CodeWithMa/flac-hash/internal/model"
)

var (
	// ErrNotFLAC means the input does not start with the fLaC marker, after
	// an optional ID3v2 tag.
	ErrNotFLAC = errors.New("not a FLAC file")
	// ErrCorrupt means the metadata is truncated or breaks the format.
	ErrCorrupt = errors.New("truncated or corrupt FLAC metadata")
	// ErrConflictingTags means one MBID tag appears more than once with
	// different valid values.
	ErrConflictingTags = errors.New("conflicting values")
)

// Info is what one FLAC file says about itself. Tag keys match case-blind,
// and every VORBIS_COMMENT block counts. A key that appears more than once
// yields the MBID its well-formed values agree on. An MBID is nil when its
// tag is absent, when every value is malformed, or when well-formed values
// disagree. Each malformed value and each disagreement adds a warning.
type Info struct {
	Identity  model.Identity
	Recording *model.MBID // MUSICBRAINZ_TRACKID
	Release   *model.MBID // MUSICBRAINZ_ALBUMID
	Track     *model.MBID // MUSICBRAINZ_RELEASETRACKID
	Warnings  []TagWarning
}

// TagWarning reports an MBID tag that was ignored. Err is
// model.ErrInvalidMBID or ErrConflictingTags.
type TagWarning struct {
	Key   string // upper case, as in mbidKeys
	Value string // at most maxCommentPrefix bytes of the raw value
	Err   error
}

func (w TagWarning) String() string {
	return fmt.Sprintf("ignoring %s=%q: %v", w.Key, w.Value, w.Err)
}

// ReadFile opens path and reads it with Read.
func ReadFile(path string) (Info, error) {
	f, err := os.Open(path)
	if err != nil {
		return Info{}, err
	}
	defer func() { _ = f.Close() }() // read-only, nothing to flush
	info, err := Read(f)
	if err != nil {
		return Info{}, fmt.Errorf("%s: %w", path, err)
	}
	return info, nil
}

// Read parses the metadata blocks at the start of r. Errors match ErrNotFLAC,
// ErrCorrupt, model.ErrMD5Unset or model.ErrTotalSamplesUnknown with
// errors.Is, or are read errors from r.
func Read(r io.Reader) (Info, error) {
	br := bufio.NewReader(r)
	if err := skipID3v2(br); err != nil {
		return Info{}, err
	}
	var marker [4]byte
	if _, err := io.ReadFull(br, marker[:]); err != nil {
		return Info{}, notFLAC(err)
	}
	if string(marker[:]) != "fLaC" {
		return Info{}, ErrNotFLAC
	}

	var info Info
	tags := map[string][]string{}
	for i, last := 0, false; !last; i++ {
		var h [4]byte
		if _, err := io.ReadFull(br, h[:]); err != nil {
			return Info{}, corrupt("block header", err)
		}
		last = h[0]&0x80 != 0
		typ := h[0] & 0x7f
		length := int64(h[1])<<16 | int64(h[2])<<8 | int64(h[3])
		body := &io.LimitedReader{R: br, N: length}

		switch {
		case (i == 0) != (typ == blockStreamInfo):
			return Info{}, fmt.Errorf("%w: block %d has type %d, STREAMINFO must be the first block and only the first", ErrCorrupt, i, typ)
		case typ == blockInvalid:
			return Info{}, fmt.Errorf("%w: block %d has the invalid type 127", ErrCorrupt, i)
		case typ == blockStreamInfo:
			id, err := readStreamInfo(body)
			if err != nil {
				return Info{}, err
			}
			info.Identity = id
		case typ == blockVorbisComment:
			if err := readVorbisComment(body, tags); err != nil {
				return Info{}, err
			}
		}
		if _, err := io.Copy(io.Discard, body); err != nil {
			return Info{}, err
		}
		if body.N != 0 {
			return Info{}, fmt.Errorf("%w: block %d of type %d truncated", ErrCorrupt, i, typ)
		}
	}

	info.Recording = pickMBID("MUSICBRAINZ_TRACKID", tags, &info.Warnings)
	info.Release = pickMBID("MUSICBRAINZ_ALBUMID", tags, &info.Warnings)
	info.Track = pickMBID("MUSICBRAINZ_RELEASETRACKID", tags, &info.Warnings)
	return info, nil
}

const (
	blockStreamInfo    = 0
	blockVorbisComment = 4
	blockInvalid       = 127

	streamInfoLength = 34
	// The longest comment an MBID tag can be is 27 bytes of key, "=" and
	// 36 bytes of UUID. Longer comments are read only this far.
	maxCommentPrefix = 256
)

// mbidKeys are the Vorbis comment keys whose values are collected.
var mbidKeys = []string{"MUSICBRAINZ_TRACKID", "MUSICBRAINZ_ALBUMID", "MUSICBRAINZ_RELEASETRACKID"}

func readStreamInfo(r *io.LimitedReader) (model.Identity, error) {
	if r.N != streamInfoLength {
		return model.Identity{}, fmt.Errorf("%w: STREAMINFO length %d, want %d", ErrCorrupt, r.N, streamInfoLength)
	}
	var b [streamInfoLength]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return model.Identity{}, corrupt("STREAMINFO", err)
	}
	// Bytes 10..17 hold sample rate (20 bits), channels-1 (3), bits per
	// sample-1 (5) and total samples (36).
	packed := binary.BigEndian.Uint64(b[10:18])
	sampleRate := uint32(packed >> 44)
	channels := uint8(packed>>41&0x7) + 1
	bitsPerSample := uint8(packed>>36&0x1f) + 1
	totalSamples := packed & (1<<36 - 1)
	var md5 model.MD5
	copy(md5[:], b[18:34])

	id, err := model.NewIdentity(md5, sampleRate, bitsPerSample, channels, totalSamples)
	if errors.Is(err, model.ErrOutOfRange) {
		return model.Identity{}, fmt.Errorf("%w: STREAMINFO: %w", ErrCorrupt, err)
	}
	return id, err
}

// readVorbisComment appends the values of mbidKeys found in the block to
// tags. r stops at the end of the block, so a length that overruns it reads
// to EOF. A comment is read no more than maxCommentPrefix bytes far, so
// nothing is allocated from an untrusted length.
func readVorbisComment(r *io.LimitedReader, tags map[string][]string) error {
	vendor, err := readUint32LE(r)
	if err != nil {
		return err
	}
	if _, err := io.CopyN(io.Discard, r, vendor); err != nil {
		return corrupt("VORBIS_COMMENT vendor string", err)
	}
	count, err := readUint32LE(r)
	if err != nil {
		return err
	}
	var buf [maxCommentPrefix]byte
	for range count {
		n, err := readUint32LE(r)
		if err != nil {
			return err
		}
		prefix := buf[:min(n, maxCommentPrefix)]
		if _, err := io.ReadFull(r, prefix); err != nil {
			return corrupt("VORBIS_COMMENT", err)
		}
		if _, err := io.CopyN(io.Discard, r, n-int64(len(prefix))); err != nil {
			return corrupt("VORBIS_COMMENT", err)
		}
		key, value, ok := bytes.Cut(prefix, []byte("="))
		if !ok {
			continue
		}
		for _, k := range mbidKeys {
			if strings.EqualFold(string(key), k) {
				tags[k] = append(tags[k], string(value))
			}
		}
	}
	return nil
}

func readUint32LE(r io.Reader) (int64, error) {
	var b [4]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return 0, corrupt("VORBIS_COMMENT", err)
	}
	return int64(binary.LittleEndian.Uint32(b[:])), nil
}

// pickMBID returns the MBID that every well-formed value of key agrees on.
// Malformed values and disagreement are reported in warnings.
func pickMBID(key string, tags map[string][]string, warnings *[]TagWarning) *model.MBID {
	var picked *model.MBID
	conflict := false
	for _, v := range tags[key] {
		id, err := model.ParseMBID(v)
		if err != nil {
			*warnings = append(*warnings, TagWarning{Key: key, Value: v, Err: err})
			continue
		}
		if picked != nil && *picked != id {
			conflict = true
		}
		picked = &id
	}
	if conflict {
		*warnings = append(*warnings, TagWarning{Key: key, Value: strings.Join(tags[key], ", "), Err: ErrConflictingTags})
		return nil
	}
	return picked
}

// skipID3v2 discards an ID3v2 tag at the start of br, if there is one.
func skipID3v2(br *bufio.Reader) error {
	h, err := br.Peek(10)
	if err != nil || string(h[:3]) != "ID3" {
		return nil
	}
	size := int(h[6]&0x7f)<<21 | int(h[7]&0x7f)<<14 | int(h[8]&0x7f)<<7 | int(h[9]&0x7f)
	if h[5]&0x10 != 0 {
		size += 10 // footer
	}
	if _, err := br.Discard(10 + size); err != nil {
		return notFLAC(err)
	}
	return nil
}

func notFLAC(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return ErrNotFLAC
	}
	return err
}

func corrupt(where string, err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%w: %s truncated", ErrCorrupt, where)
	}
	return err
}
