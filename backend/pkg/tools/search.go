package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"

	"github.com/tomasgdl/infosentinel/backend/pkg/search"
)

// searchMaxResults is the maximum number of results a single search returns.
const searchMaxResults = 8

// searchSummaryChars is the number of characters at which a single result's
// summary is truncated (the search service's summaries are model-facing and long).
const searchSummaryChars = 400

// searchResultItem is a single search result returned to the LLM.
type searchResultItem struct {
	Title       string `json:"title"`
	URL         string `json:"url"`
	Description string `json:"description"`
	Published   string `json:"published,omitempty"` // RFC3339, empty when unknown
	Site        string `json:"site,omitempty"`
}

// searchToolParams holds the parameters of the search_web tool.
type searchToolParams struct {
	// Query is the search keywords
	Query string `json:"query" jsonschema_description:"search query keywords"`
	// TimeRange limits the time range: d (one day) / w (one week) / m (one month) /
	// a (any time, for background material); defaults to w
	TimeRange string `json:"time_range,omitempty" jsonschema_description:"result time range: d=day, w=week, m=month, a=any time; default w"`
}

// searchTool holds the dependencies of the search_web tool.
type searchTool struct {
	provider search.Provider
	store    *SeenStore
	nowFn    func() time.Time
}

// NewSearchTool creates the search_web tool: it searches recent web news through
// the injected search service provider and returns a result list filtered by time
// range and dedup state. The provider is built by the caller from configuration
// (including circuit breaking and fallback); the store is used for dedup.
func NewSearchTool(provider search.Provider, store *SeenStore) (tool.InvokableTool, error) {
	if provider == nil {
		return nil, fmt.Errorf("search_web: search service provider is nil")
	}
	t := &searchTool{provider: provider, store: store, nowFn: time.Now}
	return utils.InferTool(
		"search_web",
		"Search the web for recent news, articles and releases about a topic. "+
			"Returns a list of results with title, url and a short description. "+
			"If the result reports an error, the search service is unavailable this run: "+
			"do not retry, switch to other channels instead.",
		t.invoke,
	)
}

// invoke runs the search and applies the dedup filter.
func (t *searchTool) invoke(ctx context.Context, params *searchToolParams) (string, error) {
	query := strings.TrimSpace(params.Query)
	if query == "" {
		return friendlyResult(map[string]any{"error": "query must not be empty"}), nil
	}
	after, err := timeRangeStart(params.TimeRange)
	if err != nil {
		return friendlyResult(map[string]any{"error": err.Error()}), nil
	}

	results, err := t.provider.Search(ctx, search.Query{
		Text:  query,
		After: after,
		Count: searchMaxResults,
	})
	if err != nil {
		// The failure is returned to the LLM, together with an explicit instruction
		// not to retry: when the service is unavailable retrying only wastes time,
		// so it should turn to other channels instead
		return friendlyResult(map[string]any{
			"error": fmt.Sprintf("search failed: %v", err),
			"note":  "搜索渠道本轮不可用,不要重试 search_web;请改用其他渠道,或直接进入总结",
		}), nil
	}

	items := t.filter(results)
	if len(items) == 0 {
		note := "no results for this query"
		if len(results) > 0 {
			note = "no new results (all filtered as already reported)"
		}
		return friendlyResult(map[string]any{"results": []searchResultItem{}, "note": note}), nil
	}
	return friendlyResult(map[string]any{"results": items}), nil
}

// timeRangeStart converts time_range (d/w/m, default w) into the lower bound on
// publish time. "a" (any time) returns a nil bound: background material is
// often older than a month.
func timeRangeStart(timeRange string) (*time.Time, error) {
	var span time.Duration
	switch timeRange {
	case "d":
		span = 24 * time.Hour
	case "w", "":
		span = 7 * 24 * time.Hour
	case "m":
		span = 30 * 24 * time.Hour
	case "a":
		return nil, nil
	default:
		return nil, fmt.Errorf("time_range must be one of: d, w, m, a")
	}
	start := time.Now().Add(-span)
	return &start, nil
}

// filter drops links that are already in the dedup state, maps the results into
// the structure returned to the LLM, and marks the new links.
func (t *searchTool) filter(results []search.Result) []searchResultItem {
	now := t.nowFn()
	items := make([]searchResultItem, 0, len(results))
	links := make([]string, 0, len(results))
	for _, r := range results {
		if r.URL == "" || len(t.store.Filter([]string{r.URL})) == 0 {
			continue
		}
		links = append(links, r.URL)
		items = append(items, searchResultItem{
			Title:       r.Title,
			URL:         r.URL,
			Description: truncate(r.Summary, searchSummaryChars),
			Published:   formatTimePtr(r.PublishedAt),
			Site:        r.SiteName,
		})
	}
	t.store.Mark(links, now)
	return items
}
