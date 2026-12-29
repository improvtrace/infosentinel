package tools

import (
	"encoding/json"
	"html"
	"regexp"
	"strings"
)

// Shared collection parameters (built-in constants, no global config): the
// information sources are described by the topic prompt, and the tools keep only
// the parameters needed to control context length, request pace and dedup retention.
const (
	// WindowHours is the content time window: only items published/updated within
	// the last N hours are kept (RSS/HN).
	WindowHours = 48
	// MaxItemsPerCall is the maximum number of items a single tool returns per call,
	// to control context length.
	MaxItemsPerCall = 15
	// HTTPTimeoutSec is the timeout in seconds for collection requests. A failed
	// request is not retried: an unreachable site should be let go quickly so the
	// run moves on.
	HTTPTimeoutSec = 10
	// MaxBodyChars is the number of characters at which a single web page body is truncated.
	MaxBodyChars = 4000
	// MaxBodyCharsLimit is the largest body a caller of fetch_webpage may ask for
	// with max_chars, for reading a long article in depth.
	MaxBodyCharsLimit = 20000
	// DedupDays is the number of days URL dedup state is retained; once exceeded,
	// a URL is allowed to appear again.
	DedupDays = 7
)

// friendlyResult serializes a tool output into compact JSON for the LLM to read.
// Tool return values always go through this function, so that errors are also
// passed back in structured form instead of interrupting the agent loop.
func friendlyResult(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		// Unreachable in theory: the inputs are all simple structures
		return `{"error":"failed to encode tool result"}`
	}
	return string(raw)
}

var (
	// blockTagRe matches block-level boundaries (closing block-level tags and
	// <br>), which are replaced with a space to preserve word spacing
	blockTagRe = regexp.MustCompile(`(?i)</(?:p|div|li|h[1-6]|tr|table|blockquote|article|section)>|<br[^>]*/?>`)
	// htmlTagRe matches any other tag, which is removed outright (inline tags
	// must not introduce spaces on either side)
	htmlTagRe    = regexp.MustCompile(`(?s)<[^>]*>`)
	whitespaceRe = regexp.MustCompile(`[ \t\r\n]+`)
)

// stripHTML removes HTML tags and collapses whitespace, yielding plain text that
// is easy for the LLM to read. Block-level tags become spaces and inline tags are
// simply removed, so that no extra spaces appear between Chinese characters.
func stripHTML(s string) string {
	s = blockTagRe.ReplaceAllString(s, " ")
	s = htmlTagRe.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return strings.TrimSpace(whitespaceRe.ReplaceAllString(s, " "))
}

// truncate truncates by character count (preferring to break at whitespace) and
// appends an ellipsis when the text is too long.
func truncate(s string, max int) string {
	if max <= 0 || len([]rune(s)) <= max {
		return s
	}
	r := []rune(s)
	cut := string(r[:max])
	if i := strings.LastIndexAny(cut, " \t\n"); i > max/2 {
		cut = cut[:i]
	}
	return cut + "…"
}
