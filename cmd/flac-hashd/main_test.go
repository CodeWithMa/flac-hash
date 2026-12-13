package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/pgtest"
	"github.com/jackc/pgx/v5"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func noEnv(string) string { return "" }

func runCommand(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err = run(context.Background(), args, noEnv, &out, &errOut)
	return out.String(), errOut.String(), err
}

func mustCommand(t *testing.T, args ...string) (stdout, stderr string) {
	t.Helper()
	stdout, stderr, err := runCommand(t, args...)
	if err != nil {
		t.Fatalf("flac-hashd %s: %v\n%s", strings.Join(args, " "), err, stderr)
	}
	return stdout, stderr
}

type running struct {
	base   string
	logs   *syncBuffer
	stop   context.CancelFunc
	exited chan struct{}
	err    error
}

func startServe(t *testing.T, url string, flags ...string) *running {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{logs: &syncBuffer{}, stop: cancel, exited: make(chan struct{})}
	args := append([]string{"serve", "-database-url", url, "-listen", "127.0.0.1:0"}, flags...)
	go func() {
		r.err = run(ctx, args, noEnv, io.Discard, r.logs)
		close(r.exited)
	}()
	t.Cleanup(func() {
		cancel()
		<-r.exited
	})
	listening := regexp.MustCompile(`"msg":"listening","addr":"([^"]+)"`)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if m := listening.FindStringSubmatch(r.logs.String()); m != nil {
			r.base = "http://" + m[1]
			return r
		}
		select {
		case <-r.exited:
			t.Fatalf("serve exited: %v\n%s", r.err, r.logs)
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatalf("serve did not start:\n%s", r.logs)
	return nil
}

func post(t *testing.T, url, key, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest("POST", url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func md5Of(s string) string {
	h := sha256.Sum256([]byte("md5:" + s))
	return hex.EncodeToString(h[:16])
}

const recording = "8f3471b5-7e6a-48da-86a9-c1c07a0f47ae"

func submission(label string) string {
	return fmt.Sprintf(`{"tracks":[{"md5":%q,"sample_rate":44100,"bits_per_sample":16,"channels":2,"total_samples":1000,"recording_mbid":%q}]}`,
		md5Of(label), recording)
}

func submitters(t *testing.T, base, label string) int {
	t.Helper()
	status, body := get(t, base+"/v1/audio/"+md5Of(label))
	if status != http.StatusOK {
		t.Fatalf("lookup: %d %s", status, body)
	}
	var r struct {
		Matches []struct {
			Associations []struct{ Submitters int } `json:"associations"`
		} `json:"matches"`
	}
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, m := range r.Matches {
		for _, a := range m.Associations {
			n += a.Submitters
		}
	}
	return n
}

func TestOperatorCommandsEndToEnd(t *testing.T) {
	t.Parallel()
	url := pgtest.NewDatabase(t)
	if out, _ := mustCommand(t, "migrate", "-database-url", url); out != "migrations applied\n" {
		t.Fatalf("migrate printed %q", out)
	}
	key, info := mustCommand(t, "submitter", "create", "-database-url", url, "-name", "alice")
	key = strings.TrimSpace(key)
	var id int
	if _, err := fmt.Sscanf(info, "created submitter %d;", &id); err != nil || len(key) < 40 || strings.ContainsAny(key, " \n") {
		t.Fatalf("create printed key %q and %q", key, info)
	}
	other, _ := mustCommand(t, "submitter", "create", "-database-url", url, "-name", "bob")
	other = strings.TrimSpace(other)

	srv := startServe(t, url, "-migrate=false")
	if status, body := post(t, srv.base+"/v1/submissions", key, submission("a")); status != http.StatusCreated {
		t.Fatalf("submit with the new key: %d %s", status, body)
	}
	if status, body := post(t, srv.base+"/v1/submissions", other, submission("a")); status != http.StatusCreated {
		t.Fatalf("submit with the other key: %d %s", status, body)
	}
	if n := submitters(t, srv.base, "a"); n != 2 {
		t.Fatalf("%d submitters before disable, want 2", n)
	}

	if _, _, err := runCommand(t, "submitter", "purge", "-database-url", url, fmt.Sprint(id)); err == nil {
		t.Fatal("purge of an enabled submitter succeeded")
	}
	if out, _ := mustCommand(t, "submitter", "disable", "-database-url", url, fmt.Sprint(id)); out != fmt.Sprintf("disabled submitter %d\n", id) {
		t.Fatalf("disable printed %q", out)
	}
	if status, body := post(t, srv.base+"/v1/submissions", key, submission("b")); status != http.StatusUnauthorized || !strings.Contains(body, `"invalid_api_key"`) {
		t.Fatalf("submit with a disabled key: %d %s", status, body)
	}
	if n := submitters(t, srv.base, "a"); n != 1 {
		t.Fatalf("%d submitters after disable, want 1", n)
	}

	claims := func() int {
		conn, err := pgx.Connect(context.Background(), url)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close(context.Background()) }()
		var n int
		if err := conn.QueryRow(context.Background(), "SELECT count(*) FROM claim WHERE submitter_id = $1", id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := claims(); n != 1 {
		t.Fatalf("%d claims before purge, want 1", n)
	}
	if out, _ := mustCommand(t, "submitter", "purge", "-database-url", url, fmt.Sprint(id)); out != fmt.Sprintf("purged 1 claims of submitter %d\n", id) {
		t.Fatalf("purge printed %q", out)
	}
	if n := claims(); n != 0 {
		t.Fatalf("%d claims after purge, want 0", n)
	}
	if n := submitters(t, srv.base, "a"); n != 1 {
		t.Fatalf("%d submitters after purge, want 1", n)
	}

	if _, _, err := runCommand(t, "submitter", "disable", "-database-url", url, "999999"); err == nil {
		t.Fatal("disabling an unknown submitter succeeded")
	}
}

func TestServeMigratesAndCanRunWithoutKeys(t *testing.T) {
	t.Parallel()
	url := pgtest.NewDatabase(t)
	srv := startServe(t, url, "-require-key=false")
	if status, body := post(t, srv.base+"/v1/submissions", "", submission("a")); status != http.StatusCreated {
		t.Fatalf("anonymous submit: %d %s", status, body)
	}
	if n := submitters(t, srv.base, "a"); n != 1 {
		t.Fatalf("%d submitters, want 1", n)
	}
	if status, body := get(t, srv.base+"/healthz"); status != http.StatusOK {
		t.Fatalf("healthz: %d %s", status, body)
	}
}

const signupSecret = "0123456789abcdef0123456789abcdef"

func signupEnv(secret string) map[string]string {
	return map[string]string{
		"FLAC_HASHD_MUSICBRAINZ_CLIENT_ID":     "id",
		"FLAC_HASHD_MUSICBRAINZ_CLIENT_SECRET": "secret",
		"FLAC_HASHD_SIGNUP_SECRET":             secret,
	}
}

func TestServeOffersSignUpOnlyWhenConfigured(t *testing.T) {
	t.Parallel()
	url := pgtest.NewDatabase(t)
	plain := startServe(t, url)
	if status, _ := get(t, plain.base+"/signup"); status != http.StatusNotFound {
		t.Errorf("GET /signup without sign-up settings: %d, want 404", status)
	}

	srv := startServe(t, url,
		"-musicbrainz-client-id", "id", "-musicbrainz-client-secret", "secret", "-signup-secret", signupSecret,
		"-public-url", "https://flac-hash.example/", "-musicbrainz-url", "http://musicbrainz.invalid")
	if status, body := get(t, srv.base+"/signup"); status != http.StatusOK || !strings.Contains(body, "Sign in with MusicBrainz") {
		t.Fatalf("GET /signup: %d %s", status, body)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Post(srv.base+"/signup", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "http://musicbrainz.invalid/oauth2/authorize?") ||
		!strings.Contains(loc, "redirect_uri=https%3A%2F%2Fflac-hash.example%2Fsignup%2Fcallback&") {
		t.Fatalf("POST /signup: %d to %s", resp.StatusCode, loc)
	}
}

func TestServeWithoutMigrationsFailsLookups(t *testing.T) {
	t.Parallel()
	url := pgtest.NewDatabase(t)
	srv := startServe(t, url, "-migrate=false")
	if status, _ := get(t, srv.base+"/v1/audio/"+md5Of("a")); status != http.StatusInternalServerError {
		t.Fatalf("lookup on an empty database: %d, want 500", status)
	}
}

func TestGracefulShutdownFinishesRequestsInFlight(t *testing.T) {
	t.Parallel()
	url := pgtest.NewDatabase(t)
	srv := startServe(t, url)
	addr := strings.TrimPrefix(srv.base, "http://")

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	body := fmt.Sprintf(`{"items":[{"md5":%q}]}`, md5Of("a"))
	half := len(body) / 2
	if _, err := fmt.Fprintf(conn, "POST /v1/lookup HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body[:half]); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	srv.stop()

	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			break
		}
		_ = c.Close()
		if time.Now().After(deadline) {
			t.Fatal("still accepting connections after shutdown began")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case <-srv.exited:
		t.Fatalf("serve returned %v with a request in flight", srv.err)
	default:
	}

	if _, err := fmt.Fprint(conn, body[half:]); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	reply, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(reply, []byte("HTTP/1.1 200 OK")) || !bytes.Contains(reply, []byte(`"results":[{"matches":[]`)) {
		t.Fatalf("reply to the request in flight:\n%s", reply)
	}
	select {
	case <-srv.exited:
		if srv.err != nil {
			t.Fatalf("serve returned %v", srv.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not return after the last request")
	}
	if !strings.Contains(srv.logs.String(), `"msg":"stopped"`) {
		t.Errorf("no stop logged:\n%s", srv.logs)
	}
}

func TestConfiguration(t *testing.T) {
	t.Parallel()
	url := pgtest.NewDatabase(t)
	env := func(vars map[string]string) func(string) string {
		return func(k string) string { return vars[k] }
	}
	var out, errOut bytes.Buffer
	if err := run(context.Background(), []string{"migrate"}, env(map[string]string{"FLAC_HASHD_DATABASE_URL": url}), &out, &errOut); err != nil {
		t.Fatalf("migrate from the environment: %v %s", err, errOut.String())
	}
	err := run(context.Background(), []string{"migrate", "-database-url", url},
		env(map[string]string{"FLAC_HASHD_DATABASE_URL": "postgres://nowhere.invalid/x"}), &out, &errOut)
	if err != nil {
		t.Fatalf("flag did not override the environment: %v", err)
	}

	for _, c := range []struct {
		args []string
		env  map[string]string
		want string
	}{
		{nil, nil, "no command"},
		{[]string{"frobnicate"}, nil, "unknown command"},
		{[]string{"submitter"}, nil, "submitter needs"},
		{[]string{"migrate"}, nil, "FLAC_HASHD_DATABASE_URL"},
		{[]string{"serve", "-database-url", url, "-lookup-burst", "10"}, nil, "-lookup-burst must be at least 1000"},
		{[]string{"serve", "-database-url", url}, map[string]string{"FLAC_HASHD_SUBMIT_BURST": "999"}, "-submit-burst must be at least 1000"},
		{[]string{"serve", "-database-url", url}, map[string]string{"FLAC_HASHD_REQUIRE_KEY": "maybe"}, "FLAC_HASHD_REQUIRE_KEY"},
		{[]string{"serve", "-database-url", url, "-signup-secret", signupSecret}, nil, "sign-up needs -musicbrainz-client-id, -musicbrainz-client-secret, -public-url too"},
		{[]string{"serve", "-database-url", url}, signupEnv(signupSecret), "sign-up needs -public-url too"},
		{[]string{"serve", "-database-url", url, "-require-key=false", "-public-url", "https://flac-hash.example"}, signupEnv(signupSecret), "needs -require-key"},
		{[]string{"serve", "-database-url", url, "-public-url", "https://flac-hash.example"}, signupEnv("short"), "-signup-secret must be at least 32"},
		{[]string{"serve", "-database-url", url, "-public-url", "https://flac-hash.example/api"}, signupEnv(signupSecret), "-public-url must be"},
		{[]string{"serve", "-database-url", url, "-public-url", "http://flac-hash.example"}, signupEnv(signupSecret), "-public-url must be"},
		{[]string{"serve", "-database-url", url, "-signup-burst", "0"}, nil, "-signup-burst must be at least 1"},
		{[]string{"submitter", "create", "-database-url", url}, nil, "-name is required"},
		{[]string{"submitter", "disable", "-database-url", url, "x"}, nil, "not a submitter ID"},
		{[]string{"submitter", "purge", "-database-url", url}, nil, "takes one submitter ID"},
	} {
		err := run(context.Background(), c.args, env(c.env), io.Discard, io.Discard)
		if !errors.Is(err, errUsage) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("flac-hashd %v: error %v, want a usage error mentioning %q", c.args, err, c.want)
		}
	}
}

func TestHealthcheckAsksTheServerOnListen(t *testing.T) {
	t.Parallel()
	url := pgtest.NewDatabase(t)
	srv := startServe(t, url)
	addr := strings.TrimPrefix(srv.base, "http://")
	stdout, _ := mustCommand(t, "healthcheck", "-listen", addr)
	if stdout != "ok\n" {
		t.Errorf("healthcheck printed %q, want ok", stdout)
	}
	_, port, _ := net.SplitHostPort(addr)
	mustCommand(t, "healthcheck", "-listen", ":"+port)

	srv.stop()
	<-srv.exited
	if _, _, err := runCommand(t, "healthcheck", "-listen", addr); err == nil || errors.Is(err, errUsage) {
		t.Errorf("healthcheck of a stopped server: %v, want a failure", err)
	}
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer down.Close()
	if _, _, err := runCommand(t, "healthcheck", "-listen", strings.TrimPrefix(down.URL, "http://")); err == nil || !strings.Contains(err.Error(), "503") {
		t.Errorf("healthcheck of a server answering 503: %v, want a failure naming 503", err)
	}
	if _, _, err := runCommand(t, "healthcheck", "-listen", "no-port"); !errors.Is(err, errUsage) {
		t.Errorf("healthcheck -listen no-port: %v, want a usage error", err)
	}
}
