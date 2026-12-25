// Package page reads pages and extracts the article text for deep reading.
//
// A request that times out is not retried. When a read fails for a reason that points to
// the host itself (it cannot be reached, the request is refused, the server errors, or no
// article text can be extracted), the host is recorded in the reachability cache and is
// not read again while the entry is valid. The cache is an infrastructure-level health
// record, not a source table: it is written only from read results, and no hosts are
// preset in it.
package page

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"

	"github.com/tomasgdl/infosentinel/backend/pkg/htmltext"
	"github.com/tomasgdl/infosentinel/backend/pkg/urlnorm"
)

// Read parameters (built-in constants; there is no global configuration).
const (
	// Timeout is the timeout of a single page request.
	Timeout = 15 * time.Second
	// MaxChars is the maximum number of characters in the article text.
	MaxChars = 4000
	// MaxBodyBytes is the read limit for the response body, which keeps abnormally large pages from filling memory.
	MaxBodyBytes = 3 << 20
	// MinTextChars is the minimum number of characters for the extracted result to count as article text; anything below it is treated as no article text extracted.
	MinTextChars = 40
	// UserAgent is the client identifier sent in the request headers.
	UserAgent = "InfoSentinel/0.1 (+page-reader)"
)

// Error categories. Callers tell them apart with errors.Is.
var (
	// ErrInvalidURL indicates that the input is not a usable http(s) URL.
	ErrInvalidURL = errors.New("invalid page URL")
	// ErrNotHTML indicates that the URL does not return a page (a PDF or an image, for example).
	ErrNotHTML = errors.New("URL is not a page")
	// ErrNoContent indicates that not enough article text was extracted from the page, which is common for pages that need script rendering or sit behind anti-scraping blocks.
	ErrNoContent = errors.New("no article text extracted")
	// ErrUnreachable indicates that the host failed to read recently and is still within the validity period of the reachability cache.
	ErrUnreachable = errors.New("host failed to read recently, deep reading paused")
)

// Page is a page that has been read.
type Page struct {
	// URL is the canonical final URL (after redirects have been followed).
	URL string
	// Title is the title: the h1 in the article text comes first, then the page's declared title.
	Title string
	// Site is the host the page lives on.
	Site string
	// PublishedAt is the publish time declared by the page; the zero value means the page declares none.
	PublishedAt time.Time
	// Text is the article text as plain text, broken into lines by paragraph and already truncated.
	Text string
}

// Reader reads pages.
type Reader struct {
	client   *http.Client
	maxChars int
	reach    *Reachability
}

// New creates a page reader with its own in-process reachability cache.
func New() *Reader {
	return &Reader{
		client:   &http.Client{Timeout: Timeout},
		maxChars: MaxChars,
		reach:    NewReachability(),
	}
}

// Read reads a page. When the host is within the validity period of the reachability
// cache, no request is made and an error wrapping ErrUnreachable is returned. Nothing
// is recorded in the cache when the caller's context is canceled.
func (r *Reader) Read(ctx context.Context, rawURL string) (Page, error) {
	canonical := urlnorm.Canonical("", rawURL)
	if canonical == "" {
		return Page{}, ErrInvalidURL
	}
	site := urlnorm.Host(canonical)
	if remaining := r.reach.Remaining(site); remaining > 0 {
		return Page{URL: canonical, Site: site},
			fmt.Errorf("%w: retry in %s", ErrUnreachable, remaining.Round(time.Minute))
	}

	page, err := r.read(ctx, canonical, site)
	if err != nil && ctx.Err() == nil && domainFailure(err) {
		r.reach.MarkFailed(site)
	}
	return page, err
}

// domainFailure reports whether the cause of a read failure points to the host itself.
// An invalid URL, a response that is not a page, a single missing page and cancellation
// by the caller do not count: they do not mean this host cannot be read.
func domainFailure(err error) bool {
	switch {
	case errors.Is(err, ErrInvalidURL), errors.Is(err, ErrNotHTML):
		return false
	}
	var se *statusError
	if errors.As(err, &se) {
		return se.code == http.StatusForbidden || se.code == http.StatusTooManyRequests || se.code >= 500
	}
	return true
}

// statusError indicates that the server returned a status code other than 200.
type statusError struct {
	code int
}

func (e *statusError) Error() string {
	return fmt.Sprintf("HTTP %d", e.code)
}

// read makes the request and parses the page.
func (r *Reader) read(ctx context.Context, canonical, site string) (Page, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, canonical, nil)
	if err != nil {
		return Page{}, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml;q=0.9,*/*;q=0.7")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")

	resp, err := r.client.Do(req)
	if err != nil {
		return Page{}, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	final := urlnorm.Canonical("", resp.Request.URL.String())
	page := Page{URL: final, Site: urlnorm.Host(final)}
	if resp.StatusCode != http.StatusOK {
		return page, &statusError{code: resp.StatusCode}
	}
	contentType := resp.Header.Get("Content-Type")
	if contentType != "" && !isHTML(contentType) {
		return page, fmt.Errorf("%w:%s", ErrNotHTML, strings.TrimSpace(strings.Split(contentType, ";")[0]))
	}

	title, published, text, err := r.parse(resp.Body, contentType, page.Site)
	if err != nil {
		return page, err
	}
	if len([]rune(text)) < MinTextChars {
		return page, ErrNoContent
	}
	page.Title, page.PublishedAt, page.Text = title, published, text
	return page, nil
}

// parse reads the response body and extracts the title, the publish time and the article text (already truncated).
func (r *Reader) parse(body io.Reader, contentType, host string) (string, time.Time, string, error) {
	limited := io.LimitReader(body, MaxBodyBytes)
	// Convert to UTF-8 going by the Content-Type or the page's charset declaration; when it cannot be recognized, read as is
	reader, err := charset.NewReader(limited, contentType)
	if err != nil {
		reader = limited
	}

	doc, err := html.Parse(reader)
	if err != nil {
		return "", time.Time{}, "", fmt.Errorf("parse page: %w", err)
	}
	title, published, text := extract(doc, host)
	return title, published, htmltext.Truncate(text, r.maxChars), nil
}

// isHTML reports whether the Content-Type is that of a page.
func isHTML(contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	return ct == "text/html" || ct == "application/xhtml+xml"
}
