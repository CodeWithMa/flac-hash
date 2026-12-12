// Package scan finds FLAC files under a set of paths and reads each one's
// identity and MusicBrainz IDs. It only opens files for reading.
package scan

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/CodeWithMa/flac-hash/internal/flacmeta"
	"github.com/CodeWithMa/flac-hash/internal/model"
)

// Status says whether a file can be looked up and submitted, and if not,
// why not.
type Status string

const (
	Usable Status = "ok"
	// Unreadable means the file or directory could not be opened or read.
	Unreadable Status = "unreadable"
	// NotFLAC means the file does not start like a FLAC file.
	NotFLAC Status = "not_flac"
	// Corrupt means the FLAC metadata is truncated or breaks the format.
	Corrupt Status = "corrupt"
	// MD5Unset means the encoder did not record the audio's MD5.
	MD5Unset Status = "md5_unset"
	// LengthUnknown means the encoder did not record the number of samples.
	LengthUnknown Status = "length_unknown"
)

// File is one file found by Paths. Info is set when Status is Usable. Err
// says what went wrong otherwise.
type File struct {
	Path   string
	Status Status
	Info   flacmeta.Info
	Err    error
}

// Dir is the directory that holds the file, which is its submission group.
func (f File) Dir() string { return filepath.Dir(f.Path) }

// Paths finds the FLAC files under paths and reads their metadata with up to
// workers files open at once. A directory is walked recursively and yields
// the files whose names end in .flac in any case. A file named directly is
// read whatever its name. Symbolic links are followed, but no directory or
// file is visited twice, so a link loop ends. Files and directories that
// cannot be read are returned with Status Unreadable. The result is sorted
// by directory, then by name, and is the same for the same tree whatever
// the number of workers.
func Paths(ctx context.Context, paths []string, workers int) ([]File, error) {
	w := walker{seen: map[string]bool{}}
	for _, p := range paths {
		w.arg(filepath.Clean(p))
	}
	files := w.files
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range max(workers, 1) {
		wg.Go(func() {
			for i := range jobs {
				if files[i].Err == nil {
					files[i] = read(files[i].Path)
				}
			}
		})
	}
feed:
	for i := range files {
		select {
		case jobs <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(files, func(a, b File) int {
		if c := strings.Compare(a.Dir(), b.Dir()); c != 0 {
			return c
		}
		return strings.Compare(a.Path, b.Path)
	})
	return files, nil
}

// IsFLACName reports whether name ends in .flac in any case.
func IsFLACName(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".flac")
}

func read(path string) File {
	f, err := os.Open(path)
	if err != nil {
		return unreadable(path, err)
	}
	defer func() { _ = f.Close() }() // read-only, nothing to flush
	info, err := flacmeta.Read(f)
	if err != nil {
		return File{Path: path, Status: classify(err), Err: cause(err)}
	}
	return File{Path: path, Status: Usable, Info: info}
}

func classify(err error) Status {
	switch {
	case errors.Is(err, flacmeta.ErrNotFLAC):
		return NotFLAC
	case errors.Is(err, flacmeta.ErrCorrupt):
		return Corrupt
	case errors.Is(err, model.ErrMD5Unset):
		return MD5Unset
	case errors.Is(err, model.ErrTotalSamplesUnknown):
		return LengthUnknown
	}
	return Unreadable
}

func unreadable(path string, err error) File {
	return File{Path: path, Status: Unreadable, Err: cause(err)}
}

// cause drops the path that os errors repeat, since a File carries it.
func cause(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// walker collects candidate files in walk order. seen holds the resolved
// absolute path of every directory and file visited.
type walker struct {
	seen  map[string]bool
	files []File
}

func (w *walker) arg(path string) {
	real, fi, err := resolve(path)
	switch {
	case err != nil:
		w.files = append(w.files, unreadable(path, err))
	case fi.IsDir():
		w.dir(path, real)
	case fi.Mode().IsRegular():
		w.file(path, real)
	default:
		w.files = append(w.files, unreadable(path, fmt.Errorf("not a regular file or directory")))
	}
}

func (w *walker) dir(path, real string) {
	if w.seen[real] {
		return
	}
	w.seen[real] = true
	entries, err := os.ReadDir(path)
	if err != nil {
		w.files = append(w.files, unreadable(path, err))
		return
	}
	for _, e := range entries {
		p, r, typ := filepath.Join(path, e.Name()), filepath.Join(real, e.Name()), e.Type()
		if typ&fs.ModeSymlink != 0 {
			var fi fs.FileInfo
			if r, fi, err = resolve(p); err != nil {
				if IsFLACName(p) {
					w.files = append(w.files, unreadable(p, err))
				}
				continue
			}
			typ = fi.Mode().Type()
		}
		switch {
		case typ.IsDir():
			w.dir(p, r)
		case typ.IsRegular() && IsFLACName(p):
			w.file(p, r)
		}
	}
}

func (w *walker) file(path, real string) {
	if !w.seen[real] {
		w.seen[real] = true
		w.files = append(w.files, File{Path: path})
	}
}

// resolve returns the absolute path of path with every link followed, and
// what it names.
func resolve(path string) (string, fs.FileInfo, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", nil, err
	}
	if real, err = filepath.Abs(real); err != nil {
		return "", nil, err
	}
	fi, err := os.Stat(real)
	return real, fi, err
}
