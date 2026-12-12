package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/api"
	"github.com/CodeWithMa/flac-hash/internal/scan"
)

// scannedFile is one file as every command reports it: where it is, whether
// it is usable, and what it says about itself. Identity and Tags are set
// when Status is ok; Error says why not otherwise.
type scannedFile struct {
	Path     string        `json:"path"`
	Status   scan.Status   `json:"status"`
	Error    *string       `json:"error"`
	Identity *api.Identity `json:"identity"`
	Tags     *tags         `json:"tags"`
	Warnings []string      `json:"warnings"`
}

// tags are the MBIDs a file's tags give, null when absent.
type tags struct {
	RecordingMBID *string `json:"recording_mbid"`
	ReleaseMBID   *string `json:"release_mbid"`
	TrackMBID     *string `json:"track_mbid"`
}

func newScannedFile(f scan.File) scannedFile {
	s := scannedFile{Path: f.Path, Status: f.Status, Warnings: []string{}}
	if f.Status != scan.Usable {
		msg := f.Err.Error()
		s.Error = &msg
		return s
	}
	id := f.Info.Identity
	s.Identity = &api.Identity{
		MD5:           id.MD5().String(),
		SampleRate:    id.SampleRate(),
		BitsPerSample: id.BitsPerSample(),
		Channels:      id.Channels(),
		TotalSamples:  id.TotalSamples(),
	}
	s.Tags = &tags{
		RecordingMBID: api.MBIDString(f.Info.Recording),
		ReleaseMBID:   api.MBIDString(f.Info.Release),
		TrackMBID:     api.MBIDString(f.Info.Track),
	}
	for _, w := range f.Info.Warnings {
		s.Warnings = append(s.Warnings, w.String())
	}
	return s
}

// byDir splits files, which scan.Paths sorts by directory, into one slice
// per directory.
func byDir(files []scan.File) [][]scan.File {
	var dirs [][]scan.File
	for i, f := range files {
		if i == 0 || f.Dir() != files[i-1].Dir() {
			dirs = append(dirs, nil)
		}
		dirs[len(dirs)-1] = append(dirs[len(dirs)-1], f)
	}
	return dirs
}

// counts is a tally by reason, encoded as a JSON object with sorted keys.
type counts map[string]int

func (c counts) total() int {
	n := 0
	for _, v := range c {
		n += v
	}
	return n
}

func (c counts) String() string {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%d %s", c[k], k)
	}
	return strings.Join(parts, ", ")
}

// nouns writes n and noun, adding an s unless n is 1.
func nouns(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// skipped returns errSkipped when n of total files were skipped.
func skipped(n, total int) error {
	if n == 0 {
		return nil
	}
	return fmt.Errorf("%w %d of %s", errSkipped, n, nouns(total, "file"))
}

type scanReport struct {
	Directories []scanDir   `json:"directories"`
	Summary     scanSummary `json:"summary"`
}

type scanDir struct {
	Path  string        `json:"path"`
	Files []scannedFile `json:"files"`
}

type scanSummary struct {
	Files   int    `json:"files"`
	Usable  int    `json:"usable"`
	Skipped counts `json:"skipped"`
}

const scanSynopsis = "Read the FLAC files under the paths and show their identity, tags and\nproblems. Uses no network."

func scanCommand(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	c := newCommand("scan", scanSynopsis, stderr)
	paths, err := c.parse(args, getenv)
	if err != nil {
		return err
	}
	files, err := scan.Paths(ctx, paths, *c.jobs)
	if err != nil {
		return err
	}
	r := scanReport{Directories: []scanDir{}, Summary: scanSummary{Files: len(files), Skipped: counts{}}}
	for _, dir := range byDir(files) {
		d := scanDir{Path: dir[0].Dir()}
		for _, f := range dir {
			d.Files = append(d.Files, newScannedFile(f))
			if f.Status == scan.Usable {
				r.Summary.Usable++
			} else {
				r.Summary.Skipped[string(f.Status)]++
			}
		}
		r.Directories = append(r.Directories, d)
	}
	if *c.json {
		err = writeJSON(stdout, r)
	} else {
		err = r.writeText(stdout)
	}
	if err != nil {
		return err
	}
	return skipped(r.Summary.Skipped.total(), len(files))
}

func (r scanReport) writeText(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, d := range r.Directories {
		_, _ = fmt.Fprintf(tw, "%s\n", d.Path)
		_, _ = fmt.Fprintf(tw, "  FILE\tSTATUS\tMD5\tFORMAT\tLENGTH\tRECORDING\tRELEASE\n")
		for _, f := range d.Files {
			if f.Status != scan.Usable {
				_, _ = fmt.Fprintf(tw, "  %s\t%s\t-\t-\t-\t-\t-\n", filepath.Base(f.Path), f.Status)
			} else {
				_, _ = fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s\t%s\n", filepath.Base(f.Path), f.Status,
					f.Identity.MD5, format(f.Identity), length(f.Identity), orDash(f.Tags.RecordingMBID), orDash(f.Tags.ReleaseMBID))
			}
		}
		for _, f := range d.Files {
			writeNotes(tw, f)
		}
	}
	s := r.Summary
	_, _ = fmt.Fprintf(tw, "%s: %d usable, %d skipped", nouns(s.Files, "file"), s.Usable, s.Skipped.total())
	if len(s.Skipped) > 0 {
		_, _ = fmt.Fprintf(tw, " (%s)", s.Skipped)
	}
	_, _ = fmt.Fprintln(tw)
	return tw.Flush()
}

// writeNotes writes a file's error and tag warnings, one per line, after
// its directory's table. A line without tabs ends a tabwriter column block,
// so notes inside the table would break its alignment.
func writeNotes(w io.Writer, f scannedFile) {
	name := filepath.Base(f.Path)
	if f.Error != nil {
		_, _ = fmt.Fprintf(w, "  %s: %s\n", name, *f.Error)
	}
	for _, warning := range f.Warnings {
		_, _ = fmt.Fprintf(w, "  %s: warning: %s\n", name, warning)
	}
}

func format(id *api.Identity) string {
	return fmt.Sprintf("%d/%d/%d", id.SampleRate, id.BitsPerSample, id.Channels)
}

func length(id *api.Identity) string {
	secs := id.TotalSamples / uint64(id.SampleRate)
	return fmt.Sprintf("%d:%02d", secs/60, secs%60)
}

func orDash(s *string) string {
	if s == nil {
		return "-"
	}
	return *s
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// progress reports how far a long step has come, at most every few
// seconds, so a short run prints nothing.
type progress struct {
	mu    sync.Mutex
	w     io.Writer
	label string
	total int
	done  int
	last  time.Time
}

const progressEvery = 3 * time.Second

func newProgress(w io.Writer, label string, total int) *progress {
	return &progress{w: w, label: label, total: total, last: time.Now()}
}

func (p *progress) add(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.done += n
	if now := time.Now(); now.Sub(p.last) >= progressEvery {
		p.last = now
		_, _ = fmt.Fprintf(p.w, "flac-hash: %s %d of %d\n", p.label, p.done, p.total)
	}
}
