package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aardbol/security-nl-proxy/internal/source"
)

// fakeSource serves one canned posting page, optionally failing.
type fakeSource struct {
	mu       sync.Mutex
	calls    int
	id       int64
	page     []byte
	err      error
	delay    time.Duration
	entering chan struct{} // signals: a fetch started
	hold     chan struct{} // release: the fetch may finish
}

func (f *fakeSource) FetchPosting(ctx context.Context, id int64) ([]byte, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	if f.entering != nil {
		select {
		case f.entering <- struct{}{}:
		default:
		}
	}
	if f.hold != nil {
		select {
		case <-f.hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	if f.err != nil {
		return nil, f.err
	}
	if id != f.id {
		return nil, fmt.Errorf("%w: requested %d but fake has %d", source.ErrPostingGone, id, f.id)
	}
	if f.page != nil {
		return f.page, nil
	}
	// No explicit page: serve a well-formed one for whatever id is asked,
	// so tests can request any id and get the canonical article.
	return minimalPosting(id), nil
}

func (f *fakeSource) SourceURL(id int64) string {
	return fmt.Sprintf("https://www.security.nl/posting/%d", id)
}

func (f *fakeSource) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// minimalPosting is the smallest upstream page the extractor accepts.
func minimalPosting(id int64) []byte {
	return []byte(fmt.Sprintf(`<!doctype html><html><body>
<div id="posting%[1]d" class="posting">
 <div class="posting_header category_news"><div class="left"><a href="/category/1">Nieuws</a></div></div>
 <div class="posting_body_container"><div class="posting_body">
  <h1>Titel %[1]d</h1>
  <div class="posting_subtext"><div class="left">vandaag, 10:00 door Redactie</div></div>
  <div class="posting_content"><p>Inhoud van %[1]d.</p></div>
 </div></div>
</div>
</body></html>`, id))
}

func newTestAPI(t *testing.T, fs *fakeSource, ttl time.Duration) *API {
	t.Helper()
	api, err := New(Config{
		Source:       fs,
		TTL:          ttl,
		CacheMaxKB:   4,
		UpstreamBase: "https://www.security.nl",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api
}

func doReq(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestPostingRouteUpstreamShape(t *testing.T) {
	fs := &fakeSource{id: 42, page: minimalPosting(42)}
	h := newTestAPI(t, fs, time.Minute).Handler("test")

	rec := doReq(t, h, "GET", "/posting/42/some+slug+title?channel=rss")
	if rec.Code != 200 {
		t.Fatalf("code = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Titel 42") || !strings.Contains(body, "Inhoud van 42") {
		t.Fatalf("body = %s", body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("content type %q", ct)
	}
}

func TestBadIDNoUpstreamCall(t *testing.T) {
	fs := &fakeSource{id: 42, page: minimalPosting(42)}
	h := newTestAPI(t, fs, time.Minute).Handler("test")

	for _, p := range []string{"/posting/abc", "/posting/-1", "/posting/0", "/posting/99999999999999999999", "/p/x"} {
		rec := doReq(t, h, "GET", p)
		if rec.Code != 404 {
			t.Errorf("%s code = %d, want 404", p, rec.Code)
		}
	}
	if fs.callCount() != 0 {
		t.Fatalf("bad ids reached upstream: %d calls", fs.callCount())
	}
}

func TestCacheTTL(t *testing.T) {
	fs := &fakeSource{id: 42, page: minimalPosting(42)}
	api := newTestAPI(t, fs, 50*time.Millisecond)
	h := api.Handler("test")

	if err := doOK(t, h, "/posting/42"); err != nil {
		t.Fatal(err)
	}
	if err := doOK(t, h, "/posting/42"); err != nil {
		t.Fatal(err)
	}
	if got := fs.callCount(); got != 1 {
		t.Fatalf("second fetch within TTL: %d calls", got)
	}
	time.Sleep(60 * time.Millisecond)
	if err := doOK(t, h, "/posting/42"); err != nil {
		t.Fatal(err)
	}
	if got := fs.callCount(); got != 2 {
		t.Fatalf("third fetch after TTL: %d calls, want 2", got)
	}
}

func doOK(t *testing.T, h http.Handler, path string) error {
	t.Helper()
	rec := doReq(t, h, "GET", path)
	if rec.Code != 200 {
		return fmt.Errorf("%s -> %d", path, rec.Code)
	}
	return nil
}

func TestSingleflight(t *testing.T) {
	fs := &fakeSource{id: 42, page: minimalPosting(42),
		entering: make(chan struct{}, 8),
		hold:     make(chan struct{})}
	h := newTestAPI(t, fs, time.Minute).Handler("test")

	var wg sync.WaitGroup
	var codes atomic.Int32
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := doReq(t, h, "GET", "/posting/42")
			if rec.Code != 200 {
				codes.Add(1)
			}
		}()
	}
	// Wait until at least the first goroutine is inside the fetch, then a
	// moment longer so the others pile up on the same flight.
	<-fs.entering
	time.Sleep(20 * time.Millisecond)
	close(fs.hold)
	wg.Wait()

	if codes.Load() != 0 {
		t.Fatalf("%d concurrent requests failed", codes.Load())
	}
	if got := fs.callCount(); got != 1 {
		t.Fatalf("want 1 upstream call, got %d", got)
	}
}

func TestFallbackOnGone(t *testing.T) {
	fs := &fakeSource{id: 42, err: fmt.Errorf("%w: posting 42 landed elsewhere", source.ErrPostingGone)}
	h := newTestAPI(t, fs, time.Minute).Handler("test")
	rec := doReq(t, h, "GET", "/posting/7")
	if rec.Code != 200 {
		t.Fatalf("fallback must be 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "verwijderd") || !strings.Contains(body, `href="https://www.security.nl/posting/7"`) {
		t.Fatalf("fallback body: %s", body)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("fallback cache-control %q", cc)
	}
}

func TestFallbackOnNetworkError(t *testing.T) {
	fs := &fakeSource{id: 42, err: errors.New("dial boom")}
	h := newTestAPI(t, fs, time.Minute).Handler("test")
	rec := doReq(t, h, "GET", "/posting/7")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "kon niet geladen worden") {
		t.Fatalf("want honest fallback, got %d", rec.Code)
	}
}

func TestFallbackNotCached(t *testing.T) {
	fs := &fakeSource{id: 7, err: errors.New("dial boom")}
	api := newTestAPI(t, fs, time.Hour)
	h := api.Handler("test")
	doReq(t, h, "GET", "/posting/7")
	// Upstream recovers; the failure must not be stuck in cache.
	fs.mu.Lock()
	fs.err = nil
	fs.mu.Unlock()
	rec := doReq(t, h, "GET", "/posting/7")
	if !strings.Contains(rec.Body.String(), "Titel 7") {
		t.Fatalf("failure cached: %s", rec.Body.String()[:120])
	}
}

func TestMethodsAndHeaders(t *testing.T) {
	fs := &fakeSource{id: 42, page: minimalPosting(42)}
	h := newTestAPI(t, fs, time.Minute).Handler("test")

	rec := doReq(t, h, "POST", "/posting/42")
	if rec.Code != 405 {
		t.Fatalf("POST code %d", rec.Code)
	}
	if allow := rec.Header().Get("Allow"); !strings.Contains(allow, "GET") {
		t.Fatalf("Allow %q", allow)
	}

	rec = doReq(t, h, "HEAD", "/posting/42")
	if rec.Code != 200 {
		t.Fatalf("HEAD code %d", rec.Code)
	}

	rec = doReq(t, h, "GET", "/nonsense")
	if rec.Code != 404 {
		t.Fatalf("404 path code %d", rec.Code)
	}

	// Operational routes
	for _, p := range []string{"/healthz", "/readyz", "/robots.txt", "/version"} {
		if rec := doReq(t, h, "GET", p); rec.Code != 200 {
			t.Errorf("%s -> %d", p, rec.Code)
		}
	}

	// Headers on a page response
	rec = doReq(t, h, "GET", "/posting/42")
	for k, want := range map[string]string{
		"X-Robots-Tag":           "noindex, nofollow, noarchive",
		"X-Content-Type-Options": "nosniff",
		"Referrer-Policy":        "no-referrer",
	} {
		if got := rec.Header().Get(k); got != want {
			t.Errorf("header %s = %q want %q", k, got, want)
		}
	}
	csp := rec.Header().Get("Content-Security-Policy")
	for _, part := range []string{"default-src 'none'", "script", "img-src"} {
		if strings.Contains(csp, "script-src") && part == "script" {
			t.Fatal("CSP allows script-src")
		}
		if !strings.Contains(csp, part) && part != "script" {
			t.Errorf("CSP missing %q: %s", part, csp)
		}
	}
	if !strings.Contains(csp, "https://www.security.nl") {
		t.Fatalf("CSP must allow upstream images: %s", csp)
	}
}

func TestCacheEvictionKeepsSmall(t *testing.T) {
	fs := &fakeSource{id: 1, page: minimalPosting(1)}
	api := newTestAPI(t, fs, time.Hour)
	// Stuff the cache with 4 KB pages until the 4 KB budget forces eviction.
	page := []byte(strings.Repeat("x", 4096))
	for i := int64(1); i <= 10; i++ {
		api.put(i, page)
	}
	api.mu.Lock()
	n := len(api.cache)
	api.mu.Unlock()
	if n > 2 {
		t.Fatalf("cache not bounded: %d entries", n)
	}
}
