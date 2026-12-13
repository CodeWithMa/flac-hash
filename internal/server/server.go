package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/CodeWithMa/flac-hash/internal/api"
	"github.com/CodeWithMa/flac-hash/internal/ratelimit"
	"github.com/CodeWithMa/flac-hash/internal/signup"
	"github.com/CodeWithMa/flac-hash/internal/store"
)

type Limit struct {
	Rate  float64
	Burst float64
}

const MaxClients = 100_000

type Config struct {
	Store      *store.Store
	Ping       func(context.Context) error
	RequireKey bool
	Anonymous  store.SubmitterID
	Lookup     Limit
	Submit     Limit
	// ClientIPHeader, when set, names a header whose last comma-separated
	// address is the client's, as a trusted reverse proxy appends it. When
	// empty, the client is the direct peer.
	ClientIPHeader string
	Logger         *slog.Logger
	Signup         *signup.Handler
	SignupLimit    Limit
}

type route struct {
	method, path string
	handle       func(*server, http.ResponseWriter, *http.Request) error
}

var routes = []route{
	{http.MethodPost, "/v1/lookup", (*server).lookup},
	{http.MethodGet, "/v1/audio/{md5}", (*server).audio},
	{http.MethodPost, "/v1/submissions", (*server).submit},
	{http.MethodGet, "/healthz", (*server).healthz},
}

type server struct {
	Config
	lookupLimiter *ratelimit.Limiter[clientKey]
	submitLimiter *ratelimit.Limiter[clientKey]
	signupLimiter *ratelimit.Limiter[clientKey]
	secret        [32]byte
}

type clientKey [16]byte

func New(cfg Config) http.Handler {
	s := &server{Config: cfg}
	_, _ = rand.Read(s.secret[:])
	if cfg.Lookup.Rate > 0 {
		s.lookupLimiter = ratelimit.New[clientKey](cfg.Lookup.Rate, cfg.Lookup.Burst, MaxClients)
	}
	if cfg.Submit.Rate > 0 {
		s.submitLimiter = ratelimit.New[clientKey](cfg.Submit.Rate, cfg.Submit.Burst, MaxClients)
	}
	if cfg.SignupLimit.Rate > 0 {
		s.signupLimiter = ratelimit.New[clientKey](cfg.SignupLimit.Rate, cfg.SignupLimit.Burst, MaxClients)
	}

	mux := http.NewServeMux()
	methods := map[string][]string{}
	for _, rt := range routes {
		mux.HandleFunc(rt.method+" "+rt.path, s.adapt(rt.handle))
		methods[rt.path] = append(methods[rt.path], rt.method)
	}
	// The mux answers a wrong method or an unknown path in plain text; these
	// answer them with the API's error body instead.
	for path, allowed := range methods {
		if slices.Contains(allowed, http.MethodGet) {
			allowed = append(allowed, http.MethodHead)
		}
		allow := strings.Join(allowed, ", ")
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Allow", allow)
			writeError(w, api.Errorf(http.StatusMethodNotAllowed, api.CodeMethodNotAllowed, "%s is not allowed here; use %s", r.Method, allow))
		})
	}
	if cfg.Signup != nil {
		mux.Handle(signup.Path, cfg.Signup)
		mux.HandleFunc(signup.CallbackPath, s.signupCallback)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, api.Errorf(http.StatusNotFound, api.CodeNotFound, "no such endpoint"))
	})
	return s.logAndRecover(mux)
}

func (s *server) adapt(h func(*server, http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := h(s, w, r)
		var e *api.Error
		switch {
		case err == nil:
		case errors.As(err, &e):
			writeError(w, e)
		case errors.Is(err, store.ErrLookupTimeout):
			writeError(w, api.Errorf(http.StatusServiceUnavailable, api.CodeLookupTimeout, "the lookup took too long; retry with fewer items"))
		default:
			s.Logger.Error("request failed", "route", r.Pattern, "error", err)
			writeError(w, api.Errorf(http.StatusInternalServerError, api.CodeInternal, "internal error"))
		}
	}
}

func (s *server) lookup(w http.ResponseWriter, r *http.Request) error {
	var req api.LookupRequest
	if err := decode(w, r, maxLookupBody, &req); err != nil {
		return err
	}
	queries, err := parseLookup(req)
	if err != nil {
		return err
	}
	if err := s.charge(w, s.lookupLimiter, s.ipKey(r), len(queries)); err != nil {
		return err
	}
	results, lerr := s.Store.Lookup(r.Context(), queries)
	if lerr != nil {
		return lerr
	}
	resp := api.LookupResponse{Results: make([]api.Result, len(results))}
	for i, res := range results {
		resp.Results[i] = newResult(res)
	}
	writeJSON(w, http.StatusOK, resp)
	return nil
}

func (s *server) audio(w http.ResponseWriter, r *http.Request) error {
	m, err := parseMD5(r.PathValue("md5"))
	if err != nil {
		return err
	}
	if err := s.charge(w, s.lookupLimiter, s.ipKey(r), 1); err != nil {
		return err
	}
	results, lerr := s.Store.Lookup(r.Context(), []store.Query{store.QueryMD5(m)})
	if lerr != nil {
		return lerr
	}
	writeJSON(w, http.StatusOK, newResult(results[0]))
	return nil
}

func (s *server) submit(w http.ResponseWriter, r *http.Request) error {
	submitter, key, err := s.authenticate(w, r)
	if err != nil {
		return err
	}
	var req api.SubmissionRequest
	if err := decode(w, r, maxSubmissionBody, &req); err != nil {
		return err
	}
	group, perr := parseSubmission(req)
	if perr != nil {
		return perr
	}
	if err := s.charge(w, s.submitLimiter, key, len(group)); err != nil {
		return err
	}
	res, err := s.Store.Submit(r.Context(), submitter, group)
	if errors.Is(err, store.ErrUnauthorized) {
		return unauthorized(w, api.CodeInvalidAPIKey, "unknown or disabled API key")
	}
	if err != nil {
		return err
	}
	status := http.StatusOK
	if res.Created {
		status = http.StatusCreated
	}
	writeJSON(w, status, api.SubmissionResponse{Created: res.Created, DroppedClaims: res.DroppedClaims})
	return nil
}

func (s *server) authenticate(w http.ResponseWriter, r *http.Request) (store.SubmitterID, clientKey, error) {
	header := r.Header.Get("Authorization")
	if header == "" && !s.RequireKey {
		return s.Anonymous, s.ipKey(r), nil
	}
	if header == "" {
		return 0, clientKey{}, unauthorized(w, api.CodeMissingAPIKey, "submissions need an API key in an Authorization: Bearer header")
	}
	scheme, key, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || key == "" {
		return 0, clientKey{}, unauthorized(w, api.CodeInvalidAPIKey, "the Authorization header must be Bearer followed by an API key")
	}
	id, err := s.Store.Authenticate(r.Context(), key)
	if errors.Is(err, store.ErrUnauthorized) {
		return 0, clientKey{}, unauthorized(w, api.CodeInvalidAPIKey, "unknown or disabled API key")
	}
	if err != nil {
		return 0, clientKey{}, err
	}
	return id, s.hashKey('s', binary.BigEndian.AppendUint64(nil, uint64(id))), nil
}

func unauthorized(w http.ResponseWriter, code, message string) *api.Error {
	w.Header().Set("WWW-Authenticate", "Bearer")
	return api.Errorf(http.StatusUnauthorized, code, "%s", message)
}

func (s *server) healthz(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.Ping(ctx); err != nil {
		s.Logger.Error("health check failed", "error", err)
		return api.Errorf(http.StatusServiceUnavailable, api.CodeDatabaseUnavailable, "the database is unavailable")
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	return nil
}

func (s *server) signupCallback(w http.ResponseWriter, r *http.Request) {
	var wait *ratelimit.WaitError
	if s.signupLimiter != nil && errors.As(s.signupLimiter.Allow(s.ipKey(r), 1, time.Now()), &wait) {
		retryAfter(w, wait)
		s.Signup.RateLimited(w)
		return
	}
	s.Signup.ServeHTTP(w, r)
}

func retryAfter(w http.ResponseWriter, wait *ratelimit.WaitError) int {
	secs := max(1, int(math.Ceil(wait.Wait.Seconds())))
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	return secs
}

func (s *server) charge(w http.ResponseWriter, l *ratelimit.Limiter[clientKey], key clientKey, cost int) *api.Error {
	if l == nil {
		return nil
	}
	var wait *ratelimit.WaitError
	switch err := l.Allow(key, float64(max(cost, 1)), time.Now()); {
	case err == nil:
		return nil
	case errors.As(err, &wait):
		secs := retryAfter(w, wait)
		return api.Errorf(http.StatusTooManyRequests, api.CodeRateLimited, "rate limit exceeded; retry in %d seconds", secs)
	default:
		return api.Errorf(http.StatusBadRequest, api.CodeTooManyItems, "the request holds more items than this server's rate limit ever allows at once; send fewer")
	}
}

// IPv6 addresses are grouped by /64, the block one subscriber usually holds.
func (s *server) ipKey(r *http.Request) clientKey {
	addr := s.clientAddr(r)
	if addr.Is6() {
		addr = netip.PrefixFrom(addr, 64).Masked().Addr()
	}
	b := addr.As16()
	return s.hashKey('i', b[:])
}

func (s *server) clientAddr(r *http.Request) netip.Addr {
	if s.ClientIPHeader != "" {
		values := r.Header.Values(s.ClientIPHeader)
		if len(values) > 0 {
			parts := strings.Split(values[len(values)-1], ",")
			if addr, ok := parseAddr(strings.TrimSpace(parts[len(parts)-1])); ok {
				return addr
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, _ := parseAddr(host)
	return addr
}

func parseAddr(s string) (netip.Addr, bool) {
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap(), true
	}
	a, err := netip.ParseAddr(strings.Trim(s, "[]"))
	return a.WithZone("").Unmap(), err == nil
}

func (s *server) hashKey(kind byte, b []byte) clientKey {
	h := sha256.New()
	h.Write(s.secret[:])
	h.Write([]byte{kind})
	h.Write(b)
	return clientKey(h.Sum(nil))
}

func decode(w http.ResponseWriter, r *http.Request, limit int64, dst any) *api.Error {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return api.Errorf(http.StatusUnsupportedMediaType, api.CodeUnsupportedMediaType, "the body must be application/json")
	}
	tooLarge := api.Errorf(http.StatusRequestEntityTooLarge, api.CodeBodyTooLarge, "the body exceeds %d bytes", limit)
	if r.ContentLength > limit {
		return tooLarge
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	err = dec.Decode(dst)
	if err == nil {
		if dec.Decode(&struct{}{}) != io.EOF {
			return api.Errorf(http.StatusBadRequest, api.CodeMalformedJSON, "the body must hold one JSON value and nothing after it")
		}
		return nil
	}
	var (
		maxErr  *http.MaxBytesError
		typeErr *json.UnmarshalTypeError
	)
	switch {
	case errors.As(err, &maxErr):
		return tooLarge
	case errors.As(err, &typeErr):
		path, what := jsonPointer(typeErr.Field), "the body"
		if path != "" {
			what = path
		}
		return api.Errorf(http.StatusBadRequest, api.CodeMalformedJSON, "%s must be %s", what, jsonKind(typeErr.Type)).At("%s", path)
	case strings.HasPrefix(err.Error(), "json: unknown field "):
		return api.Errorf(http.StatusBadRequest, api.CodeUnknownField, "%s", strings.TrimPrefix(err.Error(), "json: "))
	default:
		return api.Errorf(http.StatusBadRequest, api.CodeMalformedJSON, "the body is not valid JSON")
	}
}

// jsonPointer turns encoding/json's dotted field path into a JSON Pointer.
func jsonPointer(field string) string {
	if field == "" {
		return ""
	}
	return "/" + strings.ReplaceAll(field, ".", "/")
}

func jsonKind(t reflect.Type) string {
	switch t.Kind() {
	case reflect.String:
		return "a string"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "an integer"
	case reflect.Slice:
		return "an array"
	case reflect.Pointer:
		return jsonKind(t.Elem())
	default:
		return "an object"
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, e *api.Error) {
	writeJSON(w, e.Status, api.ErrorResponse{Error: e})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *server) logAndRecover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			s.Logger.Info("request",
				"method", r.Method,
				"route", r.Pattern,
				"status", sw.status,
				"duration_ms", float64(time.Since(start).Microseconds())/1000)
		}()
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler {
				panic(v)
			}
			s.Logger.Error("panic", "route", r.Pattern, "panic", fmt.Sprint(v))
			if sw.status == 0 {
				writeError(sw, api.Errorf(http.StatusInternalServerError, api.CodeInternal, "internal error"))
			}
		}()
		next.ServeHTTP(sw, r)
	})
}
