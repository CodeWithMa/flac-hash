// Package flactest generates FLAC files for tests with the flac binary, and
// builds raw metadata blocks for tests that need malformed files.
package flactest

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
)

// Stream describes PCM that a test generates and encodes with the flac
// binary. Streams that differ only in Seed carry different audio.
type Stream struct {
	Rate, Bits, Channels, Frames int
	Seed                         uint64
}

// CD is 30011 frames of 44.1 kHz, 16-bit stereo.
var CD = Stream{Rate: 44100, Bits: 16, Channels: 2, Frames: 30011}

// PCM returns seeded noise as interleaved, little-endian, signed samples of
// Bits/8 bytes each, which is the byte layout FLAC's MD5 is computed over.
func (s Stream) PCM() []byte {
	rng := rand.New(rand.NewPCG(uint64(s.Rate), uint64(s.Bits*10+s.Channels)+s.Seed<<32))
	width := s.Bits / 8
	out := make([]byte, s.Frames*s.Channels*width)
	var b [8]byte
	for i := 0; i < len(out); i += width {
		binary.LittleEndian.PutUint64(b[:], rng.Uint64())
		copy(out[i:i+width], b[:width])
	}
	return out
}

// RequireBinary returns the path of the named binary, or fails the test.
func RequireBinary(t testing.TB, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("the %s binary is required by these tests: %v", name, err)
	}
	return path
}

// Run runs the named binary and returns its combined output, or fails the
// test.
func Run(t testing.TB, name string, args ...string) []byte {
	t.Helper()
	out, err := exec.Command(RequireBinary(t, name), args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return out
}

// Encode encodes s into a new temporary file, passing extra flags such as
// -T tags to flac. It returns the FLAC path and the PCM bytes.
func Encode(t testing.TB, s Stream, extra ...string) (string, []byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "out.flac")
	return path, EncodeTo(t, path, s, extra...)
}

// EncodeTo encodes s into the FLAC file at path, passing extra flags to
// flac, and returns the PCM bytes.
func EncodeTo(t testing.TB, path string, s Stream, extra ...string) []byte {
	t.Helper()
	raw := filepath.Join(t.TempDir(), "in.raw")
	pcm := s.PCM()
	if err := os.WriteFile(raw, pcm, 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{
		"--silent", "--force-raw-format", "--endian=little", "--sign=signed",
		"--channels=" + strconv.Itoa(s.Channels),
		"--bps=" + strconv.Itoa(s.Bits),
		"--sample-rate=" + strconv.Itoa(s.Rate),
		"-o", path,
	}
	args = append(args, extra...)
	Run(t, "flac", append(args, raw)...)
	return pcm
}

func ReadBytes(t testing.TB, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// WriteTemp writes b to a new temporary file named file.flac.
func WriteTemp(t testing.TB, b []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file.flac")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Byte offsets in a file whose first bytes are "fLaC" and a STREAMINFO block.
const (
	OffStreamInfoLength = 5  // 3-byte block length
	OffTotalSamples     = 21 // low nibble, then 4 bytes
	OffMD5              = 26
)

// ID3v2 returns an ID3v2.4 tag with a body of n zero bytes.
func ID3v2(n int, footer bool) []byte {
	flags := byte(0)
	if footer {
		flags = 0x10
	}
	tag := []byte{'I', 'D', '3', 4, 0, flags,
		byte(n >> 21 & 0x7f), byte(n >> 14 & 0x7f), byte(n >> 7 & 0x7f), byte(n & 0x7f)}
	tag = append(tag, make([]byte, n)...)
	if footer {
		tag = append(tag, '3', 'D', 'I', 4, 0, flags, tag[6], tag[7], tag[8], tag[9])
	}
	return tag
}

// Block frames a metadata block body with its header.
func Block(typ byte, last bool, body []byte) []byte {
	if last {
		typ |= 0x80
	}
	n := len(body)
	return append([]byte{typ, byte(n >> 16), byte(n >> 8), byte(n)}, body...)
}

// VorbisComment builds a VORBIS_COMMENT body from raw comment strings.
func VorbisComment(comments ...string) []byte {
	var b bytes.Buffer
	le := func(n int) { _ = binary.Write(&b, binary.LittleEndian, uint32(n)) }
	le(len("test vendor"))
	b.WriteString("test vendor")
	le(len(comments))
	for _, c := range comments {
		le(len(c))
		b.WriteString(c)
	}
	return b.Bytes()
}

// StreamInfoOf returns the "fLaC" marker and STREAMINFO block of an encoded
// file, with the last-block flag cleared so the caller can append blocks.
func StreamInfoOf(t testing.TB, flac []byte) []byte {
	t.Helper()
	head := bytes.Clone(flac[:4+4+34])
	head[4] &^= 0x80
	return head
}
