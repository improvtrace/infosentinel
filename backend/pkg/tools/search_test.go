package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tomasgdl/infosentinel/backend/pkg/search"
)

// fakeSearchProvider is the search provider used by tests: it records the
// queries it receives and answers through fn.
type fakeSearchProvider struct {
	mu      sync.Mutex
	queries []search.Query
	fn      func(search.Query) ([]search.Result, error)
}

func (f *fakeSearchProvider) Name() string { return "fake" }

func (f *fakeSearchProvider) Search(_ context.Context, q search.Query) ([]search.Result, error) {
	f.mu.Lock()
	f.queries = append(f.queries, q)
	f.mu.Unlock()
	return f.fn(q)
}

func (f *fakeSearchProvider) lastQuery() (search.Query, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.queries) == 0 {
		return search.Query{}, false
	}
	return f.queries[len(f.queries)-1], true
}

func newSearchToolForTest(t *testing.T, provider search.Provider) (*searchTool, *SeenStore) {
	t.Helper()
	store, err := NewSeenStore("", DedupDays)
	if err != nil {
		t.Fatalf("NewSeenStore: %v", err)
	}
	return &searchTool{provider: provider, store: store, nowFn: time.Now}, store
}

// decodeSearchResult decodes the JSON returned by the tool.
func decodeSearchResult(t *testing.T, out string) (items []searchResultItem, note, errText string) {
	t.Helper()
	var res struct {
		Results []searchResultItem `json:"results"`
		Note    string             `json:"note"`
		Error   string             `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("tool output is not valid JSON: %v", err)
	}
	return res.Results, res.Note, res.Error
}

func sampleResults() []search.Result {
	published := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	return []search.Result{
		{Title: "甲", URL: "https://a.com/1", Summary: "摘要甲", SiteName: "A", PublishedAt: &published, Authority: 3},
		{Title: "乙", URL: "https://b.com/2", Summary: strings.Repeat("长", 600), SiteName: "B", Authority: -1},
	}
}

func TestNewSearchTool(t *testing.T) {
	if _, err := NewSearchTool(nil, nil); err == nil {
		t.Error("a nil provider should return an error")
	}
	provider := &fakeSearchProvider{fn: func(search.Query) ([]search.Result, error) { return nil, nil }}
	if _, err := NewSearchTool(provider, nil); err != nil {
		t.Errorf("a non-nil provider should not return an error: %v", err)
	}
}

func TestSearchInvoke(t *testing.T) {
	t.Run("empty query does not call the provider", func(t *testing.T) {
		provider := &fakeSearchProvider{fn: func(search.Query) ([]search.Result, error) {
			t.Error("an empty query should not call the provider")
			return nil, nil
		}}
		st, _ := newSearchToolForTest(t, provider)

		out, err := st.invoke(t.Context(), &searchToolParams{Query: "  "})
		if err != nil {
			t.Fatalf("invoke: %v", err)
		}
		if _, _, errText := decodeSearchResult(t, out); errText == "" {
			t.Error("an empty query should return an error")
		}
	})

	t.Run("invalid time_range", func(t *testing.T) {
		provider := &fakeSearchProvider{fn: func(search.Query) ([]search.Result, error) { return nil, nil }}
		st, _ := newSearchToolForTest(t, provider)

		out, err := st.invoke(t.Context(), &searchToolParams{Query: "x", TimeRange: "y"})
		if err != nil {
			t.Fatalf("invoke: %v", err)
		}
		if _, _, errText := decodeSearchResult(t, out); !strings.Contains(errText, "time_range must be one of") {
			t.Errorf("expected the valid values to be listed, got %q", errText)
		}
		if _, called := provider.lastQuery(); called {
			t.Error("invalid parameters should not call the provider")
		}
	})

	t.Run("provider error explicitly says not to retry", func(t *testing.T) {
		provider := &fakeSearchProvider{fn: func(search.Query) ([]search.Result, error) {
			return nil, errors.New("search channel unavailable this run: connection timed out")
		}}
		st, _ := newSearchToolForTest(t, provider)

		out, err := st.invoke(t.Context(), &searchToolParams{Query: "x"})
		if err != nil {
			t.Fatalf("a tool error should be returned as data instead of interrupting the loop: %v", err)
		}
		_, note, errText := decodeSearchResult(t, out)
		if !strings.Contains(errText, "connection timed out") {
			t.Errorf("error should carry the failure reason, got %q", errText)
		}
		if !strings.Contains(note, "不要重试") {
			t.Errorf("note should explicitly say not to retry, got %q", note)
		}
	})

	t.Run("normal return: dedup, field mapping and summary truncation", func(t *testing.T) {
		provider := &fakeSearchProvider{fn: func(search.Query) ([]search.Result, error) {
			return sampleResults(), nil
		}}
		st, store := newSearchToolForTest(t, provider)
		store.Mark([]string{"https://a.com/1"}, time.Now()) // https://a.com/1 was already seen and should be filtered out

		out, err := st.invoke(t.Context(), &searchToolParams{Query: "x"})
		if err != nil {
			t.Fatalf("invoke: %v", err)
		}
		items, _, errText := decodeSearchResult(t, out)
		if errText != "" {
			t.Fatalf("expected no error, got %q", errText)
		}
		if len(items) != 1 || items[0].URL != "https://b.com/2" {
			t.Fatalf("expected only https://b.com/2 (the one not yet seen) to be returned, got %+v", items)
		}
		got := items[0]
		if got.Title != "乙" || got.Site != "B" || got.Published != "" {
			t.Errorf("field mapping mismatch: %+v", got)
		}
		if n := len([]rune(got.Description)); n != searchSummaryChars+1 { // an ellipsis is appended after truncation
			t.Errorf("summary should be truncated to %d characters, got %d", searchSummaryChars, n)
		}
		// The returned link is marked as seen: calling again with the same result would have it filtered out
		if fresh := store.Filter([]string{"https://b.com/2"}); len(fresh) != 0 {
			t.Error("links returned to the model should be marked as seen")
		}

		q, ok := provider.lastQuery()
		if !ok {
			t.Fatal("the provider should have been called")
		}
		if q.Text != "x" || q.Count != searchMaxResults || q.After == nil {
			t.Errorf("query parameters mismatch: %+v", q)
		}
	})

	t.Run("explains the reason when everything is deduplicated", func(t *testing.T) {
		provider := &fakeSearchProvider{fn: func(search.Query) ([]search.Result, error) {
			return sampleResults(), nil
		}}
		st, store := newSearchToolForTest(t, provider)
		store.Mark([]string{"https://a.com/1", "https://b.com/2"}, time.Now())

		out, err := st.invoke(t.Context(), &searchToolParams{Query: "x"})
		if err != nil {
			t.Fatalf("invoke: %v", err)
		}
		items, note, _ := decodeSearchResult(t, out)
		if len(items) != 0 || !strings.Contains(note, "already reported") {
			t.Errorf("expected an empty result with a note saying it was already reported, got %d items, note=%q", len(items), note)
		}
	})

	t.Run("provider returns nothing", func(t *testing.T) {
		provider := &fakeSearchProvider{fn: func(search.Query) ([]search.Result, error) { return nil, nil }}
		st, _ := newSearchToolForTest(t, provider)

		out, err := st.invoke(t.Context(), &searchToolParams{Query: "x"})
		if err != nil {
			t.Fatalf("invoke: %v", err)
		}
		items, note, _ := decodeSearchResult(t, out)
		if len(items) != 0 || !strings.Contains(note, "no results") {
			t.Errorf("expected a note saying there are no results, got %d items, note=%q", len(items), note)
		}
	})
}

func TestTimeRangeStart(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		span    time.Duration
		wantErr bool
	}{
		{"one day", "d", 24 * time.Hour, false},
		{"one week", "w", 7 * 24 * time.Hour, false},
		{"defaults to one week", "", 7 * 24 * time.Hour, false},
		{"one month counted as 30 days", "m", 30 * 24 * time.Hour, false},
		{"invalid value", "y", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := timeRangeStart(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("expected no error: %v", err)
			}
			if diff := time.Since(*got) - tc.span; diff < -5*time.Second || diff > 5*time.Second {
				t.Errorf("the lower time bound is %v away from now, want about %v", time.Since(*got), tc.span)
			}
		})
	}
}

func TestSearchAnyTimeRange(t *testing.T) {
	// "a" asks for any time: the search service gets no lower bound at all.
	provider := &fakeSearchProvider{fn: func(search.Query) ([]search.Result, error) { return nil, nil }}
	st, _ := newSearchToolForTest(t, provider)

	out, err := st.invoke(t.Context(), &searchToolParams{Query: "background", TimeRange: "a"})
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	if _, _, errText := decodeSearchResult(t, out); errText != "" {
		t.Fatalf("expected no error, got %q", errText)
	}
	q, ok := provider.lastQuery()
	if !ok {
		t.Fatal("the provider should have been called")
	}
	if q.After != nil {
		t.Errorf("any time should send no lower bound, got %v", q.After)
	}
}
