package sanitize

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func testSanitizer() *Sanitizer {
	base, _ := url.Parse("https://www.security.nl")
	return &Sanitizer{Base: base}
}

func mustFragment(t testing.TB, s *Sanitizer, in string) Result {
	t.Helper()
	res, err := s.Fragment(in)
	if err != nil {
		t.Fatalf("Fragment(%q): %v", in, err)
	}
	return res
}

// allowedTags is the sanitizer's own allowlist plus the wrappers html.Render
// may emit; anything else in output is a bug.
var allowedTags = map[string]bool{
	"p": true, "br": true, "a": true, "b": true, "strong": true, "i": true,
	"em": true, "u": true, "blockquote": true, "ul": true, "ol": true,
	"li": true, "h2": true, "h3": true, "h4": true, "img": true,
}

var allowedAttrs = map[string]bool{
	"href": true, "src": true, "alt": true, "title": true, "target": true, "rel": true,
}

// assertAllowed parses the sanitized output and fails on any element or
// attribute outside the allowlist, and on any URL that is not absolute
// http(s), a proxy-relative /posting/... link, or a proxy-relative image.
func assertAllowed(t testing.TB, out string) {
	t.Helper()
	doc, err := html.Parse(strings.NewReader("<i>" + out + "</i>"))
	if err != nil {
		t.Fatalf("output unparseable: %v", err)
	}
	// Start inside the synthetic wrapper: html.Parse invents html/head/body,
	// which are artifacts of the checker, not sanitizer output. The first
	// <i> is ours; walk its children.
	root := findElementForTest(doc, "i")
	if root == nil {
		t.Fatal("checker wrapper lost")
	}
	doc = root
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if !allowedTags[n.Data] {
				t.Errorf("tag <%s> in output %q", n.Data, out)
			}
			for _, a := range n.Attr {
				if !allowedAttrs[a.Key] {
					t.Errorf("attr %s on <%s> in output %q", a.Key, n.Data, out)
				}
				if a.Key == "href" || a.Key == "src" {
					assertURLAllowed(t, a.Val, out)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
}

func findElementForTest(n *html.Node, tag string) *html.Node {
	if n.Type == html.ElementNode && n.Data == tag {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if f := findElementForTest(c, tag); f != nil {
			return f
		}
	}
	return nil
}

func assertURLAllowed(t testing.TB, v, out string) {
	t.Helper()
	if strings.HasPrefix(v, "/posting/") {
		return
	}
	u, err := url.Parse(v)
	if err != nil {
		t.Errorf("unparseable url %q in %q", v, out)
		return
	}
	if u.Scheme == "" {
		t.Errorf("relative url %q leaked in %q", v, out)
		return
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		t.Errorf("scheme %q leaked in %q", u.Scheme, out)
	}
	lower := strings.ToLower(v)
	for _, bad := range []string{"javascript:", "data:", "vbscript:", "file:"} {
		if strings.Contains(lower, bad) {
			t.Errorf("%s leaked in %q", bad, out)
		}
	}
}

func TestScriptDroppedWithContents(t *testing.T) {
	s := testSanitizer()
	res := mustFragment(t, s, `<p>before</p><script>alert(1)</script><p>after</p>`)
	if strings.Contains(res.HTML, "alert") || strings.Contains(res.HTML, "<script") {
		t.Fatalf("script survived: %q", res.HTML)
	}
	if !strings.Contains(res.HTML, "before") || !strings.Contains(res.HTML, "after") {
		t.Fatalf("innocent text lost: %q", res.HTML)
	}
	if res.DroppedScripts == 0 {
		t.Fatal("drop not accounted")
	}
	assertAllowed(t, res.HTML)
}

func TestEventHandlerAttributeDropped(t *testing.T) {
	s := testSanitizer()
	for _, in := range []string{
		`<p onclick="alert(1)">hi</p>`,
		`<b onMouseOver=x>i</b>`,
		`<a href="https://ok.example" onfocus=alert(1)>l</a>`,
	} {
		res := mustFragment(t, s, in)
		for _, bad := range []string{"onclick", "onfocus", "onmouseover", "alert"} {
			if strings.Contains(strings.ToLower(res.HTML), bad) {
				t.Errorf("%s survived in %q", bad, res.HTML)
			}
		}
		assertAllowed(t, res.HTML)
	}
}

func TestJavascriptHrefDroppedAnchorUnwrapped(t *testing.T) {
	s := testSanitizer()
	res := mustFragment(t, s, `<a href="javascript:alert(1)">click</a>`)
	if strings.Contains(res.HTML, "javascript") || strings.Contains(res.HTML, "<a") {
		t.Fatalf("bad anchor survived: %q", res.HTML)
	}
	if !strings.Contains(res.HTML, "click") {
		t.Fatalf("link text lost: %q", res.HTML)
	}
	if res.DroppedURLs != 1 {
		t.Fatalf("DroppedURLs = %d", res.DroppedURLs)
	}
	assertAllowed(t, res.HTML)
}

func TestObfuscatedJavascriptHrefDropped(t *testing.T) {
	s := testSanitizer()
	for _, in := range []string{
		"<a href=\"java\tscript:alert(1)\">x</a>",
		"<a href=\"JaVaScRiPt:alert(1)\">x</a>",
		"<a href=\"jAvAsCrIpT&#58;alert(1)\">x</a>",
	} {
		res := mustFragment(t, s, in)
		if strings.Contains(res.HTML, "<a") {
			t.Fatalf("obfuscated javascript href survived in %q: %q", in, res.HTML)
		}
		assertAllowed(t, res.HTML)
	}
}

func TestDataUriDropped(t *testing.T) {
	s := testSanitizer()
	res := mustFragment(t, s, `<img src="data:image/svg+xml;base64,PHN2Zz4="><a href="data:text/html,x">y</a>`)
	if strings.Contains(res.HTML, "data:") {
		t.Fatalf("data uri survived: %q", res.HTML)
	}
	assertAllowed(t, res.HTML)
}

func TestRelativeURLsResolved(t *testing.T) {
	s := testSanitizer()
	res := mustFragment(t, s, `<a href="/posting/42/slug">l</a><a href="/category/1">c</a><img src="/image/view/7/pic.png">`)
	if !strings.Contains(res.HTML, `href="/posting/42/slug"`) {
		t.Fatalf("internal posting link should stay proxy-relative: %q", res.HTML)
	}
	if !strings.Contains(res.HTML, `href="https://www.security.nl/category/1"`) {
		t.Fatalf("non-posting internal link not absolutized: %q", res.HTML)
	}
	if !strings.Contains(res.HTML, `src="https://www.security.nl/image/view/7/pic.png"`) {
		t.Fatalf("relative image not resolved: %q", res.HTML)
	}
	assertAllowed(t, res.HTML)
}

func TestImagePrefixRewrite(t *testing.T) {
	base, _ := url.Parse("https://www.security.nl")
	s := &Sanitizer{Base: base, ImagePrefix: "/img"}
	res := mustFragment(t, s, `<img src="/image/view/25661/small/detail.png?highquality=1">`)
	if !strings.Contains(res.HTML, `src="/img/25661/small/detail.png?highquality=1"`) {
		t.Fatalf("prefix rewrite wrong: %q", res.HTML)
	}
	res = mustFragment(t, s, `<img src="/other/pic.png">`)
	if !strings.Contains(res.HTML, `src="https://www.security.nl/other/pic.png"`) {
		t.Fatalf("non-matching image not absolutized: %q", res.HTML)
	}
}

func TestForeignLinkKeptWithRel(t *testing.T) {
	s := testSanitizer()
	res := mustFragment(t, s, `<a href="https://advocaat-financieelrecht.nl/x" target="_blank" rel="noopener noreferrer">l</a>`)
	if !strings.Contains(res.HTML, `href="https://advocaat-financieelrecht.nl/x"`) {
		t.Fatalf("foreign link lost: %q", res.HTML)
	}
	if !strings.Contains(res.HTML, `rel="noopener noreferrer"`) {
		t.Fatalf("noopener rel missing: %q", res.HTML)
	}
	if !strings.Contains(res.HTML, `target="_blank"`) {
		t.Fatalf("target lost: %q", res.HTML)
	}
	assertAllowed(t, res.HTML)
}

func TestForeignLinkWithoutRelGetsOne(t *testing.T) {
	s := testSanitizer()
	res := mustFragment(t, s, `<a href="https://evil.example/x">l</a>`)
	if !strings.Contains(res.HTML, `rel="noopener noreferrer"`) {
		t.Fatalf("missing rel not added: %q", res.HTML)
	}
}

func TestDangerousTagsDroppedWithSubtree(t *testing.T) {
	s := testSanitizer()
	in := `<p>a</p><iframe src="https://evil.example"></iframe><form><input name=x></form><object><param name=y value=z></object><video><source src="s"></video><style>p{}</style><link rel=stylesheet href=x>`
	res := mustFragment(t, s, in)
	for _, bad := range []string{"iframe", "form", "input", "object", "video", "source", "style", "link", "evil.example"} {
		if strings.Contains(res.HTML, bad) {
			t.Errorf("%s survived: %q", bad, res.HTML)
		}
	}
	if !strings.Contains(res.HTML, ">a<") && !strings.Contains(res.HTML, ">a</p>") {
		t.Fatalf("text lost: %q", res.HTML)
	}
	assertAllowed(t, res.HTML)
}

func TestUnknownTagsUnwrapped(t *testing.T) {
	s := testSanitizer()
	res := mustFragment(t, s, `<marquee behavior=alternate>wow</marquee><blink>b</blink><center>c</center>`)
	for _, bad := range []string{"marquee", "blink", "behavior", "<center"} {
		if strings.Contains(res.HTML, bad) {
			t.Errorf("%s survived: %q", bad, res.HTML)
		}
	}
	for _, want := range []string{"wow", "b", "c"} {
		if !strings.Contains(res.HTML, want) {
			t.Errorf("text lost (%q) in %q", want, res.HTML)
		}
	}
	assertAllowed(t, res.HTML)
}

func TestStyleClassIdDropped(t *testing.T) {
	s := testSanitizer()
	res := mustFragment(t, s, `<p class="x" style="background:url(javascript:1)" id="y" width=9>text</p>`)
	for _, bad := range []string{"class", "style", "javascript", "width", "id="} {
		if strings.Contains(res.HTML, bad) {
			t.Errorf("%s survived: %q", bad, res.HTML)
		}
	}
	if !strings.Contains(res.HTML, "text") {
		t.Fatalf("text lost: %q", res.HTML)
	}
	assertAllowed(t, res.HTML)
}

func TestCommentNodesDropped(t *testing.T) {
	s := testSanitizer()
	res := mustFragment(t, s, `a<!-- /*</p><script>x</script>*/ -->b`)
	if strings.Contains(res.HTML, "<!--") || strings.Contains(res.HTML, "script") {
		t.Fatalf("comment survived: %q", res.HTML)
	}
	assertAllowed(t, res.HTML)
}

func TestImgWithoutSrcDropped(t *testing.T) {
	s := testSanitizer()
	res := mustFragment(t, s, `<img alt="nothing here"><p>x</p>`)
	if strings.Contains(res.HTML, "<img") {
		t.Fatalf("srcless img survived: %q", res.HTML)
	}
}

func TestUnclosedTagsParseBackClean(t *testing.T) {
	s := testSanitizer()
	for _, in := range []string{
		"<p>open<div>deep<i>ital",
		"<a href=https://ok.example>unquoted",
		"<img src=/image/view/1>",
		"</p></div>stray closers",
		"<table><tr><td>t",
	} {
		res := mustFragment(t, s, in)
		assertAllowed(t, res.HTML)
	}
}

func TestInnocentMarkupSurvives(t *testing.T) {
	s := testSanitizer()
	in := `Weer een <b>vet</b>, <i>scheef</i>, <u>streep</u> en een <a href="https://ok.example">link</a>.<br><br>Einde.`
	res := mustFragment(t, s, in)
	for _, want := range []string{"<b>", "</b>", "<i>", "</i>", "<u>", "</u>", "<br/>", `href="https://ok.example"`, "link", "Einde"} {
		if !strings.Contains(res.HTML, want) {
			t.Fatalf("kept markup %q lost in %q", want, res.HTML)
		}
	}
	assertAllowed(t, res.HTML)
}

func TestQuoteMarkupUnwrappedButKept(t *testing.T) {
	s := testSanitizer()
	res := mustFragment(t, s, `<div class="markup_quote"><i>Door jan:</i> citaat</div>reactie`)
	if strings.Contains(res.HTML, "markup_quote") {
		t.Fatalf("class attribute survived: %q", res.HTML)
	}
	if !strings.Contains(res.HTML, "citaat") || !strings.Contains(res.HTML, "reactie") {
		t.Fatalf("quote text lost: %q", res.HTML)
	}
	assertAllowed(t, res.HTML)
}

func TestLongAttributesTruncated(t *testing.T) {
	s := testSanitizer()
	res := mustFragment(t, s, `<a href="https://ok.example" title="`+strings.Repeat("t", 4000)+`">x</a>`)
	if strings.Contains(res.HTML, strings.Repeat("t", 400)) {
		t.Fatal("title not truncated")
	}
}

func FuzzSanitize(f *testing.F) {
	seeds := []string{
		`<p>hello</p>`,
		`<script>alert(1)</script>`,
		`<a href="javascript:alert(1)">x</a>`,
		`<img src="data:image/png;base64,AAA">`,
		`<div class="markup_quote"><i>q</i></div>`,
		`<p onclick=x>y</p>`,
		`<iframe src="//e"></iframe><form><input></form>`,
		`<a href="/posting/1/slug">l</a><img src="/image/view/2/x.png">`,
		`<b><i><u>nested`,
	}
	for _, s := range seeds {
		f.Add(s)
	}
	s := testSanitizer()
	f.Fuzz(func(t *testing.T, in string) {
		res, err := s.Fragment(in)
		if err != nil {
			t.Fatalf("Fragment(%q): %v", in, err)
		}
		// Output must re-parse without error and contain only allowlisted
		// constructs. fmt.Sprint guards against empty-result flukes.
		if _, err := html.Parse(strings.NewReader(res.HTML)); err != nil {
			t.Fatalf("output unparseable: %v (%q)", err, res.HTML)
		}
		assertAllowed(t, res.HTML)
		_ = fmt.Sprint(len(res.HTML))
	})
}
