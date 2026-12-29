package server

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/tomasgdl/infosentinel/backend/internal/config"
	"github.com/tomasgdl/infosentinel/backend/internal/repository"
	"github.com/tomasgdl/infosentinel/backend/pkg/logger"
)

// searchKeysRepo is an in-memory secret store. Only the secret methods are
// implemented; the embedded interface covers the rest of the aggregate.
type searchKeysRepo struct {
	repository.Repository
	secrets map[string]string
}

func newSearchKeysRepo(secrets map[string]string) *searchKeysRepo {
	return &searchKeysRepo{secrets: secrets}
}

func (r *searchKeysRepo) SetSecret(_ context.Context, name, plaintext string) error {
	r.secrets[name] = plaintext
	return nil
}

func (r *searchKeysRepo) GetSecret(_ context.Context, name string) (string, error) {
	v, ok := r.secrets[name]
	if !ok {
		return "", repository.ErrNotFound
	}
	return v, nil
}

func (r *searchKeysRepo) DeleteSecret(_ context.Context, name string) error {
	if _, ok := r.secrets[name]; !ok {
		return repository.ErrNotFound
	}
	delete(r.secrets, name)
	return nil
}

func (r *searchKeysRepo) ListSecrets(_ context.Context) ([]string, error) {
	names := make([]string, 0, len(r.secrets))
	for name := range r.secrets {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// searchTestServer returns a server wired to the given stored secrets.
func searchTestServer(secrets map[string]string) *Server {
	return &Server{d: Deps{Repo: newSearchKeysRepo(secrets), Log: logger.NewDiscard()}}
}

// endpoint builds one deepseek endpoint; the name is left to the caller because
// saveSearchKeys expects a finalized list.
func endpoint(name, baseURL string) repository.SearchProviderConfig {
	return repository.SearchProviderConfig{Name: name, Type: repository.SearchProviderDeepSeek, BaseURL: baseURL}
}

func TestSearchKeyPositions(t *testing.T) {
	t.Run("positions are one-based and the legacy secret means the first endpoint", func(t *testing.T) {
		keys, err := searchKeyPositions(map[string]string{"2": "second"}, "legacy", 2)
		if err != nil {
			t.Fatalf("searchKeyPositions: %v", err)
		}
		if keys[0] != "legacy" || keys[1] != "second" {
			t.Errorf("keys = %v, want the legacy key on index 0 and the second on index 1", keys)
		}
	})

	t.Run("an explicit first position wins over the legacy secret", func(t *testing.T) {
		keys, err := searchKeyPositions(map[string]string{"1": "first"}, "legacy", 1)
		if err != nil {
			t.Fatalf("searchKeyPositions: %v", err)
		}
		if keys[0] != "first" {
			t.Errorf("keys[0] = %q, want the explicit key", keys[0])
		}
	})

	t.Run("a position that is not a positive integer is rejected", func(t *testing.T) {
		if _, err := searchKeyPositions(map[string]string{"first": "k"}, "", 1); err == nil || !strings.Contains(err.Error(), "not a provider position") {
			t.Errorf("error = %v, want a position error", err)
		}
	})

	t.Run("a position beyond the list is rejected", func(t *testing.T) {
		if _, err := searchKeyPositions(map[string]string{"3": "k"}, "", 2); err == nil || !strings.Contains(err.Error(), "does not exist") {
			t.Errorf("error = %v, want a missing endpoint error", err)
		}
	})
}

func TestSaveSearchKeys(t *testing.T) {
	type stored = map[string]string
	own := config.SearchAPIKeyName("deepseek-2")
	typed := config.SearchAPIKeyName(repository.SearchProviderDeepSeek)

	t.Run("submitted keys are stored under the identifier of their endpoint", func(t *testing.T) {
		s := searchTestServer(stored{})
		cur := repository.SearchConfig{Providers: []repository.SearchProviderConfig{endpoint("deepseek", "https://a.example.com"), endpoint("deepseek-2", "https://b.example.com")}}
		if err := s.saveSearchKeys(t.Context(), cur, cur, map[string]string{"2": "second-key"}, ""); err != nil {
			t.Fatalf("saveSearchKeys: %v", err)
		}
		if got := s.d.Repo.(*searchKeysRepo).secrets; got[own] != "second-key" {
			t.Errorf("stored = %v, want the second endpoint's key", got)
		}
		if _, ok := s.d.Repo.(*searchKeysRepo).secrets[typed]; ok {
			t.Errorf("an endpoint without a submitted key must not get one")
		}
	})

	t.Run("an empty value leaves the stored key untouched", func(t *testing.T) {
		s := searchTestServer(stored{own: "kept"})
		cur := repository.SearchConfig{Providers: []repository.SearchProviderConfig{endpoint("deepseek", "https://a.example.com"), endpoint("deepseek-2", "https://b.example.com")}}
		if err := s.saveSearchKeys(t.Context(), cur, cur, map[string]string{"2": "  "}, ""); err != nil {
			t.Fatalf("saveSearchKeys: %v", err)
		}
		if got := s.d.Repo.(*searchKeysRepo).secrets[own]; got != "kept" {
			t.Errorf("stored key = %q, want the previous value", got)
		}
	})

	t.Run("the key of a removed endpoint goes with it", func(t *testing.T) {
		s := searchTestServer(stored{own: "second", typed: "first"})
		old := repository.SearchConfig{Providers: []repository.SearchProviderConfig{endpoint("deepseek", "https://a.example.com"), endpoint("deepseek-2", "https://b.example.com")}}
		cur := repository.SearchConfig{Providers: []repository.SearchProviderConfig{endpoint("deepseek", "https://a.example.com")}}
		if err := s.saveSearchKeys(t.Context(), old, cur, nil, ""); err != nil {
			t.Fatalf("saveSearchKeys: %v", err)
		}
		got := s.d.Repo.(*searchKeysRepo).secrets
		if _, ok := got[own]; ok {
			t.Errorf("the removed endpoint's key is still stored: %v", got)
		}
		if got[typed] != "first" {
			t.Errorf("the remaining endpoint's key = %q, want it untouched", got[typed])
		}
	})

	t.Run("a key named after the type stays when its endpoint is removed", func(t *testing.T) {
		// search.deepseek.api_key is the type-level default the other deepseek
		// endpoints fall back to, so it outlives the endpoint that owns it.
		s := searchTestServer(stored{own: "second", typed: "first"})
		old := repository.SearchConfig{Providers: []repository.SearchProviderConfig{endpoint("deepseek", "https://a.example.com"), endpoint("deepseek-2", "https://b.example.com")}}
		cur := repository.SearchConfig{Providers: []repository.SearchProviderConfig{endpoint("deepseek-2", "https://b.example.com")}}
		if err := s.saveSearchKeys(t.Context(), old, cur, nil, ""); err != nil {
			t.Fatalf("saveSearchKeys: %v", err)
		}
		got := s.d.Repo.(*searchKeysRepo).secrets
		if got[typed] != "first" || got[own] != "second" {
			t.Errorf("stored = %v, want both keys kept", got)
		}
	})

	t.Run("an unknown position is rejected before anything is stored", func(t *testing.T) {
		s := searchTestServer(stored{})
		cur := repository.SearchConfig{Providers: []repository.SearchProviderConfig{endpoint("deepseek", "https://a.example.com")}}
		if err := s.saveSearchKeys(t.Context(), cur, cur, map[string]string{"4": "k"}, ""); err == nil {
			t.Fatal("saveSearchKeys succeeded with a position beyond the list")
		}
		if len(s.d.Repo.(*searchKeysRepo).secrets) != 0 {
			t.Errorf("a rejected save must not store anything: %v", s.d.Repo.(*searchKeysRepo).secrets)
		}
	})
}
