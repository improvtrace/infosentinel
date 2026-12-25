// Package feed reads feeds in bulk (RSS, Atom, JSON Feed and other formats gofeed supports).
//
// A single call reads many URLs in parallel internally; it returns items and the failure
// reason for each feed, and one feed failing does not affect the others.
// Requests are not retried on timeout: a feed that cannot be read is given up on as soon as
// possible, and the caller decides how to handle it.
package feed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mmcdole/gofeed"

	"github.com/tomasgdl/infosentinel/backend/pkg/htmltext"
	"github.com/tomasgdl/infosentinel/backend/pkg/urlnorm"
)

// Read parameters (built-in constants, no global configuration).
const (
	// Timeout is the timeout of a single feed request.
	Timeout = 10 * time.Second
	// Concurrency is the maximum number of feeds read at the same time.
	Concurrency = 4
	// MaxItemsPerFeed is the maximum number of items returned per feed.
	MaxItemsPerFeed = 20
	// SummaryChars is the number of characters a single summary is truncated to.
	SummaryChars = 300
	// MaxBodyBytes is the read limit for a single feed response body, which keeps an
	// unusually large response from filling memory.
	MaxBodyBytes = 5 << 20
	// UserAgent is the client identifier sent in the request headers.
	UserAgent = "InfoSentinel/0.1 (+feed-reader)"
)

// Error categories. Callers tell them apart with errors.Is: a bad URL, not a feed, or a
// network or server-side problem.
var (
	// ErrInvalidURL means the input is not a usable http(s) URL.
	ErrInvalidURL = errors.New("invalid feed URL")
	// ErrNotFeed means the URL returned a web page or other content instead of a feed.
	ErrNotFeed = errors.New("URL is not a feed")
)

// Item is a single piece of content from a feed.
type Item struct {
	// FeedURL is the feed URL (canonical).
	FeedURL string
	// FeedTitle is the feed's own title; it falls back to the host name when missing.
	FeedTitle string
	// Title is the item title.
	Title string
	// Link is the item link (canonical).
	Link string
	// PublishedAt is the publish time; the zero value means the feed has no usable time.
	PublishedAt time.Time
	// Summary is the plain text of the content or summary, already truncated.
	Summary string
}

// Result is the read result of a single feed. On failure Err states the reason and Items is
// empty.
type Result struct {
	// FeedURL is the feed URL (canonical; an invalid URL keeps the original input).
	FeedURL string
	// FeedTitle is the feed title; empty on failure.
	FeedTitle string
	// Items are the items in feed order (usually newest first).
	Items []Item
	// Err is the reason for failure; nil on success.
	Err error
}

// Reader reads feeds.
type Reader struct {
	client       *http.Client
	concurrency  int
	maxItems     int
	summaryChars int
}

// New creates a feed reader.
func New() *Reader {
	return &Reader{
		client:       &http.Client{Timeout: Timeout},
		concurrency:  Concurrency,
		maxItems:     MaxItemsPerFeed,
		summaryChars: SummaryChars,
	}
}

// Fetch reads multiple feeds in parallel, with results in the same order as the input.
// Invalid URLs in the input are not requested and are returned directly as failed results.
func (r *Reader) Fetch(ctx context.Context, feedURLs []string) []Result {
	results := make([]Result, len(feedURLs))
	sem := make(chan struct{}, r.concurrency)
	var wg sync.WaitGroup
	for i, raw := range feedURLs {
		canonical := urlnorm.Canonical("", raw)
		if canonical == "" {
			results[i] = Result{FeedURL: strings.TrimSpace(raw), Err: ErrInvalidURL}
			continue
		}
		results[i] = Result{FeedURL: canonical}

		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()

			// Each index is written by this one goroutine only
			title, items, err := r.fetchOne(ctx, canonical)
			if err != nil {
				results[i].Err = err
				return
			}
			results[i].FeedTitle, results[i].Items = title, items
		}()
	}
	wg.Wait()
	return results
}

// fetchOne 读取并解析单个订阅源,返回源标题与条目。
func (r *Reader) fetchOne(ctx context.Context, feedURL string) (string, []Item, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
	if err != nil {
		return "", nil, fmt.Errorf("构造请求: %w", err)
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/feed+json, application/xml;q=0.9, */*;q=0.8")

	resp, err := r.client.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	parsed, err := gofeed.NewParser().Parse(io.LimitReader(resp.Body, MaxBodyBytes))
	if err != nil {
		if errors.Is(err, gofeed.ErrFeedTypeNotDetected) {
			return "", nil, fmt.Errorf("%w: %v", ErrNotFeed, err)
		}
		return "", nil, fmt.Errorf("解析订阅源: %w", err)
	}

	title := parsed.Title
	if title == "" {
		title = urlnorm.Host(feedURL)
	}
	items := make([]Item, 0, min(len(parsed.Items), r.maxItems))
	for _, it := range parsed.Items {
		link := urlnorm.Canonical(feedURL, articleLink(it))
		if link == "" {
			// 没有可读取链接的条目(只有 tag: 之类的标识)无法深读,跳过
			continue
		}
		items = append(items, Item{
			FeedURL:     feedURL,
			FeedTitle:   title,
			Title:       strings.TrimSpace(htmltext.Strip(it.Title)),
			Link:        link,
			PublishedAt: publishedAt(it),
			Summary:     htmltext.Truncate(htmltext.Strip(articleSummary(it)), r.summaryChars),
		})
		if len(items) >= r.maxItems {
			break
		}
	}
	return title, items, nil
}

// articleLink 返回条目的链接:优先 Link,缺失时退回看起来是地址的 GUID。
func articleLink(it *gofeed.Item) string {
	if it.Link != "" {
		return it.Link
	}
	return it.GUID
}

// articleSummary 返回条目的正文,没有正文时用摘要。
func articleSummary(it *gofeed.Item) string {
	if it.Content != "" {
		return it.Content
	}
	return it.Description
}

// publishedAt 返回条目的发布时间:没有发布时间时退回更新时间,都没有返回零值。
func publishedAt(it *gofeed.Item) time.Time {
	if it.PublishedParsed != nil && !it.PublishedParsed.IsZero() {
		return *it.PublishedParsed
	}
	if it.UpdatedParsed != nil && !it.UpdatedParsed.IsZero() {
		return *it.UpdatedParsed
	}
	return time.Time{}
}
