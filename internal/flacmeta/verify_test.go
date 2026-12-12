package flacmeta_test

import (
	"context"
	"errors"
	"testing"

	"github.com/CodeWithMa/flac-hash/internal/flacmeta"
	"github.com/CodeWithMa/flac-hash/internal/model"
)

func TestVerify(t *testing.T) {
	path, _ := encode(t, cd)
	good := readBytes(t, path)

	alteredMD5 := append([]byte(nil), good...)
	alteredMD5[offMD5] ^= 0xff

	corruptFrame := append([]byte(nil), good...)
	for i := len(good) / 2; i < len(good)/2+64; i++ {
		corruptFrame[i] ^= 0x5a
	}

	withID3 := append(id3v2(100, false), good...)
	unset, _ := encode(t, cd, "--no-md5-sum")

	for _, c := range []struct {
		name string
		path string
		want error
	}{
		{"good file", path, nil},
		{"good file behind an ID3v2 tag", writeTemp(t, withID3), nil},
		{"MD5 altered in STREAMINFO", writeTemp(t, alteredMD5), flacmeta.ErrVerifyFailed},
		{"audio frame corrupted", writeTemp(t, corruptFrame), flacmeta.ErrVerifyFailed},
		{"MD5 unset", unset, model.ErrMD5Unset},
		{"not FLAC", writeTemp(t, []byte("hello")), flacmeta.ErrNotFLAC},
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
	path, _ := encode(t, cd)
	t.Setenv("PATH", t.TempDir())
	if err := flacmeta.Verify(context.Background(), path); !errors.Is(err, flacmeta.ErrFlacNotFound) {
		t.Errorf("error = %v, want ErrFlacNotFound", err)
	}
}
