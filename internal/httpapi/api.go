// Package httpapi serves the rendered pages.
//
// The whole service is one pipeline: fetch (source) → extract (scrape) →
// sanitize (sanitize) → render (render), wrapped in a small TTL cache so a
// pull-to-refresh does not hammer security.nl. Everything upstream enters
// through this package and nothing leaves it that has not been sanitized.
package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/aardbol/security-nl-proxy/internal/render"
	"github.com/aardbol/security-nl-proxy/internal/sanitize"
	"github.com/aardbol/security-nl-proxy/internal/scrape"
	"github.com/aardbol/security-nl-proxy/internal/source"
)

// Fetcher is what the API needs from the upstream client.
type Fetcher interface {
	FetchPosting(ctx context.Context, id int64) ([]byte, error)
	SourceURL(id int64) string
}

// Config wires the API.
type Config struct {
	Source       Fetcher
	TTL          time.Duration
	ImagePrefix  string // "" means images keep absolute upstream URLs
	CacheMaxKB   int    // rough byte budget for the render cache
	UpstreamBase string
}

// API is the handler set.
type API struct {
	cfg  Config
	base *url.URL

	mu     sync.Mutex
	cache  map[int64]*cacheEntry
	flight singleflight.Group
}

type cacheEntry struct {
	page    []byte
	fetched time.Time
}

// New builds the API; cfg.UpstreamBase must parse.
func New(cfg Config) (*API, error) {
	if cfg.TTL <= 0 {
		cfg.TTL = 60 * time.Second
	}
	if cfg.CacheMaxKB <= 0 {
		cfg.CacheMaxKB = 64 << 10 // 64 MB worth of pages is plenty for one reader
	}
	base := cfg.UpstreamBase
	if base == "" {
		base = source.DefaultBaseURL
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("httpapi: upstream base: %w", err)
	}
	return &API{cfg: cfg, base: u, cache: map[int64]*cacheEntry{}}, nil
}

// Handler returns the full route set, including the operational endpoints.
func (a *API) Handler(version string) http.Handler {
	mux := http.NewServeMux()

	// The URLCheck rewrite keeps the upstream path, so we answer upstream
	// URLs verbatim. The slug and any query (?channel=rss) are irrelevant:
	// the numeric id decides everything.
	mux.HandleFunc("GET /posting/{id}", a.handlePosting)
	mux.HandleFunc("GET /posting/{id}/{slug}", a.handlePosting)

	// The same page also works at the proxy-native short form, which is
	// what a future feed would link to.
	mux.HandleFunc("GET /p/{id}", a.handlePosting)
	mux.HandleFunc("GET /p/{id}/{slug}", a.handlePosting)

	mux.HandleFunc("GET /healthz", text(http.StatusOK, "ok\n"))
	mux.HandleFunc("GET /readyz", text(http.StatusOK, "ready\n"))
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"version":%q}`+"\n", version)
	})
	// This service must never be indexed: it republishes someone else's
	// words for one reader.
	mux.HandleFunc("GET /robots.txt", text(http.StatusOK, "User-agent: *\nDisallow: /\n"))

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>security-nl-proxy</title><p style="font:16px system-ui;padding:1rem">Persoonlijke leesversie van <a href="https://www.security.nl/">security.nl</a>. Open een posting via je RSS-lezer of plak een posting-URL hierachter: <code>/posting/&lt;id&gt;</code>.</p>`))
	})
	mux.HandleFunc("/", notFound)

	var h http.Handler = mux
	h = a.withCommonHeaders(h)
	h = withReadOnly(h)
	h = withRequestLog(h)
	return h
}

func (a *API) handlePosting(w http.ResponseWriter, r *http.Request) {
	id, err := parsePostingID(r.PathValue("id"))
	if err != nil {
		writeText(w, http.StatusNotFound, "not found\n")
		return
	}
	page, err := a.posting(r.Context(), id)
	if err != nil {
		a.renderFallback(w, id, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", int(a.cfg.TTL.Seconds())))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(page) // #nosec G705 -- page comes from the sanitizer pipeline
}

// posting returns the rendered page, from cache when fresh. A cold or stale
// entry is (re)fetched through singleflight so two taps on the same story
// upstream mean one request to security.nl.
func (a *API) posting(ctx context.Context, id int64) ([]byte, error) {
	if page := a.cached(id); page != nil {
		return page, nil
	}
	v, err, _ := a.flight.Do(strconv.FormatInt(id, 10), func() (any, error) {
		// Re-check under the flight: the waiter that lost the race may
		// already have filled the cache.
		if page := a.cached(id); page != nil {
			return page, nil
		}
		page, err := a.build(ctx, id)
		if err != nil {
			return nil, err
		}
		a.put(id, page)
		return page, nil
	})
	if err != nil {
		return nil, err
	}
	return v.([]byte), nil
}

func (a *API) build(ctx context.Context, id int64) ([]byte, error) {
	body, err := a.cfg.Source.FetchPosting(ctx, id)
	if err != nil {
		return nil, err
	}
	posting, err := scrape.Extract(body)
	if err != nil {
		return nil, fmt.Errorf("extract: %w", err)
	}
	if posting.ID != id {
		return nil, fmt.Errorf("extract: page id %d does not match requested %d", posting.ID, id)
	}
	s := &sanitize.Sanitizer{Base: a.base, ImagePrefix: a.cfg.ImagePrefix}
	res, err := s.Fragment(posting.BodyHTML)
	if err != nil {
		return nil, fmt.Errorf("sanitize body: %w", err)
	}
	comments := make([]sanitize.Result, 0, len(posting.Comments))
	for _, c := range posting.Comments {
		cr, err := s.Fragment(c.BodyHTML)
		if err != nil {
			return nil, fmt.Errorf("sanitize comment %d: %w", c.ID, err)
		}
		comments = append(comments, cr)
	}
	lead := ""
	if posting.LeadImage != "" {
		if u, ok := s.ImageURL(posting.LeadImage); ok {
			lead = u
		}
	}
	page, err := render.Page(posting, res, comments, a.cfg.Source.SourceURL(id), lead)
	if err != nil {
		return nil, fmt.Errorf("render: %w", err)
	}
	if res.DroppedScripts > 0 || res.DroppedURLs > 0 {
		slog.Info("sanitizer dropped content", "posting", id, "scripts", res.DroppedScripts, "urls", res.DroppedURLs)
	}
	return page, nil
}

func (a *API) renderFallback(w http.ResponseWriter, id int64, cause error) {
	reason := "Deze posting kon niet geladen worden."
	switch {
	case errors.Is(cause, source.ErrPostingGone):
		reason = "Deze posting lijkt verwijderd bij de bron."
	case errors.Is(cause, context.Canceled), errors.Is(cause, context.DeadlineExceeded):
		reason = "De bron reageerde niet op tijd."
	case errors.Is(cause, source.ErrTooLarge):
		reason = "De bron gaf een onverwacht groot antwoord."
	}
	slog.Warn("fallback", "posting", id, "reason", cause.Error())
	page, err := render.Fallback(id, a.cfg.Source.SourceURL(id), reason)
	if err != nil {
		writeText(w, http.StatusInternalServerError, "internal error\n")
		return
	}
	// 200 even on failure: the URLCheck rewrite means a browser tap must
	// show something readable, and the notice with the original link is
	// exactly that.
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(page) // #nosec G705 -- page comes from the render fallback
}

func (a *API) cached(id int64) []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	e, ok := a.cache[id]
	if !ok || time.Since(e.fetched) > a.cfg.TTL {
		return nil
	}
	return e.page
}

// budget is the configured byte cap for cached pages.
func (a *API) budget() int64 { return int64(a.cfg.CacheMaxKB) << 10 }

func (a *API) put(id int64, page []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cache[id] = &cacheEntry{page: page, fetched: time.Now()}
	// Eviction is trivial: one reader, small pages. When the total crosses
	// the budget, drop everything older than the TTL and, if still over,
	// clear the cache. Newest entries (this one included) survive by being
	// re-added on the next request.
	var total int
	for _, e := range a.cache {
		total += len(e.page)
	}
	if int64(total) > a.budget() {
		for k, e := range a.cache {
			if time.Since(e.fetched) > a.cfg.TTL {
				delete(a.cache, k)
			}
		}
		total = 0
		for _, e := range a.cache {
			total += len(e.page)
		}
		if int64(total) > a.budget() {
			keep := map[int64]*cacheEntry{id: {page: page, fetched: time.Now()}}
			a.cache = keep
		}
	}
}

func parsePostingID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("invalid posting id")
	}
	return id, nil
}

// withReadOnly rejects every method but GET and HEAD before routing: the
// service is read-only by construction.
func withReadOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			next.ServeHTTP(w, r)
		default:
			w.Header().Set("Allow", "GET, HEAD")
			writeText(w, http.StatusMethodNotAllowed, "method not allowed\n")
		}
	})
}

// csp is built once per API: no scripts anywhere, inline styles (the page
// embeds one <style>), and images only from our origin plus the pinned
// upstream host, which is exactly what the sanitizer can emit.
func (a *API) csp() string {
	img := "img-src 'self'"
	if a.cfg.ImagePrefix == "" {
		img += " " + a.base.Scheme + "://" + a.base.Host
	}
	return "default-src 'none'; " + img + "; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'"
}

func (a *API) withCommonHeaders(next http.Handler) http.Handler {
	csp := a.csp()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Robots-Tag", "noindex, nofollow, noarchive")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", csp)
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// withRequestLog logs only what is needed to operate the service: no client
// IP, no user agent, no referer. Running this ourselves means nothing about
// the reader is recorded.
func withRequestLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		slog.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

func text(code int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { writeText(w, code, body) }
}

func notFound(w http.ResponseWriter, _ *http.Request) {
	writeText(w, http.StatusNotFound, "not found\n")
}

func writeText(w http.ResponseWriter, code int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(body))
}
