package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"
)

// hackerNewsAPI is the root URL of the HN Firebase API. It is a var so that tests
// can inject a mock server.
var hackerNewsAPI = "https://hacker-news.firebaseio.com/v0"

// Built-in parameters of the HN tool (no global config): min_points/top_n are
// passed in by the LLM following the topic instructions.
const (
	// hnDefaultTopN is the default number of trending items returned.
	hnDefaultTopN = 15
	// hnMaxTopN is the upper limit on the number of items returned per call, to
	// control context length.
	hnMaxTopN = 30
	// hnDefaultMinPoints is the default minimum score threshold.
	hnDefaultMinPoints = 50
)

// hnItem is a single HN trending-list item returned to the LLM.
type hnItem struct {
	Title       string `json:"title"`
	URL         string `json:"url"`
	Score       int    `json:"score"`
	Comments    int    `json:"comments"`
	By          string `json:"by"`
	PublishedAt string `json:"published_at"`
}

// hnStory is the raw item structure of the HN API.
type hnStory struct {
	ID          int    `json:"id"`
	Title       string `json:"title"`
	URL         string `json:"url"`
	Score       int    `json:"score"`
	By          string `json:"by"`
	Time        int64  `json:"time"`
	Type        string `json:"type"`
	Descendants int    `json:"descendants"`
}

// hnToolParams holds the parameters of the fetch_hackernews tool.
type hnToolParams struct {
	// MinPoints is the minimum score threshold, filtering out low-popularity
	// items; leave it unset to use the default
	MinPoints int `json:"min_points,omitempty" jsonschema_description:"minimum score threshold; omit for default (50)"`
	// TopN is the upper limit on the number of items returned; leave it unset to
	// use the default
	TopN int `json:"top_n,omitempty" jsonschema_description:"max stories to return; omit for default (15)"`
}

// hnTool holds the dependencies of the fetch_hackernews tool.
type hnTool struct {
	client *http.Client
	window time.Duration
	store  *SeenStore
	nowFn  func() time.Time
}

// NewHackerNewsTool creates the fetch_hackernews tool: it fetches the Hacker
// News front-page trending list.
func NewHackerNewsTool(store *SeenStore) (tool.InvokableTool, error) {
	t := &hnTool{
		client: &http.Client{Timeout: HTTPTimeoutSec * time.Second},
		window: WindowHours * time.Hour,
		store:  store,
		nowFn:  time.Now,
	}
	return utils.InferTool(
		"fetch_hackernews",
		"Fetch current Hacker News front-page stories (top stories with score and comment count). "+
			"Useful for tech news, launches and discussions. "+
			"Pass min_points to filter low-score stories, top_n to limit the result count.",
		t.invoke,
	)
}

// invoke performs the HN fetch.
func (t *hnTool) invoke(ctx context.Context, params *hnToolParams) (string, error) {
	now := t.nowFn()

	topN := hnDefaultTopN
	if params.TopN > 0 {
		topN = min(params.TopN, hnMaxTopN)
	}
	minPoints := hnDefaultMinPoints
	if params.MinPoints > 0 {
		minPoints = params.MinPoints
	}

	ids := make([]int, 0, topN*2)
	if err := t.getJSON(ctx, hackerNewsAPI+"/topstories.json", &ids); err != nil {
		return friendlyResult(map[string]any{"error": fmt.Sprintf("fetch topstories failed: %v", err)}), nil
	}
	if len(ids) > topN*3 {
		ids = ids[:topN*3] // fetch a few extra to leave headroom for score/dedup filtering
	}

	stories := fetchStories(ctx, t.client, ids, topN*3)

	items := make([]hnItem, 0, topN)
	links := make([]string, 0, topN)
	for _, s := range stories {
		if s.Score < minPoints {
			continue
		}
		link := s.URL
		if link == "" {
			// Discussion threads without an external link, such as Ask HN, point to the HN page itself
			link = fmt.Sprintf("https://news.ycombinator.com/item?id=%d", s.ID)
		}
		pub := time.Unix(s.Time, 0)
		if now.Sub(pub) > t.window {
			continue
		}
		if len(t.store.Filter([]string{link})) == 0 {
			continue
		}
		links = append(links, link)
		items = append(items, hnItem{
			Title:       s.Title,
			URL:         link,
			Score:       s.Score,
			Comments:    s.Descendants,
			By:          s.By,
			PublishedAt: pub.Format(time.RFC3339),
		})
		if len(items) >= topN {
			break
		}
	}
	t.store.Mark(links, now)

	if len(items) == 0 {
		return friendlyResult(map[string]any{"items": []hnItem{}, "note": "no qualifying stories"}), nil
	}
	return friendlyResult(map[string]any{"items": items}), nil
}

// getJSON requests url and decodes the JSON into out.
func (t *hnTool) getJSON(ctx context.Context, u string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// fetchStories fetches story details concurrently (with bounded concurrency, to
// avoid putting too much load on the API).
func fetchStories(ctx context.Context, client *http.Client, ids []int, limit int) []hnStory {
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		sem   = make(chan struct{}, 8)
		out   = make([]hnStory, 0, limit)
		child context.Context
	)
	child, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	for _, id := range ids {
		// Goroutines append to out under mu, so its length is read under the same lock.
		mu.Lock()
		full := len(out) >= limit
		mu.Unlock()
		if full {
			break
		}
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-child.Done():
				return
			}
			defer func() { <-sem }()

			var s hnStory
			req, err := http.NewRequestWithContext(child, http.MethodGet,
				fmt.Sprintf("%s/item/%d.json", hackerNewsAPI, id), nil)
			if err != nil {
				return
			}
			resp, err := client.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return
			}
			raw, _ := io.ReadAll(resp.Body)
			if err := json.Unmarshal(raw, &s); err != nil || s.Type != "story" {
				return
			}
			mu.Lock()
			if len(out) < limit {
				out = append(out, s)
			}
			mu.Unlock()
		}(id)
	}
	wg.Wait()
	return out
}

// repoItem is a single trending repository returned to the LLM.
type repoItem struct {
	Repo        string `json:"repo"`
	Description string `json:"description"`
	Language    string `json:"language"`
	StarsToday  string `json:"stars_today"`
	URL         string `json:"url"`
}

// trendingTopN is the upper limit on the number of trending repos returned per
// call (no global config).
const trendingTopN = 10

// trendingToolParams holds the parameters of the fetch_github_trending tool.
type trendingToolParams struct {
	// Language is the programming language filter; leave it unset for no
	// filtering, and "all" also means no filtering
	Language string `json:"language,omitempty" jsonschema_description:"programming language filter, e.g. go, python; omit or 'all' for no filter"`
}

// trendingTool holds the dependencies of the fetch_github_trending tool.
type trendingTool struct {
	client  *http.Client
	baseURL string // injectable, to ease testing
	store   *SeenStore
	nowFn   func() time.Time
}

// NewGitHubTrendingTool creates the fetch_github_trending tool: it scrapes the
// GitHub Trending page.
func NewGitHubTrendingTool(store *SeenStore) (tool.InvokableTool, error) {
	t := &trendingTool{
		client:  &http.Client{Timeout: HTTPTimeoutSec * time.Second},
		baseURL: "https://github.com/trending",
		store:   store,
		nowFn:   time.Now,
	}
	return utils.InferTool(
		"fetch_github_trending",
		"Fetch today's GitHub trending repositories, optionally filtered by programming language. "+
			"Returns repo name, description, language and stars gained today.",
		t.invoke,
	)
}

// invoke fetches and parses GitHub Trending.
func (t *trendingTool) invoke(ctx context.Context, params *trendingToolParams) (string, error) {
	lang := params.Language

	u := t.baseURL + "?since=daily"
	if lang != "" && !strings.EqualFold(lang, "all") {
		u = t.baseURL + "/" + url.PathEscape(lang) + "?since=daily"
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return friendlyResult(map[string]any{"error": fmt.Sprintf("build request: %v", err)}), nil
	}
	req.Header.Set("User-Agent", "InfoSentinel/0.1 (+github-trending)")
	resp, err := t.client.Do(req)
	if err != nil {
		return friendlyResult(map[string]any{"error": fmt.Sprintf("request failed: %v", err)}), nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return friendlyResult(map[string]any{"error": fmt.Sprintf("HTTP %d from %s", resp.StatusCode, u)}), nil
	}

	doc, err := goquery.NewDocumentFromReader(resp.Body)
	if err != nil {
		return friendlyResult(map[string]any{"error": fmt.Sprintf("parse html: %v", err)}), nil
	}

	now := t.nowFn()
	items := make([]repoItem, 0, trendingTopN)
	links := make([]string, 0, trendingTopN)
	doc.Find("article.Box").Each(func(_ int, art *goquery.Selection) {
		if len(items) >= trendingTopN {
			return
		}
		href, ok := art.Find("h2 a").Attr("href")
		if !ok {
			return
		}
		repoURL := "https://github.com" + href
		name := strings.TrimSpace(strings.TrimPrefix(href, "/"))
		desc := strings.TrimSpace(art.Find("p").First().Text())
		language := strings.TrimSpace(art.Find("[itemprop='programmingLanguage']").First().Text())
		starsToday := strings.TrimSpace(art.Find("span.d-inline-block.float-sm-right").First().Text())
		starsToday = strings.Join(strings.Fields(starsToday), " ")

		if len(t.store.Filter([]string{repoURL})) == 0 {
			return
		}
		links = append(links, repoURL)
		items = append(items, repoItem{
			Repo:        name,
			Description: desc,
			Language:    language,
			StarsToday:  starsToday,
			URL:         repoURL,
		})
	})
	t.store.Mark(links, now)

	if len(items) == 0 {
		return friendlyResult(map[string]any{"repos": []repoItem{}, "note": "no new trending repos"}), nil
	}
	return friendlyResult(map[string]any{"repos": items}), nil
}
