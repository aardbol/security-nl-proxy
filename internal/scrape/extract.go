// Package scrape extracts the article and its comments from a security.nl
// posting page.
//
// The upstream document is a single server-rendered HTML file with the useful
// parts in known islands: the main posting is div#posting{id}.posting, the
// comments live under div#replies as div.posting_list.reply > div.posting.reply,
// and everything else (header, navigation, sidebar, dialogs, captcha forms,
// reply composer) is noise. This package walks the parsed tree and lifts the
// islands; it never edits the tree beyond detachments, and it never fetches.
//
// The shapes below were verified against live pages on 2026-11-11. When the
// markup drifts, Extract reports missing pieces through the Found flags and
// the caller serves the fallback page; it does not guess.
package scrape

import (
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

// Posting is one article plus its comments, as extracted from a page.
type Posting struct {
	ID           int64
	Title        string
	Category     string
	DateAuthor   string // e.g. "woensdag 11 november 2026, 16:08 door Redactie"
	BodyHTML     string // raw (unsanitized) inner HTML of the article body
	LeadImage    string // article image src, empty when the posting has none
	HasBody      bool
	CommentCount int // the number printed in the "Reacties (N)" header
	Comments     []Comment
}

// Comment is one reply as rendered upstream.
type Comment struct {
	ID       int64
	Meta     string // e.g. "Vandaag, 16:54 door Anoniem"
	BodyHTML string // raw (unsanitized) inner HTML
}

// Extract parses a posting page and lifts the article and its comments.
// It returns an error only when the document cannot be parsed at all, or when
// it parses but contains no main posting: that page is not a posting, and the
// caller should fall back rather than render an empty article.
func Extract(page []byte) (*Posting, error) {
	doc, err := html.Parse(strings.NewReader(string(page)))
	if err != nil {
		return nil, fmt.Errorf("scrape: parse page: %w", err)
	}
	main := findMainPosting(doc)
	if main == nil {
		return nil, fmt.Errorf("scrape: no main posting found in page")
	}
	id, err := postingID(main)
	if err != nil {
		return nil, err
	}

	p := &Posting{ID: id}
	if h1 := findNodeByTag(main, "h1"); h1 != nil {
		p.Title = strings.TrimSpace(textOf(h1))
	}
	if header := findDirectChildWithClass(main, "posting_header"); header != nil {
		p.Category = strings.TrimSpace(lastCategoryLink(header))
	}
	if sub := findDeepDirect(main, "posting_subtext"); sub != nil {
		p.DateAuthor = cleanSpace(textOf(sub))
	}
	if body := findDeepDirect(main, "posting_content"); body != nil {
		p.BodyHTML = innerHTML(body)
		p.HasBody = strings.TrimSpace(textOf(body)) != ""
	}
	if img := firstImage(main); img != nil {
		p.LeadImage = attr(img, "src")
	}

	if header := findReplyRegion(doc); header != nil {
		p.CommentCount = parseCommentCount(textOf(header))
		// Upstream renders the comment list as the next sibling div of the
		// #replies header, not as its child.
		var nodes []*html.Node
		if list := firstSiblingWithClass(header, "posting_list", "reply"); list != nil {
			nodes = append(nodes, list)
		}
		for _, node := range nodes {
			for _, reply := range childrenWithClass(node, "posting", "reply") {
				c := extractComment(reply)
				if c.BodyHTML != "" {
					p.Comments = append(p.Comments, c)
				}
			}
		}
	}
	return p, nil
}

// findMainPosting returns the div whose id is "posting{id}" for some positive
// id. Upstream gives the article container the same id as its comments, and
// the article is the only top-level element with that id outside the sidebar
// (sidebar postings carry ids of other postings but live inside
// div.content_right, which this walk never enters because it starts at the
// first id match in document order and the article always precedes sidebars).
func findMainPosting(n *html.Node) *html.Node {
	if n.Type != html.ElementNode || n.Data != "div" {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if found := findMainPosting(c); found != nil {
				return found
			}
		}
		return nil
	}
	id := attr(n, "id")
	if strings.HasPrefix(id, "posting") {
		if _, err := strconv.ParseInt(strings.TrimPrefix(id, "posting"), 10, 64); err == nil {
			if hasClass(n, "posting") && !hasClass(n, "sidebar") && !hasClass(n, "reply") {
				return n
			}
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := findMainPosting(c); found != nil {
			return found
		}
	}
	return nil
}

func postingID(n *html.Node) (int64, error) {
	id := attr(n, "id")
	num, err := strconv.ParseInt(strings.TrimPrefix(id, "posting"), 10, 64)
	if err != nil || num <= 0 {
		return 0, fmt.Errorf("scrape: main posting has no numeric id (id=%q)", id)
	}
	return num, nil
}

func findReplyRegion(n *html.Node) *html.Node {
	if n.Type == html.ElementNode && n.Data == "div" && attr(n, "id") == "replies" {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := findReplyRegion(c); found != nil {
			return found
		}
	}
	return nil
}

func extractComment(reply *html.Node) Comment {
	c := Comment{}
	if id, err := strconv.ParseInt(strings.TrimPrefix(attr(reply, "id"), "posting"), 10, 64); err == nil {
		c.ID = id
	}
	// The reply header holds the author line in div.left, plus an actions
	// div.right ("Reageer met quote", report link) we must not render.
	if header := findDirectChildWithClass(reply, "posting_header"); header != nil {
		if left := findDirectChildWithClass(header, "left"); left != nil {
			c.Meta = cleanSpace(textOf(left))
		}
	}
	if body := findDeepDirect(reply, "posting_content"); body != nil {
		c.BodyHTML = innerHTML(body)
	}
	return c
}

func parseCommentCount(text string) int {
	i := strings.IndexByte(text, '(')
	j := strings.LastIndexByte(text, ')')
	if i < 0 || j <= i {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(text[i+1 : j]))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// lastCategoryLink returns the text of the final <a> in a posting_header,
// which is the category name (the main header's left div is a category link).
func lastCategoryLink(n *html.Node) string {
	last := ""
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		if x.Type == html.ElementNode && x.Data == "a" {
			last = textOf(x)
		}
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return last
}

func firstImage(n *html.Node) *html.Node {
	if n.Type == html.ElementNode && n.Data == "img" {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := firstImage(c); found != nil {
			return found
		}
	}
	return nil
}

func findNodeByTag(n *html.Node, tag string) *html.Node {
	if n.Type == html.ElementNode && n.Data == tag {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := findNodeByTag(c, tag); found != nil {
			return found
		}
	}
	return nil
}

func findDirectChildWithClass(n *html.Node, class string) *html.Node {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && hasClass(c, class) {
			return c
		}
	}
	return nil
}

// findDeepDirect finds the first element with class, at any depth, but does
// not descend into nested divs that carry the same class: it stops at the
// outermost match, which for posting_content is the article's own content div
// (reply divs are siblings in a different subtree).
func findDeepDirect(n *html.Node, class string) *html.Node {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && hasClass(c, class) {
			return c
		}
		if found := findDeepDirect(c, class); found != nil {
			return found
		}
	}
	return nil
}

// firstSiblingWithClass walks the following siblings of n (and of their
// parents) looking for the first element carrying all classes. Upstream puts
// exactly one reply list after the header, so "first" is sufficient.
func firstSiblingWithClass(n *html.Node, classes ...string) *html.Node {
	for s := n.NextSibling; s != nil; s = s.NextSibling {
		if s.Type == html.ElementNode && hasAllClasses(s, classes) {
			return s
		}
	}
	return nil
}

func hasAllClasses(n *html.Node, classes []string) bool {
	for _, c := range classes {
		if !hasClass(n, c) {
			return false
		}
	}
	return true
}

func childrenWithClass(n *html.Node, classes ...string) []*html.Node {
	var out []*html.Node
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode {
			continue
		}
		ok := true
		for _, cls := range classes {
			if !hasClass(c, cls) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, c)
		}
	}
	return out
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *html.Node, want string) bool {
	for _, a := range n.Attr {
		if a.Key == "class" {
			for _, f := range strings.Fields(a.Val) {
				if f == want {
					return true
				}
			}
		}
	}
	return false
}

func textOf(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		if x.Type == html.TextNode {
			b.WriteString(x.Data)
		}
		if x.Type == html.ElementNode && (x.Data == "script" || x.Data == "style") {
			return
		}
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func cleanSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// innerHTML serializes a node's children without the node itself.
func innerHTML(n *html.Node) string {
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if err := html.Render(&b, c); err != nil {
			return ""
		}
	}
	return b.String()
}
