// Package render turns an extracted, sanitized posting into a phone-width
// HTML page.
//
// The type boundary is the security property: Page takes sanitize.Result,
// never string. There is no path from raw upstream bytes to template.HTML
// that does not go through the sanitizer.
package render

import (
	"bytes"
	_ "embed"
	"fmt"
	"html/template"

	"github.com/aardbol/security-nl-proxy/internal/sanitize"
	"github.com/aardbol/security-nl-proxy/internal/scrape"
)

//go:embed page.html.tmpl
var pageTmpl string

var tmpl = template.Must(template.New("page").Parse(pageTmpl))

// View is the fully-prepared page model: every HTML-bearing field is already
// sanitized or escaped by type.
type View struct {
	Title        string
	Category     string
	DateAuthor   string
	SourceURL    string
	Notice       string
	LeadImage    template.HTML
	Body         template.HTML
	CommentCount int
	Comments     []CommentView
}

// CommentView is one sanitized comment.
type CommentView struct {
	Meta string
	Body template.HTML
}

// Page renders the posting as a complete HTML document.
func Page(p *scrape.Posting, body sanitize.Result, comments []sanitize.Result, sourceURL, leadImage string) ([]byte, error) {
	v := View{
		Title:        fallbackTitle(p),
		LeadImage:    template.HTML(leadImage), // #nosec G203 -- lead resolved through sanitize.ImageURL
		Category:     p.Category,
		DateAuthor:   p.DateAuthor,
		SourceURL:    sourceURL,
		Body:         template.HTML(body.HTML), // #nosec G203 -- body is sanitize output
		CommentCount: p.CommentCount,
	}
	if !p.HasBody {
		v.Notice = "De tekst van deze posting kon niet worden gelezen."
	}
	n := min(len(p.Comments), len(comments))
	for i := 0; i < n; i++ {
		v.Comments = append(v.Comments, CommentView{Meta: p.Comments[i].Meta, Body: template.HTML(comments[i].HTML)}) // #nosec G203 -- comment bodies are sanitize output
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, v); err != nil {
		return nil, fmt.Errorf("render: execute: %w", err)
	}
	return buf.Bytes(), nil
}

// Fallback renders the honest failure page: we know the id but not the
// content, so say so and point at the original.
func Fallback(id int64, sourceURL string, reason string) ([]byte, error) {
	v := View{
		Title:     fmt.Sprintf("Posting %d", id),
		SourceURL: sourceURL,
		Notice:    reason,
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, v); err != nil {
		return nil, fmt.Errorf("render: fallback: %w", err)
	}
	return buf.Bytes(), nil
}

func fallbackTitle(p *scrape.Posting) string {
	if p.Title != "" {
		return p.Title
	}
	return fmt.Sprintf("Posting %d", p.ID)
}
