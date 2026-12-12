package flacmeta

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

var (
	// ErrFlacNotFound means the flac binary is not on PATH.
	ErrFlacNotFound = errors.New("the flac binary was not found; install FLAC to verify files")
	// ErrVerifyFailed means flac decoded the file and found an MD5 mismatch
	// or a decode error.
	ErrVerifyFailed = errors.New("FLAC verification failed")
)

// maxFlacOutput bounds how much of flac's error output is kept.
const maxFlacOutput = 4 << 10

// Verify decodes the file at path with "flac --test" and returns nil only
// when the decoded audio matches the STREAMINFO MD5. flac exits 0 for a file
// whose MD5 is unset, so Verify reads the metadata first and returns its
// error, model.ErrMD5Unset included. Other errors are ErrFlacNotFound,
// ErrVerifyFailed with flac's message, or ctx.Err().
func Verify(ctx context.Context, path string) error {
	if _, err := ReadFile(path); err != nil {
		return err
	}
	bin, err := exec.LookPath("flac")
	if err != nil {
		return fmt.Errorf("%w: %w", ErrFlacNotFound, err)
	}
	var stderr cappedBuffer
	cmd := exec.CommandContext(ctx, bin, "--silent", "--test", "--", path)
	cmd.Stderr = &stderr
	err = cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return fmt.Errorf("%w: %s", ErrVerifyFailed, strings.TrimSpace(stderr.String()))
	}
	return err
}

// cappedBuffer keeps the first maxFlacOutput bytes written to it.
type cappedBuffer struct{ bytes.Buffer }

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.Buffer.Write(p[:min(len(p), max(0, maxFlacOutput-b.Len()))])
	return len(p), nil
}
