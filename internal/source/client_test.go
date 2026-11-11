package source

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testClient(t *testing.T, srvURL string, mods func(*Config)) *Client {
	t.Helper()
	cfg := Config{BaseURL: srvURL, UserAgent: "test-agent", RetryWait: time.Millisecond}
	if mods != nil {
		mods(&cfg)
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestFetchPostingHappy(t *testing.T) {
	var gotUA, gotAcceptLang string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		gotAcceptLang = r.Header.Get("Accept-Language")
		if r.URL.Path != "/posting/42" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("<html>ok</html>"))
	}))
	defer srv.Close()

	c := testClient(t, srv.URL, nil)
	body, err := c.FetchPosting(context.Background(), 42)
	if err != nil {
		t.Fatalf("FetchPosting: %v", err)
	}
	if string(body) != "<html>ok</html>" {
		t.Fatalf("body = %q", body)
	}
	if gotUA != "test-agent" {
		t.Fatalf("UA = %q", gotUA)
	}
	if gotAcceptLang == "" {
		t.Fatal("no Accept-Language sent")
	}
}

func TestFetchPosting404NoRetry(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.NotFound(w, nil)
	}))
	defer srv.Close()
	c := testClient(t, srv.URL, nil)
	_, err := c.FetchPosting(context.Background(), 42)
	var se *StatusError
	if !errors.As(err, &se) || se.Status != 404 {
		t.Fatalf("want StatusError 404, got %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("404 retried: %d calls", calls.Load())
	}
}

func TestFetchPosting500RetriesOnce(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			w.WriteHeader(500)
			return
		}
		_, _ = w.Write([]byte("<html>late ok</html>"))
	}))
	defer srv.Close()
	c := testClient(t, srv.URL, nil)
	body, err := c.FetchPosting(context.Background(), 42)
	if err != nil {
		t.Fatalf("want recovery on retry, got %v", err)
	}
	if !strings.Contains(string(body), "late ok") {
		t.Fatalf("body = %q", body)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
}

func TestFetchPostingLandingRedirectToOtherPathIsGone(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/posting/42":
			http.Redirect(w, r, "/category/1", http.StatusFound)
		default:
			_, _ = w.Write([]byte("<html>listing</html>"))
		}
	}))
	defer srv.Close()
	c := testClient(t, srv.URL, nil)
	_, err := c.FetchPosting(context.Background(), 42)
	if !errors.Is(err, ErrPostingGone) {
		t.Fatalf("want ErrPostingGone, got %v", err)
	}
}

func TestFetchPostingCrossHostRedirectRefused(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("evil"))
	}))
	defer other.Close()
	// Two servers = two hosts (ports differ), so a redirect from the first
	// to the second must be refused before the body is ever read.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", other.URL+"/x")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	c := testClient(t, srv.URL, nil)
	_, err := c.FetchPosting(context.Background(), 42)
	if err == nil {
		t.Fatal("want refusal on cross-host redirect")
	}
	if !strings.Contains(err.Error(), "refusing redirect") {
		t.Fatalf("err = %v", err)
	}
}

func TestFetchPostingOversizeRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 600)))
	}))
	defer srv.Close()
	c := testClient(t, srv.URL, func(cfg *Config) { cfg.MaxBodyBytes = 512 })
	_, err := c.FetchPosting(context.Background(), 42)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}
}

func TestGetRejectsForeignHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()
	c := testClient(t, srv.URL, nil)
	other := "http://not-the-configured-host.invalid/posting/42"
	// Bypass FetchPosting's URL builder so the bad host reaches get.
	_, _, err := c.get(context.Background(), other)
	if err == nil || !strings.Contains(err.Error(), "refusing host") {
		t.Fatalf("want host refusal, got %v", err)
	}
}

func TestNewRejectsBadBase(t *testing.T) {
	if _, err := New(Config{BaseURL: "ftp://x"}); err == nil {
		t.Fatal("want error for non-http scheme")
	}
}

func TestIsPostingPath(t *testing.T) {
	cases := []struct {
		url string
		id  int64
		ok  bool
	}{
		{"https://www.security.nl/posting/42", 42, true},
		{"https://www.security.nl/posting/42/some+slug", 42, true},
		{"https://www.security.nl/posting/42/", 42, true},
		{"https://www.security.nl/posting/43", 42, false},
		{"https://www.security.nl/category/42", 42, false},
		{"https://www.security.nl/", 42, false},
	}
	for _, tc := range cases {
		if got := isPostingPath(tc.url, tc.id); got != tc.ok {
			t.Errorf("isPostingPath(%q,%d)=%v want %v", tc.url, tc.id, got, tc.ok)
		}
	}
}

func TestStatusRetryable(t *testing.T) {
	for s, want := range map[int]bool{400: false, 404: false, 429: true, 500: true, 503: true} {
		if got := (&StatusError{Status: s}).Retryable(); got != want {
			t.Errorf("status %d retryable=%v want %v", s, got, want)
		}
	}
}
