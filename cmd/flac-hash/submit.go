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

// submitOutcome says what submit did with a file, or why it left it out.
type submitOutcome string

const (
	sent      submitOutcome = "sent"
	wouldSend submitOutcome = "would_send"
	// notUsable files are left out for the reason in their status.
	notUsable submitOutcome = "not_usable"
	// noRecordingMBID files have no MUSICBRAINZ_TRACKID tag.
	noRecordingMBID submitOutcome = "no_recording_mbid"
	// verifyFailed files failed flac's decode check.
	verifyFailed submitOutcome = "verify_failed"
)

type submitFile struct {
	scannedFile
	Submit      submitOutcome `json:"submit"`
	SubmitError *string       `json:"submit_error"`
}

// groupResult is the server's answer to a group: new, or already sent with
// this key, which changes nothing. A dry run sends nothing.
type groupResult string

const (
	created   groupResult = "created"
	unchanged groupResult = "unchanged"
	dryRun    groupResult = "dry_run"
)

// submitGroup is one request: the sendable files of one directory, sorted
// by path, at most api.MaxItems of them.
type submitGroup struct {
	Files         []string    `json:"files"`
	Result        groupResult `json:"result"`
	DroppedClaims int         `json:"dropped_claims"`
	// Request is the body a dry run would have sent.
	Request *api.SubmissionRequest `json:"request,omitempty"`
}

type submitDir struct {
	Path   string        `json:"path"`
	Files  []submitFile  `json:"files"`
	Groups []submitGroup `json:"groups"`
}

type submitSummary struct {
	DryRun bool `json:"dry_run"`
	Files  int  `json:"files"`
	// Sent counts the files sent, or that a dry run would send.
	Sent int `json:"sent"`
	// Skipped counts the files left out, by scan status for unusable files
	// and by submit outcome for the others.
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

// errNoFlac explains how to go on without the flac binary.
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
	plan := make([]submitFile, len(files))
	var toVerify []int
	for i, f := range files {
		plan[i] = submitFile{scannedFile: newScannedFile(f)}
		switch {
		case f.Status != scan.Usable:
			plan[i].Submit = notUsable
		case f.Info.Recording == nil:
			plan[i].Submit = noRecordingMBID
		default:
			plan[i].Submit = send
			toVerify = append(toVerify, i)
		}
	}
	if !*noVerify && len(toVerify) > 0 {
		if err := verify(ctx, files, plan, toVerify, *c.jobs, stderr); err != nil {
			return err
		}
	}

	r := submitReport{Directories: []submitDir{}, Summary: submitSummary{DryRun: *dry, Files: len(files), Skipped: counts{}}}
	type pending struct {
		dir, group int
		tracks     []api.Track
	}
	var requests []pending
	rest := plan
	for _, dir := range byDir(files) {
		d := submitDir{Path: dir[0].Dir(), Files: rest[:len(dir)], Groups: []submitGroup{}}
		rest = rest[len(dir):]
		var tracks []api.Track
		var paths []string
		for i, f := range dir {
			switch out := d.Files[i].Submit; out {
			case send:
				tracks = append(tracks, api.TrackOf(f.Info.Identity, *f.Info.Recording, f.Info.Release, f.Info.Track))
				paths = append(paths, f.Path)
				r.Summary.Sent++
			case notUsable:
				r.Summary.Skipped[string(f.Status)]++
			default:
				r.Summary.Skipped[string(out)]++
			}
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

// verify decodes the files at idx with flac, jobs at a time, and marks
// those that fail. It fails only when flac is missing or ctx ends.
func verify(ctx context.Context, files []scan.File, plan []submitFile, idx []int, jobs int, stderr io.Writer) error {
	if _, err := exec.LookPath("flac"); err != nil {
		return errNoFlac
	}
	p := newProgress(stderr, "verified", len(idx))
	ch := make(chan int)
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		missing bool
	)
	for range jobs {
		wg.Go(func() {
			for i := range ch {
				err := flacmeta.Verify(ctx, files[i].Path)
				switch {
				case err == nil, ctx.Err() != nil:
				case errors.Is(err, flacmeta.ErrFlacNotFound):
					mu.Lock()
					missing = true
					mu.Unlock()
				default:
					msg := firstLine(err.Error())
					plan[i].Submit, plan[i].SubmitError = verifyFailed, &msg
				}
				p.add(1)
			}
		})
	}
	for _, i := range idx {
		select {
		case ch <- i:
		case <-ctx.Done():
		}
	}
	close(ch)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	if missing {
		return errNoFlac
	}
	return nil
}

// haveNo starts the sentence that n files lack a tag.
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

// warnClearText warns when the API key would go over plain http to another
// machine. It does not refuse, because on a home network that can be what
// the operator chose.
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

// explain turns the server's answers to a bad key into advice.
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
