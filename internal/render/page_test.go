package render

import (
	"strings"
	"testing"

	"github.com/aardbol/security-nl-proxy/internal/sanitize"
	"github.com/aardbol/security-nl-proxy/internal/scrape"
)

func basePosting() *scrape.Posting {
	return &scrape.Posting{
		ID:           42,
		Title:        "Testtitel",
		Category:     "Nieuws",
		DateAuthor:   "woensdag 11 november 2026, 16:08 door Redactie",
		HasBody:      true,
		CommentCount: 1,
		Comments:     []scrape.Comment{{ID: 7, Meta: "Vandaag, 17:00 door Anoniem"}},
	}
}

func TestPageStructure(t *testing.T) {
	p := basePosting()
	page, err := Page(p,
		sanitize.Result{HTML: `<p>article text</p>`},
		[]sanitize.Result{{HTML: `<p>comment text</p>`}},
		"https://www.security.nl/posting/42", "https://www.security.nl/image/view/1/x.png",
	)
	if err != nil {
		t.Fatalf("Page: %v", err)
	}
	s := string(page)
	for _, want := range []string{
		`<!doctype html>`,
		`<meta name="viewport" content="width=device-width, initial-scale=1">`,
		`<title>Testtitel</title>`,
		"article text",
		"comment text",
		"Reacties (1)",
		"Vandaag, 17:00 door Anoniem",
		`href="https://www.security.nl/posting/42"`,
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("page missing %q\n----\n%s", want, s)
		}
	}
	if strings.Contains(s, "<script") {
		t.Fatal("page contains script")
	}
}

func TestPageEscapesPlainTextFields(t *testing.T) {
	p := basePosting()
	p.Title = `X<script>alert(1)</script>`
	p.DateAuthor = `<img src=x onerror=alert(2)>`
	page, err := Page(p, sanitize.Result{HTML: `<p>ok</p>`}, nil, "https://example/", "")
	if err != nil {
		t.Fatal(err)
	}
	s := string(page)
	// The escaped strings remain visible as literal text (that is correct);
	// what must not exist are live tags or attributes made from them.
	if strings.Contains(s, "<script>alert(1)</script>") || strings.Contains(s, "<img src=x onerror") {
		t.Fatalf("plain-text field produced live markup: %s", s)
	}
	if !strings.Contains(s, "&lt;script&gt;") || !strings.Contains(s, "&lt;img src=x") {
		t.Fatalf("expected escaped text, got: %s", s)
	}
}

func TestPageNoBodyNotice(t *testing.T) {
	p := basePosting()
	p.HasBody = false
	page, err := Page(p, sanitize.Result{HTML: ``}, nil, "https://www.security.nl/posting/42", "")
	if err != nil {
		t.Fatal(err)
	}
	s := string(page)
	if !strings.Contains(s, "kon niet worden gelezen") || !strings.Contains(s, "Lees het origineel op security.nl") {
		t.Fatalf("missing fallback notice: %s", s)
	}
}

func TestFallbackPage(t *testing.T) {
	page, err := Fallback(42, "https://www.security.nl/posting/42", "Deze posting lijkt verwijderd bij de bron.")
	if err != nil {
		t.Fatal(err)
	}
	s := string(page)
	if !strings.Contains(s, "Posting 42") ||
		!strings.Contains(s, "verwijderd") ||
		!strings.Contains(s, `href="https://www.security.nl/posting/42"`) {
		t.Fatalf("fallback wrong: %s", s)
	}
}
