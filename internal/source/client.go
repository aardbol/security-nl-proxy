// Package source fetches security.nl posting pages over HTTP.
//
// It is the only package that touches the network, and it talks to exactly one
// host: any URL whose host does not match the configured base is refused,
// including redirects, so a malformed link upstream can never turn this
// service into an open proxy.
package source

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultBaseURL is the upstream site. The bare domain redirects, so we
	// pin the canonical www host.
	DefaultBaseURL = "https://www.security.nl"

	defaultMaxBodyBytes = 4 << 20
	defaultTimeout      = 10 * time.Second
	defaultRetryWait    = 2 * time.Second
)

// Errors returned by the client.
var (
	// ErrPostingGone means the fetch succeeded but did not land on the
	// posting we asked for: upstream considers it removed.
	ErrPostingGone = errors.New("source: posting gone")
	// ErrTooLarge means the response body exceeded the configured cap.
	ErrTooLarge = errors.New("source: response too large")
)

// StatusError describes a non-2xx response.
type StatusError struct {
	Status int
	URL    string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("source: %s returned status %d", e.URL, e.Status)
}

// Retryable reports whether this status is worth one retry: server-side
// trouble and throttling are, everything else is not.
func (e *StatusError) Retryable() bool {
	return e.Status >= 500 || e.Status == http.StatusTooManyRequests
}

// Config configures a Client. Zero values mean "use the default".
type Config struct {
	BaseURL      string
	UserAgent    string
	Concurrency  int
	Timeout      time.Duration
	RetryWait    time.Duration
	MaxBodyBytes int64
}

// Client fetches upstream pages. It is safe for concurrent use.
type Client struct {
	base      *url.URL
	http      *http.Client
	userAgent string
	sem       chan struct{}
	retryWait time.Duration
	maxBody   int64
}

// New builds a Client, applying defaults and validating the configuration.
func New(cfg Config) (*Client, error) {
	baseURL := strings.TrimRight(cfg.BaseURL, "/")
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	base, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("base url %q: %w", baseURL, err)
	}
	if base.Scheme != "https" && base.Scheme != "http" {
		return nil, fmt.Errorf("base url %q: unsupported scheme %q", baseURL, base.Scheme)
	}

	concurrency := cfg.Concurrency
	if concurrency <= 0 {
		concurrency = 2
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	retryWait := cfg.RetryWait
	if retryWait <= 0 {
		retryWait = defaultRetryWait
	}
	maxBody := cfg.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = defaultMaxBodyBytes
	}
	ua := cfg.UserAgent
	if ua == "" {
		ua = randomUserAgent()
	}

	transport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("source: unexpected default transport type")
	}
	tr := transport.Clone()
	tr.MaxIdleConnsPerHost = concurrency

	return &Client{
		base: base,
		http: &http.Client{
			Timeout:   timeout,
			Transport: tr,
			CheckRedirect: func(req *http.Request, _ []*http.Request) error {
				if !strings.EqualFold(req.URL.Host, base.Host) {
					return fmt.Errorf("source: refusing redirect to host %q", req.URL.Host)
				}
				return nil
			},
		},
		userAgent: ua,
		sem:       make(chan struct{}, concurrency),
		retryWait: retryWait,
		maxBody:   maxBody,
	}, nil
}

// UserAgent reports the browser string this process presents upstream.
func (c *Client) UserAgent() string { return c.userAgent }

// PostingURL is the canonical upstream URL for a posting id. The slug is not
// needed: /posting/{id} serves the article directly.
func (c *Client) PostingURL(id int64) string {
	return fmt.Sprintf("%s/posting/%d", c.base, id)
}

// SourceURL is the URL a reader would have visited, used for the "original"
// link on fallback pages. It points at the canonical /posting/{id}.
func (c *Client) SourceURL(id int64) string { return c.PostingURL(id) }

// FetchPosting retrieves the raw HTML of one posting. A response that lands
// anywhere other than /posting/{id} is ErrPostingGone.
func (c *Client) FetchPosting(ctx context.Context, id int64) ([]byte, error) {
	body, finalURL, err := c.get(ctx, c.PostingURL(id))
	if err != nil {
		return nil, err
	}
	if !isPostingPath(finalURL, id) {
		return nil, fmt.Errorf("%w: posting %d landed on %s", ErrPostingGone, id, finalURL)
	}
	return body, nil
}

func isPostingPath(finalURL string, id int64) bool {
	u, err := url.Parse(finalURL)
	if err != nil {
		return false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i, part := range parts {
		if part == "posting" && i+1 < len(parts) {
			got, err := strconv.ParseInt(parts[i+1], 10, 64)
			return err == nil && got == id
		}
	}
	return false
}

func (c *Client) get(ctx context.Context, rawURL string) ([]byte, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, "", fmt.Errorf("source: parse url %q: %w", rawURL, err)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, "", fmt.Errorf("source: url %q: unsupported scheme %q", rawURL, u.Scheme)
	}
	if !strings.EqualFold(u.Host, c.base.Host) {
		return nil, "", fmt.Errorf("source: url %q: refusing host %q, only %q is allowed", rawURL, u.Host, c.base.Host)
	}

	var lastErr error
	for attempt := 1; attempt <= 2; attempt++ {
		if attempt > 1 {
			select {
			case <-time.After(c.retryWait):
			case <-ctx.Done():
				return nil, "", ctx.Err()
			}
		}
		body, finalURL, err := c.do(ctx, u)
		if err == nil {
			return body, finalURL, nil
		}
		lastErr = err
		var statusErr *StatusError
		if errors.As(err, &statusErr) && !statusErr.Retryable() {
			return nil, "", err
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, "", err
		}
	}
	return nil, "", lastErr
}

func (c *Client) do(ctx context.Context, u *url.URL) ([]byte, string, error) {
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", fmt.Errorf("source: build request: %w", err)
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "nl-NL,nl;q=0.9")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("source: fetch %s: %w", u.Redacted(), err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		_ = resp.Body.Close()
	}()

	finalURL := u.String()
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, finalURL, &StatusError{Status: resp.StatusCode, URL: u.Redacted()}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBody+1))
	if err != nil {
		return nil, finalURL, fmt.Errorf("source: read %s: %w", u.Redacted(), err)
	}
	if int64(len(body)) > c.maxBody {
		return nil, finalURL, fmt.Errorf("%w: %s returned more than %d bytes", ErrTooLarge, u.Redacted(), c.maxBody)
	}
	return body, finalURL, nil
}

// randomUserAgent picks one desktop Firefox string per process. A single
// stable identity per container is closer to an ordinary reader than rotating
// per request, and per-process randomness keeps restarts from looking like a
// cron with a fixed fingerprint.
func randomUserAgent() string {
	versions := []string{"128.0", "132.0", "135.0", "140.0", "141.0", "142.0", "143.0"}
	v := versions[rand.IntN(len(versions))] // #nosec G404 -- UA fingerprinting, not security
	return fmt.Sprintf("Mozilla/5.0 (X11; Linux x86_64; rv:%s) Gecko/20100101 Firefox/%s", v, v)
}
