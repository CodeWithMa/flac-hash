package scan_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/CodeWithMa/flac-hash/internal/flacmeta"
	"github.com/CodeWithMa/flac-hash/internal/flactest"
	"github.com/CodeWithMa/flac-hash/internal/scan"
)

// TestRealWorldFiles scans and verifies the FLAC files under the directory
// named by FLAC_HASH_TEST_FILES, which cannot be committed. It fails when our
// parser rejects a file that flac -t accepts, or reads an MD5 other than the
// one metaflac shows. Run it with go test -v to see each file's result.
func TestRealWorldFiles(t *testing.T) {
	root := os.Getenv("FLAC_HASH_TEST_FILES")
	if root == "" {
		t.Skip("set FLAC_HASH_TEST_FILES to a directory of FLAC files to run this test")
	}
	flac := flactest.RequireBinary(t, "flac")
	metaflac := flactest.RequireBinary(t, "metaflac")
	ctx := context.Background()
	files, err := scan.Paths(ctx, []string{root}, runtime.NumCPU())
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("no .flac files under %s", root)
	}
	for _, f := range files {
		name, _ := filepath.Rel(root, f.Path)
		t.Run(name, func(t *testing.T) {
			switch f.Status {
			case scan.Usable:
			case scan.MD5Unset, scan.LengthUnknown:
				show := map[scan.Status]string{scan.MD5Unset: "--show-md5sum", scan.LengthUnknown: "--show-total-samples"}[f.Status]
				out, err := exec.Command(metaflac, show, "--", f.Path).CombinedOutput()
				switch got := strings.Trim(strings.TrimSpace(string(out)), "0"); {
				case err != nil:
					t.Logf("%s; metaflac cannot read the file to compare: %s", f.Status, firstLine(out))
				case got != "":
					t.Errorf("we report %s but metaflac %s shows %s", f.Status, show, out)
				default:
					t.Logf("%s, as metaflac agrees", f.Status)
				}
				return
			default:
				out, err := exec.Command(flac, "--silent", "--test", "--", f.Path).CombinedOutput()
				if err == nil {
					t.Errorf("we report %s (%v) but flac -t accepts the file", f.Status, f.Err)
				} else {
					t.Logf("%s: %v; flac -t also rejects it: %s", f.Status, f.Err, firstLine(out))
				}
				return
			}
			got := f.Info.Identity.MD5().String()
			out, err := exec.Command(metaflac, "--show-md5sum", "--", f.Path).CombinedOutput()
			switch want := strings.TrimSpace(string(out)); {
			case err != nil:
				t.Logf("metaflac cannot read the file, MD5 not compared: %s", want)
			case got != want:
				t.Errorf("we read MD5 %s, metaflac shows %s", got, want)
			}
			verify := "ok"
			if err := flacmeta.Verify(ctx, f.Path); err != nil {
				verify = firstLine([]byte(err.Error()))
			}
			t.Logf("ok: md5 %s, recording tag %v, verify: %s", got, f.Info.Recording, verify)
		})
	}
}

func firstLine(b []byte) string {
	line, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	return line
}
