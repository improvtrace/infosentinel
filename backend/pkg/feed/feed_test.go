package feed

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tomasgdl/infosentinel/backend/pkg/urlnorm"
)

// handler is the feed routing for tests: path → response body; a value starting with "!"
// means that status code is returned directly.
type handler map[string]string

func (h handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, ok := h[r.URL.Path]
	if !ok || strings.HasPrefix(body, "!") {
		status := http.StatusNotFound
		if ok {
			fmt.Sscanf(body, "!%d", &status)
		}
		http.Error(w, "not found", status)
		return
	}
	w.Header().Set("Content-Type", "application/rss+xml")
	if _, err := w.Write([]byte(body)); err != nil {
		return
	}
}

// newServer starts a test server for handler h.
func newServer(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

const rssFeed = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <title>安全通告</title>
  <item>
    <title>第一篇 &amp; 通告</title>
    <link>/alerts/1?utm_source=rss</link>
    <guid>https://alerts.example.com/tags/1</guid>
    <pubDate>Mon, 21 Dec 2026 08:00:00 GMT</pubDate>
    <description><![CDATA[<p>摘要<b>加粗</b></p><script>track()</script>]]></description>
  </item>
  <item>
    <title>相对路径的条目</title>
    <link>../alerts/2/</link>
  </item>
  <item>
    <title>只有标识没有链接</title>
    <guid>tag:alerts.example.com,2026:3</guid>
  </item>
  <item>
    <title>用标识当地址</title>
    <guid IsPermaLink="true">https://alerts.example.com/alerts/4</guid>
    <pubDate>bad date</pubDate>
  </item>
</channel></rss>`

const atomFeed = `<?xml version="1.0" encoding="utf-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <title> Atom 源 </title>
  <entry>
    <title>Atom 条目</title>
    <link rel="alternate" href="https://atom.example.com/posts/1#comment"/>
    <updated>2026-12-20T10:00:00Z</updated>
    <content type="html">&lt;p&gt;正文&lt;/p&gt;</content>
  </entry>
</feed>`

func TestFetch(t *testing.T) {
	base := newServer(t, handler{
		"/rss":     rssFeed,
		"/atom":    atomFeed,
		"/missing": "!404",
		"/broken":  "!503",
		"/html":    "<html><body><p>这是个网页</p></body></html>",
	})

	items := []string{base + "/rss", base + "/atom", base + "/missing", base + "/broken", base + "/html", "not a url", "/relative"}
	results := New().Fetch(t.Context(), items)

	if len(results) != len(items) {
		t.Fatalf("number of results should match the input, got %d", len(results))
	}

	t.Run("results follow input order and URLs are canonical", func(t *testing.T) {
		for i, res := range results {
			if res.FeedURL != items[i] {
				t.Errorf("result %d URL = %q, want %q", i, res.FeedURL, items[i])
			}
		}
	})

	t.Run("RSS: title, link, time and summary", func(t *testing.T) {
		res := results[0]
		if res.Err != nil {
			t.Fatalf("should not fail: %v", res.Err)
		}
		if res.FeedTitle != "安全通告" {
			t.Errorf("feed title = %q", res.FeedTitle)
		}
		if len(res.Items) != 3 {
			t.Fatalf("want 3 items (the one without a link is skipped), got %d: %+v", len(res.Items), res.Items)
		}

		first := res.Items[0]
		if first.Title != "第一篇 & 通告" {
			t.Errorf("title should have entities decoded, got %q", first.Title)
		}
		if want := base + "/alerts/1"; first.Link != want {
			t.Errorf("link = %q, want %q with the relative URL resolved against the feed URL and "+
				"tracking parameters removed", first.Link, want)
		}
		if want := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC); !first.PublishedAt.Equal(want) {
			t.Errorf("publish time = %v, want %v", first.PublishedAt, want)
		}
		if first.Summary != "摘要加粗" {
			t.Errorf("summary should be plain text with tags and scripts removed (no spaces added "+
				"around inline tags), got %q", first.Summary)
		}
		if first.FeedURL != base+"/rss" || first.FeedTitle != "安全通告" {
			t.Errorf("item should carry the feed URL and feed title, got %+v", first)
		}

		second := res.Items[1]
		if want := base + "/alerts/2"; second.Link != want {
			t.Errorf("link = %q, want %q with dot segments resolved and the trailing slash removed",
				second.Link, want)
		}
		if !second.PublishedAt.IsZero() {
			t.Errorf("item without a time should be the zero value, got %v", second.PublishedAt)
		}
	})

	t.Run("RSS: GUID is used as the link when it is a URL, an unparseable time counts as unknown", func(t *testing.T) {
		last := results[0].Items[2]
		if want := "https://alerts.example.com/alerts/4"; last.Link != want {
			t.Errorf("link = %q, want %q", last.Link, want)
		}
		if !last.PublishedAt.IsZero() {
			t.Errorf("an unparseable time should be the zero value, got %v", last.PublishedAt)
		}
	})

	t.Run("Atom: content is used as the summary, updated time when there is no publish time", func(t *testing.T) {
		res := results[1]
		if res.Err != nil {
			t.Fatalf("should not fail: %v", res.Err)
		}
		if res.FeedTitle != "Atom 源" {
			t.Errorf("feed title should have surrounding whitespace trimmed, got %q", res.FeedTitle)
		}
		if len(res.Items) != 1 {
			t.Fatalf("want 1 item, got %d", len(res.Items))
		}
		it := res.Items[0]
		if want := "https://atom.example.com/posts/1"; it.Link != want {
			t.Errorf("link = %q, want %q with the fragment removed", it.Link, want)
		}
		if want := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC); !it.PublishedAt.Equal(want) {
			t.Errorf("time = %v, want the updated time %v", it.PublishedAt, want)
		}
		if it.Summary != "正文" {
			t.Errorf("summary = %q, want the content", it.Summary)
		}
	})

	t.Run("each failure returns its own reason without affecting other feeds", func(t *testing.T) {
		cases := []struct {
			name     string
			res      Result
			contains string
			is       error
		}{
			{"HTTP 404", results[2], "HTTP 404", nil},
			{"HTTP 503", results[3], "HTTP 503", nil},
			{"web page returned", results[4], "URL is not a feed", ErrNotFeed},
			{"unparseable input", results[5], "invalid feed URL", ErrInvalidURL},
			{"relative URL", results[6], "invalid feed URL", ErrInvalidURL},
		}
		for _, tc := range cases {
			if tc.res.Err == nil {
				t.Errorf("%s: should fail", tc.name)
				continue
			}
			if !strings.Contains(tc.res.Err.Error(), tc.contains) {
				t.Errorf("%s: error = %q, should contain %q", tc.name, tc.res.Err, tc.contains)
			}
			if tc.is != nil && !errors.Is(tc.res.Err, tc.is) {
				t.Errorf("%s: error %q should match %v under errors.Is", tc.name, tc.res.Err, tc.is)
			}
			if len(tc.res.Items) != 0 {
				t.Errorf("%s: no items expected on failure, got %d", tc.name, len(tc.res.Items))
			}
		}
	})
}

func TestFetchLimits(t *testing.T) {
	longSummary := "<p>" + strings.Repeat("很长的摘要", 200) + "</p>"
	var many strings.Builder
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&many, "<item><title>t%d</title><link>/p/%d</link></item>", i, i)
	}
	base := newServer(t, handler{
		"/long": `<rss version="2.0"><channel><item><title>t</title><link>/1</link><description>` + longSummary + `</description></item></channel></rss>`,
		"/many": `<rss version="2.0"><channel><title>多</title>` + many.String() + `</channel></rss>`,
	})

	t.Run("摘要按字符数截断", func(t *testing.T) {
		res := New().Fetch(t.Context(), []string{base + "/long"})[0]
		if res.Err != nil {
			t.Fatalf("不应失败: %v", res.Err)
		}
		got := []rune(res.Items[0].Summary)
		if len(got) > SummaryChars || !strings.HasSuffix(res.Items[0].Summary, "…") {
			t.Errorf("摘要应截断到 %d 字符以内并带省略号,得到 %d 字符: %q", SummaryChars, len(got), res.Items[0].Summary)
		}
	})

	t.Run("单个源最多返回 MaxItemsPerFeed 条", func(t *testing.T) {
		res := New().Fetch(t.Context(), []string{base + "/many"})[0]
		if res.Err != nil {
			t.Fatalf("不应失败: %v", res.Err)
		}
		if len(res.Items) != MaxItemsPerFeed {
			t.Errorf("应有 %d 条,得到 %d", MaxItemsPerFeed, len(res.Items))
		}
		if res.FeedTitle != "多" {
			t.Errorf("源标题 = %q", res.FeedTitle)
		}
	})

	t.Run("没有标题的源用主机名", func(t *testing.T) {
		res := New().Fetch(t.Context(), []string{base + "/long"})[0]
		if res.FeedTitle != urlnorm.Host(base) {
			t.Errorf("源标题 = %q,期望主机名 %q", res.FeedTitle, urlnorm.Host(base))
		}
	})
}

// TestFetchParallel 验证内部并行且有并发上限:并发数不超过设定值,总耗时分批而不是串行相加。
func TestFetchParallel(t *testing.T) {
	const (
		feeds       = 6
		concurrency = 3
		each        = 60 * time.Millisecond
	)
	var inflight, peak atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := inflight.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		defer inflight.Add(-1)
		time.Sleep(each)
		w.Header().Set("Content-Type", "application/rss+xml")
		fmt.Fprint(w, `<rss version="2.0"><channel><title>t</title></channel></rss>`)
	}))
	t.Cleanup(srv.Close)

	urls := make([]string, feeds)
	for i := range urls {
		urls[i] = fmt.Sprintf("%s/%d", srv.URL, i)
	}
	r := New()
	r.concurrency = concurrency

	start := time.Now()
	results := r.Fetch(t.Context(), urls)
	elapsed := time.Since(start)

	for i, res := range results {
		if res.Err != nil {
			t.Errorf("第 %d 个源不应失败: %v", i, res.Err)
		}
	}
	if p := peak.Load(); p > concurrency {
		t.Errorf("并发峰值 %d 超过上限 %d", p, concurrency)
	}
	if p := peak.Load(); p < 2 {
		t.Errorf("并发峰值 %d,源应并行读取", p)
	}
	batches := (feeds + concurrency - 1) / concurrency
	if elapsed < time.Duration(batches)*each/2 {
		t.Errorf("总耗时 %v 过短,%d 个源、并发 %d 时至少应接近 %d 批", elapsed, feeds, concurrency, batches)
	}
	if elapsed >= time.Duration(feeds)*each {
		t.Errorf("总耗时 %v,不应退化为串行(%v)", elapsed, time.Duration(feeds)*each)
	}
}

func TestFetchCanceled(t *testing.T) {
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		arrived <- struct{}{}
		<-release
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan []Result, 1)
	go func() {
		done <- New().Fetch(ctx, []string{srv.URL + "/a", srv.URL + "/b"})
	}()

	// 等两个请求都挂在服务端后再取消:它们应立即带着取消错误返回
	for range 2 {
		select {
		case <-arrived:
		case <-time.After(2 * time.Second):
			t.Fatal("请求没有到达服务端")
		}
	}
	cancel()

	select {
	case results := <-done:
		for i, res := range results {
			if !errors.Is(res.Err, context.Canceled) {
				t.Errorf("第 %d 个源的错误 = %v,期望 context.Canceled", i, res.Err)
			}
		}
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("取消后 Fetch 没有及时返回")
	}
	close(release)
}
