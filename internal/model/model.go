package model

import (
	"encoding/hex"
	"errors"
	"fmt"
)

var (
	ErrInvalidMD5          = errors.New("invalid MD5")
	ErrInvalidMBID         = errors.New("invalid MBID")
	ErrMD5Unset            = errors.New("MD5 is unset")
	ErrTotalSamplesUnknown = errors.New("total samples unknown")
	ErrOutOfRange          = errors.New("stream parameter out of range")
)

type MD5 [16]byte

func ParseMD5(s string) (MD5, error) {
	var m MD5
	if len(s) != 2*len(m) {
		return MD5{}, fmt.Errorf("%w: %q is not 32 hex digits", ErrInvalidMD5, s)
	}
	if _, err := hex.Decode(m[:], []byte(s)); err != nil {
		return MD5{}, fmt.Errorf("%w: %q is not 32 hex digits", ErrInvalidMD5, s)
	}
	return m, nil
}

func (m MD5) String() string { return hex.EncodeToString(m[:]) }

func (m MD5) IsUnset() bool { return m == MD5{} }

type MBID struct{ uuid [16]byte }

func ParseMBID(s string) (MBID, error) {
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return MBID{}, fmt.Errorf("%w: %q is not a UUID", ErrInvalidMBID, s)
	}
	digits := make([]byte, 0, 32)
	for i := 0; i < len(s); i++ {
		switch i {
		case 8, 13, 18, 23:
			continue
		}
		digits = append(digits, s[i])
	}
	var id MBID
	if _, err := hex.Decode(id.uuid[:], digits); err != nil {
		return MBID{}, fmt.Errorf("%w: %q is not a UUID", ErrInvalidMBID, s)
	}
	if id.uuid == [16]byte{} {
		return MBID{}, fmt.Errorf("%w: nil UUID", ErrInvalidMBID)
	}
	return id, nil
}

func MBIDFromBytes(b [16]byte) (MBID, error) {
	if b == [16]byte{} {
		return MBID{}, fmt.Errorf("%w: nil UUID", ErrInvalidMBID)
	}
	return MBID{b}, nil
}

func (id MBID) Bytes() [16]byte { return id.uuid }

func (id MBID) String() string {
	h := hex.EncodeToString(id.uuid[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// FLAC format limits for the fields of an Identity.
const (
	MaxSampleRate    = 1<<20 - 1
	MinChannels      = 1
	MaxChannels      = 8
	MinBitsPerSample = 4
	MaxBitsPerSample = 32
	MaxTotalSamples  = 1<<36 - 1
)

type Identity struct {
	md5           MD5
	sampleRate    uint32
	bitsPerSample uint8
	channels      uint8
	totalSamples  uint64
}

func NewIdentity(md5 MD5, sampleRate uint32, bitsPerSample, channels uint8, totalSamples uint64) (Identity, error) {
	switch {
	case md5.IsUnset():
		return Identity{}, ErrMD5Unset
	case totalSamples == 0:
		return Identity{}, ErrTotalSamplesUnknown
	case totalSamples > MaxTotalSamples:
		return Identity{}, fmt.Errorf("%w: total samples %d", ErrOutOfRange, totalSamples)
	case sampleRate == 0 || sampleRate > MaxSampleRate:
		return Identity{}, fmt.Errorf("%w: sample rate %d", ErrOutOfRange, sampleRate)
	case bitsPerSample < MinBitsPerSample || bitsPerSample > MaxBitsPerSample:
		return Identity{}, fmt.Errorf("%w: bits per sample %d", ErrOutOfRange, bitsPerSample)
	case channels < MinChannels || channels > MaxChannels:
		return Identity{}, fmt.Errorf("%w: channels %d", ErrOutOfRange, channels)
	}
	return Identity{md5, sampleRate, bitsPerSample, channels, totalSamples}, nil
}

func (id Identity) MD5() MD5             { return id.md5 }
func (id Identity) SampleRate() uint32   { return id.sampleRate }
func (id Identity) BitsPerSample() uint8 { return id.bitsPerSample }
func (id Identity) Channels() uint8      { return id.channels }
func (id Identity) TotalSamples() uint64 { return id.totalSamples }
