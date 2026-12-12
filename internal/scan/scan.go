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

type Status string

const (
	Usable        Status = "ok"
	Unreadable    Status = "unreadable"
	NotFLAC       Status = "not_flac"
	Corrupt       Status = "corrupt"
	MD5Unset      Status = "md5_unset"
	LengthUnknown Status = "length_unknown"
)

type File struct {
	Path   string
	Status Status
	Info   flacmeta.Info
	Err    error
}

func (f File) Dir() string { return filepath.Dir(f.Path) }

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

func IsFLACName(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".flac")
}

func read(path string) File {
	f, err := os.Open(path)
	if err != nil {
		return unreadable(path, err)
	}
	defer func() { _ = f.Close() }()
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

func cause(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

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
