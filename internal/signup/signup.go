package signup

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/store"
)

const (
	Path          = "/signup"
	CallbackPath  = "/signup/callback"
	StateLifetime = 10 * time.Minute

	cookieName       = "flac_hash_signup"
	maxUpstreamBody  = 1 << 20
	upstreamDeadline = 15 * time.Second
	revokeDeadline   = 5 * time.Second
)

type Store interface {
	SignUp(ctx context.Context, musicbrainzKey [32]byte) (store.SubmitterID, string, error)
}

type Config struct {
	ClientID       string
	ClientSecret   string
	Secret         string
	PublicURL      string
	MusicBrainzURL string
	Store          Store
	HTTP           *http.Client
	Logger         *slog.Logger
	UserAgent      string
	Now            func() time.Time
}

type Handler struct {
	Config
	cookieKey [32]byte
	mux       *http.ServeMux
	sameSite  *http.CrossOriginProtection
}

func New(cfg Config) *Handler {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	h := &Handler{Config: cfg, mux: http.NewServeMux(), sameSite: http.NewCrossOriginProtection()}
	_, _ = rand.Read(h.cookieKey[:])
	h.mux.HandleFunc("GET "+Path, h.page)
	h.mux.HandleFunc("POST "+Path, h.start)
	h.mux.HandleFunc("GET "+CallbackPath, h.callback)
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	private(w)
	h.mux.ServeHTTP(w, r)
}

func (h *Handler) RateLimited(w http.ResponseWriter) {
	private(w)
	fail(w, rateLimited)
}

func private(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

func (h *Handler) page(w http.ResponseWriter, _ *http.Request) {
	render(w, http.StatusOK, "start", nil)
}

type pending struct {
	state, verifier string
	expires         time.Time
}

func (h *Handler) start(w http.ResponseWriter, r *http.Request) {
	if h.sameSite.Check(r) != nil {
		fail(w, crossSite)
		return
	}
	p := pending{state: randomString(16), verifier: randomString(32), expires: h.Now().Add(StateLifetime)}
	http.SetCookie(w, h.cookie(h.seal(p), int(StateLifetime.Seconds())))
	challenge := sha256.Sum256([]byte(p.verifier))
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {h.ClientID},
		"redirect_uri":          {h.redirectURI()},
		"scope":                 {"profile"},
		"state":                 {p.state},
		"access_type":           {"online"},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
	}
	http.Redirect(w, r, h.MusicBrainzURL+"/oauth2/authorize?"+q.Encode(), http.StatusSeeOther)
}

func (h *Handler) callback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p, ok := h.open(r)
	http.SetCookie(w, h.cookie("", -1))
	switch {
	case !ok || !hmac.Equal([]byte(q.Get("state")), []byte(p.state)):
		fail(w, badState)
		return
	case q.Get("error") == "access_denied":
		fail(w, denied)
		return
	case q.Get("error") != "" || q.Get("code") == "":
		fail(w, upstreamFailed)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), upstreamDeadline)
	defer cancel()
	user, err := h.identify(ctx, q.Get("code"), p.verifier)
	if err != nil {
		h.Logger.Warn("signing in with MusicBrainz failed", "error", err)
		fail(w, upstreamFailed)
		return
	}
	_, key, err := h.Store.SignUp(ctx, h.musicbrainzKey(user))
	switch {
	case errors.Is(err, store.ErrDisabled):
		fail(w, disabled)
		return
	case err != nil:
		h.Logger.Error("sign-up failed", "error", err)
		fail(w, internalFailed)
		return
	}
	render(w, http.StatusOK, "key", keyPage{Key: key, Server: h.PublicURL})
}

func (h *Handler) redirectURI() string { return h.PublicURL + CallbackPath }

func (h *Handler) cookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     cookieName,
		Value:    value,
		Path:     Path,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	}
}

func (h *Handler) seal(p pending) string {
	payload := strings.Join([]string{p.state, p.verifier, strconv.FormatInt(p.expires.Unix(), 10)}, ".")
	return payload + "." + h.mac(payload)
}

func (h *Handler) open(r *http.Request) (pending, bool) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return pending{}, false
	}
	parts := strings.Split(c.Value, ".")
	if len(parts) != 4 {
		return pending{}, false
	}
	payload := strings.Join(parts[:3], ".")
	if !hmac.Equal([]byte(parts[3]), []byte(h.mac(payload))) {
		return pending{}, false
	}
	expires, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || !h.Now().Before(time.Unix(expires, 0)) {
		return pending{}, false
	}
	return pending{state: parts[0], verifier: parts[1], expires: time.Unix(expires, 0)}, true
}

func (h *Handler) mac(payload string) string {
	m := hmac.New(sha256.New, h.cookieKey[:])
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

type userID int64

func (id *userID) UnmarshalJSON(b []byte) error {
	if len(b) >= 2 && b[0] == '"' && b[len(b)-1] == '"' {
		b = b[1 : len(b)-1]
	}
	n, err := strconv.ParseInt(string(b), 10, 64)
	if err != nil {
		return errors.New("metabrainz_user_id is not a whole number")
	}
	*id = userID(n)
	return nil
}

func (h *Handler) musicbrainzKey(id userID) [32]byte {
	m := hmac.New(sha256.New, []byte(h.Secret))
	m.Write(strconv.AppendInt(nil, int64(id), 10))
	return [32]byte(m.Sum(nil))
}

func (h *Handler) identify(ctx context.Context, code, verifier string) (userID, error) {
	var token struct {
		AccessToken string `json:"access_token"`
	}
	err := h.call(ctx, "/oauth2/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {h.redirectURI()},
		"client_id":     {h.ClientID},
		"client_secret": {h.ClientSecret},
		"code_verifier": {verifier},
	}, "", &token)
	if err != nil {
		return 0, err
	}
	if token.AccessToken == "" {
		return 0, errors.New("/oauth2/token answered without an access token")
	}
	var info struct {
		ID userID `json:"metabrainz_user_id"`
	}
	err = h.call(ctx, "/oauth2/userinfo", nil, token.AccessToken, &info)
	revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeDeadline)
	defer cancel()
	if rerr := h.call(revokeCtx, "/oauth2/revoke", url.Values{
		"token":           {token.AccessToken},
		"token_type_hint": {"access_token"},
		"client_id":       {h.ClientID},
		"client_secret":   {h.ClientSecret},
	}, "", nil); rerr != nil {
		h.Logger.Warn("revoking the MusicBrainz token failed", "error", rerr)
	}
	if err == nil && info.ID <= 0 {
		err = errors.New("/oauth2/userinfo answered without a metabrainz_user_id")
	}
	return info.ID, err
}

func (h *Handler) call(ctx context.Context, path string, form url.Values, bearer string, into any) error {
	method, body := http.MethodGet, io.Reader(nil)
	if form != nil {
		method, body = http.MethodPost, strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, h.MusicBrainzURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", h.UserAgent)
	req.Header.Set("Accept", "application/json")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := h.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", path, resp.Status)
	}
	if into == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxUpstreamBody)).Decode(into); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func randomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
