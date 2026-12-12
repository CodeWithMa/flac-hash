package flacmeta_test

import (
	"context"
	"errors"
	"testing"

	"github.com/CodeWithMa/flac-hash/internal/flacmeta"
	"github.com/CodeWithMa/flac-hash/internal/flactest"
	"github.com/CodeWithMa/flac-hash/internal/model"
)

func TestVerify(t *testing.T) {
	path, _ := flactest.Encode(t, flactest.CD)
	good := flactest.ReadBytes(t, path)

	alteredMD5 := append([]byte(nil), good...)
	alteredMD5[flactest.OffMD5] ^= 0xff

	corruptFrame := append([]byte(nil), good...)
	for i := len(good) / 2; i < len(good)/2+64; i++ {
		corruptFrame[i] ^= 0x5a
	}

	withID3 := append(flactest.ID3v2(100, false), good...)
	unset, _ := flactest.Encode(t, flactest.CD, "--no-md5-sum")

	for _, c := range []struct {
		name string
		path string
		want error
	}{
		{"good file", path, nil},
		{"good file behind an ID3v2 tag", flactest.WriteTemp(t, withID3), nil},
		{"MD5 altered in STREAMINFO", flactest.WriteTemp(t, alteredMD5), flacmeta.ErrVerifyFailed},
		{"audio frame corrupted", flactest.WriteTemp(t, corruptFrame), flacmeta.ErrVerifyFailed},
		{"MD5 unset", unset, model.ErrMD5Unset},
		{"not FLAC", flactest.WriteTemp(t, []byte("hello")), flacmeta.ErrNotFLAC},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := flacmeta.Verify(context.Background(), c.path)
			if !errors.Is(err, c.want) {
				t.Errorf("error = %v, want %v", err, c.want)
			}
		})
	}
}

func TestVerifyWithoutFlacBinary(t *testing.T) {
	path, _ := flactest.Encode(t, flactest.CD)
	t.Setenv("PATH", t.TempDir())
	if err := flacmeta.Verify(context.Background(), path); !errors.Is(err, flacmeta.ErrFlacNotFound) {
		t.Errorf("error = %v, want ErrFlacNotFound", err)
	}
}
