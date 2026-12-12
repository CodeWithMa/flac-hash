// Command flac-hash scans a FLAC library, looks its files up on a flac-hash
// server, and submits their MusicBrainz IDs.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/api"
	"github.com/CodeWithMa/flac-hash/internal/musicbrainz"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "0.1.0"

func userAgent() string {
	return "flac-hash/" + version + " ( https://github.com/CodeWithMa/flac-hash )"
}

const usage = `usage: flac-hash <command> [flags] <path>...

commands:
  scan     show what the FLAC files under the paths say about themselves;
           uses no network
  lookup   ask a flac-hash server which recordings and releases the files
           are, and name them through MusicBrainz
  submit   send the files' MusicBrainz IDs to a flac-hash server
  version  print the version

A path is a file or a directory. Directories are walked recursively for
files whose names end in .flac in any case. flac-hash only reads your files
and never changes them.

Every flag can also be set by an environment variable: FLAC_HASH_ and the
flag name in upper case with - as _, such as FLAC_HASH_SERVER. A flag on the
command line wins. submit reads the API key from the file named by
-api-key-file, or else from FLAC_HASH_API_KEY. Run flac-hash <command> -h
for its flags.

exit status:
  0  every file was read and used
  1  the command failed
  2  the command was called wrongly
  3  the command finished, but skipped some files; its output says why
`

var (
	// errUsage marks an error in how the command was called.
	errUsage = errors.New("usage")
	// errSkipped marks a command that finished but skipped some files.
	errSkipped = errors.New("skipped")
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		_, _ = fmt.Fprintln(os.Stderr, "flac-hash:", err)
	}
	os.Exit(exitCode(err))
}

func exitCode(err error) int {
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsage):
		return 2
	case errors.Is(err, errSkipped):
		return 3
	}
	return 1
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return fmt.Errorf("%w: no command", errUsage)
	}
	cmd, args := args[0], args[1:]
	switch cmd {
	case "scan":
		return scanCommand(ctx, args, getenv, stdout, stderr)
	case "lookup":
		return lookupCommand(ctx, args, getenv, stdout, stderr)
	case "submit":
		return submitCommand(ctx, args, getenv, stdout, stderr)
	case "version":
		_, err := fmt.Fprintln(stdout, "flac-hash", version)
		return err
	case "help", "-h", "-help", "--help":
		_, _ = fmt.Fprint(stdout, usage)
		return nil
	}
	_, _ = fmt.Fprint(stderr, usage)
	return fmt.Errorf("%w: unknown command %q", errUsage, cmd)
}

// command is one subcommand's flags, with the ones every command takes.
type command struct {
	*flag.FlagSet
	json *bool
	jobs *int
}

func newCommand(name, synopsis string, stderr io.Writer) command {
	fs := flag.NewFlagSet("flac-hash "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "usage: flac-hash %s [flags] <path>...\n\n%s\n\nflags:\n", name, synopsis)
		fs.VisitAll(func(f *flag.Flag) {
			_, _ = fmt.Fprintf(stderr, "  -%s (env %s, default %q)\n    \t%s\n", f.Name, envName(f.Name), f.DefValue, f.Usage)
		})
		_, _ = fmt.Fprint(stderr, "\nexit status: 0 all files used, 1 failed, 2 called wrongly, 3 some files skipped\n")
	}
	return command{
		FlagSet: fs,
		json:    fs.Bool("json", false, "print JSON instead of a table"),
		jobs:    fs.Int("jobs", runtime.NumCPU(), "files to read or verify at once"),
	}
}

func envName(flagName string) string {
	return "FLAC_HASH_" + strings.ToUpper(strings.ReplaceAll(flagName, "-", "_"))
}

// parse parses args, then sets each flag not on the command line from its
// environment variable, and returns the paths, of which there must be one
// or more.
func (c command) parse(args []string, getenv func(string) string) ([]string, error) {
	if err := c.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %w", errUsage, err)
	}
	onCommandLine := map[string]bool{}
	c.Visit(func(f *flag.Flag) { onCommandLine[f.Name] = true })
	var err error
	c.VisitAll(func(f *flag.Flag) {
		v := getenv(envName(f.Name))
		if onCommandLine[f.Name] || v == "" || err != nil {
			return
		}
		if e := f.Value.Set(v); e != nil {
			err = fmt.Errorf("%w: %s: %w", errUsage, envName(f.Name), e)
		}
	})
	if err != nil {
		return nil, err
	}
	if *c.jobs < 1 {
		return nil, fmt.Errorf("%w: -jobs must be at least 1", errUsage)
	}
	if c.NArg() == 0 {
		c.Usage()
		return nil, fmt.Errorf("%w: give one or more files or directories", errUsage)
	}
	return c.Args(), nil
}

// serverFlag adds -server, which lookup and submit need.
func (c command) serverFlag() *string {
	return c.String("server", "", "the flac-hash server's URL, such as https://flac-hash.example.org; there is no public server yet")
}

// newClient returns a client for the server URL s, which must be set.
func newClient(s string, stderr io.Writer) (*api.Client, error) {
	if s == "" {
		return nil, fmt.Errorf("%w: set -server or %s to the flac-hash server's URL; there is no default, because no public server exists yet", errUsage, envName("server"))
	}
	base, err := api.ParseBase(s)
	if err != nil {
		return nil, fmt.Errorf("%w: -server: %w", errUsage, err)
	}
	return &api.Client{
		Base:      base,
		UserAgent: userAgent(),
		HTTP:      &http.Client{Timeout: 2 * time.Minute},
		OnRateLimit: func(wait time.Duration) {
			_, _ = fmt.Fprintf(stderr, "flac-hash: the server is rate limiting; waiting %v and trying again\n", wait)
		},
	}, nil
}

// readKey returns the API key from the file at path, or else from
// FLAC_HASH_API_KEY, or "" when neither is set.
func readKey(path string, getenv func(string) string) (string, error) {
	if path == "" {
		return strings.TrimSpace(getenv("FLAC_HASH_API_KEY")), nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("reading the API key: %w", err)
	}
	key := strings.TrimSpace(string(b))
	if key == "" {
		return "", fmt.Errorf("the API key file %s is empty", path)
	}
	return key, nil
}

func defaultCacheDir() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "flac-hash", "musicbrainz")
}

func newMusicBrainz(base, cacheDir string) *musicbrainz.Client {
	return &musicbrainz.Client{
		BaseURL:   base,
		UserAgent: userAgent(),
		CacheDir:  cacheDir,
		CacheFor:  30 * 24 * time.Hour,
		Interval:  time.Second,
		HTTP:      &http.Client{Timeout: 30 * time.Second},
	}
}
