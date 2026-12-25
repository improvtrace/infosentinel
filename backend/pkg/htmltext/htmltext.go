// Package htmltext turns HTML fragments into plain text suitable for reading.
//
// It uses an HTML parser rather than regular expressions: the contents of scripts and
// styles are dropped as a whole, entities are decoded, and block boundaries do not
// introduce extra spaces between Chinese characters.
package htmltext

import (
	"regexp"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// blockAtoms lists the elements that break the line before and after them: paragraphs, headings, lists, table rows, sections and so on.
var blockAtoms = map[atom.Atom]bool{
	atom.P: true, atom.Div: true, atom.Ul: true, atom.Ol: true, atom.Dl: true,
	atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true,
	atom.Tr: true, atom.Table: true, atom.Thead: true, atom.Tbody: true, atom.Tfoot: true,
	atom.Blockquote: true, atom.Pre: true, atom.Hr: true, atom.Dd: true, atom.Dt: true,
	atom.Article: true, atom.Section: true, atom.Header: true, atom.Footer: true,
	atom.Nav: true, atom.Aside: true, atom.Main: true, atom.Figure: true, atom.Figcaption: true,
	atom.Address: true, atom.Details: true, atom.Summary: true, atom.Form: true, atom.Fieldset: true,
}

// skippedAtoms lists the elements whose content is not article text.
var skippedAtoms = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Template: true, atom.Svg: true,
}

var (
	allSpaceRe   = regexp.MustCompile(`[ \t\r\n\f\v]+`)
	lineSpaceRe  = regexp.MustCompile(`[ \t\f\v]+`)
	blankLinesRe = regexp.MustCompile(`\n{3,}`)
	tagRe        = regexp.MustCompile(`(?s)<[^>]*>`)
)

// Strip turns HTML into single-line plain text: block boundaries become spaces, and runs of whitespace are collapsed into a single space.
func Strip(s string) string {
	return strings.TrimSpace(allSpaceRe.ReplaceAllString(render(s), " "))
}

// Text turns HTML into paragraphed plain text: block boundaries become line breaks, and
// paragraphs are separated by at most one blank line.
// Whitespace inside a line is collapsed into a single space; the line breaks that set the
// reading rhythm are not merged.
func Text(s string) string {
	lines := strings.Split(render(s), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSpace(lineSpaceRe.ReplaceAllString(line, " "))
	}
	return strings.TrimSpace(blankLinesRe.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}

// Truncate truncates text by character count: it prefers to break at whitespace and,
// when the text is too long, ends with an ellipsis.
// The total length after truncation does not exceed max (the ellipsis takes up one
// character); when max is not positive or the text is not too long, the text is returned as is.
func Truncate(s string, max int) string {
	r := []rune(s)
	if max <= 0 || len(r) <= max {
		return s
	}
	cut := string(r[:max-1])
	// Break only at whitespace toward the end, to avoid dropping too much content just to break the line
	if i := strings.LastIndexAny(cut, " \t\n"); i > max/2 {
		cut = cut[:i]
	}
	return cut + "…"
}

// render walks the fragment, writing a line break at block boundaries, a bullet before each list item, and a tab between table cells.
func render(s string) string {
	// The parse context must be a body element, and DataAtom and Data must agree, or the parser reports an error
	nodes, err := html.ParseFragment(strings.NewReader(s), &html.Node{Type: html.ElementNode, DataAtom: atom.Body, Data: "body"})
	if err != nil {
		// Fall back to stripping tags when the fragment fails to parse: better to keep a little extra whitespace than to lose content
		return tagRe.ReplaceAllString(s, " ")
	}

	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.ElementNode:
			a := n.DataAtom
			if skippedAtoms[a] {
				return
			}
			switch {
			case a == atom.Li:
				b.WriteString("\n• ")
			case blockAtoms[a] || a == atom.Br:
				b.WriteByte('\n')
			case a == atom.Td || a == atom.Th:
				b.WriteByte('\t')
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
			if blockAtoms[a] {
				b.WriteByte('\n')
			}
		case html.TextNode:
			// Line breaks inside text nodes are only layout whitespace, so they are collapsed into spaces: line breaks come only from block boundaries
			b.WriteString(allSpaceRe.ReplaceAllString(n.Data, " "))
		default:
			// Document nodes and comments: comments carry no content; for document nodes, keep walking down to find the article text
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	return b.String()
}
