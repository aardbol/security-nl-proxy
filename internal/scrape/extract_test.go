package scrape

import (
	"os"
	"strings"
	"testing"
)

func fixture(t *testing.T, name string) *Posting {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name + ".html") // #nosec G304 -- fixed fixture names from in-repo tests
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	p, err := Extract(b)
	if err != nil {
		t.Fatalf("Extract(%s): %v", name, err)
	}
	return p
}

func TestExtractZeroComments(t *testing.T) {
	p := fixture(t, "posting-min")
	if p.ID != 961052 {
		t.Fatalf("id = %d", p.ID)
	}
	if !strings.HasPrefix(p.Title, "Kritiek lek in Barracuda") {
		t.Fatalf("title = %q", p.Title)
	}
	if p.Category != "Nieuws" {
		t.Fatalf("category = %q", p.Category)
	}
	if !strings.Contains(p.DateAuthor, "dinsdag 10 november 2026") || !strings.Contains(p.DateAuthor, "Redactie") {
		t.Fatalf("date/author = %q", p.DateAuthor)
	}
	if !p.HasBody || len(p.BodyHTML) < 100 {
		t.Fatalf("body missing: has=%v len=%d", p.HasBody, len(p.BodyHTML))
	}
	if p.CommentCount != 0 || len(p.Comments) != 0 {
		t.Fatalf("want 0 comments, got %d/%d", p.CommentCount, len(p.Comments))
	}
	// A posting without a reply region must not leak sidebar chatter.
	for _, c := range p.Comments {
		if strings.Contains(c.Meta, "sidebar") {
			t.Fatalf("sidebar text leaked into comments: %q", c.Meta)
		}
	}
}

func TestExtractComments(t *testing.T) {
	p := fixture(t, "posting-comments")
	if p.ID != 961266 {
		t.Fatalf("id = %d", p.ID)
	}
	if p.CommentCount != 6 {
		t.Fatalf("count = %d", p.CommentCount)
	}
	if len(p.Comments) != 6 {
		t.Fatalf("comments = %d", len(p.Comments))
	}
	c := p.Comments[0]
	if c.ID != 961276 {
		t.Fatalf("first comment id = %d", c.ID)
	}
	// "Reageer met quote" is an action link in the header, not metadata.
	if strings.Contains(c.Meta, "Reageer met quote") {
		t.Fatalf("action leaked into meta: %q", c.Meta)
	}
	if !strings.Contains(c.Meta, "door Anoniem") {
		t.Fatalf("meta = %q", c.Meta)
	}
	if !strings.Contains(c.BodyHTML, "advocaat-financieelrecht.nl") {
		t.Fatalf("comment body lost its link: %q", c.BodyHTML)
	}
}

func TestExtractManyComments(t *testing.T) {
	p := fixture(t, "posting-many")
	if p.ID != 960622 || p.CommentCount != 52 || len(p.Comments) != 52 {
		t.Fatalf("id=%d count=%d comments=%d", p.ID, p.CommentCount, len(p.Comments))
	}
	// Document order must be preserved: oldest reply first here.
	if p.Comments[0].ID > p.Comments[51].ID {
		t.Fatal("comments out of document order")
	}
}

func TestExtractSkipsSidebarAndNeighbours(t *testing.T) {
	p := fixture(t, "posting-comments")
	// The article body must not contain sidebar boilerplate or the markup
	// help text that follows the reply form.
	if strings.Contains(p.BodyHTML, "sidebar_block") ||
		strings.Contains(p.BodyHTML, "Je bent niet ingelogd") ||
		strings.Contains(p.BodyHTML, "bold text") {
		t.Fatal("body leaked page chrome")
	}
	// Sidebar postings are other postings; none of their ids may appear as
	// comments.
	seen := map[int64]bool{}
	for _, c := range p.Comments {
		if seen[c.ID] {
			t.Fatalf("duplicate comment id %d", c.ID)
		}
		seen[c.ID] = true
	}
	for _, sid := range []int64{960923, 960346, 959361} {
		if seen[sid] {
			t.Fatalf("sidebar posting %d leaked as comment", sid)
		}
	}
}

func TestExtractNoPosting(t *testing.T) {
	_, err := Extract([]byte(`<html><body><div>nothing here</div></body></html>`))
	if err == nil {
		t.Fatal("want error for a page without a posting")
	}
}

func TestParseCommentCount(t *testing.T) {
	cases := map[string]int{
		"Reacties (106)":    106,
		"Nog geen reacties": 0,
		"Reacties (0)":      0,
		"garbage":           0,
	}
	for in, want := range cases {
		if got := parseCommentCount(in); got != want {
			t.Errorf("parseCommentCount(%q)=%d want %d", in, got, want)
		}
	}
}
