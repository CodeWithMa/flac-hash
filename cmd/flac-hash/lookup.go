package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/CodeWithMa/flac-hash/internal/api"
	"github.com/CodeWithMa/flac-hash/internal/model"
	"github.com/CodeWithMa/flac-hash/internal/musicbrainz"
	"github.com/CodeWithMa/flac-hash/internal/scan"
)

// lookupResult says what the server knows of a file: its audio is known,
// unknown, or the file was skipped because it is not usable.
type lookupResult string

const (
	known       lookupResult = "known"
	unknown     lookupResult = "unknown"
	notLookedUp lookupResult = "skipped"
)

type lookupFile struct {
	scannedFile
	Result lookupResult `json:"result"`
	// Associations are what submitters reported for the file's audio, the
	// one with the most submitters first.
	Associations          []association `json:"associations"`
	AssociationsTruncated bool          `json:"associations_truncated"`
}

// association is one server association with the names MusicBrainz gives
// its MBIDs, null where names were not resolved.
type association struct {
	api.Association
	Recording *name `json:"recording"`
	Release   *name `json:"release"`
}

type name struct {
	Title  string `json:"title"`
	Artist string `json:"artist"`
}

// releaseMatch is a release that some files of a directory are on, as the
// server's associations say: Files of the directory's Of files.
type releaseMatch struct {
	ReleaseMBID string `json:"release_mbid"`
	Release     *name  `json:"release"`
	Files       int    `json:"files"`
	Of          int    `json:"of"`
}

type lookupDir struct {
	Path string `json:"path"`
	// Releases are the releases the directory's files match, the one
	// matching the most files first.
	Releases []releaseMatch `json:"releases"`
	Files    []lookupFile   `json:"files"`
}

type lookupSummary struct {
	Files   int `json:"files"`
	Known   int `json:"known"`
	Unknown int `json:"unknown"`
	Skipped int `json:"skipped"`
}

type lookupReport struct {
	Directories []lookupDir   `json:"directories"`
	Summary     lookupSummary `json:"summary"`
}

const lookupSynopsis = `Look the FLAC files under the paths up on a flac-hash server by their
audio identity, and show which recordings and releases submitters
reported for them, and which release each directory's files agree on.
Names come from MusicBrainz, at most one request a second, cached on disk.`

func lookupCommand(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	c := newCommand("lookup", lookupSynopsis, stderr)
	server := c.serverFlag()
	names := c.Bool("names", true, "resolve MBIDs to names through MusicBrainz; when false, show MBIDs only")
	mbURL := c.String("musicbrainz-url", musicbrainz.DefaultBaseURL, "the MusicBrainz web service to ask for names")
	cacheDir := c.String("cache-dir", defaultCacheDir(), "where to cache MusicBrainz answers; empty for no cache")
	paths, err := c.parse(args, getenv)
	if err != nil {
		return err
	}
	client, err := newClient(*server, stderr)
	if err != nil {
		return err
	}
	files, err := scan.Paths(ctx, paths, *c.jobs)
	if err != nil {
		return err
	}

	// Each distinct identity is asked once.
	index := map[model.Identity]int{}
	var items []api.LookupItem
	for _, f := range files {
		if f.Status != scan.Usable {
			continue
		}
		if _, ok := index[f.Info.Identity]; !ok {
			index[f.Info.Identity] = len(items)
			items = append(items, api.ItemOf(f.Info.Identity))
		}
	}
	results := make([]api.Result, 0, len(items))
	p := newProgress(stderr, "looked up", len(items))
	for chunk := range slices.Chunk(items, api.MaxItems) {
		res, err := client.Lookup(ctx, chunk)
		if err != nil {
			return fmt.Errorf("lookup: %w", err)
		}
		results = append(results, res...)
		p.add(len(chunk))
	}

	r := lookupReport{Directories: []lookupDir{}, Summary: lookupSummary{Files: len(files)}}
	for _, dir := range byDir(files) {
		d := lookupDir{Path: dir[0].Dir()}
		for _, f := range dir {
			lf := lookupFile{scannedFile: newScannedFile(f), Result: notLookedUp, Associations: []association{}}
			if f.Status == scan.Usable {
				res := results[index[f.Info.Identity]]
				lf.AssociationsTruncated = res.MatchesTruncated
				for _, m := range res.Matches {
					for _, a := range m.Associations {
						lf.Associations = append(lf.Associations, association{Association: a})
					}
					lf.AssociationsTruncated = lf.AssociationsTruncated || m.AssociationsTruncated
				}
				lf.Result = unknown
				if len(lf.Associations) > 0 {
					lf.Result = known
				}
			}
			switch lf.Result {
			case known:
				r.Summary.Known++
			case unknown:
				r.Summary.Unknown++
			default:
				r.Summary.Skipped++
			}
			d.Files = append(d.Files, lf)
		}
		r.Directories = append(r.Directories, d)
	}
	if *names {
		res := &resolver{mb: newMusicBrainz(*mbURL, *cacheDir), stderr: stderr}
		res.name(ctx, r.Directories)
	}
	for i := range r.Directories {
		r.Directories[i].Releases = agreement(r.Directories[i].Files)
	}

	if *c.json {
		err = writeJSON(stdout, r)
	} else {
		err = r.writeText(stdout)
	}
	if err != nil {
		return err
	}
	return skipped(r.Summary.Skipped, len(files))
}

// agreement counts, for each release in the files' associations, the files
// with at least one association on it. The release matching the most files
// comes first, ties in MBID order.
func agreement(files []lookupFile) []releaseMatch {
	byID := map[string]*releaseMatch{}
	for _, f := range files {
		seen := map[string]bool{}
		for _, a := range f.Associations {
			if a.ReleaseMBID == nil || seen[*a.ReleaseMBID] {
				continue
			}
			seen[*a.ReleaseMBID] = true
			m, ok := byID[*a.ReleaseMBID]
			if !ok {
				m = &releaseMatch{ReleaseMBID: *a.ReleaseMBID, Release: a.Release, Of: len(files)}
				byID[*a.ReleaseMBID] = m
			}
			m.Files++
		}
	}
	out := make([]releaseMatch, 0, len(byID))
	for _, m := range byID {
		out = append(out, *m)
	}
	slices.SortFunc(out, func(a, b releaseMatch) int {
		if a.Files != b.Files {
			return b.Files - a.Files
		}
		return strings.Compare(a.ReleaseMBID, b.ReleaseMBID)
	})
	return out
}

// resolver names the MBIDs of associations through MusicBrainz. A release
// is fetched with its tracks, so one request names a whole album; a track is
// matched by its track MBID, which survives a later merge of its recording,
// and else by its recording MBID. A recording is fetched alone only when its
// association has no release or the release could not be fetched. After the
// first failure other than not-found it stops asking, warns once, and leaves
// the remaining names null.
type resolver struct {
	mb     *musicbrainz.Client
	stderr io.Writer
	down   bool
}

func (r *resolver) name(ctx context.Context, dirs []lookupDir) {
	var all []*association
	for _, d := range dirs {
		for _, f := range d.Files {
			for i := range f.Associations {
				all = append(all, &f.Associations[i])
			}
		}
	}

	var releaseIDs []string
	for _, a := range all {
		if a.ReleaseMBID != nil {
			releaseIDs = append(releaseIDs, *a.ReleaseMBID)
		}
	}
	releaseIDs = sortedUnique(releaseIDs)
	releases := map[string]musicbrainz.Release{}
	p := newProgress(r.stderr, "named releases", len(releaseIDs))
	for _, id := range releaseIDs {
		if rel, ok := fetch(ctx, r, id, r.mb.Release); ok {
			releases[id] = rel
		}
		p.add(1)
	}

	var alone []*association
	for _, a := range all {
		rel, ok := musicbrainz.Release{}, false
		if a.ReleaseMBID != nil {
			rel, ok = releases[*a.ReleaseMBID]
		}
		if !ok {
			alone = append(alone, a)
			continue
		}
		a.Release = &name{Title: rel.Title, Artist: rel.Artist}
		if rec, ok := rel.Track(a.TrackMBID, a.RecordingMBID); ok {
			a.Recording = &name{Title: rec.Title, Artist: rec.Artist}
		}
	}

	var recordingIDs []string
	for _, a := range alone {
		recordingIDs = append(recordingIDs, a.RecordingMBID)
	}
	recordings := map[string]musicbrainz.Recording{}
	for _, id := range sortedUnique(recordingIDs) {
		if rec, ok := fetch(ctx, r, id, r.mb.Recording); ok {
			recordings[id] = rec
		}
	}
	for _, a := range alone {
		if rec, ok := recordings[a.RecordingMBID]; ok {
			a.Recording = &name{Title: rec.Title, Artist: rec.Artist}
		}
	}
}

func sortedUnique(s []string) []string {
	slices.Sort(s)
	return slices.Compact(s)
}

// fetch gets one entity through get, unless MusicBrainz has failed before.
func fetch[T any](ctx context.Context, r *resolver, id string, get func(context.Context, model.MBID) (T, error)) (T, bool) {
	var zero T
	mbid, err := model.ParseMBID(id)
	if r.down || err != nil {
		return zero, false
	}
	v, err := get(ctx, mbid)
	switch {
	case err == nil:
		return v, true
	case !errors.Is(err, musicbrainz.ErrNotFound):
		r.down = true
		_, _ = fmt.Fprintf(r.stderr, "flac-hash: MusicBrainz names are unavailable, so MBIDs are shown instead: %v\n", err)
	}
	return zero, false
}

func (r lookupReport) writeText(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, d := range r.Directories {
		_, _ = fmt.Fprintf(tw, "%s\n", d.Path)
		for _, m := range d.Releases {
			verb := "match"
			if m.Files == 1 {
				verb = "matches"
			}
			_, _ = fmt.Fprintf(tw, "  %d of %s %s release %s\n", m.Files, nouns(m.Of, "file"), verb, describe(m.Release, m.ReleaseMBID))
		}
		if len(d.Releases) == 0 {
			_, _ = fmt.Fprintf(tw, "  no file matches a release\n")
		}
		_, _ = fmt.Fprintf(tw, "  FILE\tRESULT\tSUBMITTERS\tRECORDING\n")
		for _, f := range d.Files {
			result := string(f.Result)
			if f.Result == notLookedUp {
				result = string(f.Status)
			}
			if len(f.Associations) == 0 {
				_, _ = fmt.Fprintf(tw, "  %s\t%s\t-\t-\n", filepath.Base(f.Path), result)
				continue
			}
			top := f.Associations[0]
			more := ""
			if n := len(f.Associations) - 1; f.AssociationsTruncated {
				more = fmt.Sprintf(" (+%d more, and the server left some out)", n)
			} else if n > 0 {
				more = fmt.Sprintf(" (+%d more)", n)
			}
			_, _ = fmt.Fprintf(tw, "  %s\t%s\t%d\t%s%s\n", filepath.Base(f.Path), result, top.Submitters, describe(top.Recording, top.RecordingMBID), more)
		}
		for _, f := range d.Files {
			writeNotes(tw, f.scannedFile)
		}
	}
	s := r.Summary
	_, _ = fmt.Fprintf(tw, "%s: %d known, %d unknown, %d skipped\n", nouns(s.Files, "file"), s.Known, s.Unknown, s.Skipped)
	return tw.Flush()
}

// describe writes a named entity as "Title" by Artist (MBID), or the MBID
// alone when it has no name.
func describe(n *name, mbid string) string {
	if n == nil {
		return mbid
	}
	if n.Artist == "" {
		return fmt.Sprintf("%q (%s)", n.Title, mbid)
	}
	return fmt.Sprintf("%q by %s (%s)", n.Title, n.Artist, mbid)
}
