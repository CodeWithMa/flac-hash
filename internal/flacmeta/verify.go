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
	ErrFlacNotFound = errors.New("the flac binary was not found; install FLAC to verify files")
	ErrVerifyFailed = errors.New("FLAC verification failed")
)

const maxFlacOutput = 4 << 10

// flac exits 0 for a file whose MD5 is unset, so Verify reads the metadata
// first.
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

type cappedBuffer struct{ bytes.Buffer }

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.Buffer.Write(p[:min(len(p), max(0, maxFlacOutput-b.Len()))])
	return len(p), nil
}
