package flacmeta_test

import (
	"bytes"
	"crypto/md5"
	"errors"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/CodeWithMa/flac-hash/internal/flacmeta"
	"github.com/CodeWithMa/flac-hash/internal/flactest"
	"github.com/CodeWithMa/flac-hash/internal/model"
)

func TestReadIdentity(t *testing.T) {
	for _, s := range []flactest.Stream{
		flactest.CD,
		{Rate: 96000, Bits: 24, Channels: 2, Frames: 20011},
		{Rate: 48000, Bits: 16, Channels: 1, Frames: 25000},
		{Rate: 48000, Bits: 24, Channels: 6, Frames: 9001},
		{Rate: 22050, Bits: 8, Channels: 8, Frames: 5000},
	} {
		name := strconv.Itoa(s.Rate) + "Hz/" + strconv.Itoa(s.Bits) + "bit/" + strconv.Itoa(s.Channels) + "ch"
		t.Run(name, func(t *testing.T) {
			path, pcm := flactest.Encode(t, s)
			info, err := flacmeta.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			id := info.Identity
			if want := model.MD5(md5.Sum(pcm)); id.MD5() != want {
				t.Errorf("MD5 = %s, want %s", id.MD5(), want)
			}
			if int(id.SampleRate()) != s.Rate || int(id.BitsPerSample()) != s.Bits ||
				int(id.Channels()) != s.Channels || int(id.TotalSamples()) != s.Frames {
				t.Errorf("got %d Hz %d bit %d ch %d samples, want %d Hz %d bit %d ch %d samples",
					id.SampleRate(), id.BitsPerSample(), id.Channels(), id.TotalSamples(),
					s.Rate, s.Bits, s.Channels, s.Frames)
			}
		})
	}
}

func TestReadMatchesMetaflac(t *testing.T) {
	path, _ := flactest.Encode(t, flactest.CD)
	info, err := flacmeta.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := strings.Fields(string(flactest.Run(t, "metaflac",
		"--show-md5sum", "--show-sample-rate", "--show-bps", "--show-channels", "--show-total-samples", path)))
	id := info.Identity
	got := []string{id.MD5().String(), strconv.Itoa(int(id.SampleRate())), strconv.Itoa(int(id.BitsPerSample())),
		strconv.Itoa(int(id.Channels())), strconv.Itoa(int(id.TotalSamples()))}
	if strings.Join(got, " ") != strings.Join(out, " ") {
		t.Errorf("flacmeta says %v, metaflac says %v", got, out)
	}
}

func TestReadIncompleteIdentity(t *testing.T) {
	path, _ := flactest.Encode(t, flactest.CD, "--no-md5-sum")
	if _, err := flacmeta.ReadFile(path); !errors.Is(err, model.ErrMD5Unset) {
		t.Errorf("--no-md5-sum file: error = %v, want model.ErrMD5Unset", err)
	}

	path, _ = flactest.Encode(t, flactest.CD)
	b := flactest.ReadBytes(t, path)
	b[flactest.OffTotalSamples] &^= 0x0f
	copy(b[flactest.OffTotalSamples+1:], []byte{0, 0, 0, 0})
	if _, err := flacmeta.ReadFile(flactest.WriteTemp(t, b)); !errors.Is(err, model.ErrTotalSamplesUnknown) {
		t.Errorf("total samples 0: error = %v, want model.ErrTotalSamplesUnknown", err)
	}
}

func TestReadRejects(t *testing.T) {
	path, _ := flactest.Encode(t, flactest.CD)
	good := flactest.ReadBytes(t, path)
	head := flactest.StreamInfoOf(t, good)

	patched := func(at int, b ...byte) []byte {
		c := bytes.Clone(good)
		copy(c[at:], b)
		return c
	}
	cat := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

	for _, c := range []struct {
		name string
		data []byte
		want error
	}{
		{"empty", nil, flacmeta.ErrNotFLAC},
		{"text", []byte("hello, world\n"), flacmeta.ErrNotFLAC},
		{"wav header", []byte("RIFF\x24\x00\x00\x00WAVEfmt "), flacmeta.ErrNotFLAC},
		{"three bytes of marker", []byte("fLa"), flacmeta.ErrNotFLAC},
		{"ID3v2 then not FLAC", cat(flactest.ID3v2(20, false), []byte("RIFF....")), flacmeta.ErrNotFLAC},
		{"ID3v2 cut short", flactest.ID3v2(100, false)[:50], flacmeta.ErrNotFLAC},
		{"marker only", []byte("fLaC"), flacmeta.ErrCorrupt},
		{"cut inside STREAMINFO header", good[:6], flacmeta.ErrCorrupt},
		{"cut inside STREAMINFO", good[:4+4+10], flacmeta.ErrCorrupt},
		{"cut after STREAMINFO", head, flacmeta.ErrCorrupt},
		{"cut inside a later block", cat(head, flactest.Block(1, true, make([]byte, 1000))[:500]), flacmeta.ErrCorrupt},
		{"first block is VORBIS_COMMENT", patched(4, 4), flacmeta.ErrCorrupt},
		{"second STREAMINFO", cat(head, good[4:]), flacmeta.ErrCorrupt},
		{"block type 127", cat(head, flactest.Block(127, true, nil)), flacmeta.ErrCorrupt},
		{"STREAMINFO length 16 MiB", patched(flactest.OffStreamInfoLength, 0xff, 0xff, 0xff), flacmeta.ErrCorrupt},
		{"STREAMINFO length 33", patched(flactest.OffStreamInfoLength, 0, 0, 33), flacmeta.ErrCorrupt},
		{"block length 16 MiB past end of file", cat(head, []byte{0x84, 0xff, 0xff, 0xff}, flactest.VorbisComment()), flacmeta.ErrCorrupt},
		{"vendor length 4 GiB", cat(head, flactest.Block(4, true, []byte{0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0})), flacmeta.ErrCorrupt},
		{"comment length 4 GiB", cat(head, flactest.Block(4, true, append(flactest.VorbisComment()[:15], 1, 0, 0, 0, 0xff, 0xff, 0xff, 0xff))), flacmeta.ErrCorrupt},
		{"comment count 4 GiB", cat(head, flactest.Block(4, true, append(flactest.VorbisComment()[:15], 0xff, 0xff, 0xff, 0xff))), flacmeta.ErrCorrupt},
		{"comment overruns its block", cat(head, flactest.Block(4, false, flactest.VorbisComment("A=b")[:20]), flactest.Block(1, true, make([]byte, 64))), flacmeta.ErrCorrupt},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := totalAlloc()
			_, err := flacmeta.Read(bytes.NewReader(c.data))
			if !errors.Is(err, c.want) {
				t.Errorf("error = %v, want %v", err, c.want)
			}
			if n := totalAlloc() - before; n > 1<<20 {
				t.Errorf("allocated %d bytes", n)
			}
		})
	}
}

func TestReadID3v2Prefix(t *testing.T) {
	path, pcm := flactest.Encode(t, flactest.CD)
	good := flactest.ReadBytes(t, path)
	for _, footer := range []bool{false, true} {
		info, err := flacmeta.Read(bytes.NewReader(append(flactest.ID3v2(4000, footer), good...)))
		if err != nil {
			t.Fatalf("footer=%v: %v", footer, err)
		}
		if want := model.MD5(md5.Sum(pcm)); info.Identity.MD5() != want {
			t.Errorf("footer=%v: MD5 = %s, want %s", footer, info.Identity.MD5(), want)
		}
	}
}

func TestReadLargeBlocksStreams(t *testing.T) {
	const recording = "b1a9c0e9-d987-4042-ae91-78d6a3267d69"
	path, pcm := flactest.Encode(t, flactest.CD, "--padding=12000000", "-T", "MUSICBRAINZ_TRACKID="+recording)
	picture := flactest.WriteTemp(t, bytes.Repeat([]byte{0xa5}, 4<<20))
	flactest.Run(t, "metaflac", "--import-picture-from=3|image/jpeg||1x1x24|"+picture, path)

	before := totalAlloc()
	info, err := flacmeta.ReadFile(path)
	allocated := totalAlloc() - before
	if err != nil {
		t.Fatal(err)
	}
	if want := model.MD5(md5.Sum(pcm)); info.Identity.MD5() != want {
		t.Errorf("MD5 = %s, want %s", info.Identity.MD5(), want)
	}
	if info.Recording == nil || info.Recording.String() != recording {
		t.Errorf("Recording = %v, want %s", info.Recording, recording)
	}
	if allocated > 1<<20 {
		t.Errorf("reading a file with 16 MB of metadata allocated %d bytes", allocated)
	}

	b := flactest.ReadBytes(t, path)
	if _, err := flacmeta.Read(bytes.NewReader(b[:len(b)/2])); !errors.Is(err, flacmeta.ErrCorrupt) {
		t.Errorf("cut inside the metadata: error = %v, want ErrCorrupt", err)
	}
}

func TestReadBlocksAfterLargeOnes(t *testing.T) {
	path, _ := flactest.Encode(t, flactest.CD)
	head := flactest.StreamInfoOf(t, flactest.ReadBytes(t, path))
	const release = "0d3c3c1c-5c4b-4d0a-9a39-3bb1b1d16b0b"
	file := bytes.Join([][]byte{
		head,
		flactest.Block(1, false, make([]byte, 1<<24-1)), // largest PADDING
		flactest.Block(6, false, make([]byte, 1<<24-1)), // PICTURE
		flactest.Block(4, true, flactest.VorbisComment("musicbrainz_albumid="+release)),
	}, nil)
	before := totalAlloc()
	info, err := flacmeta.Read(bytes.NewReader(file))
	allocated := totalAlloc() - before
	if err != nil {
		t.Fatal(err)
	}
	if info.Release == nil || info.Release.String() != release {
		t.Errorf("Release = %v, want %s", info.Release, release)
	}
	if allocated > 1<<20 {
		t.Errorf("allocated %d bytes", allocated)
	}
}

const (
	mbidA = "b1a9c0e9-d987-4042-ae91-78d6a3267d69"
	mbidB = "0d3c3c1c-5c4b-4d0a-9a39-3bb1b1d16b0b"
	mbidC = "6a3d7f4e-2b1c-4e8f-9d0a-1b2c3d4e5f60"
)

func TestReadTags(t *testing.T) {
	type want struct {
		recording, release, track string // "" means nil
		warnings                  map[string]error
	}
	for _, c := range []struct {
		name string
		tags []string
		want want
	}{
		{"none", nil, want{}},
		{"picard keys", []string{
			"MUSICBRAINZ_TRACKID=" + mbidA, "MUSICBRAINZ_ALBUMID=" + mbidB, "MUSICBRAINZ_RELEASETRACKID=" + mbidC,
		}, want{recording: mbidA, release: mbidB, track: mbidC}},
		{"mixed-case keys and upper-case values", []string{
			"musicbrainz_TrackId=" + strings.ToUpper(mbidA), "MusicBrainz_AlbumID=" + mbidB,
		}, want{recording: mbidA, release: mbidB}},
		{"other tags ignored", []string{
			"ARTIST=Someone", "TITLE=" + mbidC, "MUSICBRAINZ_ARTISTID=" + mbidC, "MUSICBRAINZ_TRACKID_X=" + mbidC,
			"LYRICS=" + strings.Repeat("la ", 2000), "MUSICBRAINZ_TRACKID=" + mbidA,
		}, want{recording: mbidA}},
		{"malformed value", []string{
			"MUSICBRAINZ_TRACKID=not-a-uuid", "MUSICBRAINZ_ALBUMID=" + mbidB,
		}, want{release: mbidB, warnings: map[string]error{"MUSICBRAINZ_TRACKID": model.ErrInvalidMBID}}},
		{"nil UUID", []string{
			"MUSICBRAINZ_RELEASETRACKID=00000000-0000-0000-0000-000000000000",
		}, want{warnings: map[string]error{"MUSICBRAINZ_RELEASETRACKID": model.ErrInvalidMBID}}},
		{"overlong value", []string{
			"MUSICBRAINZ_TRACKID=" + mbidA + strings.Repeat(" ", 500),
		}, want{warnings: map[string]error{"MUSICBRAINZ_TRACKID": model.ErrInvalidMBID}}},
		{"duplicates that agree", []string{
			"MUSICBRAINZ_TRACKID=" + mbidA, "musicbrainz_trackid=" + strings.ToUpper(mbidA),
		}, want{recording: mbidA}},
		{"duplicates that conflict", []string{
			"MUSICBRAINZ_TRACKID=" + mbidA, "MUSICBRAINZ_TRACKID=" + mbidC, "MUSICBRAINZ_ALBUMID=" + mbidB,
		}, want{release: mbidB, warnings: map[string]error{"MUSICBRAINZ_TRACKID": flacmeta.ErrConflictingTags}}},
		{"duplicate with one malformed", []string{
			"MUSICBRAINZ_TRACKID=garbage", "MUSICBRAINZ_TRACKID=" + mbidA,
		}, want{recording: mbidA, warnings: map[string]error{"MUSICBRAINZ_TRACKID": model.ErrInvalidMBID}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var args []string
			for _, tag := range c.tags {
				args = append(args, "-T", tag)
			}
			path, _ := flactest.Encode(t, flactest.Stream{Rate: 8000, Bits: 16, Channels: 1, Frames: 100}, args...)
			info, err := flacmeta.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range []struct {
				name string
				got  *model.MBID
				want string
			}{
				{"Recording", info.Recording, c.want.recording},
				{"Release", info.Release, c.want.release},
				{"Track", info.Track, c.want.track},
			} {
				switch {
				case f.want == "" && f.got != nil:
					t.Errorf("%s = %s, want nil", f.name, f.got)
				case f.want != "" && (f.got == nil || f.got.String() != f.want):
					t.Errorf("%s = %v, want %s", f.name, f.got, f.want)
				}
			}
			if len(info.Warnings) != len(c.want.warnings) {
				t.Errorf("warnings = %v, want keys %v", info.Warnings, c.want.warnings)
			}
			for _, w := range info.Warnings {
				if want, ok := c.want.warnings[w.Key]; !ok || !errors.Is(w.Err, want) {
					t.Errorf("unexpected warning %v", w)
				}
			}
		})
	}
}

func FuzzRead(f *testing.F) {
	path, _ := flactest.Encode(f, flactest.Stream{Rate: 8000, Bits: 16, Channels: 1, Frames: 100},
		"-T", "MUSICBRAINZ_TRACKID="+mbidA, "-T", "musicbrainz_albumid=bad", "--padding=64")
	good := flactest.ReadBytes(f, path)
	f.Add(good)
	f.Add(append(flactest.ID3v2(16, true), good...))
	f.Add(bytes.Join([][]byte{flactest.StreamInfoOf(f, good), flactest.Block(4, true, flactest.VorbisComment("MUSICBRAINZ_RELEASETRACKID="+mbidC))}, nil))
	f.Add([]byte("fLaC"))

	f.Fuzz(func(t *testing.T, data []byte) {
		info, err := flacmeta.Read(bytes.NewReader(data))
		if err != nil {
			for _, known := range []error{flacmeta.ErrNotFLAC, flacmeta.ErrCorrupt, model.ErrMD5Unset, model.ErrTotalSamplesUnknown} {
				if errors.Is(err, known) {
					return
				}
			}
			t.Fatalf("error %v matches no documented error", err)
		}
		if info.Identity == (model.Identity{}) {
			t.Fatal("nil error with the zero Identity")
		}
	})
}

func totalAlloc() uint64 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.TotalAlloc
}
