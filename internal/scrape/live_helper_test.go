package scrape

import (
	"net/url"

	"github.com/aardbol/security-nl-proxy/internal/sanitize"
	"github.com/aardbol/security-nl-proxy/internal/source"
)

func newLiveClient() (*source.Client, error) {
	return source.New(source.Config{})
}

func newSanitizer() *sanitize.Sanitizer {
	base, _ := url.Parse(source.DefaultBaseURL)
	return &sanitize.Sanitizer{Base: base}
}
