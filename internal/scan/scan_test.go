package scan_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/CodeWithMa/flac-hash/internal/flactest"
	"github.com/CodeWithMa/flac-hash/internal/scan"
)

func write(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

type found struct {
	Path   string
	Status scan.Status
}

func scanPaths(t *testing.T, workers int, paths ...string) []found {
	t.Helper()
	files, err := scan.Paths(context.Background(), paths, workers)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]found, len(files))
	for i, f := range files {
		out[i] = found{f.Path, f.Status}
		if (f.Status == scan.Usable) != (f.Err == nil) {
			t.Errorf("%s: status %s with error %v", f.Path, f.Status, f.Err)
		}
	}
	return out
}

func TestPathsWalksTreesInOrder(t *testing.T) {
	good := flactest.ReadBytes(t, func() string { p, _ := flactest.Encode(t, flactest.CD); return p }())
	root := t.TempDir()
	t.Chdir(root)
	write(t, "lib/b/02.flac", good)
	write(t, "lib/b/01.FLAC", good)
	write(t, "lib/b/cover.jpg", []byte("jpeg"))
	write(t, "lib/b/notes.flac.txt", good)
	write(t, "lib/a.flac", []byte("not flac at all"))
	write(t, "lib/a/z/03.Flac", good[:20])
	write(t, "lib/c/04.flac", good)
	write(t, "elsewhere/05.flac", good)
	write(t, "loose.wav", good)
	symlink(t, "..", "lib/c/loop")                  // a loop back to lib
	symlink(t, "../../elsewhere", "lib/c/linked")   // a directory outside the tree
	symlink(t, "../b/01.FLAC", "lib/c/again.flac")  // a file already found
	symlink(t, "missing.flac", "lib/c/broken.flac") // a dangling link
	symlink(t, "missing", "lib/c/broken.jpg")       // a dangling link that is no FLAC file

	want := []found{
		{"loose.wav", scan.Usable},
		{"lib/a.flac", scan.NotFLAC},
		{"lib/a/z/03.Flac", scan.Corrupt},
		{"lib/b/01.FLAC", scan.Usable},
		{"lib/b/02.flac", scan.Usable},
		{"lib/c/04.flac", scan.Usable},
		{"lib/c/broken.flac", scan.Unreadable},
		{"lib/c/linked/05.flac", scan.Usable},
		{"no/such/path", scan.Unreadable},
	}
	for _, workers := range []int{1, 8} {
		got := scanPaths(t, workers, "lib", "./lib/b", "loose.wav", "no/such/path")
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%d workers:\n got %v\nwant %v", workers, got, want)
		}
	}
}

func TestPathsReportsUnreadableAndGoesOn(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Fatal("this test needs file permissions to apply; run it as a user other than root")
	}
	good := flactest.ReadBytes(t, func() string { p, _ := flactest.Encode(t, flactest.CD); return p }())
	root := t.TempDir()
	t.Chdir(root)
	write(t, "lib/locked/01.flac", good)
	write(t, "lib/open/01.flac", good)
	write(t, "lib/open/02.flac", good)
	for _, p := range []string{"lib/locked", "lib/open/02.flac"} {
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(p, 0o755) })
	}
	want := []found{
		{"lib/locked", scan.Unreadable},
		{"lib/open/01.flac", scan.Usable},
		{"lib/open/02.flac", scan.Unreadable},
	}
	if got := scanPaths(t, 4, "lib"); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
}
