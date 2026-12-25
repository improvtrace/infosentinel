package search

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// DefaultTimeout is the default timeout of a single search request. Failed requests are not
// retried: search is only one of the collection channels, and when the service is unreachable
// the caller should move on to other channels as soon as possible.
const DefaultTimeout = 5 * time.Second

// maxErrorBodyBytes is the limit on reading an error response body, used only to carry the
// cause back in the error message.
const maxErrorBodyBytes = 512

// Config is the connection configuration needed to build a provider.
type Config struct {
	// BaseURL is the provider API root URL.
	BaseURL string
	// APIKey is the access key.
	APIKey string
	// Timeout is the timeout of a single request; 0 uses DefaultTimeout.
	Timeout time.Duration
}

// New builds a provider instance by provider type; it returns an error for an unknown type or
// incomplete configuration.
func New(providerType string, cfg Config) (Provider, error) {
	switch providerType {
	case TypeDeepSeek:
		return NewDeepSeek(cfg)
	default:
		return nil, fmt.Errorf("unsupported search service provider type %q", providerType)
	}
}

// DeepSeek is the client of the DeepSeek search service: POST {base}/v1/tools/search with
// Bearer authentication.
type DeepSeek struct {
	endpoint string
	apiKey   string
	client   *http.Client
}

// Name returns the provider type identifier.
func (d *DeepSeek) Name() string { return TypeDeepSeek }

// NewDeepSeek creates the DeepSeek search client. Incomplete configuration is reported here
// rather than discovered on the first request.
func NewDeepSeek(cfg Config) (*DeepSeek, error) {
	if cfg.APIKey == "" {
		return nil, fmt.Errorf("deepseek search provider has no API key")
	}
	endpoint, err := deepSeekEndpoint(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &DeepSeek{
		endpoint: endpoint,
		apiKey:   cfg.APIKey,
		client:   &http.Client{Timeout: timeout},
	}, nil
}

// deepSeekEndpoint derives the search endpoint from the API root URL: when the root URL already
// ends with /v1 it is appended directly, otherwise /v1 is added first.
func deepSeekEndpoint(baseURL string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return "", fmt.Errorf("deepseek search provider has no base_url")
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/tools/search", nil
	}
	return base + "/v1/tools/search", nil
}

// deepSeekRequest is the search request body.
type deepSeekRequest struct {
	Query string `json:"query"`
	Count int    `json:"count"`
}

// deepSeekResponse is the search response body: the result array is under the results field.
type deepSeekResponse struct {
	Results []deepSeekResult `json:"results"`
}

// deepSeekResult is a single result; date and authority are null when unknown, so they are
// received as pointers.
type deepSeekResult struct {
	RerankScore float64    `json:"rerank_score"`
	Title       string     `json:"title"`
	URL         string     `json:"url"`
	Snippet     string     `json:"snippet"`
	Summary     string     `json:"summary"`
	SiteName    string     `json:"site_name"`
	Date        *time.Time `json:"date"`
	Authority   *int       `json:"authority"`
}

// Search runs a single search.
func (d *DeepSeek) Search(ctx context.Context, q Query) ([]Result, error) {
	body, err := json.Marshal(deepSeekRequest{Query: buildQuery(q), Count: q.CountOf()})
	if err != nil {
		return nil, fmt.Errorf("create search request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create search request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+d.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := d.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request search service: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("search service returned HTTP %d: %s", resp.StatusCode, readSnippet(resp.Body))
	}
	var out deepSeekResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("parse search results: %w", err)
	}
	return toResults(out.Results), nil
}

// buildQuery 把查询条件拼成搜索串:域名、语言、时间用服务支持的运算符表达。
func buildQuery(q Query) string {
	parts := make([]string, 0, 5)
	parts = append(parts, strings.TrimSpace(q.Text))
	if q.Site != "" {
		parts = append(parts, "site:"+q.Site)
	}
	if q.Lang != "" {
		parts = append(parts, "lang:"+q.Lang)
	}
	if q.After != nil {
		parts = append(parts, "after:"+q.After.Format("2006-01-02"))
	}
	if q.Before != nil {
		parts = append(parts, "before:"+q.Before.Format("2006-01-02"))
	}
	return strings.Join(parts, " ")
}

// toResults 把响应条目映射为统一结果;没有条目时返回空切片而不是 nil。
func toResults(items []deepSeekResult) []Result {
	out := make([]Result, 0, len(items))
	for _, it := range items {
		r := Result{
			Title:       it.Title,
			URL:         it.URL,
			Summary:     it.Summary,
			Snippet:     it.Snippet,
			SiteName:    it.SiteName,
			PublishedAt: it.Date,
			Authority:   -1,
			Score:       it.RerankScore,
		}
		if it.Authority != nil {
			r.Authority = *it.Authority
		}
		out = append(out, r)
	}
	return out
}

// readSnippet 读取响应正文的前若干字节用于错误信息;读取失败时返回空串。
func readSnippet(r io.Reader) string {
	raw, err := io.ReadAll(io.LimitReader(r, maxErrorBodyBytes))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}
