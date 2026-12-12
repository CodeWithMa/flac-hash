package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/flactest"
	"github.com/CodeWithMa/flac-hash/internal/server"
)

func TestScanReportsEachKindOfFile(t *testing.T) {
	w := newWorld(t, worldOptions{})
	w.write(
		tagged("lib/good.flac", 1, 1),
		untagged("lib/untagged.flac", 2),
		track{path: "lib/unset-md5.flac", seed: 3, noMD5: true},
		tagged("lib/unreadable.flac", 4, 1),
	)
	writeFile(t, "lib/not-flac.flac", []byte("just text\n"))
	writeFile(t, "lib/corrupt.flac", flactest.ReadBytes(t, "lib/good.flac")[:30])
	writeFile(t, "lib/cover.jpg", []byte("not scanned"))
	if err := os.Chmod("lib/unreadable.flac", 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod("lib/unreadable.flac", 0o644) })

	var got scanJSON
	w.runJSON(3, &got, "scan", "lib")
	statuses := map[string]string{}
	for _, d := range got.Directories {
		for _, f := range d.Files {
			statuses[f.Path] = f.Status
			if (f.Status == "ok") != (f.Error == nil) || (f.Status == "ok") != (f.Identity != nil) {
				t.Errorf("%s: status %s with error %v and identity %v", f.Path, f.Status, f.Error, f.Identity)
			}
		}
	}
	wantMap(t, "scan statuses", statuses, map[string]string{
		"lib/good.flac":       "ok",
		"lib/untagged.flac":   "ok",
		"lib/unset-md5.flac":  "md5_unset",
		"lib/not-flac.flac":   "not_flac",
		"lib/corrupt.flac":    "corrupt",
		"lib/unreadable.flac": "unreadable",
	})
	good := got.Directories[0].Files[slices.IndexFunc(got.Directories[0].Files, func(f fileJSON) bool { return f.Path == "lib/good.flac" })]
	want := identityJSON{MD5: md5Of(t, "lib/good.flac"), SampleRate: 44100, BitsPerSample: 16, Channels: 2, TotalSamples: 4410}
	if *good.Identity != want {
		t.Errorf("good.flac identity %+v, want %+v", *good.Identity, want)
	}
	if good.Tags.RecordingMBID == nil || *good.Tags.RecordingMBID != recordingMBID(1) {
		t.Errorf("good.flac recording tag %v, want %s", good.Tags.RecordingMBID, recordingMBID(1))
	}
	if got.Summary.Files != 6 || got.Summary.Usable != 2 {
		t.Errorf("summary %+v, want 6 files and 2 usable", got.Summary)
	}

	text, _ := w.mustRun(3, "scan", "lib")
	wantContains(t, text, "good.flac", "md5_unset", "not_flac", "corrupt", "unreadable", "permission denied",
		"6 files: 2 usable, 4 skipped")
}

func md5Of(t *testing.T, path string) string {
	t.Helper()
	return strings.TrimSpace(string(flactest.Run(t, "metaflac", "--show-md5sum", path)))
}

func TestJSONIsStableAcrossRunsAndWorkers(t *testing.T) {
	w := newWorld(t, worldOptions{})
	for i := range 12 {
		w.write(tagged(fmt.Sprintf("lib/%c/%02d.flac", 'a'+i%3, i), uint64(i+1), 1))
	}
	writeFile(t, "lib/b/broken.flac", []byte("fLaC"))
	first, _ := w.mustRun(3, "scan", "-json", "-jobs", "1", "lib")
	if !json.Valid([]byte(first)) {
		t.Fatalf("not JSON:\n%s", first)
	}
	for _, jobs := range []string{"1", "4", "16"} {
		if again, _ := w.mustRun(3, "scan", "-json", "-jobs", jobs, "lib"); again != first {
			t.Errorf("-jobs %s gave different output:\n%s\nfirst:\n%s", jobs, again, first)
		}
	}
}

func TestSubmitThenLookupRoundTrip(t *testing.T) {
	w := newWorld(t, worldOptions{})
	w.write(tagged("album/01.flac", 1, 1), tagged("album/02.flac", 2, 1), tagged("album/03.flac", 3, 1))

	var before lookupJSON
	w.runJSON(0, &before, "lookup", "album")
	wantMap(t, "lookup before submitting", before.results(),
		map[string]string{"album/01.flac": "unknown", "album/02.flac": "unknown", "album/03.flac": "unknown"})

	text, _ := w.mustRun(0, "submit", "album")
	wantContains(t, text, "3 of 3 files sent in 1 group: 1 new, 0 already sent")

	var after lookupJSON
	w.runJSON(0, &after, "lookup", "album")
	for _, f := range after.Directories[0].Files {
		seed := uint64(f.Path[len("album/0")] - '0')
		if f.Result != "known" || len(f.Associations) != 1 {
			t.Errorf("%s: result %s with %d associations, want known with 1", f.Path, f.Result, len(f.Associations))
			continue
		}
		a := f.Associations[0]
		if a.RecordingMBID != recordingMBID(seed) || *a.ReleaseMBID != releaseMBID(1) || *a.TrackMBID != trackMBID(seed) || a.Submitters != 1 {
			t.Errorf("%s: association %+v, want the tagged MBIDs from 1 submitter", f.Path, a)
		}
	}
	if r := after.Directories[0].Releases; len(r) != 1 || r[0] != (releaseMatchJSON{ReleaseMBID: releaseMBID(1), Files: 3, Of: 3}) {
		t.Errorf("releases %+v, want 3 of 3 files on release 1", r)
	}

	var again submitJSON
	w.runJSON(0, &again, "submit", "album")
	if s := again.Summary; s.GroupsCreated != 0 || s.GroupsUnchanged != 1 || s.Sent != 3 {
		t.Errorf("second submit summary %+v, want the one group unchanged", s)
	}
	text, _ = w.mustRun(0, "submit", "album")
	wantContains(t, text, "already sent with this key, nothing new", "0 new, 1 already sent (nothing new)")
}

func TestSubmitSkipsUntaggedFilesAndPointsToPicard(t *testing.T) {
	w := newWorld(t, worldOptions{})
	w.write(tagged("album/01.flac", 1, 1), untagged("album/02.flac", 2), tagged("album/03.flac", 3, 1), untagged("album/04.flac", 4))

	var got submitJSON
	stderr := w.runJSON(3, &got, "submit", "album")
	wantMap(t, "outcomes", got.outcomes(), map[string]string{
		"album/01.flac": "sent", "album/02.flac": "no_recording_mbid", "album/03.flac": "sent", "album/04.flac": "no_recording_mbid",
	})
	if got.Summary.Skipped["no_recording_mbid"] != 2 || got.Summary.Sent != 2 {
		t.Errorf("summary %+v, want 2 sent and 2 no_recording_mbid", got.Summary)
	}
	wantContains(t, stderr, "2 files have no recording MBID", "https://picard.musicbrainz.org/", "skipped 2 of 4 files")

	text, _ := w.mustRun(3, "submit", "album")
	wantContains(t, text, "2 files have no recording MBID (MUSICBRAINZ_TRACKID tag)", "MusicBrainz Picard")
}

func TestSubmitVerifiesAudioUnlessToldNotTo(t *testing.T) {
	w := newWorld(t, worldOptions{})
	w.write(tagged("album/01.flac", 1, 1), tagged("album/02.flac", 2, 1))
	corruptAudio(t, "album/02.flac")

	var got submitJSON
	w.runJSON(3, &got, "submit", "album")
	wantMap(t, "outcomes", got.outcomes(), map[string]string{"album/01.flac": "sent", "album/02.flac": "verify_failed"})
	if e := got.Directories[0].Files[1].SubmitError; e == nil || !strings.Contains(*e, "verification failed") {
		t.Errorf("verify error %v, want flac's complaint", e)
	}
	var l lookupJSON
	w.runJSON(0, &l, "lookup", "album")
	wantMap(t, "lookup after verified submit", l.results(), map[string]string{"album/01.flac": "known", "album/02.flac": "unknown"})

	w.runJSON(0, &got, "submit", "-no-verify", "album")
	wantMap(t, "outcomes with -no-verify", got.outcomes(), map[string]string{"album/01.flac": "sent", "album/02.flac": "sent"})
	w.runJSON(0, &l, "lookup", "album")
	wantMap(t, "lookup after -no-verify", l.results(), map[string]string{"album/01.flac": "known", "album/02.flac": "known"})
}

func TestSubmitWithoutFlacSaysWhatToDo(t *testing.T) {
	w := newWorld(t, worldOptions{})
	w.write(tagged("album/01.flac", 1, 1))
	t.Setenv("PATH", t.TempDir())

	_, stderr := w.mustRun(1, "submit", "album")
	wantContains(t, stderr, "flac was not found on PATH", "Install FLAC", "-no-verify")
	if n := len(w.submissions()); n != 0 {
		t.Errorf("%d submissions sent, want none", n)
	}
	w.mustRun(0, "submit", "-no-verify", "album")
	if n := len(w.submissions()); n != 1 {
		t.Errorf("%d submissions sent with -no-verify, want 1", n)
	}
}

func TestDryRunShowsExactlyWhatWouldBeSent(t *testing.T) {
	w := newWorld(t, worldOptions{})
	w.write(tagged("album/01.flac", 1, 1), tagged("album/02.flac", 2, 1), untagged("album/03.flac", 3))

	server := w.env["FLAC_HASH_SERVER"]
	delete(w.env, "FLAC_HASH_SERVER")
	var dry submitJSON
	w.runJSON(3, &dry, "submit", "-dry-run", "album")
	text, _ := w.mustRun(3, "submit", "-dry-run", "album")
	w.env["FLAC_HASH_SERVER"] = server
	if n := len(w.submissions()); n != 0 {
		t.Fatalf("a dry run sent %d submissions", n)
	}
	wantMap(t, "dry-run outcomes", dry.outcomes(), map[string]string{
		"album/01.flac": "would_send", "album/02.flac": "would_send", "album/03.flac": "no_recording_mbid",
	})
	g := dry.Directories[0].Groups
	if len(g) != 1 || g[0].Result != "dry_run" || !slices.Equal(g[0].Files, []string{"album/01.flac", "album/02.flac"}) {
		t.Fatalf("groups %+v, want one dry_run group of 01 and 02", g)
	}
	wantContains(t, text, "dry run, not sent", "nothing was sent")
	var l lookupJSON
	w.runJSON(0, &l, "lookup", "album")
	if l.Summary.Known != 0 {
		t.Errorf("after a dry run %d files are known, want 0", l.Summary.Known)
	}

	w.mustRun(3, "submit", "album")
	sent := w.submissions()
	if len(sent) != 1 {
		t.Fatalf("%d submissions, want 1", len(sent))
	}
	var dryBody, sentBody any
	if err := json.Unmarshal(g[0].Request, &dryBody); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(sent[0], &sentBody); err != nil {
		t.Fatal(err)
	}
	if a, b := fmt.Sprint(dryBody), fmt.Sprint(sentBody); a != b {
		t.Errorf("the dry run showed\n%s\nbut submit sent\n%s", a, b)
	}
	if !strings.Contains(text, string(sent[0])) {
		t.Errorf("the text dry run does not show the body submit sent:\n%s\nsent:\n%s", text, sent[0])
	}
}

func TestGroupsAreDirectoriesInPathOrder(t *testing.T) {
	w := newWorld(t, worldOptions{})
	w.write(
		tagged("lib/A/10.flac", 10, 1), tagged("lib/A/02.flac", 2, 1), tagged("lib/A/01.flac", 1, 1),
		tagged("lib/A/disc2/01.flac", 21, 1), tagged("lib/B/01.flac", 31, 2),
	)
	var got submitJSON
	w.runJSON(0, &got, "submit", "lib")
	var groups [][]string
	for _, d := range got.Directories {
		for _, g := range d.Groups {
			groups = append(groups, g.Files)
		}
	}
	want := [][]string{{"lib/A/01.flac", "lib/A/02.flac", "lib/A/10.flac"}, {"lib/A/disc2/01.flac"}, {"lib/B/01.flac"}}
	if !slices.EqualFunc(groups, want, slices.Equal) {
		t.Errorf("groups %v, want %v", groups, want)
	}
	// The bodies the server received carry the tracks in the same order.
	var recordings [][]string
	for _, body := range w.submissions() {
		var req struct {
			Tracks []struct {
				RecordingMBID string `json:"recording_mbid"`
			} `json:"tracks"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, tr := range req.Tracks {
			ids = append(ids, tr.RecordingMBID)
		}
		recordings = append(recordings, ids)
	}
	wantSent := [][]string{{recordingMBID(1), recordingMBID(2), recordingMBID(10)}, {recordingMBID(21)}, {recordingMBID(31)}}
	if !slices.EqualFunc(recordings, wantSent, slices.Equal) {
		t.Errorf("sent recordings %v, want %v", recordings, wantSent)
	}
}

func TestDirectoriesOverAThousandTracksAreSplit(t *testing.T) {
	w := newWorld(t, worldOptions{})
	w.write(tagged("big/0000.flac", 1, 1))
	b := flactest.ReadBytes(t, "big/0000.flac")
	// Each copy gets its own STREAMINFO MD5, and so its own identity, which
	// only -no-verify lets through.
	for i := 1; i <= 1000; i++ {
		c := slices.Clone(b)
		c[flactest.OffMD5] ^= byte(i)
		c[flactest.OffMD5+1] ^= byte(i >> 8)
		writeFile(t, fmt.Sprintf("big/%04d.flac", i), c)
	}
	var got submitJSON
	w.runJSON(0, &got, "submit", "-no-verify", "big")
	g := got.Directories[0].Groups
	if len(g) != 2 || len(g[0].Files) != 1000 || len(g[1].Files) != 1 || g[1].Files[0] != "big/1000.flac" {
		t.Fatalf("got %d groups, want 1000 tracks then 1", len(g))
	}
	if got.Summary.GroupsCreated != 2 {
		t.Errorf("summary %+v, want 2 groups created", got.Summary)
	}
}

func TestLookupFindsTheReleaseEachDirectoryAgreesOn(t *testing.T) {
	w := newWorld(t, worldOptions{})
	w.write(tagged("A/01.flac", 1, 1), tagged("A/02.flac", 2, 1), tagged("A/03.flac", 3, 1))
	w.write(tagged("B/01.flac", 11, 2), tagged("B/02.flac", 12, 2))
	w.mustRun(0, "submit", "A", "B")
	for _, p := range []struct{ from, to string }{{"A/01.flac", "mixed/1.flac"}, {"A/02.flac", "mixed/2.flac"}, {"B/01.flac", "mixed/3.flac"}} {
		writeFile(t, p.to, flactest.ReadBytes(t, p.from))
	}
	w.write(untagged("mixed/4.flac", 99))

	var got lookupJSON
	w.runJSON(0, &got, "lookup", "-names=false", "A", "mixed")
	releases := map[string][]releaseMatchJSON{}
	for _, d := range got.Directories {
		releases[d.Path] = d.Releases
	}
	if want := []releaseMatchJSON{{ReleaseMBID: releaseMBID(1), Files: 3, Of: 3}}; !slices.Equal(releases["A"], want) {
		t.Errorf("A: releases %+v, want %+v", releases["A"], want)
	}
	want := []releaseMatchJSON{{ReleaseMBID: releaseMBID(1), Files: 2, Of: 4}, {ReleaseMBID: releaseMBID(2), Files: 1, Of: 4}}
	if !slices.Equal(releases["mixed"], want) {
		t.Errorf("mixed: releases %+v, want %+v", releases["mixed"], want)
	}
	text, _ := w.mustRun(0, "lookup", "-names=false", "mixed")
	wantContains(t, text, "2 of 4 files match release "+releaseMBID(1), "1 of 4 files matches release "+releaseMBID(2))
}

func TestRateLimitedLookupWaitsAndRetries(t *testing.T) {
	w := newWorld(t, worldOptions{lookup: server.Limit{Rate: 3, Burst: 3}})
	w.write(tagged("album/01.flac", 1, 1), tagged("album/02.flac", 2, 1), tagged("album/03.flac", 3, 1))
	first, _ := w.mustRun(0, "lookup", "-names=false", "album")
	start := time.Now()
	second, stderr := w.mustRun(0, "lookup", "-names=false", "album")
	if waited := time.Since(start); waited < 900*time.Millisecond {
		t.Errorf("the second lookup took %v, want a wait of about a second", waited)
	}
	wantContains(t, stderr, "the server is rate limiting; waiting 1s and trying again")
	if first != second {
		t.Errorf("the retried lookup answered\n%s\nwant\n%s", second, first)
	}
}

func TestNamesComeFromMusicBrainzAndAreCached(t *testing.T) {
	w := newWorld(t, worldOptions{})
	w.write(tagged("album/01.flac", 1, 1), tagged("album/02.flac", 2, 1))
	w.mb.addRelease(1, "Generated Album", "Test Artist", []uint64{1, 2})
	w.mustRun(0, "submit", "album")

	var got lookupJSON
	w.runJSON(0, &got, "lookup", "album")
	for _, f := range got.Directories[0].Files {
		a := f.Associations[0]
		seed := f.Path[len("album/0")] - '0'
		if a.Release == nil || *a.Release != (nameJSON{"Generated Album", "Test Artist"}) ||
			a.Recording == nil || *a.Recording != (nameJSON{fmt.Sprintf("Track %d", seed), "Test Artist"}) {
			t.Errorf("%s: names %+v and %+v, want the fake's", f.Path, a.Release, a.Recording)
		}
	}
	if r := got.Directories[0].Releases[0].Release; r == nil || r.Title != "Generated Album" {
		t.Errorf("the directory's release is named %+v", r)
	}
	if n := w.mb.count(); n != 1 {
		t.Errorf("%d MusicBrainz requests, want 1 for the whole album", n)
	}
	ua := w.mb.requests[0].Header.Get("User-Agent")
	if want := "flac-hash/" + version + " ( https://github.com/CodeWithMa/flac-hash )"; ua != want {
		t.Errorf("User-Agent %q, want %q", ua, want)
	}

	text, _ := w.mustRun(0, "lookup", "album")
	wantContains(t, text,
		`2 of 2 files match release "Generated Album" by Test Artist (`+releaseMBID(1)+`)`,
		`"Track 1" by Test Artist (`+recordingMBID(1)+`)`)
	if n := w.mb.count(); n != 1 {
		t.Errorf("%d MusicBrainz requests after a second lookup, want the cache to answer", n)
	}
}

func TestNamesMatchTracksAndFetchRecordingsOnlyWithoutARelease(t *testing.T) {
	w := newWorld(t, worldOptions{})
	w.write(
		tagged("album/01.flac", 1, 1), tagged("album/02.flac", 2, 1), tagged("album/03.flac", 3, 1),
		track{path: "single/01.flac", seed: 5, tags: []string{"MUSICBRAINZ_TRACKID=" + recordingMBID(5)}},
	)
	// Track 2's recording was merged away; track 3 is not on the release.
	w.mb.addRelease(1, "Generated Album", "Test Artist", []uint64{1, 2}, 2)
	w.mb.addRecording(5, "Solo Artist")
	w.mustRun(0, "submit", "album", "single")

	var got lookupJSON
	w.runJSON(0, &got, "lookup", "album", "single")
	names := map[string]string{}
	for _, d := range got.Directories {
		for _, f := range d.Files {
			if r := f.Associations[0].Recording; r != nil {
				names[f.Path] = r.Title + " by " + r.Artist
			} else {
				names[f.Path] = "unnamed"
			}
		}
	}
	wantMap(t, "recording names", names, map[string]string{
		"album/01.flac":  "Track 1 by Test Artist",
		"album/02.flac":  "Track 2 by Test Artist",
		"album/03.flac":  "unnamed",
		"single/01.flac": "Recording 5 by Solo Artist",
	})
	want := []string{"/ws/2/release/" + releaseMBID(1), "/ws/2/recording/" + recordingMBID(5)}
	if got := w.mb.paths(); !slices.Equal(got, want) {
		t.Errorf("MusicBrainz requests %v, want %v", got, want)
	}
}

func TestFailingMusicBrainzShowsMBIDs(t *testing.T) {
	w := newWorld(t, worldOptions{})
	w.write(tagged("album/01.flac", 1, 1))
	w.mustRun(0, "submit", "album")
	w.mb.status = http.StatusInternalServerError

	var got lookupJSON
	stderr := w.runJSON(0, &got, "lookup", "album")
	wantContains(t, stderr, "MusicBrainz names are unavailable, so MBIDs are shown instead")
	if a := got.Directories[0].Files[0].Associations[0]; a.Recording != nil || a.Release != nil {
		t.Errorf("names %+v and %+v from a failing MusicBrainz", a.Recording, a.Release)
	}
	text, _ := w.mustRun(0, "lookup", "album")
	wantContains(t, text, "1 of 1 file matches release "+releaseMBID(1), recordingMBID(1))
}

func TestAPIKeyFromFileAndBadKeys(t *testing.T) {
	w := newWorld(t, worldOptions{})
	w.write(tagged("album/01.flac", 1, 1))
	keyFile := filepath.Join(t.TempDir(), "key")
	writeFile(t, keyFile, []byte(w.key+"\n"))
	key := w.env["FLAC_HASH_API_KEY"]

	w.env["FLAC_HASH_API_KEY"] = "not-the-key-" + key
	_, stderr := w.mustRun(1, "submit", "album")
	wantContains(t, stderr, "the server does not accept the API key")
	if strings.Contains(stderr, "not-the-key-") {
		t.Errorf("the rejected key was printed:\n%s", stderr)
	}
	delete(w.env, "FLAC_HASH_API_KEY")
	_, stderr = w.mustRun(1, "submit", "album")
	wantContains(t, stderr, "the server needs an API key", "FLAC_HASH_API_KEY", "-api-key-file")

	w.mustRun(0, "submit", "-api-key-file", keyFile, "album")
	if n := len(w.submissions()); n != 3 {
		t.Errorf("%d submissions, want 3", n)
	}
}

func TestUsageAndExitCodes(t *testing.T) {
	w := newWorld(t, worldOptions{})
	w.write(tagged("album/01.flac", 1, 1))
	for _, c := range []struct {
		args []string
		code int
		say  string
	}{
		{nil, 2, "usage: flac-hash"},
		{[]string{"frobnicate"}, 2, "unknown command"},
		{[]string{"scan"}, 2, "give one or more files or directories"},
		{[]string{"scan", "-jobs", "0", "album"}, 2, "-jobs must be at least 1"},
		{[]string{"lookup", "-server", "ftp://example.org", "album"}, 2, "not an http or https URL"},
		{[]string{"scan", "album"}, 0, "1 file: 1 usable"},
		{[]string{"scan", "missing"}, 3, "no such file or directory"},
		{[]string{"help"}, 0, "exit status:"},
		{[]string{"scan", "-h"}, 0, "3 some files skipped"},
		{[]string{"version"}, 0, "flac-hash " + version},
	} {
		stdout, stderr, code := w.run(c.args...)
		if code != c.code || !strings.Contains(stdout+stderr, c.say) {
			t.Errorf("flac-hash %v: exit %d, want %d saying %q\n%s%s", c.args, code, c.code, c.say, stdout, stderr)
		}
	}
	delete(w.env, "FLAC_HASH_SERVER")
	_, stderr, code := w.run("lookup", "album")
	if code != 2 || !strings.Contains(stderr, "set -server or FLAC_HASH_SERVER") {
		t.Errorf("lookup without a server: exit %d\n%s", code, stderr)
	}
}

func TestCountsOfOneAreSingular(t *testing.T) {
	w := newWorld(t, worldOptions{})
	w.write(tagged("album/01.flac", 1, 1), untagged("loose/01.flac", 2))

	var all []string
	run := func(want int, args ...string) string {
		t.Helper()
		stdout, stderr := w.mustRun(want, args...)
		all = append(all, stdout, stderr)
		return stdout + stderr
	}
	wantContains(t, run(0, "scan", "album"), "1 file: 1 usable, 0 skipped")
	wantContains(t, run(0, "submit", "-dry-run", "album"), "dry run: 1 of 1 file would be sent in 1 group;")
	wantContains(t, run(0, "submit", "album"),
		"group 1 of 1: 1 track, new, stored",
		"1 of 1 file sent in 1 group: 1 new, 0 already sent (nothing new), 0 claims dropped")
	wantContains(t, run(0, "lookup", "album"), "1 of 1 file matches release", "1 file: 1 known, 0 unknown, 0 skipped")
	wantContains(t, run(3, "submit", "loose"), "1 file has no recording MBID", "skipped 1 of 1 file\n")
	stderr := w.runJSON(3, &submitJSON{}, "submit", "loose")
	wantContains(t, stderr, "1 file has no recording MBID")
	all = append(all, stderr)

	slip := regexp.MustCompile(`\b1 (files|groups|tracks|claims)\b|\b1 file have\b|\b1 of 1 file match\b`)
	for _, out := range all {
		if s := slip.FindString(out); s != "" {
			t.Errorf("output says %q:\n%s", s, out)
		}
	}
}

func TestSubmitWarnsWhenTheKeyWouldTravelInClearText(t *testing.T) {
	w := newWorld(t, worldOptions{})
	w.write(tagged("album/01.flac", 1, 1))
	const warning = "warning: the API key is sent unencrypted"

	_, stderr := w.mustRun(0, "submit", "album")
	if strings.Contains(stderr, warning) {
		t.Errorf("warned for a loopback server:\n%s", stderr)
	}
	for _, c := range []struct {
		server string
		warn   bool
	}{
		{"http://flac-hash.invalid", true},
		{"https://flac-hash.invalid", false},
		{"http://localhost:1", false},
		{"http://[::1]:1", false},
	} {
		w.env["FLAC_HASH_SERVER"] = c.server
		_, stderr := w.mustRun(1, "submit", "album")
		if got := strings.Contains(stderr, warning); got != c.warn {
			t.Errorf("submit to %s: warned %v, want %v\n%s", c.server, got, c.warn, stderr)
		}
	}

	w.env["FLAC_HASH_SERVER"] = "http://flac-hash.invalid"
	delete(w.env, "FLAC_HASH_API_KEY")
	_, stderr = w.mustRun(1, "submit", "album")
	if strings.Contains(stderr, warning) {
		t.Errorf("warned without a key:\n%s", stderr)
	}
}
