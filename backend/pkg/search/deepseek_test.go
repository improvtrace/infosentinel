package search

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDeepSeekEndpoint(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    string
		wantErr string
	}{
		{"root URL gets /v1 appended", "https://api.deepseek.com", "https://api.deepseek.com/v1/tools/search", ""},
		{"/v1 already present is not repeated", "https://api.deepseek.com/v1", "https://api.deepseek.com/v1/tools/search", ""},
		{"trailing slash and whitespace removed", " https://api.deepseek.com/ ", "https://api.deepseek.com/v1/tools/search", ""},
		{"empty URL is an error", "", "", "base_url"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := deepSeekEndpoint(tc.in)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want an error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Errorf("endpoint = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBuildQuery(t *testing.T) {
	after := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	before := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		q    Query
		want string
	}{
		{"keywords only", Query{Text: "大模型 发布"}, "大模型 发布"},
		{"domain restriction", Query{Text: "政策", Site: "gov.cn"}, "政策 site:gov.cn"},
		{"language restriction", Query{Text: "tariff", Lang: "en"}, "tariff lang:en"},
		{"lower time bound as a date", Query{Text: "x", After: &after}, "x after:2026-12-21"},
		{
			"all conditions",
			Query{Text: " x ", Site: "a.com", Lang: "zh", After: &after, Before: &before},
			"x site:a.com lang:zh after:2026-12-21 before:2026-12-23",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := buildQuery(tc.q); got != tc.want {
				t.Errorf("buildQuery() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNewDeepSeek(t *testing.T) {
	t.Run("complete configuration", func(t *testing.T) {
		d, err := NewDeepSeek(Config{BaseURL: DefaultDeepSeekBaseURL, APIKey: "k"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if d.Name() != TypeDeepSeek {
			t.Errorf("Name() = %q, want %q", d.Name(), TypeDeepSeek)
		}
		if d.client.Timeout != DefaultTimeout {
			t.Errorf("default timeout = %v, want %v", d.client.Timeout, DefaultTimeout)
		}
	})
	t.Run("custom timeout is applied", func(t *testing.T) {
		d, err := NewDeepSeek(Config{BaseURL: DefaultDeepSeekBaseURL, APIKey: "k", Timeout: 2 * time.Second})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if d.client.Timeout != 2*time.Second {
			t.Errorf("timeout = %v, want 2s", d.client.Timeout)
		}
	})
	t.Run("missing API key is an error", func(t *testing.T) {
		if _, err := NewDeepSeek(Config{BaseURL: DefaultDeepSeekBaseURL}); err == nil {
			t.Fatal("a missing API key should fail at construction")
		}
	})
	t.Run("missing URL is an error", func(t *testing.T) {
		if _, err := NewDeepSeek(Config{APIKey: "k"}); err == nil {
			t.Fatal("a missing URL should fail at construction")
		}
	})
}

// requestCapture records the requests received by the test server.
type requestCapture struct {
	mu     sync.Mutex
	method string
	path   string
	auth   string
	body   deepSeekRequest
	hits   int
}

func (c *requestCapture) record(r *http.Request) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hits++
	c.method, c.path, c.auth = r.Method, r.URL.Path, r.Header.Get("Authorization")
	return json.NewDecoder(r.Body).Decode(&c.body)
}

// snapshot 返回请求记录的副本:处理请求的 goroutine 与做断言的 goroutine 不是同一个。
func (c *requestCapture) snapshot() requestCapture {
	c.mu.Lock()
	defer c.mu.Unlock()
	return requestCapture{
		method: c.method,
		path:   c.path,
		auth:   c.auth,
		body:   c.body,
		hits:   c.hits,
	}
}

func TestDeepSeekSearch(t *testing.T) {
	published := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)

	// newServer 启动返回固定响应体的测试服务,并返回请求记录。
	newServer := func(t *testing.T, status int, body string) (*httptest.Server, *requestCapture) {
		t.Helper()
		cap := &requestCapture{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := cap.record(r); err != nil {
				t.Errorf("读取请求体: %v", err)
			}
			w.WriteHeader(status)
			if _, err := io.WriteString(w, body); err != nil {
				t.Errorf("写响应: %v", err)
			}
		}))
		t.Cleanup(srv.Close)
		return srv, cap
	}

	t.Run("正常返回并映射字段", func(t *testing.T) {
		srv, cap := newServer(t, http.StatusOK, `{"results":[
			{"rerank_score":2.5,"title":"T","url":"https://a.com/x","snippet":"s","summary":"m","site_name":"A",
			 "date":"2026-12-22T08:00:00Z","authority":3},
			{"title":"U","url":"https://b.com/y","date":null,"authority":null}
		]}`)
		d, err := NewDeepSeek(Config{BaseURL: srv.URL, APIKey: "k"})
		if err != nil {
			t.Fatalf("构建客户端: %v", err)
		}
		after := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)

		res, err := d.Search(t.Context(), Query{Text: "x", After: &after, Count: 7})
		if err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		if len(res) != 2 {
			t.Fatalf("应返回 2 条,得到 %d", len(res))
		}
		first := res[0]
		if first.Title != "T" || first.URL != "https://a.com/x" || first.Summary != "m" || first.Snippet != "s" {
			t.Errorf("首条文本字段不符: %+v", first)
		}
		if first.SiteName != "A" || first.Authority != 3 || first.Score != 2.5 {
			t.Errorf("首条评分字段不符: %+v", first)
		}
		if first.PublishedAt == nil || !first.PublishedAt.Equal(published) {
			t.Errorf("首条发布时间应为 %v,得到 %v", published, first.PublishedAt)
		}
		if second := res[1]; second.Authority != -1 || second.PublishedAt != nil {
			t.Errorf("未知字段应取 -1 / nil,得到 %+v", second)
		}

		got := cap.snapshot()
		if got.method != http.MethodPost || got.path != "/v1/tools/search" {
			t.Errorf("请求 = %s %s,期望 POST /v1/tools/search", got.method, got.path)
		}
		if got.auth != "Bearer k" {
			t.Errorf("鉴权头 = %q,期望 Bearer k", got.auth)
		}
		if want := "x after:2026-12-21"; got.body.Query != want {
			t.Errorf("query = %q,期望 %q", got.body.Query, want)
		}
		if got.body.Count != 7 {
			t.Errorf("count = %d,期望 7", got.body.Count)
		}
	})

	t.Run("未指定条数取默认", func(t *testing.T) {
		srv, cap := newServer(t, http.StatusOK, `{"results":[]}`)
		d, err := NewDeepSeek(Config{BaseURL: srv.URL + "/", APIKey: "k"})
		if err != nil {
			t.Fatalf("构建客户端: %v", err)
		}
		if _, err := d.Search(t.Context(), Query{Text: "x"}); err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		if got := cap.snapshot().body.Count; got != DefaultCount {
			t.Errorf("count = %d,期望 %d", got, DefaultCount)
		}
	})

	t.Run("空结果返回空切片", func(t *testing.T) {
		srv, _ := newServer(t, http.StatusOK, `{"results":[]}`)
		d, err := NewDeepSeek(Config{BaseURL: srv.URL, APIKey: "k"})
		if err != nil {
			t.Fatalf("构建客户端: %v", err)
		}
		res, err := d.Search(t.Context(), Query{Text: "x"})
		if err != nil {
			t.Fatalf("空结果不是错误: %v", err)
		}
		if res == nil || len(res) != 0 {
			t.Errorf("应返回非 nil 的空切片,得到 %#v", res)
		}
	})

	t.Run("HTTP 错误带上状态码与正文且不重试", func(t *testing.T) {
		srv, cap := newServer(t, http.StatusUnauthorized, `{"error":"bad key"}`)
		d, err := NewDeepSeek(Config{BaseURL: srv.URL, APIKey: "k"})
		if err != nil {
			t.Fatalf("构建客户端: %v", err)
		}

		_, err = d.Search(t.Context(), Query{Text: "x"})
		if err == nil {
			t.Fatal("非 200 应报错")
		}
		for _, want := range []string{"HTTP 401", "bad key"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("错误 %q 未包含 %q", err.Error(), want)
			}
		}
		if hits := cap.snapshot().hits; hits != 1 {
			t.Errorf("失败不应重试,服务被请求 %d 次", hits)
		}
	})

	t.Run("响应不是 JSON", func(t *testing.T) {
		srv, _ := newServer(t, http.StatusOK, `oops`)
		d, err := NewDeepSeek(Config{BaseURL: srv.URL, APIKey: "k"})
		if err != nil {
			t.Fatalf("构建客户端: %v", err)
		}
		if _, err := d.Search(t.Context(), Query{Text: "x"}); err == nil {
			t.Fatal("非 JSON 响应应报错")
		}
	})

	t.Run("超时报错", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(200 * time.Millisecond)
		}))
		t.Cleanup(srv.Close)
		d, err := NewDeepSeek(Config{BaseURL: srv.URL, APIKey: "k", Timeout: 30 * time.Millisecond})
		if err != nil {
			t.Fatalf("构建客户端: %v", err)
		}
		start := time.Now()
		_, err = d.Search(t.Context(), Query{Text: "x"})
		if err == nil {
			t.Fatal("超时应报错")
		}
		if !strings.Contains(err.Error(), "请求搜索服务") {
			t.Errorf("超时错误应带上下文,得到 %q", err.Error())
		}
		if elapsed := time.Since(start); elapsed > 150*time.Millisecond {
			t.Errorf("应按超时快速返回,耗时 %v", elapsed)
		}
	})

	t.Run("调用方取消", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(200 * time.Millisecond)
		}))
		t.Cleanup(srv.Close)
		d, err := NewDeepSeek(Config{BaseURL: srv.URL, APIKey: "k"})
		if err != nil {
			t.Fatalf("构建客户端: %v", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := d.Search(ctx, Query{Text: "x"}); err == nil {
			t.Fatal("已取消的请求应报错")
		}
	})
}
