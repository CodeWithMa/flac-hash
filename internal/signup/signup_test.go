package signup_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/pgtest"
	"github.com/CodeWithMa/flac-hash/internal/server"
	"github.com/CodeWithMa/flac-hash/internal/signup"
	"github.com/CodeWithMa/flac-hash/internal/store"
)

const (
	publicURL    = "https://flac-hash.example"
	clientID     = "client-id"
	clientSecret = "client-secret"
)

type grant struct {
	user                   int64
	challenge, redirectURI string
}

type fakeMusicBrainz struct {
	t   *testing.T
	srv *httptest.Server

	mu             sync.Mutex
	grants         map[string]grant
	live           map[string]int64
	issued         []string
	tokenRequests  int
	failRevoke     bool
	idAsString     bool
	revokeRequests int
}

func newFakeMusicBrainz(t *testing.T) *fakeMusicBrainz {
	f := &fakeMusicBrainz{t: t, grants: map[string]grant{}, live: map[string]int64{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /oauth2/token", f.token)
	mux.HandleFunc("GET /oauth2/userinfo", f.userinfo)
	mux.HandleFunc("POST /oauth2/revoke", f.revoke)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeMusicBrainz) mint(prefix string) string {
	s := fmt.Sprintf("%s-%d-%d", prefix, len(f.issued), time.Now().UnixNano())
	f.issued = append(f.issued, s)
	return s
}

func (f *fakeMusicBrainz) authorize(location string, user int64) string {
	f.t.Helper()
	u, err := url.Parse(location)
	if err != nil {
		f.t.Fatal(err)
	}
	q := u.Query()
	if got := u.Scheme + "://" + u.Host + u.Path; got != f.srv.URL+"/oauth2/authorize" {
		f.t.Fatalf("sent to %s, want the authorize endpoint", got)
	}
	for k, want := range map[string]string{
		"response_type":         "code",
		"client_id":             clientID,
		"redirect_uri":          publicURL + "/signup/callback",
		"scope":                 "profile",
		"access_type":           "online",
		"code_challenge_method": "S256",
	} {
		if q.Get(k) != want {
			f.t.Fatalf("authorize %s = %q, want %q", k, q.Get(k), want)
		}
	}
	if q.Get("state") == "" || q.Get("code_challenge") == "" {
		f.t.Fatalf("authorize without state or code_challenge: %s", location)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	code := f.mint("code")
	f.grants[code] = grant{user, q.Get("code_challenge"), q.Get("redirect_uri")}
	return callbackPath(url.Values{"code": {code}, "state": {q.Get("state")}})
}

func callbackPath(q url.Values) string { return "/signup/callback?" + q.Encode() }

func clientAuthenticated(r *http.Request) bool {
	id, secret, ok := r.BasicAuth()
	if !ok {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	return id == clientID && secret == clientSecret
}

func oauthError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func (f *fakeMusicBrainz) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokenRequests++
	if !clientAuthenticated(r) {
		oauthError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	g, ok := f.grants[r.PostForm.Get("code")]
	delete(f.grants, r.PostForm.Get("code"))
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if !ok || r.PostForm.Get("grant_type") != "authorization_code" ||
		r.PostForm.Get("redirect_uri") != g.redirectURI ||
		base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	token := f.mint("token")
	f.live[token] = g.user
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": token, "token_type": "Bearer", "expires_in": 3600})
}

func (f *fakeMusicBrainz) userinfo(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	user, ok := f.live[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	if !ok {
		oauthError(w, http.StatusUnauthorized, "invalid_token")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	var id any = user
	if f.idAsString {
		id = strconv.FormatInt(user, 10)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"sub": fmt.Sprintf("user%d", user), "metabrainz_user_id": id})
}

func (f *fakeMusicBrainz) revoke(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revokeRequests++
	if f.failRevoke {
		oauthError(w, http.StatusInternalServerError, "server_error")
		return
	}
	if !clientAuthenticated(r) {
		oauthError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	delete(f.live, r.PostForm.Get("token"))
}

func (f *fakeMusicBrainz) liveTokens() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.live)
}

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

type harness struct {
	t     *testing.T
	mb    *fakeMusicBrainz
	store *store.Store
	h     http.Handler
	logs  *syncBuffer
	now   time.Time
	peer  string
}

func newHarness(t *testing.T, configure ...func(*signup.Config, *server.Config)) *harness {
	t.Helper()
	pool := pgtest.NewPool(t)
	if err := store.Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	h := &harness{
		t:     t,
		mb:    newFakeMusicBrainz(t),
		store: store.New(pool, store.Options{}),
		logs:  &syncBuffer{},
		now:   time.Now(),
		peer:  "198.51.100.7:40000",
	}
	logger := slog.New(slog.NewJSONHandler(h.logs, nil))
	sc := signup.Config{
		ClientID:       clientID,
		ClientSecret:   clientSecret,
		Secret:         "signup-secret-signup-secret-signup-secret",
		PublicURL:      publicURL,
		MusicBrainzURL: h.mb.srv.URL,
		Store:          h.store,
		HTTP:           h.mb.srv.Client(),
		Logger:         logger,
		UserAgent:      "flac-hashd-test",
		Now:            func() time.Time { return h.now },
	}
	cfg := server.Config{Store: h.store, Ping: pool.Ping, RequireKey: true, Logger: logger}
	for _, c := range configure {
		c(&sc, &cfg)
	}
	cfg.Signup = signup.New(sc)
	h.h = server.New(cfg)
	return h
}

func (h *harness) do(method, target string, cookies []*http.Cookie, headers ...string) *httptest.ResponseRecorder {
	h.t.Helper()
	r := httptest.NewRequest(method, target, nil)
	r.RemoteAddr = h.peer
	for _, c := range cookies {
		r.AddCookie(c)
	}
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.h.ServeHTTP(w, r)
	if strings.HasPrefix(target, "/signup") {
		wantPrivate(h.t, w)
	}
	return w
}

func wantPrivate(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control %q, want no-store", got)
	}
	if got := w.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy %q, want no-referrer", got)
	}
}

type flow struct {
	location string
	cookies  []*http.Cookie
}

func (h *harness) start() flow {
	h.t.Helper()
	w := h.do("POST", "/signup", nil)
	if w.Code != http.StatusSeeOther {
		h.t.Fatalf("POST /signup: %d %s", w.Code, w.Body)
	}
	cookies := w.Result().Cookies()
	for _, c := range cookies {
		if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.MaxAge != 600 {
			h.t.Errorf("state cookie %+v, want HttpOnly, Secure, SameSite=Lax and 10 minutes", c)
		}
	}
	return flow{w.Header().Get("Location"), cookies}
}

func (h *harness) signIn(user int64) *httptest.ResponseRecorder {
	h.t.Helper()
	f := h.start()
	return h.do("GET", h.mb.authorize(f.location, user), f.cookies)
}

var keyPattern = regexp.MustCompile(`export FLAC_HASH_API_KEY=([A-Za-z0-9_-]+)`)

func keyOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("sign-in: %d %s", w.Code, w.Body)
	}
	m := keyPattern.FindStringSubmatch(w.Body.String())
	if m == nil {
		t.Fatalf("no key on the page:\n%s", w.Body)
	}
	return m[1]
}

func wantRefused(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Errorf("status %d, want %d; body %s", w.Code, status, w.Body)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type %q, want an HTML page", ct)
	}
	if strings.Contains(w.Body.String(), "FLAC_HASH_API_KEY") {
		t.Errorf("a refused sign-in shows a key:\n%s", w.Body)
	}
}

func (h *harness) submit(key, label string) int {
	h.t.Helper()
	sum := sha256.Sum256([]byte(label))
	body := fmt.Sprintf(`{"tracks":[{"md5":%q,"sample_rate":44100,"bits_per_sample":16,"channels":2,"total_samples":1000,"recording_mbid":"8f3471b5-7e6a-48da-86a9-c1c07a0f47ae"}]}`, hex.EncodeToString(sum[:16]))
	r := httptest.NewRequest("POST", "/v1/submissions", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	h.h.ServeHTTP(w, r)
	return w.Code
}

func TestSignUpPageSaysWhatIsStored(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	w := h.do("GET", "/signup", nil)
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("GET /signup: %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	for _, want := range []string{`<form method="post" action="/signup">`, "Sign in with MusicBrainz", "keyed hash of your MusicBrainz user ID", "replaces it"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("sign-up page lacks %q:\n%s", want, w.Body)
		}
	}
}

func TestFirstSignInGivesAKeyThatSubmits(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	w := h.signIn(7740391)
	key := keyOf(t, w)
	if !strings.Contains(w.Body.String(), "export FLAC_HASH_SERVER="+publicURL) || !strings.Contains(w.Body.String(), "-api-key-file") {
		t.Errorf("key page lacks the server or the -api-key-file alternative:\n%s", w.Body)
	}
	if got := h.submit(key, "a"); got != http.StatusCreated {
		t.Errorf("submitting with the new key: %d, want 201", got)
	}
	if n := h.mb.liveTokens(); n != 0 {
		t.Errorf("%d MusicBrainz tokens left unrevoked", n)
	}

	logs := h.logs.String()
	h.mb.mu.Lock()
	secrets := append([]string{key, clientSecret, "7740391"}, h.mb.issued...)
	h.mb.mu.Unlock()
	for _, s := range secrets {
		if strings.Contains(logs, s) {
			t.Errorf("logs hold %q:\n%s", s, logs)
		}
	}
}

func TestSignInAgainRotatesTheKey(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	first := keyOf(t, h.signIn(42))
	if got := h.submit(first, "a"); got != http.StatusCreated {
		t.Fatalf("submitting with the first key: %d", got)
	}
	second := keyOf(t, h.signIn(42))
	if second == first {
		t.Fatal("signing in again kept the key")
	}
	if got := h.submit(first, "b"); got != http.StatusUnauthorized {
		t.Errorf("the replaced key: %d, want 401", got)
	}
	if got := h.submit(second, "a"); got != http.StatusOK {
		t.Errorf("resubmitting with the new key: %d, want 200 because it is the same submitter", got)
	}
	other := keyOf(t, h.signIn(43))
	if got := h.submit(other, "a"); got != http.StatusCreated {
		t.Errorf("another MusicBrainz account submitting the group: %d, want 201 because it is another submitter", got)
	}
}

func TestDisabledAccountGetsNoKey(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	key := keyOf(t, h.signIn(42))
	id, err := h.store.Authenticate(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.DisableSubmitter(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, h.signIn(42), http.StatusForbidden)
	if n := h.mb.liveTokens(); n != 0 {
		t.Errorf("%d MusicBrainz tokens left unrevoked", n)
	}
}

func TestStateMustMatchAFreshCookie(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	tampered := func(cs []*http.Cookie) []*http.Cookie {
		c := *cs[0]
		c.Value = "x" + c.Value[1:]
		return []*http.Cookie{&c}
	}
	for name, try := range map[string]func() *httptest.ResponseRecorder{
		"no cookie": func() *httptest.ResponseRecorder {
			return h.do("GET", h.mb.authorize(h.start().location, 42), nil)
		},
		"tampered cookie": func() *httptest.ResponseRecorder {
			f := h.start()
			return h.do("GET", h.mb.authorize(f.location, 42), tampered(f.cookies))
		},
		"another sign-in's cookie": func() *httptest.ResponseRecorder {
			f, g := h.start(), h.start()
			return h.do("GET", h.mb.authorize(f.location, 42), g.cookies)
		},
		"expired": func() *httptest.ResponseRecorder {
			f := h.start()
			cb := h.mb.authorize(f.location, 42)
			h.now = h.now.Add(signup.StateLifetime + time.Second)
			return h.do("GET", cb, f.cookies)
		},
	} {
		wantRefused(t, try(), http.StatusBadRequest)
		if h.mb.tokenRequests != 0 {
			t.Fatalf("%s: the code was exchanged", name)
		}
	}
}

func TestCodeFromAnotherSignInFailsPKCE(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	victim, attacker := h.start(), h.start()
	stolen, _ := url.Parse(h.mb.authorize(victim.location, 42))
	attackerState, _ := url.Parse(attacker.location)
	cb := callbackPath(url.Values{"code": {stolen.Query().Get("code")}, "state": {attackerState.Query().Get("state")}})
	wantRefused(t, h.do("GET", cb, attacker.cookies), http.StatusBadGateway)
	if h.mb.tokenRequests != 1 {
		t.Errorf("%d token requests, want 1", h.mb.tokenRequests)
	}
}

func TestWrongClientSecretGetsNoKey(t *testing.T) {
	t.Parallel()
	h := newHarness(t, func(c *signup.Config, _ *server.Config) { c.ClientSecret = "wrong" })
	wantRefused(t, h.signIn(42), http.StatusBadGateway)
}

func TestDeniedConsentGetsNoKey(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	f := h.start()
	u, _ := url.Parse(f.location)
	cb := callbackPath(url.Values{"error": {"access_denied"}, "state": {u.Query().Get("state")}})
	wantRefused(t, h.do("GET", cb, f.cookies), http.StatusForbidden)
	if h.mb.tokenRequests != 0 {
		t.Error("a denied sign-in exchanged a code")
	}
}

func TestRevokeFailureStillShowsTheKey(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.mb.failRevoke = true
	key := keyOf(t, h.signIn(42))
	if got := h.submit(key, "a"); got != http.StatusCreated {
		t.Errorf("submitting with the key: %d, want 201", got)
	}
	if h.mb.revokeRequests != 1 {
		t.Errorf("%d revoke requests, want 1", h.mb.revokeRequests)
	}
	if !strings.Contains(h.logs.String(), `"level":"WARN","msg":"revoking the MusicBrainz token failed"`) {
		t.Errorf("no warning about the failed revoke:\n%s", h.logs)
	}
}

func TestUserIDAsJSONStringIsTheSameAccount(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	first := keyOf(t, h.signIn(42))
	h.mb.idAsString = true
	second := keyOf(t, h.signIn(42))
	if got := h.submit(first, "a"); got != http.StatusUnauthorized {
		t.Errorf("first key after signing in again with a string ID: %d, want 401", got)
	}
	if got := h.submit(second, "a"); got != http.StatusCreated {
		t.Errorf("second key: %d, want 201", got)
	}
}

func TestCrossSiteStartIsRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, headers := range [][]string{
		{"Sec-Fetch-Site", "cross-site"},
		{"Origin", "https://evil.example"},
	} {
		w := h.do("POST", "/signup", nil, headers...)
		if w.Code != http.StatusForbidden || len(w.Result().Cookies()) != 0 {
			t.Errorf("POST /signup with %v: %d, %d cookies; want 403 and none", headers, w.Code, len(w.Result().Cookies()))
		}
	}
	if w := h.do("POST", "/signup", nil, "Sec-Fetch-Site", "same-origin"); w.Code != http.StatusSeeOther {
		t.Errorf("same-origin POST /signup: %d, want 303", w.Code)
	}
}

func TestSignInsAreRateLimitedPerAddress(t *testing.T) {
	t.Parallel()
	h := newHarness(t, func(_ *signup.Config, c *server.Config) {
		c.SignupLimit = server.Limit{Rate: 5.0 / 3600, Burst: 2}
	})
	keyOf(t, h.signIn(42))
	keyOf(t, h.signIn(43))
	w := h.signIn(44)
	wantRefused(t, w, http.StatusTooManyRequests)
	if w.Header().Get("Retry-After") == "" {
		t.Error("429 without Retry-After")
	}
	if wait := h.do("GET", "/signup", nil); wait.Code != http.StatusOK {
		t.Errorf("the sign-up page itself is limited: %d", wait.Code)
	}
	h.peer = "203.0.113.9:1234"
	keyOf(t, h.signIn(44))
}
