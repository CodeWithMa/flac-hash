package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"text/tabwriter"

	"github.com/CodeWithMa/flac-hash/internal/api"
	"github.com/CodeWithMa/flac-hash/internal/flacmeta"
	"github.com/CodeWithMa/flac-hash/internal/scan"
)

type submitOutcome string

const (
	sent            submitOutcome = "sent"
	wouldSend       submitOutcome = "would_send"
	notUsable       submitOutcome = "not_usable"
	noRecordingMBID submitOutcome = "no_recording_mbid"
	verifyFailed    submitOutcome = "verify_failed"
)

type submitFile struct {
	scannedFile
	Submit      submitOutcome `json:"submit"`
	SubmitError *string       `json:"submit_error"`
}

type groupResult string

const (
	created   groupResult = "created"
	unchanged groupResult = "unchanged"
	dryRun    groupResult = "dry_run"
)

type submitGroup struct {
	Files         []string               `json:"files"`
	Result        groupResult            `json:"result"`
	DroppedClaims int                    `json:"dropped_claims"`
	Request       *api.SubmissionRequest `json:"request,omitempty"`
}

type submitDir struct {
	Path   string        `json:"path"`
	Files  []submitFile  `json:"files"`
	Groups []submitGroup `json:"groups"`
}

type submitSummary struct {
	DryRun          bool   `json:"dry_run"`
	Files           int    `json:"files"`
	Sent            int    `json:"sent"`
	Skipped         counts `json:"skipped"`
	GroupsCreated   int    `json:"groups_created"`
	GroupsUnchanged int    `json:"groups_unchanged"`
	DroppedClaims   int    `json:"dropped_claims"`
}

type submitReport struct {
	Directories []submitDir   `json:"directories"`
	Summary     submitSummary `json:"summary"`
}

const submitSynopsis = `Send the MusicBrainz IDs tagged in the FLAC files under the paths to a
flac-hash server, one request per directory. A file needs a recording MBID
(the MUSICBRAINZ_TRACKID tag that MusicBrainz Picard writes). Each file is
first decoded with the flac program to check its audio against its MD5.`

const picardHint = "Tag them with MusicBrainz Picard, https://picard.musicbrainz.org/, then submit again."

var errNoFlac = errors.New("submit checks each file's audio with the flac program before sending it, " +
	"and flac was not found on PATH. Install FLAC (the flac package of most systems, or https://xiph.org/flac/) " +
	"and run submit again, or pass -no-verify to submit without the check")

func submitCommand(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	c := newCommand("submit", submitSynopsis, stderr)
	server := c.serverFlag()
	keyFile := c.String("api-key-file", "", "read the API key from this file; without it, FLAC_HASH_API_KEY is used")
	noVerify := c.Bool("no-verify", false, "do not decode each file with flac to check its audio before submitting it")
	dry := c.Bool("dry-run", false, "show each request that would be sent and send nothing; needs no server or key")
	paths, err := c.parse(args, getenv)
	if err != nil {
		return err
	}
	var client *api.Client
	if !*dry {
		if client, err = newClient(*server, stderr); err != nil {
			return err
		}
		if client.Key, err = readKey(*keyFile, getenv); err != nil {
			return err
		}
	}
	files, err := scan.Paths(ctx, paths, *c.jobs)
	if err != nil {
		return err
	}

	send := sent
	if *dry {
		send = wouldSend
	}
	var toVerify []string
	for _, f := range files {
		if f.Status == scan.Usable && f.Info.Recording != nil {
			toVerify = append(toVerify, f.Path)
		}
	}
	var failed map[string]string
	if !*noVerify && len(toVerify) > 0 {
		if failed, err = verify(ctx, toVerify, *c.jobs, stderr); err != nil {
			return err
		}
	}

	r := submitReport{Directories: []submitDir{}, Summary: submitSummary{DryRun: *dry, Files: len(files), Skipped: counts{}}}
	type pending struct {
		dir, group int
		tracks     []api.Track
	}
	var requests []pending
	for _, dir := range byDir(files) {
		d := submitDir{Path: dir[0].Dir(), Groups: []submitGroup{}}
		var tracks []api.Track
		var paths []string
		for _, f := range dir {
			sf := submitFile{scannedFile: newScannedFile(f)}
			verifyError, verifyFailedHere := failed[f.Path]
			switch {
			case f.Status != scan.Usable:
				sf.Submit = notUsable
				r.Summary.Skipped[string(f.Status)]++
			case f.Info.Recording == nil:
				sf.Submit = noRecordingMBID
				r.Summary.Skipped[string(noRecordingMBID)]++
			case verifyFailedHere:
				sf.Submit, sf.SubmitError = verifyFailed, &verifyError
				r.Summary.Skipped[string(verifyFailed)]++
			default:
				sf.Submit = send
				tracks = append(tracks, api.TrackOf(f.Info.Identity, *f.Info.Recording, f.Info.Release, f.Info.Track))
				paths = append(paths, f.Path)
				r.Summary.Sent++
			}
			d.Files = append(d.Files, sf)
		}
		for start := 0; start < len(tracks); start += api.MaxItems {
			end := min(start+api.MaxItems, len(tracks))
			g := submitGroup{Files: paths[start:end], Result: dryRun}
			if *dry {
				g.Request = &api.SubmissionRequest{Tracks: tracks[start:end]}
			}
			requests = append(requests, pending{len(r.Directories), len(d.Groups), tracks[start:end]})
			d.Groups = append(d.Groups, g)
		}
		r.Directories = append(r.Directories, d)
	}

	if !*dry {
		if len(requests) > 0 {
			warnClearText(client, stderr)
		}
		p := newProgress(stderr, "submitted groups", len(requests))
		for _, req := range requests {
			g := &r.Directories[req.dir].Groups[req.group]
			resp, err := client.Submit(ctx, req.tracks)
			if err != nil {
				return fmt.Errorf("submitting %s: %w; the groups sent before it are stored, and sending them again changes nothing",
					r.Directories[req.dir].Path, explain(err))
			}
			if resp.Created {
				g.Result = created
				r.Summary.GroupsCreated++
			} else {
				g.Result = unchanged
				r.Summary.GroupsUnchanged++
			}
			g.DroppedClaims = resp.DroppedClaims
			r.Summary.DroppedClaims += resp.DroppedClaims
			p.add(1)
		}
	}

	if *c.json {
		err = writeJSON(stdout, r)
		if n := r.Summary.Skipped[string(noRecordingMBID)]; n > 0 && err == nil {
			_, _ = fmt.Fprintf(stderr, "flac-hash: %s no recording MBID. %s\n", haveNo(n), picardHint)
		}
	} else {
		err = r.writeText(stdout)
	}
	if err != nil {
		return err
	}
	return skipped(r.Summary.Skipped.total(), len(files))
}

func verify(ctx context.Context, paths []string, jobs int, stderr io.Writer) (failed map[string]string, err error) {
	if _, err := exec.LookPath("flac"); err != nil {
		return nil, errNoFlac
	}
	p := newProgress(stderr, "verified", len(paths))
	ch := make(chan string)
	failed = map[string]string{}
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		missing bool
	)
	for range jobs {
		wg.Go(func() {
			for path := range ch {
				err := flacmeta.Verify(ctx, path)
				switch {
				case err == nil, ctx.Err() != nil:
				case errors.Is(err, flacmeta.ErrFlacNotFound):
					mu.Lock()
					missing = true
					mu.Unlock()
				default:
					mu.Lock()
					failed[path] = firstLine(err.Error())
					mu.Unlock()
				}
				p.add(1)
			}
		})
	}
	for _, path := range paths {
		select {
		case ch <- path:
		case <-ctx.Done():
		}
	}
	close(ch)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if missing {
		return nil, errNoFlac
	}
	return failed, nil
}

func haveNo(n int) string {
	if n == 1 {
		return "1 file has"
	}
	return nouns(n, "file") + " have"
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(line)
}

func warnClearText(c *api.Client, stderr io.Writer) {
	if c.Key == "" || c.Base.Scheme != "http" {
		return
	}
	host := c.Base.Hostname()
	if ip, err := netip.ParseAddr(host); host == "localhost" || (err == nil && ip.IsLoopback()) {
		return
	}
	_, _ = fmt.Fprintf(stderr, "flac-hash: warning: the API key is sent unencrypted over http:// to %s, "+
		"so anyone who can see that traffic can read and reuse it; use an https:// server URL unless you trust the network\n", c.Base.Host)
}

func explain(err error) error {
	var e *api.Error
	if errors.As(err, &e) {
		switch e.Code {
		case api.CodeMissingAPIKey:
			return errors.New("the server needs an API key to accept submissions; put it in FLAC_HASH_API_KEY or in a file named by -api-key-file")
		case api.CodeInvalidAPIKey:
			return errors.New("the server does not accept the API key: it is unknown or disabled")
		}
	}
	return err
}

func (r submitReport) writeText(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, d := range r.Directories {
		_, _ = fmt.Fprintf(tw, "%s\n", d.Path)
		_, _ = fmt.Fprintf(tw, "  FILE\tSUBMIT\n")
		for _, f := range d.Files {
			out := string(f.Submit)
			if f.Submit == notUsable {
				out += ": " + string(f.Status)
			}
			_, _ = fmt.Fprintf(tw, "  %s\t%s\n", filepath.Base(f.Path), out)
		}
		for _, f := range d.Files {
			writeNotes(tw, f.scannedFile)
			if f.SubmitError != nil {
				_, _ = fmt.Fprintf(tw, "  %s: %s\n", filepath.Base(f.Path), *f.SubmitError)
			}
		}
		for i, g := range d.Groups {
			what := map[groupResult]string{
				created:   "new, stored",
				unchanged: "already sent with this key, nothing new",
				dryRun:    "dry run, not sent; the request body would be:",
			}[g.Result]
			_, _ = fmt.Fprintf(tw, "  group %d of %d: %s, %s\n", i+1, len(d.Groups), nouns(len(g.Files), "track"), what)
			if g.Request != nil {
				b, err := json.Marshal(g.Request)
				if err != nil {
					return err
				}
				_, _ = fmt.Fprintf(tw, "  %s\n", b)
			}
		}
	}
	s := r.Summary
	groups := 0
	for _, d := range r.Directories {
		groups += len(d.Groups)
	}
	if s.DryRun {
		_, _ = fmt.Fprintf(tw, "dry run: %d of %s would be sent in %s; nothing was sent", s.Sent, nouns(s.Files, "file"), nouns(groups, "group"))
	} else {
		_, _ = fmt.Fprintf(tw, "%d of %s sent in %s: %d new, %d already sent (nothing new), %s dropped",
			s.Sent, nouns(s.Files, "file"), nouns(groups, "group"), s.GroupsCreated, s.GroupsUnchanged, nouns(s.DroppedClaims, "claim"))
	}
	if len(s.Skipped) > 0 {
		_, _ = fmt.Fprintf(tw, "; %d skipped (%s)", s.Skipped.total(), s.Skipped)
	}
	_, _ = fmt.Fprintln(tw)
	if n := s.Skipped[string(noRecordingMBID)]; n > 0 {
		_, _ = fmt.Fprintf(tw, "%s no recording MBID (MUSICBRAINZ_TRACKID tag). %s\n", haveNo(n), picardHint)
	}
	return tw.Flush()
}
