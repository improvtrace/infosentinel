package page

import (
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/tomasgdl/infosentinel/backend/pkg/htmltext"
)

// Article text extraction parameters.
const (
	// minParagraphChars is the minimum number of characters for a paragraph to take part in scoring: shorter ones are mostly headings, buttons or bylines.
	minParagraphChars = 25
	// siblingShare is the share of the score that a sibling node needs to be merged into the article text: the article text is often split across several sibling containers.
	siblingShare = 0.2
	// minYear is the earliest publish year that can be trusted: anything earlier is mostly a placeholder date from the template.
	minYear = 1995
	// leadInMaxChars is the maximum number of characters of the article lead-in (the title plus the byline, the time and so on); anything longer is mostly other content.
	leadInMaxChars = 200
	// lookBackMax is the maximum number of sibling nodes to look back over on the same level.
	lookBackMax = 3
	// climbMax is the maximum number of levels to climb when looking for the article lead-in.
	climbMax = 2
)

// dateLikeRe matches a date with a year, optionally with hours, minutes and seconds: it is used as a fallback to parse the publish time from the time line in the article lead-in.
var dateLikeRe = regexp.MustCompile(`\d{4}[-/年]\d{1,2}[-/月]\d{1,2}日?(?:\s+\d{1,2}:\d{2}(?::\d{2})?)?`)

// headingAtoms lists the elements that are headings.
var headingAtoms = map[atom.Atom]bool{
	atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true,
}

// boilerplateAtoms lists the elements that are not article text; they are removed as a whole before extraction.
var boilerplateAtoms = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Template: true, atom.Svg: true,
	atom.Iframe: true, atom.Form: true, atom.Nav: true, atom.Aside: true, atom.Button: true,
	atom.Select: true, atom.Textarea: true, atom.Input: true,
}

// chromeAtoms lists the page header and footer: a header inside the article container may carry the title and the time, so they are removed only when falling back to the whole page.
var chromeAtoms = map[atom.Atom]bool{atom.Header: true, atom.Footer: true}

// contentAtoms lists the elements that are content in themselves: headings, figures, code, time and so on.
var contentAtoms = map[atom.Atom]bool{
	atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true,
	atom.Figure: true, atom.Figcaption: true, atom.Img: true, atom.Hr: true,
	atom.Time: true, atom.Code: true, atom.Del: true, atom.Ins: true,
}

// linkSensitiveAtoms lists the elements that may be either article text or a list of links; they are judged by the share of link text.
var linkSensitiveAtoms = map[atom.Atom]bool{
	atom.P: true, atom.Pre: true, atom.Blockquote: true,
	atom.Ul: true, atom.Ol: true, atom.Dl: true, atom.Table: true,
}

// containerAtoms lists the elements that are block containers with no semantics of their own; they are judged by whether they have content descendants.
var containerAtoms = map[atom.Atom]bool{
	atom.Div: true, atom.Section: true, atom.Article: true, atom.Main: true, atom.Center: true,
	atom.Header: true, atom.Footer: true,
}

// unlikelyRe matches class / id names that are common on non-article containers (comment sections, sidebars, recommendations, ads and so on).
var unlikelyRe = regexp.MustCompile(`(?i)comment|sidebar|footer|footnote|masthead|related|promo|sponsor|widget|breadcrumb|share|menu|navbar|popup|advert|banner`)

// likelyRe matches names that are common on article containers: when it matches, the node is no longer excluded by unlikelyRe.
var likelyRe = regexp.MustCompile(`(?i)article|content|main|entry|post|text|body`)

// publishedMeta lists the names of the meta attributes that carry the publish time.
var publishedMeta = map[string]bool{
	"article:published_time": true, "datePublished": true, "publishdate": true, "publish_date": true,
	"pubdate": true, "date": true, "dc.date.issued": true, "weibo:article:create_at": true, "datpubtime": true,
}

// datePublishedRe extracts the publish time from structured data.
var datePublishedRe = regexp.MustCompile(`"datePublished"\s*:\s*"([^"]+)"`)

// timeLayouts lists the time layouts tried in turn; ones without a time zone are interpreted as UTC.
var timeLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05",
	"2006-01-02T15:04",
	"2006-01-02 15:04",
	"2006/01/02 15:04:05",
	"2006/01/02",
	"2006-01-02",
	"2006年1月2日 15:04:05",
	"2006年1月2日 15:04",
	"2006年1月2日",
	"Jan 2, 2006 15:04:05",
	"Jan 2, 2006",
	"January 2, 2006",
	"2 Jan 2006 15:04:05 MST",
	"2 Jan 2006",
	"02 Jan 2006 15:04:05 -0700",
	"Mon, 2 Jan 2006 15:04:05 MST",
	time.RFC1123Z,
	time.RFC1123,
}

// extract extracts the title, the publish time and the plain text of the article from a
// page document. host is the host the page lives on, used to recognize the site name at
// the end of <title>.
//
// The article text extraction is modeled on the Readability algorithm: a long enough
// paragraph adds to the score of its container, and higher-level containers share the
// score at decreasing ratios; paragraphs with a high share of link text lose points. The
// container with the highest score is taken, the article lead-in above it and the sibling
// nodes with similar scores are merged in, and then the non-article parts inside are
// cleaned out.
// When the page is not laid out with paragraph tags there is no container to score, and
// it falls back to a semantic container or the whole page.
func extract(doc *html.Node, host string) (title string, published time.Time, text string) {
	body := findElement(doc, atom.Body)
	if body == nil {
		return "", time.Time{}, ""
	}
	// The publish time and structured data are looked for before pruning: they often sit in navigation or script nodes
	published = findPublished(doc)
	timeHint := time.Time{}
	if published.IsZero() {
		timeHint = findTimeHint(body)
	}
	prune(body, boilerplateAtoms)

	article, lead := grabArticle(body)
	if article != nil {
		// Two fallbacks when the page declares no publish time: the time line in the article lead-in, then elements named like a time
		if published.IsZero() {
			published = parseTime(dateLikeRe.FindString(lead))
		}
		if published.IsZero() {
			published = timeHint
		}
		return articleTitle(doc, article, host), published, htmltext.Text(nodeHTML(article))
	}

	target := findElement(body, atom.Article)
	if target == nil {
		target = findElement(body, atom.Main)
	}
	if target == nil {
		target = findByRole(body, "main")
	}
	if target == nil {
		target = body
	}
	prune(target, chromeAtoms)
	return articleTitle(doc, nil, host), firstTime(published, timeHint), htmltext.Text(nodeHTML(target))
}

// firstTime returns the first non-zero time; it returns the zero value when all of them are zero.
func firstTime(times ...time.Time) time.Time {
	for _, t := range times {
		if !t.IsZero() {
			return t
		}
	}
	return time.Time{}
}

// grabArticle finds the container holding the article text: it merges in the sibling nodes
// with similar scores and the article lead-in above, then cleans the non-article nodes out
// of it. The second return value is the text of those short sibling nodes above the
// container (title, time, byline), used as a fallback for parsing the publish time. It
// returns nil when there is no paragraph to score, and the caller falls back to other
// means.
//
// The top scorer is often an outer container wrapping a few paragraphs of article text
// (each paragraph adds to its score), so it cannot be used directly: first the siblings
// with similar scores are merged in, then the parts inside that score too low or are
// mostly links are cleaned out.
func grabArticle(body *html.Node) (*html.Node, string) {
	scores := map[*html.Node]float64{}
	for _, p := range paragraphs(body) {
		score := paragraphScore(p)
		// The parent gets the full score, the grandparent half, and the level above that a quarter
		for anc, share := p.Parent, 1.0; anc != nil && share >= 0.25; anc, share = anc.Parent, share/2 {
			if anc.Type != html.ElementNode || unlikely(anc) {
				continue
			}
			scores[anc] += score * share
		}
	}

	top := bestNode(body, scores)
	if top == nil {
		return nil, ""
	}
	topScore := scores[top]

	// The merged nodes hang under a newly created container: a node can have only one parent, so moving is enough.
	// The original siblings are walked in document order, the article container appears at its own position, and the order stays intact after merging
	parent := top.Parent
	// The article's title, time and byline usually sit right above the article container. Nodes with a heading are merged into the article text as the first line;
	// the text of these nodes is left for the caller to parse the publish time as a fallback
	heads, lead := findLead(top)

	merged := &html.Node{Type: html.ElementNode, DataAtom: atom.Div, Data: "div"}
	for sib := parent.FirstChild; sib != nil; {
		next := sib.NextSibling
		if sib == top {
			// The article lead-in comes before the article container in document order
			for _, h := range heads {
				move(h, merged)
			}
			move(sib, merged)
		} else if mergeable(sib, scores, topScore) {
			move(sib, merged)
		}
		sib = next
	}

	prune(merged, boilerplateAtoms)
	clean(merged, scores, topScore*siblingShare)
	return merged, lead
}

// paragraphs returns all the paragraph-like elements that are long enough: p, pre and blockquote.
func paragraphs(root *html.Node) []*html.Node {
	var out []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.DataAtom {
			case atom.P, atom.Pre, atom.Blockquote:
				if textLen(n) >= minParagraphChars {
					out = append(out, n)
				}
			case atom.Script, atom.Style:
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return out
}

// paragraphScore rates how much a paragraph looks like article text: the longer it is and the more commas it has, the more it does; the higher the share of link text, the less it does.
func paragraphScore(p *html.Node) float64 {
	length := textLen(p)
	commas := strings.Count(textOf(p), ",") + strings.Count(textOf(p), "，")
	score := 1 + float64(commas) + min(float64(length)/100, 3)
	return score * (1 - float64(linkTextLen(p))/float64(length))
}

// mergeable reports whether a sibling node belongs to the article text: either its score
// reaches 20% of the article container's, or it is a plain text paragraph right next to
// the article text (not long enough to take part in scoring, but clearly not navigation or a list).
func mergeable(sib *html.Node, scores map[*html.Node]float64, topScore float64) bool {
	if sib.Type != html.ElementNode || unlikely(sib) || boilerplateAtoms[sib.DataAtom] {
		return false
	}
	if topScore > 0 && scores[sib] >= topScore*siblingShare {
		return true
	}
	length := textLen(sib)
	return sib.DataAtom == atom.P && length >= 20 && linkTextLen(sib)*2 < length
}

// bestNode returns the node with the highest score, or nil when there is no candidate.
// On a tie it takes the one later in document order: that one can only be a descendant
// or sibling of the earlier one, and is closer to the article text than an outer container.
func bestNode(root *html.Node, scores map[*html.Node]float64) *html.Node {
	var best *html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		// Containers with a score of 0 come from link-dominated paragraphs (a 100% link share scores nothing) and are not candidates
		if score, ok := scores[n]; ok && score > 0 && (best == nil || score >= scores[best]) {
			best = n
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return best
}

// findLead looks for the article lead-in above the article container, climbing at most
// climbMax levels. It returns the nodes with a heading among them (in document order) and
// the text of all the short nodes in that area.
//
// The title does not necessarily sit right above the article container: news pages often
// put the title, the time line and the article text in the same outer container as
// separate parts, while the top scorer is only the level holding the paragraphs. So when
// there is no heading above the current level and the outer container merely wraps the
// article text, it looks one level up.
func findLead(top *html.Node) ([]*html.Node, string) {
	var (
		heads []*html.Node
		lead  []string
	)
	node := top
	for level := 0; level <= climbMax; level++ {
		parent := node.Parent
		if parent == nil || parent.DataAtom == atom.Body || parent.DataAtom == atom.Html {
			break
		}
		found := lookBack(prevSiblings(node))
		// Content at higher levels comes earlier in document order
		lead = append(texts(found), lead...)
		for _, n := range found {
			if leadIn(n) {
				heads = append(heads, n)
			}
		}
		if len(heads) > 0 || !wraps(parent, node) {
			break
		}
		node = parent
	}
	return heads, strings.Join(lead, "\n")
}

// prevSiblings returns the element siblings before the node, in document order.
func prevSiblings(node *html.Node) []*html.Node {
	var out []*html.Node
	for c := node.Parent.FirstChild; c != node; c = c.NextSibling {
		if c.Type == html.ElementNode {
			out = append(out, c)
		}
	}
	return out
}

// lookBack takes short nodes starting from the immediately preceding sibling and going
// back, stopping at the first node that is not short: further up is other content of
// the page. The result is in document order, and empty nodes do not use up a slot.
func lookBack(prevs []*html.Node) []*html.Node {
	var out []*html.Node
	for i := len(prevs) - 1; i >= 0 && len(out) < lookBackMax; i-- {
		n := prevs[i]
		if textLen(n) == 0 {
			continue
		}
		if boilerplateAtoms[n.DataAtom] || unlikely(n) || textLen(n) > leadInMaxChars {
			break
		}
		out = append(out, n)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// wraps reports whether the outer container merely wraps this node: it holds little other content besides it.
func wraps(outer, inner *html.Node) bool {
	return !unlikely(outer) && textLen(outer)-textLen(inner) <= leadInMaxChars
}

// texts returns the text of each node.
func texts(nodes []*html.Node) []string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = textOf(n)
	}
	return out
}

// leadIn reports whether a node is a heading leading into the article text: either a heading element itself, or a container with little text and a heading in it (the article lead-in).
func leadIn(n *html.Node) bool {
	if n == nil || unlikely(n) {
		return false
	}
	if headingAtoms[n.DataAtom] {
		return true
	}
	switch n.DataAtom {
	case atom.Header, atom.Div, atom.Section:
		hasHeading := false
		for _, a := range []atom.Atom{atom.H1, atom.H2, atom.H3} {
			if len(findElements(n, a)) > 0 {
				hasHeading = true
			}
		}
		return hasHeading && textLen(n) <= leadInMaxChars
	}
	return false
}

// clean removes the non-article nodes from the article container, and keeps cleaning inward in the containers that are kept.
func clean(node *html.Node, scores map[*html.Node]float64, threshold float64) {
	for c := node.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == html.ElementNode && !keepable(c, scores, threshold) {
			node.RemoveChild(c)
		} else {
			clean(c, scores, threshold)
		}
		c = next
	}
}

// keepable reports whether an element inside the article container is kept:
//   - not kept when its class / id shows that it is not article text (comment sections,
//     sidebars, ads and so on);
//   - a sub-container whose score reaches the threshold is kept as a whole;
//   - paragraphs, lists and tables go by the share of link text, and link-dominated ones
//     are not kept;
//   - content elements such as headings, figures, code and time are kept;
//   - the other block containers are kept only when they have content descendants
//     (author info, share buttons and the like are cleaned out);
//   - inline elements are kept, as they carry the words of the article text.
func keepable(n *html.Node, scores map[*html.Node]float64, threshold float64) bool {
	if unlikely(n) {
		return false
	}
	if scores[n] > 0 && scores[n] >= threshold {
		return true
	}
	switch {
	case linkSensitiveAtoms[n.DataAtom]:
		length := textLen(n)
		return length == 0 || linkTextLen(n)*2 < length
	case contentAtoms[n.DataAtom]:
		return true
	case containerAtoms[n.DataAtom]:
		return hasContentDescendant(n)
	}
	return true
}

// hasContentDescendant reports whether the subtree has a content element (paragraphs, headings, figures, code, lists, tables).
func hasContentDescendant(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode {
			continue
		}
		if contentAtoms[c.DataAtom] || linkSensitiveAtoms[c.DataAtom] || hasContentDescendant(c) {
			return true
		}
	}
	return false
}

// unlikely reports whether an element's class / id shows that it is not an article container.
func unlikely(n *html.Node) bool {
	desc := attr(n, "class") + " " + attr(n, "id")
	if desc == " " {
		return false
	}
	if likelyRe.MatchString(desc) {
		return false
	}
	return unlikelyRe.MatchString(desc)
}

// articleTitle picks the title: it uses the h1 in the article container when there is one, and otherwise the page's declared title.
func articleTitle(doc, article *html.Node, host string) string {
	if article != nil {
		if h1 := findElement(article, atom.H1); h1 != nil {
			if t := strings.TrimSpace(textOf(h1)); t != "" {
				return t
			}
		}
	}
	for _, key := range [][2]string{{"property", "og:title"}, {"name", "twitter:title"}} {
		for _, m := range findElements(doc, atom.Meta) {
			if attr(m, key[0]) == key[1] {
				if c := strings.TrimSpace(attr(m, "content")); c != "" {
					return c
				}
			}
		}
	}
	if t := findElement(doc, atom.Title); t != nil {
		return cleanTitle(strings.TrimSpace(textOf(t)), host)
	}
	return ""
}

// titleSeparators lists the separators commonly found between the title and the site name in <title>.
var titleSeparators = []string{" | ", " - ", " – ", " _ ", " :: "}

// cleanTitle removes the site name at the end of <title>: the site name often follows
// the title after a separator. It is recognized by the host's primary label
// (www.freebuf.com → freebuf): the tail is removed only when it contains that label,
// as it is better to leave the site name in than to cut away part of the title. At most
// two segments are removed ("title | section - site name").
func cleanTitle(title, host string) string {
	label := siteLabel(host)
	if len(label) < 3 {
		return title
	}
	for range 2 {
		cut, sepLen := -1, 0
		for _, sep := range titleSeparators {
			if i := strings.LastIndex(title, sep); i > cut {
				cut, sepLen = i, len(sep)
			}
		}
		if cut <= 0 {
			break
		}
		tail := title[cut+sepLen:]
		if !strings.Contains(strings.ToLower(tail), strings.ToLower(label)) {
			break
		}
		title = strings.TrimSpace(title[:cut])
	}
	return title
}

// siteLabel returns the primary label of the host: the leading www. and the trailing
// top-level domain removed. It returns an empty string when the host is not a regular
// domain (an IP address, for example) or the primary label contains no letters.
func siteLabel(host string) string {
	if i := strings.LastIndex(host, ":"); i >= 0 && !strings.Contains(host, "]") {
		host = host[:i]
	}
	host = strings.Trim(host, "[]")
	labels := strings.Split(strings.ToLower(host), ".")
	if len(labels) < 2 {
		return ""
	}
	if labels[0] == "www" {
		labels = labels[1:]
	}
	if len(labels) < 2 {
		return ""
	}
	for _, r := range labels[0] {
		if (r >= 'a' && r <= 'z') || r >= 0x80 {
			return labels[0]
		}
	}
	return ""
}

// findPublished finds the publish time declared by the page: structured data, meta declarations and time elements are tried in turn.
func findPublished(doc *html.Node) time.Time {
	for _, s := range findElements(doc, atom.Script) {
		if attr(s, "type") == "application/ld+json" {
			if m := datePublishedRe.FindStringSubmatch(rawText(s)); m != nil {
				if t := parseTime(m[1]); !t.IsZero() {
					return t
				}
			}
		}
	}
	for _, m := range findElements(doc, atom.Meta) {
		for _, name := range []string{attr(m, "property"), attr(m, "name"), attr(m, "itemprop")} {
			if publishedMeta[strings.ToLower(name)] {
				if t := parseTime(attr(m, "content")); !t.IsZero() {
					return t
				}
			}
		}
	}
	for _, tm := range findElements(doc, atom.Time) {
		value := attr(tm, "datetime")
		if value == "" {
			value = textOf(tm)
		}
		if t := parseTime(value); !t.IsZero() {
			return t
		}
	}
	return time.Time{}
}

// timeHintTokens lists the words commonly found in the class / id of publish time elements.
var timeHintTokens = map[string]bool{
	"pub": true, "pubdate": true, "pubtime": true, "publish": true, "published": true,
	"publishdate": true, "publishtime": true, "date": true, "time": true, "datetime": true,
	"posted": true, "postdate": true, "created": true,
}

// maxTimeHintChars is the maximum length of the text of a publish time element: an element that is more like a time does not hold a long run of text.
const maxTimeHintChars = 80

// findTimeHint looks for a date inside elements whose class / id is named like a publish
// time, such as pubtime, article-time or date.
// It is only the last fallback: the name is merely a hint, so the date found is not
// necessarily accurate.
func findTimeHint(root *html.Node) time.Time {
	var found time.Time
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if !found.IsZero() {
			return
		}
		if n.Type == html.ElementNode && timeHinted(n) {
			text := textOf(n)
			if len([]rune(text)) <= maxTimeHintChars {
				found = parseTime(dateLikeRe.FindString(text))
			}
		}
		for c := n.FirstChild; c != nil && found.IsZero(); c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return found
}

// timeHinted reports whether an element's class / id is made up of words related to the publish time.
func timeHinted(n *html.Node) bool {
	for _, value := range []string{attr(n, "class"), attr(n, "id")} {
		for _, token := range strings.FieldsFunc(strings.ToLower(value), func(r rune) bool {
			return r == '-' || r == '_' || r == ' '
		}) {
			if timeHintTokens[token] {
				return true
			}
		}
	}
	return false
}

// parseTime parses a time with the common layouts; it returns the zero value when none of them works or the year cannot be trusted.
func parseTime(value string) time.Time {
	value = strings.TrimSpace(value)
	for _, layout := range timeLayouts {
		t, err := time.Parse(layout, value)
		if err != nil {
			continue
		}
		if t.Year() < minYear {
			return time.Time{}
		}
		return t
	}
	return time.Time{}
}

// prune removes the elements in the subtree that match the atom set.
func prune(root *html.Node, atoms map[atom.Atom]bool) {
	for c := root.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == html.ElementNode {
			if atoms[c.DataAtom] {
				root.RemoveChild(c)
			} else {
				prune(c, atoms)
			}
		}
		c = next
	}
}

// move moves a node under a new parent.
func move(n, parent *html.Node) {
	if n.Parent != nil {
		n.Parent.RemoveChild(n)
	}
	parent.AppendChild(n)
}

// nodeHTML serializes a node's subtree into an HTML fragment, to be turned into plain text.
func nodeHTML(n *html.Node) string {
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if err := html.Render(&b, c); err != nil {
			break
		}
	}
	return b.String()
}

// findElement returns the first element with the given atom in the subtree, or nil when there is none.
func findElement(root *html.Node, a atom.Atom) *html.Node {
	if found := findElements(root, a); len(found) > 0 {
		return found[0]
	}
	return nil
}

// findElements returns all the elements with the given atom in the subtree, in document order.
func findElements(root *html.Node, a atom.Atom) []*html.Node {
	var out []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.DataAtom == a {
			out = append(out, n)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return out
}

// findByRole returns the first element whose role attribute has the given value.
func findByRole(root *html.Node, role string) *html.Node {
	var found *html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if found != nil {
			return
		}
		if n.Type == html.ElementNode && strings.EqualFold(attr(n, "role"), role) {
			found = n
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return found
}

// attr returns the value of an element's attribute, or an empty string when the element has no such attribute.
func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// textOf returns the text in the subtree (excluding scripts and styles), with whitespace collapsed into single spaces.
func textOf(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.ElementNode:
			if n.DataAtom == atom.Script || n.DataAtom == atom.Style {
				return
			}
		case html.TextNode:
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.Join(strings.Fields(b.String()), " ")
}

// rawText returns the raw text of an element, including the contents of scripts and styles.
func rawText(n *html.Node) string {
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode {
			b.WriteString(c.Data)
		} else {
			b.WriteString(rawText(c))
		}
	}
	return b.String()
}

// textLen returns the number of characters of text in the subtree.
func textLen(n *html.Node) int {
	return len([]rune(textOf(n)))
}

// linkTextLen returns the number of characters of link text in the subtree.
func linkTextLen(n *html.Node) int {
	total := 0
	for _, a := range findElements(n, atom.A) {
		total += textLen(a)
	}
	return total
}
