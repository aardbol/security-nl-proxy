// Package sanitize turns upstream posting HTML into a string that is safe to
// inject into our rendered page.
//
// This is the security boundary of the whole service: security.nl comment
// bodies are attacker-influenced text (any anonymous visitor can post, after
// a captcha that we do not defeat but which is trivially solvable by a human
// with a script bridge), and the rendered page lives on our own origin. The
// rule is an allowlist, applied by walking the parsed tree: everything not
// explicitly kept is dropped or unwrapped, and every kept attribute value is
// re-parsed as a URL before it survives.
package sanitize

import (
	"fmt"
	"net/url"
	"strings"

	"golang.org/x/net/html"
)

// keptTags are the elements whose structure survives; anything else with these
// semantics keeps only its children (unwrap), and void-like kept tags keep
// their allowed attributes.
var keptTags = map[string]bool{
	"p": true, "br": true, "a": true, "b": true, "strong": true,
	"i": true, "em": true, "u": true, "blockquote": true,
	"ul": true, "ol": true, "li": true, "h2": true, "h3": true, "h4": true,
	"img": true,
}

// droppedTags lose themselves and their entire subtree.
var droppedTags = map[string]bool{
	"script": true, "style": true, "iframe": true, "frame": true,
	"object": true, "embed": true, "form": true, "input": true,
	"button": true, "textarea": true, "select": true, "option": true,
	"link": true, "meta": true, "video": true, "audio": true,
	"source": true, "track": true, "canvas": true, "svg": true,
	"math": true, "noscript": true,
}

// Sanitizer rewrites upstream content HTML onto our own surface. It is not
// safe for concurrent use; one Sanitizer per render call is fine and cheap.
type Sanitizer struct {
	// Base is the upstream origin, used to resolve relative href/src.
	Base *url.URL
	// ImagePrefix, when non-empty, rewrites /image/view/{id} into this
	// prefix, e.g. "/img". Images that do not match the prefix pattern are
	// left as absolute upstream URLs.
	ImagePrefix string
}

// Result is a sanitized fragment plus what was removed, for logging.
type Result struct {
	HTML           string
	DroppedScripts int
	DroppedURLs    int
}

// Fragment sanitizes an HTML fragment (an article body or a comment body).
func (s *Sanitizer) Fragment(in string) (Result, error) {
	doc, err := html.Parse(strings.NewReader(wrap(in)))
	if err != nil {
		return Result{}, fmt.Errorf("sanitize: parse fragment: %w", err)
	}
	body := findElement(doc, "body")
	if body == nil {
		return Result{}, fmt.Errorf("sanitize: fragment has no body")
	}
	res := Result{}
	// The wrapper div is the only child; walk its children. walk recurses
	// before deciding to drop or unwrap, so every node that ends up in the
	// tree has been filtered in place.
	wrapper := body.FirstChild
	if wrapper == nil {
		return res, nil
	}
	for c := wrapper.FirstChild; c != nil; {
		next := c.NextSibling
		s.walk(c, &res)
		c = next
	}
	var b strings.Builder
	for c := wrapper.FirstChild; c != nil; c = c.NextSibling {
		if err := html.Render(&b, c); err != nil {
			return Result{}, fmt.Errorf("sanitize: render fragment: %w", err)
		}
	}
	res.HTML = b.String()
	return res, nil
}

// walk applies the allowlist at n and below, mutating the tree in place:
// dropped nodes are detached, unwrapped nodes are hoisted, so text is never
// lost except inside droppedTags subtrees.
func (s *Sanitizer) walk(n *html.Node, res *Result) {
	if n.Type == html.TextNode {
		return
	}
	if n.Type != html.ElementNode {
		// Comments, doctype and anything else: only text and allowlisted
		// elements may survive.
		n.Parent.RemoveChild(n)
		return
	}
	tag := n.Data
	if droppedTags[tag] {
		if tag == "script" || tag == "noscript" {
			res.DroppedScripts++
		}
		n.Parent.RemoveChild(n)
		return
	}

	// Children first: hoisting relies on subtrees already being filtered.
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		s.walk(c, res)
		c = next
	}

	if !keptTags[tag] {
		// div/span/font/center and anything unknown: children survive, the
		// element itself does not. Dropping the node while keeping its text
		// is the conservative reading of an allowlist.
		s.unwrap(n)
		return
	}

	// keptTags: filter attributes.
	var attrs []html.Attribute
	for _, a := range n.Attr {
		key := strings.ToLower(a.Key)
		switch {
		case strings.HasPrefix(key, "on"):
			continue
		case key == "href":
			if u, ok := s.link(a.Val); ok {
				attrs = append(attrs, html.Attribute{Key: "href", Val: u})
			} else {
				res.DroppedURLs++
			}
		case key == "src":
			if u, ok := s.image(a.Val); ok {
				attrs = append(attrs, html.Attribute{Key: "src", Val: u})
			} else {
				res.DroppedURLs++
			}
		case key == "alt":
			attrs = append(attrs, html.Attribute{Key: "alt", Val: truncate(a.Val, 300)})
		case key == "title":
			attrs = append(attrs, html.Attribute{Key: "title", Val: truncate(a.Val, 300)})
		case key == "target" && strings.EqualFold(a.Val, "_blank"):
			attrs = append(attrs, html.Attribute{Key: "target", Val: "_blank"})
		case key == "rel":
			attrs = append(attrs, html.Attribute{Key: "rel", Val: "noopener noreferrer"})
		}
		// Everything else (style, class, id, width, ...) is dropped.
	}
	if tag == "a" && !hasAttr(attrs, "href") {
		// An anchor with no surviving href is just styled text: unwrap it
		// rather than emit a dead link.
		s.unwrap(n)
		return
	}
	if tag == "img" && !hasAttr(attrs, "src") {
		n.Parent.RemoveChild(n)
		return
	}
	// External links are always noopened, even when upstream omitted rel.
	if tag == "a" && hasAttr(attrs, "href") {
		if href := attrVal(attrs, "href"); isExternal(href, s.Base) && !hasAttr(attrs, "rel") {
			attrs = append(attrs, html.Attribute{Key: "rel", Val: "noopener noreferrer"})
		}
	}
	n.Attr = attrs
}

func (s *Sanitizer) unwrap(n *html.Node) {
	// Detach children first: html.Render of n after removal is avoided by
	// hoisting them to n's position in the parent.
	var kids []*html.Node
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		kids = append(kids, c)
	}
	for _, k := range kids {
		n.RemoveChild(k)
	}
	p := n.Parent
	if p == nil {
		return
	}
	prev := n.PrevSibling
	for _, k := range kids {
		if prev == nil {
			p.InsertBefore(k, n)
		} else {
			p.InsertBefore(k, prev.NextSibling)
		}
		prev = k
	}
	p.RemoveChild(n)
}

// link resolves an href against the upstream base and returns a safe absolute
// URL, or false when the scheme is not http(s).
func (s *Sanitizer) link(raw string) (string, bool) {
	u, ok := s.resolve(raw)
	if !ok {
		return "", false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", false
	}
	// Internal article links stay on the proxy: upstream pages have no
	// mobile layout, which is the entire reason this service exists.
	if strings.EqualFold(u.Host, s.Base.Host) && strings.HasPrefix(u.Path, "/posting/") {
		return u.RequestURI(), true
	}
	return u.String(), true
}

// ImageURL resolves a standalone image reference (e.g. the article lead
// image, which upstream places outside the body div) under exactly the rules
// the walker applies to <img src>.
func (s *Sanitizer) ImageURL(raw string) (string, bool) {
	return s.image(raw)
}

// image is link plus the image-proxy rewrite for /image/view/{id} paths.
func (s *Sanitizer) image(raw string) (string, bool) {
	u, ok := s.resolve(raw)
	if !ok {
		return "", false
	}
	if s.ImagePrefix != "" && strings.HasPrefix(u.Path, "/image/view/") {
		out := s.ImagePrefix + strings.TrimPrefix(u.Path, "/image/view")
		if u.RawQuery != "" {
			out += "?" + u.RawQuery
		}
		return out, true
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", false
	}
	return u.String(), true
}

func (s *Sanitizer) resolve(raw string) (*url.URL, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, false
	}
	// Collapse tabs/newlines that some filters miss (javascript:\tabalert).
	clean := strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, raw)
	u, err := url.Parse(clean)
	if err != nil {
		return nil, false
	}
	if u.Scheme != "" {
		lower := strings.ToLower(u.Scheme)
		if lower != "http" && lower != "https" {
			return nil, false
		}
		return u, true
	}
	rel, err := url.Parse(clean)
	if err != nil {
		return nil, false
	}
	return s.Base.ResolveReference(rel), true
}

func isExternal(href string, base *url.URL) bool {
	u, err := url.Parse(href)
	if err != nil || u.Host == "" {
		return false
	}
	return !strings.EqualFold(u.Host, base.Host)
}

func hasAttr(attrs []html.Attribute, key string) bool {
	for _, a := range attrs {
		if a.Key == key {
			return true
		}
	}
	return false
}

func attrVal(attrs []html.Attribute, key string) string {
	for _, a := range attrs {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// Cut at a rune boundary to never emit partial UTF-8.
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func findElement(n *html.Node, tag string) *html.Node {
	if n.Type == html.ElementNode && n.Data == tag {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := findElement(c, tag); found != nil {
			return found
		}
	}
	return nil
}

func wrap(in string) string { return "<html><body><div>" + in + "</div></body></html>" }
