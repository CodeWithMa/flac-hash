package flacmeta_test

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

// stream describes PCM that a test generates and encodes with the flac binary.
type stream struct {
	rate, bits, channels, frames int
}

// pcm returns seeded noise as interleaved, little-endian, signed samples of
// bits/8 bytes each, which is the byte layout FLAC's MD5 is computed over.
func (s stream) pcm() []byte {
	rng := rand.New(rand.NewPCG(uint64(s.rate), uint64(s.bits*10+s.channels)))
	width := s.bits / 8
	out := make([]byte, s.frames*s.channels*width)
	var b [8]byte
	for i := 0; i < len(out); i += width {
		binary.LittleEndian.PutUint64(b[:], rng.Uint64())
		copy(out[i:i+width], b[:width])
	}
	return out
}

func requireBinary(t testing.TB, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("the %s binary is required by these tests: %v", name, err)
	}
	return path
}

func run(t testing.TB, name string, args ...string) []byte {
	t.Helper()
	out, err := exec.Command(requireBinary(t, name), args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return out
}

// encode writes s as raw PCM and encodes it with flac, passing extra flags
// such as -T tags. It returns the FLAC path and the PCM bytes.
func encode(t testing.TB, s stream, extra ...string) (string, []byte) {
	t.Helper()
	dir := t.TempDir()
	raw := filepath.Join(dir, "in.raw")
	pcm := s.pcm()
	if err := os.WriteFile(raw, pcm, 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out.flac")
	args := []string{
		"--silent", "--force-raw-format", "--endian=little", "--sign=signed",
		"--channels=" + strconv.Itoa(s.channels),
		"--bps=" + strconv.Itoa(s.bits),
		"--sample-rate=" + strconv.Itoa(s.rate),
		"-o", out,
	}
	args = append(args, extra...)
	run(t, "flac", append(args, raw)...)
	return out, pcm
}

var cd = stream{rate: 44100, bits: 16, channels: 2, frames: 30011}

func readBytes(t testing.TB, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeTemp(t testing.TB, b []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file.flac")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Byte offsets in a file whose first bytes are "fLaC" and a STREAMINFO block.
const (
	offStreamInfoLength = 5  // 3-byte block length
	offTotalSamples     = 21 // low nibble, then 4 bytes
	offMD5              = 26
)

// id3v2 returns an ID3v2.4 tag with a body of n zero bytes.
func id3v2(n int, footer bool) []byte {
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

// block frames a metadata block body with its header.
func block(typ byte, last bool, body []byte) []byte {
	if last {
		typ |= 0x80
	}
	n := len(body)
	return append([]byte{typ, byte(n >> 16), byte(n >> 8), byte(n)}, body...)
}

// vorbisComment builds a VORBIS_COMMENT body from raw comment strings.
func vorbisComment(comments ...string) []byte {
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

// streamInfoOf returns the "fLaC" marker and STREAMINFO block of an encoded
// file, with the last-block flag cleared so the caller can append blocks.
func streamInfoOf(t testing.TB, flac []byte) []byte {
	t.Helper()
	head := bytes.Clone(flac[:4+4+34])
	head[4] &^= 0x80
	return head
}
