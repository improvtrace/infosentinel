// Package search provides the provider abstraction for web search services: unified query and
// result types, a provider chain that falls back in order, and a circuit breaker scoped to a
// single run.
//
// A search service is collection infrastructure (a configurable, replaceable service), not a
// source of information for the report; the client of each concrete service lives in its own
// file in this package.
package search

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Provider type identifiers and built-in default URLs.
const (
	// TypeDeepSeek is the provider type of the DeepSeek search service.
	TypeDeepSeek = "deepseek"
	// DefaultDeepSeekBaseURL is the API root URL of the DeepSeek search service.
	DefaultDeepSeekBaseURL = "https://api.deepseek.com"
)

// DefaultCount is the number of results returned when no count is given.
const DefaultCount = 10

// breakerLimit is how many consecutive failures trip the circuit breaker.
const breakerLimit = 2

var (
	// ErrCircuitOpen means the provider has failed consecutively in the current scope and is
	// no longer attempted; the error message carries the cause of the first failure.
	ErrCircuitOpen = errors.New("search channel unavailable this run")
	// ErrNoProviders means the chain has no providers at all (not configured or missing an API key).
	ErrNoProviders = errors.New("no search service available")
)

// Query is a single search request.
type Query struct {
	// Text is the query keywords.
	Text string
	// Site restricts the domain; empty means no restriction.
	Site string
	// Lang restricts the language (such as zh or en); empty means no restriction.
	Lang string
	// After is the lower time bound on the publish time; nil means no restriction.
	After *time.Time
	// Before is the upper time bound on the publish time; nil means no restriction.
	Before *time.Time
	// Count is the desired number of results; <= 0 uses DefaultCount.
	Count int
}

// CountOf returns the effective result count.
func (q Query) CountOf() int {
	if q.Count <= 0 {
		return DefaultCount
	}
	return q.Count
}

// Result is a single search result.
type Result struct {
	Title string
	URL   string
	// Summary is the long summary for the model; Snippet is the short summary for the UI.
	Summary  string
	Snippet  string
	SiteName string
	// PublishedAt is the publish time; nil means unknown.
	PublishedAt *time.Time
	// Authority is the authority rating 0-4; -1 means unknown.
	Authority int
	// Score is the relevance 0-3.
	Score float64
}

// Provider is a search service provider.
type Provider interface {
	// Name returns the provider type identifier (for configuration and logs).
	Name() string
	// Search runs a single search; it returns an error when the service is unavailable or
	// the request fails, and an empty result is not an error.
	Search(ctx context.Context, q Query) ([]Result, error)
}

// ValidType reports whether a provider type is supported.
func ValidType(providerType string) bool {
	return providerType == TypeDeepSeek
}

// circuit counts a provider's consecutive failures within one scope (one run): once the limit
// is reached it sends no further requests and returns ErrCircuitOpen directly, which avoids
// waiting repeatedly on an unreachable service.
type circuit struct {
	mu       sync.Mutex
	failures int
	cause    error
}

// allow returns nil when a request may be sent; it returns ErrCircuitOpen once tripped.
func (c *circuit) allow() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failures >= breakerLimit {
		return fmt.Errorf("%w: %v", ErrCircuitOpen, c.cause)
	}
	return nil
}

// record records the outcome of one request: a success resets the consecutive failures, a
// failure increments them and keeps the cause of the first one.
func (c *circuit) record(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.failures, c.cause = 0, nil
		return
	}
	if c.failures == 0 {
		c.cause = err
	}
	c.failures++
}

// guarded adds a circuit breaker to a provider.
type guarded struct {
	inner   Provider
	circuit *circuit
}

func (g *guarded) Name() string { return g.inner.Name() }

func (g *guarded) Search(ctx context.Context, q Query) ([]Result, error) {
	if err := g.circuit.allow(); err != nil {
		return nil, err
	}
	res, err := g.inner.Search(ctx, q)
	g.circuit.record(err)
	return res, err
}

// Chain 是按顺序回退的提供方链:前一个出错(或已熔断)时尝试下一个。
// 每个提供方各自熔断,不可达的服务在一个作用域里最多被尝试 breakerLimit 次。
// 空结果不触发回退:那是一次有效的回答,而不是故障。
type Chain struct {
	providers []Provider
}

// NewChain 用给定提供方构建回退链;每个提供方包一层熔断。
func NewChain(providers ...Provider) *Chain {
	ch := &Chain{providers: make([]Provider, 0, len(providers))}
	for _, p := range providers {
		ch.providers = append(ch.providers, &guarded{inner: p, circuit: &circuit{}})
	}
	return ch
}

// Len 返回链上的提供方数量。
func (c *Chain) Len() int { return len(c.providers) }

// Providers 返回链上提供方的副本(带熔断),供逐个预检使用。
func (c *Chain) Providers() []Provider {
	return append(make([]Provider, 0, len(c.providers)), c.providers...)
}

// Name 返回链的标识:各提供方的类型名,以逗号连接。
func (c *Chain) Name() string {
	names := make([]string, 0, len(c.providers))
	for _, p := range c.providers {
		names = append(names, p.Name())
	}
	return strings.Join(names, ",")
}

// Search 依次尝试链上的提供方;全部失败时返回合并后的错误。
func (c *Chain) Search(ctx context.Context, q Query) ([]Result, error) {
	if len(c.providers) == 0 {
		return nil, ErrNoProviders
	}
	errs := []error{}
	for _, p := range c.providers {
		res, err := p.Search(ctx, q)
		if err == nil {
			return res, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", p.Name(), err))
		if ctx.Err() != nil {
			break // 调用方已取消,不再尝试后续提供方
		}
	}
	return nil, errors.Join(errs...)
}
