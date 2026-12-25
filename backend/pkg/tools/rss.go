package tools

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/mmcdole/gofeed"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"
)

// RSSItem is a single piece of RSS content returned to the LLM.
type RSSItem struct {
	Feed      string `json:"feed"`
	Title     string `json:"title"`
	Link      string `json:"link"`
	Published string `json:"published"` // RFC3339, may be empty if the time is zero
	Summary   string `json:"summary"`
}

// rssToolParams holds the parameters of the fetch_rss tool.
type rssToolParams struct {
	// URL is the address of the RSS/Atom feed to fetch
	URL string `json:"url" jsonschema_description:"full URL of the RSS/Atom feed to fetch"`
}

// rssTool holds the dependencies of the fetch_rss tool.
type rssTool struct {
	client   *http.Client
	window   time.Duration
	maxItems int
	store    *SeenStore
	nowFn    func() time.Time
}

// NewRSSTool creates the fetch_rss tool: it fetches the given RSS/Atom feed URL
// and returns the item list filtered by time window and dedup state; the feed
// URL is described in the topic prompt and passed in by the LLM.
func NewRSSTool(store *SeenStore) (tool.InvokableTool, error) {
	t := &rssTool{
		client:   &http.Client{Timeout: HTTPTimeoutSec * time.Second},
		window:   WindowHours * time.Hour,
		maxItems: MaxItemsPerCall,
		store:    store,
		nowFn:    time.Now,
	}
	return utils.InferTool(
		"fetch_rss",
		"Fetch recent articles from an RSS/Atom feed URL. "+
			"Returns articles published within the time window that have not been reported before. "+
			"Fetch the feed URLs given in the topic instructions.",
		t.invoke,
	)
}

// invoke performs the RSS fetch and filtering.
func (t *rssTool) invoke(ctx context.Context, params *rssToolParams) (string, error) {
	if params.URL == "" {
		return friendlyResult(map[string]any{"error": "url must not be empty"}), nil
	}
	items, err := t.fetchOne(ctx, params.URL, t.nowFn())
	if err != nil {
		// The failure is returned to the LLM, which decides how to deal with it,
		// rather than interrupting the agent loop
		return friendlyResult(map[string]any{
			"error": fmt.Sprintf("fetch %s failed: %v", params.URL, err),
		}), nil
	}
	if len(items) == 0 {
		return friendlyResult(map[string]any{"items": []RSSItem{}, "note": "no new articles within the time window"}), nil
	}
	return friendlyResult(map[string]any{"items": items}), nil
}

// fetchOne fetches a single feed and applies the time window and dedup filters.
func (t *rssTool) fetchOne(ctx context.Context, feedURL string, now time.Time) ([]RSSItem, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", "InfoSentinel/0.1 (+rss-collector)")

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	fp := gofeed.NewParser()
	feed, err := fp.Parse(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("parse feed: %w", err)
	}
	// Items are attributed to the feed's self-reported title, falling back to the URL when missing
	feedName := feed.Title
	if feedName == "" {
		feedName = feedURL
	}

	cutoff := now.Add(-t.window)
	out := make([]RSSItem, 0, len(feed.Items))
	links := make([]string, 0, len(feed.Items))
	for _, it := range feed.Items {
		link := it.Link
		if link == "" && it.GUID != "" {
			link = it.GUID
		}
		// Time window filter: skip items whose publish time is known and earlier
		// than the window; keep items with an unknown time (leaving the judgement to the LLM)
		if it.PublishedParsed != nil && !it.PublishedParsed.IsZero() && it.PublishedParsed.Before(cutoff) {
			continue
		}
		// Dedup: links that have already made it into a report in this run are not returned again
		if len(t.store.Filter([]string{link})) == 0 {
			continue
		}
		links = append(links, link)
		out = append(out, RSSItem{
			Feed:      feedName,
			Title:     it.Title,
			Link:      link,
			Published: formatTimePtr(it.PublishedParsed),
			Summary:   truncate(stripHTML(it.Description), 500),
		})
		if len(out) >= t.maxItems {
			break
		}
	}
	t.store.Mark(links, now)
	return out, nil
}

// formatTimePtr formats a gofeed time pointer as RFC3339; nil/zero values return an empty string.
func formatTimePtr(ts *time.Time) string {
	if ts == nil || ts.IsZero() {
		return ""
	}
	return ts.Format(time.RFC3339)
}
