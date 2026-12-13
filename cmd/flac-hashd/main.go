package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/musicbrainz"
	"github.com/CodeWithMa/flac-hash/internal/server"
	"github.com/CodeWithMa/flac-hash/internal/signup"
	"github.com/CodeWithMa/flac-hash/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

const usage = `usage: flac-hashd <command> [flags]

commands:
  serve                      serve the HTTP API
  migrate                    apply pending database migrations
  submitter create -name N   add a submitter and print its API key once
  submitter disable ID       stop a submitter's key and claims from counting
  submitter purge ID         delete a disabled submitter's claims
  healthcheck                exit 0 if the server listening on -listen on
                             this machine answers GET /healthz with 200

Every flag can also be set by an environment variable: FLAC_HASHD_ and the
flag name in upper case with - as _, such as FLAC_HASHD_DATABASE_URL. A flag
on the command line wins. Run flac-hashd <command> -h for its flags.
`

var errUsage = errors.New("usage")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	switch {
	case errors.Is(err, flag.ErrHelp):
	case errors.Is(err, errUsage):
		_, _ = fmt.Fprintln(os.Stderr, "flac-hashd:", err)
		os.Exit(2)
	case err != nil:
		_, _ = fmt.Fprintln(os.Stderr, "flac-hashd:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return fmt.Errorf("%w: no command", errUsage)
	}
	cmd, args := args[0], args[1:]
	if cmd == "submitter" {
		if len(args) == 0 {
			_, _ = fmt.Fprint(stderr, usage)
			return fmt.Errorf("%w: submitter needs create, disable or purge", errUsage)
		}
		cmd, args = cmd+" "+args[0], args[1:]
	}
	switch cmd {
	case "serve":
		return serve(ctx, args, getenv, stderr)
	case "migrate":
		return migrate(ctx, args, getenv, stdout, stderr)
	case "submitter create":
		return createSubmitter(ctx, args, getenv, stdout, stderr)
	case "submitter disable":
		return disableSubmitter(ctx, args, getenv, stdout, stderr)
	case "submitter purge":
		return purgeSubmitter(ctx, args, getenv, stdout, stderr)
	case "healthcheck":
		return healthcheck(ctx, args, getenv, stdout, stderr)
	case "help", "-h", "-help", "--help":
		_, _ = fmt.Fprint(stdout, usage)
		return nil
	}
	_, _ = fmt.Fprint(stderr, usage)
	return fmt.Errorf("%w: unknown command %q", errUsage, cmd)
}

type command struct {
	*flag.FlagSet
}

func newCommand(name string, stderr io.Writer) command {
	fs := flag.NewFlagSet("flac-hashd "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return command{fs}
}

type dbCommand struct {
	command
	databaseURL *string
}

func newDBCommand(name string, stderr io.Writer) dbCommand {
	c := newCommand(name, stderr)
	return dbCommand{c, c.String("database-url", "", "Postgres connection URL")}
}

func envName(flagName string) string {
	return "FLAC_HASHD_" + strings.ToUpper(strings.ReplaceAll(flagName, "-", "_"))
}

func (c command) parse(args []string, getenv func(string) string) ([]string, error) {
	c.Usage = func() {
		_, _ = fmt.Fprintf(c.Output(), "usage of %s:\n", c.Name())
		c.VisitAll(func(f *flag.Flag) {
			_, _ = fmt.Fprintf(c.Output(), "  -%s (env %s, default %q)\n    \t%s\n", f.Name, envName(f.Name), f.DefValue, f.Usage)
		})
	}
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
	return c.Args(), nil
}

func (c dbCommand) parse(args []string, getenv func(string) string) ([]string, error) {
	rest, err := c.command.parse(args, getenv)
	if err != nil {
		return nil, err
	}
	if *c.databaseURL == "" {
		return nil, fmt.Errorf("%w: set -database-url or %s", errUsage, envName("database-url"))
	}
	return rest, nil
}

func (c dbCommand) connect(ctx context.Context) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(ctx, *c.databaseURL)
	if err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("database: %w", err)
	}
	return pool, nil
}

const (
	defaultLookupRate  = 200
	defaultLookupBurst = 2000
	defaultSubmitRate  = 100
	defaultSubmitBurst = 2000
	defaultSignupRate  = 5
	defaultSignupBurst = 5
	minSignupSecret    = 32
	userAgent          = "flac-hashd ( https://github.com/CodeWithMa/flac-hash )"
)

func serve(ctx context.Context, args []string, getenv func(string) string, stderr io.Writer) error {
	c := newDBCommand("serve", stderr)
	listen := c.String("listen", ":8080", "address to listen on")
	requireKey := c.Bool("require-key", true, "require an API key to submit; when false, submissions without one are credited to a built-in anonymous submitter")
	runMigrations := c.Bool("migrate", true, "apply pending migrations at startup")
	lookupRate := c.Float64("lookup-rate", defaultLookupRate, "lookup items per second per client address; 0 for no limit")
	lookupBurst := c.Float64("lookup-burst", defaultLookupBurst, "lookup items a client address may send at once")
	submitRate := c.Float64("submit-rate", defaultSubmitRate, "submitted tracks per second per API key, or per client address without one; 0 for no limit")
	submitBurst := c.Float64("submit-burst", defaultSubmitBurst, "submitted tracks an API key may send at once")
	clientIPHeader := c.String("client-ip-header", "", "trust this header, such as X-Forwarded-For, for the client address: its last entry, as a reverse proxy appends it; only set it behind a proxy that sets the header")
	lookupTimeout := c.Duration("lookup-timeout", store.DefaultLookupTimeout, "longest a lookup may run in the database")
	shutdownTimeout := c.Duration("shutdown-timeout", 30*time.Second, "longest to wait for requests in flight on SIGINT or SIGTERM")
	publicURL := c.String("public-url", "", "the URL that browsers reach this server at, such as https://example.org; sign-up needs it")
	musicbrainzURL := c.String("musicbrainz-url", musicbrainz.DefaultBaseURL, "the MusicBrainz server that signs people up")
	clientID := c.String("musicbrainz-client-id", "", "the OAuth client ID of this server's MusicBrainz application; sign-up needs it")
	clientSecret := c.String("musicbrainz-client-secret", "", "the OAuth client secret of this server's MusicBrainz application; sign-up needs it; prefer the environment variable")
	signupSecret := c.String("signup-secret", "", fmt.Sprintf("at least %d random characters that key the hash of each MusicBrainz user ID; sign-up needs it; prefer the environment variable", minSignupSecret))
	signupRate := c.Float64("signup-rate", defaultSignupRate, "sign-ups per hour per client address; 0 for no limit")
	signupBurst := c.Float64("signup-burst", defaultSignupBurst, "sign-ups a client address may make at once")
	if _, err := c.parse(args, getenv); err != nil {
		return err
	}
	lookup := server.Limit{Rate: *lookupRate, Burst: *lookupBurst}
	submit := server.Limit{Rate: *submitRate, Burst: *submitBurst}
	signupLimit := server.Limit{Rate: *signupRate / 3600, Burst: *signupBurst}
	for _, l := range []struct {
		name  string
		limit server.Limit
		most  int
	}{{"lookup", lookup, store.MaxLookupItems}, {"submit", submit, store.MaxGroupSize}, {"signup", signupLimit, 1}} {
		if l.limit.Rate < 0 {
			return fmt.Errorf("%w: -%s-rate must not be negative", errUsage, l.name)
		}
		if l.limit.Rate > 0 && l.limit.Burst < float64(l.most) {
			return fmt.Errorf("%w: -%s-burst must be at least %d, the largest request", errUsage, l.name, l.most)
		}
	}
	signupOn, err := signupEnabled(*clientID, *clientSecret, *signupSecret, *publicURL, *requireKey)
	if err != nil {
		return err
	}

	logger := slog.New(slog.NewJSONHandler(stderr, nil))
	pool, err := c.connect(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	if *runMigrations {
		if err := store.Migrate(ctx, pool); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}
	st := store.New(pool, store.Options{LookupTimeout: *lookupTimeout})
	cfg := server.Config{
		Store:          st,
		Ping:           pool.Ping,
		RequireKey:     *requireKey,
		Lookup:         lookup,
		Submit:         submit,
		ClientIPHeader: *clientIPHeader,
		Logger:         logger,
	}
	if !*requireKey {
		if cfg.Anonymous, err = st.AnonymousSubmitter(ctx); err != nil {
			return err
		}
	}
	if signupOn {
		cfg.Signup = signup.New(signup.Config{
			ClientID:       *clientID,
			ClientSecret:   *clientSecret,
			Secret:         *signupSecret,
			PublicURL:      strings.TrimSuffix(*publicURL, "/"),
			MusicBrainzURL: strings.TrimSuffix(*musicbrainzURL, "/"),
			Store:          st,
			HTTP:           &http.Client{Timeout: 10 * time.Second},
			Logger:         logger,
			UserAgent:      userAgent,
		})
		cfg.SignupLimit = signupLimit
	}

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           server.New(cfg),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	logger.Info("listening", "addr", ln.Addr().String(), "require_key", *requireKey, "signup", signupOn)

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), *shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	logger.Info("stopped")
	return nil
}

func signupEnabled(clientID, clientSecret, secret, publicURL string, requireKey bool) (bool, error) {
	settings := []struct{ flag, value string }{
		{"musicbrainz-client-id", clientID},
		{"musicbrainz-client-secret", clientSecret},
		{"signup-secret", secret},
		{"public-url", publicURL},
	}
	var set, missing []string
	for _, s := range settings {
		if s.value == "" {
			missing = append(missing, "-"+s.flag)
		} else {
			set = append(set, "-"+s.flag)
		}
	}
	switch {
	case len(set) == 0:
		return false, nil
	case len(missing) > 0:
		return false, fmt.Errorf("%w: sign-up needs %s too, or none of %s", errUsage, strings.Join(missing, ", "), strings.Join(set, ", "))
	case !requireKey:
		return false, fmt.Errorf("%w: sign-up hands out API keys, so it needs -require-key", errUsage)
	case len(secret) < minSignupSecret:
		return false, fmt.Errorf("%w: -signup-secret must be at least %d characters", errUsage, minSignupSecret)
	}
	u, err := url.Parse(publicURL)
	if err != nil || !secureOrigin(u) || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return false, fmt.Errorf("%w: -public-url must be an https URL with no path, such as https://example.org, or http on localhost", errUsage)
	}
	return true, nil
}

func secureOrigin(u *url.URL) bool {
	switch {
	case u.Host == "":
		return false
	case u.Scheme == "https":
		return true
	case u.Scheme != "http":
		return false
	case u.Hostname() == "localhost":
		return true
	}
	ip, err := netip.ParseAddr(u.Hostname())
	return err == nil && ip.IsLoopback()
}

func healthcheck(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	c := newCommand("healthcheck", stderr)
	listen := c.String("listen", ":8080", "the address serve listens on")
	if _, err := c.parse(args, getenv); err != nil {
		return err
	}
	host, port, err := net.SplitHostPort(*listen)
	if err != nil {
		return fmt.Errorf("%w: -listen: %w", errUsage, err)
	}
	if ip, err := netip.ParseAddr(host); host == "" || (err == nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	url := "http://" + net.JoinHostPort(host, port) + "/healthz"
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", url, resp.Status)
	}
	_, err = fmt.Fprintln(stdout, "ok")
	return err
}

func migrate(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	c := newDBCommand("migrate", stderr)
	if _, err := c.parse(args, getenv); err != nil {
		return err
	}
	pool, err := c.connect(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := store.Migrate(ctx, pool); err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, "migrations applied")
	return err
}

func createSubmitter(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	c := newDBCommand("submitter create", stderr)
	name := c.String("name", "", "the submitter's name, for operators only")
	if _, err := c.parse(args, getenv); err != nil {
		return err
	}
	if *name == "" {
		return fmt.Errorf("%w: -name is required", errUsage)
	}
	pool, err := c.connect(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	id, key, err := store.New(pool, store.Options{}).CreateSubmitter(ctx, *name)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stderr, "created submitter %d; its API key follows on stdout and is not shown again\n", id)
	if _, err := fmt.Fprintln(stdout, key); err != nil {
		return fmt.Errorf("printing the key of submitter %d failed, so disable it and create another: %w", id, err)
	}
	return nil
}

func submitterCommand(ctx context.Context, name string, args []string, getenv func(string) string, stderr io.Writer) (*store.Store, store.SubmitterID, func(), error) {
	c := newDBCommand("submitter "+name, stderr)
	rest, err := c.parse(args, getenv)
	if err != nil {
		return nil, 0, nil, err
	}
	if len(rest) != 1 {
		return nil, 0, nil, fmt.Errorf("%w: submitter %s takes one submitter ID", errUsage, name)
	}
	id, err := strconv.ParseInt(rest[0], 10, 64)
	if err != nil || id <= 0 {
		return nil, 0, nil, fmt.Errorf("%w: %q is not a submitter ID", errUsage, rest[0])
	}
	pool, err := c.connect(ctx)
	if err != nil {
		return nil, 0, nil, err
	}
	return store.New(pool, store.Options{}), store.SubmitterID(id), pool.Close, nil
}

func disableSubmitter(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	st, id, done, err := submitterCommand(ctx, "disable", args, getenv, stderr)
	if err != nil {
		return err
	}
	defer done()
	if err := st.DisableSubmitter(ctx, id); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "disabled submitter %d\n", id)
	return err
}

func purgeSubmitter(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	st, id, done, err := submitterCommand(ctx, "purge", args, getenv, stderr)
	if err != nil {
		return err
	}
	defer done()
	n, err := st.PurgeClaims(ctx, id)
	if errors.Is(err, store.ErrNotDisabled) {
		return fmt.Errorf("submitter %d is not disabled; run submitter disable %d first", id, id)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "purged %d claims of submitter %d\n", n, id)
	return err
}
