package model_test

import (
	"errors"
	"testing"

	"github.com/CodeWithMa/flac-hash/internal/model"
)

func TestParseMD5(t *testing.T) {
	m, err := model.ParseMD5("E5CFCFA70AE3A868FC6CE581556C431F")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := m.String(), "e5cfcfa70ae3a868fc6ce581556c431f"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
	if m.IsUnset() {
		t.Error("IsUnset() = true for a set MD5")
	}
	if m[0] != 0xe5 || m[15] != 0x1f {
		t.Errorf("bytes = %x", m[:])
	}

	zero, err := model.ParseMD5("00000000000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if !zero.IsUnset() {
		t.Error("IsUnset() = false for the all-zero MD5")
	}
}

func TestParseMD5Rejects(t *testing.T) {
	for _, s := range []string{
		"",
		"e5cfcfa70ae3a868fc6ce581556c431",
		"e5cfcfa70ae3a868fc6ce581556c431f0",
		"g5cfcfa70ae3a868fc6ce581556c431f",
		"e5cfcfa7-0ae3-a868-fc6c-e581556c431f",
	} {
		if _, err := model.ParseMD5(s); !errors.Is(err, model.ErrInvalidMD5) {
			t.Errorf("ParseMD5(%q) error = %v, want ErrInvalidMD5", s, err)
		}
	}
}

func TestParseMBID(t *testing.T) {
	id, err := model.ParseMBID("B1A9C0E9-D987-4042-AE91-78D6A3267D69")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := id.String(), "b1a9c0e9-d987-4042-ae91-78d6a3267d69"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
	same, err := model.ParseMBID("b1a9c0e9-d987-4042-ae91-78d6a3267d69")
	if err != nil {
		t.Fatal(err)
	}
	if id != same {
		t.Error("upper- and lowercase forms of one UUID compare unequal")
	}
}

func TestParseMBIDRejects(t *testing.T) {
	for _, s := range []string{
		"",
		"00000000-0000-0000-0000-000000000000",
		"b1a9c0e9d9874042ae9178d6a3267d69",
		"{b1a9c0e9-d987-4042-ae91-78d6a3267d69}",
		"urn:uuid:b1a9c0e9-d987-4042-ae91-78d6a3267d69",
		"b1a9c0e9-d987-4042-ae91-78d6a3267d6",
		"b1a9c0e9-d987-4042-ae91-78d6a3267d699",
		"b1a9c0e9-d987-4042-ae91-78d6a3267d6g",
		"b1a9c0e9+d987-4042-ae91-78d6a3267d69",
		"b1a9c0e9-d987-4042-ae9178-d6a3267d69",
		" b1a9c0e9-d987-4042-ae91-78d6a3267d69",
	} {
		if _, err := model.ParseMBID(s); !errors.Is(err, model.ErrInvalidMBID) {
			t.Errorf("ParseMBID(%q) error = %v, want ErrInvalidMBID", s, err)
		}
	}
}

func TestMBIDBytesRoundTrip(t *testing.T) {
	id, _ := model.ParseMBID("b1a9c0e9-d987-4042-ae91-78d6a3267d69")
	b := id.Bytes()
	if b[0] != 0xb1 || b[15] != 0x69 {
		t.Errorf("Bytes() = %x", b)
	}
	back, err := model.MBIDFromBytes(b)
	if err != nil {
		t.Fatal(err)
	}
	if back != id {
		t.Errorf("MBIDFromBytes(Bytes()) = %v, want %v", back, id)
	}
	if _, err := model.MBIDFromBytes([16]byte{}); !errors.Is(err, model.ErrInvalidMBID) {
		t.Errorf("MBIDFromBytes(nil UUID) error = %v, want ErrInvalidMBID", err)
	}
}

func TestNewIdentity(t *testing.T) {
	md5, err := model.ParseMD5("e5cfcfa70ae3a868fc6ce581556c431f")
	if err != nil {
		t.Fatal(err)
	}
	id, err := model.NewIdentity(md5, 44100, 16, 2, 100000)
	if err != nil {
		t.Fatal(err)
	}
	if id.MD5() != md5 || id.SampleRate() != 44100 || id.BitsPerSample() != 16 ||
		id.Channels() != 2 || id.TotalSamples() != 100000 {
		t.Errorf("accessors returned %v %d %d %d %d", id.MD5(), id.SampleRate(),
			id.BitsPerSample(), id.Channels(), id.TotalSamples())
	}
	again, _ := model.NewIdentity(md5, 44100, 16, 2, 100000)
	if id != again {
		t.Error("identities built from equal values compare unequal")
	}
	other, _ := model.NewIdentity(md5, 48000, 16, 2, 100000)
	if id == other {
		t.Error("identities with different sample rates compare equal")
	}

	for _, edge := range []struct {
		rate    uint32
		bps, ch uint8
		samples uint64
	}{
		{1, 4, 1, 1},
		{model.MaxSampleRate, model.MaxBitsPerSample, model.MaxChannels, model.MaxTotalSamples},
	} {
		if _, err := model.NewIdentity(md5, edge.rate, edge.bps, edge.ch, edge.samples); err != nil {
			t.Errorf("NewIdentity at limit %+v: %v", edge, err)
		}
	}
}

func TestNewIdentityRejects(t *testing.T) {
	md5, _ := model.ParseMD5("e5cfcfa70ae3a868fc6ce581556c431f")
	for _, c := range []struct {
		name    string
		md5     model.MD5
		rate    uint32
		bps, ch uint8
		samples uint64
		want    error
	}{
		{"unset md5", model.MD5{}, 44100, 16, 2, 1, model.ErrMD5Unset},
		{"zero samples", md5, 44100, 16, 2, 0, model.ErrTotalSamplesUnknown},
		{"samples over 36 bits", md5, 44100, 16, 2, 1 << 36, model.ErrOutOfRange},
		{"zero rate", md5, 0, 16, 2, 1, model.ErrOutOfRange},
		{"rate over 20 bits", md5, 1 << 20, 16, 2, 1, model.ErrOutOfRange},
		{"bps 3", md5, 44100, 3, 2, 1, model.ErrOutOfRange},
		{"bps 33", md5, 44100, 33, 2, 1, model.ErrOutOfRange},
		{"zero channels", md5, 44100, 16, 0, 1, model.ErrOutOfRange},
		{"nine channels", md5, 44100, 16, 9, 1, model.ErrOutOfRange},
	} {
		if _, err := model.NewIdentity(c.md5, c.rate, c.bps, c.ch, c.samples); !errors.Is(err, c.want) {
			t.Errorf("%s: error = %v, want %v", c.name, err, c.want)
		}
	}
}
