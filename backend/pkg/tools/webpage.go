package tools

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/cloudwego/eino-ext/components/document/loader/url"
	"github.com/cloudwego/eino/components/document"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"
)

// webpageToolParams holds the parameters of the fetch_webpage tool.
type webpageToolParams struct {
	// URL is the address of the page to fetch
	URL string `json:"url" jsonschema_description:"full URL of the web page to fetch"`
	// MaxChars is how much of the page to return; 0 means the default. A higher
	// value is for reading a long article in depth.
	MaxChars int `json:"max_chars,omitempty" jsonschema_description:"max characters of content to return; default 4000, max 20000. Use a higher value to read a long article in depth"`
}

// webpageTool holds the dependencies of the fetch_webpage tool.
type webpageTool struct {
	loader *url.Loader
}

// NewWebpageTool creates the fetch_webpage tool: it fetches a web page and
// extracts the body as plain text. Under the hood it uses the Eino extension
// component document/loader/url (HTML → text).
func NewWebpageTool() (tool.InvokableTool, error) {
	loader, err := url.NewLoader(context.Background(), &url.LoaderConfig{
		Client: &http.Client{Timeout: HTTPTimeoutSec * time.Second},
	})
	if err != nil {
		return nil, fmt.Errorf("init url loader: %w", err)
	}
	t := &webpageTool{loader: loader}
	return utils.InferTool(
		"fetch_webpage",
		"Fetch a web page by URL and return its readable text content (HTML stripped, truncated). "+
			"Use it to read the full content of an article found via search or feeds.",
		t.invoke,
	)
}

// invoke fetches the body of a single web page.
func (t *webpageTool) invoke(ctx context.Context, params *webpageToolParams) (string, error) {
	if params.URL == "" {
		return friendlyResult(map[string]any{"error": "url must not be empty"}), nil
	}

	docs, err := t.loader.Load(ctx, document.Source{URI: params.URL})
	if err != nil {
		return friendlyResult(map[string]any{"error": fmt.Sprintf("load %s failed: %v", params.URL, err)}), nil
	}
	if len(docs) == 0 {
		return friendlyResult(map[string]any{"error": fmt.Sprintf("no content returned for %s", params.URL)}), nil
	}

	content := truncate(stripHTML(docs[0].Content), bodyCap(params.MaxChars))
	return friendlyResult(map[string]any{
		"url":     params.URL,
		"content": content,
	}), nil
}

// bodyCap bounds the content length the caller asked for: 0 means the default,
// and anything above MaxBodyCharsLimit is clamped.
func bodyCap(requested int) int {
	switch {
	case requested <= 0:
		return MaxBodyChars
	case requested > MaxBodyCharsLimit:
		return MaxBodyCharsLimit
	default:
		return requested
	}
}
